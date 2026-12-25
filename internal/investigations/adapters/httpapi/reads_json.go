package httpapi

import (
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// modeOff is the investigator mode of a binary with no adapter for
// INVESTIGATOR (ADR 0027 decision 11).
const modeOff = "off"

// countsJSON is how many investigations each filter matches.
type countsJSON struct {
	All    int64 `json:"all"`
	Open   int64 `json:"open"`
	Failed int64 `json:"failed"`
}

// summaryJSON is an investigation of the list (ADR 0027 decision 3).
// State and LatestRun are null when it has no run.
type summaryJSON struct {
	ID        int64   `json:"id"`
	Severity  string  `json:"severity"`
	Title     string  `json:"title"`
	Source    string  `json:"source"`
	ProjectID int64   `json:"project_id"`
	Project   string  `json:"project"`
	OpenedAt  string  `json:"opened_at"`
	State     *string `json:"state"`
	LatestRun *int    `json:"latest_run"`
}

// listBody is the answer of GET /api/investigations.
type listBody struct {
	DisplayTZ      string        `json:"display_tz"`
	Counts         countsJSON    `json:"counts"`
	Total          int64         `json:"total"`
	Investigations []summaryJSON `json:"investigations"`
}

// investigatorJSON is the server's current investigator, not one recorded
// on a run (ADR 0027 decision 11).
type investigatorJSON struct {
	Mode  string `json:"mode"`
	Model string `json:"model"`
}

// budgetJSON is the server's current budget of a run.
type budgetJSON struct {
	Tokens  int64 `json:"tokens"`
	Turns   int64 `json:"turns"`
	Minutes int64 `json:"minutes"`
}

// investigationJSON is the investigation of a detail (ADR 0027 decision 4).
type investigationJSON struct {
	summaryJSON
	IncidentRef     string  `json:"incident_ref"`
	LastEventAt     string  `json:"last_event_at"`
	AlertResolvedAt *string `json:"alert_resolved_at"`
	MoreAlerts      int64   `json:"more_alerts"`
}

// runSummaryJSON is a run of the run history, its unset fields null.
type runSummaryJSON struct {
	Number          int     `json:"number"`
	Origin          string  `json:"origin"`
	RequestedBy     *string `json:"requested_by"`
	State           string  `json:"state"`
	EndReason       *string `json:"end_reason"`
	StoppedBy       *string `json:"stopped_by"`
	StopRequestedAt *string `json:"stop_requested_at"`
	CreatedAt       string  `json:"created_at"`
	StartedAt       *string `json:"started_at"`
	FinishedAt      *string `json:"finished_at"`
}

// spendJSON is what a run has used of its budget.
type spendJSON struct {
	Tokens    int64 `json:"tokens"`
	Turns     int64 `json:"turns"`
	RunningMS int64 `json:"running_ms"`
}

// reportJSON is a run's report, each part null when unset.
type reportJSON struct {
	Summary *string `json:"summary"`
	Finding *string `json:"finding"`
	Fix     *string `json:"fix"`
	FixKind *string `json:"fix_kind"`
}

// stepJSON is a step with its whole texts, or the common part of a preview.
type stepJSON struct {
	ID         int64  `json:"id"`
	Seq        int    `json:"seq"`
	Tool       string `json:"tool"`
	Source     string `json:"source"`
	Arguments  string `json:"arguments"`
	Outcome    string `json:"outcome"`
	Answer     string `json:"answer"`
	DurationMS int64  `json:"duration_ms"`
	CalledAt   string `json:"called_at"`
}

// stepPreviewJSON is a step of a detail: its texts cut, and whether more
// follows.
type stepPreviewJSON struct {
	stepJSON
	ArgumentsMore bool `json:"arguments_more"`
	AnswerMore    bool `json:"answer_more"`
}

// skippedJSON is a recipient a send left out, and why.
type skippedJSON struct {
	Email  string `json:"email"`
	Reason string `json:"reason"`
}

// channelJSON is the delivery of a report on one channel (ADR 0030 §7).
// Target is null when the channel is not configured, At while the state is
// waiting and with no send.
type channelJSON struct {
	Channel    string        `json:"channel"`
	Target     *string       `json:"target"`
	Recipients []string      `json:"recipients"`
	Skipped    []skippedJSON `json:"skipped"`
	State      string        `json:"state"`
	Attempts   int           `json:"attempts"`
	At         *string       `json:"at"`
}

// deliveryJSON is the latest delivery of the selected run's report.
// RequestedBy and RequestedAt are null for the automatic send and for none.
type deliveryJSON struct {
	RequestedBy *string       `json:"requested_by"`
	RequestedAt *string       `json:"requested_at"`
	Channels    []channelJSON `json:"channels"`
}

// runDetailJSON is the selected run of a detail.
type runDetailJSON struct {
	runSummaryJSON
	Spend        spendJSON         `json:"spend"`
	Report       reportJSON        `json:"report"`
	StepsOmitted int               `json:"steps_omitted"`
	Steps        []stepPreviewJSON `json:"steps"`
	Delivery     deliveryJSON      `json:"delivery"`
}

// documentJSON is a document the selected run's report cites.
type documentJSON struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
}

// detailBody is the answer of GET /api/investigations/{id}. ResendRun is
// null when no run can be resent (ADR 0030 §7).
type detailBody struct {
	DisplayTZ     string            `json:"display_tz"`
	Investigator  investigatorJSON  `json:"investigator"`
	Budget        budgetJSON        `json:"budget"`
	Investigation investigationJSON `json:"investigation"`
	Runs          []runSummaryJSON  `json:"runs"`
	RunsTotal     int64             `json:"runs_total"`
	ResendRun     *int              `json:"resend_run"`
	Run           *runDetailJSON    `json:"run"`
	Documents     []documentJSON    `json:"documents"`
}

// stepBody is the answer of GET
// /api/investigations/{id}/runs/{number}/steps/{seq}.
type stepBody struct {
	DisplayTZ string   `json:"display_tz"`
	Step      stepJSON `json:"step"`
}

// toList returns the JSON form of p, its list never nil.
func toList(p investigations.ListPage, displayTZ string) listBody {
	out := listBody{
		DisplayTZ:      displayTZ,
		Counts:         countsJSON{All: p.Counts.All, Open: p.Counts.Open, Failed: p.Counts.Failed},
		Total:          p.Total,
		Investigations: make([]summaryJSON, 0, len(p.Items)),
	}
	for _, s := range p.Items {
		out.Investigations = append(out.Investigations, toSummary(s))
	}
	return out
}

// toSummary returns the JSON form of s.
func toSummary(s investigations.Summary) summaryJSON {
	out := summaryJSON{
		ID:        s.ID,
		Severity:  string(s.Severity),
		Title:     s.Title,
		Source:    s.Source,
		ProjectID: s.ProjectID,
		Project:   s.Project,
		OpenedAt:  rfc3339(s.OpenedAt),
		State:     optText(s.State),
	}
	if s.LatestRun != 0 {
		out.LatestRun = &s.LatestRun
	}
	return out
}

// toDetail returns the JSON form of d under screen, its lists never nil.
func toDetail(d investigations.Detail, screen ScreenSettings) detailBody {
	out := detailBody{
		DisplayTZ:    screen.DisplayTZ,
		Investigator: investigatorJSON{Mode: screen.Mode, Model: screen.Model},
		Budget: budgetJSON{
			Tokens:  screen.Budget.Tokens,
			Turns:   screen.Budget.Turns,
			Minutes: int64(screen.Budget.Time / time.Minute),
		},
		Investigation: investigationJSON{
			summaryJSON:     toSummary(d.Investigation),
			IncidentRef:     d.IncidentRef,
			LastEventAt:     rfc3339(d.LastEventAt),
			AlertResolvedAt: optTime(d.AlertResolvedAt),
			MoreAlerts:      d.MoreAlerts,
		},
		Runs:      make([]runSummaryJSON, 0, len(d.Runs)),
		RunsTotal: d.RunsTotal,
		Documents: make([]documentJSON, 0, len(d.Documents)),
	}
	if out.Investigator.Mode == "" {
		out.Investigator.Mode = modeOff
	}
	if d.ResendRun != 0 {
		out.ResendRun = &d.ResendRun
	}
	for _, r := range d.Runs {
		out.Runs = append(out.Runs, toRunSummary(r))
	}
	if d.Run != nil {
		out.Run = toRunDetail(*d.Run, screen.Channels)
	}
	for _, doc := range d.Documents {
		out.Documents = append(out.Documents, documentJSON{ID: doc.ID, Name: doc.Name, Deleted: doc.Deleted})
	}
	return out
}

// toRunSummary returns the JSON form of r.
func toRunSummary(r investigations.RunSummary) runSummaryJSON {
	return runSummaryJSON{
		Number:          r.Number,
		Origin:          string(r.Origin),
		RequestedBy:     optText(r.RequestedBy),
		State:           string(r.State),
		EndReason:       optText(r.EndReason),
		StoppedBy:       optText(r.StoppedBy),
		StopRequestedAt: optTime(r.StopRequestedAt),
		CreatedAt:       rfc3339(r.CreatedAt),
		StartedAt:       optTime(r.StartedAt),
		FinishedAt:      optTime(r.FinishedAt),
	}
}

// toRunDetail returns the JSON form of r under the configured channels, its
// steps never nil.
func toRunDetail(r investigations.RunView, channels []notify.ChannelTarget) *runDetailJSON {
	out := &runDetailJSON{
		runSummaryJSON: toRunSummary(r.RunSummary),
		Spend: spendJSON{
			Tokens:    r.Spend.Tokens,
			Turns:     r.Spend.Turns,
			RunningMS: r.Spend.Running.Milliseconds(),
		},
		Report: reportJSON{
			Summary: optText(r.Report.Summary),
			Finding: optText(r.Report.Finding),
			Fix:     optText(r.Report.Fix),
			FixKind: optText(r.Report.FixKind),
		},
		StepsOmitted: r.StepsOmitted,
		Steps:        make([]stepPreviewJSON, 0, len(r.Steps)),
		Delivery:     toDelivery(r.State, r.Delivery, channels),
	}
	for _, s := range r.Steps {
		out.Steps = append(out.Steps, stepPreviewJSON{
			stepJSON:      toStep(s),
			ArgumentsMore: s.ArgumentsMore,
			AnswerMore:    s.AnswerMore,
		})
	}
	return out
}

// toDelivery returns the JSON form of d, the delivery of a run in state run,
// with every channel and no nil list (ADR 0030 §7).
func toDelivery(run investigations.RunState, d investigations.DeliveryView, channels []notify.ChannelTarget) deliveryJSON {
	states := investigations.ChannelDeliveries(run, d, channels)
	out := deliveryJSON{
		RequestedBy: optText(d.RequestedBy),
		RequestedAt: optTime(d.RequestedAt),
		Channels:    make([]channelJSON, 0, len(states)),
	}
	for _, c := range states {
		skipped := make([]skippedJSON, 0, len(c.Skipped))
		for _, s := range c.Skipped {
			skipped = append(skipped, skippedJSON{Email: s.Email, Reason: s.Reason})
		}
		out.Channels = append(out.Channels, channelJSON{
			Channel:    string(c.Channel),
			Target:     optText(c.Target),
			Recipients: c.Recipients,
			Skipped:    skipped,
			State:      string(c.State),
			Attempts:   c.Attempts,
			At:         optTime(c.At),
		})
	}
	return out
}

// toStep returns the JSON form of s without its *_more fields.
func toStep(s investigations.StepView) stepJSON {
	return stepJSON{
		ID:         s.ID,
		Seq:        s.Seq,
		Tool:       s.Tool,
		Source:     s.Source,
		Arguments:  s.Arguments,
		Outcome:    s.Outcome,
		Answer:     s.Answer,
		DurationMS: s.Duration.Milliseconds(),
		CalledAt:   rfc3339(s.CalledAt),
	}
}

// rfc3339 writes t as every time of the answers: RFC 3339 in UTC (ADR 0027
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
