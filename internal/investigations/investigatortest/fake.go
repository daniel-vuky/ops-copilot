package investigatortest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// The errors of Fake. Their texts are fixed: none holds script text (ADR
// 0024 §2).
var (
	errFailed      = errors.New("investigatortest: the scripted model failed")
	errPermanent   = fmt.Errorf("investigatortest: the scripted model failed: %w", investigations.ErrPermanent)
	errCredentials = fmt.Errorf("investigatortest: the scripted model failed: %w", investigations.ErrCredentialExpired)
)

// Fake is an Observer.
var _ Observer = (*Fake)(nil)

// Fake is an adapter that plays a Script and records what each turn
// received. It is safe for concurrent use. Make one with NewFake.
//
// Investigate lists the tools once with req.Tools.Tools, then plays the
// turns in order: for each it calls req.Turn and, when Turn accepted an
// answer that is not final, each of its calls, one at a time, with
// req.Tools.Call. It keeps the latest non-empty text, never the thinking,
// and stops at the first refusal of Turn, at the end of ctx, at the turn
// Script.FailAt, or after a final answer. When the script runs out without
// a final turn, Investigate returns the latest text and a nil error.
type Fake struct {
	script Script

	mu       sync.Mutex
	requests []investigations.Request
	received [][]string
	offered  []string
}

// NewFake returns a Fake that plays s.
func NewFake(s Script) *Fake { return &Fake{script: s} }

// Investigate plays the script (ADR 0024 §2).
func (f *Fake) Investigate(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()

	listing := req.Tools.Tools(ctx, req.Run)
	offered := make([]string, 0, len(listing))
	for _, tool := range listing {
		offered = append(offered, tool.Name)
	}
	f.mu.Lock()
	f.offered = offered
	f.mu.Unlock()

	var text string
	var answers []string
	for i, turn := range f.script.Turns {
		if ctx.Err() != nil {
			return investigations.Outcome{Text: text}, ended(ctx)
		}
		f.mu.Lock()
		f.received = append(f.received, answers)
		f.mu.Unlock()
		if i+1 == f.script.FailAt {
			return investigations.Outcome{Text: text}, failure(f.script.Fail)
		}

		if turn.Text != "" {
			text = turn.Text
		}
		final := len(turn.Calls) == 0
		if err := req.Turn(ctx, investigations.TurnReport{Usage: turn.Usage, Final: final, Text: text}); err != nil {
			return investigations.Outcome{Text: text}, fmt.Errorf("investigatortest: the turn was refused: %w", err)
		}
		if final {
			return investigations.Outcome{Text: text}, nil
		}

		answers = make([]string, 0, len(turn.Calls))
		for _, c := range turn.Calls {
			if ctx.Err() != nil {
				return investigations.Outcome{Text: text}, ended(ctx)
			}
			answers = append(answers, req.Tools.Call(ctx, req.Run, c.Name, c.Args).Text)
		}
	}
	if ctx.Err() != nil {
		return investigations.Outcome{Text: text}, ended(ctx)
	}
	return investigations.Outcome{Text: text}, nil
}

// ended returns the error of an attempt whose context ended: it wraps the
// context's cause.
func ended(ctx context.Context) error {
	return fmt.Errorf("investigatortest: the context ended: %w", context.Cause(ctx))
}

// failure returns the error of a scripted failure: fixed text, passing on
// only that it wraps ErrCredentialExpired or ErrPermanent.
func failure(fail error) error {
	switch {
	case errors.Is(fail, investigations.ErrCredentialExpired):
		return errCredentials
	case errors.Is(fail, investigations.ErrPermanent):
		return errPermanent
	default:
		return errFailed
	}
}

// Requests returns the requests Investigate got, in order.
func (f *Fake) Requests() []investigations.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

// Offered returns the names of the tools the latest Investigate call listed
// with Toolset.Tools, in order.
func (f *Fake) Offered() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.offered)
}

// StopsAtRefusal returns true: Fake plays no turn after Turn refuses one.
func (f *Fake) StopsAtRefusal() bool { return true }

// Received returns, for each turn played, the tool answers the model had
// received for it: none for the first, then the answers of the previous
// turn's calls, in order.
func (f *Fake) Received() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.received))
	for i, a := range f.received {
		out[i] = slices.Clone(a)
	}
	return out
}
