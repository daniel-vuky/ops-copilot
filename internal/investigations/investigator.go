package investigations

import (
	"context"
	"errors"
	"fmt"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// Investigator is the port to the model (ADR 0024 §2). The cli adapter of
// UC-22 and the api adapter of UC-26 implement it, and both pass the shared
// test set of investigatortest (§17).
//
// Investigate plays one attempt of a run. A turn is one answer of the
// model, whatever tool calls it holds; the adapter reports each with
// req.Turn, which decides whether the run goes on. Every tool call goes
// through req.Tools.Call with req.Run. The adapter stores and filters
// nothing: the domain does. It logs nothing but the api adapter's warning of
// a failed request (ADR 0033 decision 10), and the cli adapter's of a file it
// could not remove or a broken lock (ADR 0029 decisions 4 and 5).
//
//   - When Turn refuses, the domain has closed req.Run already: the adapter
//     asks the model nothing more and returns the text so far with an error
//     that wraps Turn's.
//   - When ctx ends, the adapter stops within 1 second and returns the text
//     so far with an error wrapping context.Cause(ctx).
//   - Any other failure is an error of fixed text, built from no model
//     text, tool result or credential. One wrapping ErrPermanent says a
//     retry cannot help; ErrCredentialExpired, which wraps it, says the CLI
//     credential expired.
type Investigator interface {
	Investigate(ctx context.Context, req Request) (Outcome, error)
}

// Checker is the optional start-up check of an adapter (ADR 0029 decision
// 6). The run service finds it by a type assertion on the Investigator, and
// calls it with an open run of id 0 that has no recorder, fixed texts, no
// Limits and a nil Turn.
//
// Check returns nil when the adapter may play runs, and stops when ctx
// ends: the service waits for it. An error that wraps ErrPermanent, such as
// a *CheckError, is not tried again. The texts of its errors are fixed, as
// Investigate's are.
type Checker interface {
	Check(ctx context.Context, req Request) error
}

// Request is what one attempt gives the adapter (ADR 0024 §2).
type Request struct {
	// Run is the open run; UC-22 asks it for the token.
	Run *investigator.Run
	// Tools lists the tools with Tools(ctx, Run) and calls them with
	// Call(ctx, Run, …).
	Tools *investigator.Toolset
	// Model is MODEL.
	Model string
	// System is the fixed instructions (§12.2).
	System string
	// Prompt is the first user message (§12.2).
	Prompt string
	// Limits is what is left of the budgets, for a backstop of the
	// adapter's own. Turn decides.
	Limits Limits
	// Turn records one answer of the model and says whether the run goes
	// on: a non-nil error refuses it. It refuses only an answer that is not
	// final.
	Turn func(ctx context.Context, t TurnReport) error
}

// Limits is what is left of a run's budgets (ADR 0024 §2).
type Limits struct {
	Tokens, Turns int64
}

// TurnReport is what the adapter learned of one answer (ADR 0024 §2, as
// amended by ADR 0033 decision 8).
type TurnReport struct {
	// Usage is what the adapter learned since the last Turn, a correction
	// of an earlier figure included.
	Usage Usage
	// Final says that the model is done: the answer ends the run. It is
	// false for an answer with tool calls to run, and for one after which the
	// attempt ends with an error, such as a refusal.
	Final bool
	// Text is as Outcome.Text, after this answer.
	Text string
}

// Usage is the tokens of a turn as the model reports them (ADR 0024 §2).
type Usage struct {
	Input, CacheCreation, CacheRead, Output int64
}

// Counted returns the tokens a turn spends of the token budget: output
// tokens and input tokens not read from the cache (ADR 0003 §9, ADR 0024
// §2). CacheRead counts toward no budget.
func (u Usage) Counted() int64 {
	return u.Input + u.CacheCreation + u.Output
}

// Outcome is what an attempt gives back (ADR 0024 §2, as amended by ADR 0033
// decision 8).
type Outcome struct {
	// Text is the text blocks, joined by a line break, of the latest
	// answer that holds text; never thinking, nor the text of an answer the
	// api adapter saw refused.
	Text string
}

// The errors of the port (ADR 0024 §2, §12).
var (
	// ErrPermanent says that a retry cannot help, such as for an adapter
	// that is not set up.
	ErrPermanent = errors.New("investigations: the investigator cannot run")
	// ErrCredentialExpired says the CLI credential expired (ADR 0003 §4).
	ErrCredentialExpired = fmt.Errorf("investigations: CLI credential expired: %w", ErrPermanent)
	// ErrBudget is wrapped by every *BudgetError.
	ErrBudget = errors.New("investigations: budget reached")
	// ErrTimeBudget is the cause of the attempt's context when the time
	// budget passes.
	ErrTimeBudget = errors.New("investigations: time budget reached")
	// ErrRunEnded is the cause of the attempt's context when the
	// investigator.Run ended while neither Turn nor the handler closed it.
	ErrRunEnded = errors.New("investigations: the tool run ended")
)

// BudgetError is the refusal of Turn when a run reaches its token or turn
// budget (ADR 0024 §12.4). It wraps ErrBudget.
type BudgetError struct {
	// Reason is the budget's end reason.
	Reason EndReason
}

// Error returns a fixed text for each budget reason Turn refuses with (ADR
// 0024 §12.4: tokens and turns); any other reason gives ErrBudget's text.
func (e *BudgetError) Error() string {
	switch e.Reason {
	case ReasonBudgetTokens:
		return "investigations: token budget reached"
	case ReasonBudgetTurns:
		return "investigations: turn budget reached"
	default:
		return ErrBudget.Error()
	}
}

// Unwrap returns ErrBudget.
func (e *BudgetError) Unwrap() error { return ErrBudget }

// CheckReason says why a check failed (ADR 0029 decision 6).
type CheckReason string

// The reasons of a failed check.
const (
	CheckLockBroken   CheckReason = "lock_broken"
	CheckRunsAsRoot   CheckReason = "runs_as_root"
	CheckRootWritable CheckReason = "root_writable"
	CheckNotStarted   CheckReason = "cli_not_started"
)

// CheckError is a failed check that a retry cannot help (ADR 0029 decision
// 6). It wraps ErrPermanent. Investigate returns one too, with
// CheckLockBroken, when a run finds the lock broken (decision 7).
type CheckError struct {
	Reason CheckReason
}

// Error returns a fixed text, without the reason.
func (e *CheckError) Error() string { return "investigations: the investigator's check failed" }

// Unwrap returns ErrPermanent.
func (e *CheckError) Unwrap() error { return ErrPermanent }
