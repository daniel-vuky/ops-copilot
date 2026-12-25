package deploytest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// runTimeout ends a script that hangs. A run takes well under a second.
const runTimeout = 30 * time.Second

// startTime is the clock of a new host.
var startTime = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

// installedScripts are the scripts of deploy/ that newHost puts in the
// install directory, beside compose.yaml, as install.sh does.
var installedScripts = []string{"snapshots.sh", "update.sh"}

// realTools are the commands the scripts run for real. A script finds nothing
// else beside the fakes, so a command nobody thought of fails instead of
// reaching the machine the tests run on. install.sh can count on these, but
// for flock, on any host with bash and coreutils.
var realTools = []string{
	"bash", "cat", "chmod", "cp", "dirname", "env", "flock", "head", "mkdir",
	"mktemp", "mv", "rm", "stat", "sync", "test", "tr",
}

// host is a temporary host for the scripts of deploy/. Its directory holds
//
//	bin/          one symlink per fake command, to this test binary
//	tools/        one symlink per command of realTools
//	state.json    what the fakes know and record (fakeState)
//	ops-copilot/  the install directory, with an empty data/ and claude/
//	units/        the unit directory of systemd, made by newInstallHost
type host struct {
	t *testing.T
	// dir is the install directory.
	dir string
	// bin comes first in the PATH of a script. A file a test puts there
	// stands in for the real command of that name. tools comes second, and
	// there is nothing after it.
	bin, tools string
	// env is what a script gets besides PATH. It is empty unless a test
	// plays an admin with variables in the shell.
	env []string
}

// result is how a script ended.
type result struct {
	// code is the exit status, or -1 when a signal ended the script.
	code           int
	stdout, stderr string
}

// newHost makes a host with the clock at startTime and room on its disk.
func newHost(t *testing.T) *host {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("these tests must not run as root: snapshots.sh refuses it and file modes would not hold; use the toolchain container (make test-go)")
	}
	// The scripts name real paths, so a symlink in TMPDIR must not get in.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &host{t: t, dir: filepath.Join(root, "ops-copilot"), bin: filepath.Join(root, "bin"), tools: filepath.Join(root, "tools")}
	mkdir(t, h.bin, 0o700)
	mkdir(t, h.tools, 0o700)
	mkdir(t, h.dir, 0o755)
	mkdir(t, h.data(), 0o700)
	mkdir(t, h.claude(), 0o700)

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for name := range fakes {
		if err := os.Symlink(self, filepath.Join(h.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range realTools {
		if _, faked := fakes[name]; faked {
			t.Fatalf("%s is both a fake and a real tool", name)
		}
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		symlink(t, path, filepath.Join(h.tools, name))
	}
	for _, name := range installedScripts {
		writeExecutable(t, filepath.Join(h.dir, name), readDeployFile(t, name))
	}
	writeFile(t, filepath.Join(h.dir, "compose.yaml"), readDeployFile(t, "compose.yaml"))
	h.setState(func(s *fakeState) {
		s.Clock = startTime
		s.DiskFree = 1 << 30
		s.Machine = "x86_64"
		s.ComposeVersion = "2.39.1"
		s.SystemState = "running"
		s.SecurityOptions = []string{"name=seccomp,profile=builtin", "name=cgroupns"}
	})
	// The scripts drop the output of most commands, so a call a fake did not
	// know would look like an ordinary failure.
	t.Cleanup(func() {
		for _, fault := range h.state().Faults {
			t.Error(fault)
		}
	})
	return h
}

// record makes the real commands named, such as mv, go through the recorder:
// they show up in Calls, and a script can be killed at them.
func (h *host) record(names ...string) {
	h.t.Helper()
	self, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	for _, name := range names {
		if !slices.Contains(recordable, name) {
			h.t.Fatalf("%s is not in recordable", name)
		}
		symlink(h.t, self, filepath.Join(h.bin, name))
	}
}

// data returns the data directory of the install directory.
func (h *host) data() string {
	return filepath.Join(h.dir, "data")
}

// claude returns the credential directory of the Claude CLI.
func (h *host) claude() string {
	return filepath.Join(h.dir, "claude")
}

// run executes a script to its end: one of the install directory by its
// name, or any other by its absolute path. As under systemd, the script gets
// no environment but PATH (and env) and starts in /. It leads its own process group, so
// a fake can kill the script with everything it started.
func (h *host) run(script string, args ...string) result {
	h.t.Helper()
	if !filepath.IsAbs(script) {
		script = filepath.Join(h.dir, script)
	}
	ctx, cancel := context.WithTimeout(h.t.Context(), runTimeout)
	defer cancel()

	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, script, args...) //nolint:gosec // G204: a script of deploy/ with arguments of the test
	cmd.Dir = "/"
	cmd.Env = append([]string{"PATH=" + h.bin + string(os.PathListSeparator) + h.tools}, h.env...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second

	err := cmd.Run()
	if ctx.Err() != nil {
		h.t.Fatalf("%s %q did not end in %s\nstdout: %s\nstderr: %s", script, args, runTimeout, &stdout, &stderr)
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		h.t.Fatalf("run %s: %v", script, err)
	}
	return result{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
}

// state returns what the fakes know and recorded so far.
func (h *host) state() fakeState {
	h.t.Helper()
	var got fakeState
	if err := updateState(stateFile(h.bin), func(s *fakeState) { got = *s }); err != nil {
		h.t.Fatal(err)
	}
	return got
}

// setState changes what the fakes know.
func (h *host) setState(change func(*fakeState)) {
	h.t.Helper()
	if err := updateState(stateFile(h.bin), change); err != nil {
		h.t.Fatal(err)
	}
}

// Now makes the host a clock.Clock, so a store opened by a test and the fake
// date agree.
func (h *host) Now() time.Time {
	return h.state().Clock
}

// advance moves the clock of the host.
func (h *host) advance(d time.Duration) {
	h.t.Helper()
	h.setState(func(s *fakeState) { s.Clock = s.Clock.Add(d) })
}

// stateFile returns the state file of the host whose fakes are in bin.
func stateFile(bin string) string {
	return filepath.Join(filepath.Dir(bin), "state.json")
}

// unitDir returns the unit directory of the fake systemd of the host in root.
func unitDir(root string) string {
	return filepath.Join(root, "units")
}

// updateState reads the state file at path, lets change edit it and writes it
// back. The test and any number of fakes may call it at once: a lock file
// orders them, and the rename keeps the state whole when a fake is killed.
func updateState(path string, change func(*fakeState)) (err error) {
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: a path of the test's host
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }() // also unlocks
	if err := flock(lock); err != nil {
		return fmt.Errorf("lock %s: %w", path, err)
	}

	var s fakeState
	data, err := os.ReadFile(path) //nolint:gosec // G304: a path of the test's host
	switch {
	case errors.Is(err, os.ErrNotExist): // the first call, from newHost
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(data, &s); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	change(&s)
	if data, err = json.MarshalIndent(s, "", "  "); err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// flock takes an exclusive lock on f, waiting for it.
func flock(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX) //nolint:gosec // G115: a file descriptor fits an int
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// writeExecutable writes a script that can be run at once. The fork lock
// keeps a parallel test from forking while the file is open for writing: its
// child would hold the file open, and running the script would fail with
// "text file busy" (go.dev/issue/22315).
func writeExecutable(t *testing.T, path, content string) {
	t.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil { //nolint:gosec // G306: a script must be executable
		t.Fatal(err)
	}
}

// mkdir makes a directory with exactly the mode perm.
func mkdir(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	if err := os.Mkdir(path, perm); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

// writeFile writes a file with mode 0600.
func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// symlink makes link point to target.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// tree describes everything under dir, one line per path with its type, mode
// and content or link target, so two calls compare equal when nothing
// changed. Symlinks are not followed.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, _ os.DirEntry, err error) error {
		if err != nil {
			fmt.Fprintf(&b, "%s: %v\n", path, err)
			return nil
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		detail := ""
		switch {
		case fi.Mode().IsRegular():
			content, err := os.ReadFile(path) //nolint:gosec // G304: a path of the test's host
			detail = fmt.Sprintf("%.200q %d bytes, %v", content, len(content), err)
		case fi.Mode()&os.ModeSymlink != 0:
			if detail, err = os.Readlink(path); err != nil {
				return err
			}
		}
		fmt.Fprintf(&b, "%s %s %s\n", path, fi.Mode(), detail)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// mentions fails unless the messages of got hold every part.
func mentions(t *testing.T, got result, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(got.stderr, part) {
			t.Errorf("no %q in the messages:\n%s", part, got.stderr)
		}
	}
}
