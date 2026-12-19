package investigator_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

func TestRunClose(t *testing.T) {
	t.Parallel()

	ended := investigator.Answer{Outcome: "ended", Text: textEnded}

	// Each way to end a run ends its calls in flight and waiting, and only
	// its own.
	ways := []struct {
		name string
		end  func(run *investigator.Run, cancelParent context.CancelFunc)
	}{
		{"close", func(run *investigator.Run, _ context.CancelFunc) { run.Close(); run.Close() }},
		{"parent context", func(_ *investigator.Run, cancel context.CancelFunc) { cancel() }},
	}
	for _, way := range ways {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t, investigator.Options{MaxInFlight: 1}, lookup(untilDone))
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				steps := 0
				run := e.runs.Open(parent, investigator.RunInfo{ID: 2}, func(investigator.Step) { steps++ })
				token, err := run.IssueToken()
				if err != nil {
					t.Fatalf("IssueToken: %v", err)
				}

				start := time.Now()
				var wg sync.WaitGroup
				for range 3 { // one runs, two wait for the slot
					wg.Go(func() { equalAnswer(t, e.tools.Call(e.ctx, run, "lookup", nil), ended) })
				}
				time.Sleep(time.Second)
				way.end(run, cancel)
				if _, ok := e.runs.Lookup(token); ok { // at once, with no wait
					t.Error("the token still opens the ended run")
				}
				equalAnswer(t, e.tools.Call(e.ctx, run, "lookup", nil), ended)
				wg.Wait()
				if d := time.Since(start); d != time.Second {
					t.Errorf("the calls ended after %v, want 1s", d)
				}
				run.Close()
				if steps != 0 {
					t.Errorf("%d steps recorded, want none", steps)
				}
				// The other run is open, and has the slot again.
				equalAnswer(t, e.call(""), investigator.Answer{Outcome: "busy", Text: textBusy})
			})
		})
	}

	t.Run("opened with an ended context", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, investigator.Options{}, lookup(untilDone))
		run := e.runs.Open(canceled(t), investigator.RunInfo{ID: 3}, nil)
		equalAnswer(t, e.tools.Call(e.ctx, run, "lookup", nil), ended)
		if _, err := run.IssueToken(); err == nil {
			t.Error("IssueToken gave a token to an ended run")
		}
	})

	t.Run("nothing recorded after close", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, investigator.Options{MaxInFlight: 50}, lookup(answering(investigator.TextResult("ran"))))
		var closed atomic.Bool
		recorded := 0 // not atomic: the run's lock serialises the recorder
		busy := make(chan struct{})
		run := e.runs.Open(t.Context(), investigator.RunInfo{ID: 4}, func(investigator.Step) {
			if closed.Load() {
				t.Error("a step was recorded after Close returned")
			}
			if recorded++; recorded == 200 {
				close(busy)
			}
		})
		var answered atomic.Int64
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() {
				for {
					a := e.tools.Call(e.ctx, run, "lookup", nil)
					if a == ended {
						return
					}
					if a.Outcome != "ok" {
						t.Errorf("outcome = %q, want ok or ended", a.Outcome)
						return
					}
					answered.Add(1)
				}
			})
		}
		<-busy
		run.Close()
		closed.Store(true)
		final := recorded
		wg.Wait()
		if recorded != final || int64(final) != answered.Load() {
			t.Errorf("%d steps at Close, %d at the end, %d answers; want them equal", final, recorded, answered.Load())
		}
	})

	t.Run("close cancels first, then waits for the recorder", func(t *testing.T) {
		t.Parallel()

		recording, release := make(chan struct{}), make(chan struct{})
		quick := lookup(answering(investigator.TextResult("ran")))
		quick.Name = "quick"
		e := newEnv(t, investigator.Options{}, quick, lookup(untilDone))
		run := e.runs.Open(t.Context(), investigator.RunInfo{ID: 6}, func(investigator.Step) {
			close(recording)
			<-release
		})
		var wg sync.WaitGroup
		wg.Go(func() {
			equalAnswer(t, e.tools.Call(e.ctx, run, "quick", nil), investigator.Answer{Outcome: "ok", Text: "ran"})
		})
		<-recording
		inFlight := make(chan struct{})
		token, err := run.IssueToken() // not held up by the recorder
		if err != nil {
			t.Fatalf("IssueToken: %v", err)
		}
		wg.Go(func() {
			close(inFlight)
			equalAnswer(t, e.tools.Call(e.ctx, run, "lookup", nil), ended)
		})
		<-inFlight
		done := make(chan struct{})
		go func() {
			run.Close()
			close(done)
		}()
		// The run has ended although its recorder still runs.
		open := true
		for deadline := time.Now().Add(5 * time.Second); open && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			_, open = e.runs.Lookup(token)
		}
		if open {
			t.Error("Close did not end the run before it waited for the recorder")
		}
		select {
		case <-done:
			t.Error("Close returned while a step was being recorded")
		case <-time.After(20 * time.Millisecond):
		}
		close(release)
		<-done
		wg.Wait()
	})
}

// canceled returns a context that has ended.
func canceled(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

func TestTokens(t *testing.T) {
	t.Parallel()

	issue := func(t *testing.T, run *investigator.Run) string {
		t.Helper()
		token, err := run.IssueToken()
		if err != nil {
			t.Fatalf("IssueToken: %v", err)
		}
		return token
	}

	t.Run("lookup", func(t *testing.T) {
		t.Parallel()

		runs := investigator.NewRuns()
		a := runs.Open(t.Context(), investigator.RunInfo{ID: 1, ProjectID: 2}, nil)
		b := runs.Open(t.Context(), investigator.RunInfo{ID: 1, ProjectID: 2}, nil)
		tokenA, tokenB := issue(t, a), issue(t, b)
		if len(tokenA) != 43 || len(tokenB) != 43 || tokenA == tokenB {
			t.Errorf("tokens of %d and %d characters, equal %v; want 43, 43 and different", len(tokenA), len(tokenB), tokenA == tokenB)
		}
		for token, want := range map[string]*investigator.Run{tokenA: a, tokenB: b} {
			if got, ok := runs.Lookup(token); !ok || got != want {
				t.Errorf("Lookup = %v, %v, want the token's run", got, ok)
			}
		}
		if got, want := a.Info(), (investigator.RunInfo{ID: 1, ProjectID: 2}); got != want {
			t.Errorf("Info = %+v, want %+v", got, want)
		}
		unknown := map[string]string{
			"empty":         "",
			"unknown":       strings.Repeat("A", 43),
			"api key":       "oc_" + tokenA,
			"one too short": tokenA[:42],
			"one too long":  tokenA + "A",
			"with a space":  " " + tokenA,
		}
		for name, token := range unknown {
			if run, ok := runs.Lookup(token); ok || run != nil {
				t.Errorf("%s: Lookup = %v, %v, want nothing", name, run, ok)
			}
		}
		a.Close()
		if run, ok := runs.Lookup(tokenA); ok || run != nil {
			t.Errorf("closed: Lookup = %v, %v, want nothing", run, ok)
		}
		if _, ok := runs.Lookup(tokenB); !ok {
			t.Error("closing one run removed the token of another")
		}
	})

	t.Run("issued once", func(t *testing.T) {
		t.Parallel()

		runs := investigator.NewRuns()
		run := runs.Open(t.Context(), investigator.RunInfo{ID: 1}, nil)
		token := issue(t, run)
		if again, err := run.IssueToken(); err == nil || again != "" {
			t.Errorf("a second IssueToken gave %d characters and %v, want an error", len(again), err)
		}
		if _, ok := runs.Lookup(token); !ok {
			t.Error("the refused second call removed the first token")
		}
		closed := runs.Open(t.Context(), investigator.RunInfo{ID: 2}, nil)
		closed.Close()
		if late, err := closed.IssueToken(); err == nil || late != "" {
			t.Errorf("IssueToken after Close gave %d characters and %v, want an error", len(late), err)
		}
	})

	t.Run("run zero without a recorder", func(t *testing.T) {
		t.Parallel()

		e := newEnv(t, investigator.Options{}, lookup(answering(investigator.TextResult("ran"))))
		run := e.runs.Open(t.Context(), investigator.RunInfo{}, nil)
		found, ok := e.runs.Lookup(issue(t, run))
		if !ok {
			t.Fatal("Lookup did not find the run")
		}
		equalAnswer(t, e.tools.Call(e.ctx, found, "lookup", nil), investigator.Answer{Outcome: "ok", Text: "ran"})
	})

	t.Run("never shown", func(t *testing.T) {
		t.Parallel()

		runs := investigator.NewRuns()
		run := runs.Open(t.Context(), investigator.RunInfo{ID: 12, ProjectID: 3}, nil)
		token := issue(t, run)
		holder := struct {
			Run  *investigator.Run
			Runs *investigator.Runs
		}{run, runs}
		var out bytes.Buffer
		for _, v := range []any{run, runs, holder} {
			for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
				fmt.Fprintf(&out, format+"\n", v)
			}
			slog.New(slog.NewTextHandler(&out, nil)).Info("text", "value", v)
			slog.New(slog.NewJSONHandler(&out, nil)).Info("json", "value", v)
		}
		if strings.Contains(out.String(), token) {
			t.Errorf("the token is shown: %s", out.String())
		}
		if got := fmt.Sprintf("%v %+v %#v", run, run, run); got != "investigator.Run(12) investigator.Run(12) investigator.Run(12)" {
			t.Errorf("a run is shown as %q", got)
		}
		if got := fmt.Sprintf("%v %+v %#v", runs, runs, runs); got != "investigator.Runs investigator.Runs investigator.Runs" {
			t.Errorf("runs are shown as %q", got)
		}
	})
}

func TestCloseAll(t *testing.T) {
	t.Parallel()

	ended := investigator.Answer{Outcome: "ended", Text: textEnded}

	t.Run("ends every run and opens no more", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			e := newEnv(t, investigator.Options{}, lookup(untilDone))
			second := e.runs.Open(t.Context(), investigator.RunInfo{ID: 2}, nil)
			token, err := second.IssueToken()
			if err != nil {
				t.Fatalf("IssueToken: %v", err)
			}
			var wg sync.WaitGroup
			for _, run := range []*investigator.Run{e.run, second} {
				wg.Go(func() { equalAnswer(t, e.tools.Call(e.ctx, run, "lookup", nil), ended) })
			}
			time.Sleep(time.Second)
			e.runs.CloseAll()
			e.runs.CloseAll()
			wg.Wait()
			if _, ok := e.runs.Lookup(token); ok {
				t.Error("a token still opens its run")
			}

			recorded := false
			late := e.runs.Open(t.Context(), investigator.RunInfo{ID: 3}, func(investigator.Step) { recorded = true })
			equalAnswer(t, e.tools.Call(e.ctx, late, "lookup", json.RawMessage(`{}`)), ended)
			if _, err := late.IssueToken(); err == nil {
				t.Error("a run opened after CloseAll got a token")
			}
			late.Close()
			if recorded || len(e.steps) != 0 {
				t.Errorf("steps recorded after CloseAll: %v, %d", recorded, len(e.steps))
			}
		})
	})

	t.Run("while runs open and close", func(t *testing.T) {
		t.Parallel()

		runs := investigator.NewRuns()
		var opened atomic.Int64
		busy := make(chan struct{})
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				for {
					ctx, cancel := context.WithCancel(t.Context())
					run := runs.Open(ctx, investigator.RunInfo{}, nil)
					token, err := run.IssueToken()
					if n := opened.Add(1); n == 200 {
						close(busy)
					}
					if n := opened.Load(); n%2 == 0 {
						run.Close()
					}
					cancel()
					if err != nil { // CloseAll ran
						return
					}
					if _, ok := runs.Lookup(token); ok {
						t.Error("a token outlived its run")
					}
				}
			})
		}
		<-busy
		runs.CloseAll()
		wg.Wait()
	})
}

// isDone reports whether done is closed, waiting for it only inside a
// synctest bubble until every goroutine there is blocked.
func isDone(done <-chan struct{}) bool {
	synctest.Wait()
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func TestRunDoneClosesOnClose(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		run := investigator.NewRuns().Open(t.Context(), investigator.RunInfo{ID: 1}, nil)
		done := run.Done()
		if isDone(done) {
			t.Fatal("Done is closed before Close")
		}
		run.Close()
		if !isDone(done) {
			t.Error("Done is not closed after Close")
		}
		if run.Done() != done {
			t.Error("Done returned another channel after Close")
		}
	})
}

func TestRunDoneClosesOnCloseAll(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		runs := investigator.NewRuns()
		first := runs.Open(t.Context(), investigator.RunInfo{ID: 1}, nil)
		second := runs.Open(t.Context(), investigator.RunInfo{ID: 2}, nil)
		if _, err := second.IssueToken(); err != nil {
			t.Fatalf("IssueToken: %v", err)
		}
		runs.CloseAll()
		for _, run := range []*investigator.Run{first, second} {
			if !isDone(run.Done()) {
				t.Errorf("Done of %v is not closed after CloseAll", run)
			}
		}
	})
}

func TestRunDoneClosesWithContext(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		run := investigator.NewRuns().Open(parent, investigator.RunInfo{ID: 1}, nil)
		if isDone(run.Done()) {
			t.Fatal("Done is closed while the context is live")
		}
		cancel()
		if !isDone(run.Done()) {
			t.Error("Done is not closed after the context ended")
		}
	})

	t.Run("opened with an ended context", func(t *testing.T) {
		t.Parallel()

		run := investigator.NewRuns().Open(canceled(t), investigator.RunInfo{ID: 2}, nil)
		select {
		case <-run.Done():
		default:
			t.Error("Done of a run opened with an ended context is not closed")
		}
	})
}

func TestRunDoneOpenAfterCloseAll(t *testing.T) {
	t.Parallel()

	runs := investigator.NewRuns()
	runs.CloseAll()
	run := runs.Open(t.Context(), investigator.RunInfo{ID: 1}, nil)
	// The run has ended already when Open returns, with no wait.
	select {
	case <-run.Done():
	default:
		t.Error("Done of a run opened after CloseAll is not closed")
	}
}

func TestRunDoneNotClosedWhileOpen(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		runs := investigator.NewRuns()
		run := runs.Open(t.Context(), investigator.RunInfo{ID: 1}, nil)
		token, err := run.IssueToken()
		if err != nil {
			t.Fatalf("IssueToken: %v", err)
		}
		// Another run ending, an hour passing and a lookup leave it open.
		other := runs.Open(t.Context(), investigator.RunInfo{ID: 2}, nil)
		other.Close()
		time.Sleep(time.Hour)
		if _, ok := runs.Lookup(token); !ok {
			t.Fatal("Lookup did not find the open run")
		}
		if isDone(run.Done()) {
			t.Error("Done is closed while the run is open")
		}
		run.Close()
	})
}
