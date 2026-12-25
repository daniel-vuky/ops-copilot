package investigations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// RunKind is the job kind of one investigation run (ADR 0024 §11).
const RunKind = "investigation.run"

// attemptMargin is added to the time budget to give one attempt's time
// limit (ADR 0024 §11): the attempt records what it can after its time
// budget ends.
const attemptMargin = 2 * time.Minute

// Errors of Rerun and Stop; Resend returns ErrNotFound too. Match them with
// errors.Is.
var (
	// ErrNotFound: the investigation or the run does not exist.
	ErrNotFound = errors.New("investigations: not found")
	// ErrConflict: the run's state does not allow it (ADR 0024 §9, §10).
	ErrConflict = errors.New("investigations: conflicts with the run's state")
)

// Budget is what one run may spend (ADR 0003 §9, ADR 0024 §4).
type Budget struct {
	Tokens int64
	Turns  int64
	Time   time.Duration
}

// RunJobs is the part of the job scheduler the run service uses.
// *jobs.Scheduler implements it.
type RunJobs interface {
	Enqueue(ctx context.Context, kind string, payload []byte, opts ...jobs.EnqueueOption) (int64, error)
	Cancel(ctx context.Context, kind string, id int64) error
	Stop(kind string, id int64) bool
}

// NotificationQueue queues one notification inside the caller's Write
// (ADR 0017 §10). *notify.Service implements it.
type NotificationQueue interface {
	Queue(ctx context.Context, n notify.Notification, recipients []string) (int64, error)
}

// ProjectNames gives a project's name and the recipients of its
// notifications, read inside the caller's Write. Its error text holds no
// name and no recipient.
type ProjectNames interface {
	NameAndRecipients(ctx context.Context, id int64) (string, []string, error)
}

// RunServiceDeps are what a RunService is built from.
type RunServiceDeps struct {
	// Investigations and Runs keep investigations and their runs;
	// required.
	Investigations Repository
	Runs           RunRepository
	// Deliveries keeps the sends of the runs' reports (ADR 0030 §5);
	// required.
	Deliveries DeliveryRepository
	// Tx runs the Writes the repositories write in (ADR 0005 §2);
	// required.
	Tx store.Transactor
	// Jobs queues, cancels and stops the run jobs; required.
	Jobs RunJobs
	// Notify queues the queue_full and report notifications and the notices
	// to the admins; required.
	Notify NotificationQueue
	// Channels are the channels Notify sends on (notify.Service.Targets);
	// empty means none, and then Resend refuses.
	Channels []notify.ChannelTarget
	// Admins is ADMIN_EMAILS, the recipients of the notices to the admins
	// (ADR 0029 decision 8).
	Admins []string
	// Projects names the project of a queue_full or report notification and
	// gives its recipients; required.
	Projects ProjectNames
	// Clock stamps every stored time; nil means clock.System.
	Clock clock.Clock
	// Logger receives the lines of ADR 0024 §16; nil means
	// slog.Default().
	Logger *slog.Logger
	// Investigator is the adapter; nil means investigations are off (ADR
	// 0024 §3). ToolRuns and Tools are required with it. One that is a
	// Checker is checked by CheckInvestigator before the first run.
	Investigator Investigator
	ToolRuns     *investigator.Runs
	Tools        *investigator.Toolset
	// Model is MODEL.
	Model string
	// Budget is what one run may spend; each part is positive.
	Budget Budget
	// Concurrency is INVESTIGATION_CONCURRENCY, at least 1.
	Concurrency int
	// Nonce makes the alert block's nonce; nil means NewNonce.
	Nonce func() (string, error)
}

// RunService queues, stops and runs investigation runs (ADR 0024 §7–§12),
// and sends their reports (ADR 0030).
type RunService struct {
	investigations Repository
	runs           RunRepository
	deliveries     DeliveryRepository
	tx             store.Transactor
	jobs           RunJobs
	notify         NotificationQueue
	channels       []notify.ChannelTarget
	projects       ProjectNames
	clock          clock.Clock
	log            *slog.Logger
	investigator   Investigator
	toolRuns       *investigator.Runs
	tools          *investigator.Toolset
	model          string
	budget         Budget
	concurrency    int
	nonce          func() (string, error)
	admins         []string
	// status is the investigator's state and what the admins were told.
	status *investigatorStatus
	// checkPause and checkTimeout are the constants of the same name; tests
	// shorten them through export_test.go.
	checkPause   time.Duration
	checkTimeout time.Duration
}

// NewRunService returns a RunService on d. It refuses a missing required
// dependency, a budget part that is not positive and a concurrency under
// 1.
func NewRunService(d RunServiceDeps) (*RunService, error) {
	switch {
	case d.Investigations == nil:
		return nil, errors.New("investigations: run service: nil investigation repository")
	case d.Runs == nil:
		return nil, errors.New("investigations: run service: nil run repository")
	case d.Deliveries == nil:
		return nil, errors.New("investigations: run service: nil delivery repository")
	case d.Tx == nil:
		return nil, errors.New("investigations: run service: nil transactor")
	case d.Jobs == nil:
		return nil, errors.New("investigations: run service: nil jobs")
	case d.Notify == nil:
		return nil, errors.New("investigations: run service: nil notification queue")
	case d.Projects == nil:
		return nil, errors.New("investigations: run service: nil project names")
	case d.Investigator != nil && (d.ToolRuns == nil || d.Tools == nil):
		return nil, errors.New("investigations: run service: investigator without tool runs or tools")
	case d.Concurrency < 1:
		return nil, errors.New("investigations: run service: concurrency under 1")
	case d.Budget.Tokens <= 0 || d.Budget.Turns <= 0 || d.Budget.Time <= 0:
		return nil, errors.New("investigations: run service: budget not positive")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Nonce == nil {
		d.Nonce = NewNonce
	}
	return &RunService{
		investigations: d.Investigations,
		runs:           d.Runs,
		deliveries:     d.Deliveries,
		tx:             d.Tx,
		jobs:           d.Jobs,
		notify:         d.Notify,
		channels:       slices.Clone(d.Channels),
		projects:       d.Projects,
		clock:          d.Clock,
		log:            d.Logger,
		investigator:   d.Investigator,
		toolRuns:       d.ToolRuns,
		tools:          d.Tools,
		model:          d.Model,
		budget:         d.Budget,
		concurrency:    d.Concurrency,
		nonce:          d.Nonce,
		admins:         slices.Clone(d.Admins),
		status:         newInvestigatorStatus(d.Investigator),
		checkPause:     checkPause,
		checkTimeout:   checkTimeout,
	}, nil
}

// Kind returns the investigation.run job kind (ADR 0024 §11):
// Concurrency running, MaxWaitingRuns waiting, the default 3 attempts,
// and a time limit of the time budget plus 2 minutes per attempt.
func (s *RunService) Kind() jobs.Kind {
	return jobs.Kind{
		Name:        RunKind,
		Handler:     s.handle,
		OnFailed:    s.onFailed,
		Concurrency: s.concurrency,
		MaxWaiting:  MaxWaitingRuns,
		Timeout:     s.budget.Time + attemptMargin,
	}
}

// onFailed is the kind's FailedHook (ADR 0024 §11). It runs inside the
// scheduler's Write and moves a run that is not final: to stopped for a
// cancelled job or a run with a stop request, keeping its provisional
// finding under the stopped summary, else to failed with
// investigator_failed and every report column cleared, whose report
// notification it queues (ADR 0030 §4). A payload it cannot read or a
// missing run changes nothing. It logs nothing, not even that the queue
// refused the notification.
func (s *RunService) onFailed(ctx context.Context, job jobs.Job, reason jobs.Reason, _ string) error {
	id, err := decodeRunPayload(job.Payload)
	if err != nil {
		return nil //nolint:nilerr // a payload no run can be found by leaves nothing to move
	}
	run, found, err := s.runs.GetRun(ctx, id)
	if err != nil {
		return fmt.Errorf("investigations: failure hook of run %d: %w", id, err)
	}
	if !found || run.State.Final() {
		return nil
	}
	// A failed run keeps no partial finding (ADR 0024 §12.5): the report
	// columns are cleared.
	f := Finish{State: RunFailed, Reason: ReasonInvestigatorFailed, At: s.clock.Now(), Report: &Report{}}
	if reason == jobs.ReasonCancelled || run.StopRequestedAt != nil {
		f = Finish{State: RunStopped, At: f.At, BudgetSummary: SummaryStopped}
	}
	finished, err := s.runs.Finish(ctx, id, f)
	if err != nil {
		return fmt.Errorf("investigations: failure hook of run %d: %w", id, err)
	}
	if !finished {
		return nil
	}
	if run, err = s.loadRun(ctx, id); err != nil {
		return fmt.Errorf("investigations: failure hook of run %d: %w", id, err)
	}
	if _, err := s.queueRunReport(ctx, run); err != nil {
		return fmt.Errorf("investigations: failure hook of run %d: %w", id, err)
	}
	return nil
}

// runPayload is the payload of an investigation.run job (ADR 0024 §7).
type runPayload struct {
	RunID int64 `json:"run_id"`
}

// errBadPayload is decodeRunPayload's only error.
var errBadPayload = errors.New("investigations: malformed run job payload")

// encodeRunPayload returns the payload of run id's job.
func encodeRunPayload(id int64) ([]byte, error) {
	b, err := json.Marshal(runPayload{RunID: id})
	if err != nil {
		return nil, errBadPayload
	}
	return b, nil
}

// decodeRunPayload returns the run id of a job payload: one JSON object
// with only a positive run_id, and nothing after it. Its error text is
// fixed.
func decodeRunPayload(b []byte) (int64, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var p runPayload
	if err := dec.Decode(&p); err != nil || p.RunID <= 0 {
		return 0, errBadPayload
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return 0, errBadPayload
	}
	return p.RunID, nil
}

// logRun writes one line about run r with the attributes of ADR 0024 §16:
// ids, state, reason and counters only. Call it after the Write that left
// r in its state commits.
func (s *RunService) logRun(ctx context.Context, msg string, r Run, attempt int) {
	s.log.InfoContext(ctx, msg,
		"investigation_id", r.InvestigationID,
		"run_id", r.ID,
		"state", string(r.State),
		"end_reason", string(r.EndReason),
		"attempt", attempt,
		"tokens", r.Spend.Tokens,
		"turns", r.Spend.Turns,
		"running_ms", r.Spend.Running.Milliseconds())
}

// ResetAtStart puts every investigating run back in the queue, its spend
// kept, in one Write (ADR 0024 §12.6), and logs how many. Call it after
// registering Kind and before the scheduler's Recover.
func (s *RunService) ResetAtStart(ctx context.Context) error {
	var n int64
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		var err error
		n, err = s.runs.ResetInvestigating(ctx)
		return err
	})
	if err != nil {
		return fmt.Errorf("investigations: reset runs at start: %w", err)
	}
	s.log.InfoContext(ctx, "investigations: runs put back in the queue at start", "count", n)
	return nil
}
