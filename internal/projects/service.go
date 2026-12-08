package projects

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// ServiceDeps are what a Service is built from.
type ServiceDeps struct {
	Repo Repository
	// Tx runs the write transactions the Repository writes in (ADR 0005
	// §2).
	Tx store.Transactor
	// Clock gives every stored time; nil means clock.System.
	Clock clock.Clock
	// ReceivesMail is the mail-recipient check of ADR 0012 §3
	// (auth.Allowlist.ReceivesMail): it reports whether a normalised email
	// may receive reports. nil admits no one.
	ReceivesMail func(string) bool
}

// Service manages projects (ADR 0001 §7, ADR 0012 §1–§4). Roles are the
// caller's concern: the HTTP adapter lets any member call Create and
// UpdateCore, and only an admin call SetRepositories and SetRecipients.
//
// Every write runs in one Write and replaces a whole section, so of two
// concurrent editors the last write wins (ADR 0012 §4). A write to an
// unknown id fails with ErrNotFound before its input is judged; then a
// write that "Unassigned" does not allow fails with ErrBuiltin; then the
// first invalid entry fails with *InvalidError; then a name another
// project owns fails with *DuplicateError. A failed write changes nothing.
type Service struct {
	repo         Repository
	tx           store.Transactor
	clock        clock.Clock
	receivesMail func(string) bool
}

// NewService returns a Service on d.
func NewService(d ServiceDeps) *Service {
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	return &Service{repo: d.Repo, tx: d.Tx, clock: d.Clock, receivesMail: d.ReceivesMail}
}

// List returns every project with its lists' counts: "Unassigned" first,
// then by name ignoring ASCII case (ADR 0012 §4).
func (s *Service) List(ctx context.Context) ([]Summary, error) {
	list, err := s.repo.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("projects: list: %w", err)
	}
	return list, nil
}

// MatchAlert returns the project an alert of kind belongs to, from its
// resource names in the alert's order (ADR 0015 §10, ADR 0004 §2). Each
// name is trimmed with strings.TrimSpace; a name then empty, longer than
// MaxMatchNameBytes or not valid UTF-8 is skipped. The first MaxMatchNames
// remaining names are looked up one at a time, and the first that a
// project owns decides; with no hit the alert belongs to UnassignedID.
//
// It opens no Write of its own: the caller runs it inside the Write that
// opens the investigation, with that Write's ctx. Its error text never
// holds a name.
func (s *Service) MatchAlert(ctx context.Context, kind ResourceKind, names []string) (int64, error) {
	tried := 0
	for _, raw := range names {
		if tried == MaxMatchNames {
			break
		}
		name := strings.TrimSpace(raw)
		if name == "" || len(name) > MaxMatchNameBytes || !utf8.ValidString(name) {
			continue
		}
		tried++
		id, ok, err := s.repo.FindOwner(ctx, kind, name)
		if err != nil {
			return 0, fmt.Errorf("projects: match alert: %w", err)
		}
		if ok {
			return id, nil
		}
	}
	return UnassignedID, nil
}

// Get returns project id with all its lists, or ErrNotFound.
func (s *Service) Get(ctx context.Context, id int64) (Project, error) {
	p, ok, err := s.repo.Get(ctx, id)
	if err != nil {
		return Project{}, fmt.Errorf("projects: get: %w", err)
	}
	if !ok {
		return Project{}, ErrNotFound
	}
	return p, nil
}

// Create stores a new project from c, after trimming, checking and
// collapsing its values (ADR 0012 §2), and returns it.
func (s *Service) Create(ctx context.Context, c Core) (Project, error) {
	clean, err := cleanCore(c)
	if err != nil {
		return Project{}, err
	}
	var p Project
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		id, err := s.repo.Insert(ctx, clean, s.clock.Now())
		if err != nil {
			return err
		}
		p, err = s.reread(ctx, id)
		return err
	})
	if err != nil {
		return Project{}, wrap("create", err)
	}
	return p, nil
}

// UpdateCore replaces the name, New Relic apps and resource groups of
// project id with c, and returns the project. "Unassigned" refuses it with
// ErrBuiltin.
func (s *Service) UpdateCore(ctx context.Context, id int64, c Core) (Project, error) {
	clean, invalid := cleanCore(c)
	return s.update(ctx, "update core", id, false, invalid, func(ctx context.Context) error {
		return s.repo.UpdateCore(ctx, id, clean, s.clock.Now())
	})
}

// SetRepositories replaces the repositories of project id, and returns the
// project. "Unassigned" refuses it with ErrBuiltin.
func (s *Service) SetRepositories(ctx context.Context, id int64, repos []string) (Project, error) {
	clean, invalid := cleanRepositories(repos)
	return s.update(ctx, "set repositories", id, false, invalid, func(ctx context.Context) error {
		return s.repo.SetRepositories(ctx, id, clean, s.clock.Now())
	})
}

// SetRecipients replaces the report recipients of project id, "Unassigned"
// included, and returns the project. Each recipient is normalised by
// auth.NormalizeEmail and must pass the mail-recipient check (ADR 0012 §3).
func (s *Service) SetRecipients(ctx context.Context, id int64, emails []string) (Project, error) {
	clean, invalid := cleanRecipients(emails, s.receivesMail)
	return s.update(ctx, "set recipients", id, true, invalid, func(ctx context.Context) error {
		return s.repo.SetRecipients(ctx, id, clean, s.clock.Now())
	})
}

// update runs one section write of project id in one Write, with the
// order of errors that Service documents: the input was judged before the
// Write (invalid), but its error is returned only after the project is
// found and, unless builtinOK, found not to be built in. Input already
// known to be invalid is answered from a plain read, without taking the
// writer (ADR 0001 §3).
func (s *Service) update(ctx context.Context, op string, id int64, builtinOK bool, invalid error,
	write func(ctx context.Context) error,
) (Project, error) {
	if invalid != nil {
		if err := s.writable(ctx, id, builtinOK); err != nil {
			return Project{}, wrap(op, err)
		}
		return Project{}, invalid
	}
	var p Project
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		if err := s.writable(ctx, id, builtinOK); err != nil {
			return err
		}
		if err := write(ctx); err != nil {
			return err
		}
		var err error
		p, err = s.reread(ctx, id)
		return err
	})
	if err != nil {
		return Project{}, wrap(op, err)
	}
	return p, nil
}

// writable returns ErrNotFound when project id does not exist, then
// ErrBuiltin when it is built in and builtinOK is false, else nil.
func (s *Service) writable(ctx context.Context, id int64, builtinOK bool) error {
	cur, ok, err := s.repo.Get(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	if cur.Builtin && !builtinOK {
		return ErrBuiltin
	}
	return nil
}

// reread reads project id back inside the Write that just wrote it.
func (s *Service) reread(ctx context.Context, id int64) (Project, error) {
	p, ok, err := s.repo.Get(ctx, id)
	if err != nil {
		return Project{}, err
	}
	if !ok {
		return Project{}, ErrNotFound
	}
	return p, nil
}

// wrap returns the errors the Service documents bare, however the
// repository wrapped them, so their text carries no store detail; any
// other error is wrapped with op.
func wrap(op string, err error) error {
	var inv *InvalidError
	if errors.As(err, &inv) {
		return inv
	}
	var dup *DuplicateError
	if errors.As(err, &dup) {
		return dup
	}
	for _, sentinel := range []error{ErrNotFound, ErrBuiltin} {
		if errors.Is(err, sentinel) {
			return sentinel
		}
	}
	return fmt.Errorf("projects: %s: %w", op, err)
}
