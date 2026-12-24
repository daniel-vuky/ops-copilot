package investigations

import (
	"context"
	"time"
)

// MaxWaitingRuns is how many investigation runs may wait for a slot of
// the scheduler (ADR 0001 §6, ADR 0024 §4): a build constant, not a
// variable.
const MaxWaitingRuns = 20

// RunState is the state of an investigation run (ADR 0003 §8, ADR 0024
// §5). The state of an investigation is the state of its run with the
// highest number (ADR 0024 §6).
type RunState string

// The six run states.
const (
	RunQueued        RunState = "queued"
	RunInvestigating RunState = "investigating"
	RunReported      RunState = "reported"
	RunFailed        RunState = "failed"
	RunStopped       RunState = "stopped"
	RunSkipped       RunState = "skipped"
)

// Final reports whether s is a state a run never leaves.
func (s RunState) Final() bool {
	switch s {
	case RunReported, RunFailed, RunStopped, RunSkipped:
		return true
	default:
		return false
	}
}

// EndReason is why a run ended as it did (ADR 0024 §5). It is "" for a
// run that has none.
type EndReason string

// The end reasons of ADR 0024 §5.
const (
	ReasonQueueFull          EndReason = "queue_full"
	ReasonBudgetTokens       EndReason = "budget_tokens"
	ReasonBudgetTurns        EndReason = "budget_turns"
	ReasonBudgetTime         EndReason = "budget_time"
	ReasonFilterFailed       EndReason = "filter_failed"
	ReasonInvestigatorOff    EndReason = "investigator_off"
	ReasonInvestigatorFailed EndReason = "investigator_failed"
	ReasonCredentialExpired  EndReason = "credential_expired" //nolint:gosec // G101: a reason name, not a credential
)

// Origin is what made a run: the alert that opened the investigation, or
// a member running it again (ADR 0024 §7, §9).
type Origin string

// The two origins.
const (
	OriginAlert Origin = "alert"
	OriginRerun Origin = "rerun"
)

// FixKind is the kind of a report's fix; "" when there is no fix (ADR
// 0024 §13).
type FixKind string

// The two fix kinds.
const (
	FixText FixKind = "text"
	FixDiff FixKind = "diff"
)

// Report is the report of a run (ADR 0024 §13). A part that is "" is
// stored NULL; FixKind is set exactly when Fix is.
type Report struct {
	Summary string
	Finding string
	Fix     string
	FixKind FixKind
}

// Spend is what a run has used of its budget, as recorded (ADR 0024
// §12.4).
type Spend struct {
	Tokens  int64
	Turns   int64
	Running time.Duration
}

// Run is one investigation run (ADR 0024 §5).
type Run struct {
	ID              int64
	InvestigationID int64
	// Number is 1 for the investigation's first run, then 2, 3…
	Number int
	// AlertEventID is the event the run investigates.
	AlertEventID int64
	Origin       Origin
	// RequestedBy is the email of the member who ran it again; "" for an
	// alert run.
	RequestedBy string
	State       RunState
	EndReason   EndReason
	// JobID is the scheduler's job; 0 when none.
	JobID int64
	// StoppedBy and StopRequestedAt are set together, once, when a member
	// asks to stop the run; "" and nil until then.
	StoppedBy       string
	StopRequestedAt *time.Time
	Spend           Spend
	CreatedAt       time.Time
	// StartedAt is when the first attempt started; FinishedAt when the
	// run became final. nil until then.
	StartedAt  *time.Time
	FinishedAt *time.Time
	// Report is provisional while the run is not final (ADR 0024 §12.4).
	Report       Report
	StepsOmitted int
}

// StoredStep is one stored tool call of a run, as the recorder keeps it
// (ADR 0024 §12.3): the texts are already cleaned, filtered and cut.
type StoredStep struct {
	Tool      string
	Arguments string
	// Outcome is one of the seven outcomes of ADR 0021 §3.
	Outcome  string
	Answer   string
	Duration time.Duration
	// At is the clock time at which the recorder received the finished
	// call, stored as called_at (ADR 0026 §1).
	At time.Time
}

// NewRun is a run to insert. It is always inserted queued, with no job
// and no spend.
type NewRun struct {
	InvestigationID int64
	AlertEventID    int64
	Origin          Origin
	// RequestedBy is set exactly when Origin is OriginRerun.
	RequestedBy string
	At          time.Time
}

// RunUpdate is what one Record adds to a run.
type RunUpdate struct {
	AddSpend Spend
	// Steps are appended; their seq continues from the run's highest.
	Steps      []StoredStep
	AddOmitted int
	// SetFinding replaces the provisional finding with Finding; "" stores
	// NULL.
	SetFinding bool
	Finding    string
}

// Finish is how a run becomes final.
type Finish struct {
	// State is a final state.
	State  RunState
	Reason EndReason
	At     time.Time
	// Report, when non-nil, replaces summary, finding, fix and fix_kind.
	Report *Report
	// BudgetSummary, when Report is nil and the provisional finding is
	// not NULL, becomes the summary.
	//
	// The provisional finding is then kept as stored: the raw latest text,
	// cleaned, filtered and cut, never run through ParseReport. The check
	// step, the failure hook and Stop end a run this way. The end step
	// instead passes a Report built by PartialReport, which parses the
	// text and may yield the model's own summary and fix (ADR 0024 §13).
	// So the same text can give a different stored report depending on
	// which path ended the run.
	BudgetSummary string
}

// RunRepository keeps investigation runs and their steps (ADR 0024 §5).
// Write methods must run inside a store.Transactor Write, with that
// Write's ctx (ADR 0005 §2), and fail with an error wrapping
// store.ErrNoWriteTx outside one. Reads run inside a Write too when given
// its ctx, and then see its uncommitted rows. Errors never include the
// values they were given.
type RunRepository interface {
	// InsertRun inserts r queued, numbered one more than the
	// investigation's highest run number, and returns it.
	InsertRun(ctx context.Context, r NewRun) (Run, error)
	// SetJob records the scheduler's job of run runID. An unknown run or
	// a job id that is not positive fails.
	SetJob(ctx context.Context, runID, jobID int64) error
	// GetRun returns run id, or false and no error when there is none.
	GetRun(ctx context.Context, id int64) (Run, bool, error)
	// RunByNumber returns run number of investigation investigationID, or
	// false and no error when there is none.
	RunByNumber(ctx context.Context, investigationID int64, number int) (Run, bool, error)
	// LatestRun returns the investigation's run with the highest number,
	// or false and no error when it has none.
	LatestRun(ctx context.Context, investigationID int64) (Run, bool, error)
	// RequestStop sets stopped_by and stop_requested_at only when
	// stop_requested_at is NULL, so the first request is kept. An unknown
	// run fails.
	RequestStop(ctx context.Context, runID int64, email string, at time.Time) error
	// Start moves a queued or investigating run to investigating, sets
	// started_at when NULL, deletes its steps, sets steps_omitted to 0 and
	// summary, finding, fix and fix_kind to NULL; the spend is kept. It
	// returns false, changing nothing, for a final or unknown run.
	Start(ctx context.Context, runID int64, at time.Time) (bool, error)
	// Record adds u to run runID. On a final run SetFinding is ignored;
	// the rest still applies. An unknown run or a negative addition fails.
	Record(ctx context.Context, runID int64, u RunUpdate) error
	// Requeue moves an investigating run back to queued; false, changing
	// nothing, for any other state or an unknown run.
	Requeue(ctx context.Context, runID int64) (bool, error)
	// Finish applies f to a run that is not final, whatever its state and
	// job; false, changing nothing, for a final or unknown run. A state in
	// f that is not final fails.
	Finish(ctx context.Context, runID int64, f Finish) (bool, error)
	// ResetInvestigating moves every investigating run back to queued,
	// spend kept (ADR 0024 §12.6), and returns how many it moved.
	ResetInvestigating(ctx context.Context) (int64, error)
	// RerunEvent returns the investigation's latest firing event that
	// keeps its payload, else its latest event (ADR 0024 §9). An
	// investigation with no event fails.
	RerunEvent(ctx context.Context, investigationID int64) (int64, error)
	// EventPayload returns the stored payload of event eventID, or false
	// when it is NULL or the event is missing.
	EventPayload(ctx context.Context, eventID int64) ([]byte, bool, error)
	// Steps returns run runID's steps in seq order.
	Steps(ctx context.Context, runID int64) ([]StoredStep, error)
}
