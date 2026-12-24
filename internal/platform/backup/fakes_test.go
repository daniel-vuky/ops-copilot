package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// fakeDataDir is the made-up DATA_DIR the fake's Begin builds paths under.
const fakeDataDir = "/data.example.test"

// fakeFiles is a stateful in-memory Files. Every call, and every call of
// the fakeSnapshotter that shares it, is appended to calls. An injected
// error is looked up by the call's log text ("RemoveDir(x)"), then by the
// method and its 1-based call number ("ListBackups#3"), then by the method
// alone ("Retire").
type fakeFiles struct {
	entries map[string]Entry
	snaps   []string
	free    int64
	live    int64
	links   []int             // counts LinkUploads returns, in order; 0 once drained
	linkCtx []context.Context // the ctx of each LinkUploads call
	fail    map[string]error
	calls   []string
	counts  map[string]int
}

// newFakeFiles returns a fake holding entries, with free 100 and live 10.
func newFakeFiles(entries ...Entry) *fakeFiles {
	f := &fakeFiles{
		entries: map[string]Entry{},
		free:    100,
		live:    10,
		fail:    map[string]error{},
		counts:  map[string]int{},
	}
	for _, e := range entries {
		f.entries[e.Name] = e
	}
	return f
}

// record logs a call and returns its injected error, if any.
func (f *fakeFiles) record(method, arg string) error {
	call := method
	if arg != "" {
		call = method + "(" + arg + ")"
	}
	f.calls = append(f.calls, call)
	f.counts[method]++
	if err, ok := f.fail[call]; ok {
		return err
	}
	if err, ok := f.fail[method+"#"+strconv.Itoa(f.counts[method])]; ok {
		return err
	}
	return f.fail[method]
}

func (f *fakeFiles) ListBackups() ([]Entry, error) {
	if err := f.record("ListBackups", ""); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(f.entries))
	for n := range f.entries {
		names = append(names, n)
	}
	slices.Sort(names)
	out := make([]Entry, 0, len(names))
	for _, n := range names {
		out = append(out, f.entries[n])
	}
	return out, nil
}

func (f *fakeFiles) RemoveDir(name string) error {
	if err := f.record("RemoveDir", name); err != nil {
		return err
	}
	delete(f.entries, name)
	return nil
}

func (f *fakeFiles) Retire(name string) error {
	if err := f.record("Retire", name); err != nil {
		return err
	}
	delete(f.entries, name)
	return nil
}

func (f *fakeFiles) ListSnapshots() ([]string, error) {
	if err := f.record("ListSnapshots", ""); err != nil {
		return nil, err
	}
	return slices.Clone(f.snaps), nil
}

func (f *fakeFiles) RemoveSnapshot(name string) error {
	if err := f.record("RemoveSnapshot", name); err != nil {
		return err
	}
	f.snaps = slices.DeleteFunc(f.snaps, func(s string) bool { return s == name })
	return nil
}

func (f *fakeFiles) FreeBytes() (int64, error) {
	if err := f.record("FreeBytes", ""); err != nil {
		return 0, err
	}
	return f.free, nil
}

func (f *fakeFiles) LiveBytes() (int64, error) {
	if err := f.record("LiveBytes", ""); err != nil {
		return 0, err
	}
	return f.live, nil
}

func (f *fakeFiles) Begin(name string) (string, error) {
	if err := f.record("Begin", name); err != nil {
		return "", err
	}
	f.entries[name+TmpSuffix] = Entry{Name: name + TmpSuffix, Dir: true}
	return fakeDBPath(name), nil
}

func (f *fakeFiles) LinkUploads(ctx context.Context, name string) (int, error) {
	f.linkCtx = append(f.linkCtx, ctx)
	if err := f.record("LinkUploads", name); err != nil {
		return 0, err
	}
	if len(f.links) == 0 {
		return 0, nil
	}
	n := f.links[0]
	f.links = f.links[1:]
	return n, nil
}

func (f *fakeFiles) Finish(name string) error {
	if err := f.record("Finish", name); err != nil {
		return err
	}
	delete(f.entries, name+TmpSuffix)
	f.entries[name] = Entry{Name: name, Dir: true, Complete: true}
	return nil
}

func (f *fakeFiles) SyncBackups() error {
	return f.record("SyncBackups", "")
}

// count returns how many recorded calls equal call.
func (f *fakeFiles) count(call string) int {
	n := 0
	for _, c := range f.calls {
		if c == call {
			n++
		}
	}
	return n
}

// has reports whether a recorded call starts with prefix.
func (f *fakeFiles) has(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// index returns the position of the first recorded call equal to call, or
// -1.
func (f *fakeFiles) index(call string) int {
	return slices.Index(f.calls, call)
}

// fakeDBPath is the path the fake's Begin returns for name.
func fakeDBPath(name string) string {
	return fakeDataDir + "/backups/" + name + TmpSuffix + "/ops-copilot.db"
}

// fakeSnapshotter records its call on the fakeFiles log and returns size
// or err.
type fakeSnapshotter struct {
	files *fakeFiles
	size  int64
	err   error
	path  string
	ctx   context.Context
}

func (s *fakeSnapshotter) Snapshot(ctx context.Context, path string) (int64, error) {
	s.files.calls = append(s.files.calls, "Snapshot("+path+")")
	s.path, s.ctx = path, ctx
	if s.err != nil {
		return 0, s.err
	}
	return s.size, nil
}

// fixedClock is a Clock that always returns its time.
type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

// Test times: the period start of the run's own backup, its name, and the
// clock one minute later.
var (
	period    = time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)
	ownName   = "20261219T200000Z"
	clockTime = period.Add(time.Minute)
)

// testEnv is a Service on fakes, with its log.
type testEnv struct {
	svc   *Service
	files *fakeFiles
	snap  *fakeSnapshotter
	logs  *bytes.Buffer
}

// newEnv returns a Service on f with the clock at now.
func newEnv(t *testing.T, f *fakeFiles, now time.Time) *testEnv {
	t.Helper()
	snap := &fakeSnapshotter{files: f, size: 4096}
	logs := &bytes.Buffer{}
	svc, err := New(Deps{
		Snapshots: snap,
		Files:     f,
		Clock:     fixedClock(now),
		Location:  time.UTC,
		Logger:    slog.New(slog.NewJSONHandler(logs, nil)),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return &testEnv{svc: svc, files: f, snap: snap, logs: logs}
}

// jobAt returns an attempt of the backup job for the period starting at p.
func jobAt(p time.Time) jobs.Job {
	return jobs.Job{ID: 1, Kind: KindBackup, Attempt: 1, MaxAttempts: 3, PeriodAt: &p}
}

// logLines returns the decoded log lines whose msg is msg.
func (e *testEnv) logLines(t *testing.T, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(e.logs.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if m["msg"] == msg {
			out = append(out, m)
		}
	}
	return out
}
