package httpapi

import (
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/overview"
)

// The states of the answers that no domain names.
const (
	schedulerRunning = "running"
	schedulerStalled = "stalled"

	webhookSet    = "set"
	webhookNotSet = "not_set"

	// secretFilterOn is the one state of the secret filter (ADR 0031
	// decision 3).
	secretFilterOn = "on"
)

// statusBody is the answer of GET /api/status (ADR 0031 decision 3).
type statusBody struct {
	DisplayTZ    string           `json:"display_tz"`
	Investigator investigatorJSON `json:"investigator"`
	Scheduler    schedulerJSON    `json:"scheduler"`
	CompanyMCP   stateJSON        `json:"company_mcp"`
	SecretFilter stateJSON        `json:"secret_filter"`
	Badges       badgesJSON       `json:"badges"`
}

type investigatorJSON struct {
	State string `json:"state"`
	Mode  string `json:"mode"`
}

type schedulerJSON struct {
	State     string  `json:"state"`
	LastRunAt *string `json:"last_run_at"`
}

type stateJSON struct {
	State string `json:"state"`
}

type badgesJSON struct {
	Investigating     int64 `json:"investigating"`
	NewUrgentFindings int64 `json:"new_urgent_findings"`
}

// dashboardBody is the answer of GET /api/dashboard (ADR 0031 decision 4).
type dashboardBody struct {
	DisplayTZ string        `json:"display_tz"`
	Now       string        `json:"now"`
	Alerts    alertsJSON    `json:"alerts"`
	Runs      runsJSON      `json:"runs"`
	Budget    budgetJSON    `json:"budget"`
	CVEs      cvesJSON      `json:"cves"`
	Documents documentsJSON `json:"documents"`
	Activity  activityJSON  `json:"activity"`
	Webhooks  []webhookJSON `json:"webhooks"`
	Channels  []channelJSON `json:"channels"`
}

type alertsJSON struct {
	NewRelic int64 `json:"newrelic"`
	Azure    int64 `json:"azure"`
}

type runsJSON struct {
	Investigating int64     `json:"investigating"`
	Queued        int64     `json:"queued"`
	Limit         int       `json:"limit"`
	Current       []runJSON `json:"current"`
}

type runJSON struct {
	InvestigationID int64   `json:"investigation_id"`
	Title           string  `json:"title"`
	Source          string  `json:"source"`
	Number          int     `json:"number"`
	StartedAt       *string `json:"started_at"`
	Turns           int64   `json:"turns"`
	Tokens          int64   `json:"tokens"`
	RunningMS       int64   `json:"running_ms"`
}

type budgetJSON struct {
	Tokens  int64 `json:"tokens"`
	Turns   int64 `json:"turns"`
	Minutes int64 `json:"minutes"`
}

type cvesJSON struct {
	New  newCountsJSON `json:"new"`
	Scan scanJSON      `json:"scan"`
}

type newCountsJSON struct {
	Critical int64 `json:"critical"`
	High     int64 `json:"high"`
	Medium   int64 `json:"medium"`
	Low      int64 `json:"low"`
}

type scanJSON struct {
	LastAt   *string `json:"last_at"`
	FailedAt *string `json:"failed_at"`
	Active   bool    `json:"active"`
}

type documentsJSON struct {
	Count       int64 `json:"count"`
	SizeBytes   int64 `json:"size_bytes"`
	WithoutText int64 `json:"without_text"`
}

type activityJSON struct {
	Alerts   []alertJSON   `json:"alerts"`
	Findings []findingJSON `json:"findings"`
}

// alertJSON is a firing alert event. State and EndReason are null when its
// investigation has no run, EndReason also when the run has none.
type alertJSON struct {
	EventID         int64   `json:"event_id"`
	At              string  `json:"at"`
	Severity        string  `json:"severity"`
	InvestigationID int64   `json:"investigation_id"`
	Title           string  `json:"title"`
	Source          string  `json:"source"`
	ProjectID       int64   `json:"project_id"`
	Project         string  `json:"project"`
	First           bool    `json:"first"`
	State           *string `json:"state"`
	EndReason       *string `json:"end_reason"`
	Turns           int64   `json:"turns"`
	HasFix          bool    `json:"has_fix"`
}

type findingJSON struct {
	FindingID  int64   `json:"finding_id"`
	At         string  `json:"at"`
	Severity   string  `json:"severity"`
	AdvisoryID string  `json:"advisory_id"`
	Package    string  `json:"package"`
	Installed  string  `json:"installed"`
	Fixed      *string `json:"fixed"`
	Source     string  `json:"source"`
	ProjectID  int64   `json:"project_id"`
	Project    string  `json:"project"`
	State      string  `json:"state"`
	New        bool    `json:"new"`
}

type webhookJSON struct {
	Source         string  `json:"source"`
	State          string  `json:"state"`
	LastAcceptedAt *string `json:"last_accepted_at"`
}

type channelJSON struct {
	Channel        string  `json:"channel"`
	State          string  `json:"state"`
	FailedAttempts int     `json:"failed_attempts"`
	LastAt         *string `json:"last_at"`
}

// toStatus returns the JSON form of s.
func toStatus(s overview.Status) statusBody {
	scheduler := schedulerJSON{State: schedulerStalled, LastRunAt: optTime(s.Scheduler.LastRunAt)}
	if s.Scheduler.Running {
		scheduler.State = schedulerRunning
	}
	return statusBody{
		DisplayTZ:    s.DisplayTZ,
		Investigator: investigatorJSON{State: string(s.Investigator), Mode: s.Mode},
		Scheduler:    scheduler,
		CompanyMCP:   stateJSON{State: string(s.CompanyMCP)},
		SecretFilter: stateJSON{State: secretFilterOn},
		Badges:       badgesJSON{Investigating: s.Investigating, NewUrgentFindings: s.NewUrgentFindings},
	}
}

// toDashboard returns the JSON form of d.
func toDashboard(d overview.Dashboard) dashboardBody {
	return dashboardBody{
		DisplayTZ: d.DisplayTZ,
		Now:       rfc3339(d.Now),
		Alerts:    alertsJSON{NewRelic: d.Investigations.NewRelic, Azure: d.Investigations.Azure},
		Runs: runsJSON{
			Investigating: d.Investigations.Investigating,
			Queued:        d.Investigations.Queued,
			Limit:         d.Limit,
			Current:       mapped(d.Investigations.Current, toRun),
		},
		Budget: budgetJSON{
			Tokens:  d.Budget.Tokens,
			Turns:   d.Budget.Turns,
			Minutes: int64(d.Budget.Time / time.Minute),
		},
		CVEs: cvesJSON{
			New: newCountsJSON{
				Critical: d.CVE.New.Critical,
				High:     d.CVE.New.High,
				Medium:   d.CVE.New.Medium,
				Low:      d.CVE.New.Low,
			},
			Scan: scanJSON{
				LastAt:   optTime(d.CVE.Scan.LastAt),
				FailedAt: optTime(d.CVE.Scan.FailedAt),
				Active:   d.CVE.Scan.Active,
			},
		},
		Documents: documentsJSON{
			Count:       d.Documents.Count,
			SizeBytes:   d.Documents.SizeBytes,
			WithoutText: d.Documents.WithoutText,
		},
		Activity: activityJSON{
			Alerts:   mapped(d.Investigations.Alerts, toAlert),
			Findings: mapped(d.CVE.Findings, toFinding),
		},
		Webhooks: mapped(d.Webhooks, toWebhook),
		Channels: mapped(d.Channels, toChannel),
	}
}

func toRun(r investigations.CurrentRun) runJSON {
	return runJSON{
		InvestigationID: r.InvestigationID,
		Title:           r.Title,
		Source:          r.Source,
		Number:          r.Number,
		StartedAt:       optTime(r.StartedAt),
		Turns:           r.Spend.Turns,
		Tokens:          r.Spend.Tokens,
		RunningMS:       r.Spend.Running.Milliseconds(),
	}
}

func toAlert(a investigations.AlertItem) alertJSON {
	return alertJSON{
		EventID:         a.EventID,
		At:              rfc3339(a.At),
		Severity:        string(a.Severity),
		InvestigationID: a.InvestigationID,
		Title:           a.Title,
		Source:          a.Source,
		ProjectID:       a.ProjectID,
		Project:         a.Project,
		First:           a.First,
		State:           optText(a.State),
		EndReason:       optText(a.EndReason),
		Turns:           a.Turns,
		HasFix:          a.HasFix,
	}
}

func toFinding(f cve.RecentFinding) findingJSON {
	return findingJSON{
		FindingID:  f.ID,
		At:         rfc3339(f.At),
		Severity:   string(f.Severity),
		AdvisoryID: f.AdvisoryID,
		Package:    f.Package,
		Installed:  f.Installed,
		Fixed:      f.Fixed,
		Source:     f.Source,
		ProjectID:  f.ProjectID,
		Project:    f.Project,
		State:      string(f.State),
		New:        f.New,
	}
}

func toWebhook(c monitoring.SourceCalls) webhookJSON {
	j := webhookJSON{Source: string(c.Source), State: webhookNotSet, LastAcceptedAt: optTime(c.LastAcceptedAt)}
	if c.Set {
		j.State = webhookSet
	}
	return j
}

func toChannel(c overview.Channel) channelJSON {
	return channelJSON{
		Channel:        string(c.Channel),
		State:          c.State,
		FailedAttempts: c.FailedAttempts,
		LastAt:         optTime(c.LastAt),
	}
}

// mapped returns to of every element of in, never nil, so a list is never
// null in an answer.
func mapped[T, J any](in []T, to func(T) J) []J {
	out := make([]J, 0, len(in))
	for _, v := range in {
		out = append(out, to(v))
	}
	return out
}

// rfc3339 writes t as every time of the answers: RFC 3339 in UTC (ADR 0031
// decision 2).
func rfc3339(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// optTime is rfc3339 of t, or nil (null) when t is nil.
func optTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := rfc3339(*t)
	return &s
}

// optText is s, or nil (null) when s is empty, as an unset text is.
func optText[T ~string](s T) *string {
	if s == "" {
		return nil
	}
	text := string(s)
	return &text
}
