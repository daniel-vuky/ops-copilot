package investigations

import (
	"context"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// The bounds of the Investigations screen's reads (ADR 0027 decisions 3
// and 4): build constants, not variables.
const (
	// ListPageSize is how many investigations one page of the list holds.
	ListPageSize = 100
	// MaxHistoryRuns is how many of an investigation's newest runs its
	// detail lists.
	MaxHistoryRuns = 50
	// PreviewChars is how many characters (code points) of a step's
	// arguments and of its answer a preview keeps.
	PreviewChars = 500
)

// ListFilter selects the investigations of the list by the state of their
// latest run (ADR 0027 decision 3).
type ListFilter string

// The three filters.
const (
	// FilterAll is every investigation, those with no run included.
	FilterAll ListFilter = "all"
	// FilterOpen is those whose latest run is queued or investigating.
	FilterOpen ListFilter = "open"
	// FilterFailed is those whose latest run is failed.
	FilterFailed ListFilter = "failed"
)

// ListQuery asks for one page of the list: at most ListPageSize
// investigations of Filter, after the first Offset.
type ListQuery struct {
	Filter ListFilter
	Offset int64
}

// Counts is how many investigations each filter matches, over every
// investigation (ADR 0027 decision 3).
type Counts struct {
	All    int64
	Open   int64
	Failed int64
}

// Summary is an investigation as the list shows it (ADR 0027 decision 3).
type Summary struct {
	ID       int64
	Severity Severity
	// Title may be empty.
	Title  string
	Source string
	// ProjectID is the matched project and Project its name.
	ProjectID int64
	Project   string
	OpenedAt  time.Time
	// State and LatestRun are the state and the number of the latest run;
	// "" and 0 when the investigation has no run.
	State     RunState
	LatestRun int
}

// ListPage is one page of the list, the latest opened first, then the
// highest id (ADR 0027 decision 3).
type ListPage struct {
	Counts Counts
	// Total is the count of the query's filter.
	Total int64
	Items []Summary
}

// RunSummary is a run as the run history lists it, without its report
// (ADR 0027 decision 4). Its fields are those of Run.
type RunSummary struct {
	Number          int
	Origin          Origin
	RequestedBy     string
	State           RunState
	EndReason       EndReason
	StoppedBy       string
	StopRequestedAt *time.Time
	CreatedAt       time.Time
	StartedAt       *time.Time
	FinishedAt      *time.Time
}

// StepView is one stored tool call of a run (ADR 0027 decisions 4 and 5).
// In a RunView it is a preview: Arguments and Answer are cut to
// PreviewChars, and ArgumentsMore and AnswerMore say whether more follows.
// From ScreenReader.Step it is the whole step, and both are false.
type StepView struct {
	// ID is the step row's id, never reused; Seq starts again from 1 in a
	// new attempt (ADR 0024 §12.1).
	ID   int64
	Seq  int
	Tool string
	// Source is StepSource(Tool).
	Source        string
	Arguments     string
	ArgumentsMore bool
	Outcome       string
	Answer        string
	AnswerMore    bool
	Duration      time.Duration
	// CalledAt is when the recorder received the finished call (ADR 0026
	// §1).
	CalledAt time.Time
}

// SendView is one send of a delivery, on one channel (ADR 0030 §7).
type SendView struct {
	Channel notify.Channel
	// Recipients are the addresses it was queued for, none for Chat, and
	// Skipped those its latest attempt left out.
	Recipients []string
	Skipped    []notify.Skipped
	State      notify.State
	Attempts   int
	UpdatedAt  time.Time
}

// DeliveryView is the latest delivery of a run's report (ADR 0030 §7), the
// zero value for a final run that has none. ChannelDeliveries turns it into
// the state of each channel.
type DeliveryView struct {
	// RequestedBy is the member who resent the report and RequestedAt when;
	// "" and nil for the automatic send and for no delivery.
	RequestedBy string
	RequestedAt *time.Time
	// Sends has at most one send per channel. It is empty with no delivery
	// and once the delivery's notification is deleted (ADR 0030 §5).
	Sends []SendView
	// ProjectRecipients are the project's current recipients, in their
	// saved order. They are read only while the run is open.
	ProjectRecipients []string
}

// RunView is the selected run of a Detail (ADR 0027 decision 4).
type RunView struct {
	RunSummary
	Spend Spend
	// Report is provisional while the run is not final (ADR 0024 §12.4).
	Report       Report
	StepsOmitted int
	// Steps are previews, in seq order.
	Steps    []StepView
	Delivery DeliveryView
}

// DocRef is a document a report cites (ADR 0027 decision 4). A deleted
// document keeps its row, so it is still named (ADR 0008 §7).
type DocRef struct {
	ID      int64
	Name    string
	Deleted bool
}

// Detail is one investigation with its run history and one selected run
// (ADR 0027 decision 4).
type Detail struct {
	Investigation Summary
	// IncidentRef may be empty.
	IncidentRef string
	LastEventAt time.Time
	// AlertResolvedAt is nil while the alert fires.
	AlertResolvedAt *time.Time
	// MoreAlerts is how many firing events followed the first (ADR 0015
	// §9).
	MoreAlerts int64
	// Runs are the newest runs, newest first, at most MaxHistoryRuns;
	// RunsTotal counts every run.
	Runs      []RunSummary
	RunsTotal int64
	// ResendRun is the number of the latest finished run, the one a member
	// can resend (ADR 0030 §6), whichever run is selected; 0 when there is
	// none.
	ResendRun int
	// Run is the selected run, or nil when there is none.
	Run *RunView
	// Documents are the documents DocRefs finds in the selected run's
	// summary, finding and text fix, in that order; one with no row is
	// left out.
	Documents []DocRef
}

// ScreenReader is the port the Investigations screen reads through (ADR
// 0027 decision 1). Each method sees one consistent state of the store.
// Errors never include a stored text.
type ScreenReader interface {
	// List returns one page of the list, with the counts of every filter.
	List(ctx context.Context, q ListQuery) (ListPage, error)
	// Detail returns investigation id with its run number run, or with its
	// latest run when run is 0. It returns false and no error when the
	// investigation does not exist; Detail.Run is nil when the
	// investigation has no run or run names none. A negative run fails.
	Detail(ctx context.Context, id int64, run int) (Detail, bool, error)
	// Step returns step seq of run number run of investigation id, whole,
	// or false and no error when the investigation, the run or the step
	// does not exist.
	Step(ctx context.Context, id int64, run, seq int) (StepView, bool, error)
}

// StepSource returns where the tool of a step reads from (ADR 0027
// decision 4): "docs", "newrelic", "company" (the company_ names of ADR
// 0023) or "other".
func StepSource(tool string) string {
	switch {
	case tool == "search_docs", tool == "get_doc":
		return "docs"
	case strings.HasPrefix(tool, "newrelic_"):
		return "newrelic"
	case strings.HasPrefix(tool, "company_"):
		return "company"
	default:
		return "other"
	}
}

// CutPreview returns the first PreviewChars characters (code points) of s,
// and whether more followed (ADR 0027 decision 4).
func CutPreview(s string) (string, bool) {
	n := 0
	for i := range s {
		if n == PreviewChars {
			return s[:i], true
		}
		n++
	}
	return s, false
}
