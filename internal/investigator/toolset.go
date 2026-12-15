package investigator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Defaults and bounds of a call (ADR 0021 decisions 1, 2 and 4).
const (
	// defaultMaxInFlight is the most calls running at once across all runs.
	defaultMaxInFlight = 4
	// defaultTimeout is the budget of one call, the wait for a slot
	// included.
	defaultTimeout = 10 * time.Second
	// maxArguments is the largest argument document, in bytes.
	maxArguments = 64 << 10
	// resultMaxChars is the longest answer in characters (runes), the note
	// of a cut not counted.
	resultMaxChars = 32_000
)

// The fixed texts of an answer (ADR 0021 decisions 1 to 3).
const (
	textUnknownTool  = "There is no tool with that name"
	textBadArguments = "The arguments are not valid for this tool"
	textTooLarge     = "The arguments are over 64 KiB"
	textBusy         = "The server is busy; try again"
	textCancelled    = "The call was cancelled"
	textEnded        = "This run has ended"
	textDropped      = "The result was dropped because it could not be checked for secrets"
	textFailed       = "internal error"
	// textCut is the last line of an answer that was cut.
	textCut = "\n[The result was cut at 32,000 characters.]"
)

// The fixed texts of a step and a log line (ADR 0021 decisions 3 and 5).
const (
	stepUnknownTool       = "unknown tool"
	stepArgumentsWithheld = "arguments withheld"
)

// Outcome says how a call ended (ADR 0021 decision 3).
type Outcome string

// The outcomes. When several hold as a call finishes, OutcomeEnded comes
// first, then OutcomeCancelled, then OutcomeBusy, then what the work gave.
const (
	// OutcomeOK: the tool answered.
	OutcomeOK Outcome = "ok"
	// OutcomeRefused: unknown tool, bad arguments, or a *UserError.
	OutcomeRefused Outcome = "refused"
	// OutcomeBusy: no slot in time, or the call's budget passed.
	OutcomeBusy Outcome = "busy"
	// OutcomeCancelled: the caller's context ended while the run is open.
	OutcomeCancelled Outcome = "cancelled"
	// OutcomeEnded: the run ended before or during the call.
	OutcomeEnded Outcome = "ended"
	// OutcomeDropped: the secret filter failed, in the tool or after it.
	OutcomeDropped Outcome = "dropped"
	// OutcomeFailed: any other error, or a panic.
	OutcomeFailed Outcome = "failed"
)

// Answer is what a call gives: a filtered, cut or fixed text and an outcome
// (ADR 0021 decisions 2 and 3).
type Answer struct {
	Text    string
	Outcome Outcome
}

// IsError reports whether the answer is an error result: every outcome but
// OutcomeOK (ADR 0021 decision 3).
func (a Answer) IsError() bool { return a.Outcome != OutcomeOK }

// Step is one finished call, as a run's Recorder gets it (ADR 0021 decision
// 3). Nothing in it is unfiltered.
type Step struct {
	// Tool is the tool's name, or "unknown tool".
	Tool string
	// Arguments are the filtered arguments as compact JSON, "{}" when the
	// call had none, or "arguments withheld" when the filter failed.
	// Arguments over 64 KiB are refused but still recorded, filtered, up to
	// the filter's input bound (secretfilter.MaxInput). Only an in-process
	// caller can send them, since the endpoint bounds its bodies. Whoever
	// stores steps must bound what it stores.
	Arguments string
	// Answer is what the caller got.
	Answer Answer
	// Duration is the time of the call, the wait for a slot included.
	Duration time.Duration
}

// Options configures NewToolset.
type Options struct {
	// Logger receives one line per call, never with an argument, a result,
	// a token, a panic value or an error text (ADR 0021 decision 5).
	Logger *slog.Logger
	// MaxInFlight is the most calls running at once across all runs. 0
	// means 4.
	MaxInFlight int
	// Timeout is the budget of one call of a tool that sets none, the wait
	// for a slot included. 0 means 10 seconds.
	Timeout time.Duration
}

// Toolset is the fixed set of tools and the one path that runs them (ADR
// 0021 decision 1). It is safe for concurrent use.
type Toolset struct {
	log     *slog.Logger
	timeout time.Duration
	// slots holds one value per running call.
	slots  chan struct{}
	tools  []*Tool
	byName map[string]*Tool
}

// NewToolset returns the set of tools, with limits of its own (ADR 0021
// decisions 1 and 4). A nil logger, a negative option or tool timeout, an
// empty or repeated name, a nil Call, and an input schema that is not a JSON
// object with "type":"object" are errors.
func NewToolset(o Options, tools ...Tool) (*Toolset, error) {
	if o.Logger == nil {
		return nil, errors.New("investigator: tool set without a logger")
	}
	if o.MaxInFlight < 0 || o.Timeout < 0 {
		return nil, fmt.Errorf("investigator: negative limit: %d calls in flight, timeout %v", o.MaxInFlight, o.Timeout)
	}
	if o.MaxInFlight == 0 {
		o.MaxInFlight = defaultMaxInFlight
	}
	if o.Timeout == 0 {
		o.Timeout = defaultTimeout
	}
	t := &Toolset{
		log:     o.Logger,
		timeout: o.Timeout,
		slots:   make(chan struct{}, o.MaxInFlight),
		byName:  make(map[string]*Tool, len(tools)),
	}
	for i, tool := range tools {
		if err := checkTool(tool); err != nil {
			return nil, fmt.Errorf("investigator: tool %d (%q): %w", i, tool.Name, err)
		}
		if t.byName[tool.Name] != nil {
			return nil, fmt.Errorf("investigator: two tools are named %q", tool.Name)
		}
		tool.InputSchema = slices.Clone(tool.InputSchema)
		tool.Identifiers = slices.Clone(tool.Identifiers)
		t.tools = append(t.tools, &tool)
		t.byName[tool.Name] = &tool
	}
	return t, nil
}

// checkTool returns why tool cannot be in a set, or nil.
func checkTool(tool Tool) error {
	switch {
	case tool.Name == "":
		return errors.New("no name")
	case tool.Call == nil:
		return errors.New("no function")
	case tool.Timeout < 0:
		return errors.New("negative timeout")
	}
	var schema map[string]any
	if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
		return fmt.Errorf("input schema: %w", err)
	}
	if schema["type"] != "object" {
		return errors.New(`the input schema has no "type":"object"`)
	}
	return nil
}

// Tools lists the tools in the order they were given, for both adapters (ADR
// 0021 decision 1). The caller may change what it gets.
func (t *Toolset) Tools() []ToolInfo {
	infos := make([]ToolInfo, len(t.tools))
	for i, tool := range t.tools {
		infos[i] = ToolInfo{
			Name:        tool.Name,
			Title:       tool.Title,
			Description: tool.Description,
			InputSchema: slices.Clone(tool.InputSchema),
		}
	}
	return infos
}

// Call runs the tool called name in run, which comes from Runs.Open or
// Runs.Lookup, and returns what to show Claude, never an error (ADR 0021
// decisions 1 to 5). It is the only way to run a tool.
//
// One budget covers the wait for a slot and the work. The result is filtered
// whole and then cut. A panic in the tool is recovered. While the run is
// open its recorder gets one step before Call returns; a call that finishes
// after the run ended answers OutcomeEnded and leaves no step. Every call
// writes one log line.
//
// Call returns only when the tool has: a tool that ignores its context holds
// up its caller, and its slot.
func (t *Toolset) Call(ctx context.Context, run *Run, name string, args json.RawMessage) Answer {
	start := time.Now()
	tool, label := t.byName[name], name
	if tool == nil {
		label = stepUnknownTool
	}
	answer, cause := t.answer(ctx, run, tool, args)
	step := Step{Tool: label, Answer: answer, Duration: time.Since(start)}
	if run.rec != nil {
		step.Arguments = stepArguments(args)
	}
	open, recorderFault := run.finish(step)
	if !open {
		answer, cause = Answer{Text: textEnded, Outcome: OutcomeEnded}, ""
	}

	attrs := []slog.Attr{
		slog.Int64("run", run.info.ID),
		slog.String("tool", label),
		slog.String("outcome", string(answer.Outcome)),
		slog.Float64("duration_ms", float64(step.Duration.Microseconds())/1000),
	}
	if cause != "" {
		attrs = append(attrs, slog.String("cause", cause))
	}
	t.log.LogAttrs(ctx, logLevel(answer.Outcome), "investigator: tool call", attrs...)
	if recorderFault != "" {
		t.log.LogAttrs(ctx, slog.LevelError, "investigator: the recorder of a run panicked",
			slog.Int64("run", run.info.ID), slog.String("tool", label), slog.String("cause", recorderFault))
	}
	return answer
}

// logLevel returns the level of a call's log line: an error for what is a
// fault here, a warning for what an operator may want to act on.
func logLevel(o Outcome) slog.Level {
	switch o {
	case OutcomeFailed:
		return slog.LevelError
	case OutcomeBusy, OutcomeDropped:
		return slog.LevelWarn
	default:
		return slog.LevelInfo
	}
}

// answer runs tool, nil when the name is unknown, under the call's budget.
// It returns the answer for a run that is still open, which the caller
// checks, and for OutcomeFailed the type of the cause.
func (t *Toolset) answer(ctx context.Context, run *Run, tool *Tool, args json.RawMessage) (answer Answer, cause string) {
	if tool == nil {
		answer = Answer{Text: textUnknownTool, Outcome: OutcomeRefused}
	} else if len(args) > maxArguments {
		answer = Answer{Text: textTooLarge, Outcome: OutcomeRefused}
	} else {
		timeout := tool.Timeout
		if timeout == 0 {
			timeout = t.timeout
		}
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		stop := context.AfterFunc(run.ctx, cancel)
		defer stop()

		select {
		case t.slots <- struct{}{}:
			// AfterFunc cancels in a goroutine of its own, so callCtx may
			// still look open just after the run ended. Without this the
			// tool would start in an ended run.
			if run.ctx.Err() != nil {
				cancel()
			}
			answer, cause = t.work(callCtx, run.info, tool, args)
		case <-callCtx.Done():
		}
		if callCtx.Err() != nil {
			// The budget passed, or the caller or the run ended; the
			// latter two win, below and in Call.
			answer, cause = Answer{Text: textBusy, Outcome: OutcomeBusy}, ""
		}
	}
	if ctx.Err() != nil {
		answer, cause = Answer{Text: textCancelled, Outcome: OutcomeCancelled}, ""
	}
	return answer, cause
}

// work runs the tool and filters what it gives, in the slot the caller took,
// which it gives back. Filtering keeps the slot, since a result can be 4 MiB.
// A panic is an OutcomeFailed. When ctx has ended already the tool does not
// run, and the answer is empty: the caller replaces it.
func (t *Toolset) work(ctx context.Context, info RunInfo, tool *Tool, args json.RawMessage) (answer Answer, cause string) {
	defer func() { <-t.slots }()
	if ctx.Err() != nil {
		return Answer{}, ""
	}
	defer func() {
		if v := recover(); v != nil {
			answer, cause = Answer{Text: textFailed, Outcome: OutcomeFailed}, causeType(v)
		}
	}()

	result, err := tool.Call(ctx, info, args)
	outcome := OutcomeOK
	var userErr *UserError
	switch {
	case err == nil:
	case filterFailed(err): // first, so it also wins over a *UserError beside it
		return Answer{Text: textDropped, Outcome: OutcomeDropped}, ""
	case errors.As(err, &userErr):
		outcome, result = OutcomeRefused, TextResult(userErr.Text)
	default:
		return Answer{Text: textFailed, Outcome: OutcomeFailed}, causeType(err)
	}
	text, err := filterResult(result, tool.Identifiers)
	switch {
	case err == nil:
		return Answer{Text: text, Outcome: outcome}, ""
	case filterFailed(err):
		return Answer{Text: textDropped, Outcome: OutcomeDropped}, ""
	default:
		return Answer{Text: textFailed, Outcome: OutcomeFailed}, causeType(err)
	}
}

// filterFailed reports whether err says that the secret filter failed (ADR
// 0012 §12).
func filterFailed(err error) bool {
	return errors.Is(err, secretfilter.ErrInput) || errors.Is(err, secretfilter.ErrInternal)
}

// noResultError is the fault of a tool that returned the zero Result.
type noResultError struct{}

func (noResultError) Error() string { return "investigator: the tool returned neither text nor JSON" }

// filterResult filters the whole of r, and only then cuts it, so a secret
// across the cut is replaced and not shown in part (ADR 0021 decision 2).
// Its errors are those of the filter, and noResultError for the zero Result.
func filterResult(r Result, identifiers []string) (string, error) {
	var text string
	switch r.kind {
	case resultText:
		filtered, err := secretfilter.Text(r.text, secretfilter.Options{ToolOutput: true})
		if err != nil {
			return "", err
		}
		text = filtered
	case resultJSON:
		filtered, err := secretfilter.JSON(r.json, secretfilter.Options{ToolOutput: true, Identifiers: identifiers})
		if err != nil {
			return "", err
		}
		text = string(filtered)
	default:
		return "", noResultError{}
	}
	text, cut := secretfilter.Cut(text, resultMaxChars)
	if cut {
		text += textCut
	}
	return text, nil
}

// stepArguments returns the arguments as a step holds them: filtered with no
// exemption, or a fixed text when the filter fails (ADR 0021 decision 3).
func stepArguments(args json.RawMessage) string {
	if noArguments(args) {
		return "{}"
	}
	filtered, err := secretfilter.JSON(args, secretfilter.Options{})
	if err != nil {
		return stepArgumentsWithheld
	}
	return string(filtered)
}

// causeType returns the type of a panic value, or of the root cause when it
// is an error. It is all a log line says of a fault, because the text may
// hold arguments or a result (ADR 0021 decision 5). It runs while a panic is
// being recovered, so it must not panic itself: for an error whose Unwrap
// does (a nil *fs.PathError, for one) it stops at that error.
func causeType(v any) (name string) {
	name = fmt.Sprintf("%T", v)
	defer func() { _ = recover() }()
	if err, ok := v.(error); ok {
		for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(next) {
			name = fmt.Sprintf("%T", next)
		}
	}
	return name
}
