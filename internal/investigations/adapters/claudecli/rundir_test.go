package claudecli_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/claudecli"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// runName is the name of a run's directory.
var runName = regexp.MustCompile(`^run-[0-9a-f]{16}$`)

// investigatorCall is the work of a tool that no test calls.
func investigatorCall(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
	return investigator.TextResult(""), nil
}

// litter are the steps of a CLI that leaves files everywhere it can write.
var litter = []step{
	{Do: doInit},
	{Do: doFile, S: "backups/one"},
	{Do: doFile, S: "sessions/two/three"},
	{Do: doFile, S: ".hidden"},
	{Do: doFile, S: "run-00/left"},
}

func TestRunDirectory(t *testing.T) {
	check := func(t *testing.T, k *kit) {
		t.Helper()
		start := k.seen("start")[0]
		run := filepath.Dir(start.Dir)
		if filepath.Dir(run) != k.credentials || !runName.MatchString(filepath.Base(run)) {
			t.Errorf("the working directory is %q, want one inside run-<16 hex> of %q", start.Dir, k.credentials)
		}
		if tmp := start.env("TMPDIR"); filepath.Dir(tmp) != run {
			t.Errorf("TMPDIR = %q, want one inside %q", tmp, run)
		}
		if want := os.ModeDir | 0o700; start.DirMode != want || start.TempMode != want {
			t.Errorf("modes = %v and %v, want %v", start.DirMode, start.TempMode, want)
		}
		if len(start.DirFiles) != 0 {
			t.Errorf("the working directory holds %q, want nothing", start.DirFiles)
		}
	}

	t.Run("success", func(t *testing.T) {
		k := newKit(t, nil, append(slices.Clone(litter), text("Report."), step{Do: doResult})...)
		if o := k.investigate(t.Context(), "prompt"); o.err != nil {
			t.Error(o.err)
		}
		check(t, k)
		k.wantFiles(kept...)
	})
	t.Run("failure", func(t *testing.T) {
		k := newKit(t, nil, append(slices.Clone(litter), step{Do: doExit, N: 1})...)
		wantPlain(t, k.investigate(t.Context(), "prompt").err)
		check(t, k)
		k.wantFiles(kept...)
	})
	t.Run("cancel", func(t *testing.T) {
		k := newKit(t, nil, append(slices.Clone(litter), step{Do: doMark}, step{Do: doHang})...)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := k.start(ctx, "prompt")
		k.waitSeen("mark", 1)
		cancel()
		if o := k.wait(done); !errors.Is(o.err, context.Canceled) {
			t.Errorf("error = %v, want one wrapping the cause", o.err)
		}
		check(t, k)
		k.wantFiles(kept...)
	})
	for name, program := range badPrograms(t) {
		t.Run(name, func(t *testing.T) {
			k := newKit(t, func(o *claudecli.Options) { o.Program = program })
			k.plant("backups/one")
			o := k.investigate(t.Context(), "prompt")
			wantPlain(t, o.err)
			if o.err != nil && strings.Contains(o.err.Error(), "/") {
				t.Errorf("the error holds a path: %v", o.err)
			}
			k.wantFiles(kept...)
		})
	}
	t.Run("no credential directory", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")
		k := newKit(t, func(o *claudecli.Options) { o.CredentialDir = missing }, step{Do: doInit})
		o := k.investigate(t.Context(), "prompt")
		wantPlain(t, o.err)
		if strings.Contains(fmt.Sprint(o.err, k.log.lines()), missing) {
			t.Errorf("the error or the log holds the path: %v, %q", o.err, k.log.lines())
		}
	})
}

// badPrograms are programs that cannot be executed.
func badPrograms(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("not a program"), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"a missing program": filepath.Join(dir, "missing"), "a program that is not executable": plain}
}

func TestSweepWaitsForOtherRuns(t *testing.T) {
	k := newKit(t, nil, append(slices.Clone(litter), step{Do: doMark}, step{Do: doWait}, text("Report."), step{Do: doResult})...)
	first, second := k.start(t.Context(), "first"), k.start(t.Context(), "second")
	k.waitSeen("mark", 2)
	runs := map[string]string{}
	for _, s := range k.seen("start") {
		runs[s.Prompt] = filepath.Base(filepath.Dir(s.Dir))
	}

	k.release("first")
	if o := k.wait(first); o.err != nil {
		t.Error(o.err)
	}
	want := append([]string{".hidden", "backups", "run-00", "sessions", runs["second"]}, kept...)
	slices.Sort(want)
	k.wantFiles(want...)

	k.release("second")
	if o := k.wait(second); o.err != nil {
		t.Error(o.err)
	}
	k.wantFiles(kept...)
}

// TestNoStartDuringASweep plays many short runs at once: a child started
// while another run's end sweeps would lose its directory, and fail.
func TestNoStartDuringASweep(t *testing.T) {
	steps := []step{{Do: doInit}}
	for i := range 200 {
		steps = append(steps, step{Do: doFile, S: fmt.Sprintf("telemetry/%d", i)})
	}
	k := newKit(t, nil, append(steps, text("Report."), step{Do: doResult})...)
	var all sync.WaitGroup
	for range 3 {
		all.Go(func() {
			for range 8 {
				req := k.request(t.Context(), "prompt")
				if _, err := k.adapter.Investigate(t.Context(), req); err != nil {
					t.Error(err)
				}
			}
		})
	}
	all.Wait()
	for _, s := range k.seen("start") {
		if s.DirMode != os.ModeDir|0o700 || s.TempMode != os.ModeDir|0o700 {
			t.Errorf("a CLI started without its directory: modes %v and %v", s.DirMode, s.TempMode)
		}
	}
	k.wantFiles(kept...)
}

func TestSweepFollowsNoSymlink(t *testing.T) {
	for _, credential := range []string{"symlink", "directory"} {
		t.Run(".credentials.json as a "+credential, func(t *testing.T) {
			k := newKit(t, nil, step{Do: doInit}, text("Report."), step{Do: doResult})
			outside := t.TempDir()
			target := filepath.Join(outside, "file")
			if err := os.WriteFile(target, []byte("outside"), 0o600); err != nil {
				t.Fatal(err)
			}
			k.plant("backups/one")
			for _, link := range []string{"link", "backups/link"} {
				if err := os.Symlink(outside, filepath.Join(k.credentials, link)); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(k.credentials, ".credentials.json")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if credential == "symlink" {
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			} else {
				k.plant(".credentials.json/inside")
			}
			before := mode(path)

			if o := k.investigate(t.Context(), "prompt"); o.err != nil {
				t.Error(o.err)
			}
			k.wantFiles(kept...)
			if got := mode(path); got != before {
				t.Errorf(".credentials.json is %v, was %v", got, before)
			}
			if credential == "directory" && !slices.Equal(names(path), []string{"inside"}) {
				t.Errorf(".credentials.json holds %q", names(path))
			}
			if raw, err := os.ReadFile(target); err != nil || string(raw) != "outside" { //nolint:gosec // G304: a file of the test
				t.Errorf("the file outside = %q, %v; want it untouched", raw, err)
			}
		})
	}
}

func TestSweepFailureIsLogged(t *testing.T) {
	k := newKit(t, nil, step{Do: doInit}, text("Report."), step{Do: doResult})
	k.plant("stubborn/file")
	stubborn := filepath.Join(k.credentials, "stubborn")
	k.plant("zlast")
	if err := os.Chmod(stubborn, 0o500); err != nil { //nolint:gosec // G302: a directory of the test
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stubborn, 0o700) }) //nolint:gosec // G302: a directory of the test

	if o := k.investigate(t.Context(), "prompt"); o.err != nil || o.text != "Report." {
		t.Errorf("Investigate = %q, %v; want the report and nil", o.text, o.err)
	}
	lines := k.log.lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], `kind="permission denied"`) {
		t.Errorf("log = %q, want one warning with the kind of the error", lines)
	}
	for _, path := range []string{"stubborn", k.credentials} {
		if strings.Contains(strings.Join(lines, ""), path) {
			t.Errorf("the log holds %q: %q", path, lines)
		}
	}
	// The rest is removed all the same.
	k.wantFiles(append(slices.Clone(kept), "stubborn")...)
}
