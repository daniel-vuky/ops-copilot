package overview

import (
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// ModeOff is the investigator mode of a server that has no investigator
// (ADR 0027 decision 11).
const ModeOff = "off"

// alertsWindow is how far back the alert counts of the dashboard reach (ADR
// 0031 decision 5).
const alertsWindow = 24 * time.Hour

// Status is what the shell shows on every page (ADR 0031 decision 3). It
// has no member for the secret filter, which is always on.
type Status struct {
	// DisplayTZ is DISPLAY_TZ.
	DisplayTZ    string
	Investigator investigations.InvestigatorState
	// Mode is cli, api or ModeOff.
	Mode       string
	Scheduler  jobs.Status
	CompanyMCP companymcp.State
	// Investigating is the number of runs in state investigating.
	Investigating int64
	// NewUrgentFindings is the number of New findings of severity high or
	// critical.
	NewUrgentFindings int64
}

// Dashboard is what the dashboard shows (ADR 0031 decision 4). Its parts
// are read one after another, so two of them can disagree for one refresh.
type Dashboard struct {
	// DisplayTZ is DISPLAY_TZ.
	DisplayTZ string
	// Now is the time the alerts of the last 24 hours are counted back
	// from.
	Now            time.Time
	Investigations investigations.Overview
	// Limit is how many runs may run at once, INVESTIGATION_CONCURRENCY.
	Limit int
	// Budget is the server's current budget of a run.
	Budget    investigations.Budget
	CVE       cve.Overview
	Documents knowledge.Totals
	// Webhooks are the alert sources, New Relic first.
	Webhooks []monitoring.SourceCalls
	// Channels are the notification channels, email first.
	Channels []Channel
}

// Channel is a notification channel without its target (ADR 0031 decision
// 11).
type Channel struct {
	Channel notify.Channel
	// State is one of the notify.Status constants.
	State string
	// FailedAttempts is the attempts of a retrying send, else 0.
	FailedAttempts int
	// LastAt is when the latest send last changed; nil when there is none.
	LastAt *time.Time
}
