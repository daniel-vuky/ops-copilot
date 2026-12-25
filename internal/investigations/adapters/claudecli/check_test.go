package claudecli_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/claudecli"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// check calls Check as the run service does: with a run of id 0 that has no
// recorder, and no Turn.
func (k *kit) check(ctx context.Context) error {
	k.t.Helper()
	run := k.harness.Runs.Open(ctx, investigator.RunInfo{}, nil)
	defer run.Close()
	return k.adapter.Check(ctx, investigations.Request{
		Run: run, Tools: k.harness.Tools, Model: "claude-test-1", System: "System text.", Prompt: "check prompt",
	})
}

func TestCheck(t *testing.T) {
	good := []step{{Do: doInit}, {Do: doPad, N: padding}, {Do: doMark}, echo("never"), {Do: doHang}}
	programs := badPrograms(t)
	program := func(name string) func(*claudecli.Options) {
		return func(o *claudecli.Options) { o.Program = programs[name] }
	}
	tests := []struct {
		name   string
		change func(*claudecli.Options)
		steps  []step
		// reason is the one of the CheckError, "" for none; plain says that
		// the error is one a retry can help.
		reason  investigations.CheckReason
		plain   bool
		started bool
	}{
		{name: "good", steps: good, started: true},
		{name: "root user", steps: good, reason: investigations.CheckRunsAsRoot,
			change: func(o *claudecli.Options) { o.Euid = func() int { return 0 } }},
		{name: "writable root", steps: good, reason: investigations.CheckRootWritable,
			change: func(o *claudecli.Options) { o.RootReadOnly = func() (bool, error) { return false, nil } }},
		{name: "unreadable root", steps: good, reason: investigations.CheckRootWritable,
			change: func(o *claudecli.Options) {
				o.RootReadOnly = func() (bool, error) { return true, errors.New("made up") }
			}},
		// The root of the toolchain container is writable.
		{name: "the real root", steps: good, reason: investigations.CheckRootWritable,
			change: func(o *claudecli.Options) { o.RootReadOnly = nil }},
		{name: "broken lock", steps: []step{{Do: doInit, S: "Bash"}, {Do: doPad, N: padding}, {Do: doMark}, {Do: doHang}},
			reason: investigations.CheckLockBroken, started: true},
		{name: "missing program", change: program("a missing program"), reason: investigations.CheckNotStarted},
		{name: "not executable", change: program("a program that is not executable"), reason: investigations.CheckNotStarted},
		{name: "no init", steps: []step{{Do: doExit, N: 1}}, plain: true, started: true},
		{name: "ops not connected", steps: []step{
			{Do: doRaw, S: `{"type":"system","subtype":"init","tools":[],"mcp_servers":[{"name":"ops","status":"failed"}],"claude_code_version":"` + claudecli.Version + `"}`},
			{Do: doHang},
		}, plain: true, started: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := newKit(t, tt.change, tt.steps...)
			k.plant("backups/one")
			err := k.check(t.Context())

			switch {
			case tt.reason != "":
				wantCheckError(t, err, tt.reason)
			case tt.plain:
				wantPlain(t, err)
			case err != nil:
				t.Errorf("Check = %v, want nil", err)
			}
			if err != nil && strings.Contains(err.Error(), "/") {
				t.Errorf("the error holds a path: %v", err)
			}
			if len(k.seen("mark")) != 0 {
				t.Error("the CLI went on after its init")
			}
			started := k.seen("start")
			if (len(started) == 1) != tt.started {
				t.Errorf("%d CLIs were started", len(started))
			}
			for _, s := range started {
				k.wantDead(s.PID)
				config := s.env("CLAUDE_CONFIG_DIR")
				if filepath.Dir(config) != filepath.Dir(s.Dir) || config == s.Dir || config == s.env("TMPDIR") {
					t.Errorf("CLAUDE_CONFIG_DIR = %q, want one of its own beside %q", config, s.Dir)
				}
				if len(s.ConfigFiles) != 0 {
					t.Errorf("CLAUDE_CONFIG_DIR holds %q, want nothing", s.ConfigFiles)
				}
			}
			// The sweep comes first, so also before a check that fails.
			k.wantFiles(kept...)
		})
	}
}

// TestCheckSweepsFirst: what is left of a server that died is gone before the
// CLI starts.
func TestCheckSweepsFirst(t *testing.T) {
	k := newKit(t, nil, step{Do: doWait}, step{Do: doInit})
	k.plant("run-0011223344556677/tmp/left")
	done := make(chan error, 1)
	go func() { done <- k.check(t.Context()) }()
	start := k.waitSeen("start", 1)[0]
	k.wantFiles(append(append([]string{}, kept...), filepath.Base(filepath.Dir(start.Dir)))...)
	k.release("check prompt")
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestCheckEndsWithItsContext(t *testing.T) {
	k := newKit(t, nil, step{Do: doMark}, step{Do: doHang})
	cause := errors.New("test cancellation")
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	done := make(chan error, 1)
	go func() { done <- k.check(ctx) }()
	k.waitSeen("mark", 1)
	cancelled := time.Now()
	cancel(cause)
	if err := <-done; !errors.Is(err, cause) || errors.Is(err, investigations.ErrPermanent) {
		t.Errorf("Check = %v, want an error wrapping the cause only", err)
	}
	if took := time.Since(cancelled); took > endBound {
		t.Errorf("Check returned %v after the cancel, want at most %v", took, endBound)
	}
}
