package investigatortest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// endBound is how soon an adapter returns once its context ends (ADR 0024
// §2). It is the one real-time assertion of the test set.
const endBound = time.Second

// deadline is the time budget of the deadline scenario: shorter than
// slowTimeout, so the run's context ends the slow call.
const deadline = 200 * time.Millisecond

// guard bounds every other wait of the test set, so that an adapter that
// hangs fails the test instead of holding it up. It asserts nothing about
// time.
const guard = 30 * time.Second

// The values of a request the test set makes.
const (
	testModel  = "claude-conformance-1"
	testSystem = "System text of the conformance set."
	testPrompt = "Prompt text of the conformance set."
)

// testInfo is the run every scenario opens.
var testInfo = investigator.RunInfo{ID: 41, ProjectID: 7}

// Observer is what RunConformance reads of the scripted model through the
// adapter under test (ADR 0024 §17). Fake has it; the test of a real
// adapter wraps the adapter so that these methods report what its fake
// model (a fake claude executable, a fake Messages server) received.
type Observer interface {
	// Requests returns one request for each Investigate call, not one for
	// each request to the model, in order, with Model, System and Prompt as
	// the model received them. Its other fields may be zero.
	Requests() []investigations.Request
	// Received returns one entry for each turn the model was asked for, in
	// order: the texts of the tool answers it had received for that turn,
	// none for the first.
	Received() [][]string
	// Offered returns the names of the tools offered to the model by the
	// latest Investigate call, as Toolset.Tools named them.
	Offered() []string
	// StopsAtRefusal reports whether the model is asked for no turn after
	// Turn refuses one: true for Fake and the api adapter. The cli adapter
	// may spend one answer past a refusal (ADR 0024 §17 and Consequences).
	StopsAtRefusal() bool
}

// RunConformance is the shared adapter test set (ADR 0024 §17). For each
// scenario it builds a harness and a script, calls newAdapter with both,
// then opens a run on the harness's Runs, watches its steps through the
// run's recorder, and calls Investigate once. The run's ID is 41 and its
// ProjectID 7.
//
// The adapter newAdapter returns must also be an Observer, reporting what
// the scripted model received. The
// scenarios run one at a time, so that a child process or a server of the
// adapter's test does not compete with another for the 1-second bound.
func RunConformance(t *testing.T, newAdapter func(t *testing.T, h Harness, s Script) investigations.Investigator) {
	t.Helper()

	scenarios := []struct {
		name string
		run  func(t *testing.T, c conformance)
	}{
		{"final text after tool calls", finalAfterCalls},
		{"several calls in one answer", severalCalls},
		{"request and tool answers reach the model", requestReachesModel},
		{"refusal by Turn", refusal},
		{"deadline in the middle of a turn", deadlineMidTurn},
		{"cancellation in the middle of a turn", cancelMidTurn},
		{"unknown tool", unknownTool},
		{"transport failure", transportFailure},
		{"thinking never in the text", thinkingHidden},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) { sc.run(t, conformance(newAdapter)) })
	}
}

// conformance makes the adapter under test.
type conformance func(t *testing.T, h Harness, s Script) investigations.Investigator

// result is what one Investigate call gave.
type result struct {
	out investigations.Outcome
	err error
}

// recorded is one step as the run's recorder got it.
type recorded struct {
	investigator.Step
	// afterRefusal says the step came after Turn had closed the run and
	// refused.
	afterRefusal bool
}

// session is one scenario's run of the adapter under test.
type session struct {
	t        *testing.T
	h        Harness
	adapter  investigations.Investigator
	observer Observer
	run      *investigator.Run

	// refuseAt, when above 0, is the turn (counted from 1) that Turn
	// refuses with refusal, after closing the run as the domain does.
	refuseAt int
	refusal  error

	// turned is closed at the first Turn.
	turned     chan struct{}
	turnedOnce sync.Once

	mu      sync.Mutex
	turns   []investigations.TurnReport
	steps   []recorded
	refused bool
}

// start builds the harness and the adapter for script. The run is not open
// yet: open opens it.
func (c conformance) start(t *testing.T, script Script) *session {
	t.Helper()

	s := &session{t: t, h: NewHarness(t), turned: make(chan struct{})}
	s.adapter = c(t, s.h, script)
	if s.adapter == nil {
		t.Fatal("investigatortest: newAdapter returned nil")
	}
	obs, ok := s.adapter.(Observer)
	if !ok {
		t.Fatalf("investigatortest: the adapter, a %T, is not an Observer", s.adapter)
	}
	s.observer = obs
	return s
}

// open opens the run on ctx, as the domain does, after the adapter is
// built, so building it spends nothing of a deadline.
func (s *session) open(ctx context.Context) {
	s.run = s.h.Runs.Open(ctx, testInfo, s.record)
	s.t.Cleanup(s.run.Close)
}

// record is the run's recorder.
func (s *session) record(step investigator.Step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, recorded{Step: step, afterRefusal: s.refused})
}

// turn is the Turn of the request: it records the report and refuses turn
// refuseAt when it is not final, closing the run first as the domain does
// (ADR 0024 §2, §12.4).
func (s *session) turn(_ context.Context, r investigations.TurnReport) error {
	s.mu.Lock()
	s.turns = append(s.turns, r)
	n := len(s.turns)
	s.mu.Unlock()
	s.turnedOnce.Do(func() { close(s.turned) })
	if s.refuseAt == 0 || n != s.refuseAt || r.Final {
		return nil
	}
	s.run.Close()
	s.mu.Lock()
	s.refused = true
	s.mu.Unlock()
	return s.refusal
}

// request returns the request the scenarios send.
func (s *session) request() investigations.Request {
	return investigations.Request{
		Run:    s.run,
		Tools:  s.h.Tools,
		Model:  testModel,
		System: testSystem,
		Prompt: testPrompt,
		Limits: investigations.Limits{Tokens: 200_000, Turns: 30},
		Turn:   s.turn,
	}
}

// investigate calls Investigate in a goroutine of its own.
func (s *session) investigate(ctx context.Context) <-chan result {
	done := make(chan result, 1)
	req := s.request()
	go func() {
		out, err := s.adapter.Investigate(ctx, req)
		done <- result{out: out, err: err}
	}()
	return done
}

// wait returns what Investigate gave, failing the test if it gives nothing
// within guard.
func (s *session) wait(done <-chan result) result {
	s.t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(guard):
		s.t.Fatalf("Investigate did not return within %v", guard)
		return result{}
	}
}

// runToEnd opens the run and calls Investigate on a context that does not
// end, and waits for it.
func (s *session) runToEnd() result {
	s.t.Helper()
	ctx := s.t.Context()
	s.open(ctx)
	return s.wait(s.investigate(ctx))
}

// returnsWithinBound waits for ctx to end, then asserts that Investigate
// returns within endBound of it (ADR 0024 §2).
func (s *session) returnsWithinBound(ctx context.Context, done <-chan result) result {
	s.t.Helper()
	select {
	case r := <-done:
		// Both may be ready when this goroutine was slow to get here.
		if ctx.Err() == nil {
			s.t.Fatalf("Investigate returned before its context ended: %v", r.err)
		}
		return r
	case <-ctx.Done():
	case <-time.After(guard):
		s.t.Fatalf("the context did not end within %v", guard)
	}
	select {
	case r := <-done:
		return r
	case <-time.After(endBound):
		s.t.Errorf("Investigate did not return within %v of the end of its context", endBound)
	}
	return s.wait(done)
}

// waitFor waits until ch receives, failing the test if Investigate returns
// first or nothing comes within guard. what names the event.
func (s *session) waitFor(ch <-chan struct{}, what string, done <-chan result) {
	s.t.Helper()
	select {
	case <-ch:
	case r := <-done:
		s.t.Fatalf("Investigate returned before %s: %v", what, r.err)
	case <-time.After(guard):
		s.t.Fatalf("%s did not happen within %v", what, guard)
	}
}

// turnReports returns the reports Turn got.
func (s *session) turnReports() []investigations.TurnReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.turns)
}

// recordedSteps returns the steps the recorder got.
func (s *session) recordedSteps() []recorded {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.steps)
}

// call returns a script call of tool with the arguments {"text": text}, or
// {} when text is "".
func call(t *testing.T, tool, text string) ScriptCall {
	t.Helper()
	if text == "" {
		return ScriptCall{Name: tool, Args: json.RawMessage(`{}`)}
	}
	args, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		t.Fatalf("arguments: %v", err)
	}
	return ScriptCall{Name: tool, Args: args}
}

// wantTurns checks the turns' usage, Final and Text against want.
func wantTurns(t *testing.T, got []investigations.TurnReport, script Script, texts ...string) {
	t.Helper()
	if len(got) != len(texts) {
		t.Fatalf("Turn was called %d times, want %d: %+v", len(got), len(texts), got)
	}
	for i, r := range got {
		st := script.Turns[i]
		if r.Usage != st.Usage {
			t.Errorf("turn %d: Usage = %+v, want %+v", i+1, r.Usage, st.Usage)
		}
		if wantFinal := len(st.Calls) == 0; r.Final != wantFinal {
			t.Errorf("turn %d: Final = %v, want %v", i+1, r.Final, wantFinal)
		}
		if r.Text != texts[i] {
			t.Errorf("turn %d: Text = %q, want %q", i+1, r.Text, texts[i])
		}
	}
}

// wantEcho checks that step is an answered call of echo with text.
func wantEcho(t *testing.T, step recorded, text string) {
	t.Helper()
	if step.Tool != toolEcho || step.Answer.Outcome != investigator.OutcomeOK || step.Answer.Text != text {
		t.Errorf("step = %s %s %q, want echo ok %q", step.Tool, step.Answer.Outcome, step.Answer.Text, text)
	}
	if !strings.Contains(step.Arguments, text) {
		t.Errorf("step arguments %q do not hold %q", step.Arguments, text)
	}
}

// finalAfterCalls: a final text after tool calls, with Turn once per turn
// with the script's usage and Final only on the last, and each call going
// through Tools.Call (ADR 0024 §17).
func finalAfterCalls(t *testing.T, c conformance) {
	script := Script{Turns: []ScriptTurn{
		{
			Text:  "First look at the alert.",
			Calls: []ScriptCall{call(t, toolEcho, "first answer")},
			Usage: investigations.Usage{Input: 1200, CacheCreation: 300, CacheRead: 5000, Output: 80},
		},
		{
			Calls: []ScriptCall{call(t, toolEcho, "second answer")},
			Usage: investigations.Usage{Input: 40, CacheRead: 6500, Output: 60},
		},
		{
			Text:  "The final report.",
			Usage: investigations.Usage{Input: 30, CacheCreation: 10, CacheRead: 7000, Output: 400},
		},
	}}
	s := c.start(t, script)
	r := s.runToEnd()

	if r.err != nil {
		t.Errorf("Investigate error = %v, want nil", r.err)
	}
	if r.out.Text != "The final report." {
		t.Errorf("Outcome.Text = %q, want the final text", r.out.Text)
	}
	// The second answer holds no text: the latest text is the first's.
	wantTurns(t, s.turnReports(), script, "First look at the alert.", "First look at the alert.", "The final report.")
	steps := s.recordedSteps()
	if len(steps) != 2 {
		t.Fatalf("%d steps recorded, want 2: %+v", len(steps), steps)
	}
	wantEcho(t, steps[0], "first answer")
	wantEcho(t, steps[1], "second answer")
}

// severalCalls: several tool calls in one answer, with one Turn (ADR 0024
// §17).
func severalCalls(t *testing.T, c conformance) {
	answers := []string{"answer one", "answer two", "answer three"}
	script := Script{Turns: []ScriptTurn{
		{
			Text:  "Three lookups at once.",
			Calls: []ScriptCall{call(t, toolEcho, answers[0]), call(t, toolEcho, answers[1]), call(t, toolEcho, answers[2])},
			Usage: investigations.Usage{Input: 500, Output: 90},
		},
		{Text: "Done after three lookups.", Usage: investigations.Usage{Input: 60, Output: 200}},
	}}
	s := c.start(t, script)
	r := s.runToEnd()

	if r.err != nil || r.out.Text != "Done after three lookups." {
		t.Errorf("Investigate = %q, %v; want the final text and nil", r.out.Text, r.err)
	}
	wantTurns(t, s.turnReports(), script, "Three lookups at once.", "Done after three lookups.")
	steps := s.recordedSteps()
	if len(steps) != len(answers) {
		t.Fatalf("%d steps recorded, want %d: %+v", len(steps), len(answers), steps)
	}
	// The calls of one answer may run in any order.
	for _, want := range answers {
		i := slices.IndexFunc(steps, func(st recorded) bool { return st.Answer.Text == want })
		if i < 0 {
			t.Errorf("no step answered %q", want)
			continue
		}
		wantEcho(t, steps[i], want)
	}
	received := s.observer.Received()
	if len(received) != 2 {
		t.Fatalf("the model was asked for %d turns, want 2", len(received))
	}
	for _, want := range answers {
		if !slices.Contains(received[1], want) {
			t.Errorf("the second turn did not receive %q: %q", want, received[1])
		}
	}
}

// requestReachesModel: System, Prompt and Model reach the model, a tool
// answer reaches the next turn, and the listing comes from Tools.Tools
// (ADR 0024 §17).
func requestReachesModel(t *testing.T, c conformance) {
	script := Script{Turns: []ScriptTurn{
		{Text: "One lookup.", Calls: []ScriptCall{call(t, toolEcho, "answer for the next turn")}},
		{Text: "Final text."},
	}}
	s := c.start(t, script)
	r := s.runToEnd()

	if r.err != nil || r.out.Text != "Final text." {
		t.Errorf("Investigate = %q, %v; want the final text and nil", r.out.Text, r.err)
	}
	requests := s.observer.Requests()
	if len(requests) != 1 {
		t.Fatalf("the model got %d requests, want 1", len(requests))
	}
	got := requests[0]
	if got.Model != testModel || got.System != testSystem || got.Prompt != testPrompt {
		t.Errorf("the model got Model %q, System %q, Prompt %q; want %q, %q, %q",
			got.Model, got.System, got.Prompt, testModel, testSystem, testPrompt)
	}
	if n := s.h.listed.count(testInfo.ID); n == 0 {
		t.Error("Tools.Tools never listed the tools for the run")
	}
	offered := slices.Sorted(slices.Values(s.observer.Offered()))
	if want := []string{toolEcho, toolSlow}; !slices.Equal(offered, want) {
		t.Errorf("the model was offered %q, want %q", offered, want)
	}
	received := s.observer.Received()
	if len(received) != 2 {
		t.Fatalf("the model was asked for %d turns, want 2", len(received))
	}
	if len(received[0]) != 0 {
		t.Errorf("the first turn received tool answers: %q", received[0])
	}
	if !slices.Contains(received[1], "answer for the next turn") {
		t.Errorf("the second turn did not receive the tool answer: %q", received[1])
	}
}

// refusal: a refusal by Turn, which closes the run first as the domain
// does: no later Turn, no step recorded after it, no further request to the
// model, and the text so far with an error that wraps the refusal (ADR 0024
// §2, §17).
func refusal(t *testing.T, c conformance) {
	script := Script{Turns: []ScriptTurn{
		{Text: "Looking.", Calls: []ScriptCall{call(t, toolEcho, "looked once")}, Usage: investigations.Usage{Input: 100, Output: 10}},
		{
			Text:  "Second look.",
			Calls: []ScriptCall{call(t, toolEcho, "looked twice"), call(t, toolEcho, "looked again")},
			Usage: investigations.Usage{Input: 200, Output: 20},
		},
		{Text: "Never asked for.", Usage: investigations.Usage{Input: 300, Output: 30}},
	}}
	s := c.start(t, script)
	refused := &investigations.BudgetError{Reason: investigations.ReasonBudgetTurns}
	s.refuseAt, s.refusal = 2, refused
	r := s.runToEnd()

	if !errors.Is(r.err, refused) {
		t.Errorf("Investigate error = %v, want one wrapping the refusal", r.err)
	}
	if r.out.Text != "Second look." {
		t.Errorf("Outcome.Text = %q, want the text so far", r.out.Text)
	}
	wantTurns(t, s.turnReports(), script, "Looking.", "Second look.")
	steps := s.recordedSteps()
	if len(steps) == 0 {
		t.Fatal("no step recorded")
	}
	wantEcho(t, steps[0], "looked once")
	// This holds by investigator.Run itself, which records no step once
	// closed, so it cannot fail for an adapter; it stays for §17.
	for _, st := range steps {
		if st.afterRefusal {
			t.Errorf("a step was recorded after the refusal: %s %q", st.Tool, st.Answer.Text)
		}
	}
	// api: no further request. The cli adapter may spend one answer past
	// a refusal (ADR 0024 §17 and Consequences).
	n := len(s.observer.Received())
	if s.observer.StopsAtRefusal() && n != 2 {
		t.Errorf("the model was asked for %d turns, want 2", n)
	}
	if n < 2 {
		t.Errorf("the model was asked for %d turns, want at least 2", n)
	}
}

// deadlineMidTurn: a deadline in the middle of a turn, answered within 1
// second with the context's cause (ADR 0024 §2, §17).
func deadlineMidTurn(t *testing.T, c conformance) {
	script := Script{Turns: []ScriptTurn{
		{Text: "Waiting on a slow tool.", Calls: []ScriptCall{call(t, toolSlow, "")}},
		{Text: "Never reached."},
	}}
	s := c.start(t, script)
	cause := errors.New("conformance deadline")
	ctx, cancel := context.WithTimeoutCause(t.Context(), deadline, cause)
	defer cancel()
	s.open(ctx)
	r := s.returnsWithinBound(ctx, s.investigate(ctx))

	if !errors.Is(r.err, cause) {
		t.Errorf("Investigate error = %v, want one wrapping the context's cause", r.err)
	}
	if r.out.Text == "Never reached." {
		t.Error("Outcome.Text is that of a turn after the deadline")
	}
	select {
	case <-s.h.SlowStarted:
	default:
		t.Log("the deadline came before the slow tool started: this run did not test a deadline in the middle of a turn")
	}
}

// cancelMidTurn: a cancellation in the middle of a turn, answered within 1
// second with the context's cause and the text so far (ADR 0024 §2, §17).
func cancelMidTurn(t *testing.T, c conformance) {
	script := Script{Turns: []ScriptTurn{
		{Text: "Waiting on a slow tool.", Calls: []ScriptCall{call(t, toolSlow, "")}},
		{Text: "Never reached."},
	}}
	s := c.start(t, script)
	cause := errors.New("conformance cancellation")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	s.open(ctx)
	done := s.investigate(ctx)
	// For the cli adapter the first Turn and the child's call run side by
	// side: wait for both, so the turn is surely in its middle.
	s.waitFor(s.h.SlowStarted, "the slow tool started", done)
	s.waitFor(s.turned, "the first Turn", done)
	cancel(cause)
	r := s.returnsWithinBound(ctx, done)

	if !errors.Is(r.err, cause) {
		t.Errorf("Investigate error = %v, want one wrapping the context's cause", r.err)
	}
	if r.out.Text != "Waiting on a slow tool." {
		t.Errorf("Outcome.Text = %q, want the text so far", r.out.Text)
	}
	if n := len(s.turnReports()); n != 1 {
		t.Errorf("Turn was called %d times, want 1", n)
	}
}

// unknownTool: an unknown tool is refused while the run goes on (ADR 0024
// §17).
func unknownTool(t *testing.T, c conformance) {
	script := Script{Turns: []ScriptTurn{
		{Text: "Trying a tool.", Calls: []ScriptCall{call(t, "no_such_tool", "")}},
		{Text: "Went on after the refusal."},
	}}
	s := c.start(t, script)
	r := s.runToEnd()

	if r.err != nil || r.out.Text != "Went on after the refusal." {
		t.Errorf("Investigate = %q, %v; want the final text and nil", r.out.Text, r.err)
	}
	wantTurns(t, s.turnReports(), script, "Trying a tool.", "Went on after the refusal.")
	steps := s.recordedSteps()
	if len(steps) != 1 {
		t.Fatalf("%d steps recorded, want 1: %+v", len(steps), steps)
	}
	if steps[0].Tool != "unknown tool" || steps[0].Answer.Outcome != investigator.OutcomeRefused {
		t.Errorf("step = %s %s, want unknown tool refused", steps[0].Tool, steps[0].Answer.Outcome)
	}
	received := s.observer.Received()
	if len(received) != 2 || !slices.Contains(received[1], steps[0].Answer.Text) {
		t.Errorf("the second turn did not receive the refusal %q: %q", steps[0].Answer.Text, received)
	}
}

// sentinel is in every text of the failure scripts, so an error that holds
// any of them holds it.
const sentinel = "sentinel"

// transportFailure: a transport failure answers an error of fixed text
// holding no script sentinel, and ErrPermanent is passed through (ADR 0024
// §2, §17).
func transportFailure(t *testing.T, c conformance) {
	tests := []struct {
		name      string
		failAt    int
		fail      error
		permanent bool
	}{
		{"plain", 2, errors.New(sentinel + " transport failure"), false},
		{"permanent", 1, fmt.Errorf("%s permanent failure: %w", sentinel, investigations.ErrPermanent), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			script := Script{
				Turns: []ScriptTurn{
					{
						Text:     sentinel + " text of the first turn",
						Thinking: sentinel + " thinking of the first turn",
						Calls:    []ScriptCall{call(t, toolEcho, sentinel+" tool answer")},
					},
					{Text: sentinel + " final text"},
				},
				FailAt: tt.failAt,
				Fail:   tt.fail,
			}
			s := c.start(t, script)
			r := s.runToEnd()

			if r.err == nil {
				t.Fatal("Investigate error = nil, want the failure")
			}
			if got := errors.Is(r.err, investigations.ErrPermanent); got != tt.permanent {
				t.Errorf("errors.Is(err, ErrPermanent) = %v, want %v", got, tt.permanent)
			}
			if strings.Contains(strings.ToLower(r.err.Error()), sentinel) {
				t.Errorf("the error text holds script text: %q", r.err.Error())
			}
			if n := len(s.turnReports()); n != tt.failAt-1 {
				t.Errorf("Turn was called %d times, want %d", n, tt.failAt-1)
			}
		})
	}
}

// thinkingHidden: thinking text is never in Outcome.Text or TurnReport.Text
// (ADR 0024 §2, §17).
func thinkingHidden(t *testing.T, c conformance) {
	const hidden = "hidden thinking"
	script := Script{Turns: []ScriptTurn{
		{Text: "Visible text one.", Thinking: hidden + " one", Calls: []ScriptCall{call(t, toolEcho, "one")}},
		{Thinking: hidden + " two", Calls: []ScriptCall{call(t, toolEcho, "two")}},
		{Text: "Visible final text.", Thinking: hidden + " three"},
	}}
	s := c.start(t, script)
	r := s.runToEnd()

	if r.err != nil {
		t.Errorf("Investigate error = %v, want nil", r.err)
	}
	if strings.Contains(r.out.Text, hidden) || r.out.Text != "Visible final text." {
		t.Errorf("Outcome.Text = %q, want the final text and no thinking", r.out.Text)
	}
	got := s.turnReports()
	for i, tr := range got {
		if strings.Contains(tr.Text, hidden) {
			t.Errorf("turn %d: Text holds thinking: %q", i+1, tr.Text)
		}
	}
	// A thinking-only answer leaves the latest text as it was.
	wantTurns(t, got, script, "Visible text one.", "Visible text one.", "Visible final text.")
}
