package companymcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// try is what the company MCP does with one list.
type try struct {
	tools []ServerTool
	err   error
	panic any
	// takes is how long the list takes.
	takes time.Duration
}

// script returns a list function that does one try after the other, the last
// one again and again, and a function that says when each began, from now.
func script(tries ...try) (list func(context.Context) ([]ServerTool, error), began func() []time.Duration) {
	start := time.Now()
	var mu sync.Mutex
	var at []time.Duration
	list = func(context.Context) ([]ServerTool, error) {
		mu.Lock()
		at = append(at, time.Since(start))
		now := tries[min(len(at), len(tries))-1]
		mu.Unlock()
		time.Sleep(now.takes)
		if now.panic != nil {
			panic(now.panic)
		}
		return now.tools, now.err
	}
	began = func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(at)
	}
	return list, began
}

// wantStatus checks the status, with the time on the proxy's clock of a try
// that ended just now.
func wantStatus(t *testing.T, p *Proxy, state State) {
	t.Helper()
	if got, want := p.Status(), (Status{State: state, CheckedAt: clockAhead{}.Now()}); got != want {
		t.Errorf("Status() = %v, want %v", got, want)
	}
}

// wantLog checks the log lines since the last look.
func wantLog(t *testing.T, log *logBuffer, want ...string) {
	t.Helper()
	if got := log.take(t); !slices.Equal(got, want) {
		t.Errorf("log = %q, want %q", got, want)
	}
}

const logReachable = "INFO company mcp: reachable"

// TestRunCadence checks that the first try is made at once, and the next 5
// minutes after the end of a good one and 1 minute after that of a failed one
// (ADR 0023 decision 4).
func TestRunCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		good := try{tools: []ServerTool{readFile(checkSchema)}, takes: 10 * time.Second}
		bad := try{err: &UnreachableError{}, takes: 20 * time.Second}
		e := newEnv(t)
		list, began := script(good, good, bad, try{panic: "zebra"}, good)
		e.server.list = list
		e.start(t)
		time.Sleep(20 * time.Minute)
		synctest.Wait()
		want := []time.Duration{
			0,
			5*time.Minute + 10*time.Second,
			10*time.Minute + 20*time.Second,
			11*time.Minute + 40*time.Second,
			12*time.Minute + 40*time.Second,
			17*time.Minute + 50*time.Second,
		}
		if got := began(); !slices.Equal(got, want) {
			t.Errorf("tries began at %v, want %v", got, want)
		}
	})
}

// TestRunStatus follows the status and the definitions through good and failed
// tries (ADR 0023 decisions 4 and 9).
func TestRunStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		good := try{tools: []ServerTool{readFile(checkSchema)}, takes: time.Second}
		e := newEnv(t)
		e.server.list, _ = script(good, try{err: &TokenError{}}, try{err: &TokenError{}}, good, try{tools: []ServerTool{}})
		if got := e.proxy.Status(); got != (Status{State: StateChecking}) {
			t.Errorf("Status() before Run = %v", got)
		}
		e.start(t)
		synctest.Wait()
		if got := e.proxy.Status(); got != (Status{State: StateChecking}) {
			t.Errorf("Status() in the first try = %v", got)
		}

		time.Sleep(time.Second)
		synctest.Wait()
		wantStatus(t, e.proxy, StateReachable)
		wantLog(t, e.log, logReachable)

		time.Sleep(5 * time.Minute)
		synctest.Wait()
		wantStatus(t, e.proxy, StateUnreachable)
		wantLog(t, e.log, "WARN company mcp: unreachable|cause=*companymcp.TokenError")
		if len(e.definitions(t, shopID)) != 1 {
			t.Error("the last good list is gone")
		}
		if got, err := e.ask(t, ""); err != nil || got.Text != "ok" {
			t.Errorf("Call() = %v, %v, want the answer", got, err)
		}
		wantStatus(t, e.proxy, StateUnreachable) // a good call does not change it

		time.Sleep(time.Minute)
		synctest.Wait()
		wantStatus(t, e.proxy, StateUnreachable)
		wantLog(t, e.log)

		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		wantStatus(t, e.proxy, StateReachable)
		wantLog(t, e.log, logReachable)
		e.server.call = fails(&UnreachableError{})
		_, _ = e.ask(t, "")
		wantStatus(t, e.proxy, StateReachable) // nor does a failed one

		// A good list without the tool takes it away.
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if defs := e.definitions(t, shopID); len(defs) != 0 {
			t.Errorf("Definitions() = %v, want none", defs)
		}
		got, err := e.ask(t, "")
		wantUserError(t, got, err, textNotOffered)
		wantLog(t, e.log, "WARN company mcp: tool not offered|reason="+reasonMissing+"|tool=read_file")
	})
}

func TestStatusOff(t *testing.T) {
	var p *Proxy
	if got := p.Status(); got != (Status{State: StateOff}) {
		t.Errorf("Status() of a nil proxy = %v", got)
	}
}

// TestRunLogsTools checks that the reason or the warning of a tool is logged
// once for each change since the last good list (ADR 0023 decision 4).
func TestRunLogsTools(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		named := func(name string, readOnly bool) ServerTool {
			tool := readFile(checkSchema)
			tool.Name, tool.ReadOnly = name, readOnly
			return tool
		}
		all := func(readOnly bool) try { return try{tools: []ServerTool{named("a", readOnly), named("b", readOnly)}} }
		e := newEnv(t, "b", "a")
		e.server.list, _ = script(
			all(true), all(false), all(false), try{err: &UnreachableError{}}, all(false), // 0, 5, 10, 15, 16 minutes
			try{tools: []ServerTool{named("a", true)}}, all(true), all(false), // 21, 26, 31 minutes
		)
		warning := func(name string) string {
			return "WARN company mcp: tool offered with a warning|reason=" + warningNoHint + "|tool=" + name
		}
		e.start(t)
		for i, step := range []struct {
			after time.Duration
			want  []string
		}{
			{0, []string{logReachable}},
			{5 * time.Minute, []string{warning("b"), warning("a")}},
			{5 * time.Minute, nil},
			{5 * time.Minute, []string{"WARN company mcp: unreachable|cause=*companymcp.UnreachableError"}},
			{time.Minute, []string{logReachable}},
			{5 * time.Minute, []string{"WARN company mcp: tool not offered|reason=" + reasonMissing + "|tool=b"}},
			{5 * time.Minute, nil},
			{5 * time.Minute, []string{warning("b"), warning("a")}},
		} {
			time.Sleep(step.after)
			synctest.Wait()
			if got := e.log.take(t); !slices.Equal(got, step.want) {
				t.Errorf("step %d: log = %q, want %q", i, got, step.want)
			}
		}
	})
}

// TestRunLogsCause checks that the unreachable line comes again when the cause
// changes, the status of a *StatusError included, and only then.
func TestRunLogsCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		good := try{tools: []ServerTool{readFile(checkSchema)}}
		e := newEnv(t)
		e.server.list, _ = script(
			try{err: &UnreachableError{}}, try{err: &UnreachableError{}}, try{err: &TokenError{}},
			try{err: &StatusError{Code: 502}}, try{err: &StatusError{Code: 502}}, try{err: &StatusError{Code: 503}},
			good, try{err: &StatusError{Code: 503}},
		)
		e.start(t)
		time.Sleep(11*time.Minute + time.Second) // into the wait after the last failed try
		synctest.Wait()

		const unreachable = `"level":"WARN","msg":"company mcp: unreachable","cause":"*companymcp.`
		want := []string{
			unreachable + `UnreachableError"}`,
			unreachable + `TokenError"}`,
			unreachable + `StatusError","status":502}`,
			unreachable + `StatusError","status":503}`,
			`"level":"INFO","msg":"company mcp: reachable"}`,
			unreachable + `StatusError","status":503}`,
		}
		var got []string
		for line := range strings.Lines(e.log.String()) {
			_, line, _ = strings.Cut(strings.TrimSpace(line), ",") // the time
			got = append(got, line)
		}
		if !slices.Equal(got, want) {
			t.Errorf("log = %q, want %q", got, want)
		}
	})
}

// TestRunPanic checks that a panic counts as a failed try and that only its
// type is logged (ADR 0023 decision 4).
func TestRunPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.server.list, _ = script(
			try{panic: "zebra in a string"}, try{panic: errors.New("zebra in an error")},
			try{tools: []ServerTool{readFile(checkSchema)}},
		)
		e.start(t)
		synctest.Wait()
		wantStatus(t, e.proxy, StateUnreachable)
		wantLog(t, e.log, "ERROR company mcp: the refresh panicked|cause=string", "WARN company mcp: unreachable|cause=string")
		if defs := e.definitions(t, shopID); len(defs) != 0 {
			t.Errorf("Definitions() = %v, want none", defs)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		wantLog(t, e.log,
			"ERROR company mcp: the refresh panicked|cause=*errors.errorString", "WARN company mcp: unreachable|cause=*errors.errorString")
		time.Sleep(time.Minute)
		synctest.Wait()
		wantStatus(t, e.proxy, StateReachable)
		wantLog(t, e.log, logReachable)
	})
}

// TestRunBudget checks that a company MCP that never answers ends a try after
// 30 seconds (ADR 0023 decision 8).
func TestRunBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		e.server.list = func(ctx context.Context) ([]ServerTool, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		e.start(t)
		time.Sleep(CallTimeout - time.Nanosecond)
		synctest.Wait()
		if got := e.proxy.Status().State; got != StateChecking {
			t.Errorf("Status() before the budget = %v", got)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		wantStatus(t, e.proxy, StateUnreachable)
		wantLog(t, e.log, "WARN company mcp: unreachable|cause=context.deadlineExceededError")
	})
}

// TestRunStops checks that Run returns nil when its context ends, and that a
// try that ends with it changes nothing.
func TestRunStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		asked := 0
		e.server.list = func(ctx context.Context) ([]ServerTool, error) {
			if asked++; asked == 1 {
				return []ServerTool{readFile(checkSchema)}, nil
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		stop := e.start(t)
		synctest.Wait()
		checked := e.proxy.Status()
		wantLog(t, e.log, logReachable)
		time.Sleep(5*time.Minute + time.Second) // into the second try
		stop()
		if got := e.proxy.Status(); got != checked || asked != 2 {
			t.Errorf("Status() = %v after %d tries, want %v after 2", got, asked, checked)
		}
		wantLog(t, e.log)

		e = newEnv(t)
		list, began := script(try{tools: []ServerTool{readFile(checkSchema)}})
		e.server.list = list
		stop = e.start(t)
		time.Sleep(time.Minute) // into the wait
		stop()
		if got := len(began()); got != 1 {
			t.Errorf("%d tries, want 1", got)
		}

		ended, cancel := context.WithCancel(t.Context())
		cancel()
		if err := e.proxy.Run(ended); err != nil || len(began()) != 1 {
			t.Errorf("Run() of an ended context = %v after %d tries, want nil and no new one", err, len(began()))
		}
	})
}

// TestDefinitionsWait covers how long a listing waits for the first try (ADR
// 0023 decision 5).
func TestDefinitionsWait(t *testing.T) {
	ends := func(takes time.Duration) try { return try{tools: []ServerTool{readFile(checkSchema)}, takes: takes} }
	tests := []struct {
		name    string
		project int64
		try     try
		budget  time.Duration // of the listing's context, 0 for none
		want    time.Duration
		tools   int
	}{
		{"until the first try ends", shopID, ends(4 * time.Second), 0, 4 * time.Second, 1},
		{"until the first try fails", shopID, try{err: &UnreachableError{}, takes: 4 * time.Second}, 0, 4 * time.Second, 0},
		{"at most 10 seconds", shopID, ends(20 * time.Second), 0, 10 * time.Second, 0},
		{"until its context ends", shopID, ends(20 * time.Second), 3 * time.Second, 3 * time.Second, 0},
		{"project 0", 0, ends(20 * time.Second), 0, 0, 0},
		{"Unassigned", projects.UnassignedID, ends(20 * time.Second), 0, 0, 0},
		{"project without a repository", emptyID, ends(20 * time.Second), 0, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				e.server.list, _ = script(tt.try)
				e.start(t)
				ctx := t.Context()
				if tt.budget > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tt.budget)
					defer cancel()
				}
				start := time.Now()
				defs, err := e.proxy.Definitions(ctx, tt.project)
				if err != nil || len(defs) != tt.tools {
					t.Errorf("Definitions() = %v, %v, want %d tools", defs, err, tt.tools)
				}
				if got := time.Since(start); got != tt.want {
					t.Errorf("Definitions() took %v, want %v", got, tt.want)
				}
			})
		})
	}
	t.Run("no tools", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			e := newEnv(t)
			e.proxy.tools = nil
			start := time.Now()
			if defs := e.definitions(t, shopID); len(defs) != 0 || time.Since(start) != 0 {
				t.Errorf("Definitions() = %v after %v, want none at once", defs, time.Since(start))
			}
		})
	})
}

// TestConcurrentUse checks that every listing shows one whole list and never
// parts of two. Run it with -race to find a data race as well.
func TestConcurrentUse(t *testing.T) {
	version := func(description string) []ServerTool {
		a, b := readFile(checkSchema), readFile(checkSchema)
		a.Name, a.Description = "a", description
		b.Name, b.Description = "b", description
		return []ServerTool{a, b}
	}
	lists := [][]ServerTool{version("one"), version("two")}
	e := newEnv(t, "a", "b")
	var tries atomic.Int64
	e.server.list = func(context.Context) ([]ServerTool, error) {
		n := tries.Add(1)
		if n%5 == 0 {
			return nil, &UnreachableError{}
		}
		return lists[n%2], nil
	}
	e.proxy.good, e.proxy.bad = 0, 0
	e.start(t)

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				defs, err := e.proxy.Definitions(t.Context(), shopID)
				if err != nil || len(defs) != 2 || defs["a"].Description != defs["b"].Description {
					t.Errorf("Definitions() = %v, %v, want both tools of one list", defs, err)
					return
				}
			}
		})
		wg.Go(func() {
			for range 200 {
				got, err := e.proxy.Call(t.Context(), shopID, "b", json.RawMessage(`{"repo":"acme/shop"}`))
				var ue *UserError
				if err != nil && !errors.As(err, &ue) || err == nil && got.Text != "ok" {
					t.Errorf("Call() = %v, %v", got, err)
					return
				}
				if s := e.proxy.Status(); (s.State == StateChecking) != s.CheckedAt.IsZero() {
					t.Errorf("Status() = %v", s)
					return
				}
			}
		})
	}
	wg.Wait()
}

// TestLogHoldsNothingFromOutside checks that no argument, answer, error text
// or panic value is logged (ADR 0023 decisions 8 and 9).
func TestLogHoldsNothingFromOutside(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tool := readFile(checkSchema)
		tool.Description = "zebra in a description"
		other := readFile(`{"type":"object","properties":{"zebra":{}}}`)
		other.Name = "other"
		e := newEnv(t, "read_file", "other")
		e.server.list, _ = script(
			try{tools: []ServerTool{tool, other}},
			try{err: &ServerError{Message: "zebra in a message"}}, try{panic: "zebra in a panic"},
		)
		e.start(t)
		synctest.Wait()
		for _, call := range []func(context.Context, string, json.RawMessage) (Answer, error){
			answers(textAnswer("zebra in an answer")),
			answers(Answer{IsError: true, Items: textAnswer("zebra in an error").Items}),
			fails(&ServerError{Message: "zebra in a message"}),
			fails(errors.New("zebra in another error")),
		} {
			e.server.call = call
			_, _ = e.ask(t, `,"path":"zebra in an argument"`)
		}
		_, _ = e.ask(t, `,"zebra":1`)
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		log := e.log.String()
		if strings.Contains(log, "zebra") || strings.Count(log, "\n") < 4 {
			t.Errorf("log = %s", log)
		}
	})
}
