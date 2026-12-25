package investigations_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// resender is the member who resends a report in these tests.
const resender = "resender@example.com"

// msgReportResent is the info line of ADR 0030 §6.
const msgReportResent = "investigations: report resent"

// The configured channels of these tests.
var (
	emailTarget = notify.ChannelTarget{Channel: notify.Email, Target: "smtp.example.test:587 · ops@example.test"}
	chatTarget  = notify.ChannelTarget{Channel: notify.Chat, Target: "space AAAA"}
)

// endedRun is a run to store: how it ended, with summary "" for none. An
// open state is stored without an end.
type endedRun struct {
	state   investigations.RunState
	reason  investigations.EndReason
	summary string
}

var (
	reportedRun = endedRun{investigations.RunReported, "", "The log volume filled."}
	failedRun   = endedRun{investigations.RunFailed, investigations.ReasonInvestigatorFailed, ""}
	skippedRun  = endedRun{investigations.RunSkipped, investigations.ReasonQueueFull, ""}
	queuedRun   = endedRun{state: investigations.RunQueued}
	workingRun  = endedRun{state: investigations.RunInvestigating}
)

// openWithRuns opens investigation name with runs, numbered from 1, and
// returns its id. The runs are stored directly: they have no job, no
// delivery and no log line.
func (e *runEnv) openWithRuns(t *testing.T, name string, runs ...endedRun) int64 {
	t.Helper()
	inv, eventID := e.openInvestigation(t, newInv(name, "Disk full"))
	e.write(t, func(ctx context.Context) error {
		for _, r := range runs {
			run, err := e.st.InsertRun(ctx, investigations.NewRun{
				InvestigationID: inv.ID, AlertEventID: eventID, Origin: investigations.OriginAlert, At: runT0,
			})
			if err != nil {
				return err
			}
			var ok bool
			switch r.state {
			case investigations.RunQueued:
				continue
			case investigations.RunInvestigating:
				ok, err = e.st.Start(ctx, run.ID, runT0)
			default:
				report := investigations.Report{Summary: r.summary}
				if r.summary != "" {
					report.Finding, report.Fix, report.FixKind = findingSentinel, fixSentinel, investigations.FixText
				}
				ok, err = e.st.Finish(ctx, run.ID, investigations.Finish{
					State: r.state, Reason: r.reason, At: runT0, Report: &report,
				})
			}
			if err == nil && !ok {
				err = errors.New("the run did not change its state")
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	return inv.ID
}

// runByNumber reads run number of investigation invID.
func (e *runEnv) runByNumber(t *testing.T, invID int64, number int) investigations.Run {
	t.Helper()
	r, ok, err := e.st.RunByNumber(t.Context(), invID, number)
	if err != nil || !ok {
		t.Fatalf("RunByNumber(%d, %d) = %v, %v", invID, number, ok, err)
	}
	return r
}

// addDelivery stores the automatic delivery of run runID with one chat send
// in state, and returns the send's id.
func (e *runEnv) addDelivery(t *testing.T, runID int64, state notify.State) int64 {
	t.Helper()
	var sendID int64
	e.write(t, func(ctx context.Context) error {
		id, err := e.notify.rows.InsertNotification(ctx, notify.Notification{Kind: notify.KindReport, Title: "Report: x"}, runT0)
		if err != nil {
			return err
		}
		if sendID, err = e.notify.rows.InsertSend(ctx, id, notify.Chat, nil, runT0); err != nil {
			return err
		}
		return e.st.InsertDelivery(ctx, investigations.NewDelivery{RunID: runID, NotificationID: id, At: runT0})
	})
	if state != notify.StateQueued {
		e.setSend(t, sendID, state)
	}
	return sendID
}

// setSend moves send id to state.
func (e *runEnv) setSend(t *testing.T, id int64, state notify.State) {
	t.Helper()
	e.write(t, func(ctx context.Context) error {
		ok, err := e.notify.rows.UpdateSend(ctx, notify.SendUpdate{ID: id, State: state, Attempts: 1, At: runT0})
		if err == nil && !ok {
			err = errors.New("the send was not updated")
		}
		return err
	})
}

// changed returns a service on e's deps after change.
func (e *runEnv) changed(t *testing.T, change func(d *investigations.RunServiceDeps)) *investigations.RunService {
	t.Helper()
	d := e.deps()
	change(&d)
	svc, err := investigations.NewRunService(d)
	if err != nil {
		t.Fatalf("NewRunService: %v", err)
	}
	return svc
}

// onChannels is a service on e with only channels configured.
func (e *runEnv) onChannels(t *testing.T, channels ...notify.ChannelTarget) *investigations.RunService {
	t.Helper()
	return e.changed(t, func(d *investigations.RunServiceDeps) { d.Channels = channels })
}

// wantUnsent runs resend and fails the test unless it stores no notification
// and no delivery, logs nothing and returns no run. It returns the error,
// whose text it checks for an email, a title and a project's name.
func (e *runEnv) wantUnsent(t *testing.T, resend func() (investigations.Run, error)) error {
	t.Helper()
	deliveries, reports, logs := e.deliveries(t), e.storedReports(t), e.logs.String()
	run, err := resend()
	if err == nil {
		t.Fatal("Resend = nil, want an error")
	}
	if !reflect.DeepEqual(run, investigations.Run{}) {
		t.Errorf("run = %+v, want none", run)
	}
	for _, s := range []string{"@", "Disk full", "Checkout"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error %q holds %q", err, s)
		}
	}
	if got := e.deliveries(t); !slices.Equal(got, deliveries) {
		t.Errorf("deliveries = %+v, want still %+v", got, deliveries)
	}
	if got := e.storedReports(t); got != reports {
		t.Errorf("stored report notifications = %d, want still %d", got, reports)
	}
	if got := e.logs.String(); got != logs {
		t.Errorf("Resend logged:\n%s", strings.TrimPrefix(got, logs))
	}
	return err
}

// resendRefusals are the errors a caller of Resend tells apart.
var resendRefusals = []error{
	investigations.ErrNotFound, investigations.ErrNotResendable,
	investigations.ErrSendPending, investigations.ErrNoChannel,
}

// wantRefusal fails the test unless err matches want and no other refusal,
// nor ErrConflict; a nil want matches none.
func wantRefusal(t *testing.T, err, want error) {
	t.Helper()
	for _, r := range append(slices.Clone(resendRefusals), investigations.ErrConflict) {
		if errors.Is(err, r) != errors.Is(want, r) {
			t.Errorf("Resend = %v; matches %q = %v, want only %v", err, r, errors.Is(err, r), want)
		}
	}
}

func TestResend(t *testing.T) {
	t.Parallel()
	budgetRun := endedRun{investigations.RunFailed, investigations.ReasonBudgetTokens, "Partial finding: the budget is spent."}
	stoppedRun := endedRun{investigations.RunStopped, "", investigations.SummaryStopped}
	tests := []struct {
		name   string
		runs   []endedRun
		number int
		title  string
	}{
		{"reported", []endedRun{reportedRun}, 1, "Report: Disk full"},
		{"the later of two reports", []endedRun{reportedRun, reportedRun}, 2, "Report: Disk full"},
		{"failed with a summary", []endedRun{reportedRun, budgetRun}, 2, "Investigation failed: Disk full"},
		{"stopped with a summary", []endedRun{reportedRun, stoppedRun}, 2, "Investigation stopped: Disk full"},
		{"past a failed run with no summary", []endedRun{reportedRun, failedRun}, 1, "Report: Disk full"},
		{"past a skipped run", []endedRun{reportedRun, skippedRun}, 1, "Report: Disk full"},
		{"past a queued run", []endedRun{reportedRun, queuedRun}, 1, "Report: Disk full"},
		{"past an investigating run", []endedRun{reportedRun, workingRun}, 1, "Report: Disk full"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newRunEnv(t)
			e.openWithRuns(t, "another", reportedRun) // so the ids and the numbers differ
			invID := e.openWithRuns(t, "resend", tt.runs...)
			before := e.runByNumber(t, invID, tt.number)
			at := runT0.Add(time.Hour)
			e.clock.set(at)

			got, err := e.svc.Resend(t.Context(), invID, tt.number, resender)
			if err != nil {
				t.Fatalf("Resend: %v", err)
			}

			if !reflect.DeepEqual(got, before) {
				t.Errorf("run = %+v, want %+v", got, before)
			}
			if after := e.runByNumber(t, invID, tt.number); !reflect.DeepEqual(after, before) {
				t.Errorf("stored run = %+v, want unchanged %+v", after, before)
			}
			calls := e.notify.list()
			if len(calls) != 1 {
				t.Fatalf("notifications = %+v, want one", calls)
			}
			want := notify.Notification{Kind: notify.KindReport, Title: tt.title, Severity: "high", Project: "Checkout",
				Summary: before.Report.Summary, LinkPath: "/investigations/" + strconv.FormatInt(invID, 10), CreatedBy: resender}
			if calls[0].n != want {
				t.Errorf("notification = %+v,\nwant %+v", calls[0].n, want)
			}
			if !slices.Equal(calls[0].recipients, []string{"oncall@example.com", "lead@example.com"}) || !calls[0].inWrite {
				t.Errorf("recipients = %q in a Write %v, want the project's, in one", calls[0].recipients, calls[0].inWrite)
			}
			if r := e.projects.reads(); !slices.Equal(r, []bool{true}) {
				t.Errorf("reads of the recipients, in a Write = %v, want one, in one", r)
			}
			wantDeliveries := []storedDelivery{{runID: before.ID, kind: notify.KindReport,
				requestedBy: sql.NullString{String: resender, Valid: true}, at: at.UnixMilli()}}
			if d := e.deliveries(t); !slices.Equal(d, wantDeliveries) {
				t.Errorf("deliveries = %+v, want %+v", d, wantDeliveries)
			}
			lines := e.logs.lines(t)
			if len(lines) != 1 {
				t.Fatalf("log lines = %v, want one", lines)
			}
			wantLine(t, lines[0], "INFO", msgReportResent, map[string]any{
				"investigation_id": float64(invID), "run_id": float64(before.ID), "number": float64(tt.number),
			})
		})
	}
}

func TestResendRefused(t *testing.T) {
	t.Parallel()

	// Each case resends run number of an investigation with runs.
	for _, tt := range []struct {
		name   string
		runs   []endedRun
		number int
		want   error
	}{
		{"unknown run", []endedRun{reportedRun}, 2, investigations.ErrNotFound},
		{"no run", nil, 1, investigations.ErrNotFound},
		{"an older report", []endedRun{reportedRun, reportedRun}, 1, investigations.ErrNotResendable},
		{"a run with no summary", []endedRun{reportedRun, failedRun}, 2, investigations.ErrNotResendable},
		{"no run with a summary", []endedRun{failedRun}, 1, investigations.ErrNotResendable},
		{"a skipped run", []endedRun{reportedRun, skippedRun}, 2, investigations.ErrNotResendable},
		{"a queued run", []endedRun{reportedRun, queuedRun}, 2, investigations.ErrNotResendable},
		{"an investigating run", []endedRun{reportedRun, workingRun}, 2, investigations.ErrNotResendable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newRunEnv(t)
			e.openWithRuns(t, "another", reportedRun, reportedRun) // its run 2 is not this one's
			invID := e.openWithRuns(t, "refused", tt.runs...)
			err := e.wantUnsent(t, func() (investigations.Run, error) {
				return e.svc.Resend(t.Context(), invID, tt.number, resender)
			})
			wantRefusal(t, err, tt.want)
			if n := e.notify.list(); len(n) != 0 {
				t.Errorf("notifications = %+v, want none", n)
			}
		})
	}

	t.Run("unknown investigation", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		e.openWithRuns(t, "refused", reportedRun)
		wantRefusal(t, e.wantUnsent(t, func() (investigations.Run, error) {
			return e.svc.Resend(t.Context(), 987654, 1, resender)
		}), investigations.ErrNotFound)
	})

	t.Run("a run whose investigation is missing", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		invID := e.openWithRuns(t, "refused", reportedRun)
		svc := e.changed(t, func(d *investigations.RunServiceDeps) {
			d.Investigations = noInvestigations{Repository: e.st}
		})
		wantRefusal(t, e.wantUnsent(t, func() (investigations.Run, error) {
			return svc.Resend(t.Context(), invID, 1, resender)
		}), investigations.ErrNotFound)
	})

	for _, pending := range []notify.State{notify.StateQueued, notify.StateRetrying} {
		for _, final := range []notify.State{notify.StateSent, notify.StateFailed} {
			t.Run("a send "+string(pending)+", then "+string(final), func(t *testing.T) {
				t.Parallel()
				e := newRunEnv(t)
				invID := e.openWithRuns(t, "pending", reportedRun)
				run := e.runByNumber(t, invID, 1)
				send := e.addDelivery(t, run.ID, pending)
				resend := func() (investigations.Run, error) { return e.svc.Resend(t.Context(), invID, 1, resender) }

				wantRefusal(t, e.wantUnsent(t, resend), investigations.ErrSendPending)

				e.setSend(t, send, final)
				if _, err := resend(); err != nil {
					t.Fatalf("Resend after the send is %s: %v", final, err)
				}
				if d := e.deliveries(t); len(d) != 2 || d[1].requestedBy.String != resender {
					t.Errorf("deliveries = %+v, want the automatic one and the resend", d)
				}
			})
		}
	}

	t.Run("no channel", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		invID := e.openWithRuns(t, "channels", reportedRun)
		wantRefusal(t, e.wantUnsent(t, func() (investigations.Run, error) {
			return e.onChannels(t).Resend(t.Context(), invID, 1, resender)
		}), investigations.ErrNoChannel)
	})

	t.Run("email only, no recipients", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		e.projects.recipients = nil
		invID := e.openWithRuns(t, "channels", reportedRun)
		wantRefusal(t, e.wantUnsent(t, func() (investigations.Run, error) {
			return e.onChannels(t, emailTarget).Resend(t.Context(), invID, 1, resender)
		}), investigations.ErrNoChannel)
	})

	for name, tt := range map[string]struct {
		channel    notify.ChannelTarget
		recipients []string
	}{
		"chat only, no recipients passes":     {chatTarget, nil},
		"email only, with a recipient passes": {emailTarget, []string{"oncall@example.com"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newRunEnv(t)
			e.projects.recipients = tt.recipients
			invID := e.openWithRuns(t, "channels", reportedRun)
			if _, err := e.onChannels(t, tt.channel).Resend(t.Context(), invID, 1, resender); err != nil {
				t.Fatalf("Resend: %v", err)
			}
			if n := e.notify.list(); len(n) != 1 || !slices.Equal(n[0].recipients, tt.recipients) {
				t.Errorf("notifications = %+v, want one to %q", n, tt.recipients)
			}
		})
	}

	// With several reasons to refuse, the first check names it.
	t.Run("order of the checks", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		invID := e.openWithRuns(t, "order", reportedRun, reportedRun)
		for number := 1; number <= 2; number++ {
			e.addDelivery(t, e.runByNumber(t, invID, number).ID, notify.StateQueued)
		}
		svc := e.onChannels(t)
		for number, want := range map[int]error{
			1: investigations.ErrNotResendable, 2: investigations.ErrSendPending, 3: investigations.ErrNotFound,
		} {
			wantRefusal(t, e.wantUnsent(t, func() (investigations.Run, error) {
				return svc.Resend(t.Context(), invID, number, resender)
			}), want)
		}
	})
}

// TestResendNoEmail: a resend with no member would be stored as the
// automatic send.
func TestResendNoEmail(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	invID := e.openWithRuns(t, "no-email", reportedRun)
	tx := &countingTx{Transactor: e.db}
	svc := e.changed(t, func(d *investigations.RunServiceDeps) { d.Tx = tx })
	wantRefusal(t, e.wantUnsent(t, func() (investigations.Run, error) {
		return svc.Resend(t.Context(), invID, 1, "")
	}), nil)
	if n := tx.n.Load(); n != 0 {
		t.Errorf("Writes = %d, want none", n)
	}
}

// TestResendQueueError: a resend that cannot be queued is a fault, not a
// refusal, and leaves nothing behind.
func TestResendQueueError(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(e *runEnv, d *flakyDeliveries){
		"Queue refuses the values": func(e *runEnv, _ *flakyDeliveries) {
			e.notify.failKind(notify.KindReport, &notify.InvalidError{Reason: "too many recipients"})
		},
		"Queue fails": func(e *runEnv, _ *flakyDeliveries) {
			e.notify.failKind(notify.KindReport, errors.New("notify: store notification: disk I/O error"))
		},
		"NameAndRecipients fails": func(e *runEnv, _ *flakyDeliveries) {
			e.projects.fail(errors.New("projects: lookup failed"))
		},
		"InsertDelivery fails": func(_ *runEnv, d *flakyDeliveries) { d.broken = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newRunEnv(t)
			invID := e.openWithRuns(t, "queue-error", reportedRun)
			d := &flakyDeliveries{DeliveryRepository: e.st}
			fail(e, d)
			svc := e.changed(t, func(deps *investigations.RunServiceDeps) { deps.Deliveries = d })
			wantRefusal(t, e.wantUnsent(t, func() (investigations.Run, error) {
				return svc.Resend(t.Context(), invID, 1, resender)
			}), nil)
			e.wantNoReport(t)
		})
	}
}
