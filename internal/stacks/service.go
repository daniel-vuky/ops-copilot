package stacks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// ServiceDeps are what a Service is built from.
type ServiceDeps struct {
	Repo Repository
	// Tx runs the write transactions the Repository writes in (ADR 0005
	// §2).
	Tx store.Transactor
	// Clock gives every stored time; nil means clock.System.
	Clock clock.Clock
	// Parser reads uploaded files.
	Parser Parser
	// Projects reports whether a project exists; required.
	Projects ProjectExists
	// Logger receives one info line per change (ADR 0016 decision 15);
	// nil means slog.Default(). No package name, version, client file name
	// or file content ever reaches it.
	Logger *slog.Logger
	// MaxFileBytes is STACK_MAX_FILE_MB in bytes; 0 or less means the
	// default, 10 MiB.
	MaxFileBytes int64
	// SlotWait is the longest wait for a parse slot; 0 or less means
	// SlotWait. Only tests set it.
	SlotWait time.Duration
}

// Service manages the declared stacks of projects (ADR 0016). Roles are
// not its concern: any member may call every method (decision 14).
//
// Every method judges the project first: an unknown project fails with
// ErrNotFound, then a write to "Unassigned" with ErrUnassigned (decision
// 13). A failed write changes nothing.
//
// At most ParseSlots uploads are parsed and written at once (decision 9).
// An upload takes a slot before it reads the file and keeps it through
// its Write, so at most ParseSlots parse results exist at a time.
type Service struct {
	repo     Repository
	tx       store.Transactor
	clock    clock.Clock
	parser   Parser
	projects ProjectExists
	log      *slog.Logger
	maxFile  int64
	slotWait time.Duration

	// slots holds one token per upload between parse and Write.
	slots chan struct{}
}

// NewService returns a Service on d.
func NewService(d ServiceDeps) *Service {
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.MaxFileBytes <= 0 {
		d.MaxFileBytes = defaultMaxFileBytes
	}
	if d.SlotWait <= 0 {
		d.SlotWait = SlotWait
	}
	return &Service{
		repo:     d.Repo,
		tx:       d.Tx,
		clock:    d.Clock,
		parser:   d.Parser,
		projects: d.Projects,
		log:      d.Logger,
		maxFile:  d.MaxFileBytes,
		slotWait: d.SlotWait,
		slots:    make(chan struct{}, ParseSlots),
	}
}

// MaxFileBytes returns STACK_MAX_FILE_MB in bytes.
func (s *Service) MaxFileBytes() int64 {
	return s.maxFile
}

// MaxBodyBytes returns the bound of an upload request: the file limit plus
// BodySlack (ADR 0016 decision 7).
func (s *Service) MaxBodyBytes() int64 {
	return s.maxFile + BodySlack
}

// Stack returns the stack of projectID. "Unassigned" has none, and gives
// an empty Stack (ADR 0016 decision 13).
func (s *Service) Stack(ctx context.Context, projectID int64) (Stack, error) {
	if err := s.CheckWritable(ctx, projectID); errors.Is(err, ErrUnassigned) {
		return emptyStack(), nil
	} else if err != nil {
		return Stack{}, err
	}
	return s.read(ctx, projectID)
}

// CheckWritable returns ErrNotFound when projectID does not exist, then
// ErrUnassigned when it is "Unassigned", else nil. The HTTP adapter calls
// it before it reads an upload's file part (ADR 0016 decision 9).
func (s *Service) CheckWritable(ctx context.Context, projectID int64) error {
	ok, err := s.projects(ctx, projectID)
	if err != nil {
		return fmt.Errorf("stacks: look up project: %w", err)
	}
	if !ok {
		return ErrNotFound
	}
	if projectID == projects.UnassignedID {
		return ErrUnassigned
	}
	return nil
}

// Upload replaces the project's file of name with the file read from
// body, and returns the stack (ADR 0016 decisions 9 and 11). name must be
// one of the FileNames constants.
//
// After the project checks it waits for a parse slot, at most the slot
// wait, else fails with ErrBusy. Holding the slot it parses body, bounded
// at MaxFileBytes (ErrTooLarge past it), and writes the result in one
// Write; then it releases the slot and reads the stack back. A refused
// file fails with its *ParseError (one whose Reason is not a Reason
// constant becomes ReasonInternal without a line); a read failure of body
// is returned, under a fixed text, so that errors.Is matches it. Neither
// writes anything.
func (s *Service) Upload(ctx context.Context, projectID int64, name FileName, body io.Reader) (Stack, error) {
	count, err := s.upload(ctx, projectID, name, body)
	file := string(name)
	if name.Ecosystem() == "" {
		file = logFileUnknown
	}
	s.logChange(ctx, "stacks: upload", projectID, file, count, err)
	if err != nil {
		return Stack{}, err
	}
	return s.read(ctx, projectID)
}

// upload is Upload up to the release of the slot, and returns the number
// of packages written.
func (s *Service) upload(ctx context.Context, projectID int64, name FileName, body io.Reader) (int, error) {
	if name.Ecosystem() == "" {
		return 0, errors.New("stacks: upload: not an accepted file name")
	}
	if err := s.CheckWritable(ctx, projectID); err != nil {
		return 0, err
	}
	if err := s.acquire(ctx); err != nil {
		return 0, err
	}
	held := true
	defer func() {
		if held {
			s.release()
		}
	}()

	pkgs, err := s.parser.Parse(name, &limitReader{r: body, left: s.maxFile})
	if err != nil {
		var pe *ParseError
		switch {
		case errors.As(err, &pe):
			if !knownReason(pe.Reason) {
				// Only fixed text reaches the client and the log.
				return 0, &ParseError{Reason: ReasonInternal}
			}
			return 0, pe
		case errors.Is(err, ErrTooLarge):
			return 0, ErrTooLarge
		}
		return 0, &readError{err: err}
	}
	if err := checkResult(name, pkgs); err != nil {
		return 0, err
	}
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		return s.repo.ReplaceFile(ctx, projectID, name, pkgs, s.clock.Now())
	})
	s.release()
	held = false
	if err != nil {
		return 0, fmt.Errorf("stacks: upload: %w", err)
	}
	return len(pkgs), nil
}

// checkResult refuses a parse result that breaks the Parser contract: too
// many packages, one of another ecosystem, or one CheckEntry refuses. Its
// error never quotes a package.
func checkResult(name FileName, pkgs []Package) error {
	if len(pkgs) > MaxFilePackages {
		return errors.New("stacks: upload: the parser returned too many packages")
	}
	eco := name.Ecosystem()
	for _, p := range pkgs {
		if p.Ecosystem != eco || !CheckEntry(p) {
			return errors.New("stacks: upload: the parser returned an invalid package")
		}
	}
	return nil
}

// acquire takes a parse slot, waiting at most the slot wait (ErrBusy) or
// until ctx ends.
func (s *Service) acquire(ctx context.Context) error {
	select {
	case s.slots <- struct{}{}:
		return nil
	default:
	}
	t := time.NewTimer(s.slotWait)
	defer t.Stop()
	select {
	case s.slots <- struct{}{}:
		return nil
	case <-t.C:
		return ErrBusy
	case <-ctx.Done():
		return fmt.Errorf("stacks: upload: wait for a slot: %w", ctx.Err())
	}
}

// release gives back a slot acquire took.
func (s *Service) release() {
	<-s.slots
}

// RemoveFile deletes file fileID of projectID with its packages in one
// Write, and returns the stack (ADR 0016 decision 11). A file that is
// unknown or belongs to another project fails with ErrNotFound.
func (s *Service) RemoveFile(ctx context.Context, projectID, fileID int64) (Stack, error) {
	file := logFileUnknown
	count := 0
	err := s.CheckWritable(ctx, projectID)
	if err == nil {
		err = s.tx.Write(ctx, func(ctx context.Context) error {
			st, err := s.repo.Read(ctx, projectID)
			if err != nil {
				return err
			}
			var f File
			for _, cur := range st.Files {
				if cur.ID == fileID {
					f = cur
					break
				}
			}
			if f.ID == 0 {
				return ErrNotFound
			}
			ok, err := s.repo.RemoveFile(ctx, projectID, fileID)
			if err != nil {
				return err
			}
			if !ok {
				return ErrNotFound
			}
			file, count = string(f.Name), f.PackageCount
			return nil
		})
		err = wrap("remove file", err)
	}
	if err != nil {
		count = 0
	}
	s.logChange(ctx, "stacks: remove file", projectID, file, count, err)
	if err != nil {
		return Stack{}, err
	}
	return s.read(ctx, projectID)
}

// AddPackage adds a hand entry to projectID and returns the stack (ADR
// 0016 decision 12). ecosystem must be spelled exactly; name and version
// are trimmed, required, normalised and checked, and an entry that breaks
// a rule fails with *InvalidEntryError. The MaxHandEntries+1st entry fails
// with ErrTooManyEntries, and an entry equal after normalisation to one
// the project has with ErrDuplicate.
func (s *Service) AddPackage(ctx context.Context, projectID int64, ecosystem, name, version string) (Stack, error) {
	err := s.addPackage(ctx, projectID, ecosystem, name, version)
	count := 0
	if err == nil {
		count = 1
	}
	s.logChange(ctx, "stacks: add package", projectID, logFileByHand, count, err)
	if err != nil {
		return Stack{}, err
	}
	return s.read(ctx, projectID)
}

func (s *Service) addPackage(ctx context.Context, projectID int64, ecosystem, name, version string) error {
	if err := s.CheckWritable(ctx, projectID); err != nil {
		return err
	}
	p, err := cleanHandEntry(ecosystem, name, version)
	if err != nil {
		return err
	}
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		n, err := s.repo.CountHandEntries(ctx, projectID)
		if err != nil {
			return err
		}
		if n >= MaxHandEntries {
			return ErrTooManyEntries
		}
		return s.repo.AddHandEntry(ctx, projectID, p, s.clock.Now())
	})
	return wrap("add package", err)
}

// RemovePackage deletes hand entry entryID of projectID and returns the
// stack. An entry that is unknown or belongs to another project fails
// with ErrNotFound.
func (s *Service) RemovePackage(ctx context.Context, projectID, entryID int64) (Stack, error) {
	err := s.CheckWritable(ctx, projectID)
	if err == nil {
		err = s.tx.Write(ctx, func(ctx context.Context) error {
			ok, err := s.repo.RemoveHandEntry(ctx, projectID, entryID)
			if err != nil {
				return err
			}
			if !ok {
				return ErrNotFound
			}
			return nil
		})
		err = wrap("remove package", err)
	}
	count := 0
	if err == nil {
		count = 1
	}
	s.logChange(ctx, "stacks: remove package", projectID, logFileByHand, count, err)
	if err != nil {
		return Stack{}, err
	}
	return s.read(ctx, projectID)
}

// ScanPackages calls fn with every declared package of every project, in
// the repository's order (project id, ecosystem, name, version, source),
// from one read transaction (ADR 0020 decision 1). Call it outside any
// Write: the CVE scan reads its inputs before its network calls (ADR 0005
// §2). The first error fn returns stops the scan and is returned as it
// is; a repository error is wrapped. It judges no project and logs
// nothing.
func (s *Service) ScanPackages(ctx context.Context, fn func(ScanPackage) error) error {
	var fnErr error
	err := s.repo.ScanPackages(ctx, func(p ScanPackage) error {
		if err := fn(p); err != nil {
			fnErr = err
			return err
		}
		return nil
	})
	if fnErr != nil {
		return fnErr
	}
	if err != nil {
		return fmt.Errorf("stacks: scan packages: %w", err)
	}
	return nil
}

// read returns the stack of projectID from the repository, with lists
// that are never nil.
func (s *Service) read(ctx context.Context, projectID int64) (Stack, error) {
	st, err := s.repo.Read(ctx, projectID)
	if err != nil {
		return Stack{}, fmt.Errorf("stacks: read: %w", err)
	}
	if st.Files == nil {
		st.Files = []File{}
	}
	if st.Packages == nil {
		st.Packages = []HandEntry{}
	}
	return st, nil
}

// readError is a read failure of an upload's body, as the parser returned
// it. It is not a *ParseError, and errors.Is matches what it wraps.
type readError struct {
	err error
}

// Error implements error with a fixed text: the read error may carry text
// from the parser.
func (e *readError) Error() string { return "stacks: upload: read the file" }
func (e *readError) Unwrap() error { return e.err }

// wrap returns the errors the Service documents bare, however the
// repository wrapped them; any other error is wrapped with op. nil stays
// nil.
func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	var inv *InvalidEntryError
	if errors.As(err, &inv) {
		return inv
	}
	for _, sentinel := range []error{ErrNotFound, ErrUnassigned, ErrTooManyEntries, ErrDuplicate} {
		if errors.Is(err, sentinel) {
			return sentinel
		}
	}
	return fmt.Errorf("stacks: %s: %w", op, err)
}

// The file attribute of a log line that names no accepted file.
const (
	logFileByHand  = "by_hand"
	logFileUnknown = "unknown"
)

// The outcome attribute of a log line.
const (
	outcomeOK         = "ok"
	outcomeRefused    = "refused"
	outcomeTooLarge   = "too_large"
	outcomeUnreadable = "unreadable"
	outcomeBusy       = "busy"
	outcomeNotFound   = "not_found"
	outcomeUnassigned = "unassigned"
	outcomeInvalid    = "invalid"
	outcomeDuplicate  = "duplicate"
	outcomeTooMany    = "too_many"
	outcomeCanceled   = "canceled"
	outcomeError      = "error"
)

// outcome names how a change ended, for its log line.
func outcome(err error) string {
	var pe *ParseError
	var inv *InvalidEntryError
	var re *readError
	switch {
	case err == nil:
		return outcomeOK
	case errors.As(err, &pe):
		return outcomeRefused
	case errors.As(err, &inv):
		return outcomeInvalid
	case errors.As(err, &re):
		return outcomeUnreadable
	case errors.Is(err, ErrTooLarge):
		return outcomeTooLarge
	case errors.Is(err, ErrBusy):
		return outcomeBusy
	case errors.Is(err, ErrNotFound):
		return outcomeNotFound
	case errors.Is(err, ErrUnassigned):
		return outcomeUnassigned
	case errors.Is(err, ErrDuplicate):
		return outcomeDuplicate
	case errors.Is(err, ErrTooManyEntries):
		return outcomeTooMany
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return outcomeCanceled
	}
	return outcomeError
}

// logChange writes the one info line of a change (ADR 0016 decision 15):
// the project, file (a FileNames constant, logFileByHand or
// logFileUnknown), the number of packages the change added or removed, and
// the outcome; for a refused file also its fixed reason and line. The
// error's text is never logged: it may wrap a read failure, and the
// caller's error log is the adapter's.
func (s *Service) logChange(ctx context.Context, msg string, projectID int64, file string, count int, err error) {
	attrs := []slog.Attr{
		slog.Int64("project_id", projectID),
		slog.String("file", file),
		slog.Int("package_count", count),
		slog.String("outcome", outcome(err)),
	}
	var pe *ParseError
	if errors.As(err, &pe) {
		attrs = append(attrs, slog.String("reason", pe.Reason))
		if pe.Line > 0 {
			attrs = append(attrs, slog.Int("line", pe.Line))
		}
	}
	s.log.LogAttrs(ctx, slog.LevelInfo, msg, attrs...)
}

// limitReader reads at most left bytes of r; reading past them fails with
// ErrTooLarge (ADR 0016 decision 7), as http.MaxBytesReader does.
type limitReader struct {
	r    io.Reader
	left int64
	err  error
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.err != nil {
		return 0, l.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	// One byte more than allowed tells a file of exactly the limit from
	// a larger one.
	if int64(len(p))-1 > l.left {
		p = p[:l.left+1]
	}
	n, err := l.r.Read(p)
	if int64(n) <= l.left {
		l.left -= int64(n)
		l.err = err
		return n, err
	}
	n = int(l.left)
	l.left = 0
	l.err = ErrTooLarge
	return n, l.err
}
