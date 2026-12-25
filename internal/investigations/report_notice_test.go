package investigations_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/investigatortest"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// msgReportNotQueued is the warning of ADR 0030 §4.
const msgReportNotQueued = "investigations: report notification not queued"

// The fixed sentences of ADR 0030 §2.
const (
	sentenceBudget            = "The run reached its budget and kept no finding."
	sentenceFilterFailed      = "A check for secrets failed, so this run has no report."
	sentenceInvestigatorOff   = "This alert was not investigated: the investigator is off or disabled on this server."
	sentenceInvestigatorError = "The investigator stopped with an error, so there is no report."
	sentenceCredential        = "The Claude CLI must sign in again, so there is no report." //nolint:gosec // G101: a sentence, not a credential
	sentenceFailed            = "The run failed, so there is no report."
)

// Parts of a report that no notification may hold (ADR 0030 §2).
const (
	findingSentinel = "FINDINGSENTINEL"
	fixSentinel     = "FIXSENTINEL"
)

// wantOmits fails the test when a field of n holds one of sentinels.
func wantOmits(t *testing.T, n notify.Notification, sentinels ...string) {
	t.Helper()
	all := fmt.Sprintf("%+v", n)
	for _, s := range sentinels {
		if strings.Contains(all, s) {
			t.Errorf("the notification holds %s: %s", s, all)
		}
	}
}

func TestReportNotification(t *testing.T) {
	t.Parallel()
	secretName := "Checkout ghp_" + strings.Repeat("aB3", 10)
	redacted, err := secretfilter.Text(secretName, secretfilter.Options{})
	if err != nil || strings.Contains(redacted, "ghp_") {
		t.Fatalf("secretfilter.Text(secret name) = %q, %v; want it redacted", redacted, err)
	}

	type input struct {
		inv         investigations.Investigation
		state       investigations.RunState
		reason      investigations.EndReason
		summary     string
		project     string
		requestedBy string
	}
	// Each case changes this reported run and the notification it gives.
	base := input{
		inv: investigations.Investigation{ID: 42, ProjectID: 7, Source: "newrelic",
			Severity: investigations.SeverityHigh, Title: "Disk full on db-1"},
		state:   investigations.RunReported,
		summary: "The log volume filled.",
		project: "Checkout",
	}
	baseWant := notify.Notification{
		Kind:     notify.KindReport,
		Title:    "Report: Disk full on db-1",
		Severity: "high",
		Project:  "Checkout",
		Summary:  "The log volume filled.",
		LinkPath: "/investigations/42",
	}
	type testCase struct {
		name   string
		change func(in *input, want *notify.Notification)
	}
	tests := []testCase{
		{"reported", func(*input, *notify.Notification) {}},
		{"failed with a stored summary", func(in *input, want *notify.Notification) {
			in.state, in.reason = investigations.RunFailed, investigations.ReasonBudgetTokens
			in.summary = "Partial finding: the run reached its token budget."
			want.Title, want.Summary = "Investigation failed: Disk full on db-1", in.summary
		}},
		{"stopped", func(in *input, want *notify.Notification) {
			in.state, in.summary = investigations.RunStopped, investigations.SummaryStopped
			want.Title, want.Summary = "Investigation stopped: Disk full on db-1", investigations.SummaryStopped
		}},
		{"no title, New Relic", func(in *input, want *notify.Notification) {
			in.inv.Title = ""
			want.Title = "Report: alert from New Relic"
		}},
		{"no title, Azure Monitor, failed", func(in *input, want *notify.Notification) {
			in.inv.Title, in.inv.Source, in.state = "", "azure", investigations.RunFailed
			want.Title = "Investigation failed: alert from Azure Monitor"
		}},
		{"another severity", func(in *input, want *notify.Notification) {
			in.inv.Severity, want.Severity = investigations.SeverityLow, "low"
		}},
		{"asked for by a member", func(in *input, want *notify.Notification) {
			in.requestedBy, want.CreatedBy = "member@example.com", "member@example.com"
		}},
		{"a secret in the project's name", func(in *input, want *notify.Notification) {
			in.project, want.Project = secretName, redacted
		}},
		{"no project name", func(in *input, want *notify.Notification) {
			in.project, want.Project = "", "project 7"
		}},
		{"a project name the filter fails on", func(in *input, want *notify.Notification) {
			in.project, want.Project = strings.Repeat("n", secretfilter.MaxInput+1), "project 7"
		}},
	}
	for reason, sentence := range map[investigations.EndReason]string{
		"budget_tokens":       sentenceBudget,
		"budget_turns":        sentenceBudget,
		"budget_time":         sentenceBudget,
		"filter_failed":       sentenceFilterFailed,
		"investigator_off":    sentenceInvestigatorOff,
		"investigator_failed": sentenceInvestigatorError,
		"credential_expired":  sentenceCredential,
		"queue_full":          sentenceFailed,
		"some_later_reason":   sentenceFailed,
		"":                    sentenceFailed,
	} {
		tests = append(tests, testCase{"no summary, reason " + strconv.Quote(string(reason)),
			func(in *input, want *notify.Notification) {
				in.state, in.reason, in.summary = investigations.RunFailed, reason, ""
				want.Title, want.Summary = "Investigation failed: Disk full on db-1", sentence
			}})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in, want := base, baseWant
			tt.change(&in, &want)
			got := investigations.ReportNotificationForTest(in.inv, investigations.Run{
				ID: 9, InvestigationID: in.inv.ID, Number: 2, State: in.state, EndReason: in.reason,
				Report: investigations.Report{Summary: in.summary, Finding: findingSentinel, Fix: fixSentinel,
					FixKind: investigations.FixText},
			}, in.project, in.requestedBy)
			if got != want {
				t.Errorf("notification = %+v,\nwant %+v", got, want)
			}
			wantOmits(t, got, findingSentinel, fixSentinel)
		})
	}
}

// storedDelivery is a row of investigation_deliveries with the kind of its
// notification.
type storedDelivery struct {
	runID       int64
	kind        string
	requestedBy sql.NullString
	at          int64
}

// deliveries returns every stored delivery, in order.
func (e *runEnv) deliveries(t *testing.T) []storedDelivery {
	t.Helper()
	rows, err := e.db.Reader().QueryContext(t.Context(),
		`SELECT d.run_id, n.kind, d.requested_by, d.created_at
		   FROM investigation_deliveries d JOIN notifications n ON n.id = d.notification_id ORDER BY d.id`)
	if err != nil {
		t.Fatalf("query deliveries: %v", err)
	}
	var out []storedDelivery
	for rows.Next() {
		var d storedDelivery
		if err := rows.Scan(&d.runID, &d.kind, &d.requestedBy, &d.at); err != nil {
			t.Fatalf("scan delivery: %v", err)
		}
		out = append(out, d)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatalf("deliveries: %v", err)
	}
	return out
}

// storedReports counts the stored notifications of kind report.
func (e *runEnv) storedReports(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.db.Reader().QueryRowContext(t.Context(),
		"SELECT count(*) FROM notifications WHERE kind = 'report'").Scan(&n); err != nil {
		t.Fatalf("count report notifications: %v", err)
	}
	return n
}

// wantOneReport fails the test unless exactly one report notification and
// one automatic delivery, of run id, are stored.
func (e *runEnv) wantOneReport(t *testing.T, id int64) {
	t.Helper()
	want := []storedDelivery{{runID: id, kind: notify.KindReport, at: e.clock.Now().UnixMilli()}}
	if got := e.deliveries(t); !slices.Equal(got, want) {
		t.Errorf("deliveries = %+v, want %+v", got, want)
	}
	if n := e.storedReports(t); n != 1 {
		t.Errorf("stored report notifications = %d, want 1", n)
	}
}

// wantNoReport fails the test when a report notification or a delivery is
// stored.
func (e *runEnv) wantNoReport(t *testing.T) {
	t.Helper()
	if d, n := e.deliveries(t), e.storedReports(t); len(d) != 0 || n != 0 {
		t.Errorf("deliveries = %+v, stored report notifications = %d; want none", d, n)
	}
}

// hookOf runs the failure hook of e's service for run, as the scheduler
// does.
func (e *runEnv) hookOf(t *testing.T, run investigations.Run, reason jobs.Reason) error {
	t.Helper()
	return e.hook(t, jobs.Job{ID: run.JobID, Kind: investigations.RunKind, Payload: []byte(payloadOf(run.ID)),
		Attempt: 3, MaxAttempts: 3}, reason)
}

// noInvestigator is a service on e whose investigations are off.
func (e *attemptEnv) noInvestigator(t *testing.T, change ...func(d *investigations.RunServiceDeps)) *investigations.RunService {
	t.Helper()
	return e.service(t, nil, append(change, func(d *investigations.RunServiceDeps) { d.ToolRuns, d.Tools = nil, nil })...)
}

// oneTokenBudget is a budget the first counted token reaches.
func oneTokenBudget(d *investigations.RunServiceDeps) {
	d.Budget = investigations.Budget{Tokens: 1, Turns: 30, Time: 10 * time.Minute}
}

func TestReportQueuedWhenRunEnds(t *testing.T) {
	t.Parallel()
	const tokenSummary = "Partial finding: the run reached its token budget."
	tests := []struct {
		name string
		// end ends run, on e; the run is final after it.
		end     func(t *testing.T, e *attemptEnv, run investigations.Run) error
		state   investigations.RunState
		reason  investigations.EndReason
		title   string
		summary string
	}{
		{
			name: "reported",
			end: func(t *testing.T, e *attemptEnv, run investigations.Run) error {
				fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
					{Text: reportJSON("The log volume filled.", findingSentinel, "text", fixSentinel)},
				}})
				return handle(t.Context(), e.service(t, fake), run, 1)
			},
			state: investigations.RunReported, title: "Report: Disk full", summary: "The log volume filled.",
		},
		{
			name: "budget reached with a partial finding",
			end: func(t *testing.T, e *attemptEnv, run investigations.Run) error {
				fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
					{Text: findingSentinel, Calls: []investigatortest.ScriptCall{echoCall("a")}, Usage: investigations.Usage{Output: 5}},
				}})
				return handle(t.Context(), e.service(t, fake, oneTokenBudget), run, 1)
			},
			state: investigations.RunFailed, reason: investigations.ReasonBudgetTokens,
			title: "Investigation failed: Disk full", summary: tokenSummary,
		},
		{
			name: "investigator failed",
			end: func(t *testing.T, e *attemptEnv, run investigations.Run) error {
				return handle(t.Context(), e.service(t, together(1, investigations.ErrPermanent)), run, 1)
			},
			state: investigations.RunFailed, reason: investigations.ReasonInvestigatorFailed,
			title: "Investigation failed: Disk full", summary: sentenceInvestigatorError,
		},
		{
			name: "credential expired",
			end: func(t *testing.T, e *attemptEnv, run investigations.Run) error {
				return handle(t.Context(), e.service(t, expired), run, 1)
			},
			state: investigations.RunFailed, reason: investigations.ReasonCredentialExpired,
			title: "Investigation failed: Disk full", summary: sentenceCredential,
		},
		{
			name: "no investigator at the check",
			end: func(t *testing.T, e *attemptEnv, run investigations.Run) error {
				return handle(t.Context(), e.noInvestigator(t), run, 1)
			},
			state: investigations.RunFailed, reason: investigations.ReasonInvestigatorOff,
			title: "Investigation failed: Disk full", summary: sentenceInvestigatorOff,
		},
		{
			name: "budget reached at the check, with a finding",
			end: func(t *testing.T, e *attemptEnv, run investigations.Run) error {
				e.setSpend(t, run.ID, investigations.Spend{Tokens: 1, Turns: 1}, findingSentinel)
				return handle(t.Context(), e.service(t, reporter(), oneTokenBudget), run, 2)
			},
			state: investigations.RunFailed, reason: investigations.ReasonBudgetTokens,
			title: "Investigation failed: Disk full", summary: tokenSummary,
		},
		{
			name: "budget reached at the check, without a finding",
			end: func(t *testing.T, e *attemptEnv, run investigations.Run) error {
				e.setSpend(t, run.ID, investigations.Spend{Tokens: 1, Turns: 1}, "")
				return handle(t.Context(), e.service(t, reporter(), oneTokenBudget), run, 2)
			},
			state: investigations.RunFailed, reason: investigations.ReasonBudgetTokens,
			title: "Investigation failed: Disk full", summary: sentenceBudget,
		},
		{
			name: "the failure hook",
			end: func(t *testing.T, e *attemptEnv, run investigations.Run) error {
				e.setSpend(t, run.ID, investigations.Spend{Tokens: 1, Turns: 1}, findingSentinel)
				return e.hookOf(t, run, jobs.ReasonFailed)
			},
			state: investigations.RunFailed, reason: investigations.ReasonInvestigatorFailed,
			title: "Investigation failed: Disk full", summary: sentenceInvestigatorError,
		},
	}
	for _, tt := range tests {
		for _, origin := range []investigations.Origin{investigations.OriginAlert, investigations.OriginRerun} {
			t.Run(tt.name+", "+string(origin), func(t *testing.T) {
				t.Parallel()
				e := newAttemptEnv(t)
				var inv investigations.Investigation
				var run investigations.Run
				if origin == investigations.OriginRerun {
					inv, _ = e.openInvestigation(t, newInv("ends", "Disk full"))
					var err error
					if run, err = e.svc.Rerun(t.Context(), inv.ID, "member@example.com"); err != nil {
						t.Fatalf("Rerun: %v", err)
					}
				} else {
					inv, run = e.openWithRun(t, "ends", "Disk full")
				}
				if run.Origin != origin {
					t.Fatalf("origin = %s, want %s", run.Origin, origin)
				}
				e.clock.set(runT0.Add(time.Minute))

				if err := tt.end(t, e, run); err != nil {
					t.Fatalf("the end of the run: %v", err)
				}

				wantFinal(t, e.mustRun(t, run.ID), tt.state, tt.reason)
				calls := e.notify.ofKind(notify.KindReport)
				if len(calls) != 1 {
					t.Fatalf("report notifications = %+v, want one", calls)
				}
				want := notify.Notification{Kind: notify.KindReport, Title: tt.title, Severity: "high",
					Project: "Checkout", Summary: tt.summary, LinkPath: "/investigations/" + strconv.FormatInt(inv.ID, 10)}
				if calls[0].n != want {
					t.Errorf("notification = %+v,\nwant %+v", calls[0].n, want)
				}
				if !slices.Equal(calls[0].recipients, []string{"oncall@example.com", "lead@example.com"}) || !calls[0].inWrite {
					t.Errorf("recipients = %q in a Write %v, want the project's, in one", calls[0].recipients, calls[0].inWrite)
				}
				if r := e.projects.reads(); !slices.Equal(r, []bool{true}) {
					t.Errorf("reads of the recipients, in a Write = %v, want one, in one", r)
				}
				e.wantOneReport(t, run.ID)
				if l := e.endLines(t, msgReportNotQueued); len(l) != 0 {
					t.Errorf("warnings = %v, want none", l)
				}
			})
		}
	}
}

func TestReportNotQueuedForStoppedAndSkipped(t *testing.T) {
	t.Parallel()
	requestStop := func(t *testing.T, e *attemptEnv, id int64) {
		t.Helper()
		e.write(t, func(ctx context.Context) error {
			return e.st.RequestStop(ctx, id, "member@example.com", runT0)
		})
	}
	tests := []struct {
		name string
		end  func(t *testing.T, e *attemptEnv, run investigations.Run) error
	}{
		{"Stop on a queued run", func(t *testing.T, e *attemptEnv, run investigations.Run) error {
			_, err := e.svc.Stop(t.Context(), run.InvestigationID, run.Number, "member@example.com")
			return err
		}},
		{"a stop request at the check", func(t *testing.T, e *attemptEnv, run investigations.Run) error {
			e.setSpend(t, run.ID, investigations.Spend{Tokens: 1, Turns: 1}, "earlier finding")
			requestStop(t, e, run.ID)
			return handle(t.Context(), e.service(t, reporter()), run, 2)
		}},
		{"a stop request at the end", func(t *testing.T, e *attemptEnv, run investigations.Run) error {
			inv := investigatorFunc(func(context.Context, investigations.Request) (investigations.Outcome, error) {
				requestStop(t, e, run.ID)
				return investigations.Outcome{}, investigations.ErrPermanent
			})
			return handle(t.Context(), e.service(t, inv), run, 1)
		}},
		{"a stopped job", func(t *testing.T, e *attemptEnv, run investigations.Run) error {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			inv := investigatorFunc(func(ctx context.Context, _ investigations.Request) (investigations.Outcome, error) {
				cancel(jobs.ErrStopped)
				<-ctx.Done()
				return investigations.Outcome{}, context.Cause(ctx)
			})
			return handle(ctx, e.service(t, inv), run, 1)
		}},
		{"a stop request in the hook", func(t *testing.T, e *attemptEnv, run investigations.Run) error {
			requestStop(t, e, run.ID)
			return e.hookOf(t, run, jobs.ReasonFailed)
		}},
		{"a cancelled job in the hook", func(t *testing.T, e *attemptEnv, run investigations.Run) error {
			return e.hookOf(t, run, jobs.ReasonCancelled)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "no-report", "Disk full")
			if err := tt.end(t, e, run); err != nil {
				t.Fatalf("the end of the run: %v", err)
			}
			wantFinal(t, e.mustRun(t, run.ID), investigations.RunStopped, "")
			if n := e.notify.list(); len(n) != 0 {
				t.Errorf("notifications = %+v, want none", n)
			}
			e.wantNoReport(t)
		})
	}

	t.Run("a full queue", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		e.fillQueue(t)
		_, run := e.openWithRun(t, "skipped", "Disk full")
		wantFinal(t, run, investigations.RunSkipped, investigations.ReasonQueueFull)
		if n := e.notify.list(); len(n) != 1 || n[0].n.Kind != notify.KindQueueFull {
			t.Errorf("notifications = %+v, want the queue_full one only", n)
		}
		e.wantNoReport(t)
	})
}

func TestReportNotQueuedTwice(t *testing.T) {
	t.Parallel()
	for name, ends := range map[string]func(t *testing.T, e *attemptEnv) *investigations.RunService{
		"ended by the attempt": func(t *testing.T, e *attemptEnv) *investigations.RunService { return e.service(t, reporter()) },
		"ended by the check":   func(t *testing.T, e *attemptEnv) *investigations.RunService { return e.noInvestigator(t) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "twice", "Disk full")
			svc := ends(t, e)
			for attempt := 1; attempt <= 2; attempt++ {
				if err := handle(t.Context(), svc, run, attempt); err != nil {
					t.Fatalf("handle, attempt %d: %v", attempt, err)
				}
			}
			for _, reason := range []jobs.Reason{jobs.ReasonFailed, jobs.ReasonCancelled} {
				if err := e.hookOf(t, run, reason); err != nil {
					t.Fatalf("hook: %v", err)
				}
			}
			if n := e.notify.ofKind(notify.KindReport); len(n) != 1 {
				t.Errorf("report notifications = %+v, want one", n)
			}
			e.wantOneReport(t, run.ID)
		})
	}

	// The end Write finds the run final: only the hook's Write sends.
	t.Run("ended by the hook during the attempt", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "twice-hook", "Disk full")
		inv := investigatorFunc(func(context.Context, investigations.Request) (investigations.Outcome, error) {
			if err := e.hookOf(t, run, jobs.ReasonFailed); err != nil {
				t.Errorf("hook: %v", err)
			}
			return investigations.Outcome{Text: reportJSON("s", "f", "", "")}, nil
		})
		if err := handle(t.Context(), e.service(t, inv), run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonInvestigatorFailed)
		if n := e.notify.ofKind(notify.KindReport); len(n) != 1 {
			t.Errorf("report notifications = %+v, want one", n)
		}
		e.wantOneReport(t, run.ID)
	})
}

// TestReportFilterFailed: nothing of a payload or a report the secret
// filter failed on reaches the message (ADR 0003 §5, ADR 0030 §2).
func TestReportFilterFailed(t *testing.T) {
	t.Parallel()
	const payloadSentinel, reportSentinel = "PAYLOADSENTINEL", "REPORTSENTINEL"
	tests := []struct {
		name    string
		payload string
		text    string
	}{
		{"payload", "not json " + payloadSentinel, reportJSON(reportSentinel, reportSentinel, "text", reportSentinel)},
		{"report", `{"note":"` + payloadSentinel + `"}`, strings.Repeat(reportSentinel+" ", secretfilter.MaxInput/len(reportSentinel)+16)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			run := e.openWithPayload(t, "filter", []byte(tt.payload))
			fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
				{Text: "first " + reportSentinel, Calls: []investigatortest.ScriptCall{echoCall("a")}},
				{Text: tt.text},
			}})
			if err := handle(t.Context(), e.service(t, fake), run, 1); err != nil {
				t.Fatalf("handle: %v", err)
			}
			wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonFilterFailed)
			calls := e.notify.ofKind(notify.KindReport)
			if len(calls) != 1 {
				t.Fatalf("report notifications = %+v, want one", calls)
			}
			if calls[0].n.Summary != sentenceFilterFailed {
				t.Errorf("summary = %q, want %q", calls[0].n.Summary, sentenceFilterFailed)
			}
			wantOmits(t, calls[0].n, payloadSentinel, reportSentinel)
			e.wantOneReport(t, run.ID)
		})
	}
}

// TestReportRefusedByQueue: a notification Queue refuses does not keep the
// run from ending (ADR 0030 §4).
func TestReportRefusedByQueue(t *testing.T) {
	t.Parallel()
	refuse := func(e *attemptEnv) {
		e.notify.failKind(notify.KindReport, &notify.InvalidError{Reason: "too many recipients"})
	}
	for name, tt := range map[string]struct {
		svc    func(t *testing.T, e *attemptEnv) *investigations.RunService
		state  investigations.RunState
		reason investigations.EndReason
	}{
		"at the end": {
			func(t *testing.T, e *attemptEnv) *investigations.RunService { return e.service(t, reporter()) },
			investigations.RunReported, "",
		},
		"at the check": {
			func(t *testing.T, e *attemptEnv) *investigations.RunService { return e.noInvestigator(t) },
			investigations.RunFailed, investigations.ReasonInvestigatorOff,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			refuse(e)
			_, run := e.openWithRun(t, "refused", "Disk full")
			svc := tt.svc(t, e)
			for attempt := 1; attempt <= 2; attempt++ { // the second finds the run final
				if err := handle(t.Context(), svc, run, attempt); err != nil {
					t.Fatalf("handle, attempt %d: %v", attempt, err)
				}
			}
			wantFinal(t, e.mustRun(t, run.ID), tt.state, tt.reason)
			e.wantNoReport(t)
			lines := e.endLines(t, msgReportNotQueued)
			if len(lines) != 1 {
				t.Fatalf("warnings = %v, want one", lines)
			}
			wantLine(t, lines[0], "WARN", msgReportNotQueued,
				map[string]any{"investigation_id": float64(run.InvestigationID), "run_id": float64(run.ID)})
			if ended := e.endLines(t, msgRunEnded); len(ended) != 1 {
				t.Errorf("run ended lines = %v, want one", ended)
			}
		})
	}

	t.Run("in the hook", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		refuse(e)
		_, run := e.openWithRun(t, "refused-hook", "Disk full")
		before := e.logs.String()
		if err := e.hookOf(t, run, jobs.ReasonFailed); err != nil {
			t.Fatalf("hook: %v", err)
		}
		wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonInvestigatorFailed)
		e.wantNoReport(t)
		if after := e.logs.String(); after != before {
			t.Errorf("the hook logged:\n%s", strings.TrimPrefix(after, before))
		}
	})
}

// flakyDeliveries is a DeliveryRepository whose InsertDelivery fails while
// broken.
type flakyDeliveries struct {
	investigations.DeliveryRepository
	broken bool
}

func (f *flakyDeliveries) InsertDelivery(ctx context.Context, d investigations.NewDelivery) error {
	if f.broken {
		return errors.New("investigations test: insert delivery failed")
	}
	return f.DeliveryRepository.InsertDelivery(ctx, d)
}

// reportFailures are the store errors that keep a run from ending: each
// breaks one step of the send and returns what mends it.
var reportFailures = map[string]func(e *attemptEnv, d *flakyDeliveries) (mend func()){
	"Queue": func(e *attemptEnv, _ *flakyDeliveries) func() {
		e.notify.failKind(notify.KindReport, errors.New("notify: store notification: disk I/O error"))
		return func() { e.notify.failKind(notify.KindReport, nil) }
	},
	"NameAndRecipients": func(e *attemptEnv, _ *flakyDeliveries) func() {
		e.projects.fail(errors.New("projects: lookup failed"))
		return func() { e.projects.fail(nil) }
	},
	"InsertDelivery": func(_ *attemptEnv, d *flakyDeliveries) func() {
		d.broken = true
		return func() { d.broken = false }
	},
}

// wantQuietError fails the test unless err is an error whose text holds no
// title, project name or recipient of e.
func (e *attemptEnv) wantQuietError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("got no error, want the failed Write's")
	}
	for _, s := range []string{"Disk full", "Checkout", "oncall", "lead", "@"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error %q holds %q", err, s)
		}
	}
}

func TestReportQueueFailureKeepsRunOpen(t *testing.T) {
	t.Parallel()
	for name, fail := range reportFailures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "end-fails", "Disk full")
			d := &flakyDeliveries{DeliveryRepository: e.st}
			mend := fail(e, d)
			svc := e.service(t, reporter(), func(deps *investigations.RunServiceDeps) { deps.Deliveries = d })

			e.wantQuietError(t, handle(t.Context(), svc, run, 1))
			if got := e.mustRun(t, run.ID); got.State != investigations.RunInvestigating || got.FinishedAt != nil {
				t.Errorf("run = %s, want still investigating", got.State)
			}
			e.wantNoReport(t)
			if l := e.endLines(t, msgRunEnded); len(l) != 0 {
				t.Errorf("run ended lines = %v, want none", l)
			}

			mend()
			if err := handle(t.Context(), svc, run, 2); err != nil {
				t.Fatalf("handle, attempt 2: %v", err)
			}
			wantFinal(t, e.mustRun(t, run.ID), investigations.RunReported, "")
			e.wantOneReport(t, run.ID)
		})
	}
}

func TestReportQueueFailureAtCheck(t *testing.T) {
	t.Parallel()
	for name, fail := range reportFailures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "check-fails", "Disk full")
			d := &flakyDeliveries{DeliveryRepository: e.st}
			mend := fail(e, d)
			svc := e.noInvestigator(t, func(deps *investigations.RunServiceDeps) { deps.Deliveries = d })

			err := handle(t.Context(), svc, run, 1)
			e.wantQuietError(t, err)
			if isPermanentErr(err) {
				t.Errorf("handle = %v, want an error that is retried", err)
			}
			if got := e.mustRun(t, run.ID); got.State != investigations.RunQueued || got.FinishedAt != nil {
				t.Errorf("run = %s, want still queued", got.State)
			}
			e.wantNoReport(t)
			if l := e.logs.String(); strings.Contains(l, msgRunEnded) || strings.Contains(l, msgReportNotQueued) {
				t.Errorf("a failed Write logged:\n%s", l)
			}

			mend()
			if err := handle(t.Context(), svc, run, 2); err != nil {
				t.Fatalf("handle, attempt 2: %v", err)
			}
			wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonInvestigatorOff)
			e.wantOneReport(t, run.ID)
		})
	}
}

func TestReportQueueFailureInHook(t *testing.T) {
	t.Parallel()
	for name, fail := range reportFailures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "hook-fails", "Disk full")
			d := &flakyDeliveries{DeliveryRepository: e.st}
			mend := fail(e, d)
			// hook runs the hook of e.svc.
			e.svc = e.service(t, reporter(), func(deps *investigations.RunServiceDeps) { deps.Deliveries = d })

			e.wantQuietError(t, e.hookOf(t, run, jobs.ReasonFailed))
			if got := e.mustRun(t, run.ID); got.State != investigations.RunQueued || got.FinishedAt != nil {
				t.Errorf("run = %s, want still queued", got.State)
			}
			e.wantNoReport(t)

			mend()
			if err := e.hookOf(t, run, jobs.ReasonFailed); err != nil {
				t.Fatalf("second hook: %v", err)
			}
			wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonInvestigatorFailed)
			e.wantOneReport(t, run.ID)
		})
	}
}

// noInvestigations is a Repository that finds no investigation.
type noInvestigations struct{ investigations.Repository }

func (noInvestigations) Get(context.Context, int64) (investigations.Investigation, bool, error) {
	return investigations.Investigation{}, false, nil
}

// TestReportWithoutInvestigation: a run whose investigation is missing, which
// its foreign key rules out, does not end, and is not given up either.
func TestReportWithoutInvestigation(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "gone", "Disk full")
	svc := e.noInvestigator(t, func(d *investigations.RunServiceDeps) {
		d.Investigations = noInvestigations{Repository: e.st}
	})
	err := handle(t.Context(), svc, run, 1)
	e.wantQuietError(t, err)
	if isPermanentErr(err) || !strings.Contains(err.Error(), "the run's investigation is gone") {
		t.Errorf("handle = %v, want the fixed text, retried", err)
	}
	if got := e.mustRun(t, run.ID); got.State != investigations.RunQueued {
		t.Errorf("run = %s, want still queued", got.State)
	}
	e.wantNoReport(t)
}
