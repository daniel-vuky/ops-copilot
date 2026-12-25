package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// KindRetention is the daily retention job kind (ADR 0032 §2).
const KindRetention = "platform.retention"

// The platform.retention schedule (ADR 0032 §2): it starts an hour before
// the daily backup, which so copies a database that is already pruned.
const (
	every     = 24 * time.Hour
	startHour = 2 * time.Hour
)

// Rule says which rows go, when, and how many at a time (ADR 0032 §1).
type Rule struct {
	// Name names the rule in the log line and in errors; unique in a list.
	Name string
	// Keep is how long a row is kept; positive.
	Keep time.Duration
	// Batch is the most rows one Write deletes; positive.
	Batch int
	// Delete deletes, or clears, at most limit rows older than before in
	// the caller's Write, and returns how many. Fewer than limit means that
	// none is left. Its error holds no id and no stored text (ADR 0032 §9).
	Delete func(ctx context.Context, before time.Time, limit int) (int, error)
}

// Deps are what a Service is built from.
type Deps struct {
	// Rules are applied in this order; at least one is required.
	Rules []Rule
	// Tx runs each batch in its own Write; required.
	Tx store.Transactor
	// Clock gives an attempt's "now"; nil means clock.System.
	Clock clock.Clock
	// Location is DISPLAY_TZ, which places the daily start at 02:00 (ADR
	// 0032 §2); required.
	Location *time.Location
	// Logger receives the line of ADR 0032 §9; nil means slog.Default().
	Logger *slog.Logger
}

// Service runs the daily retention job (ADR 0032).
type Service struct {
	rules  []Rule
	tx     store.Transactor
	clock  clock.Clock
	offset time.Duration
	log    *slog.Logger
}

// New returns a Service on d. It refuses a missing Tx or Location, an empty
// list of rules and a rule that is not complete or whose name is taken. The
// daily start's offset is fixed from Location's UTC offset at d.Clock.Now()
// (ADR 0032 §2, ADR 0006 §5).
func New(d Deps) (*Service, error) {
	switch {
	case len(d.Rules) == 0:
		return nil, errors.New("retention: no rules")
	case d.Tx == nil:
		return nil, errors.New("retention: nil transactor")
	case d.Location == nil:
		return nil, errors.New("retention: nil location")
	}
	names := make(map[string]bool, len(d.Rules))
	for i, r := range d.Rules {
		switch {
		case r.Name == "":
			return nil, fmt.Errorf("retention: rule %d has no name", i)
		case names[r.Name]:
			return nil, fmt.Errorf("retention: two rules named %s", r.Name)
		case r.Keep <= 0:
			return nil, fmt.Errorf("retention: %s: keep must be positive", r.Name)
		case r.Batch <= 0:
			return nil, fmt.Errorf("retention: %s: batch must be positive", r.Name)
		case r.Delete == nil:
			return nil, fmt.Errorf("retention: %s: nil delete", r.Name)
		}
		names[r.Name] = true
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{
		rules:  d.Rules,
		tx:     d.Tx,
		clock:  d.Clock,
		offset: jobs.DailyOffset(d.Clock.Now(), d.Location, startHour),
		log:    d.Logger,
	}, nil
}

// Kind returns the platform.retention job kind (ADR 0032 §2): every 24 h at
// 02:00 in the display time zone, one at a time, with the default attempts,
// delays and limit of ADR 0006 §4. Register it before the scheduler's
// Recover.
func (s *Service) Kind() jobs.Kind {
	return jobs.Kind{
		Name:        KindRetention,
		Handler:     s.run,
		Concurrency: 1,
		Every:       every,
		Offset:      s.offset,
	}
}

// run is the platform.retention handler. It applies the rules in order,
// with one "now" for all of them. A rule that fails does not stop the later
// ones; the end of ctx does, and is then an error of the attempt, unless
// nothing was left to do (ADR 0032 §4 and §8). What was deleted is logged
// before the errors are returned (§9). A repeated attempt finds only what is
// left (ADR 0006 §1).
func (s *Service) run(ctx context.Context, _ jobs.Job) error {
	now := s.clock.Now()
	start := time.Now()

	var counts []slog.Attr
	var errs []error
	finished := 0
	for _, r := range s.rules {
		if ctx.Err() != nil {
			break
		}
		n, err := s.apply(ctx, r, now.Add(-r.Keep))
		if n > 0 {
			counts = append(counts, slog.Int(r.Name, n))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("retention: %s: %w", r.Name, err))
			continue
		}
		finished++
	}

	if len(counts) > 0 {
		s.log.LogAttrs(ctx, slog.LevelInfo, "retention: deleted",
			append(counts, slog.Int64("duration_ms", time.Since(start).Milliseconds()))...)
	}
	err := errors.Join(errs...)
	if ctxErr := ctx.Err(); ctxErr != nil && finished < len(s.rules) && !errors.Is(err, ctxErr) {
		err = errors.Join(err, fmt.Errorf("retention: stopped: %w", ctxErr))
	}
	return err
}

// apply deletes the rows of r older than before, one Write per batch, until
// a batch is not full, and returns how many the committed batches deleted,
// also with an error (ADR 0032 §7). It starts no Write once ctx has ended.
func (s *Service) apply(ctx context.Context, r Rule, before time.Time) (int, error) {
	total := 0
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		var n int
		err := s.tx.Write(ctx, func(ctx context.Context) error {
			var err error
			n, err = r.Delete(ctx, before, r.Batch)
			return err // rolls the batch back
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < r.Batch {
			return total, nil
		}
	}
}
