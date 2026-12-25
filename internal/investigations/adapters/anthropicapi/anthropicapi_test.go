package anthropicapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

const (
	testRunID  = 42
	testModel  = "claude-test"
	testSystem = "System text of the test."
	testPrompt = "Prompt text of the test."

	// sentinel is in every text of the API that must reach no error and no
	// log line.
	sentinel = "sentinel"
	// testRequestID is the request id of the replies.
	testRequestID = "req_abc123"
)

// The tools of a rig, in the order of its tool set, which is not that of the
// alphabet.
const (
	toolSlow   = "slow"   // sends on rig.slow, then waits for the end of its call
	toolEcho   = "echo"   // answers its text
	toolCount  = "count"  // counts its calls
	toolRefuse = "refuse" // answers an error the model can act on
	toolEmpty  = "empty"  // answers an empty text
)

// echoSchema has its members in no particular order and characters that some
// encoders escape.
const echoSchema = `{"type":"object","required":["text"],"properties":{"text":{"type":"string","description":"a < b && c"}},"additionalProperties":false}`

// rig is an adapter that New made, with a fake API, a tool set and one run.
// Investigate runs in the test's goroutine, and so do Turn and the recorder.
type rig struct {
	t       *testing.T
	api     *fakeAPI
	adapter *Adapter
	log     bytes.Buffer
	runs    *investigator.Runs
	run     *investigator.Run // open once investigate was called
	tools   *investigator.Toolset
	// runCtx, when set, is what the run is opened on instead of the context of
	// Investigate, so that the run outlives that one.
	runCtx context.Context

	listed  int           // listings of the tools
	counted int           // calls of toolCount
	slow    chan struct{} // receives when toolSlow starts

	turns []investigations.TurnReport
	steps []investigator.Step
	// onTurn, when set, is asked after each Turn was recorded.
	onTurn func(investigations.TurnReport) error
}

// Definitions describes toolEcho, and counts the listing.
func (r *rig) Definitions(context.Context, investigator.RunInfo) (map[string]investigator.Definition, error) {
	r.listed++
	return map[string]investigator.Definition{
		toolEcho: {Title: "Echo", Description: "Answers its text.", InputSchema: json.RawMessage(echoSchema)},
	}, nil
}

func newRig(t *testing.T, replies ...reply) *rig {
	t.Helper()
	r := &rig{t: t, api: newFakeAPI(t), runs: investigator.NewRuns(), slow: make(chan struct{}, 1)}
	r.api.Play(replies...)

	tool := func(name string, call func(ctx context.Context, args json.RawMessage) (investigator.Result, error)) investigator.Tool {
		return investigator.Tool{
			Name: name, Title: name, Description: "The tool " + name + ".",
			InputSchema: json.RawMessage(`{"type":"object"}`),
			Timeout:     time.Minute,
			Call: func(ctx context.Context, _ investigator.RunInfo, args json.RawMessage) (investigator.Result, error) {
				return call(ctx, args)
			},
		}
	}
	echo := tool(toolEcho, func(_ context.Context, args json.RawMessage) (investigator.Result, error) {
		var in struct {
			Text string `json:"text"`
		}
		if err := investigator.DecodeArgs(args, &in, "text"); err != nil {
			return investigator.Result{}, err
		}
		return investigator.TextResult(in.Text), nil
	})
	echo.Title, echo.Description, echo.InputSchema, echo.Source = "", "", nil, r
	tools, err := investigator.NewToolset(investigator.Options{Logger: slog.New(slog.DiscardHandler)},
		tool(toolSlow, func(ctx context.Context, _ json.RawMessage) (investigator.Result, error) {
			r.slow <- struct{}{}
			<-ctx.Done()
			return investigator.Result{}, ctx.Err()
		}),
		echo,
		tool(toolCount, func(context.Context, json.RawMessage) (investigator.Result, error) {
			r.counted++
			return investigator.TextResult("counted"), nil
		}),
		tool(toolRefuse, func(context.Context, json.RawMessage) (investigator.Result, error) {
			return investigator.Result{}, &investigator.UserError{Text: "refused by the tool"}
		}),
		tool(toolEmpty, func(context.Context, json.RawMessage) (investigator.Result, error) {
			return investigator.TextResult(""), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	r.tools = tools

	r.adapter, err = New(Options{
		Key:       config.NewSecret(testKey),
		UserAgent: testUserAgent,
		Logger:    slog.New(slog.NewJSONHandler(&r.log, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.adapter.UseAPI(r.api)
	return r
}

// investigate opens the run and plays it on ctx.
func (r *rig) investigate(ctx context.Context) (investigations.Outcome, error) {
	runCtx := ctx
	if r.runCtx != nil {
		runCtx = r.runCtx
	}
	r.run = r.runs.Open(runCtx, investigator.RunInfo{ID: testRunID, ProjectID: 7}, func(s investigator.Step) {
		r.steps = append(r.steps, s)
	})
	r.t.Cleanup(r.run.Close)
	return r.adapter.Investigate(ctx, investigations.Request{
		Run: r.run, Tools: r.tools, Model: testModel, System: testSystem, Prompt: testPrompt,
		Turn: func(_ context.Context, t investigations.TurnReport) error {
			r.turns = append(r.turns, t)
			if r.onTurn == nil {
				return nil
			}
			return r.onTurn(t)
		},
	})
}

// wantRequests checks how many requests the API got.
func (r *rig) wantRequests(want int) {
	r.t.Helper()
	if n := len(r.api.Requests()); n != want {
		r.t.Errorf("got %d requests, want %d", n, want)
	}
}

// wantNoLog checks that nothing was logged.
func (r *rig) wantNoLog() {
	r.t.Helper()
	if r.log.Len() != 0 {
		r.t.Errorf("the log holds %s", r.log.String())
	}
}

// wantWarning checks that the log is one warning with attrs, the run's id and
// nothing else, and that it holds nothing it must not.
func (r *rig) wantWarning(attrs map[string]any) {
	r.t.Helper()
	log := r.log.String()
	if n := strings.Count(log, "\n"); n != 1 {
		r.t.Fatalf("%d log lines, want 1: %s", n, log)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(log), &got); err != nil {
		r.t.Fatal(err)
	}
	delete(got, "time")
	want := map[string]any{
		"level": "WARN", "msg": "investigations: the Anthropic API request failed", "run_id": float64(testRunID),
	}
	for name, value := range attrs {
		if n, ok := value.(int); ok {
			value = float64(n)
		}
		want[name] = value
	}
	if !reflect.DeepEqual(got, want) {
		r.t.Errorf("the log line is\n%v, want\n%v", got, want)
	}
	for _, s := range []string{sentinel, testKey, testPrompt, testSystem} {
		if strings.Contains(log, s) {
			r.t.Errorf("the log holds %q: %s", s, log)
		}
	}
}

// wantFixed checks that err holds no text it must not, and whether it says
// that a retry cannot help.
func wantFixed(t *testing.T, err error, permanent bool) {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	if got := errors.Is(err, investigations.ErrPermanent); got != permanent {
		t.Errorf("errors.Is(%v, ErrPermanent) = %v, want %v", err, got, permanent)
	}
	for _, s := range []string{sentinel, testKey, testPrompt, testSystem} {
		if strings.Contains(fmt.Sprintf("%v %+v %#v", err, err, err), s) {
			t.Errorf("the error holds %q: %v", s, err)
		}
	}
}

// echoCall is a call of toolEcho.
func echoCall(id, text string) fakeBlock {
	return callBlock(id, toolEcho, `{"text":`+quoted(text)+`}`)
}

// looking is an answer with a text and one call.
func looking() reply {
	return fakeAnswer{
		Blocks: []fakeBlock{textBlock("Looking."), echoCall("toolu_look", "looked")}, Stop: "tool_use",
	}.Reply(testRequestID)
}

// report is a final answer.
func report() reply {
	return fakeAnswer{Blocks: []fakeBlock{textBlock("Report.")}, Stop: "end_turn"}.Reply(testRequestID)
}

// refusalDetails is the stop_details of a refusal; category is JSON.
func refusalDetails(category string) string {
	return `{"type":"refusal","category":` + category + `,"explanation":"` + sentinel + `"}`
}

// TestStopReasons plays each row of ADR 0033 decision 8 as the second answer
// of a run whose first one held the text "Looking." and one call.
func TestStopReasons(t *testing.T) {
	t.Parallel()

	const looked = "Looking."
	said := textBlock("Second", " text.")
	type row struct {
		name   string
		answer fakeAnswer
		// more says that the run goes on after the answer, to a final one.
		more      bool
		final     bool
		text      string   // of the answer's Turn
		steps     []string // the arguments of the steps after the first
		permanent bool
		kind      failureKind // "" when the answer ends no attempt with an error
		category  string
	}
	tests := []row{
		{
			name:   "tool_use",
			answer: fakeAnswer{Stop: "tool_use", Blocks: []fakeBlock{said, echoCall("toolu_1", "a"), callBlock("toolu_2", toolCount, `{"n":1}`)}},
			more:   true, text: "Second text.", steps: []string{`{"text":"a"}`, `{"n":1}`},
		},
		{
			name:   "tool_use with a call that streamed no input",
			answer: fakeAnswer{Stop: "tool_use", Blocks: []fakeBlock{callBlock("toolu_1", toolCount)}},
			more:   true, text: looked, steps: []string{`{}`},
		},
		{
			name:   "tool_use without a call",
			answer: fakeAnswer{Stop: "tool_use", Blocks: []fakeBlock{said}},
			text:   "Second text.", kind: failUnexpected,
		},
		{
			name:   "refusal",
			answer: fakeAnswer{Stop: "refusal", Blocks: []fakeBlock{textBlock(sentinel)}, Details: refusalDetails(`"cyber"`)},
			text:   looked, permanent: true, kind: failRefusal, category: "cyber",
		},
		{
			name:   "refusal with an unknown category",
			answer: fakeAnswer{Stop: "refusal", Blocks: []fakeBlock{textBlock(sentinel)}, Details: refusalDetails(`"sentinel"`)},
			text:   looked, permanent: true, kind: failRefusal, category: "other",
		},
		{
			name:   "refusal with no category",
			answer: fakeAnswer{Stop: "refusal", Blocks: []fakeBlock{textBlock(sentinel)}, Details: refusalDetails(`null`)},
			text:   looked, permanent: true, kind: failRefusal,
		},
		{
			name:   "refusal with no text and no details",
			answer: fakeAnswer{Stop: "refusal"},
			text:   looked, permanent: true, kind: failRefusal,
		},
		{
			name:   "refusal with a call",
			answer: fakeAnswer{Stop: "refusal", Blocks: []fakeBlock{textBlock(sentinel), callBlock("toolu_1", toolCount)}},
			text:   looked, permanent: true, kind: failRefusal,
		},
	}
	tests = append(tests, row{
		// The stop reason decides, not the call (ADR 0033 decision 8).
		name:   "end_turn with a call",
		answer: fakeAnswer{Stop: "end_turn", Blocks: []fakeBlock{said, callBlock("toolu_1", toolCount)}},
		final:  true, text: "Second text.",
	})
	for _, input := range []string{`[1]`, `{"a":`, `null`, `"x"`, `{} {}`} {
		tests = append(tests, row{
			// The good call before it is not run either.
			name: "tool_use with the input " + input,
			answer: fakeAnswer{Stop: "tool_use", Blocks: []fakeBlock{
				said, callBlock("toolu_1", toolCount), callBlock("toolu_2", toolCount, input),
			}},
			text: "Second text.", kind: failUnexpected,
		})
	}
	for _, stop := range []string{"end_turn", "stop_sequence"} {
		tests = append(tests,
			row{name: stop, answer: fakeAnswer{Stop: stop, Blocks: []fakeBlock{said}}, final: true, text: "Second text."},
			row{name: stop + " with no text", answer: fakeAnswer{Stop: stop}, final: true, text: looked},
		)
	}
	for _, stop := range []string{"max_tokens", "model_context_window_exceeded"} {
		tests = append(tests,
			row{name: stop + " with text", answer: fakeAnswer{Stop: stop, Blocks: []fakeBlock{said}}, final: true, text: "Second text."},
			row{
				name:   stop + " with a call",
				answer: fakeAnswer{Stop: stop, Blocks: []fakeBlock{said, callBlock("toolu_1", toolCount), callBlock("toolu_2", toolCount, `{"a":`)}},
				text:   "Second text.", kind: failCut,
			},
			row{
				name:   stop + " with thinking only",
				answer: fakeAnswer{Stop: stop, Blocks: []fakeBlock{thinkingBlock("hidden", "c2ln")}},
				text:   looked, kind: failCut,
			},
			row{
				name:   stop + " with an empty text",
				answer: fakeAnswer{Stop: stop, Blocks: []fakeBlock{textBlock("")}},
				text:   looked, kind: failCut,
			},
		)
	}
	for _, stop := range []string{"pause_turn", "schema_enforcement_failed", sentinel, ""} {
		tests = append(tests, row{
			name:   "another stop reason: " + stop,
			answer: fakeAnswer{Stop: stop, Blocks: []fakeBlock{said, callBlock("toolu_1", toolCount)}},
			text:   "Second text.", kind: failUnexpected,
		})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tt.answer.Usage = fakeUsage{Input: 10, CacheCreation: 20, CacheRead: 30, Output: 40}
			r := newRig(t, looking(), tt.answer.Reply(testRequestID))
			turns, text := 2, tt.text
			if tt.more {
				r.api.Play(report())
				turns, text = 3, "Report."
			}
			out, err := r.investigate(t.Context())

			if out.Text != text {
				t.Errorf("Outcome.Text = %q, want %q", out.Text, text)
			}
			if len(r.turns) != turns {
				t.Fatalf("Turn was called %d times, want %d: %+v", len(r.turns), turns, r.turns)
			}
			want := investigations.TurnReport{
				Usage: investigations.Usage{Input: 10, CacheCreation: 20, CacheRead: 30, Output: 40},
				Final: tt.final, Text: tt.text,
			}
			if r.turns[1] != want {
				t.Errorf("the report is %+v, want %+v", r.turns[1], want)
			}
			r.wantRequests(turns)
			var steps []string
			for _, step := range r.steps[1:] {
				steps = append(steps, step.Arguments)
			}
			if !slices.Equal(steps, tt.steps) {
				t.Errorf("the steps after the first have the arguments %q, want %q", steps, tt.steps)
			}
			if tt.kind == "" {
				if err != nil {
					t.Errorf("Investigate: %v", err)
				}
				r.wantNoLog()
				return
			}
			wantFixed(t, err, tt.permanent)
			attrs := map[string]any{"kind": string(tt.kind), "status": 200, "request_id": testRequestID}
			if tt.category != "" {
				attrs["category"] = tt.category
			}
			r.wantWarning(attrs)
		})
	}
}

func TestTurnRefusesEveryRow(t *testing.T) {
	t.Parallel()

	said := textBlock("Some text.")
	tests := []struct {
		name   string
		answer fakeAnswer
		text   string
	}{
		{"tool_use", fakeAnswer{Stop: "tool_use", Blocks: []fakeBlock{said, callBlock("toolu_1", toolCount)}}, "Some text."},
		{"cut", fakeAnswer{Stop: "max_tokens", Blocks: []fakeBlock{said, callBlock("toolu_1", toolCount)}}, "Some text."},
		{"refusal", fakeAnswer{Stop: "refusal", Blocks: []fakeBlock{said}}, ""},
		{"unexpected", fakeAnswer{Stop: "pause_turn", Blocks: []fakeBlock{said}}, "Some text."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			refused := &investigations.BudgetError{Reason: investigations.ReasonBudgetTokens}
			r := newRig(t, tt.answer.Reply(testRequestID))
			r.onTurn = func(turn investigations.TurnReport) error {
				if turn.Final {
					t.Error("the answer is final")
				}
				r.run.Close() // as the domain does
				return refused
			}
			out, err := r.investigate(t.Context())

			if !errors.Is(err, refused) {
				t.Errorf("error = %v, want one wrapping Turn's", err)
			}
			wantFixed(t, err, false)
			if out.Text != tt.text {
				t.Errorf("Outcome.Text = %q, want %q", out.Text, tt.text)
			}
			if len(r.turns) != 1 || r.counted != 0 {
				t.Errorf("%d turns and %d calls, want 1 and 0", len(r.turns), r.counted)
			}
			r.wantRequests(1)
			r.wantNoLog()
		})
	}
}

// watchedBody calls before with what was read so far, before each read. The
// SDK reads again only when it has given out every event it has.
type watchedBody struct {
	io.ReadCloser
	read   []byte
	before func(read []byte)
}

func (b *watchedBody) Read(p []byte) (int, error) {
	b.before(b.read)
	n, err := b.ReadCloser.Read(p)
	b.read = append(b.read, p[:n]...)
	return n, err
}

func TestTextSoFar(t *testing.T) {
	t.Parallel()

	t.Run("the context ends in the middle of a text", func(t *testing.T) {
		t.Parallel()

		begun := fakeAnswer{Blocks: []fakeBlock{textBlock("Half", " a text")}}.Parts()[:4]
		r := newRig(t, looking(), reply{Parts: append(begun, part{Wait: make(chan struct{})})})
		cause := errors.New("test cancellation")
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		var cancelled time.Time
		r.adapter.client.messages.Options = append(r.adapter.client.messages.Options,
			option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
				res, err := next(req)
				if err == nil {
					res.Body = &watchedBody{ReadCloser: res.Body, before: func(read []byte) {
						if cancelled.IsZero() && bytes.Contains(read, []byte(" a text\"}}\n\n")) {
							cancelled = time.Now()
							cancel(cause)
						}
					}}
				}
				return res, err
			}))
		out, err := r.investigate(ctx)

		if cancelled.IsZero() {
			t.Fatal("Investigate returned before the context ended")
		}
		if took := time.Since(cancelled); took > time.Second {
			t.Errorf("Investigate returned %v after the context ended", took)
		}
		if !errors.Is(err, cause) {
			t.Errorf("error = %v, want one wrapping the cause", err)
		}
		wantFixed(t, err, false)
		if out.Text != "Half a text" {
			t.Errorf("Outcome.Text = %q, want what was streamed", out.Text)
		}
		if len(r.turns) != 1 {
			t.Errorf("Turn was called %d times, want 1", len(r.turns))
		}
		r.wantNoLog()
	})

	// ends plays replies with a Turn that ends the context at turn n. The run
	// stays open, so a call made after that would leave a step.
	ends := func(t *testing.T, n int, cause error, replies ...reply) (*rig, investigations.Outcome, error) {
		t.Helper()
		r := newRig(t, replies...)
		r.runCtx = t.Context()
		ctx, cancel := context.WithCancelCause(t.Context())
		defer cancel(nil)
		r.onTurn = func(investigations.TurnReport) error {
			if len(r.turns) == n {
				cancel(cause)
			}
			return nil
		}
		out, err := r.investigate(ctx)
		r.wantRequests(n)
		r.wantNoLog()
		return r, out, err
	}
	t.Run("the context ends in the final Turn", func(t *testing.T) {
		t.Parallel()

		_, out, err := ends(t, 2, errors.New("test cancellation"), looking(), report())
		if err != nil || out.Text != "Report." {
			t.Errorf("Investigate = %q, %v, want the answer and no error", out.Text, err)
		}
	})
	t.Run("the context ends in the Turn of an answer with calls", func(t *testing.T) {
		t.Parallel()

		cause := errors.New("test cancellation")
		r, out, err := ends(t, 1, cause, looking())
		if !errors.Is(err, cause) || out.Text != "Looking." {
			t.Errorf("Investigate = %q, %v, want the text so far and the cause", out.Text, err)
		}
		if len(r.steps) != 0 {
			t.Errorf("steps were recorded: %+v", r.steps)
		}
	})
	t.Run("the context ends in the Turn of a refused answer", func(t *testing.T) {
		t.Parallel()

		cause := errors.New("test cancellation")
		_, out, err := ends(t, 1, cause, fakeAnswer{Stop: "refusal", Blocks: []fakeBlock{textBlock(sentinel)}}.Reply(""))
		if !errors.Is(err, cause) || out.Text != "" {
			t.Errorf("Investigate = %q, %v, want no text and the cause", out.Text, err)
		}
		wantFixed(t, err, false)
	})
	t.Run("the context had ended", func(t *testing.T) {
		t.Parallel()

		cause := errors.New("test cancellation")
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(cause)
		r := newRig(t)
		if out, err := r.investigate(ctx); !errors.Is(err, cause) || out.Text != "" {
			t.Errorf("Investigate = %q, %v, want no text and the cause", out.Text, err)
		}
		r.wantRequests(0)
		r.wantNoLog()
	})
}

func TestDeadlineOfTheSDK(t *testing.T) {
	t.Parallel()

	begun := fakeAnswer{Blocks: []fakeBlock{textBlock("Half")}}.Parts()[:3]
	stalled := reply{
		Header: map[string]string{"Request-Id": testRequestID},
		Parts:  append(begun, part{Wait: make(chan struct{})}),
	}
	r := newRig(t, stalled)
	r.adapter.client.idleLimit = 300 * time.Millisecond
	out, err := r.investigate(t.Context())

	wantFixed(t, err, false)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want none of the SDK's", err)
	}
	if out.Text != "Half" {
		t.Errorf("Outcome.Text = %q, want what was streamed", out.Text)
	}
	r.wantRequests(1)
	r.wantWarning(map[string]any{"kind": "connection", "status": 200, "request_id": testRequestID})
}

func TestRunEndsDuringACall(t *testing.T) {
	t.Parallel()

	r := newRig(t, fakeAnswer{
		Blocks: []fakeBlock{textBlock("Two calls."), callBlock("toolu_1", toolSlow), callBlock("toolu_2", toolCount)},
		Stop:   "tool_use",
	}.Reply(testRequestID))
	go func() {
		select {
		case <-r.slow:
			r.run.Close()
		case <-t.Context().Done():
		}
	}()
	out, err := r.investigate(t.Context())

	if !errors.Is(err, errRunEnded) {
		t.Errorf("error = %v, want %v", err, errRunEnded)
	}
	wantFixed(t, err, false)
	if out.Text != "Two calls." {
		t.Errorf("Outcome.Text = %q, want the text so far", out.Text)
	}
	if r.counted != 0 || len(r.steps) != 0 {
		t.Errorf("%d calls after the end and %d steps, want none", r.counted, len(r.steps))
	}
	r.wantRequests(1)
	r.wantNoLog()
}

// cacheControls adds each cache_control of a decoded body to found, by its
// path.
func cacheControls(v any, path string, found map[string]any) {
	switch v := v.(type) {
	case map[string]any:
		for name, member := range v {
			if name == "cache_control" {
				found[path+name] = member
			}
			cacheControls(member, path+name+".", found)
		}
	case []any:
		for i, element := range v {
			cacheControls(element, fmt.Sprintf("%s%d.", path, i), found)
		}
	}
}

func TestRequestBodies(t *testing.T) {
	t.Parallel()

	r := newRig(t,
		fakeAnswer{Stop: "tool_use", Blocks: []fakeBlock{
			thinkingBlock("let me <see>", "c2ln"), textBlock("Three calls."),
			echoCall("toolu_1", "a < b"), callBlock("toolu_2", toolRefuse, `{ "z": 1, "a": 2 }`), callBlock("toolu_3", toolEmpty),
		}}.Reply(testRequestID),
		looking(), report(),
	)
	if _, err := r.investigate(t.Context()); err != nil {
		t.Fatalf("Investigate: %v", err)
	}
	r.wantRequests(3)
	if r.listed != 1 {
		t.Errorf("the tools were listed %d times, want once", r.listed)
	}

	var raw []map[string]json.RawMessage
	for i, req := range r.api.Requests() {
		if bytes.Contains(req.Body, []byte(testKey)) {
			t.Errorf("request %d: the body holds the key", i+1)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(req.Body, &members); err != nil {
			t.Fatal(err)
		}
		raw = append(raw, members)
		for name := range members {
			if !slices.Contains([]string{"model", "max_tokens", "system", "tools", "messages", "cache_control", "stream"}, name) {
				t.Errorf("request %d: the body has the member %q", i+1, name)
			}
		}
		var body any
		if err := json.Unmarshal(req.Body, &body); err != nil {
			t.Fatal(err)
		}
		found := map[string]any{}
		cacheControls(body, "", found)
		ephemeral := map[string]any{"type": "ephemeral"}
		if want := map[string]any{"cache_control": ephemeral, "system.0.cache_control": ephemeral}; !reflect.DeepEqual(found, want) {
			t.Errorf("request %d: the breakpoints are %v, want %v", i+1, found, want)
		}
		if i == 0 {
			continue
		}
		for _, name := range []string{"model", "max_tokens", "system", "tools"} {
			if !bytes.Equal(members[name], raw[0][name]) {
				t.Errorf("request %d: %s = %s, want that of the first, %s", i+1, name, members[name], raw[0][name])
			}
		}
		before := bytes.TrimSuffix(raw[i-1]["messages"], []byte("]"))
		if !bytes.HasPrefix(members["messages"], append(slices.Clip(before), ',')) {
			t.Errorf("request %d: the messages\n%s\ndo not start with those before\n%s", i+1, members["messages"], raw[i-1]["messages"])
		}
	}

	bodies := r.api.Bodies()
	first := bodies[0]
	if first.Model != testModel || first.MaxTokens != 32_000 {
		t.Errorf("model, max_tokens = %q, %d", first.Model, first.MaxTokens)
	}
	if want := []sentBlock{{Type: "text", Text: testSystem}}; !reflect.DeepEqual(first.System, want) {
		t.Errorf("system = %+v, want %+v", first.System, want)
	}
	if want := []sentMessage{{Role: "user", Content: []sentBlock{{Type: "text", Text: testPrompt}}}}; !reflect.DeepEqual(first.Messages, want) {
		t.Errorf("the first messages are %+v, want %+v", first.Messages, want)
	}

	infos := r.tools.Tools(t.Context(), r.run)
	if len(first.Tools) != len(infos) || len(infos) != 5 {
		t.Fatalf("%d tools were sent, want the %d listed", len(first.Tools), len(infos))
	}
	for i, tool := range first.Tools {
		info := infos[i]
		if tool.Name != info.Name || tool.Description != info.Description {
			t.Errorf("tool %d = %q, %q, want %q, %q", i, tool.Name, tool.Description, info.Name, info.Description)
		}
		// The SDK writes <, > and & as escapes, which is the same document.
		var schema bytes.Buffer
		json.HTMLEscape(&schema, info.InputSchema)
		if !bytes.Equal(tool.InputSchema, schema.Bytes()) {
			t.Errorf("the schema of %s = %s, want %s", tool.Name, tool.InputSchema, schema.Bytes())
		}
	}

	second := bodies[1].Messages
	if len(second) != 3 || len(bodies[2].Messages) != 5 {
		t.Fatalf("%d and %d messages, want 3 and 5", len(second), len(bodies[2].Messages))
	}
	if got := second[1]; got.Role != "assistant" || len(got.Content) != 5 ||
		got.Content[0].Thinking != "let me <see>" || got.Content[0].Signature != "c2ln" {
		t.Errorf("the answer sent back = %+v", got)
	}
	if want := (sentMessage{Role: "user", Content: []sentBlock{
		{Type: "tool_result", ToolUseID: "toolu_1", Content: []sentBlock{{Type: "text", Text: "a < b"}}},
		{Type: "tool_result", ToolUseID: "toolu_2", IsError: true, Content: []sentBlock{{Type: "text", Text: "refused by the tool"}}},
		{Type: "tool_result", ToolUseID: "toolu_3"},
	}}); !reflect.DeepEqual(second[2], want) {
		t.Errorf("the results = %+v, want %+v", second[2], want)
	}
	if n := strings.Count(string(raw[1]["messages"]), `"is_error"`); n != 1 {
		t.Errorf("is_error is sent %d times, want for the refused call only", n)
	}
	if strings.Contains(string(raw[1]["messages"]), `"content":[]`) {
		t.Errorf("an empty content is sent: %s", raw[1]["messages"])
	}
}

// TestNoTools checks that a run with no tool lists none.
func TestNoTools(t *testing.T) {
	t.Parallel()

	r := newRig(t, report())
	tools, err := investigator.NewToolset(investigator.Options{Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	r.tools = tools
	if _, err := r.investigate(t.Context()); err != nil {
		t.Fatalf("Investigate: %v", err)
	}
	for _, req := range r.api.Requests() {
		if bytes.Contains(req.Body, []byte(`"tools"`)) {
			t.Errorf("the body lists tools: %s", req.Body)
		}
	}
}

// roundTripFunc is a transport that asks no network.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestNew(t *testing.T) {
	t.Parallel()

	good := Options{Key: config.NewSecret(testKey), UserAgent: testUserAgent, Logger: slog.New(slog.DiscardHandler)}
	tests := []struct {
		name   string
		change func(*Options)
	}{
		{"no key", func(o *Options) { o.Key = config.Secret{} }},
		{"empty key", func(o *Options) { o.Key = config.NewSecret("") }},
		{"no user agent", func(o *Options) { o.UserAgent = "" }},
		{"no logger", func(o *Options) { o.Logger = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o := good
			tt.change(&o)
			a, err := New(o)
			if err == nil || a != nil {
				t.Fatalf("New = %v, %v, want an error only", a, err)
			}
			for _, value := range []string{testKey, testUserAgent} {
				if strings.Contains(err.Error(), value) {
					t.Errorf("the error quotes %q: %v", value, err)
				}
			}
		})
	}

	t.Run("an adapter", func(t *testing.T) {
		t.Parallel()

		a, err := New(good)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := fmt.Sprintf("%v %+v %#v", a, a, a), "anthropicapi.Adapter anthropicapi.Adapter anthropicapi.Adapter"; got != want {
			t.Errorf("the adapter prints as %q, want %q", got, want)
		}
		if strings.Contains(fmt.Sprintf("%v %+v %#v", *a, *a, *a), testKey) { //nolint:govet // a copy, to print it
			t.Error("a printed copy shows the key")
		}
		if _, ok := any(a).(investigations.Checker); ok {
			t.Error("the adapter is a Checker")
		}
	})

	// The one test of the address New sets. Its transport asks no network.
	t.Run("asks the Anthropic API", func(t *testing.T) {
		t.Parallel()

		a, err := New(good)
		if err != nil {
			t.Fatal(err)
		}
		var asked []string
		a.client.maxRetries = 0
		a.client.messages.Options = append(a.client.messages.Options, option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				asked = append(asked, req.URL.String())
				return nil, errors.New("no network in tests")
			}),
		}))
		if _, err := a.client.ask(t.Context(), testParams(), ignoreText); err == nil {
			t.Error("ask gave no error")
		}
		if want := []string{"https://api.anthropic.com/v1/messages"}; !slices.Equal(asked, want) {
			t.Errorf("asked %q, want %q", asked, want)
		}
	})
}

func TestLogLine(t *testing.T) {
	t.Parallel()

	leak := func(more ...string) map[string]string {
		h := map[string]string{"X-Leak": sentinel, "Request-Id": testRequestID, "Retry-After-Ms": "1"}
		for i := 0; i < len(more); i += 2 {
			h[more[i]] = more[i+1]
		}
		return h
	}
	status := func(code int, kind string) reply { return errorReply(code, kind, sentinel, leak()) }
	stream := func(cut bool, parts ...part) reply { return reply{Header: leak(), Parts: parts, Cut: cut} }
	whole := func(a fakeAnswer) reply { return reply{Header: leak(), Parts: a.Parts()} }
	three := func(r reply) []reply { return []reply{r, r, r} }
	begun := fakeAnswer{Blocks: []fakeBlock{textBlock(sentinel)}}.Parts()[:3]
	begun = slices.Clip(begun)

	line := func(kind failureKind, status int, errorType string) map[string]any {
		attrs := map[string]any{"kind": string(kind), "request_id": testRequestID}
		if status != 0 {
			attrs["status"] = status
		}
		if errorType != "" {
			attrs["error_type"] = errorType
		}
		return attrs
	}
	noID := func(attrs map[string]any) map[string]any {
		delete(attrs, "request_id")
		return attrs
	}
	wrongID := status(401, "authentication_error")
	wrongID.Header["Request-Id"] = "req_" + sentinel + "-1"

	tests := []struct {
		name      string
		replies   []reply
		change    func(*client)
		permanent bool
		want      map[string]any
	}{
		{name: "400", replies: []reply{status(400, "invalid_request_error")}, permanent: true, want: line(failStatus, 400, "invalid_request_error")},
		{name: "401", replies: []reply{status(401, "authentication_error")}, permanent: true, want: line(failStatus, 401, "authentication_error")},
		{name: "403", replies: []reply{status(403, "permission_error")}, permanent: true, want: line(failStatus, 403, "permission_error")},
		{name: "404", replies: []reply{status(404, "not_found_error")}, permanent: true, want: line(failStatus, 404, "not_found_error")},
		{name: "413", replies: []reply{status(413, sentinel)}, permanent: true, want: line(failStatus, 413, "other")},
		{name: "429", replies: three(status(429, "rate_limit_error")), want: line(failStatus, 429, "rate_limit_error")},
		{name: "500", replies: three(status(500, "api_error")), want: line(failStatus, 500, "api_error")},
		{name: "529", replies: three(status(529, "overloaded_error")), want: line(failStatus, 529, "overloaded_error")},
		{name: "request id of the wrong form", replies: []reply{wrongID}, permanent: true, want: noID(line(failStatus, 401, "authentication_error"))},
		{
			name:    "error event",
			replies: []reply{stream(false, append(begun, event("error", errorBody("overloaded_error", sentinel)))...)},
			want:    line(failStream, 200, "overloaded_error"),
		},
		{
			name:    "connection closed before the response",
			replies: []reply{{Cut: true}},
			change:  func(c *client) { c.maxRetries = 0 },
			want:    noID(line(failConnection, 0, "")),
		},
		{name: "connection closed in the stream", replies: []reply{stream(true, begun...)}, want: line(failConnection, 200, "")},
		{
			name:    "body over the limit",
			replies: []reply{stream(false, append(begun, part{Data: strings.Repeat(": "+sentinel+"\n", 500)})...)},
			change:  func(c *client) { c.maxBody = 2048 },
			want:    line(failTooLarge, 200, ""),
		},
		{
			name:    "307",
			replies: []reply{{Status: 307, Header: leak("Location", "/"+sentinel)}},
			want:    line(failNotAStream, 307, ""),
		},
		{
			name:    "text/html",
			replies: []reply{{Header: leak("Content-Type", "text/html"), Parts: []part{{Data: "<p>" + sentinel}}}},
			want:    line(failNotAStream, 200, ""),
		},
		{name: "no message_stop", replies: []reply{stream(false, begun...)}, want: line(failIncomplete, 200, "")},
		{
			name:      "refusal",
			replies:   []reply{whole(fakeAnswer{Stop: "refusal", Blocks: []fakeBlock{textBlock(sentinel)}, Details: refusalDetails(`"bio"`)})},
			permanent: true,
			want:      map[string]any{"kind": "refusal", "status": 200, "category": "bio", "request_id": testRequestID},
		},
		{
			name:    "cut",
			replies: []reply{whole(fakeAnswer{Stop: "max_tokens", Blocks: []fakeBlock{callBlock("toolu_1", sentinel, `{"a":"`+sentinel)}})},
			want:    line(failCut, 200, ""),
		},
		{
			name:    "unexpected",
			replies: []reply{whole(fakeAnswer{Stop: sentinel, Blocks: []fakeBlock{textBlock(sentinel)}})},
			want:    line(failUnexpected, 200, ""),
		},
	}
	kinds := map[any]bool{}
	for _, tt := range tests {
		kinds[tt.want["kind"]] = true
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, tt.replies...)
			if tt.change != nil {
				tt.change(r.adapter.client)
			}
			_, err := r.investigate(t.Context())
			wantFixed(t, err, tt.permanent)
			r.wantRequests(len(tt.replies))
			r.wantWarning(tt.want)
		})
	}
	for name, kind := range failureKinds(t) {
		if !kinds[string(kind)] {
			t.Errorf("no case logs %s", name)
		}
	}
}
