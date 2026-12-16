package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver for fixtures

	"github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/extractor"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// waitTimeout bounds every wait in these tests.
const waitTimeout = 2 * time.Second

// oomCheckType is a parser type registered only in this test binary. Its
// one page is the child's own /proc/self/oom_score_adj, so a test can read
// it from a real child.
const oomCheckType = "oomcheck"

func init() {
	extractor.Register(oomCheckType, func([]byte, int64) ([]extractor.Page, error) {
		b, err := os.ReadFile("/proc/self/oom_score_adj")
		if err != nil {
			return nil, err
		}
		return []extractor.Page{{Text: strings.TrimSpace(string(b))}}, nil
	})
}

// TestMain makes the test binary the extraction child when it is started as
// "<test binary> extract <type> <max text bytes>", as the parent starts
// os.Executable(). It returns before m.Run, so no test runs in the child.
// Before the tests it replaces newCVESources with fakeCVESources, so no
// test, run()-based ones included, reaches OSV or the Zero Wire feed.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "extract" {
		os.Exit(run(context.Background(), os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr))
	}
	newCVESources = fakeCVESources
	os.Exit(m.Run())
}

func TestVersionString(t *testing.T) {
	if got, want := versionString(), "ops-copilot dev"; got != want {
		t.Fatalf("versionString() = %q, want %q", got, want)
	}
}

// envOf returns a getenv function backed by m.
func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// keepDefaultLogger restores slog's default logger after the test, since run
// replaces it.
func keepDefaultLogger(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
}

// freeAddr returns a loopback address with a port that was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return addr
}

// jsonLines decodes every line of buf as a JSON object.
func jsonLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("log line is not JSON: %q: %v", sc.Text(), err)
		}
		out = append(out, m)
	}
	return out
}

// findLine returns the first log line whose msg is msg.
func findLine(lines []map[string]any, msg string) (map[string]any, bool) {
	for _, l := range lines {
		if l["msg"] == msg {
			return l, true
		}
	}
	return nil, false
}

// lineIndex returns the index of the first log line whose msg is msg, or
// -1.
func lineIndex(lines []map[string]any, msg string) int {
	for i, l := range lines {
		if l["msg"] == msg {
			return i
		}
	}
	return -1
}

// serveUntilHealthy runs the program with env until /healthz on its
// LISTEN_ADDR answers 200, then cancels it and returns its exit status and
// output.
func serveUntilHealthy(t *testing.T, env func(string) string) (code int, stdout, stderr *bytes.Buffer) {
	t.Helper()
	return serveUntilHealthyThen(t, env, nil)
}

// serveUntilHealthyThen is serveUntilHealthy that calls whileUp, when not
// nil, with the client after /healthz answered 200 and before it cancels
// the program.
func serveUntilHealthyThen(t *testing.T, env func(string) string, whileUp func(*http.Client)) (
	code int, stdout, stderr *bytes.Buffer,
) {
	t.Helper()
	addr := env("LISTEN_ADDR")
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int, 1)
	go func() { done <- run(ctx, nil, env, nil, stdout, stderr) }()

	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr, Timeout: 200 * time.Millisecond}

	// Allowed poll: run binds the port asynchronously.
	deadline := time.Now().Add(waitTimeout)
	for {
		select {
		case code := <-done:
			t.Fatalf("run() exited with %d before /healthz answered 200; stdout %q, stderr %q",
				code, stdout.String(), stderr.String())
		default:
		}
		resp, err := client.Get("http://" + addr + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			select {
			case <-done:
				t.Fatalf("/healthz did not answer 200 within %s (last error %v); stdout %q",
					waitTimeout, err, stdout.String())
			case <-time.After(10 * time.Second):
				t.Fatalf("/healthz did not answer 200 within %s (last error %v), and run did not return after cancel",
					waitTimeout, err)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	if whileUp != nil {
		whileUp(client)
	}
	cancel()
	select {
	case code = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after cancel")
	}
	return code, stdout, stderr
}

func TestRunExitCodes(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		env        map[string]string
		wantCode   int
		wantStdout string // exact; empty means no output
		wantStderr string // substring; empty means no output
	}{
		{
			name:       "version",
			args:       []string{"version"},
			wantCode:   0,
			wantStdout: "ops-copilot dev\n",
		},
		{
			name:       "unknown argument",
			args:       []string{"bogus"},
			wantCode:   2,
			wantStderr: "usage: ops-copilot [version | extract <type> <max text bytes>]\n",
		},
		{
			name:       "missing configuration",
			args:       nil,
			env:        map[string]string{},
			wantCode:   1,
			wantStderr: "PUBLIC_URL: is required",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keepDefaultLogger(t)
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tt.args, envOf(tt.env), nil, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("run() = %d, want %d (stderr %q)", code, tt.wantCode, stderr.String())
			}
			if stdout.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantStdout)
			}
			if tt.wantStderr == "" {
				if stderr.Len() != 0 {
					t.Errorf("stderr = %q, want it empty", stderr.String())
				}
			} else if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), tt.wantStderr)
			}
		})
	}

	t.Run("serves until cancelled", func(t *testing.T) {
		keepDefaultLogger(t)
		env := envOf(map[string]string{
			"PUBLIC_URL":           "https://ops.example.test",
			"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
			"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
			"ALLOWED_EMAILS":       "owner@example.com",
			"LISTEN_ADDR":          freeAddr(t),
			"DATA_DIR":             t.TempDir(),
		})

		code, stdout, stderr := serveUntilHealthy(t, env)
		if code != 0 {
			t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
		}

		lines := jsonLines(t, stdout)
		l, ok := findLine(lines, "config loaded")
		if !ok {
			t.Fatalf("no %q line in stdout: %q", "config loaded", stdout.String())
		}
		if l["public_url"] != "https://ops.example.test" {
			t.Errorf("config loaded public_url = %v, want %q", l["public_url"], "https://ops.example.test")
		}
		if l["version"] != "dev" {
			t.Errorf("config loaded version = %v, want %q", l["version"], "dev")
		}
		// JSON numbers decode as float64.
		if l["allowed_emails"] != float64(1) {
			t.Errorf("config loaded allowed_emails = %v, want 1", l["allowed_emails"])
		}
		if out := stdout.String(); strings.Contains(out, "owner@example.com") || strings.Contains(out, "example-client-secret-value") {
			t.Errorf("stdout holds an allowed email or the client secret: %q", out)
		}
		if _, ok := findLine(lines, "stopped"); !ok {
			t.Errorf("no %q line in stdout: %q", "stopped", stdout.String())
		}
	})
}

func TestRunListenError(t *testing.T) {
	keepDefaultLogger(t)
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = held.Close() })
	addr := held.Addr().String()

	dataDir := t.TempDir()
	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       "owner@example.com",
		"LISTEN_ADDR":          addr,
		"DATA_DIR":             dataDir,
	})
	// The deadline only bounds a run that wrongly starts serving.
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	if code := run(ctx, nil, env, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("run() = %d, want 1 (stdout %q)", code, stdout.String())
	}

	lines := jsonLines(t, &stdout)
	var named bool
	for _, l := range lines {
		if l["level"] == "ERROR" && l["addr"] == addr {
			named = true
		}
	}
	if !named {
		t.Errorf("no error log line with addr %q in stdout: %q", addr, stdout.String())
	}

	// The store opened before the listen failed, so run must close it
	// cleanly: no close error, and the last connection's close checkpoints
	// and removes the WAL file.
	if _, ok := findLine(lines, "store opened"); !ok {
		t.Errorf("no %q line in stdout: %q", "store opened", stdout.String())
	}
	if _, ok := findLine(lines, "store close failed"); ok {
		t.Errorf("unexpected %q line in stdout: %q", "store close failed", stdout.String())
	}
	wal := filepath.Join(dataDir, sqlite.FileName+"-wal")
	if _, err := os.Stat(wal); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat %s: err = %v, want it not to exist after run returns", wal, err)
	}
}

func TestRunCreatesDatabase(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()
	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       "owner@example.com",
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             dataDir,
	})

	code, stdout, stderr := serveUntilHealthy(t, env)
	if code != 0 {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}

	dbPath := filepath.Join(dataDir, sqlite.FileName)
	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat %s: %v", dbPath, err)
	}
	if !info.Mode().IsRegular() {
		t.Errorf("%s mode = %v, want a regular file", dbPath, info.Mode())
	}

	lines := jsonLines(t, stdout)
	l, ok := findLine(lines, "store opened")
	if !ok {
		t.Fatalf("no %q line in stdout: %q", "store opened", stdout.String())
	}
	if l["path"] != dbPath {
		t.Errorf("store opened path = %v, want %q", l["path"], dbPath)
	}
	if _, ok := findLine(lines, "store close failed"); ok {
		t.Errorf("unexpected %q line in stdout: %q", "store close failed", stdout.String())
	}
	for _, l := range lines {
		if l["level"] == "ERROR" {
			t.Errorf("unexpected ERROR log line: %v", l)
		}
	}
	// A clean close checkpoints and removes the WAL file.
	wal := dbPath + "-wal"
	if _, err := os.Stat(wal); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat %s: err = %v, want it not to exist after run returns", wal, err)
	}
}

func TestRunRefusesNewerSchema(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, sqlite.FileName)

	fixture, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	if _, err := fixture.ExecContext(context.Background(), "PRAGMA user_version = 99"); err != nil {
		_ = fixture.Close()
		t.Fatalf("set user_version: %v", err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatalf("close fixture: %v", err)
	}

	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       "owner@example.com",
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             dataDir,
	})
	// The deadline only bounds a run that wrongly starts serving.
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	if code := run(ctx, nil, env, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("run() = %d, want 1 (stdout %q)", code, stdout.String())
	}

	lines := jsonLines(t, &stdout)
	l, ok := findLine(lines, "store open failed")
	if !ok {
		t.Fatalf("no %q line in stdout: %q", "store open failed", stdout.String())
	}
	if l["level"] != "ERROR" {
		t.Errorf("store open failed level = %v, want ERROR", l["level"])
	}
	if msg, _ := l["error"].(string); !strings.Contains(msg, "newer than this binary") {
		t.Errorf("store open failed error = %v, want it to contain %q", l["error"], "newer than this binary")
	}
	if _, ok := findLine(lines, "listening"); ok {
		t.Errorf("unexpected %q line: run must not listen when the store fails to open", "listening")
	}
}

func TestRunRequeuesJobsAtStart(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()

	// Leave a job of kind "x" running, as a crash would.
	ctx := context.Background()
	db, err := sqlite.Open(ctx, sqlite.Options{Dir: dataDir})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	st := sqlite.NewJobStore(db)
	now := time.Now()
	err = db.Write(ctx, func(ctx context.Context) error {
		id, inserted, err := st.Insert(ctx, jobs.NewJob{Kind: "x", RunAfter: now, Now: now})
		if err != nil {
			return err
		}
		if !inserted {
			return errors.New("job not inserted")
		}
		changed, err := st.MarkRunning(ctx, id, now)
		if err != nil {
			return err
		}
		if !changed {
			return errors.New("job not marked running")
		}
		return nil
	})
	if err != nil {
		_ = db.Close()
		t.Fatalf("seed running job: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       "owner@example.com",
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             dataDir,
	})
	code, stdout, stderr := serveUntilHealthy(t, env)
	if code != 0 {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}

	lines := jsonLines(t, stdout)
	l, ok := findLine(lines, "jobs requeued")
	if !ok {
		t.Fatalf("no %q line in stdout: %q", "jobs requeued", stdout.String())
	}
	if l["count"] != float64(1) {
		t.Errorf("jobs requeued count = %v, want 1", l["count"])
	}
	requeuedAt, listeningAt := lineIndex(lines, "jobs requeued"), lineIndex(lines, "listening")
	if listeningAt < 0 || requeuedAt > listeningAt {
		t.Errorf("jobs requeued at line %d, listening at line %d: want the requeue before listening", requeuedAt, listeningAt)
	}
	w, ok := findLine(lines, "queued jobs of unregistered kinds")
	if !ok {
		t.Fatalf("no %q line in stdout: %q", "queued jobs of unregistered kinds", stdout.String())
	}
	if w["level"] != "WARN" {
		t.Errorf("unregistered kinds level = %v, want WARN", w["level"])
	}
	kinds, _ := w["kinds"].(map[string]any)
	if kinds["x"] != float64(1) {
		t.Errorf("unregistered kinds = %v, want x: 1", w["kinds"])
	}
}

func TestRunJobRecoveryFailure(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()

	// A migrated store whose jobs table is gone: Recover's requeue fails.
	db, err := sqlite.Open(context.Background(), sqlite.Options{Dir: dataDir})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	fixture, err := sql.Open("sqlite", filepath.Join(dataDir, sqlite.FileName))
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	if _, err := fixture.ExecContext(context.Background(), "DROP TABLE jobs"); err != nil {
		_ = fixture.Close()
		t.Fatalf("drop jobs: %v", err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatalf("close fixture: %v", err)
	}

	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       "owner@example.com",
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             dataDir,
	})
	// The deadline only bounds a run that wrongly starts serving.
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	if code := run(ctx, nil, env, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("run() = %d, want 1 (stdout %q)", code, stdout.String())
	}

	lines := jsonLines(t, &stdout)
	if _, ok := findLine(lines, "store opened"); !ok {
		t.Fatalf("no %q line in stdout: %q (the altered schema must open)", "store opened", stdout.String())
	}
	l, ok := findLine(lines, "job recovery failed")
	if !ok {
		t.Fatalf("no %q line in stdout: %q", "job recovery failed", stdout.String())
	}
	if l["level"] != "ERROR" {
		t.Errorf("job recovery failed level = %v, want ERROR", l["level"])
	}
	for _, msg := range []string{"listening", "store close failed"} {
		if _, ok := findLine(lines, msg); ok {
			t.Errorf("unexpected %q line in stdout: %q", msg, stdout.String())
		}
	}
}

// blockUntilDone returns nil when ctx ends.
func blockUntilDone(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

// runTogetherWithin calls runTogether with a background context and fails
// the test if it does not return within waitTimeout.
func runTogetherWithin(t *testing.T, server, scheduler func(context.Context) error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- runTogether(context.Background(), server, scheduler) }()
	select {
	case err := <-done:
		return err
	case <-time.After(waitTimeout):
		t.Fatalf("runTogether did not return within %s", waitTimeout)
		return nil
	}
}

func TestRunTogetherServerErrorStopsScheduler(t *testing.T) {
	t.Parallel()
	serveErr := errors.New("serve")
	err := runTogetherWithin(t,
		func(context.Context) error { return serveErr },
		blockUntilDone)
	if !errors.Is(err, serveErr) || err.Error() != "serve" {
		t.Errorf("runTogether() = %v, want %v", err, serveErr)
	}
}

func TestRunTogetherSchedulerErrorStopsServer(t *testing.T) {
	t.Parallel()
	schedErr := errors.New("sched")
	err := runTogetherWithin(t,
		blockUntilDone,
		func(context.Context) error { return schedErr })
	if !errors.Is(err, schedErr) || err.Error() != "sched" {
		t.Errorf("runTogether() = %v, want %v", err, schedErr)
	}
}

func TestRunTogetherCtxCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{}, 2)
	block := func(ctx context.Context) error {
		started <- struct{}{}
		return blockUntilDone(ctx)
	}
	done := make(chan error, 1)
	go func() { done <- runTogether(ctx, block, block) }()
	for range 2 {
		select {
		case <-started:
		case <-time.After(waitTimeout):
			t.Fatal("server and scheduler did not both start")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runTogether() = %v, want nil", err)
		}
	case <-time.After(waitTimeout):
		t.Fatalf("runTogether did not return within %s after cancel", waitTimeout)
	}
}

func TestRunTogetherJoinsBothErrors(t *testing.T) {
	t.Parallel()
	serveErr, schedErr := errors.New("serve"), errors.New("sched")
	err := runTogetherWithin(t,
		func(context.Context) error { return serveErr },
		func(ctx context.Context) error {
			<-ctx.Done()
			return schedErr
		})
	if !errors.Is(err, serveErr) || !errors.Is(err, schedErr) {
		t.Fatalf("runTogether() = %v, want both errors", err)
	}
	if got, want := err.Error(), "serve\nsched"; got != want {
		t.Errorf("runTogether() text = %q, want %q (server first)", got, want)
	}
}

// TestRunWarnsWithoutAdmins checks that run warns at start when
// ADMIN_EMAILS is empty, since no one could then reach an admin-only route,
// and stays quiet when it lists someone.
func TestRunWarnsWithoutAdmins(t *testing.T) {
	for _, tt := range []struct {
		name   string
		admins string
		want   bool
	}{
		{"no admins", "", true},
		{"one admin", "owner@example.com", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			keepDefaultLogger(t)
			env := envOf(map[string]string{
				"PUBLIC_URL":           "https://ops.example.test",
				"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
				"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
				"ALLOWED_EMAILS":       "owner@example.com",
				"ADMIN_EMAILS":         tt.admins,
				"LISTEN_ADDR":          freeAddr(t),
				"DATA_DIR":             t.TempDir(),
			})

			code, stdout, stderr := serveUntilHealthy(t, env)
			if code != 0 {
				t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
			}
			l, ok := findLine(jsonLines(t, stdout), "no admins configured")
			if ok != tt.want {
				t.Fatalf("%q line present = %v, want %v; stdout %q", "no admins configured", ok, tt.want, stdout.String())
			}
			if ok && l["level"] != "WARN" {
				t.Errorf("no admins configured level = %v, want WARN", l["level"])
			}
		})
	}
}

// TestRunExtract checks that "extract" is dispatched before the
// configuration is read, raises oom_score_adj and runs the extractor on
// stdin.
func TestRunExtract(t *testing.T) {
	oomFile := filepath.Join(t.TempDir(), "oom_score_adj")
	if err := os.WriteFile(oomFile, []byte("0"), 0o600); err != nil {
		t.Fatalf("write %s: %v", oomFile, err)
	}
	prev := oomScoreAdjPath
	oomScoreAdjPath = oomFile
	t.Cleanup(func() { oomScoreAdjPath = prev })
	getenv := func(k string) string {
		t.Fatalf("extract read the environment variable %s", k)
		return ""
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"extract", "markdown", "100"}, getenv,
		strings.NewReader("# Runbook <b>&</b>"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if want := `{"pages":[{"title":"","text":"# Runbook <b>&</b>",` +
		`"headings":[{"offset":0,"level":1,"title":"Runbook <b>&</b>"}]}]}` + "\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want it empty", stderr.String())
	}
	got, err := os.ReadFile(oomFile) //nolint:gosec // G304: a file in t.TempDir()
	if err != nil {
		t.Fatalf("read %s: %v", oomFile, err)
	}
	if string(got) != "1000" {
		t.Errorf("oom_score_adj = %q, want %q", got, "1000")
	}

	t.Run("bad arguments", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), []string{"extract", "markdown"}, getenv,
			strings.NewReader(""), &stdout, &stderr)
		if code != 2 {
			t.Errorf("run() = %d, want 2", code)
		}
		if want := "usage: ops-copilot extract <type> <max text bytes>\n"; stderr.String() != want {
			t.Errorf("stderr = %q, want %q", stderr.String(), want)
		}
	})
}

// startChild runs this test binary as the extraction child, the way ADR
// 0008 §5 starts it: os.Executable(), working directory "/", environment
// exactly GOMEMLIMIT=400MiB and the file on stdin.
func startChild(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, append([]string{"extract"}, args...)...) //nolint:gosec // G204: this test binary with fixed test arguments
	cmd.Dir = "/"
	cmd.Env = []string{"GOMEMLIMIT=400MiB"}
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err = cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		code = exitErr.ExitCode()
	default:
		t.Fatalf("run child: %v", err)
	}
	return code, out.String(), errOut.String()
}

// TestExtractChild runs a real child process.
func TestExtractChild(t *testing.T) {
	t.Run("markdown", func(t *testing.T) {
		code, stdout, stderr := startChild(t, "# Title\n<i>body</i>\n", "markdown", "100")
		if code != 0 {
			t.Fatalf("child exit = %d, want 0 (stderr %q)", code, stderr)
		}
		if want := `{"pages":[{"title":"","text":"# Title\n<i>body</i>\n",` +
			`"headings":[{"offset":0,"level":1,"title":"Title"}]}]}` + "\n"; stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})
	t.Run("refused file", func(t *testing.T) {
		code, stdout, stderr := startChild(t, "bad \xff", "markdown", "100")
		if code != 3 || stdout != "" || stderr != "cannot be parsed\n" {
			t.Errorf("child = (%d, %q, %q), want (3, \"\", %q)", code, stdout, stderr, "cannot be parsed\n")
		}
	})
	t.Run("raises oom_score_adj", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("oom_score_adj exists only on Linux")
		}
		code, stdout, stderr := startChild(t, "", oomCheckType, "100")
		if code != 0 {
			t.Fatalf("child exit = %d, want 0 (stderr %q)", code, stderr)
		}
		if want := `{"pages":[{"title":"","text":"1000"}]}` + "\n"; stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
	})
}

// serveSignalling closes stopping when ctx ends, while serve is still
// shutting down, and not before.
func TestServeSignallingClosesOnCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopping := make(chan struct{})
	running := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- serveSignalling(ctx, stopping, func(ctx context.Context) error {
			close(running)
			<-ctx.Done()
			// The shutdown waits for the drains, which stopping ends.
			select {
			case <-stopping:
				return nil
			case <-time.After(waitTimeout):
				return errors.New("stopping not closed while serve shut down")
			}
		})
	}()

	<-running
	select {
	case <-stopping:
		t.Fatal("stopping closed while serve runs")
	default:
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serveSignalling() = %v", err)
		}
	case <-time.After(2 * waitTimeout):
		t.Fatal("serveSignalling did not return after cancel")
	}
}

// When serve returns on its own, stopping stays open, even once ctx ends.
func TestServeSignallingServeReturnsFirst(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	stopping := make(chan struct{})
	serveErr := errors.New("serve")
	err := serveSignalling(ctx, stopping, func(context.Context) error { return serveErr })
	if !errors.Is(err, serveErr) {
		t.Errorf("serveSignalling() = %v, want %v", err, serveErr)
	}
	cancel()
	select {
	case <-stopping:
		t.Error("stopping closed after serve returned")
	case <-time.After(50 * time.Millisecond):
	}
}

// exampleGitHubToken is a synthetic value in the GitHub token format, for
// the job error scrub tests.
const exampleGitHubToken = "ghp_EXAMPLE0example1EXAMPLE2example3" //nolint:gosec // G101: a synthetic value, not a credential

// TestScrubJobError checks the scheduler's scrub of ADR 0012 §13: URL user
// info, paths and queries go first (jobs.ScrubURLs), then the secret
// filter with no exemption, and a filter failure stores the fixed text.
func TestScrubJobError(t *testing.T) {
	const ghToken = exampleGitHubToken
	tests := []struct {
		name     string
		in       string
		want     []string
		mustOmit []string
	}{
		{
			name:     "url then secret",
			in:       "fetch https://bot:example-pass@git.example.test/acme/pay?ref=main failed: " + ghToken,
			want:     []string{"fetch https://git.example.test failed: ", "[REDACTED:github_token]"},
			mustOmit: []string{"example-pass", "acme/pay", "ref=main", ghToken},
		},
		{
			name:     "secret-named value",
			in:       "upstream said password=example-secret-value; retrying",
			want:     []string{"upstream said password=", "; retrying"},
			mustOmit: []string{"example-secret-value"},
		},
		{
			name: "plain text unchanged",
			in:   "database is locked",
			want: []string{"database is locked"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := scrubJobError(tt.in)
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("scrubJobError(%q) = %q, want it to hold %q", tt.in, got, w)
				}
			}
			for _, o := range tt.mustOmit {
				if strings.Contains(got, o) {
					t.Errorf("scrubJobError(%q) = %q, still holds %q", tt.in, got, o)
				}
			}
		})
	}
	if got := scrubJobError(strings.Repeat("x", secretfilter.MaxInput+1)); got != errorTextWithheld {
		t.Errorf("scrubJobError(input the filter refuses) = %.40q..., want %q", got, errorTextWithheld)
	}
}

// TestSchedulerScrubsJobErrors checks that the scheduler run builds
// (newScheduler) stores and logs a failed job's error through
// scrubJobError (ADR 0006 §7, ADR 0012 §13).
func TestSchedulerScrubsJobErrors(t *testing.T) {
	const (
		kind    = "test.scrub"
		ghToken = exampleGitHubToken
	)
	logs := &lockedBuffer{}
	db := openE2EDB(t)
	sched := newScheduler(db, clock.System{}, logging.New(logs, slog.LevelDebug))
	err := sched.Register(jobs.Kind{
		Name:    kind,
		NoRetry: true,
		Handler: func(context.Context, jobs.Job) error {
			return errors.New("push https://bot:example-pass@git.example.test/acme/pay failed: " + ghToken)
		},
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	ctx := context.Background()
	if err := sched.Recover(ctx); err != nil {
		t.Fatalf("recover: %v", err)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- sched.Run(runCtx) }()
	halt := sync.OnceFunc(func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("scheduler: %v", err)
		}
	})
	defer halt()
	var id int64
	err = db.Write(ctx, func(ctx context.Context) error {
		var err error
		id, err = sched.Enqueue(ctx, kind, nil)
		return err
	})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	// Allowed poll: the job runs on the scheduler.
	deadline := time.Now().Add(extractWait)
	var row jobs.Row
	for {
		var found bool
		row, found, err = sched.Get(ctx, kind, id)
		if err != nil || !found {
			t.Fatalf("get job %d: found %v, %v", id, found, err)
		}
		if row.State == jobs.StateFailed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %d still %s after %s", id, row.State, extractWait)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(row.LastError, "https://git.example.test failed: [REDACTED:github_token]") {
		t.Errorf("stored error %q, want the URL scrubbed and the token redacted", row.LastError)
	}
	halt() // every log line is written
	for _, secret := range []string{ghToken, "example-pass", "acme/pay"} {
		if strings.Contains(row.LastError, secret) || strings.Contains(logs.String(), secret) {
			t.Errorf("the stored error or the logs hold %q", secret)
		}
	}
}
