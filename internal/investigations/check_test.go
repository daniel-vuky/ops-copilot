package investigations_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/investigatortest"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// The log messages of ADR 0029 decisions 6 and 8.
const (
	msgInvestigatorReady    = "investigations: investigator ready"
	msgInvestigatorDisabled = "investigations: investigator disabled"
	msgNoticeNotQueued      = "investigations: admin notice not queued"
	msgCheckPanicked        = "investigations: the investigator's check panicked"
)

// The texts of ADR 0029 decision 8.
const (
	disabledTitle   = "Investigations are disabled"
	disabledSummary = "Alerts are still received, but not investigated, until Ops Copilot restarts and its check of " +
		"the Claude CLI passes. Reason: "
	credentialTitle   = "The Claude CLI must sign in again" //nolint:gosec // G101: a notice title, not a credential
	credentialSummary = "The Claude CLI has no working credential, so investigations fail. " +
		"An admin must sign it in, as the deployment notes describe. No restart is needed."
)

// disabledReasons are the reasons of ADR 0029 decision 8 with their texts.
var disabledReasons = map[investigations.CheckReason]string{
	"lock_broken":     "the CLI did not keep to the read-only tools, or is not the pinned version",
	"runs_as_root":    "the process runs as root",
	"root_writable":   "the root file system is writable; run the installer again, then recreate the container",
	"cli_not_started": "the CLI did not start, or did not reach the internal tools",
}

// testAdmins are the ADMIN_EMAILS of these tests.
var testAdmins = []string{"admin@example.test", "second@example.test"}

func withAdmins(d *investigations.RunServiceDeps) { d.Admins = testAdmins }

// errSentinel is a failure whose text must reach no log line and no notice.
var errSentinel = errors.New("ERRORSENTINEL")

// checkedInvestigator is an Investigator with a start-up check.
type checkedInvestigator struct {
	investigations.Investigator
	check func(ctx context.Context, req investigations.Request) error
}

func (c *checkedInvestigator) Check(ctx context.Context, req investigations.Request) error {
	return c.check(ctx, req)
}

// reporter is an Investigator that reports at its first answer.
func reporter() investigations.Investigator {
	return investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: reportJSON("s", "f", "", ""), Usage: investigations.Usage{Output: 1}},
	}})
}

// countingTx counts the Writes that go through it.
type countingTx struct {
	store.Transactor
	n atomic.Int64
}

func (c *countingTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	c.n.Add(1)
	return c.Transactor.Write(ctx, fn)
}

// runCheck starts CheckInvestigator. stop ends its context and returns what
// it returned; returned reports whether it has. Call it in a synctest
// bubble.
func runCheck(t *testing.T, svc *investigations.RunService) (stop func() error, returned func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	errc := make(chan error, 1)
	go func() { errc <- svc.CheckInvestigator(ctx) }()
	stop = func() error {
		cancel()
		return <-errc
	}
	return stop, func() bool { return len(errc) > 0 }
}

// checkLines returns the lines the check and the notices logged.
func (e *attemptEnv) checkLines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range e.logs.lines(t) {
		switch l["msg"] {
		case msgInvestigatorReady, msgInvestigatorDisabled, msgNoticeNotQueued:
			out = append(out, l)
		}
	}
	return out
}

// wantLine fails the test unless l is msg at level with exactly the
// attributes attrs.
func wantLine(t *testing.T, l map[string]any, level, msg string, attrs map[string]any) {
	t.Helper()
	if l["level"] != level || l["msg"] != msg || len(l) != 3+len(attrs) { // and time
		t.Errorf("log line = %v, want %s %q with only %v", l, level, msg, attrs)
	}
	for k, v := range attrs {
		if l[k] != v {
			t.Errorf("log %s = %v, want %v", k, l[k], v)
		}
	}
}

// wantState fails the test unless svc's investigator is in state want.
func wantState(t *testing.T, svc *investigations.RunService, want investigations.InvestigatorState) {
	t.Helper()
	if got := svc.InvestigatorState(); got != want {
		t.Errorf("InvestigatorState = %q, want %q", got, want)
	}
}

// wantNotice fails the test unless q is a notice to the admins with title
// and summary, queued in a Write, which the sanitiser leaves as it is.
func wantNotice(t *testing.T, q queuedNotification, title, summary string) {
	t.Helper()
	want := notify.Notification{Kind: notify.KindAdmin, Title: title, Summary: summary, LinkPath: "/settings"}
	if q.n != want || !slices.Equal(q.recipients, testAdmins) || !q.inWrite {
		t.Errorf("notice = %+v to %q in a Write %v, want %+v to the admins in one", q.n, q.recipients, q.inWrite, want)
	}
	m, err := notify.Prepare(q.n, "https://ops.example.test")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if (m != notify.Message{Title: title, Summary: summary, Link: "https://ops.example.test/settings"}) {
		t.Errorf("sanitised notice = %+v, want it unchanged", m)
	}
}

func wantDisabledNotice(t *testing.T, calls []queuedNotification, reason investigations.CheckReason) {
	t.Helper()
	if len(calls) != 1 {
		t.Fatalf("notices = %+v, want one", calls)
	}
	wantNotice(t, calls[0], disabledTitle, disabledSummary+disabledReasons[reason]+".")
}

func TestCheckErrorIsPermanent(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("wrapped: %w", &investigations.CheckError{Reason: investigations.CheckRunsAsRoot})
	if !errors.Is(err, investigations.ErrPermanent) {
		t.Error("a CheckError does not wrap ErrPermanent")
	}
	if a, b := (&investigations.CheckError{Reason: "a"}).Error(), (&investigations.CheckError{Reason: "b"}).Error(); a != b {
		t.Errorf("texts %q and %q, want one fixed text", a, b)
	}
}

func TestInvestigatorState(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	tests := []struct {
		name string
		inv  investigations.Investigator
		want investigations.InvestigatorState
	}{
		{"no adapter", nil, "off"},
		{"no check", reporter(), "ready"},
		{"with a check", &checkedInvestigator{Investigator: reporter()}, "checking"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			wantState(t, e.service(t, tt.inv), tt.want)
		})
	}
}

// TestCheckWithoutChecker: with nothing to check the process only waits.
func TestCheckWithoutChecker(t *testing.T) {
	t.Parallel()
	for name, inv := range map[string]investigations.Investigator{"no adapter": nil, "no check": reporter()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newAttemptEnv(t)
				svc := e.service(t, inv, withAdmins)
				before := svc.InvestigatorState()
				stop, returned := runCheck(t, svc)
				time.Sleep(time.Hour)
				synctest.Wait()
				if returned() {
					t.Fatal("CheckInvestigator returned before its context ended")
				}
				if err := stop(); err != nil {
					t.Errorf("CheckInvestigator = %v, want nil", err)
				}
				wantState(t, svc, before)
				if l, n := e.checkLines(t), e.notify.list(); len(l) != 0 || len(n) != 0 {
					t.Errorf("lines %v, notices %v; want none", l, n)
				}
			})
		})
	}
}

func TestCheckPasses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newAttemptEnv(t)
		var reqs []investigations.Request
		svc := e.service(t, &checkedInvestigator{Investigator: reporter(),
			check: func(_ context.Context, req investigations.Request) error {
				reqs = append(reqs, req)
				if req.Run == nil {
					t.Error("no run")
				} else if closed(req.Run.Done()) {
					t.Error("the run has ended during the check")
				}
				return nil
			}}, withAdmins)
		stop, returned := runCheck(t, svc)
		time.Sleep(time.Hour)
		synctest.Wait()

		wantState(t, svc, "ready")
		if returned() {
			t.Fatal("CheckInvestigator returned before its context ended")
		}
		if len(reqs) != 1 {
			t.Fatalf("Check calls = %d, want 1", len(reqs))
		}
		req := reqs[0]
		if req.Run.Info() != (investigator.RunInfo{}) || !closed(req.Run.Done()) {
			t.Errorf("run = %+v, ended %v; want the zero info, and ended", req.Run.Info(), closed(req.Run.Done()))
		}
		if req.Tools != e.h.Tools || req.Model != "claude-opus-5-5" || req.System != investigations.SystemPrompt ||
			req.Prompt == "" || strings.Contains(req.Prompt, "@") ||
			req.Limits != (investigations.Limits{}) || req.Turn != nil {
			t.Errorf("request = %+v, want the tools, model, system and a prompt, no limits and no Turn", req)
		}
		if err := stop(); err != nil {
			t.Errorf("CheckInvestigator = %v, want nil", err)
		}
		lines := e.checkLines(t)
		if len(lines) != 1 {
			t.Fatalf("lines = %v, want one", lines)
		}
		wantLine(t, lines[0], "INFO", msgInvestigatorReady, nil)
		if n := e.notify.list(); len(n) != 0 {
			t.Errorf("notices = %+v, want none", n)
		}
	})
}

// closed reports whether ch is closed.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestCheckTries(t *testing.T) {
	t.Parallel()
	const pause, timeout = 50 * time.Millisecond, 200 * time.Millisecond
	fails := func(errs ...error) func(int, context.Context) error {
		return func(n int, _ context.Context) error {
			if n > len(errs) {
				return nil
			}
			return errs[n-1]
		}
	}
	broken := func(r investigations.CheckReason) error {
		return fmt.Errorf("wrapped: %w", &investigations.CheckError{Reason: r})
	}
	tests := []struct {
		name string
		// check is the n-th call, from 1.
		check func(n int, ctx context.Context) error
		calls int
		// reason is why it ends disabled, "" when it ends ready.
		reason investigations.CheckReason
		took   time.Duration
		// panics is how many of the calls panic.
		panics int
	}{
		{"two errors, then nil", fails(errSentinel, errSentinel), 3, "", 2 * pause, 0},
		{"three errors", fails(errSentinel, errSentinel, errSentinel), 3, "cli_not_started", 2 * pause, 0},
		{"lock broken", fails(broken("lock_broken")), 1, "lock_broken", 0, 0},
		{"runs as root", fails(broken("runs_as_root")), 1, "runs_as_root", 0, 0},
		{"root writable", fails(broken("root_writable")), 1, "root_writable", 0, 0},
		{"not started", fails(broken("cli_not_started")), 1, "cli_not_started", 0, 0},
		{"lock broken at the second try", fails(errSentinel, broken("lock_broken")), 2, "lock_broken", pause, 0},
		{"another permanent error", fails(investigations.ErrPermanent), 1, "cli_not_started", 0, 0},
		{"a reason nobody knows", fails(broken("REASONSENTINEL")), 1, "cli_not_started", 0, 0},
		{"hangs until its context ends", func(_ int, ctx context.Context) error {
			<-ctx.Done()
			return errSentinel
		}, 3, "cli_not_started", 3*timeout + 2*pause, 0},
		{"panics once", func(n int, _ context.Context) error {
			if n == 1 {
				panic("PANICSENTINEL")
			}
			return nil
		}, 2, "", pause, 1},
		{"panics always", func(int, context.Context) error { panic("PANICSENTINEL") }, 3, "cli_not_started", 2 * pause, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newAttemptEnv(t)
				var (
					runs     []*investigator.Run
					inFlight int
					last     time.Time
				)
				start := time.Now()
				svc := e.service(t, &checkedInvestigator{Investigator: reporter(),
					check: func(ctx context.Context, req investigations.Request) error {
						if inFlight++; inFlight != 1 {
							t.Error("a try started while another one ran")
						}
						defer func() { inFlight--; last = time.Now() }()
						if _, err := req.Run.IssueToken(); err != nil {
							t.Errorf("IssueToken: %v", err)
						}
						for _, r := range runs {
							if !closed(r.Done()) {
								t.Error("the run of an earlier try is still open")
							}
						}
						runs = append(runs, req.Run)
						return tt.check(len(runs), ctx)
					}}, withAdmins)
				svc.SetCheckTimingsForTest(pause, timeout)
				stop, _ := runCheck(t, svc)
				time.Sleep(time.Hour)
				synctest.Wait()

				if len(runs) != tt.calls || last.Sub(start) != tt.took {
					t.Errorf("Check calls = %d in %v, want %d in %v", len(runs), last.Sub(start), tt.calls, tt.took)
				}
				if err := stop(); err != nil {
					t.Errorf("CheckInvestigator = %v, want nil", err)
				}
				lines := e.checkLines(t)
				if len(lines) != 1 {
					t.Fatalf("lines = %v, want one", lines)
				}
				if tt.reason == "" {
					wantState(t, svc, "ready")
					wantLine(t, lines[0], "INFO", msgInvestigatorReady, nil)
				} else {
					wantState(t, svc, "disabled")
					wantLine(t, lines[0], "WARN", msgInvestigatorDisabled, map[string]any{"reason": string(tt.reason)})
					wantDisabledNotice(t, e.notify.list(), tt.reason)
				}
				panicked := e.endLines(t, msgCheckPanicked)
				if len(panicked) != tt.panics {
					t.Errorf("panic lines = %v, want %d", panicked, tt.panics)
				}
				for _, l := range panicked {
					wantLine(t, l, "ERROR", msgCheckPanicked, map[string]any{"cause": "string"})
				}
				if all := e.logs.String(); strings.Contains(all, "SENTINEL") {
					t.Errorf("the log holds the text of an error or a panic: %s", all)
				}
			})
		})
	}
}

// TestCheckTimings pins the constants of ADR 0029 decision 6: 3 tries of
// 20 s, 5 s apart.
func TestCheckTimings(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newAttemptEnv(t)
		start := time.Now()
		var began []time.Duration
		svc := e.service(t, &checkedInvestigator{Investigator: reporter(),
			check: func(ctx context.Context, _ investigations.Request) error {
				began = append(began, time.Since(start))
				<-ctx.Done()
				return context.Cause(ctx)
			}})
		stop, _ := runCheck(t, svc)
		time.Sleep(70*time.Second - time.Nanosecond)
		synctest.Wait()
		wantState(t, svc, "checking")
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		wantState(t, svc, "disabled")
		if want := []time.Duration{0, 25 * time.Second, 50 * time.Second}; !slices.Equal(began, want) {
			t.Errorf("tries began at %v, want %v", began, want)
		}
		if err := stop(); err != nil {
			t.Errorf("CheckInvestigator = %v, want nil", err)
		}
	})
}

func TestCheckDisabledNotifiesAdmins(t *testing.T) {
	t.Parallel()
	for reason := range disabledReasons {
		for _, failing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, queue fails %v", reason, failing), func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					e := newAttemptEnv(t)
					if failing {
						e.notify.fail(errSentinel)
					}
					tx := &countingTx{Transactor: e.db}
					svc := e.service(t, &checkedInvestigator{Investigator: reporter(),
						check: func(context.Context, investigations.Request) error {
							return &investigations.CheckError{Reason: reason}
						}}, withAdmins, func(d *investigations.RunServiceDeps) { d.Tx = tx })
					stop, _ := runCheck(t, svc)
					time.Sleep(time.Hour)
					synctest.Wait()
					if err := stop(); err != nil {
						t.Errorf("CheckInvestigator = %v, want nil", err)
					}

					wantState(t, svc, "disabled")
					wantDisabledNotice(t, e.notify.list(), reason)
					if n := tx.n.Load(); n != 1 {
						t.Errorf("Writes = %d, want 1", n)
					}
					lines := e.checkLines(t)
					want := 1
					if failing {
						want = 2
					}
					if len(lines) != want {
						t.Fatalf("lines = %v, want %d", lines, want)
					}
					wantLine(t, lines[0], "WARN", msgInvestigatorDisabled, map[string]any{"reason": string(reason)})
					if failing {
						wantLine(t, lines[1], "WARN", msgNoticeNotQueued, map[string]any{"notice": "disabled"})
					}
				})
			})
		}
	}
}

func TestCheckCutOffByShutdown(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		after time.Duration
		check func(ctx context.Context) error
		calls int
	}{
		{"during a try", 10 * time.Second, func(ctx context.Context) error {
			<-ctx.Done()
			return context.Cause(ctx)
		}, 1},
		// What a killed CLI looks like must not count either.
		{"during a try, with a permanent error", 10 * time.Second, func(ctx context.Context) error {
			<-ctx.Done()
			return &investigations.CheckError{Reason: investigations.CheckLockBroken}
		}, 1},
		{"during the last try", 55 * time.Second, func(ctx context.Context) error {
			<-ctx.Done()
			return context.Cause(ctx)
		}, 3},
		{"during a pause", 7 * time.Second, func(context.Context) error { return errSentinel }, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newAttemptEnv(t)
				calls := 0
				svc := e.service(t, &checkedInvestigator{Investigator: reporter(),
					check: func(ctx context.Context, _ investigations.Request) error {
						calls++
						return tt.check(ctx)
					}}, withAdmins)
				stop, _ := runCheck(t, svc)
				time.Sleep(tt.after)
				synctest.Wait()
				begin := time.Now()
				if err := stop(); err != nil {
					t.Errorf("CheckInvestigator = %v, want nil", err)
				}
				if d := time.Since(begin); d != 0 {
					t.Errorf("CheckInvestigator returned %v after its context ended, want at once", d)
				}
				wantState(t, svc, "checking")
				if calls != tt.calls {
					t.Errorf("Check calls = %d, want %d", calls, tt.calls)
				}
				if l, n := e.checkLines(t), e.notify.list(); len(l) != 0 || len(n) != 0 {
					t.Errorf("lines %v, notices %+v; want none", l, n)
				}
			})
		})
	}
}

func TestBrokenLockOnARunDisables(t *testing.T) {
	t.Parallel()
	errLock := fmt.Errorf("wrapped: %w", &investigations.CheckError{Reason: investigations.CheckLockBroken})

	// check verifies what every case ends with.
	check := func(t *testing.T, e *attemptEnv, svc *investigations.RunService) {
		t.Helper()
		wantState(t, svc, "disabled")
		wantDisabledNotice(t, e.notify.ofKind(notify.KindAdmin), "lock_broken")
		lines := e.checkLines(t)
		if len(lines) != 1 {
			t.Fatalf("lines = %v, want one", lines)
		}
		wantLine(t, lines[0], "WARN", msgInvestigatorDisabled, map[string]any{"reason": "lock_broken"})
	}

	t.Run("the next run finds it off", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, first := e.openWithRun(t, "lock-first", "Disk full")
		_, next := e.openWithRun(t, "lock-next", "Disk full")
		var calls atomic.Int64
		svc := e.service(t, investigatorFunc(func(context.Context, investigations.Request) (investigations.Outcome, error) {
			calls.Add(1)
			return investigations.Outcome{}, errLock
		}), withAdmins)
		var atNotice investigations.Run
		e.notify.onQueue = func() { atNotice = e.mustRun(t, first.ID) }
		if err := handle(t.Context(), svc, first, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		wantFinal(t, e.mustRun(t, first.ID), investigations.RunFailed, investigations.ReasonInvestigatorFailed)
		if !atNotice.State.Final() {
			t.Errorf("run = %s when the notice was queued, want its end committed", atNotice.State)
		}
		if err := handle(t.Context(), svc, next, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		wantFinal(t, e.mustRun(t, next.ID), investigations.RunFailed, investigations.ReasonInvestigatorOff)
		if n := calls.Load(); n != 1 {
			t.Errorf("Investigate calls = %d, want 1", n)
		}
		check(t, e, svc)
	})

	t.Run("two runs at once", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, a := e.openWithRun(t, "lock-a", "Disk full")
		_, b := e.openWithRun(t, "lock-b", "Disk full")
		svc := e.service(t, together(2, errLock), withAdmins)
		both(t, svc, a, b)
		for _, r := range []investigations.Run{a, b} {
			wantFinal(t, e.mustRun(t, r.ID), investigations.RunFailed, investigations.ReasonInvestigatorFailed)
		}
		check(t, e, svc)
	})

	t.Run("a run with a stop request", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "lock-stop", "Disk full")
		svc := e.service(t, investigatorFunc(func(context.Context, investigations.Request) (investigations.Outcome, error) {
			e.write(t, func(ctx context.Context) error {
				return e.st.RequestStop(ctx, run.ID, "member@example.test", runT0)
			})
			return investigations.Outcome{}, errLock
		}), withAdmins)
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		wantFinal(t, e.mustRun(t, run.ID), investigations.RunStopped, "")
		check(t, e, svc)
	})

	t.Run("the end Write fails", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "lock-end-fail", "Disk full")
		svc := e.service(t, together(1, errLock), withAdmins, func(d *investigations.RunServiceDeps) {
			d.Runs = &flakyRuns{RunRepository: e.st, failFinish: true}
		})
		if err := handle(t.Context(), svc, run, 1); err == nil {
			t.Fatal("handle = nil, want the end Write's error")
		}
		check(t, e, svc)
	})

	t.Run("the notice fails", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		e.notify.failKind(notify.KindAdmin, errSentinel)
		_, run := e.openWithRun(t, "lock-notice", "Disk full")
		svc := e.service(t, together(1, errLock), withAdmins)
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonInvestigatorFailed)
		wantState(t, svc, "disabled")
		lines := e.checkLines(t)
		if len(lines) != 2 {
			t.Fatalf("lines = %v, want two", lines)
		}
		wantLine(t, lines[1], "WARN", msgNoticeNotQueued, map[string]any{"notice": "disabled"})
	})

	t.Run("another permanent error disables nothing", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "lock-other", "Disk full")
		svc := e.service(t, together(1, investigations.ErrPermanent), withAdmins)
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		wantState(t, svc, "ready")
		if n := e.notify.ofKind(notify.KindAdmin); len(n) != 0 {
			t.Errorf("notices = %+v, want none", n)
		}
	})
}

// together is an Investigator whose calls fail with err, each once n of
// them have started.
func together(n int, err error) investigations.Investigator {
	var started sync.WaitGroup
	started.Add(n)
	return investigatorFunc(func(context.Context, investigations.Request) (investigations.Outcome, error) {
		started.Done()
		started.Wait()
		return investigations.Outcome{}, err
	})
}

// both runs the handler for a and b at once.
func both(t *testing.T, svc *investigations.RunService, a, b investigations.Run) {
	t.Helper()
	ea, eb := handleAsync(t.Context(), svc, a, 1), handleAsync(t.Context(), svc, b, 1)
	if err := errors.Join(await(t, ea), await(t, eb)); err != nil {
		t.Fatalf("handle: %v", err)
	}
}

func TestRunWaitsForCheck(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		err    error
		state  investigations.RunState
		reason investigations.EndReason
		ran    time.Duration
	}{
		{"ready", nil, investigations.RunReported, "", 3 * time.Second},
		{"disabled", &investigations.CheckError{Reason: investigations.CheckRunsAsRoot},
			investigations.RunFailed, investigations.ReasonInvestigatorOff, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newAttemptEnv(t)
				_, run := e.openWithRun(t, "wait-"+tt.name, "Disk full")
				tx := &countingTx{Transactor: e.db}
				release := make(chan struct{})
				inv := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
					time.Sleep(3 * time.Second)
					return reporter().Investigate(ctx, req)
				})
				svc := e.service(t, &checkedInvestigator{Investigator: inv,
					check: func(context.Context, investigations.Request) error {
						<-release
						return tt.err
					}}, withSystemClock, func(d *investigations.RunServiceDeps) { d.Tx = tx })
				stop, _ := runCheck(t, svc)
				errc := handleAsync(t.Context(), svc, run, 1)
				time.Sleep(15 * time.Second)
				synctest.Wait()
				if n := tx.n.Load(); n != 0 || len(errc) != 0 {
					t.Errorf("Writes = %d, returned %v while checking; want 0 and false", n, len(errc) != 0)
				}
				if got := e.mustRun(t, run.ID); got.State != investigations.RunQueued || got.StartedAt != nil {
					t.Errorf("run = %s started %v while checking, want queued", got.State, got.StartedAt)
				}

				close(release)
				if err := <-errc; err != nil {
					t.Fatalf("handle: %v", err)
				}
				got := e.mustRun(t, run.ID)
				wantFinal(t, got, tt.state, tt.reason)
				if got.Spend.Running != tt.ran {
					t.Errorf("running = %v, want %v: the wait does not count", got.Spend.Running, tt.ran)
				}
				if err := stop(); err != nil {
					t.Errorf("CheckInvestigator = %v, want nil", err)
				}
			})
		})
	}
}

// TestStopWhileChecking stops a waiting run through the real scheduler: the
// failure hook ends it, while the check still blocks.
func TestStopWhileChecking(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	inv, run := e.openWithRun(t, "stop-checking", "Disk full")
	tx := &countingTx{Transactor: e.db}
	sched := jobs.New(e.jobStore, e.db, jobs.Options{Clock: e.clock, Logger: slog.New(slog.DiscardHandler)})
	svc := e.service(t, &checkedInvestigator{Investigator: reporter(),
		check: func(ctx context.Context, _ investigations.Request) error {
			<-ctx.Done()
			return context.Cause(ctx)
		}}, withAdmins, func(d *investigations.RunServiceDeps) { d.Tx, d.Jobs = tx, sched })

	started, returned := make(chan struct{}), make(chan error, 1)
	kind := svc.Kind()
	inner := kind.Handler
	kind.Handler = func(ctx context.Context, job jobs.Job) error {
		close(started)
		err := inner(ctx, job)
		returned <- err
		return err
	}
	if err := sched.Register(kind); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := sched.Recover(t.Context()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() { _ = svc.CheckInvestigator(ctx) })
	wg.Go(func() { _ = sched.Run(ctx) })

	select {
	case <-started:
	case <-time.After(deadlockGuard):
		t.Fatal("the job did not start")
	}
	if _, err := svc.Stop(t.Context(), inv.ID, run.Number, stopper); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := await(t, returned); !errors.Is(err, jobs.ErrStopped) {
		t.Errorf("handler = %v, want ErrStopped", err)
	}
	deadline := time.Now().Add(deadlockGuard)
	for !e.mustRun(t, run.ID).State.Final() {
		if time.Now().After(deadline) {
			t.Fatal("the run did not end")
		}
		time.Sleep(time.Millisecond)
	}
	wantFinal(t, e.mustRun(t, run.ID), investigations.RunStopped, "")
	wantState(t, svc, "checking")
	if n := tx.n.Load(); n != 1 {
		t.Errorf("Writes of the service = %d, want only Stop's", n)
	}
}

func TestShutdownWhileChecking(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "shutdown-checking", "Disk full")
	tx := &countingTx{Transactor: e.db}
	svc := e.service(t, &checkedInvestigator{Investigator: reporter()},
		func(d *investigations.RunServiceDeps) { d.Tx = tx })
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	errc := handleAsync(ctx, svc, run, 1)
	cause := errors.New("investigations test: shutdown")
	cancel(cause)
	if err := await(t, errc); !errors.Is(err, cause) {
		t.Errorf("handle = %v, want the context's cause", err)
	}
	if n := tx.n.Load(); n != 0 {
		t.Errorf("Writes = %d, want 0", n)
	}
	if got := e.mustRun(t, run.ID); got.State != investigations.RunQueued || got.StartedAt != nil {
		t.Errorf("run = %s started %v, want still queued", got.State, got.StartedAt)
	}
}

// expired is an Investigator whose runs find the credential expired.
var expired = investigatorFunc(func(context.Context, investigations.Request) (investigations.Outcome, error) {
	return investigations.Outcome{}, fmt.Errorf("wrapped: %w", investigations.ErrCredentialExpired)
})

// switched is an Investigator that plays the one set last.
type switched struct {
	inner investigations.Investigator
}

func (s *switched) Investigate(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
	return s.inner.Investigate(ctx, req)
}

// heldTx holds back its Write numbered hold, from 1: it closes held, waits
// for release and fails without running the Write's function.
type heldTx struct {
	store.Transactor
	hold          int64
	held, release chan struct{}
	n             atomic.Int64
}

func (h *heldTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	if h.n.Add(1) == h.hold {
		close(h.held)
		<-h.release
		return errSentinel
	}
	return h.Transactor.Write(ctx, fn)
}

func TestCredentialNotice(t *testing.T) {
	t.Parallel()

	// play opens a run, plays it and returns it as it ended.
	play := func(t *testing.T, e *attemptEnv, svc *investigations.RunService, name string) investigations.Run {
		t.Helper()
		_, run := e.openWithRun(t, name, "Disk full")
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle %s: %v", name, err)
		}
		return e.mustRun(t, run.ID)
	}
	wantCalls := func(t *testing.T, e *attemptEnv, n int) {
		t.Helper()
		if got := len(e.notify.ofKind(notify.KindAdmin)); got != n {
			t.Fatalf("notices = %d, want %d", got, n)
		}
	}

	t.Run("once until the model answers", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		tx := &countingTx{Transactor: e.db}
		inv := &switched{inner: expired}
		svc := e.service(t, inv, withAdmins, func(d *investigations.RunServiceDeps) { d.Tx = tx })
		_, run := e.openWithRun(t, "cred-1", "Disk full")
		var atNotice investigations.Run
		e.notify.onQueue = func() { atNotice = e.mustRun(t, run.ID) }
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonCredentialExpired)
		wantCalls(t, e, 1)
		wantNotice(t, e.notify.ofKind(notify.KindAdmin)[0], credentialTitle, credentialSummary)
		wantFinal(t, atNotice, investigations.RunFailed, investigations.ReasonCredentialExpired)
		if n := tx.n.Load(); n != 3 { // check, end, notice
			t.Errorf("Writes = %d, want 3", n)
		}

		play(t, e, svc, "cred-2")
		wantCalls(t, e, 1)
		if n := tx.n.Load(); n != 5 {
			t.Errorf("Writes = %d, want 5: no Write for a notice not queued", n)
		}

		inv.inner = reporter()
		wantFinal(t, play(t, e, svc, "cred-3"), investigations.RunReported, "")
		wantCalls(t, e, 1)
		inv.inner = expired
		play(t, e, svc, "cred-4")
		wantCalls(t, e, 2)
		play(t, e, svc, "cred-5")
		wantCalls(t, e, 2)
		wantState(t, svc, "ready")
	})

	t.Run("a run that got an answer before it expired", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		inv := &switched{inner: expired}
		svc := e.service(t, inv, withAdmins)
		play(t, e, svc, "mid-1")
		inv.inner = investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
			if err := req.Turn(ctx, investigations.TurnReport{Text: "Half."}); err != nil {
				return investigations.Outcome{}, err
			}
			return investigations.Outcome{}, investigations.ErrCredentialExpired
		})
		play(t, e, svc, "mid-2")
		wantCalls(t, e, 2)
	})

	t.Run("two runs at once", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, a := e.openWithRun(t, "cred-a", "Disk full")
		_, b := e.openWithRun(t, "cred-b", "Disk full")
		svc := e.service(t, together(2, investigations.ErrCredentialExpired), withAdmins)
		both(t, svc, a, b)
		for _, r := range []investigations.Run{a, b} {
			wantFinal(t, e.mustRun(t, r.ID), investigations.RunFailed, investigations.ReasonCredentialExpired)
		}
		wantCalls(t, e, 1)
	})

	t.Run("a failed notice", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		e.notify.failKind(notify.KindAdmin, errSentinel)
		svc := e.service(t, expired, withAdmins)
		wantFinal(t, play(t, e, svc, "cred-fail"), investigations.RunFailed, investigations.ReasonCredentialExpired)
		lines := e.checkLines(t)
		if len(lines) != 1 {
			t.Fatalf("lines = %v, want one", lines)
		}
		wantLine(t, lines[0], "WARN", msgNoticeNotQueued, map[string]any{"notice": "credential"})
		if strings.Contains(e.logs.String(), "SENTINEL") {
			t.Error("the log holds the error's text")
		}

		e.notify.failKind(notify.KindAdmin, nil)
		play(t, e, svc, "cred-again")
		wantCalls(t, e, 2)
		play(t, e, svc, "cred-told")
		wantCalls(t, e, 2)
	})

	// A notice that fails late gives back its own mark, not that of the
	// notice queued since.
	t.Run("a notice that fails after a later one", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, first := e.openWithRun(t, "late-1", "Disk full")
		// The first run's Writes: check, end, notice.
		tx := &heldTx{Transactor: e.db, hold: 3, held: make(chan struct{}), release: make(chan struct{})}
		inv := &switched{inner: expired}
		svc := e.service(t, inv, withAdmins, func(d *investigations.RunServiceDeps) { d.Tx = tx })
		errc := handleAsync(t.Context(), svc, first, 1)
		select {
		case <-tx.held:
		case <-time.After(deadlockGuard):
			t.Fatal("the first notice was not asked for")
		}

		inv.inner = reporter()
		wantFinal(t, play(t, e, svc, "late-2"), investigations.RunReported, "")
		inv.inner = expired
		play(t, e, svc, "late-3")
		wantCalls(t, e, 1)

		close(tx.release)
		if err := await(t, errc); err != nil {
			t.Fatalf("handle: %v", err)
		}
		lines := e.checkLines(t)
		if len(lines) != 1 {
			t.Fatalf("lines = %v, want one", lines)
		}
		wantLine(t, lines[0], "WARN", msgNoticeNotQueued, map[string]any{"notice": "credential"})
		play(t, e, svc, "late-4")
		wantCalls(t, e, 1)
	})

	t.Run("a failed end Write", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "cred-end-fail", "Disk full")
		svc := e.service(t, expired, withAdmins, func(d *investigations.RunServiceDeps) {
			d.Runs = &flakyRuns{RunRepository: e.st, failFinish: true}
		})
		if err := handle(t.Context(), svc, run, 1); err == nil {
			t.Fatal("handle = nil, want the end Write's error")
		}
		wantCalls(t, e, 0)
	})

	t.Run("a run that ends stopped", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "cred-stop", "Disk full")
		svc := e.service(t, investigatorFunc(func(context.Context, investigations.Request) (investigations.Outcome, error) {
			e.write(t, func(ctx context.Context) error {
				return e.st.RequestStop(ctx, run.ID, "member@example.test", runT0)
			})
			return investigations.Outcome{}, investigations.ErrCredentialExpired
		}), withAdmins)
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		wantFinal(t, e.mustRun(t, run.ID), investigations.RunStopped, "")
		wantCalls(t, e, 0)
	})
}
