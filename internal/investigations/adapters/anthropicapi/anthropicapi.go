package anthropicapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// msgFailed is the one log line of the adapter (ADR 0033 decision 10).
const msgFailed = "investigations: the Anthropic API request failed"

// errRunEnded says that the run ended under a call while the context had not.
// A retry can help; the handler goes by the run (ADR 0033 decision 8).
var errRunEnded = errors.New("anthropicapi: the run ended during a tool call")

// Options configures New. All of it is required.
type Options struct {
	// Key is the API key. It is revealed only to build the client.
	Key config.Secret
	// UserAgent is sent with each request.
	UserAgent string
	// Logger receives one warning for each attempt that a request or an
	// answer ends with an error, never with the API's message, the key or
	// anything of the request or the answer.
	Logger *slog.Logger
}

// Adapter plays investigations with the Anthropic Messages API (ADR 0033). It
// is safe for concurrent use: its runs share one client, and so its
// connections. Make one with New.
//
// It is no investigations.Checker, so it is ready from the start (decision
// 11).
type Adapter struct {
	log    *slog.Logger
	client *client
}

var _ investigations.Investigator = (*Adapter)(nil)

// New returns an Adapter. A missing option is an error, which quotes no
// value. New makes no request and starts nothing.
func New(o Options) (*Adapter, error) {
	key := o.Key.Reveal()
	switch {
	case key == "":
		return nil, errors.New("anthropicapi: no API key")
	case o.UserAgent == "":
		return nil, errors.New("anthropicapi: no user agent")
	case o.Logger == nil:
		return nil, errors.New("anthropicapi: no logger")
	}
	return &Adapter{log: o.Logger, client: newClient(key, o.UserAgent, apiBaseURL)}, nil
}

// String keeps what an Adapter holds out of formatted output.
func (a *Adapter) String() string { return "anthropicapi.Adapter" }

// GoString is String for %#v.
func (a *Adapter) GoString() string { return a.String() }

// Investigate plays one attempt of a run: it asks the model, reports the
// answer to Turn, runs the answer's tool calls one after another and asks
// again with their results, until an answer ends the run (ADR 0033 decisions 7
// and 8).
//
// The text so far is what was streamed of the latest answer that holds text,
// complete or not. Only the text of a refused answer is dropped.
func (a *Adapter) Investigate(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
	var out investigations.Outcome
	params := newParams(req, req.Tools.Tools(ctx, req.Run))
	for {
		if ctx.Err() != nil {
			return out, ended(ctx, nil)
		}
		before := out.Text
		ans, err := a.client.ask(ctx, params, func(text string) { out.Text = text })
		if err != nil {
			return out, a.failed(ctx, req.Run, err)
		}
		if ans.stop == anthropic.StopReasonRefusal {
			out.Text = before
		}

		// A complete answer goes to Turn even when ctx has ended.
		final, fail := judge(ans)
		if err := req.Turn(ctx, investigations.TurnReport{Usage: ans.usage, Final: final, Text: out.Text}); err != nil {
			return out, ended(ctx, fmt.Errorf("anthropicapi: the turn was refused: %w", err))
		}
		switch {
		case final:
			return out, nil
		case fail != nil:
			return out, a.failed(ctx, req.Run, fail)
		}

		results, err := runCalls(ctx, req, ans.calls)
		if err != nil {
			return out, err
		}
		params.Messages = append(params.Messages, ans.message, results)
	}
}

// judge says what a complete answer means for the run (ADR 0033 decision 8):
// it is the final one, or it ends the attempt with a failure, or, with
// neither, its calls are to be run.
func judge(ans answer) (final bool, fail *failure) {
	kind := failUnexpected
	switch ans.stop {
	case anthropic.StopReasonEndTurn, anthropic.StopReasonStopSequence:
		return true, nil
	case anthropic.StopReasonMaxTokens, anthropic.StopReasonModelContextWindowExceeded:
		if ans.hasText && len(ans.calls) == 0 {
			return true, nil
		}
		kind = failCut // the last call may be cut, so none is run
	case anthropic.StopReasonToolUse:
		if runnable(ans.calls) {
			return false, nil
		}
	case anthropic.StopReasonRefusal:
		kind = failRefusal
	}
	return false, &failure{
		kind:      kind,
		status:    http.StatusOK, // ask gives an answer for no other
		category:  ans.category,
		requestID: ans.requestID,
		permanent: kind == failRefusal,
	}
}

// runCalls runs calls one after another, in their order, and returns the
// message with their results (ADR 0033 decision 7). It stops with an error when
// ctx or the run has ended.
func runCalls(ctx context.Context, req investigations.Request, calls []toolCall) (anthropic.MessageParam, error) {
	results := make([]anthropic.ContentBlockParamUnion, 0, len(calls))
	for _, call := range calls {
		if ctx.Err() != nil {
			return anthropic.MessageParam{}, ended(ctx, nil)
		}
		got := req.Tools.Call(ctx, req.Run, call.name, call.input)
		if got.Outcome == investigator.OutcomeEnded {
			return anthropic.MessageParam{}, ended(ctx, errRunEnded)
		}
		results = append(results, resultBlock(call.id, got))
	}
	return anthropic.NewUserMessage(results...), nil
}

// failed returns the error of an attempt that err, a *failure, ended, and logs
// it. When ctx has ended, that is the reason instead, and nothing is logged
// (ADR 0033 decisions 9 and 10).
func (a *Adapter) failed(ctx context.Context, run *investigator.Run, err error) error {
	if ctx.Err() != nil {
		return ended(ctx, nil)
	}
	if fail, ok := errors.AsType[*failure](err); ok {
		attrs := append([]slog.Attr{slog.Int64("run_id", run.Info().ID)}, fail.attrs()...)
		a.log.LogAttrs(ctx, slog.LevelWarn, msgFailed, attrs...)
	}
	return err
}

// ended returns err, or, when ctx has ended, an error that wraps its cause
// and err.
func ended(ctx context.Context, err error) error {
	switch {
	case ctx.Err() == nil:
		return err
	case err == nil:
		return fmt.Errorf("anthropicapi: the run was ended: %w", context.Cause(ctx))
	default:
		return fmt.Errorf("anthropicapi: the run was ended: %w; %w", context.Cause(ctx), err)
	}
}
