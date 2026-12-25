package claudecli_test

import (
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/claudecli"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/investigatortest"
)

// endBound is how soon Investigate returns once its context ended.
const endBound = time.Second

// observed is the adapter as the shared test set watches it: what the model
// got is what the fake CLI wrote down.
type observed struct {
	*claudecli.Adapter
	k *kit
}

// Requests returns what each child was given.
func (o observed) Requests() []investigations.Request {
	var out []investigations.Request
	for _, s := range o.k.seen("start") {
		out = append(out, investigations.Request{
			Model: s.flag("--model"), System: s.flag("--system-prompt"), Prompt: s.Prompt,
		})
	}
	return out
}

// Received returns the tool answers of each turn.
func (o observed) Received() [][]string {
	var out [][]string
	for _, s := range o.k.seen("turn") {
		out = append(out, s.Received)
	}
	return out
}

// Offered returns the tools the endpoint listed that the CLI may use.
func (o observed) Offered() []string {
	listed, started := o.k.seen("listed"), o.k.seen("start")
	if len(listed) == 0 || len(started) == 0 {
		return nil
	}
	allowed := strings.Split(started[len(started)-1].flag("--allowed-tools"), ",")
	var out []string
	for _, name := range listed[len(listed)-1].Tools {
		if slices.Contains(allowed, "mcp__ops__"+name) {
			out = append(out, name)
		}
	}
	return out
}

// StopsAtRefusal returns false: the CLI may spend one answer past a refusal.
func (o observed) StopsAtRefusal() bool { return false }

// play returns the steps of a script of the shared test set.
func play(s investigatortest.Script) []step {
	steps := []step{{Do: doInit}}
	for i, turn := range s.Turns {
		if i+1 == s.FailAt {
			steps = append(steps, step{Do: doAsk})
			if errors.Is(s.Fail, investigations.ErrPermanent) {
				return append(steps, step{Do: doRaw, S: `{"type":"assistant","message":{"id":"msg_error","model":"<synthetic>",` +
					`"content":[{"type":"text","text":"` + s.Fail.Error() + `"}]},"parent_tool_use_id":null,"error":"authentication_failed"}`},
					step{Do: doExit, N: 1})
			}
			fail := "failed"
			if s.Fail != nil {
				fail = s.Fail.Error()
			}
			return append(steps, step{Do: doStderr, S: fail, N: 1}, step{Do: doExit, N: 1})
		}
		steps = append(steps, step{Do: doAnswer, Turn: &turn})
	}
	return append(steps, step{Do: doResult})
}

func TestConformance(t *testing.T) {
	investigatortest.RunConformance(t, func(t *testing.T, h investigatortest.Harness, s investigatortest.Script) investigations.Investigator {
		k := newKitOn(t, h, nil, play(s)...)
		t.Cleanup(func() {
			for _, start := range k.seen("start") {
				secret := start.env("OPS_COPILOT_RUN_TOKEN")
				if secret == "" {
					t.Error("the CLI got no run token")
				}
				for _, line := range k.log.lines() {
					if strings.Contains(line, secret) || strings.Contains(line, start.Prompt) {
						t.Errorf("a log line holds the token or the prompt: %s", line)
					}
				}
			}
			k.wantFiles(kept...)
		})
		return observed{Adapter: k.adapter, k: k}
	})
}

func TestNew(t *testing.T) {
	if _, err := claudecli.New(claudecli.Options{Logger: newKit(t, nil).logger()}); err == nil {
		t.Error("New without an endpoint gave no error")
	}
	if _, err := claudecli.New(claudecli.Options{Endpoint: "http://127.0.0.1:1/mcp"}); err == nil {
		t.Error("New without a logger gave no error")
	}
}

func TestImportsNoSDK(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") && !strings.HasPrefix(path, "github.com/daniel-vuky/ops-copilot/") {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
	if checked < 5 {
		t.Errorf("%d files checked, want every file of the package", checked)
	}
}

func TestVersionMatchesTheImage(t *testing.T) {
	raw, err := os.ReadFile("../../../../build/image/claude-cli/package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		t.Fatal(err)
	}
	if got := pkg.Dependencies["@anthropic-ai/claude-code"]; got != claudecli.Version {
		t.Errorf("the image pins %q, the adapter %q", got, claudecli.Version)
	}
}

// wantCheckError checks that err holds a *CheckError with reason.
func wantCheckError(t *testing.T, err error, reason investigations.CheckReason) {
	t.Helper()
	ce, ok := errors.AsType[*investigations.CheckError](err)
	if !ok || ce.Reason != reason {
		t.Errorf("error = %v, want a CheckError with %s", err, reason)
	}
}

// wantPlain checks that err is an error that a retry can help.
func wantPlain(t *testing.T, err error) {
	t.Helper()
	if err == nil || errors.Is(err, investigations.ErrPermanent) {
		t.Errorf("error = %v, want one that a retry can help", err)
	}
}

func TestLockBrokenStopsTheRun(t *testing.T) {
	// The CLI is killed while it writes the padding, so before its call.
	k := newKit(t, nil, step{Do: doInit, S: "Bash"}, step{Do: doPad, N: padding}, step{Do: doMark}, echo("never"), step{Do: doHang})
	o := k.investigate(t.Context(), "prompt")

	wantCheckError(t, o.err, investigations.CheckLockBroken)
	if n := len(k.seen("mark")); n != 0 {
		t.Error("the CLI went on after its init")
	}
	if calls := k.toolCalls(); len(calls) != 0 {
		t.Errorf("tools were called: %+v", calls)
	}
	lines := k.log.lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], "kind=tool") {
		t.Errorf("log = %q, want one warning with the kind", lines)
	}
	if strings.Contains(strings.Join(lines, "")+o.err.Error(), "Bash") {
		t.Errorf("the log or the error names the tool: %q, %v", lines, o.err)
	}
	k.wantDead(k.seen("start")[0].PID)
	k.wantFiles(kept...)
}

func TestLockBrokenAfterTheResult(t *testing.T) {
	k := newKit(t, nil, step{Do: doInit}, text("Report."), step{Do: doResult}, step{Do: doRaw, S: `{"type":"system","subtype":"init","tools":["Bash"],"mcp_servers":[],"claude_code_version":"` +
		claudecli.Version + `"}`}, step{Do: doHang})
	o := k.investigate(t.Context(), "prompt")
	wantCheckError(t, o.err, investigations.CheckLockBroken)
	if o.text != "Report." {
		t.Errorf("text = %q, want the text so far", o.text)
	}
}

func TestGrandchildHoldsThePipe(t *testing.T) {
	for _, tt := range []struct {
		name     string
		ownGroup int
	}{{"in the CLI's group", 0}, {"in a group of its own", 1}} {
		t.Run(tt.name, func(t *testing.T) {
			k := newKit(t, nil, step{Do: doInit}, step{Do: doChild, N: tt.ownGroup}, step{Do: doHang})
			cause := errors.New("test cancellation")
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			done := k.start(ctx, "prompt")
			child := k.waitSeen("child", 1)[0].PID
			t.Cleanup(func() { killLeft(k, child, tt.ownGroup == 1) })

			cancelled := time.Now()
			cancel(cause)
			o := k.wait(done)
			if took := time.Since(cancelled); took > endBound {
				t.Errorf("Investigate returned %v after the cancel, want at most %v", took, endBound)
			}
			if !errors.Is(o.err, cause) {
				t.Errorf("error = %v, want one wrapping the cause", o.err)
			}
			k.wantDead(k.seen("start")[0].PID)
			if tt.ownGroup == 0 {
				k.wantDead(child)
			} else if !alive(child) {
				t.Error("the grandchild died, so nothing held the pipe")
			}
			wantNoGoroutine(k)
		})
	}

	t.Run("after a CLI that exits by itself", func(t *testing.T) {
		k := newKit(t, nil, step{Do: doInit}, step{Do: doChild}, text("Report."), step{Do: doResult})
		if o := k.investigate(t.Context(), "prompt"); o.err != nil || o.text != "Report." {
			t.Errorf("Investigate = %q, %v; want the report and nil", o.text, o.err)
		}
		child := k.seen("child")[0].PID
		t.Cleanup(func() { killLeft(k, child, false) })
		k.wantDead(child)
		wantNoGoroutine(k)
	})
}

// killLeft kills pid, a process that the adapter is to leave alive or that a
// failed test may have left, and waits for its end.
func killLeft(k *kit, pid int, expected bool) {
	if !expected && !k.t.Failed() {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
	k.wantDead(pid)
}

// wantNoGoroutine checks that no goroutine of a run is left: neither one of
// the adapter nor one of os/exec.
func wantNoGoroutine(k *kit) {
	k.t.Helper()
	k.eventually("end of the goroutines of the run", func() bool {
		buf := make([]byte, 1<<20)
		stacks := string(buf[:runtime.Stack(buf, true)])
		return !strings.Contains(stacks, "os/exec.(*Cmd)") && !strings.Contains(stacks, "claudecli.supervise")
	})
}

func TestLingeringCLI(t *testing.T) {
	k := newKit(t, nil, step{Do: doInit}, text("Report."), step{Do: doResult}, step{Do: doHang})
	req := k.request(t.Context(), "prompt")
	record := req.Turn
	var final time.Time
	req.Turn = func(ctx context.Context, r investigations.TurnReport) error {
		final = time.Now()
		return record(ctx, r)
	}
	out, err := k.adapter.Investigate(t.Context(), req)
	if took := time.Since(final); took > 3*time.Second {
		t.Errorf("Investigate returned %v after the final answer, want at most 3 s", took)
	}
	if err != nil || out.Text != "Report." {
		t.Errorf("Investigate = %q, %v; want the report and nil", out.Text, err)
	}
	if turns := k.reported(); len(turns) != 1 || !turns[0].Final {
		t.Errorf("turns = %+v, want one that is final", turns)
	}
	k.wantDead(k.seen("start")[0].PID)
	k.wantFiles(kept...)
}

// TestCancelAfterTheResult: the outcome stays the one of the result, and the
// end of the context cuts the wait for the CLI short.
func TestCancelAfterTheResult(t *testing.T) {
	k := newKit(t, nil, step{Do: doInit}, text("Report."), step{Do: doResult}, step{Do: doPad, N: padding}, step{Do: doMark}, step{Do: doHang})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := k.start(ctx, "prompt")
	k.waitSeen("mark", 1)
	cancelled := time.Now()
	cancel()
	if o := k.wait(done); o.err != nil || o.text != "Report." {
		t.Errorf("Investigate = %q, %v; want the report and nil", o.text, o.err)
	}
	if took := time.Since(cancelled); took > endBound {
		t.Errorf("Investigate returned %v after the cancel, want at most %v", took, endBound)
	}
}

func TestLongLine(t *testing.T) {
	const longest = 8 << 20
	t.Run("8 MiB", func(t *testing.T) {
		k := newKit(t, nil, step{Do: doInit}, step{Do: doPad, N: longest}, text("Report."), step{Do: doResult})
		if o := k.investigate(t.Context(), "prompt"); o.err != nil || o.text != "Report." {
			t.Errorf("Investigate = %q, %v; want the report and nil", o.text, o.err)
		}
	})
	t.Run("one byte more", func(t *testing.T) {
		k := newKit(t, nil, step{Do: doInit}, step{Do: doPad, N: longest + 1}, step{Do: doPad, N: padding}, step{Do: doMark}, step{Do: doHang})
		o := k.investigate(t.Context(), "prompt")
		wantPlain(t, o.err)
		if len(k.seen("mark")) != 0 {
			t.Error("the CLI went on after the long line")
		}
		k.wantDead(k.seen("start")[0].PID)
	})
}

// TestEndIsCalledOnce: an answer that is complete, and not yet known as final
// or not, keeps its usage when the run fails (ADR 0029, Consequences).
func TestEndIsCalledOnce(t *testing.T) {
	waiting := []step{{Do: doInit}, text("So far."), {Do: doPad, N: padding}, {Do: doMark}}
	want := investigations.TurnReport{Usage: text("").Turn.Usage, Text: "So far."}
	check := func(t *testing.T, k *kit, o outcome) {
		t.Helper()
		if turns := k.reported(); len(turns) != 1 || turns[0] != want {
			t.Errorf("turns = %+v, want only %+v", turns, want)
		}
		if o.text != "So far." {
			t.Errorf("text = %q, want the text so far", o.text)
		}
	}
	for name, cause := range map[string]error{
		"cancelled": errors.New("test cancellation"), "out of time": investigations.ErrTimeBudget,
	} {
		t.Run(name, func(t *testing.T) {
			k := newKit(t, nil, append(waiting, step{Do: doHang})...)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			done := k.start(ctx, "prompt")
			k.waitSeen("mark", 1)
			cancel(cause)
			o := k.wait(done)
			check(t, k, o)
			if !errors.Is(o.err, cause) {
				t.Errorf("error = %v, want one wrapping the cause", o.err)
			}
		})
	}
	t.Run("the CLI is lost", func(t *testing.T) {
		k := newKit(t, nil, append(waiting, step{Do: doExit, N: 3})...)
		o := k.investigate(t.Context(), "prompt")
		check(t, k, o)
		wantPlain(t, o.err)
		if !strings.Contains(o.err.Error(), "exit status 3") {
			t.Errorf("error = %v, want the exit status", o.err)
		}
	})
	t.Run("refused", func(t *testing.T) {
		k := newKit(t, nil, append(waiting, step{Do: doExit, N: 3})...)
		refusal := &investigations.BudgetError{Reason: investigations.ReasonBudgetTurns}
		req := k.request(t.Context(), "prompt")
		req.Turn = func(context.Context, investigations.TurnReport) error { return refusal }
		if _, err := k.adapter.Investigate(t.Context(), req); !errors.Is(err, refusal) {
			t.Errorf("error = %v, want one wrapping the refusal", err)
		}
	})
}

func TestStderrIsDrained(t *testing.T) {
	const marker = "stderr-marker\n"
	noise := step{Do: doStderr, S: marker, N: 10 << 20 / len(marker)}
	for _, tt := range []struct {
		name string
		code int
	}{{"success", 0}, {"failure", 4}} {
		t.Run(tt.name, func(t *testing.T) {
			k := newKit(t, nil, step{Do: doInit}, noise, text("Report."), step{Do: doExit, N: tt.code})
			if tt.code == 0 {
				k.script(step{Do: doInit}, noise, text("Report."), step{Do: doResult})
			}
			o := k.investigate(t.Context(), "prompt")
			if (o.err != nil) != (tt.code != 0) {
				t.Errorf("error = %v with exit status %d", o.err, tt.code)
			}
			if o.err != nil && strings.Contains(o.err.Error(), "marker") {
				t.Errorf("the error holds stderr: %v", o.err)
			}
			if lines := k.log.lines(); len(lines) != 0 {
				t.Errorf("log = %q, want nothing", lines)
			}
		})
	}
}

// TestEndedContextStartsNothing: no child for a context that has ended, even
// when the run itself is still open and gives its token.
func TestEndedContextStartsNothing(t *testing.T) {
	k := newKit(t, nil, step{Do: doInit})
	// A CLI that was started may be killed before it writes anything down.
	// But the end of every start, a failed one too, sweeps this file away.
	k.plant("backups/one")
	cause := errors.New("test cancellation")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(cause)
	if _, err := k.adapter.Investigate(ctx, k.request(t.Context(), "prompt")); !errors.Is(err, cause) {
		t.Errorf("error = %v, want one wrapping the cause", err)
	}
	k.wantFiles(append(slices.Clone(kept), "backups")...)
}

// TestTurnPanics: a panic of Turn reaches the caller of Investigate, whose
// scheduler recovers it, and does not end the server.
func TestTurnPanics(t *testing.T) {
	for _, tt := range []struct {
		name string
		last step
	}{{"while the CLI runs", step{Do: doResult}}, {"at the end", step{Do: doExit, N: 1}}} {
		t.Run(tt.name, func(t *testing.T) {
			k := newKit(t, nil, step{Do: doInit}, text("Report."), tt.last)
			req := k.request(t.Context(), "prompt")
			req.Turn = func(context.Context, investigations.TurnReport) error { panic("test panic") }
			defer func() {
				if v := recover(); v != "test panic" {
					t.Errorf("Investigate panicked with %v, want the panic of Turn", v)
				}
				k.wantDead(k.seen("start")[0].PID)
				k.wantFiles(kept...)
			}()
			_, _ = k.adapter.Investigate(t.Context(), req)
		})
	}
}

// TestTurnBlocks: the kill does not wait for a Turn that still writes, but
// Investigate does, so nothing of the run goes on after it.
func TestTurnBlocks(t *testing.T) {
	k := newKit(t, nil, step{Do: doInit}, echo("never"), step{Do: doHang})
	entered, release := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := k.request(ctx, "prompt")
	req.Turn = func(context.Context, investigations.TurnReport) error {
		close(entered)
		<-release
		return nil
	}
	done := make(chan outcome, 1)
	go func() {
		out, err := k.adapter.Investigate(ctx, req)
		done <- outcome{text: out.Text, err: err}
	}()
	<-entered
	cancel()
	k.wantDead(k.seen("start")[0].PID)
	select {
	case o := <-done:
		t.Errorf("Investigate returned while Turn still ran: %+v", o)
		done <- o
	case <-time.After(200 * time.Millisecond): // time for a wrong return to show
	}
	close(release)
	if o := k.wait(done); !errors.Is(o.err, context.Canceled) || o.text != "Looking." {
		t.Errorf("Investigate = %q, %v; want the text so far and the cause", o.text, o.err)
	}
}
