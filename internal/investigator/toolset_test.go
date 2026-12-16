package investigator_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// The fixed texts of ADR 0021 decisions 2 and 3.
const (
	textBusy        = "The server is busy; try again"
	textCancelled   = "The call was cancelled"
	textEnded       = "This run has ended"
	textDropped     = "The result was dropped because it could not be checked for secrets"
	textInternal    = "internal error"
	textUnknownTool = "There is no tool with that name"
	textTooLarge    = "The arguments are over 64 KiB"
	cutNote         = "\n[The result was cut at 32,000 characters.]"
)

// testRunID is the number of the run newEnv opens.
const testRunID = 41

// callFunc is the function of a tool.
type callFunc = func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error)

// objectSchema is the smallest schema a tool may have.
var objectSchema = json.RawMessage(`{"type":"object"}`)

// env is a tool set with one open run, what its recorder got and its log.
type env struct {
	tools *investigator.Toolset
	runs  *investigator.Runs
	run   *investigator.Run
	// ctx is the caller's context and cancel ends it.
	ctx    context.Context
	cancel context.CancelFunc
	// steps is written under the run's lock; read it when no call runs.
	steps []investigator.Step
	log   bytes.Buffer
}

// newEnv builds an env whose logger keeps every level.
func newEnv(t *testing.T, o investigator.Options, tools ...investigator.Tool) *env {
	t.Helper()

	e := &env{runs: investigator.NewRuns()}
	o.Logger = slog.New(slog.NewJSONHandler(&e.log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var err error
	if e.tools, err = investigator.NewToolset(o, tools...); err != nil {
		t.Fatalf("NewToolset: %v", err)
	}
	e.ctx, e.cancel = context.WithCancel(t.Context())
	e.run = e.runs.Open(t.Context(), investigator.RunInfo{ID: testRunID, ProjectID: 7}, func(s investigator.Step) {
		e.steps = append(e.steps, s)
	})
	t.Cleanup(func() {
		e.cancel()
		e.runs.CloseAll()
	})
	return e
}

// call calls the tool "lookup" with args in the env's run.
func (e *env) call(args string) investigator.Answer {
	return e.tools.Call(e.ctx, e.run, "lookup", json.RawMessage(args))
}

// lookup returns the tool "lookup" running call.
func lookup(call callFunc) investigator.Tool {
	return investigator.Tool{Name: "lookup", InputSchema: objectSchema, Call: call}
}

// answering returns a tool function that answers res.
func answering(res investigator.Result) callFunc {
	return func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
		return res, nil
	}
}

// failing returns a tool function that fails with err, beside a result that
// must never be shown.
func failing(err error) callFunc {
	return func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
		return investigator.TextResult("result sentinel"), err
	}
}

// untilDone waits for its context, then answers a result all the same.
func untilDone(ctx context.Context, _ investigator.RunInfo, _ json.RawMessage) (investigator.Result, error) {
	<-ctx.Done()
	return investigator.TextResult("result sentinel"), nil
}

// source is a Source of the tests. It keeps the runs it was asked for.
type source struct {
	give  func(context.Context, investigator.RunInfo) (map[string]investigator.Definition, error)
	asked []investigator.RunInfo
}

func (s *source) Definitions(ctx context.Context, run investigator.RunInfo) (map[string]investigator.Definition, error) {
	s.asked = append(s.asked, run)
	return s.give(ctx, run)
}

// giving returns a source that gives every run the same definitions.
func giving(defs map[string]investigator.Definition) *source {
	return &source{give: func(context.Context, investigator.RunInfo) (map[string]investigator.Definition, error) {
		return defs, nil
	}}
}

// uncomparable is a source that cannot be a map key.
type uncomparable []int

func (uncomparable) Definitions(context.Context, investigator.RunInfo) (map[string]investigator.Definition, error) {
	return nil, nil
}

// holder is a source of a comparable type whose value may not be comparable.
type holder struct{ held any }

func (holder) Definitions(context.Context, investigator.RunInfo) (map[string]investigator.Definition, error) {
	return nil, nil
}

// declared returns a tool that declares itself, for a listing.
func declared(name string) investigator.Tool {
	return investigator.Tool{
		Name: name, Title: "Title of " + name, Description: "Reads " + name, InputSchema: objectSchema,
		Call: answering(investigator.TextResult("ran")),
	}
}

// sourced returns a tool whose definition comes from src.
func sourced(name string, src investigator.Source) investigator.Tool {
	return investigator.Tool{Name: name, Source: src, Call: answering(investigator.TextResult("ran"))}
}

// names returns the names of a listing, in order.
func names(infos []investigator.ToolInfo) []string {
	out := make([]string, len(infos))
	for i, info := range infos {
		out[i] = info.Name
	}
	return out
}

// equalAnswer reports a got that is not want, shortened.
func equalAnswer(t *testing.T, got, want investigator.Answer) {
	t.Helper()

	if got != want {
		t.Errorf("answer = %q %.120q, want %q %.120q", got.Outcome, got.Text, want.Outcome, want.Text)
	}
}

func TestNewToolset(t *testing.T) {
	t.Parallel()

	ok := answering(investigator.TextResult("ok"))
	good := func(change func(*investigator.Tool)) []investigator.Tool {
		tool := investigator.Tool{Name: "first", InputSchema: objectSchema, Call: ok}
		change(&tool)
		return []investigator.Tool{tool}
	}
	schema := func(s string) []investigator.Tool {
		return good(func(tool *investigator.Tool) { tool.InputSchema = json.RawMessage(s) })
	}
	logger := slog.New(slog.DiscardHandler)

	refused := []struct {
		name    string
		options investigator.Options
		tools   []investigator.Tool
	}{
		{"nil logger", investigator.Options{}, schema(`{"type":"object"}`)},
		{"negative calls in flight", investigator.Options{Logger: logger, MaxInFlight: -1}, nil},
		{"negative timeout", investigator.Options{Logger: logger, Timeout: -1}, nil},
		{"empty name", investigator.Options{Logger: logger}, good(func(tool *investigator.Tool) { tool.Name = "" })},
		{"duplicate name", investigator.Options{Logger: logger}, append(schema(`{"type":"object"}`), schema(`{"type":"object"}`)...)},
		{"nil call", investigator.Options{Logger: logger}, good(func(tool *investigator.Tool) { tool.Call = nil })},
		{"negative tool timeout", investigator.Options{Logger: logger}, good(func(tool *investigator.Tool) { tool.Timeout = -1 })},
		{"no schema", investigator.Options{Logger: logger}, schema(``)},
		{"null schema", investigator.Options{Logger: logger}, schema(`null`)},
		{"schema without a type", investigator.Options{Logger: logger}, schema(`{}`)},
		{"schema of another type", investigator.Options{Logger: logger}, schema(`{"type":"array"}`)},
		{"schema with a list of types", investigator.Options{Logger: logger}, schema(`{"type":["object"]}`)},
		{"schema with the type in other case", investigator.Options{Logger: logger}, schema(`{"Type":"object"}`)},
		{"schema that is no JSON", investigator.Options{Logger: logger}, schema(`{"type":"object"`)},
		{"schema that is no object", investigator.Options{Logger: logger}, schema(`["type","object"]`)},
		{"source and a schema", investigator.Options{Logger: logger}, good(func(tool *investigator.Tool) { tool.Source = giving(nil) })},
		{"source and a title", investigator.Options{Logger: logger}, good(func(tool *investigator.Tool) {
			tool.Source, tool.InputSchema, tool.Title = giving(nil), nil, "First"
		})},
		{"source and a description", investigator.Options{Logger: logger}, good(func(tool *investigator.Tool) {
			tool.Source, tool.InputSchema, tool.Description = giving(nil), nil, "Reads"
		})},
		{"source that is not comparable", investigator.Options{Logger: logger}, good(func(tool *investigator.Tool) {
			tool.Source, tool.InputSchema = uncomparable{}, nil
		})},
		{"source that holds a value that is not comparable", investigator.Options{Logger: logger}, good(func(tool *investigator.Tool) {
			tool.Source, tool.InputSchema = holder{held: []int{1}}, nil
		})},
		{"source that is a nil pointer", investigator.Options{Logger: logger}, good(func(tool *investigator.Tool) {
			tool.Source, tool.InputSchema = (*source)(nil), nil
		})},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if ts, err := investigator.NewToolset(tt.options, tt.tools...); err == nil || ts != nil {
				t.Errorf("NewToolset = %v, %v, want nil and an error", ts, err)
			}
		})
	}

	t.Run("good set", func(t *testing.T) {
		t.Parallel()

		schemaB := json.RawMessage(`{"type":"object","properties":{}}`)
		ts, err := investigator.NewToolset(investigator.Options{Logger: logger},
			investigator.Tool{Name: "b", Title: "B", Description: "reads b", InputSchema: schemaB, Call: ok},
			investigator.Tool{Name: "a", Title: "A", Description: "reads a", InputSchema: objectSchema, Call: ok},
		)
		if err != nil {
			t.Fatalf("NewToolset: %v", err)
		}
		want := []investigator.ToolInfo{
			{Name: "b", Title: "B", Description: "reads b", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
			{Name: "a", Title: "A", Description: "reads a", InputSchema: json.RawMessage(`{"type":"object"}`)},
		}
		schemaB[0] = 'x' // the set keeps its own copy
		if n := ts.Len(); n != 2 {
			t.Errorf("Len = %d, want 2", n)
		}
		run := investigator.NewRuns().Open(t.Context(), investigator.RunInfo{}, nil)
		got := ts.Tools(t.Context(), run)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Tools = %+v, want %+v", got, want)
		}
		got[0].Name, got[0].InputSchema[0] = "changed", 'x'
		if again := ts.Tools(t.Context(), run); !reflect.DeepEqual(again, want) {
			t.Errorf("Tools after a change to its result = %+v, want %+v", again, want)
		}
	})
}

// TestToolsFromSource checks a listing with a source (ADR 0023 decision 5):
// it is asked once for all its tools, with the run, and its tools stand in
// the order of the set with what it gave. A tool it leaves out is not
// listed, and a definition no tool asks for adds none.
func TestToolsFromSource(t *testing.T) {
	t.Parallel()

	schema := json.RawMessage(`{"type":"object","properties":{"q":{}}}`)
	src := giving(map[string]investigator.Definition{
		"one":   {Title: "One", Description: "reads one", InputSchema: schema},
		"three": {InputSchema: objectSchema},
		"plain": {Title: "Not plain's", InputSchema: objectSchema},
		"other": {InputSchema: objectSchema},
	})
	e := newEnv(t, investigator.Options{},
		sourced("three", src), declared("plain"), sourced("two", src), sourced("one", src))

	want := []investigator.ToolInfo{
		{Name: "three", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "plain", Title: "Title of plain", Description: "Reads plain", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "one", Title: "One", Description: "reads one", InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{}}}`)},
	}
	got := e.tools.Tools(e.ctx, e.run)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Tools = %+v, want %+v", got, want)
	}
	if want := []investigator.RunInfo{{ID: testRunID, ProjectID: 7}}; !slices.Equal(src.asked, want) {
		t.Errorf("the source was asked for %+v, want %+v", src.asked, want)
	}
	if n := e.tools.Len(); n != 4 {
		t.Errorf("Len = %d, want 4, the tools not listed included", n)
	}
	if log := e.log.String(); log != "" {
		t.Errorf("log = %s, want nothing", log)
	}

	got[2].InputSchema[0] = 'x' // the source keeps its own copy
	if again := e.tools.Tools(e.ctx, e.run); !reflect.DeepEqual(again, want) {
		t.Errorf("Tools after a change to its result = %+v, want %+v", again, want)
	}

	// Not being listed is no protection: the tool's own Call decides.
	equalAnswer(t, e.tools.Call(e.ctx, e.run, "two", nil), investigator.Answer{Outcome: "ok", Text: "ran"})
}

// TestToolsPerRun checks that each run gets the list its source gives it.
func TestToolsPerRun(t *testing.T) {
	t.Parallel()

	src := &source{give: func(_ context.Context, run investigator.RunInfo) (map[string]investigator.Definition, error) {
		if run.ProjectID != 7 {
			return nil, nil
		}
		return map[string]investigator.Definition{"code": {InputSchema: objectSchema}}, nil
	}}
	e := newEnv(t, investigator.Options{}, declared("plain"), sourced("code", src))
	other := e.runs.Open(t.Context(), investigator.RunInfo{ID: 42, ProjectID: 8}, nil)

	if got, want := names(e.tools.Tools(e.ctx, e.run)), []string{"plain", "code"}; !slices.Equal(got, want) {
		t.Errorf("tools of project 7 = %q, want %q", got, want)
	}
	if got, want := names(e.tools.Tools(e.ctx, other)), []string{"plain"}; !slices.Equal(got, want) {
		t.Errorf("tools of project 8 = %q, want %q", got, want)
	}
}

// TestToolsFailingSource checks that a source that fails costs its own tools
// only, and one log line that names the error's type and holds nothing it
// said (ADR 0023 decision 5).
func TestToolsFailingSource(t *testing.T) {
	t.Parallel()

	type definitions = map[string]investigator.Definition
	withSchema := func(schema string) func() (definitions, error) {
		return func() (definitions, error) {
			return definitions{
				"broken_a": {InputSchema: objectSchema},
				"broken_b": {Description: "sentinel", InputSchema: json.RawMessage(schema)},
			}, nil
		}
	}
	for _, tt := range []struct {
		name  string
		give  func() (definitions, error)
		cause string
	}{
		{"error", func() (definitions, error) {
			return definitions{"broken_a": {InputSchema: objectSchema}}, fmt.Errorf("sentinel: %w", causeError{})
		}, "investigator_test.causeError"},
		{"panic", func() (definitions, error) { panic("panic sentinel") }, "string"},
		{"panic with an error", func() (definitions, error) { panic(fmt.Errorf("sentinel: %w", causeError{})) }, "investigator_test.causeError"},
		{"no schema", withSchema(``), "*json.SyntaxError"},
		{"schema that is no JSON", withSchema(`{"type":"object","sentinel`), "*json.SyntaxError"},
		{"schema that is no object", withSchema(`["sentinel"]`), "*json.UnmarshalTypeError"},
		{"null schema", withSchema(`null`), "investigator.schemaTypeError"},
		{"schema of another type", withSchema(`{"type":"sentinel"}`), "investigator.schemaTypeError"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			broken := &source{give: func(context.Context, investigator.RunInfo) (map[string]investigator.Definition, error) {
				return tt.give()
			}}
			good := giving(definitions{"good": {InputSchema: objectSchema}})
			e := newEnv(t, investigator.Options{},
				sourced("broken_a", broken), declared("plain"), sourced("broken_b", broken), sourced("good", good))

			if got, want := names(e.tools.Tools(e.ctx, e.run)), []string{"plain", "good"}; !slices.Equal(got, want) {
				t.Errorf("tools = %q, want %q", got, want)
			}
			if len(broken.asked) != 1 {
				t.Errorf("the source was asked %d times, want once", len(broken.asked))
			}
			log := e.log.String()
			if strings.Contains(log, "sentinel") {
				t.Errorf("the log holds what the source said: %s", log)
			}
			var line map[string]any
			if err := json.Unmarshal(e.log.Bytes(), &line); err != nil {
				t.Fatalf("not exactly one log line: %v: %s", err, log)
			}
			delete(line, "time")
			want := map[string]any{
				"level": "ERROR", "msg": "investigator: tools not offered", "run": float64(testRunID),
				"source": "*investigator_test.source", "cause": tt.cause,
			}
			if !maps.Equal(line, want) {
				t.Errorf("log line = %v, want %v", line, want)
			}
		})
	}
}

// TestToolsContextEnds checks that a source's context ends with the caller's
// and with the run, and that the other tools are still listed.
func TestToolsContextEnds(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name           string
		before, during func(*env)
	}{
		{name: "cancelled before", before: func(e *env) { e.cancel() }},
		{name: "cancelled during", during: func(e *env) { e.cancel() }},
		{name: "ended before", before: func(e *env) { e.run.Close() }},
		{name: "ended during", during: func(e *env) { e.run.Close() }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var e *env
				src := &source{give: func(ctx context.Context, _ investigator.RunInfo) (map[string]investigator.Definition, error) {
					if tt.before != nil && ctx.Err() == nil {
						t.Error("the source got an open context")
					}
					if tt.during != nil {
						tt.during(e)
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}}
				e = newEnv(t, investigator.Options{}, declared("plain"), sourced("code", src))
				if tt.before != nil {
					tt.before(e)
				}
				if got, want := names(e.tools.Tools(e.ctx, e.run)), []string{"plain"}; !slices.Equal(got, want) {
					t.Errorf("tools = %q, want %q", got, want)
				}
				// Nobody waits for the list any more, so it is no fault.
				if log := e.log.String(); strings.Count(log, "\n") != 1 || !strings.Contains(log, `"level":"INFO"`) {
					t.Errorf("log = %s, want one line at INFO", log)
				}
			})
		})
	}
}

// outcomeRow is one call and what it must give. Its arguments, results,
// errors and panic values hold the word "sentinel", which no log line may
// hold.
type outcomeRow struct {
	name string
	// tool is the name called; empty means "lookup".
	tool string
	args string
	call callFunc
	// before runs before the call, and during one second into it.
	before, during func(*env)
	want           investigator.Answer
	// cause is the type a failed call logs.
	cause string
	// stepArgs are the arguments of the step; empty means no step.
	stepArgs string
}

// causeError is an error type of the tests, to be found as a root cause.
type causeError struct{}

func (causeError) Error() string { return "error sentinel" }

// outcomeRows has at least one row per outcome of ADR 0021 decision 3.
func outcomeRows() []outcomeRow {
	const (
		args = `{"query":"argument sentinel"}`
		over = secretfilter.MaxInput + 1
	)
	answer := func(o investigator.Outcome, text string) investigator.Answer {
		return investigator.Answer{Outcome: o, Text: text}
	}
	dropped, failed := answer("dropped", textDropped), answer("failed", textInternal)
	return []outcomeRow{
		{name: "ok text", args: args, call: answering(investigator.TextResult("result sentinel")),
			want: answer("ok", "result sentinel"), stepArgs: args},
		{name: "ok JSON", args: args, call: answering(investigator.JSONResult(json.RawMessage(`{"a": "sentinel", "b": 1.50}`))),
			want: answer("ok", `{"a":"sentinel","b":1.50}`), stepArgs: args},
		{name: "ok empty text", args: args, call: answering(investigator.TextResult("")),
			want: answer("ok", ""), stepArgs: args},
		{name: "refused unknown tool", tool: "sentinel_tool", args: args, call: untilDone,
			want: answer("refused", textUnknownTool), stepArgs: args},
		{name: "refused arguments", args: `{"sentinel":1}`, call: func(_ context.Context, _ investigator.RunInfo, raw json.RawMessage) (investigator.Result, error) {
			var in lookupArgs
			return investigator.Result{}, investigator.DecodeArgs(raw, &in, "query")
		}, want: answer("refused", textBadArguments), stepArgs: `{"sentinel":1}`},
		{name: "refused large arguments", args: `"` + strings.Repeat("ab ", 22_000) + `"`, call: untilDone,
			want: answer("refused", textTooLarge), stepArgs: `"` + strings.Repeat("ab ", 22_000) + `"`},
		{name: "refused user error", args: args, call: failing(fmt.Errorf("wrapped: %w", &investigator.UserError{Text: "No document sentinel"})),
			want: answer("refused", "No document sentinel"), stepArgs: args},
		{name: "busy", args: args, call: untilDone,
			want: answer("busy", textBusy), stepArgs: args},
		{name: "cancelled during", args: args, call: untilDone, during: func(e *env) { e.cancel() },
			want: answer("cancelled", textCancelled), stepArgs: args},
		{name: "cancelled before", args: args, call: untilDone, before: func(e *env) { e.cancel() },
			want: answer("cancelled", textCancelled), stepArgs: args},
		{name: "ended during", args: args, call: untilDone, during: func(e *env) { e.run.Close() },
			want: answer("ended", textEnded)},
		{name: "ended before", args: args, call: untilDone, before: func(e *env) { e.run.Close() },
			want: answer("ended", textEnded)},
		{name: "dropped filter input error", args: args, call: failing(fmt.Errorf("sentinel: %w", secretfilter.ErrInput)),
			want: dropped, stepArgs: args},
		{name: "dropped filter internal error", args: args, call: failing(fmt.Errorf("sentinel: %w", secretfilter.ErrInternal)),
			want: dropped, stepArgs: args},
		{name: "dropped filter error beside a user error", args: args,
			call: failing(errors.Join(&investigator.UserError{Text: "sentinel"}, secretfilter.ErrInternal)),
			want: dropped, stepArgs: args},
		{name: "dropped invalid JSON", args: args, call: answering(investigator.JSONResult(json.RawMessage(`{"a":"sentinel"`))),
			want: dropped, stepArgs: args},
		{name: "dropped empty JSON", args: args, call: answering(investigator.JSONResult(nil)),
			want: dropped, stepArgs: args},
		{name: "dropped large text", args: args, call: answering(investigator.TextResult(strings.Repeat("a", over))),
			want: dropped, stepArgs: args},
		{name: "dropped large user error", args: args, call: failing(&investigator.UserError{Text: strings.Repeat("a", over)}),
			want: dropped, stepArgs: args},
		{name: "failed error", args: args, call: failing(fmt.Errorf("sentinel: %w", fmt.Errorf("sentinel: %w", causeError{}))),
			want: failed, cause: "investigator_test.causeError", stepArgs: args},
		{name: "failed zero result", args: args, call: answering(investigator.Result{}),
			want: failed, cause: "investigator.noResultError", stepArgs: args},
		{name: "failed panic", args: args, call: func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
			panic("panic sentinel")
		}, want: failed, cause: "string", stepArgs: args},
		{name: "failed context error of its own", args: args, call: failing(context.DeadlineExceeded),
			want: failed, cause: "context.deadlineExceededError", stepArgs: args},
	}
}

// run makes the row's call in a synctest bubble and gives its env and
// answer to check.
func (r outcomeRow) run(t *testing.T, check func(*testing.T, *env, investigator.Answer)) {
	t.Helper()

	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t, investigator.Options{}, lookup(r.call))
		if r.before != nil {
			r.before(e)
		}
		if r.during != nil {
			go func() {
				time.Sleep(time.Second)
				r.during(e)
			}()
		}
		name := r.tool
		if name == "" {
			name = "lookup"
		}
		check(t, e, e.tools.Call(e.ctx, e.run, name, json.RawMessage(r.args)))
	})
}

func TestCallOutcomes(t *testing.T) {
	t.Parallel()

	seen := map[investigator.Outcome]bool{}
	for _, row := range outcomeRows() {
		seen[row.want.Outcome] = true
		t.Run(row.name, func(t *testing.T) {
			row.run(t, func(t *testing.T, _ *env, got investigator.Answer) {
				equalAnswer(t, got, row.want)
				if got.IsError() != (got.Outcome != "ok") {
					t.Errorf("IsError = %v for %q", got.IsError(), got.Outcome)
				}
			})
		})
	}
	if len(seen) != 7 {
		t.Errorf("the rows cover %d outcomes, want 7", len(seen))
	}
}

// TestCallPrecedence checks the order when several outcomes hold as a call
// finishes: ended, cancelled, busy, then what the work gave.
func TestCallPrecedence(t *testing.T) {
	t.Parallel()

	const timeout = 10 * time.Second
	// late returns after the budget, whatever its context says.
	late := func(err error) callFunc {
		return func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
			time.Sleep(timeout + 5*time.Second)
			return investigator.TextResult("late"), err
		}
	}
	tests := []struct {
		name           string
		tool           string
		call           callFunc
		before, during func(*env)
		want           investigator.Outcome
	}{
		{name: "all three", tool: "lookup", call: late(nil), during: func(e *env) { e.cancel(); e.run.Close() }, want: "ended"},
		{name: "cancelled and too late", tool: "lookup", call: late(nil), during: func(e *env) { e.cancel() }, want: "cancelled"},
		{name: "late result", tool: "lookup", call: late(nil), want: "busy"},
		{name: "late user error", tool: "lookup", call: late(&investigator.UserError{Text: "late"}), want: "busy"},
		{name: "late filter error", tool: "lookup", call: late(secretfilter.ErrInternal), want: "busy"},
		{name: "unknown tool in an ended run", tool: "other", before: func(e *env) { e.run.Close() }, want: "ended"},
		{name: "unknown tool, cancelled", tool: "other", before: func(e *env) { e.cancel() }, want: "cancelled"},
		{name: "ended before", tool: "lookup", before: func(e *env) { e.run.Close() }, want: "ended"},
		{name: "ended and cancelled before", tool: "lookup", before: func(e *env) { e.cancel(); e.run.Close() }, want: "ended"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.call == nil {
				tt.call = func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
					t.Error("the tool ran")
					return investigator.TextResult("ran"), nil
				}
			}
			row := outcomeRow{tool: tt.tool, call: tt.call, before: tt.before, during: tt.during}
			row.run(t, func(t *testing.T, _ *env, got investigator.Answer) {
				if got.Outcome != tt.want {
					t.Errorf("outcome = %q, want %q", got.Outcome, tt.want)
				}
			})
		})
	}

	// The call that holds the only slot ends the waiting call's run and then
	// gives the slot back, so the waiting call may well get it.
	t.Run("ended as the slot frees", func(t *testing.T) {
		t.Parallel()

		for range 100 {
			synctest.Test(t, func(t *testing.T) {
				var waiting *investigator.Run
				holder := lookup(func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
					time.Sleep(time.Second)
					waiting.Close()
					return investigator.TextResult("held"), nil
				})
				holder.Name = "holder"
				var ran atomic.Bool
				e := newEnv(t, investigator.Options{MaxInFlight: 1}, holder, lookup(
					func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
						ran.Store(true)
						return investigator.TextResult("ran"), nil
					}))
				waiting = e.runs.Open(t.Context(), investigator.RunInfo{ID: 2}, nil)
				var wg sync.WaitGroup
				wg.Go(func() {
					equalAnswer(t, e.tools.Call(e.ctx, e.run, "holder", nil), investigator.Answer{Outcome: "ok", Text: "held"})
				})
				synctest.Wait() // the holder has the slot
				equalAnswer(t, e.tools.Call(e.ctx, waiting, "lookup", nil), investigator.Answer{Outcome: "ended", Text: textEnded})
				wg.Wait()
				if ran.Load() {
					t.Error("the tool ran in an ended run")
				}
			})
		}
	})

	t.Run("deadline of the caller", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			e := newEnv(t, investigator.Options{}, lookup(untilDone))
			ctx, cancel := context.WithTimeout(e.ctx, time.Second)
			defer cancel()
			equalAnswer(t, e.tools.Call(ctx, e.run, "lookup", nil), investigator.Answer{Outcome: "cancelled", Text: textCancelled})
		})
	})
}

// TestCallPassesRunAndArguments checks what a tool gets.
func TestCallPassesRunAndArguments(t *testing.T) {
	t.Parallel()

	type key struct{}
	e := newEnv(t, investigator.Options{}, lookup(func(ctx context.Context, run investigator.RunInfo, args json.RawMessage) (investigator.Result, error) {
		return investigator.TextResult(fmt.Sprint(ctx.Value(key{}), " ", run.ID, " ", run.ProjectID, " ", string(args))), nil
	}))
	got := e.tools.Call(context.WithValue(e.ctx, key{}, "value"), e.run, "lookup", json.RawMessage(`{"limit": 1}`))
	equalAnswer(t, got, investigator.Answer{Outcome: "ok", Text: `value 41 7 {"limit": 1}`})
}

func TestCallFiltersBeforeCut(t *testing.T) {
	t.Parallel()

	const maxChars = 32_000
	words := strings.Repeat("a b ", maxChars)
	tests := []struct {
		name   string
		result investigator.Result
		want   string
	}{
		{"exactly the limit", investigator.TextResult(strings.Repeat("đ", maxChars)), strings.Repeat("đ", maxChars)},
		{"one character over", investigator.TextResult(strings.Repeat("đ", maxChars+1)), strings.Repeat("đ", maxChars) + cutNote},
		{"secret across the cut", investigator.TextResult(words[:31_989] + " password=hunter2-hunter2"),
			words[:31_989] + " password=" + cutNote},
		{"JSON over the limit", investigator.JSONResult(json.RawMessage(`["` + words[:maxChars] + `"]`)),
			`["` + words[:maxChars-2] + cutNote},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := newEnv(t, investigator.Options{}, lookup(answering(tt.result))).call("")
			if got.Outcome != "ok" || got.Text != tt.want {
				tail := func(s string) string { return s[max(0, len(s)-80):] }
				t.Errorf("answer = %q, %d characters ending %q; want ok, %d ending %q", got.Outcome,
					utf8.RuneCountInString(got.Text), tail(got.Text), utf8.RuneCountInString(tt.want), tail(tt.want))
			}
			if strings.Contains(got.Text, "hunt") {
				t.Error("the answer holds a piece of the secret")
			}
		})
	}

	t.Run("long user error", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, investigator.Options{}, lookup(failing(&investigator.UserError{Text: strings.Repeat("đ", maxChars+1)})))
		equalAnswer(t, e.call(""), investigator.Answer{Outcome: "refused", Text: strings.Repeat("đ", maxChars) + cutNote})
	})
}

func TestCallFiltersErrorText(t *testing.T) {
	t.Parallel()

	e := newEnv(t, investigator.Options{}, lookup(failing(&investigator.UserError{Text: "No match for password=hunter2"})))
	equalAnswer(t, e.call(""), investigator.Answer{Outcome: "refused", Text: "No match for password=[REDACTED:secret]"})
}

func TestCallIdentifiers(t *testing.T) {
	t.Parallel()

	const (
		hex32 = "9f86d081884c7d659a2feaa0c55ad015"
		hex40 = "a94a8fe5ccb19ba61c4c0873d391e987982fbbd3"
	)
	doc := `{"traceId":"` + hex32 + `","other":"` + hex32 + `","commit":"` + hex40 + `"}`
	tool := lookup(answering(investigator.JSONResult(json.RawMessage(doc))))
	tool.Identifiers = []string{"traceId"}
	e := newEnv(t, investigator.Options{}, tool)
	tool.Identifiers[0] = "other" // the set keeps its own copy
	equalAnswer(t, e.call(""), investigator.Answer{Outcome: "ok",
		Text: `{"traceId":"` + hex32 + `","other":"[REDACTED:high_entropy]","commit":"` + hex40 + `"}`})

	// A commit also stays in text.
	e = newEnv(t, investigator.Options{}, lookup(answering(investigator.TextResult("commit "+hex40))))
	equalAnswer(t, e.call(""), investigator.Answer{Outcome: "ok", Text: "commit " + hex40})
}

func TestCallArguments(t *testing.T) {
	t.Parallel()

	// sized returns a valid argument document of n bytes.
	sized := func(n int) string {
		const open, end = `{"query":"`, `"}`
		return open + strings.Repeat("sentinel ", n)[:n-len(open)-len(end)] + end
	}
	tests := []struct {
		name, args string
		want       investigator.Answer
	}{
		{"exactly 64 KiB", sized(64 << 10), investigator.Answer{Outcome: "ok", Text: "ran"}},
		{"over 64 KiB", sized(64<<10 + 1), investigator.Answer{Outcome: "refused", Text: textTooLarge}},
		{"unknown field", `{"query":"a","sentinel":1}`, investigator.Answer{Outcome: "refused", Text: textBadArguments}},
		{"missing required field", `{"limit":1}`, investigator.Answer{Outcome: "refused", Text: textBadArguments}},
		{"null required field", `{"query":null}`, investigator.Answer{Outcome: "refused", Text: textBadArguments}},
		{"trailing data", `{"query":"a"} "sentinel"`, investigator.Answer{Outcome: "refused", Text: textBadArguments}},
		{"wrong type", `{"query":{"sentinel":1}}`, investigator.Answer{Outcome: "refused", Text: textBadArguments}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, investigator.Options{}, lookup(func(_ context.Context, _ investigator.RunInfo, raw json.RawMessage) (investigator.Result, error) {
				var in lookupArgs
				if err := investigator.DecodeArgs(raw, &in, "query"); err != nil {
					return investigator.Result{}, err
				}
				return investigator.TextResult("ran"), nil
			}))
			equalAnswer(t, e.call(tt.args), tt.want)
			if strings.Contains(e.log.String(), "sentinel") {
				t.Errorf("the log holds an argument: %.300s", e.log.String())
			}
		})
	}
}

func TestCallSlotsAndTimeout(t *testing.T) {
	t.Parallel()

	busy := investigator.Answer{Outcome: "busy", Text: textBusy}
	ran := investigator.Answer{Outcome: "ok", Text: "ran"}

	t.Run("defaults across runs", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			waiting := lookup(untilDone)
			waiting.Name = "waiting"
			e := newEnv(t, investigator.Options{}, waiting, lookup(
				func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
					<-release
					return investigator.TextResult("ran"), nil
				}))

			var wg sync.WaitGroup
			for i := range 4 {
				run := e.runs.Open(t.Context(), investigator.RunInfo{ID: int64(i)}, nil)
				wg.Go(func() { equalAnswer(t, e.tools.Call(e.ctx, run, "lookup", nil), ran) })
			}
			synctest.Wait()

			// The fifth waits 6 seconds for a slot, so its tool has the
			// 4 that are left.
			start := time.Now()
			wg.Go(func() {
				equalAnswer(t, e.tools.Call(e.ctx, e.run, "waiting", nil), busy)
				if d := time.Since(start); d != 10*time.Second {
					t.Errorf("the fifth call took %v, want 10s", d)
				}
			})
			time.Sleep(6 * time.Second)
			release <- struct{}{}
			time.Sleep(time.Second)
			close(release)
			wg.Wait()
			if len(e.steps) != 1 || e.steps[0].Duration != 10*time.Second {
				t.Errorf("steps = %+v, want one of 10s", e.steps)
			}
		})
	})

	t.Run("a tool that ignores its context keeps its slot", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int64
			e := newEnv(t, investigator.Options{MaxInFlight: 1, Timeout: time.Second}, lookup(
				func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
					if calls.Add(1) == 1 {
						time.Sleep(30 * time.Second)
					}
					return investigator.TextResult("ran"), nil
				}))
			start := time.Now()
			var wg sync.WaitGroup
			wg.Go(func() {
				equalAnswer(t, e.call(""), busy)
				if d := time.Since(start); d != 30*time.Second {
					t.Errorf("the first call took %v, want 30s", d)
				}
			})
			time.Sleep(2 * time.Second)
			equalAnswer(t, e.call(""), busy)
			if d := time.Since(start); d != 3*time.Second || calls.Load() != 1 {
				t.Errorf("the second call ended at %v after %d tool calls, want 3s and 1", d, calls.Load())
			}
			wg.Wait()
			equalAnswer(t, e.call(""), ran)
		})
	})

	t.Run("a tool's own timeout", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			tool := lookup(untilDone)
			tool.Timeout = 25 * time.Second
			e := newEnv(t, investigator.Options{Timeout: time.Second}, tool)
			start := time.Now()
			equalAnswer(t, e.call(""), busy)
			if d := time.Since(start); d != 25*time.Second {
				t.Errorf("the call took %v, want 25s", d)
			}
		})
	})
}

func TestCallPanic(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		throw func()
		cause string
	}{
		{"string", func() { panic("panic sentinel") }, "string"},
		{"error", func() { panic(fmt.Errorf("panic sentinel: %w", causeError{})) }, "investigator_test.causeError"},
		{"nil", func() { panic(nil) }, "*runtime.PanicNilError"}, //nolint:govet // the value is the point
		{"nil user error", func() {
			var none *investigator.UserError
			_ = none.Error()
		}, "runtime.errorString"},
		{"nil error whose Unwrap panics", func() { panic((*fs.PathError)(nil)) }, "*fs.PathError"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			throw := true
			e := newEnv(t, investigator.Options{MaxInFlight: 1}, lookup(func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
				if throw {
					tt.throw()
				}
				return investigator.TextResult("ran"), nil
			}))
			equalAnswer(t, e.call(`{"query":"argument sentinel"}`), investigator.Answer{Outcome: "failed", Text: textInternal})
			log := e.log.String()
			if strings.Contains(log, "sentinel") {
				t.Errorf("the log holds the panic value or an argument: %s", log)
			}
			if !strings.Contains(log, `"cause":"`+tt.cause+`"`) {
				t.Errorf("the log does not name the cause %s: %s", tt.cause, log)
			}
			throw = false
			equalAnswer(t, e.call(""), investigator.Answer{Outcome: "ok", Text: "ran"}) // the slot is free again
		})
	}
}

func TestStepRecorded(t *testing.T) {
	t.Parallel()

	for _, row := range outcomeRows() {
		t.Run(row.name, func(t *testing.T) {
			row.run(t, func(t *testing.T, e *env, got investigator.Answer) {
				if row.stepArgs == "" {
					if len(e.steps) != 0 {
						t.Errorf("%d steps recorded, want none", len(e.steps))
					}
					return
				}
				if len(e.steps) != 1 {
					t.Fatalf("%d steps recorded, want 1", len(e.steps))
				}
				tool := "lookup"
				if row.tool != "" {
					tool = "unknown tool"
				}
				step := e.steps[0]
				if step.Tool != tool || step.Arguments != row.stepArgs || step.Answer != got {
					t.Errorf("step = %q %.80q %.80q, want %q %.80q %.80q",
						step.Tool, step.Arguments, step.Answer, tool, row.stepArgs, got)
				}
			})
		})
	}

	arguments := []struct{ name, args, want string }{
		{"empty", "", "{}"},
		{"white space", " \n", "{}"},
		{"null", " null ", "{}"},
		{"secret member", `{"password":"hunter2","q":"token=hunter2"}`, `{"password":"[REDACTED:secret]","q":"token=[REDACTED:secret]"}`},
		{"commit, with no exemption", `{"q":"a94a8fe5ccb19ba61c4c0873d391e987982fbbd3"}`, `{"q":"[REDACTED:high_entropy]"}`},
		{"identifier, with no exemption", `{"traceId":"9f86d081884c7d659a2feaa0c55ad015"}`, `{"traceId":"[REDACTED:high_entropy]"}`},
		{"invalid JSON", `{"password":"hunter2"`, "arguments withheld"},
		{"trailing data", `{} password=hunter2`, "arguments withheld"},
	}
	for _, tt := range arguments {
		t.Run("arguments "+tt.name, func(t *testing.T) {
			t.Parallel()

			tool := lookup(answering(investigator.TextResult("ran")))
			tool.Identifiers = []string{"traceId"}
			e := newEnv(t, investigator.Options{}, tool)
			e.call(tt.args)
			if len(e.steps) != 1 || e.steps[0].Arguments != tt.want {
				t.Errorf("steps = %+v, want one with the arguments %q", e.steps, tt.want)
			}
		})
	}
}

// TestRecorderPanic checks that a recorder that panics changes no answer and
// leaves the run usable.
func TestRecorderPanic(t *testing.T) {
	t.Parallel()

	e := newEnv(t, investigator.Options{}, lookup(answering(investigator.TextResult("ran"))))
	run := e.runs.Open(t.Context(), investigator.RunInfo{ID: 5}, func(investigator.Step) {
		panic(fmt.Errorf("recorder sentinel: %w", causeError{}))
	})
	for range 2 {
		equalAnswer(t, e.tools.Call(e.ctx, run, "lookup", nil), investigator.Answer{Outcome: "ok", Text: "ran"})
	}
	run.Close()
	log := e.log.String()
	if strings.Contains(log, "sentinel") {
		t.Errorf("the log holds the panic value: %s", log)
	}
	if n := strings.Count(log, `"cause":"investigator_test.causeError"`); n != 2 {
		t.Errorf("%d log lines name the recorder's cause, want 2: %s", n, log)
	}
}

func TestLogHoldsNoContent(t *testing.T) {
	t.Parallel()

	levels := map[investigator.Outcome]string{
		"ok": "INFO", "refused": "INFO", "cancelled": "INFO", "ended": "INFO",
		"busy": "WARN", "dropped": "WARN", "failed": "ERROR",
	}
	for _, row := range outcomeRows() {
		t.Run(row.name, func(t *testing.T) {
			row.run(t, func(t *testing.T, e *env, _ investigator.Answer) {
				log := e.log.String()
				if strings.Contains(log, "sentinel") {
					t.Errorf("the log holds content: %.300s", log)
				}
				var line map[string]any
				if err := json.Unmarshal(e.log.Bytes(), &line); err != nil {
					t.Fatalf("not exactly one log line: %v: %.300s", err, log)
				}
				keys := []string{"duration_ms", "level", "msg", "outcome", "run", "time", "tool"}
				if row.want.Outcome == "failed" {
					keys = append([]string{"cause"}, keys...)
				}
				if got := slices.Sorted(maps.Keys(line)); !slices.Equal(got, keys) {
					t.Errorf("log keys = %v, want %v", got, keys)
				}
				tool := "lookup"
				if row.tool != "" {
					tool = "unknown tool"
				}
				if line["run"] != float64(testRunID) || line["tool"] != tool || line["outcome"] != string(row.want.Outcome) ||
					line["level"] != levels[row.want.Outcome] || line["msg"] != "investigator: tool call" {
					t.Errorf("log line = %s", log)
				}
				if row.cause != "" && line["cause"] != row.cause {
					t.Errorf("cause = %v, want %q", line["cause"], row.cause)
				}
			})
		})
	}
}
