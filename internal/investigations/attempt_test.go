package investigations_test

import (
	"context"
	"encoding/json"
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
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/investigatortest"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// attemptNonce is the nonce Deps.Nonce gives in the attempt tests.
const attemptNonce = "0123456789abcdef"

// deadlockGuard bounds the waits of the attempt tests that run the handler
// on another goroutine, so a deadlock fails the test instead of hanging it.
// It is no timing assertion: every such wait ends at once when the code is
// right.
const deadlockGuard = 30 * time.Second

// msgRunEnded and msgRequeued are the attempt's log messages (ADR 0024 §16).
const (
	msgRunEnded = "investigations: run ended"
	msgRequeued = "investigations: run sent back to the queue"
)

// attemptEnv is a runEnv with the tool runs and tool set of the shared
// harness, for services that have an investigator.
type attemptEnv struct {
	*runEnv
	h investigatortest.Harness
}

func newAttemptEnv(t *testing.T) *attemptEnv {
	t.Helper()
	return &attemptEnv{runEnv: newRunEnv(t), h: investigatortest.NewHarness(t)}
}

// service returns a RunService on e with inv as its investigator, the
// harness's runs and tools and the nonce attemptNonce, changed by change.
func (e *attemptEnv) service(t *testing.T, inv investigations.Investigator, change ...func(d *investigations.RunServiceDeps)) *investigations.RunService {
	t.Helper()
	d := e.deps()
	d.Investigator = inv
	d.ToolRuns, d.Tools = e.h.Runs, e.h.Tools
	d.Nonce = func() (string, error) { return attemptNonce, nil }
	for _, c := range change {
		c(&d)
	}
	svc, err := investigations.NewRunService(d)
	if err != nil {
		t.Fatalf("NewRunService: %v", err)
	}
	return svc
}

// withBudget sets the service's budget.
func withBudget(b investigations.Budget) func(d *investigations.RunServiceDeps) {
	return func(d *investigations.RunServiceDeps) { d.Budget = b }
}

// withSystemClock gives the service the system clock, for synctest.
func withSystemClock(d *investigations.RunServiceDeps) { d.Clock = clock.System{} }

// handle runs the handler of svc for run, as attempt of 3.
func handle(ctx context.Context, svc *investigations.RunService, run investigations.Run, attempt int) error {
	return svc.Kind().Handler(ctx, jobs.Job{
		ID: run.JobID, Kind: investigations.RunKind, Payload: []byte(payloadOf(run.ID)),
		Attempt: attempt, MaxAttempts: 3,
	})
}

// handleAsync runs handle on its own goroutine and returns its result's
// channel.
func handleAsync(ctx context.Context, svc *investigations.RunService, run investigations.Run, attempt int) <-chan error {
	errc := make(chan error, 1)
	go func() { errc <- handle(ctx, svc, run, attempt) }()
	return errc
}

// await returns what errc gives, failing the test when nothing comes
// within deadlockGuard.
func await(t *testing.T, errc <-chan error) error {
	t.Helper()
	select {
	case err := <-errc:
		return err
	case <-time.After(deadlockGuard):
		t.Fatal("the handler did not return: deadlock")
		return nil
	}
}

// awaitSlow waits until the harness's slow tool starts.
func (e *attemptEnv) awaitSlow(t *testing.T) {
	t.Helper()
	select {
	case <-e.h.SlowStarted:
	case <-time.After(deadlockGuard):
		t.Fatal("the slow tool did not start")
	}
}

// isPermanentErr reports whether err is, or wraps, an error made by
// jobs.Permanent. The jobs package keeps its check unexported, so this
// walks the chain and matches the wrapper's type name.
func isPermanentErr(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if fmt.Sprintf("%T", err) == "*jobs.permanentError" {
			return true
		}
	}
	return false
}

// echoCall is a call of the harness's echo tool answering text.
func echoCall(text string) investigatortest.ScriptCall {
	args, _ := json.Marshal(map[string]string{"text": text})
	return investigatortest.ScriptCall{Name: "echo", Args: args}
}

// slowCall is a call of the harness's slow tool.
var slowCall = investigatortest.ScriptCall{Name: "slow"}

// reportJSON returns a final answer in the report format of ADR 0024 §13.
func reportJSON(summary, finding, kind, fix string) string {
	obj := map[string]any{"summary": summary, "finding": finding}
	if fix != "" {
		obj["fix"] = map[string]string{"kind": kind, "text": fix}
	}
	b, _ := json.Marshal(obj)
	return string(b)
}

// investigatorFunc is a test-local Investigator.
type investigatorFunc func(ctx context.Context, req investigations.Request) (investigations.Outcome, error)

func (f investigatorFunc) Investigate(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
	return f(ctx, req)
}

// steppingInvestigator moves the test clock forward by step before each
// Turn of inner, so running time is measured.
type steppingInvestigator struct {
	inner investigations.Investigator
	clock *runClock
	step  time.Duration
}

func (s *steppingInvestigator) Investigate(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
	turn := req.Turn
	req.Turn = func(ctx context.Context, t investigations.TurnReport) error {
		s.clock.set(s.clock.Now().Add(s.step))
		return turn(ctx, t)
	}
	return s.inner.Investigate(ctx, req)
}

// setSpend records spend on run id as an earlier attempt would have,
// with finding as its provisional finding when not "", and leaves the run
// queued.
func (e *attemptEnv) setSpend(t *testing.T, id int64, spend investigations.Spend, finding string) {
	t.Helper()
	e.write(t, func(ctx context.Context) error {
		if ok, err := e.st.Start(ctx, id, e.clock.Now()); err != nil || !ok {
			return errors.Join(err, errors.New("not started"))
		}
		if err := e.st.Record(ctx, id, investigations.RunUpdate{
			AddSpend: spend, SetFinding: finding != "", Finding: finding,
		}); err != nil {
			return err
		}
		if ok, err := e.st.Requeue(ctx, id); err != nil || !ok {
			return errors.Join(err, errors.New("not requeued"))
		}
		return nil
	})
}

// steps returns run id's stored steps.
func (e *attemptEnv) steps(t *testing.T, id int64) []investigations.StoredStep {
	t.Helper()
	steps, err := e.st.Steps(t.Context(), id)
	if err != nil {
		t.Fatalf("Steps: %v", err)
	}
	return steps
}

// seqs returns the seq numbers of run id's steps, in order.
func (e *attemptEnv) seqs(t *testing.T, id int64) []int64 {
	t.Helper()
	rows, err := e.db.Reader().QueryContext(t.Context(),
		"SELECT seq FROM investigation_steps WHERE run_id = ? ORDER BY seq", id)
	if err != nil {
		t.Fatalf("query seqs: %v", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close seqs: %v", err)
		}
	}()
	var out []int64
	for rows.Next() {
		var s int64
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan seq: %v", err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("seqs: %v", err)
	}
	return out
}

// answers returns the answers of steps.
func answers(steps []investigations.StoredStep) []string {
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, s.Answer)
	}
	return out
}

// endLines returns the log lines with message msg.
func (e *attemptEnv) endLines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range e.logs.lines(t) {
		if l["msg"] == msg {
			out = append(out, l)
		}
	}
	return out
}

// wantFinal fails the test unless run is in state with reason and finished.
func wantFinal(t *testing.T, got investigations.Run, state investigations.RunState, reason investigations.EndReason) {
	t.Helper()
	if got.State != state || got.EndReason != reason || got.FinishedAt == nil {
		t.Fatalf("run = %s %q finished %v, want %s %q finished", got.State, got.EndReason, got.FinishedAt, state, reason)
	}
}

func TestAttemptReported(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	inv, run := e.openWithRun(t, "reported", "Disk full")
	earlier := investigations.Spend{Tokens: 1000, Turns: 2, Running: 30 * time.Second}
	e.setSpend(t, run.ID, earlier, "")

	secret := "ghp_" + strings.Repeat("aB3", 10)
	final := reportJSON("Disk filled by logs.", "Logs grew; token "+secret+" seen.", "text", "Rotate the logs.")
	turn1 := investigations.Usage{Input: 100, CacheCreation: 20, CacheRead: 500, Output: 30}
	turn2 := investigations.Usage{Input: 200, CacheRead: 900, Output: 400}
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "Looking at the disk.", Calls: []investigatortest.ScriptCall{echoCall("disk at 97%")}, Usage: turn1},
		{Text: final, Usage: turn2},
	}})
	svc := e.service(t, &steppingInvestigator{inner: fake, clock: e.clock, step: 3 * time.Second})

	if err := handle(t.Context(), svc, run, 1); err != nil {
		t.Fatalf("handle: %v", err)
	}

	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunReported, "")
	if !got.FinishedAt.Equal(runT0.Add(6 * time.Second)) {
		t.Errorf("finished_at = %v, want %v", got.FinishedAt, runT0.Add(6*time.Second))
	}
	wantSpend := investigations.Spend{
		Tokens:  earlier.Tokens + turn1.Counted() + turn2.Counted(),
		Turns:   earlier.Turns + 2,
		Running: earlier.Running + 6*time.Second,
	}
	if got.Spend != wantSpend {
		t.Errorf("spend = %+v, want %+v", got.Spend, wantSpend)
	}
	if got.Report.Summary != "Disk filled by logs." || got.Report.Fix != "Rotate the logs." ||
		got.Report.FixKind != investigations.FixText {
		t.Errorf("report = %+v", got.Report)
	}
	if strings.Contains(got.Report.Finding, secret) || !strings.Contains(got.Report.Finding, "[REDACTED:github_token]") {
		t.Errorf("finding = %q, want the secret redacted", got.Report.Finding)
	}

	steps := e.steps(t, run.ID)
	if len(steps) != 1 {
		t.Fatalf("steps = %+v, want 1", steps)
	}
	s := steps[0]
	if s.Tool != "echo" || s.Outcome != "ok" || s.Answer != "disk at 97%" ||
		s.Arguments != `{"text":"disk at 97%"}` || !s.At.Equal(runT0.Add(3*time.Second)) {
		t.Errorf("step = %+v", s)
	}
	if seqs := e.seqs(t, run.ID); !slices.Equal(seqs, []int64{1}) {
		t.Errorf("seqs = %v, want [1]", seqs)
	}

	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("Investigate calls = %d, want 1", len(reqs))
	}
	req := reqs[0]
	if req.System != investigations.SystemPrompt || req.Model != "claude-opus-5-5" {
		t.Errorf("system or model = %q, %q", req.System, req.Model)
	}
	want, err := investigations.BuildPrompt(inv, firingEvent().Payload, true, attemptNonce)
	if err != nil {
		t.Fatalf("BuildPrompt: %v", err)
	}
	if req.Prompt != want || !strings.Contains(req.Prompt, "<<<ALERT "+attemptNonce+">>>") {
		t.Errorf("prompt = %q, want %q", req.Prompt, want)
	}
	if req.Limits != (investigations.Limits{Tokens: e.budget.Tokens - earlier.Tokens, Turns: e.budget.Turns - earlier.Turns}) {
		t.Errorf("limits = %+v", req.Limits)
	}
	if info := req.Run.Info(); info != (investigator.RunInfo{ID: run.ID, ProjectID: unassignedProject}) {
		t.Errorf("run info = %+v", info)
	}
}

func TestAttemptFinalAnswerOnLastTurn(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "last-turn", "Disk full")
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "first", Calls: []investigatortest.ScriptCall{echoCall("a")}, Usage: investigations.Usage{Output: 10}},
		{Text: reportJSON("s", "f", "", ""), Usage: investigations.Usage{Output: 10}},
	}})
	svc := e.service(t, fake, withBudget(investigations.Budget{Tokens: 1000, Turns: 2, Time: time.Minute}))
	if err := handle(t.Context(), svc, run, 1); err != nil {
		t.Fatalf("handle: %v", err)
	}
	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunReported, "")
	if got.Spend.Turns != 2 || got.Report.Summary != "s" {
		t.Errorf("run = %+v", got)
	}
}

func TestAttemptRefusesNonFinalAtBudget(t *testing.T) {
	t.Parallel()
	script := investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "step one", Calls: []investigatortest.ScriptCall{echoCall("a")}, Usage: investigations.Usage{Output: 40}},
		{Text: "half way", Calls: []investigatortest.ScriptCall{echoCall("b")}, Usage: investigations.Usage{Output: 70}},
		{Text: reportJSON("s", "f", "", ""), Usage: investigations.Usage{Output: 1}},
	}}
	tests := []struct {
		name   string
		budget investigations.Budget
		reason investigations.EndReason
		want   string
	}{
		{"tokens", investigations.Budget{Tokens: 100, Turns: 30, Time: time.Minute}, investigations.ReasonBudgetTokens,
			"Partial finding: the run reached its token budget."},
		{"turns", investigations.Budget{Tokens: 1000, Turns: 2, Time: time.Minute}, investigations.ReasonBudgetTurns,
			"Partial finding: the run reached its turn budget."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "refuse-"+tt.name, "Disk full")
			fake := investigatortest.NewFake(script)
			svc := e.service(t, fake, withBudget(tt.budget))
			if err := handle(t.Context(), svc, run, 1); err != nil {
				t.Fatalf("handle: %v", err)
			}
			got := e.mustRun(t, run.ID)
			wantFinal(t, got, investigations.RunFailed, tt.reason)
			if got.Report.Summary != tt.want || got.Report.Finding != "half way" || got.Report.Fix != "" {
				t.Errorf("report = %+v", got.Report)
			}
			if got.Spend.Tokens != 110 || got.Spend.Turns != 2 {
				t.Errorf("spend = %+v, want 110 tokens, 2 turns", got.Spend)
			}
			// The refused turn's call never ran: only turn 1's step.
			if a := answers(e.steps(t, run.ID)); !slices.Equal(a, []string{"a"}) {
				t.Errorf("step answers = %q, want [a]", a)
			}
			if n := len(fake.Received()); n != 2 {
				t.Errorf("turns played = %d, want 2", n)
			}
		})
	}

	t.Run("final answer over the token budget is reported", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "refuse-final", "Disk full")
		fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
			{Text: "step one", Calls: []investigatortest.ScriptCall{echoCall("a")}, Usage: investigations.Usage{Output: 40}},
			{Text: reportJSON("s", "f", "", ""), Usage: investigations.Usage{Output: 500}},
		}})
		svc := e.service(t, fake, withBudget(investigations.Budget{Tokens: 100, Turns: 30, Time: time.Minute}))
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		got := e.mustRun(t, run.ID)
		wantFinal(t, got, investigations.RunReported, "")
		if got.Spend.Tokens != 540 {
			t.Errorf("tokens = %d, want 540", got.Spend.Tokens)
		}
	})
}

func TestAttemptTimeBudget(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "time", "Disk full")
		fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
			{Text: "Checking the logs.", Calls: []investigatortest.ScriptCall{echoCall("x"), slowCall}, Usage: investigations.Usage{Output: 10}},
		}})
		svc := e.service(t, fake, withSystemClock,
			withBudget(investigations.Budget{Tokens: 1000, Turns: 30, Time: 10 * time.Second}))
		start := time.Now()
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 10*time.Second {
			t.Errorf("attempt took %v, want 10s", elapsed)
		}
		got := e.mustRun(t, run.ID)
		wantFinal(t, got, investigations.RunFailed, investigations.ReasonBudgetTime)
		if got.Report.Summary != "Partial finding: the run reached its time budget." || got.Report.Finding != "Checking the logs." {
			t.Errorf("report = %+v", got.Report)
		}
		if got.Spend.Running != 10*time.Second {
			t.Errorf("running = %v, want 10s", got.Spend.Running)
		}
		if a := answers(e.steps(t, run.ID)); !slices.Equal(a, []string{"x"}) {
			t.Errorf("step answers = %q, want [x]: the slow call leaves no step", a)
		}
	})
}

func TestAttemptTimeBudgetCountsEarlierAttempts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "time-earlier", "Disk full")
		e.setSpend(t, run.ID, investigations.Spend{Running: 15 * time.Second}, "")
		fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
			{Text: "Again.", Calls: []investigatortest.ScriptCall{slowCall}, Usage: investigations.Usage{Output: 10}},
		}})
		svc := e.service(t, fake, withSystemClock,
			withBudget(investigations.Budget{Tokens: 1000, Turns: 30, Time: 20 * time.Second}))
		start := time.Now()
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 5*time.Second {
			t.Errorf("attempt took %v, want the 5s left", elapsed)
		}
		got := e.mustRun(t, run.ID)
		wantFinal(t, got, investigations.RunFailed, investigations.ReasonBudgetTime)
		if got.Spend.Running != 20*time.Second {
			t.Errorf("running = %v, want 20s", got.Spend.Running)
		}
	})
}

func TestAttemptRequeueNearLimit(t *testing.T) {
	t.Parallel()

	t.Run("one token left", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "near-limit", "Disk full")
		e.setSpend(t, run.ID, investigations.Spend{Tokens: e.budget.Tokens - 1, Turns: 3}, "earlier finding")
		fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
			{Text: "First look again.", Calls: []investigatortest.ScriptCall{echoCall("a")}, Usage: investigations.Usage{Output: 1}},
			{Text: reportJSON("s", "f", "", "")},
		}})
		svc := e.service(t, fake)
		if err := handle(t.Context(), svc, run, 2); err != nil {
			t.Fatalf("handle: %v", err)
		}
		got := e.mustRun(t, run.ID)
		wantFinal(t, got, investigations.RunFailed, investigations.ReasonBudgetTokens)
		if got.Spend.Tokens != e.budget.Tokens || got.Spend.Turns != 4 {
			t.Errorf("spend = %+v", got.Spend)
		}
		if got.Report.Finding != "First look again." ||
			got.Report.Summary != "Partial finding: the run reached its token budget." {
			t.Errorf("report = %+v", got.Report)
		}
		if steps := e.steps(t, run.ID); len(steps) != 0 {
			t.Errorf("steps = %+v, want none", steps)
		}
	})

	t.Run("at the limit", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "at-limit", "Disk full")
		e.setSpend(t, run.ID, investigations.Spend{Tokens: e.budget.Tokens, Turns: 3}, "earlier finding")
		fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
			{Text: reportJSON("s", "f", "", "")},
		}})
		svc := e.service(t, fake)
		if err := handle(t.Context(), svc, run, 2); err != nil {
			t.Fatalf("handle: %v", err)
		}
		got := e.mustRun(t, run.ID)
		wantFinal(t, got, investigations.RunFailed, investigations.ReasonBudgetTokens)
		if got.Report.Finding != "earlier finding" ||
			got.Report.Summary != "Partial finding: the run reached its token budget." {
			t.Errorf("report = %+v", got.Report)
		}
		if n := len(fake.Requests()); n != 0 {
			t.Errorf("Investigate calls = %d, want 0", n)
		}
	})
}

func TestAttemptShutdownLeavesRunInvestigating(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "shutdown", "Disk full")
	text := reportJSON("Looks done.", "A finding before the shutdown.", "text", "A fix.")
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: text, Calls: []investigatortest.ScriptCall{slowCall}, Usage: investigations.Usage{Input: 10, Output: 5}},
	}})
	svc := e.service(t, fake)
	errc := handleAsync(t.Context(), svc, run, 1)
	e.awaitSlow(t)
	e.h.Runs.CloseAll()
	err := await(t, errc)
	if err == nil || !errors.Is(err, investigations.ErrRunEnded) {
		t.Fatalf("handle = %v, want an error wrapping ErrRunEnded", err)
	}
	got := e.mustRun(t, run.ID)
	want, ferr := investigations.FilterFinding(text)
	if ferr != nil {
		t.Fatalf("FilterFinding: %v", ferr)
	}
	if got.State != investigations.RunInvestigating || got.EndReason != "" || got.FinishedAt != nil {
		t.Errorf("run = %s %q finished %v, want investigating", got.State, got.EndReason, got.FinishedAt)
	}
	if got.Report != (investigations.Report{Finding: want}) {
		t.Errorf("report = %+v, want only the provisional finding", got.Report)
	}
	if got.Spend.Tokens != 15 || got.Spend.Turns != 1 {
		t.Errorf("spend = %+v, want 15 tokens, 1 turn", got.Spend)
	}
	if lines := e.endLines(t, msgRunEnded); len(lines) != 0 {
		t.Errorf("run ended lines = %v, want none", lines)
	}

	// The next start puts it back in the queue, its spend kept.
	if err := e.svc.ResetAtStart(t.Context()); err != nil {
		t.Fatalf("ResetAtStart: %v", err)
	}
	if after := e.mustRun(t, run.ID); after.State != investigations.RunQueued || after.Spend != got.Spend {
		t.Errorf("after reset = %s %+v, want queued with %+v", after.State, after.Spend, got.Spend)
	}
}

// TestAttemptShutdownCancelsTheAttempt has an adapter that works until
// its context ends: only the watcher of the run's end can end it, with
// the cause ErrRunEnded.
func TestAttemptShutdownCancelsTheAttempt(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "shutdown-ctx", "Disk full")
	var cause error
	inv := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		if err := req.Turn(ctx, investigations.TurnReport{Usage: investigations.Usage{Output: 6}, Text: "Working."}); err != nil {
			return investigations.Outcome{}, err
		}
		e.h.Runs.CloseAll()
		<-ctx.Done()
		cause = context.Cause(ctx)
		return investigations.Outcome{Text: "Working."}, fmt.Errorf("investigations test: ended: %w", cause)
	})
	err := await(t, handleAsync(t.Context(), e.service(t, inv), run, 1))
	if !errors.Is(err, investigations.ErrRunEnded) || !errors.Is(cause, investigations.ErrRunEnded) {
		t.Fatalf("handle = %v, adapter's cause = %v; want ErrRunEnded for both", err, cause)
	}
	got := e.mustRun(t, run.ID)
	if got.State != investigations.RunInvestigating || got.FinishedAt != nil || got.Spend.Tokens != 6 ||
		got.Report != (investigations.Report{Finding: "Working."}) {
		t.Errorf("run = %s %+v %+v, want investigating with the spend and the provisional finding", got.State, got.Spend, got.Report)
	}
}

func TestAttemptFinalAnswerAcceptedDuringShutdownIsReported(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "final-shutdown", "Disk full")
	final := reportJSON("Done.", "Found it.", "", "")
	inv := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		if err := req.Turn(ctx, investigations.TurnReport{Usage: investigations.Usage{Output: 10}, Final: true, Text: final}); err != nil {
			return investigations.Outcome{}, err
		}
		e.h.Runs.CloseAll()
		<-ctx.Done() // the attempt's context ends with ErrRunEnded
		return investigations.Outcome{Text: final}, nil
	})
	svc := e.service(t, inv)
	if err := await(t, handleAsync(t.Context(), svc, run, 1)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunReported, "")
	if got.Report.Summary != "Done." {
		t.Errorf("report = %+v", got.Report)
	}
}

func TestAttemptStopped(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "stopped", "Disk full")
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "Partial thoughts.", Calls: []investigatortest.ScriptCall{slowCall}, Usage: investigations.Usage{Output: 5}},
	}})
	svc := e.service(t, fake)
	jobCtx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	errc := handleAsync(jobCtx, svc, run, 1)
	e.awaitSlow(t)
	cancel(jobs.ErrStopped)
	if err := await(t, errc); err != nil {
		t.Fatalf("handle: %v", err)
	}
	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunStopped, "")
	if got.Report != (investigations.Report{Summary: investigations.SummaryStopped, Finding: "Partial thoughts."}) {
		t.Errorf("report = %+v", got.Report)
	}
}

func TestAttemptFinalAcceptedThenStoppedIsReported(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "final-stopped", "Disk full")
	jobCtx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	final := reportJSON("Done.", "Found it.", "", "")
	inv := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		if err := req.Turn(ctx, investigations.TurnReport{Usage: investigations.Usage{Output: 10}, Final: true, Text: final}); err != nil {
			return investigations.Outcome{}, err
		}
		cancel(jobs.ErrStopped)
		<-ctx.Done()
		return investigations.Outcome{Text: final}, nil
	})
	svc := e.service(t, inv)
	if err := await(t, handleAsync(jobCtx, svc, run, 1)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunReported, "")
}

func TestAttemptEndsStoppedWhenStopRequested(t *testing.T) {
	t.Parallel()
	final := reportJSON("Done.", "Found it.", "", "")
	tests := []struct {
		name string
		// turn is the answer the adapter reports; err what it returns.
		turn investigations.TurnReport
		err  error
		// state and report are what the run must end with.
		state  investigations.RunState
		report investigations.Report
	}{
		{
			name:   "adapter error",
			turn:   investigations.TurnReport{Usage: investigations.Usage{Output: 3}, Text: "Half."},
			err:    errors.New("investigations test: transport failed"),
			state:  investigations.RunStopped,
			report: investigations.Report{Summary: investigations.SummaryStopped, Finding: "Half."},
		},
		{
			// No error and a text, but no final answer: the row's stop
			// request comes before the report (ADR 0024 §12.5).
			name:   "no error and a text that is not final",
			turn:   investigations.TurnReport{Usage: investigations.Usage{Output: 3}, Text: "Half."},
			state:  investigations.RunStopped,
			report: investigations.Report{Summary: investigations.SummaryStopped, Finding: "Half."},
		},
		{
			// An accepted final answer comes before the stop request.
			name:   "accepted final answer",
			turn:   investigations.TurnReport{Usage: investigations.Usage{Output: 3}, Final: true, Text: final},
			state:  investigations.RunReported,
			report: investigations.Report{Summary: "Done.", Finding: "Found it."},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "stop-row-"+tt.name, "Disk full")
			inv := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
				if err := req.Turn(ctx, tt.turn); err != nil {
					return investigations.Outcome{}, err
				}
				e.write(t, func(ctx context.Context) error {
					return e.st.RequestStop(ctx, run.ID, "member@example.com", runT0)
				})
				return investigations.Outcome{Text: tt.turn.Text}, tt.err
			})
			if err := handle(t.Context(), e.service(t, inv), run, 1); err != nil {
				t.Fatalf("handle = %v, want nil", err)
			}
			got := e.mustRun(t, run.ID)
			wantFinal(t, got, tt.state, "")
			if got.Report != tt.report {
				t.Errorf("report = %+v, want %+v", got.Report, tt.report)
			}
			if got.StoppedBy != "member@example.com" || got.StopRequestedAt == nil || !got.StopRequestedAt.Equal(runT0) {
				t.Errorf("stop request = %q %v, want it kept", got.StoppedBy, got.StopRequestedAt)
			}
		})
	}
}

func TestAttemptPlainCancelOrTimeout(t *testing.T) {
	t.Parallel()
	script := investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "Working.", Calls: []investigatortest.ScriptCall{slowCall}, Usage: investigations.Usage{Output: 7}},
	}}

	t.Run("cancel with no cause", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "plain-cancel", "Disk full")
		svc := e.service(t, investigatortest.NewFake(script))
		jobCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		errc := handleAsync(jobCtx, svc, run, 1)
		e.awaitSlow(t)
		cancel()
		err := await(t, errc)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("handle = %v, want context.Canceled", err)
		}
		got := e.mustRun(t, run.ID)
		if got.State != investigations.RunInvestigating || got.FinishedAt != nil || got.Spend.Tokens != 7 {
			t.Errorf("run = %s spend %+v, want investigating with the spend", got.State, got.Spend)
		}
	})

	t.Run("the kind's timeout", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "plain-timeout", "Disk full")
			svc := e.service(t, investigatortest.NewFake(script), withSystemClock,
				withBudget(investigations.Budget{Tokens: 1000, Turns: 30, Time: 10 * time.Second}))
			jobCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := handle(jobCtx, svc, run, 1)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("handle = %v, want context.DeadlineExceeded", err)
			}
			got := e.mustRun(t, run.ID)
			if got.State != investigations.RunInvestigating || got.FinishedAt != nil || got.Spend.Running != 5*time.Second {
				t.Errorf("run = %s spend %+v, want investigating with 5s", got.State, got.Spend)
			}
		})
	})
}

func TestAttemptChecks(t *testing.T) {
	t.Parallel()
	final := reportJSON("s", "f", "", "")
	finalScript := investigatortest.Script{Turns: []investigatortest.ScriptTurn{{Text: final}}}

	t.Run("final run", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "check-final", "Disk full")
		e.write(t, func(ctx context.Context) error {
			_, err := e.st.Finish(ctx, run.ID, investigations.Finish{State: investigations.RunFailed,
				Reason: investigations.ReasonInvestigatorFailed, At: runT0})
			return err
		})
		before := e.mustRun(t, run.ID)
		fake := investigatortest.NewFake(finalScript)
		if err := handle(t.Context(), e.service(t, fake), run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		if got := e.mustRun(t, run.ID); got.State != before.State || got.EndReason != before.EndReason {
			t.Errorf("run = %+v, want unchanged", got)
		}
		if n := len(fake.Requests()); n != 0 {
			t.Errorf("Investigate calls = %d, want 0", n)
		}
	})

	t.Run("stop requested", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "check-stop", "Disk full")
		e.setSpend(t, run.ID, investigations.Spend{Tokens: 5, Turns: 1}, "earlier finding")
		e.write(t, func(ctx context.Context) error {
			return e.st.RequestStop(ctx, run.ID, "member@example.com", runT0)
		})
		fake := investigatortest.NewFake(finalScript)
		if err := handle(t.Context(), e.service(t, fake), run, 2); err != nil {
			t.Fatalf("handle: %v", err)
		}
		got := e.mustRun(t, run.ID)
		wantFinal(t, got, investigations.RunStopped, "")
		if got.Report != (investigations.Report{Summary: investigations.SummaryStopped, Finding: "earlier finding"}) {
			t.Errorf("report = %+v", got.Report)
		}
		if n := len(fake.Requests()); n != 0 {
			t.Errorf("Investigate calls = %d, want 0", n)
		}
		if lines := e.endLines(t, msgRunEnded); len(lines) != 1 || lines[0]["state"] != "stopped" || lines[0]["attempt"] != float64(2) {
			t.Errorf("run ended lines = %v, want one, stopped, attempt 2", lines)
		}
	})

	t.Run("no investigator", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "check-off", "Disk full")
		svc := e.service(t, nil, func(d *investigations.RunServiceDeps) { d.ToolRuns, d.Tools = nil, nil })
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonInvestigatorOff)
	})

	t.Run("no investigator clears an earlier finding", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "check-off-finding", "Disk full")
		e.setSpend(t, run.ID, investigations.Spend{Tokens: 5, Turns: 1}, "earlier finding")
		svc := e.service(t, nil, func(d *investigations.RunServiceDeps) { d.ToolRuns, d.Tools = nil, nil })
		if err := handle(t.Context(), svc, run, 2); err != nil {
			t.Fatalf("handle: %v", err)
		}
		got := e.mustRun(t, run.ID)
		wantFinal(t, got, investigations.RunFailed, investigations.ReasonInvestigatorOff)
		if got.Report != (investigations.Report{}) {
			t.Errorf("report = %+v, want every report column cleared", got.Report)
		}
	})

	t.Run("second call on a final run", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "check-twice", "Disk full")
		fake := investigatortest.NewFake(finalScript)
		svc := e.service(t, fake)
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		first := e.mustRun(t, run.ID)
		lines := len(e.logs.lines(t))
		e.clock.set(runT0.Add(time.Hour))
		if err := handle(t.Context(), svc, run, 2); err != nil {
			t.Fatalf("second handle: %v", err)
		}
		got := e.mustRun(t, run.ID)
		if got.State != first.State || !got.FinishedAt.Equal(*first.FinishedAt) || got.Report != first.Report || got.Spend != first.Spend {
			t.Errorf("run = %+v, want unchanged %+v", got, first)
		}
		if n := len(fake.Requests()); n != 1 {
			t.Errorf("Investigate calls = %d, want 1", n)
		}
		if after := len(e.logs.lines(t)); after != lines {
			t.Errorf("log lines %d → %d, want none added", lines, after)
		}
	})

	t.Run("bad payload or missing run", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		svc := e.service(t, investigatortest.NewFake(finalScript))
		for _, tc := range []struct{ payload, want string }{
			{"junk", "investigations: malformed run job payload"},
			{`{"run_id":0}`, "investigations: malformed run job payload"},
			{`{"run_id":999999}`, "investigations: the run of the job does not exist"},
		} {
			err := svc.Kind().Handler(t.Context(), jobs.Job{Kind: investigations.RunKind, Payload: []byte(tc.payload), Attempt: 1, MaxAttempts: 3})
			if !isPermanentErr(err) || err.Error() != tc.want {
				t.Errorf("handle(%q) = %v, want permanent %q", tc.payload, err, tc.want)
			}
		}
	})
}

func TestAttemptRetry(t *testing.T) {
	t.Parallel()
	failing := func(fail error) investigatortest.Script {
		return investigatortest.Script{
			Turns: []investigatortest.ScriptTurn{
				{Text: "first", Calls: []investigatortest.ScriptCall{echoCall("a")}, Usage: investigations.Usage{Output: 4}},
				{Text: reportJSON("s", "f", "", "")},
			},
			FailAt: 2, Fail: fail,
		}
	}

	t.Run("other error with attempts left", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "retry-1", "Disk full")
		svc := e.service(t, investigatortest.NewFake(failing(errors.New("investigations test: transport"))))
		if err := handle(t.Context(), svc, run, 1); err == nil {
			t.Fatal("handle = nil, want the error")
		}
		got := e.mustRun(t, run.ID)
		if got.State != investigations.RunQueued || got.FinishedAt != nil || got.Spend.Tokens != 4 || got.Spend.Turns != 1 {
			t.Errorf("run = %s %+v, want queued with the spend", got.State, got.Spend)
		}
		lines := e.endLines(t, msgRequeued)
		if len(lines) != 1 || lines[0]["state"] != "queued" || lines[0]["attempt"] != float64(1) || lines[0]["tokens"] != float64(4) {
			t.Errorf("requeue lines = %v, want one", lines)
		}
	})

	t.Run("other error at the last attempt", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "retry-3", "Disk full")
		svc := e.service(t, investigatortest.NewFake(failing(errors.New("investigations test: transport"))))
		if err := handle(t.Context(), svc, run, 3); err == nil {
			t.Fatal("handle = nil, want the error")
		}
		got := e.mustRun(t, run.ID)
		if got.State != investigations.RunInvestigating || got.FinishedAt != nil || got.Spend.Turns != 1 {
			t.Errorf("run = %s %+v, want left investigating for the hook", got.State, got.Spend)
		}
		if lines := e.endLines(t, msgRequeued); len(lines) != 0 {
			t.Errorf("requeue lines = %v, want none", lines)
		}
	})

	for _, tc := range []struct {
		name   string
		fail   error
		reason investigations.EndReason
	}{
		{"permanent", investigations.ErrPermanent, investigations.ReasonInvestigatorFailed},
		{"credential expired", investigations.ErrCredentialExpired, investigations.ReasonCredentialExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "retry-"+tc.name, "Disk full")
			svc := e.service(t, investigatortest.NewFake(failing(tc.fail)))
			if err := handle(t.Context(), svc, run, 1); err != nil {
				t.Fatalf("handle = %v, want nil", err)
			}
			got := e.mustRun(t, run.ID)
			wantFinal(t, got, investigations.RunFailed, tc.reason)
			// Only budget and stopped ends keep a partial finding (ADR 0024
			// §12.5): the provisional finding "first" is cleared.
			if got.Report != (investigations.Report{}) {
				t.Errorf("report = %+v, want every report column cleared", got.Report)
			}
		})
	}

	t.Run("empty final text", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "retry-empty", "Disk full")
		svc := e.service(t, investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
			{Usage: investigations.Usage{Output: 1}},
		}}))
		if err := handle(t.Context(), svc, run, 1); err != nil {
			t.Fatalf("handle = %v, want nil", err)
		}
		wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonInvestigatorFailed)
	})

	// A final text that is empty or only white space, after a turn that
	// left a provisional finding, fails with investigator_failed and clears
	// the report columns.
	for _, tc := range []struct {
		name  string
		final bool
		text  string
	}{
		{"empty text after a provisional finding", false, ""},
		{"white space final text", true, " \n\t  \r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "retry-"+tc.name, "Disk full")
			inv := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
				if err := req.Turn(ctx, investigations.TurnReport{Usage: investigations.Usage{Output: 2}, Text: "A first look."}); err != nil {
					return investigations.Outcome{}, err
				}
				if tc.final {
					if err := req.Turn(ctx, investigations.TurnReport{Usage: investigations.Usage{Output: 1}, Final: true, Text: tc.text}); err != nil {
						return investigations.Outcome{}, err
					}
				}
				return investigations.Outcome{Text: tc.text}, nil
			})
			if err := handle(t.Context(), e.service(t, inv), run, 1); err != nil {
				t.Fatalf("handle = %v, want nil", err)
			}
			got := e.mustRun(t, run.ID)
			wantFinal(t, got, investigations.RunFailed, investigations.ReasonInvestigatorFailed)
			if got.Report != (investigations.Report{}) {
				t.Errorf("report = %+v, want every report column cleared", got.Report)
			}
		})
	}
}

// openWithPayload opens investigation name with a first event holding
// payload and queues its first run, as ingest does.
func (e *attemptEnv) openWithPayload(t *testing.T, name string, payload []byte) investigations.Run {
	t.Helper()
	inv := newInv(name, "Disk full")
	ev := firingEvent()
	ev.Payload = payload
	var run investigations.Run
	e.write(t, func(ctx context.Context) error {
		id, eventID, err := e.st.Open(ctx, inv, ev)
		if err != nil {
			return err
		}
		inv.ID = id
		run, err = e.svc.QueueFirstRun(ctx, inv, eventID)
		return err
	})
	return run
}

func TestAttemptFilterFailedPrompt(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	run := e.openWithPayload(t, "filter-prompt", []byte("not json"))
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{{Text: reportJSON("s", "f", "", "")}}})
	if err := handle(t.Context(), e.service(t, fake), run, 1); err != nil {
		t.Fatalf("handle = %v, want nil", err)
	}
	wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonFilterFailed)
	if n := len(fake.Requests()); n != 0 {
		t.Errorf("Investigate calls = %d, want 0", n)
	}
}

func TestAttemptFilterFailedReport(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "filter-report", "Disk full")
	huge := strings.Repeat("word ", secretfilter.MaxInput/5+16)
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "short", Calls: []investigatortest.ScriptCall{echoCall("a")}},
		{Text: huge},
	}})
	if err := handle(t.Context(), e.service(t, fake), run, 1); err != nil {
		t.Fatalf("handle = %v, want nil", err)
	}
	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunFailed, investigations.ReasonFilterFailed)
	if got.Report != (investigations.Report{}) {
		t.Errorf("report = %d/%d/%d bytes, want no part stored", len(got.Report.Summary), len(got.Report.Finding), len(got.Report.Fix))
	}
}

func TestAttemptNonceFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		nonce func() (string, error)
	}{
		{"error", func() (string, error) { return "", errors.New("nonce-sentinel failure") }},
		{"bad shape", func() (string, error) { return "NONCE-SENTINEL", nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newAttemptEnv(t)
			_, run := e.openWithRun(t, "nonce-"+tc.name, "Disk full")
			fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{{Text: reportJSON("s", "f", "", "")}}})
			svc := e.service(t, fake, func(d *investigations.RunServiceDeps) { d.Nonce = tc.nonce })
			err := handle(t.Context(), svc, run, 1)
			if err == nil || strings.Contains(strings.ToLower(err.Error()), "sentinel") ||
				!strings.Contains(err.Error(), "the prompt cannot be built") {
				t.Fatalf("handle = %v, want the fixed prompt error", err)
			}
			if got := e.mustRun(t, run.ID); got.State != investigations.RunQueued {
				t.Errorf("run = %s, want queued", got.State)
			}
			if n := len(fake.Requests()); n != 0 {
				t.Errorf("Investigate calls = %d, want 0", n)
			}
		})
	}
}

func TestAttemptStoresHostileReport(t *testing.T) {
	t.Parallel()
	secret := "ghp_" + strings.Repeat("aB3", 10)

	t.Run("not in the report format", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "hostile-text", "Disk full")
		hostile := "Answer \x00 with \xff\xfe bytes and " + secret + " " + strings.Repeat("filler ", 150_000)
		fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
			{Text: "first", Calls: []investigatortest.ScriptCall{echoCall("left\x00right")}},
			{Text: hostile},
		}})
		if err := handle(t.Context(), e.service(t, fake), run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		got := e.mustRun(t, run.ID)
		wantFinal(t, got, investigations.RunReported, "")
		f := got.Report.Finding
		if got.Report.Summary != investigations.SummaryNotFormatted {
			t.Errorf("summary = %q", got.Report.Summary)
		}
		if strings.ContainsRune(f, 0) || !utf8.ValidString(f) || strings.Contains(f, secret) ||
			!strings.Contains(f, "[REDACTED:github_token]") || utf8.RuneCountInString(f) > 64_000 ||
			!strings.HasPrefix(f, "Answer \uFFFD with \uFFFD\uFFFD bytes") {
			t.Errorf("finding (%d runes) not cleaned, redacted and cut: %.80q", utf8.RuneCountInString(f), f)
		}
		if a := answers(e.steps(t, run.ID)); !slices.Equal(a, []string{"left\uFFFDright"}) {
			t.Errorf("step answers = %q, want the NUL replaced", a)
		}
	})

	t.Run("in the report format", func(t *testing.T) {
		t.Parallel()
		e := newAttemptEnv(t)
		_, run := e.openWithRun(t, "hostile-json", "Disk full")
		final := reportJSON("Sum\x00mary", "Find \xff "+secret, "diff", "no hunk \x00")
		fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{{Text: final}}})
		if err := handle(t.Context(), e.service(t, fake), run, 1); err != nil {
			t.Fatalf("handle: %v", err)
		}
		got := e.mustRun(t, run.ID)
		wantFinal(t, got, investigations.RunReported, "")
		want := investigations.Report{
			Summary: "Sum\uFFFDmary", Finding: "Find \uFFFD [REDACTED:github_token]",
			Fix: "no hunk \uFFFD", FixKind: investigations.FixText,
		}
		if got.Report != want {
			t.Errorf("report = %+v, want %+v", got.Report, want)
		}
	})
}

func TestAttemptStepsBound(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "steps-bound", "Disk full")
	calls := make([]investigatortest.ScriptCall, 205)
	for i := range calls {
		calls[i] = echoCall(fmt.Sprintf("call %d", i+1))
	}
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "many", Calls: calls},
		{Text: reportJSON("s", "f", "", "")},
	}})
	if err := handle(t.Context(), e.service(t, fake), run, 1); err != nil {
		t.Fatalf("handle: %v", err)
	}
	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunReported, "")
	steps := e.steps(t, run.ID)
	if len(steps) != 200 || got.StepsOmitted != 5 {
		t.Fatalf("steps = %d, omitted %d; want 200 and 5", len(steps), got.StepsOmitted)
	}
	if steps[0].Answer != "call 1" || steps[199].Answer != "call 200" {
		t.Errorf("steps run %q … %q, want call 1 … call 200", steps[0].Answer, steps[199].Answer)
	}
}

func TestAttemptDroppedStep(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "dropped", "Disk full")
	tools, err := investigator.NewToolset(investigator.Options{Logger: e.discard()}, investigator.Tool{
		Name: "leaky", Title: "Leaky", Description: "Fails the filter.",
		InputSchema: json.RawMessage(`{"type":"object"}`),
		Call: func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
			return investigator.Result{}, fmt.Errorf("leaky: %w", secretfilter.ErrInput)
		},
	})
	if err != nil {
		t.Fatalf("NewToolset: %v", err)
	}
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "first", Calls: []investigatortest.ScriptCall{{Name: "leaky"}}},
		{Text: reportJSON("s", "f", "", "")},
	}})
	svc := e.service(t, fake, func(d *investigations.RunServiceDeps) { d.Tools = tools })
	if err := handle(t.Context(), svc, run, 1); err != nil {
		t.Fatalf("handle: %v", err)
	}
	steps := e.steps(t, run.ID)
	if len(steps) != 1 || steps[0].Outcome != "dropped" || steps[0].Tool != "leaky" ||
		steps[0].Answer != "The result was dropped because it could not be checked for secrets" {
		t.Errorf("steps = %+v, want one dropped step", steps)
	}
}

func TestAttemptClearsEarlierSteps(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "clears", "Disk full")
	e.write(t, func(ctx context.Context) error {
		if _, err := e.st.Start(ctx, run.ID, runT0); err != nil {
			return err
		}
		if err := e.st.Record(ctx, run.ID, investigations.RunUpdate{
			Steps:      []investigations.StoredStep{{Tool: "echo", Arguments: "{}", Outcome: "ok", Answer: "old", At: runT0}},
			AddOmitted: 3, SetFinding: true, Finding: "old finding",
		}); err != nil {
			return err
		}
		_, err := e.st.Requeue(ctx, run.ID)
		return err
	})
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "first", Calls: []investigatortest.ScriptCall{echoCall("new")}},
		{Text: reportJSON("s", "f", "", "")},
	}})
	if err := handle(t.Context(), e.service(t, fake), run, 2); err != nil {
		t.Fatalf("handle: %v", err)
	}
	got := e.mustRun(t, run.ID)
	if a := answers(e.steps(t, run.ID)); !slices.Equal(a, []string{"new"}) || got.StepsOmitted != 0 {
		t.Errorf("steps = %q omitted %d, want [new] and 0", a, got.StepsOmitted)
	}
	if seqs := e.seqs(t, run.ID); !slices.Equal(seqs, []int64{1}) {
		t.Errorf("seqs = %v, want [1]", seqs)
	}
}

// flakyRuns is a RunRepository that fails the Record call numbered
// failRecord (from 1) and, with failFinish, every Finish; it records the
// updates of the Record calls that succeeded.
type flakyRuns struct {
	investigations.RunRepository
	failRecord int
	failFinish bool

	mu      sync.Mutex
	n       int
	records []investigations.RunUpdate
}

func (f *flakyRuns) Record(ctx context.Context, id int64, u investigations.RunUpdate) error {
	f.mu.Lock()
	f.n++
	n := f.n
	f.mu.Unlock()
	if n == f.failRecord {
		return errors.New("investigations test: record failed")
	}
	if err := f.RunRepository.Record(ctx, id, u); err != nil {
		return err
	}
	f.mu.Lock()
	f.records = append(f.records, u)
	f.mu.Unlock()
	return nil
}

func (f *flakyRuns) Finish(ctx context.Context, id int64, fin investigations.Finish) (bool, error) {
	if f.failFinish {
		return false, errors.New("investigations test: finish failed")
	}
	return f.RunRepository.Finish(ctx, id, fin)
}

func (f *flakyRuns) recorded() []investigations.RunUpdate {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.records)
}

func TestAttemptTurnWriteFailureCarriesOver(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "carry", "Disk full")
	flaky := &flakyRuns{RunRepository: e.st, failRecord: 2}
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "one", Calls: []investigatortest.ScriptCall{echoCall("one")}, Usage: investigations.Usage{Output: 10}},
		{Text: "two", Calls: []investigatortest.ScriptCall{echoCall("two")}, Usage: investigations.Usage{Output: 20}},
		{Text: reportJSON("s", "f", "", ""), Usage: investigations.Usage{Output: 5}},
	}})
	svc := e.service(t, fake, func(d *investigations.RunServiceDeps) { d.Runs = flaky })
	if err := handle(t.Context(), svc, run, 1); err != nil {
		t.Fatalf("handle: %v", err)
	}
	recs := flaky.recorded()
	// Turn 1's Record, then turn 3's carrying turn 2's spend and step.
	if len(recs) < 2 {
		t.Fatalf("records = %d, want at least 2", len(recs))
	}
	if r := recs[1]; r.AddSpend.Turns != 2 || r.AddSpend.Tokens != 25 || !slices.Equal(answers(r.Steps), []string{"one", "two"}) {
		t.Errorf("record after the failure = spend %+v steps %q, want 2 turns, 25 tokens, [one two]", r.AddSpend, answers(r.Steps))
	}
	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunReported, "")
	if got.Spend.Tokens != 35 || got.Spend.Turns != 3 {
		t.Errorf("spend = %+v, want 35 tokens, 3 turns", got.Spend)
	}
	if a := answers(e.steps(t, run.ID)); !slices.Equal(a, []string{"one", "two"}) {
		t.Errorf("steps = %q", a)
	}
}

func TestAttemptEndWriteFailure(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "end-fail", "Disk full")
	flaky := &flakyRuns{RunRepository: e.st, failFinish: true}
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{{Text: reportJSON("s", "f", "", "")}}})
	svc := e.service(t, fake, func(d *investigations.RunServiceDeps) { d.Runs = flaky })
	err := handle(t.Context(), svc, run, 1)
	if err == nil || !strings.Contains(err.Error(), "finish failed") {
		t.Fatalf("handle = %v, want the Finish error", err)
	}
	if got := e.mustRun(t, run.ID); got.State.Final() {
		t.Errorf("run = %s, want not final", got.State)
	}
}

func TestAttemptResolvedEventDoesNotStop(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	inv, run := e.openWithRun(t, "resolved", "Disk full")
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "first", Calls: []investigatortest.ScriptCall{echoCall("a")}},
		{Text: reportJSON("s", "f", "", "")},
	}})
	wrapped := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		e.write(t, func(ctx context.Context) error {
			return e.st.Attach(ctx, inv.ID, investigations.Event{
				State: investigations.StateResolved, Severity: investigations.SeverityHigh, At: runT0,
				Payload: []byte(`{"state":"CLOSED"}`),
			})
		})
		return fake.Investigate(ctx, req)
	})
	if err := handle(t.Context(), e.service(t, wrapped), run, 1); err != nil {
		t.Fatalf("handle: %v", err)
	}
	wantFinal(t, e.mustRun(t, run.ID), investigations.RunReported, "")
}

func TestAttemptRefusalRace(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "race", "Disk full")

	type call struct {
		text               string
		startedAfterTurn   bool
		finishedBeforeTurn bool
		answer             investigator.Answer
	}
	var (
		mu        sync.Mutex
		calls     []call
		slow      investigator.Answer
		turnErr   error
		turnBegan atomic.Bool
		turnEnded atomic.Bool
	)
	inv := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		// A call that finishes while Turn refuses: it must answer ended.
		slowDone := make(chan struct{})
		go func() {
			defer close(slowDone)
			slow = req.Tools.Call(ctx, req.Run, "slow", nil)
		}()
		<-e.h.SlowStarted

		// Calls finishing on another goroutine all through the refusal,
		// until one starts after Turn returned.
		loopDone := make(chan struct{})
		go func() {
			defer close(loopDone)
			for i := 0; i < 10_000; i++ {
				after := turnEnded.Load()
				text := fmt.Sprintf("call %d", i)
				args, _ := json.Marshal(map[string]string{"text": text})
				a := req.Tools.Call(ctx, req.Run, "echo", args)
				mu.Lock()
				calls = append(calls, call{text: text, startedAfterTurn: after, finishedBeforeTurn: !turnBegan.Load(), answer: a})
				mu.Unlock()
				if after {
					return
				}
			}
		}()
		turnBegan.Store(true)
		turnErr = req.Turn(ctx, investigations.TurnReport{Usage: investigations.Usage{Output: 100}, Text: "racing"})
		turnEnded.Store(true)
		<-loopDone
		<-slowDone
		return investigations.Outcome{Text: "racing"}, fmt.Errorf("refused: %w", turnErr)
	})
	svc := e.service(t, inv, withBudget(investigations.Budget{Tokens: 100, Turns: 30, Time: time.Minute}))
	if err := await(t, handleAsync(t.Context(), svc, run, 1)); err != nil {
		t.Fatalf("handle: %v", err)
	}

	if !errors.Is(turnErr, investigations.ErrBudget) {
		t.Fatalf("Turn = %v, want ErrBudget", turnErr)
	}
	if slow.Outcome != investigator.OutcomeEnded {
		t.Errorf("slow call = %s, want ended", slow.Outcome)
	}
	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunFailed, investigations.ReasonBudgetTokens)

	stored := map[string]bool{}
	for _, s := range e.steps(t, run.ID) {
		if s.Tool != "echo" {
			t.Errorf("stored step of %q, want echo only", s.Tool)
		}
		stored[s.Answer] = true
	}
	okCalls, before := 0, 0
	for _, c := range calls {
		if c.startedAfterTurn && c.answer.Outcome != investigator.OutcomeEnded {
			t.Errorf("%s started after the refusal answered %s, want ended", c.text, c.answer.Outcome)
		}
		if c.answer.Outcome != investigator.OutcomeOK && stored[c.text] {
			t.Errorf("%s answered %s but was stored", c.text, c.answer.Outcome)
		}
		if c.answer.Outcome == investigator.OutcomeOK {
			okCalls++
		}
		if c.finishedBeforeTurn {
			before++
		}
	}
	if len(stored) > okCalls {
		t.Errorf("stored %d steps, more than the %d calls answered ok", len(stored), okCalls)
	}
	if kept := len(stored) + got.StepsOmitted; kept < before {
		t.Errorf("stored %d and omitted %d, fewer than the %d calls finished before Turn", len(stored), got.StepsOmitted, before)
	}
}

func TestAttemptCountsSpendAfterRefusal(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "after-refusal", "Disk full")
	var second error
	inv := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		err := req.Turn(ctx, investigations.TurnReport{Usage: investigations.Usage{Output: 100}, Text: "one"})
		if !errors.Is(err, investigations.ErrBudget) {
			return investigations.Outcome{}, errors.New("investigations test: the first turn was not refused")
		}
		// One more answer spent past the refusal, as the cli may.
		second = req.Turn(ctx, investigations.TurnReport{Usage: investigations.Usage{Output: 7}, Text: "two"})
		return investigations.Outcome{Text: "two"}, fmt.Errorf("refused: %w", err)
	})
	svc := e.service(t, inv, withBudget(investigations.Budget{Tokens: 100, Turns: 30, Time: time.Minute}))
	if err := handle(t.Context(), svc, run, 1); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if !errors.Is(second, investigations.ErrBudget) {
		t.Errorf("second Turn = %v, want ErrBudget", second)
	}
	got := e.mustRun(t, run.ID)
	wantFinal(t, got, investigations.RunFailed, investigations.ReasonBudgetTokens)
	if got.Spend.Tokens != 107 || got.Spend.Turns != 2 || got.Report.Finding != "two" {
		t.Errorf("spend = %+v, finding %q; want 107 tokens, 2 turns, finding two", got.Spend, got.Report.Finding)
	}
}

// gateClock is a runClock whose next Now, once armed, waits until the
// test opens the gate. It parks the recorder in the middle of a step: the
// recorder reads the clock between deciding to keep a step and keeping
// it.
type gateClock struct {
	*runClock

	mu      sync.Mutex
	gate    chan struct{}
	entered chan struct{}
}

// arm makes the next Now close entered, then wait for gate.
func (c *gateClock) arm(entered, gate chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entered, c.gate = entered, gate
}

func (c *gateClock) Now() time.Time {
	c.mu.Lock()
	entered, gate := c.entered, c.gate
	c.entered, c.gate = nil, nil
	c.mu.Unlock()
	if gate != nil {
		close(entered)
		<-gate
	}
	return c.runClock.Now()
}

// TestAttemptRefusalWindow parks a step in the recorder, after the run's
// lock decided to record it, while Turn refuses: Turn's Close waits for
// the step, and the step, which ends after the refusal, is not kept.
func TestAttemptRefusalWindow(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	_, run := e.openWithRun(t, "window", "Disk full")
	gc := &gateClock{runClock: e.clock}
	var (
		echo    investigator.Answer
		turnErr error
	)
	inv := investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		entered, gate := make(chan struct{}), make(chan struct{})
		gc.arm(entered, gate)
		callDone := make(chan struct{})
		go func() {
			defer close(callDone)
			echo = req.Tools.Call(ctx, req.Run, "echo", json.RawMessage(`{"text":"in the window"}`))
		}()
		<-entered // the recorder holds the run's lock, between its decision and the step
		turnDone := make(chan struct{})
		go func() {
			defer close(turnDone)
			turnErr = req.Turn(ctx, investigations.TurnReport{Usage: investigations.Usage{Output: 100}, Text: "refused"})
		}()
		<-req.Run.Done() // Turn decided and is closing the run, waiting for the step
		close(gate)
		<-callDone
		<-turnDone
		return investigations.Outcome{Text: "refused"}, fmt.Errorf("refused: %w", turnErr)
	})
	svc := e.service(t, inv, withBudget(investigations.Budget{Tokens: 100, Turns: 30, Time: time.Minute}),
		func(d *investigations.RunServiceDeps) { d.Clock = gc })
	if err := await(t, handleAsync(t.Context(), svc, run, 1)); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if !errors.Is(turnErr, investigations.ErrBudget) || echo.Outcome != investigator.OutcomeOK {
		t.Fatalf("Turn = %v, echo = %s; want ErrBudget and ok (the call finished while the run was open)", turnErr, echo.Outcome)
	}
	wantFinal(t, e.mustRun(t, run.ID), investigations.RunFailed, investigations.ReasonBudgetTokens)
	if steps := e.steps(t, run.ID); len(steps) != 0 {
		t.Errorf("steps = %+v, want none: the step ended after the refusal", steps)
	}
}

func TestAttemptLogs(t *testing.T) {
	t.Parallel()
	e := newAttemptEnv(t)
	const (
		payloadSentinel = "PAYLOADSENTINEL"
		reportSentinel  = "REPORTSENTINEL"
		toolSentinel    = "TOOLSENTINEL"
		emailSentinel   = "emailsentinel@example.com"
	)
	run := e.openWithPayload(t, "logs", []byte(`{"note":"`+payloadSentinel+`"}`))
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "first " + reportSentinel, Calls: []investigatortest.ScriptCall{echoCall(toolSentinel)}, Usage: investigations.Usage{Output: 3}},
		{Text: reportJSON("s "+reportSentinel, "f "+reportSentinel, "text", "x "+reportSentinel), Usage: investigations.Usage{Output: 4}},
	}})
	svc := e.service(t, fake)
	before := len(e.logs.lines(t))
	if err := handle(t.Context(), svc, run, 1); err != nil {
		t.Fatalf("handle: %v", err)
	}
	lines := e.logs.lines(t)[before:]
	if len(lines) != 1 {
		t.Fatalf("log lines = %v, want one", lines)
	}
	l := lines[0]
	want := map[string]any{
		"msg": msgRunEnded, "investigation_id": float64(run.InvestigationID), "run_id": float64(run.ID),
		"state": "reported", "end_reason": "", "attempt": float64(1), "tokens": float64(7), "turns": float64(2),
		"running_ms": float64(0), "level": "INFO",
	}
	for k, v := range want {
		if l[k] != v {
			t.Errorf("log %s = %v, want %v", k, l[k], v)
		}
	}

	// A stop with a member's email, ended at the check.
	run2 := e.openWithPayload(t, "logs-2", []byte(`{"note":"`+payloadSentinel+`"}`))
	e.write(t, func(ctx context.Context) error {
		return e.st.RequestStop(ctx, run2.ID, emailSentinel, runT0)
	})
	if err := handle(t.Context(), svc, run2, 1); err != nil {
		t.Fatalf("handle: %v", err)
	}
	all := e.logs.String()
	for _, s := range []string{payloadSentinel, reportSentinel, toolSentinel, emailSentinel} {
		if strings.Contains(all, s) {
			t.Errorf("a log line holds %s", s)
		}
	}
}

// discard returns a logger that writes nothing.
func (e *attemptEnv) discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
