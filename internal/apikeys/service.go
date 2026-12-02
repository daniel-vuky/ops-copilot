package apikeys

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// Timings of the last-used stamp (ADR 0001 §3, ADR 0014 decision 5).
const (
	// touchEvery is the throttle period of last_used_at per key.
	touchEvery = time.Minute
	// touchTimeout bounds the stamp's own Write (store.LastUsed).
	touchTimeout = 2 * time.Second
)

// day is the unit of a key's expiry.
const day = 24 * time.Hour

// ServiceDeps are what a Service is built from.
type ServiceDeps struct {
	Repo Repository
	// Tx runs the write transactions the Repository writes in (ADR 0005
	// §2).
	Tx store.Transactor
	// Clock gives every stored time and decides what is live; nil means
	// clock.System.
	Clock clock.Clock
	// Allowlist admits a key's owner on every Check (ADR 0007 §1). The
	// zero value admits no one.
	Allowlist auth.Allowlist
	// Logger receives failures that callers do not see, such as a missed
	// last-used stamp; nil means slog.Default(). No key ever reaches it.
	Logger *slog.Logger
}

// Service creates, lists, revokes and checks the API keys of ADR 0014
// decision 8. Roles come from the caller's auth.Principal: any member
// creates keys for themselves and sees and revokes their own; an admin
// sees and revokes everyone's.
type Service struct {
	repo     Repository
	tx       store.Transactor
	clock    clock.Clock
	allow    auth.Allowlist
	log      *slog.Logger
	lastUsed *store.LastUsed
}

// NewService returns a Service on d.
func NewService(d ServiceDeps) *Service {
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{
		repo:     d.Repo,
		tx:       d.Tx,
		clock:    d.Clock,
		allow:    d.Allowlist,
		log:      d.Logger,
		lastUsed: store.NewLastUsed(d.Clock, touchEvery),
	}
}

// Create makes a key for p named name (trimmed) that expires in days
// days, and returns it with the full key, the only time the key is ever
// returned (ADR 0014 decision 8). The key is KeyPrefix + auth.NewToken();
// the row holds auth.HashToken of the full key, its first PrefixLen
// characters, p's email as the owner and p's hosted domain (ADR 0007 §1).
//
// An invalid name, then an invalid expiry, fails with *InvalidError before
// anything is read. The cap of MaxLive live keys is counted inside the
// same Write as the insert, so two concurrent creates cannot pass it; the
// key past it fails with ErrTooMany. A failed create stores nothing.
func (s *Service) Create(ctx context.Context, p auth.Principal, name string, days int) (Key, string, error) {
	clean, err := cleanName(name)
	if err != nil {
		return Key{}, "", err
	}
	if err := checkDays(days); err != nil {
		return Key{}, "", err
	}
	token, err := auth.NewToken()
	if err != nil {
		return Key{}, "", fmt.Errorf("apikeys: create: %w", err)
	}
	key := KeyPrefix + token

	var k Key
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		now := s.clock.Now()
		n, err := s.repo.CountLive(ctx, p.Email, now)
		if err != nil {
			return err
		}
		if n >= MaxLive {
			return ErrTooMany
		}
		id, err := s.repo.Insert(ctx, Key{
			Name:         clean,
			Owner:        p.Email,
			HostedDomain: p.HostedDomain,
			Prefix:       key[:PrefixLen],
			Scope:        Scope,
			CreatedAt:    now,
			ExpiresAt:    now.Add(time.Duration(days) * day),
		}, auth.HashToken(key))
		if err != nil {
			return err
		}
		var ok bool
		k, ok, err = s.repo.Get(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("inserted key not found")
		}
		return nil
	})
	if errors.Is(err, ErrTooMany) {
		return Key{}, "", ErrTooMany
	}
	if err != nil {
		return Key{}, "", fmt.Errorf("apikeys: create: %w", err)
	}
	return k, key, nil
}

// List returns the live keys p may see, newest first: their own, or
// everyone's for an admin (ADR 0014 decision 8). The list is never nil.
// A principal that is not an admin and has no email lists nothing: it
// fails closed, as "" is the repository's "everyone".
func (s *Service) List(ctx context.Context, p auth.Principal) ([]Key, error) {
	owner := p.Email
	if p.Role == auth.RoleAdmin {
		owner = ""
	} else if owner == "" {
		return []Key{}, nil
	}
	keys, err := s.repo.List(ctx, owner, s.clock.Now())
	if err != nil {
		return nil, fmt.Errorf("apikeys: list: %w", err)
	}
	return keys, nil
}

// Revoke revokes key id for p: a member their own keys only, an admin
// anyone's (ADR 0014 decision 8). The owner check and the revoke run in
// one Write. An unknown id, or another person's key for a member, fails
// with ErrNotFound. It is idempotent: a key p may revoke that is already
// revoked or expired returns nil and nothing changes.
func (s *Service) Revoke(ctx context.Context, p auth.Principal, id int64) error {
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		k, ok, err := s.repo.Get(ctx, id)
		if err != nil {
			return err
		}
		if !ok || (p.Role != auth.RoleAdmin && k.Owner != p.Email) {
			return ErrNotFound
		}
		return s.repo.Revoke(ctx, id, s.clock.Now())
	})
	if errors.Is(err, ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("apikeys: revoke: %w", err)
	}
	return nil
}

// Check returns the person a key acts for and the key's id, for Touch
// (ADR 0014 decision 4). A key of the wrong shape (ValidKeyShape) is
// refused without a database read; an unknown, revoked or expired key, or
// one whose owner auth.Allowlist.Check no longer admits with the stored
// hosted domain, is refused too. Every refusal is ErrRefused and says
// nothing of which check failed. A store failure returns a wrapped error
// that is not ErrRefused, so the caller can answer 500 rather than 401.
//
// The Principal carries the owner's email, the stored hosted domain and
// the role the allowlist gives now; its Name is empty, as a key keeps no
// display name. Neither the key nor its hash reaches an error text.
func (s *Service) Check(ctx context.Context, key string) (auth.Principal, int64, error) {
	if !ValidKeyShape(key) {
		return auth.Principal{}, 0, ErrRefused
	}
	k, ok, err := s.repo.LiveByHash(ctx, auth.HashToken(key), s.clock.Now())
	if err != nil {
		return auth.Principal{}, 0, fmt.Errorf("apikeys: check: %w", err)
	}
	if !ok {
		return auth.Principal{}, 0, ErrRefused
	}
	role, err := s.allow.Check(k.Owner, k.HostedDomain)
	if err != nil {
		return auth.Principal{}, 0, ErrRefused
	}
	return auth.Principal{Email: k.Owner, HostedDomain: k.HostedDomain, Role: role}, k.ID, nil
}

// Touch stamps the last accepted /mcp request on key id, the id Check
// returned, at most once a minute per key, keyed "apikey:<id>" (ADR 0014
// decision 5). An id of 0 or less (a refused request) does nothing.
//
// Call it after the answer is flushed, outside any Write: inside one it
// stamps nothing and logs that it skipped. The stamp runs its own Write,
// bounded by 2 s and not cancelled with ctx; a failure is logged and
// ignored, as a missed stamp must not fail the request. A failure is tried
// again on the key's next request, except store.ErrWriterBusy: the minute
// counts as stamped, so while one long write holds the writer, requests on
// the key do not each wait up to 2 s for it.
func (s *Service) Touch(ctx context.Context, id int64) {
	if id <= 0 {
		return
	}
	if store.InWrite(ctx) {
		s.log.Error("apikeys: API key last-use stamp skipped: called inside a write transaction", "key_id", id)
		return
	}
	err := s.lastUsed.Touch(ctx, "apikey:"+strconv.FormatInt(id, 10), func(ctx context.Context, at time.Time) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), touchTimeout)
		defer cancel()
		err := s.tx.Write(ctx, func(ctx context.Context) error {
			return s.repo.MarkUsed(ctx, id, at, at.Add(-touchEvery))
		})
		if errors.Is(err, store.ErrWriterBusy) {
			// Done for this minute: the key is tried again a minute later.
			s.log.Warn("apikeys: API key last-use stamp skipped: writer busy", "key_id", id, "err", err)
			return nil
		}
		return err
	})
	if err != nil {
		s.log.Warn("apikeys: API key last-use stamp failed", "key_id", id, "err", err)
	}
}
