package companymcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// The waits of the loop, from the end of one try to the start of the next (ADR
// 0023 decision 4).
const (
	goodWait = 5 * time.Minute
	badWait  = time.Minute
)

// State says whether the company MCP can be reached (ADR 0023 decision 9).
type State string

// The states. Only the tries of Run change them, never a call.
const (
	// StateOff: there is no proxy.
	StateOff State = "off"
	// StateChecking: no try has ended yet.
	StateChecking State = "checking"
	// StateReachable: the last try got a list.
	StateReachable State = "reachable"
	// StateUnreachable: the last try failed.
	StateUnreachable State = "unreachable"
)

// Status is a State and when the last try ended, the zero time while none has.
type Status struct {
	State     State
	CheckedAt time.Time
}

// Status returns the status. That of a nil proxy is StateOff.
func (p *Proxy) Status() Status {
	if p == nil {
		return Status{State: StateOff}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status
}

// Run asks the company MCP for its tools at once and then again and again, 5
// minutes after a good try and 1 minute after a failed one (ADR 0023 decision
// 4). It returns nil when ctx ends, once the try in flight has. Call it once.
func (p *Proxy) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		wait := p.bad
		if p.refresh(ctx) {
			wait = p.good
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}
	return nil
}

// failure says why a try failed, in what may be logged of it (ADR 0023 decisions
// 4, 8 and 9). The zero failure is a good try.
type failure struct {
	cause  string // the type of the error or of the panic value
	status int    // the Code of a *StatusError, else 0
}

// refresh makes one try and reports whether it got a list. A try that ends
// after ctx changes nothing, since it says nothing of the company MCP.
func (p *Proxy) refresh(ctx context.Context) (good bool) {
	l, failed := p.look(ctx)
	good = failed == failure{}
	if ctx.Err() != nil {
		return false
	}
	now := Status{State: StateReachable, CheckedAt: p.clock.Now()}
	if !good {
		now.State = StateUnreachable
	}

	p.mu.Lock()
	before := p.status.State
	p.status = now
	if good {
		p.fit = l.tools
	}
	p.mu.Unlock()

	if now.State != before || failed != p.failed {
		p.logState(ctx, now.State, failed)
	}
	p.failed = failed
	if good {
		p.logTools(ctx, l)
	}
	if before == StateChecking {
		close(p.tried)
	}
	return good
}

// listing is what fit says of one list.
type listing struct {
	tools             map[string]fitTool
	reasons, warnings map[string]string
}

// look asks for the list and judges it, within CallTimeout. When that fails or
// panics, failed says why.
func (p *Proxy) look(ctx context.Context) (l listing, failed failure) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	defer func() {
		if v := recover(); v != nil {
			l, failed = listing{}, failure{cause: fmt.Sprintf("%T", v)}
			// A fault of the binary, which "unreachable" would hide.
			p.log.LogAttrs(ctx, slog.LevelError, "company mcp: the refresh panicked", slog.String("cause", failed.cause))
		}
	}()
	list, err := p.server.ListTools(ctx)
	if err != nil {
		failed.cause = fmt.Sprintf("%T", err)
		var unexpected *StatusError
		if errors.As(err, &unexpected) {
			failed.status = unexpected.Code
		}
		return listing{}, failed
	}
	l.tools, l.reasons, l.warnings = fit(list, p.tools, p.repoArg)
	return l, failure{}
}

// logState logs a change of state, or of the failure while the state stays
// unreachable (ADR 0023 decision 9).
func (p *Proxy) logState(ctx context.Context, state State, failed failure) {
	if state == StateReachable {
		p.log.LogAttrs(ctx, slog.LevelInfo, "company mcp: reachable")
		return
	}
	attrs := []slog.Attr{slog.String("cause", failed.cause)}
	if failed.status != 0 {
		attrs = append(attrs, slog.Int("status", failed.status))
	}
	p.log.LogAttrs(ctx, slog.LevelWarn, "company mcp: unreachable", attrs...)
}

// logTools logs each tool whose reason or warning is not that of the last good
// list, and keeps the new ones (ADR 0023 decision 4). Both are fixed texts. A
// tool that has neither any more is not logged.
func (p *Proxy) logTools(ctx context.Context, l listing) {
	for _, name := range p.tools {
		message, note := "company mcp: tool not offered", l.reasons[name]
		if note == "" {
			message, note = "company mcp: tool offered with a warning", l.warnings[name]
		}
		if note != "" && note != p.noted[name] {
			p.log.LogAttrs(ctx, slog.LevelWarn, message, slog.String("tool", name), slog.String("reason", note))
		}
		p.noted[name] = note
	}
}
