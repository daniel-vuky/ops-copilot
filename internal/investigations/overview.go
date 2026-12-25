package investigations

import (
	"context"
	"time"
)

// The bounds of the dashboard's reads (ADR 0031 decisions 6 and 9): build
// constants, not variables.
const (
	// OverviewAlerts is how many of the newest firing events
	// Overview.Alerts holds.
	OverviewAlerts = 20
	// OverviewCurrent is how many investigating runs Overview.Current
	// holds.
	OverviewCurrent = 8
)

// CurrentRun is an investigating run as the dashboard shows it (ADR 0031
// decision 6).
type CurrentRun struct {
	InvestigationID int64
	// Title is the investigation's and may be empty.
	Title  string
	Source string
	Number int
	// StartedAt is when the run's first attempt started.
	StartedAt *time.Time
	// Spend is what is recorded so far (ADR 0024 §12.4).
	Spend Spend
}

// AlertItem is a firing alert event as the dashboard's recent activity
// shows it, with its investigation's title, project and latest run (ADR
// 0031 decision 9).
type AlertItem struct {
	EventID int64
	// At is when the event was received.
	At time.Time
	// Severity is the event's own, not the investigation's.
	Severity        Severity
	InvestigationID int64
	// Title may be empty.
	Title  string
	Source string
	// ProjectID is the matched project and Project its name.
	ProjectID int64
	Project   string
	// First is true for the event that opened the investigation.
	First bool
	// State, EndReason, Turns and HasFix are those of the latest run, the
	// one with the highest number (ADR 0024 §6); "", "", 0 and false when
	// the investigation has no run. HasFix says that its report has a fix,
	// whose text is not read.
	State     RunState
	EndReason EndReason
	Turns     int64
	HasFix    bool
}

// Overview is what the dashboard shows of the alerts and the runs (ADR
// 0031 decisions 5, 6 and 9).
type Overview struct {
	// NewRelic and Azure count the firing events received since the time
	// asked for, those attached to an open investigation included.
	NewRelic int64
	Azure    int64
	// Investigating and Queued count the runs in those states.
	Investigating int64
	Queued        int64
	// Current are the investigating runs, the latest started first, at
	// most OverviewCurrent; never nil.
	Current []CurrentRun
	// Alerts are the newest firing events, the newest first, at most
	// OverviewAlerts, whenever they were received; never nil.
	Alerts []AlertItem
}

// OverviewReader is the port the dashboard and the shell read alerts and
// runs through (ADR 0031 decision 1). Errors never include a stored text.
type OverviewReader interface {
	// Overview returns the overview, from one consistent state of the
	// store, with the alerts counted from since on, since included.
	Overview(ctx context.Context, since time.Time) (Overview, error)
	// InvestigatingCount returns the number of runs in state
	// investigating, the same figure as Overview.Investigating.
	InvestigatingCount(ctx context.Context) (int64, error)
}
