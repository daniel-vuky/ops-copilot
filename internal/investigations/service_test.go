package investigations_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	invsqlite "github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	notifysqlite "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/sqlite"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// runT0 is the base time of the run service tests. It has a millisecond
// part, which survives the round trip through Unix ms.
var runT0 = time.Date(2026, 12, 18, 10, 0, 0, 250_000_000, time.UTC)

// unassignedProject is the built-in project migration 0006 inserts.
const unassignedProject = 1

// testConcurrency is the INVESTIGATION_CONCURRENCY of these tests.
const testConcurrency = 2

// runClock is a clock.Clock that moves only when a test sets it.
type runClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *runClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *runClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// logBuffer collects log output; the service may log from any goroutine.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lines returns the captured records, one decoded JSON object per line.
func (b *logBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(b.String()) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not one JSON object: %v", err)
		}
		out = append(out, rec)
	}
	return out
}

// queuedNotification is one call of fakeNotify.Queue.
type queuedNotification struct {
	n          notify.Notification
	recipients []string
	inWrite    bool
}

// fakeNotify is an investigations.NotificationQueue that records its calls.
// One that succeeds stores its notification through rows, in the caller's
// Write, so a delivery can refer to it; no send is stored. onQueue, when
// set, runs in each call for a notice to the admins.
type fakeNotify struct {
	rows    *notifysqlite.Store
	clock   *runClock
	onQueue func()

	mu       sync.Mutex
	err      error
	kindErrs map[string]error
	calls    []queuedNotification
}

// fail makes every later Queue return err; nil lets them pass again.
func (f *fakeNotify) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// failKind makes every later Queue of a notification of kind return err;
// nil lets them pass again.
func (f *fakeNotify) failKind(kind string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.kindErrs == nil {
		f.kindErrs = map[string]error{}
	}
	f.kindErrs[kind] = err
}

func (f *fakeNotify) Queue(ctx context.Context, n notify.Notification, recipients []string) (int64, error) {
	if f.onQueue != nil && n.Kind == notify.KindAdmin {
		f.onQueue()
	}
	f.mu.Lock()
	f.calls = append(f.calls, queuedNotification{n: n, recipients: recipients, inWrite: store.InWrite(ctx)})
	err := f.err
	if err == nil {
		err = f.kindErrs[n.Kind]
	}
	f.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return f.rows.InsertNotification(ctx, n, f.clock.Now())
}

func (f *fakeNotify) list() []queuedNotification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]queuedNotification(nil), f.calls...)
}

// ofKind returns the calls for a notification of kind, in order.
func (f *fakeNotify) ofKind(kind string) []queuedNotification {
	return slices.DeleteFunc(f.list(), func(q queuedNotification) bool { return q.n.Kind != kind })
}

// fakeProjects is an investigations.ProjectNames with one answer for
// every id.
type fakeProjects struct {
	mu         sync.Mutex
	name       string
	recipients []string
	err        error
	ids        []int64
	// inWrite says, for each call, whether it ran in a Write.
	inWrite []bool
}

// fail makes every later NameAndRecipients return err; nil lets them pass
// again.
func (p *fakeProjects) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

// reads returns, for each call, whether it ran in a Write.
func (p *fakeProjects) reads() []bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.inWrite)
}

func (p *fakeProjects) NameAndRecipients(ctx context.Context, id int64) (string, []string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ids = append(p.ids, id)
	p.inWrite = append(p.inWrite, store.InWrite(ctx))
	if p.err != nil {
		return "", nil, p.err
	}
	return p.name, p.recipients, nil
}

// stopCall is one call of recordingRunJobs.Stop, with the run as the
// reader pool saw it at that moment.
type stopCall struct {
	kind    string
	id      int64
	visible investigations.Run
}

// recordingRunJobs passes every call on to the scheduler and records the
// Stop calls. Stop reads the stopped run from the reader pool, so a test
// sees whether the stop request was committed before Stop ran.
type recordingRunJobs struct {
	inner *jobs.Scheduler
	runs  *invsqlite.Store
	// watchRun is the run Stop reads back.
	watchRun int64
	// cancelErr, when set, is what Cancel returns instead of cancelling.
	cancelErr error

	mu    sync.Mutex
	stops []stopCall
}

func (r *recordingRunJobs) Enqueue(ctx context.Context, kind string, payload []byte, opts ...jobs.EnqueueOption) (int64, error) {
	return r.inner.Enqueue(ctx, kind, payload, opts...)
}

func (r *recordingRunJobs) Cancel(ctx context.Context, kind string, id int64) error {
	if r.cancelErr != nil {
		return r.cancelErr
	}
	return r.inner.Cancel(ctx, kind, id)
}

func (r *recordingRunJobs) Stop(kind string, id int64) bool {
	var visible investigations.Run
	if r.watchRun != 0 {
		visible, _, _ = r.runs.GetRun(context.Background(), r.watchRun)
	}
	r.mu.Lock()
	r.stops = append(r.stops, stopCall{kind: kind, id: id, visible: visible})
	r.mu.Unlock()
	return r.inner.Stop(kind, id)
}

func (r *recordingRunJobs) stopCalls() []stopCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]stopCall(nil), r.stops...)
}

// runEnv is a RunService on a real database, job store and scheduler
// that is never run, with fake notifications and projects.
type runEnv struct {
	db       *platformsqlite.DB
	st       *invsqlite.Store
	jobStore *platformsqlite.JobStore
	sched    *jobs.Scheduler
	jobs     *recordingRunJobs
	notify   *fakeNotify
	projects *fakeProjects
	clock    *runClock
	logs     *logBuffer
	budget   investigations.Budget
	svc      *investigations.RunService
}

// newRunEnv opens a fresh database with the embedded migrations and wires
// a RunService on it, its kind registered on the scheduler.
func newRunEnv(t *testing.T) *runEnv {
	t.Helper()
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        t.TempDir(),
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	clk := &runClock{now: runT0}
	e := &runEnv{
		db:       db,
		st:       invsqlite.NewStore(db),
		jobStore: platformsqlite.NewJobStore(db),
		notify:   &fakeNotify{rows: notifysqlite.NewStore(db), clock: clk},
		projects: &fakeProjects{name: "Checkout", recipients: []string{"oncall@example.com", "lead@example.com"}},
		clock:    clk,
		logs:     &logBuffer{},
		budget:   investigations.Budget{Tokens: 200_000, Turns: 30, Time: 10 * time.Minute},
	}
	e.sched = jobs.New(e.jobStore, db, jobs.Options{Clock: e.clock, Logger: slog.New(slog.DiscardHandler)})
	e.jobs = &recordingRunJobs{inner: e.sched, runs: e.st}
	e.svc, err = investigations.NewRunService(e.deps())
	if err != nil {
		t.Fatalf("NewRunService: %v", err)
	}
	if err := e.sched.Register(e.svc.Kind()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return e
}

// deps returns the RunServiceDeps newRunEnv builds the service from.
func (e *runEnv) deps() investigations.RunServiceDeps {
	return investigations.RunServiceDeps{
		Investigations: e.st,
		Runs:           e.st,
		Deliveries:     e.st,
		Tx:             e.db,
		Jobs:           e.jobs,
		Notify:         e.notify,
		Channels:       []notify.ChannelTarget{emailTarget, chatTarget},
		Projects:       e.projects,
		Clock:          e.clock,
		Logger:         slog.New(slog.NewJSONHandler(e.logs, nil)),
		Model:          "claude-opus-5-5",
		Budget:         e.budget,
		Concurrency:    testConcurrency,
	}
}

// write runs fn in its own Write and fails the test on error.
func (e *runEnv) write(t *testing.T, fn func(ctx context.Context) error) {
	t.Helper()
	if err := e.db.Write(t.Context(), fn); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// newInv returns an investigation of the built-in project, source
// newrelic, with a dedupe key unique to name.
func newInv(name, title string) investigations.Investigation {
	return investigations.Investigation{
		ProjectID:   unassignedProject,
		Source:      "newrelic",
		DedupeKey:   dedupeKeyOf(name),
		Severity:    investigations.SeverityHigh,
		Title:       title,
		IncidentRef: "incident-" + name,
		OpenedAt:    runT0,
		LastEventAt: runT0,
	}
}

// dedupeKeyOf returns a dedupe key derived from name, shaped as ADR 0015
// §8 makes them.
func dedupeKeyOf(name string) string {
	sum := sha256.Sum256([]byte("newrelic\x00" + name))
	return hex.EncodeToString(sum[:])
}

// firingEvent returns a firing event at runT0 with a payload.
func firingEvent() investigations.Event {
	return investigations.Event{
		State:    investigations.StateFiring,
		Severity: investigations.SeverityHigh,
		At:       runT0,
		Payload:  []byte(`{"id":"x","state":"ACTIVATED"}`),
	}
}

// openInvestigation opens inv in its own Write, with no run, and returns
// it as opened (ID set) with its first event's id.
func (e *runEnv) openInvestigation(t *testing.T, inv investigations.Investigation) (investigations.Investigation, int64) {
	t.Helper()
	var eventID int64
	e.write(t, func(ctx context.Context) error {
		var err error
		inv.ID, eventID, err = e.st.Open(ctx, inv, firingEvent())
		return err
	})
	return inv, eventID
}

// openWithRun opens investigation name and queues its first run in the
// same Write, as ingest does, and returns both.
func (e *runEnv) openWithRun(t *testing.T, name, title string) (investigations.Investigation, investigations.Run) {
	t.Helper()
	inv := newInv(name, title)
	var run investigations.Run
	e.write(t, func(ctx context.Context) error {
		id, eventID, err := e.st.Open(ctx, inv, firingEvent())
		if err != nil {
			return err
		}
		inv.ID = id
		run, err = e.svc.QueueFirstRun(ctx, inv, eventID)
		return err
	})
	return inv, run
}

// mustRun reads run id from the reader pool.
func (e *runEnv) mustRun(t *testing.T, id int64) investigations.Run {
	t.Helper()
	r, ok, err := e.st.GetRun(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("GetRun(%d) = %v, %v", id, ok, err)
	}
	return r
}

// job reads job id of the run kind.
func (e *runEnv) job(t *testing.T, id int64) jobs.Row {
	t.Helper()
	row, ok, err := e.sched.Get(t.Context(), investigations.RunKind, id)
	if err != nil || !ok {
		t.Fatalf("job %d = %v, %v", id, ok, err)
	}
	return row
}

// claim marks job id running, as a claim of the dispatcher would, without
// running its handler.
func (e *runEnv) claim(t *testing.T, id int64) {
	t.Helper()
	e.write(t, func(ctx context.Context) error {
		ok, err := e.jobStore.MarkRunning(ctx, id, e.clock.Now())
		if err == nil && !ok {
			err = errors.New("job not claimed")
		}
		return err
	})
}

// hook runs the kind's OnFailed for job in its own Write and returns its
// error.
func (e *runEnv) hook(t *testing.T, job jobs.Job, reason jobs.Reason) error {
	t.Helper()
	return e.db.Write(t.Context(), func(ctx context.Context) error {
		return e.svc.Kind().OnFailed(ctx, job, reason, "")
	})
}

func TestNewRunServiceRefusesMissingDeps(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	tests := []struct {
		name   string
		change func(d *investigations.RunServiceDeps)
	}{
		{"nil investigations", func(d *investigations.RunServiceDeps) { d.Investigations = nil }},
		{"nil runs", func(d *investigations.RunServiceDeps) { d.Runs = nil }},
		{"nil deliveries", func(d *investigations.RunServiceDeps) { d.Deliveries = nil }},
		{"nil tx", func(d *investigations.RunServiceDeps) { d.Tx = nil }},
		{"nil jobs", func(d *investigations.RunServiceDeps) { d.Jobs = nil }},
		{"nil notify", func(d *investigations.RunServiceDeps) { d.Notify = nil }},
		{"nil projects", func(d *investigations.RunServiceDeps) { d.Projects = nil }},
		{"zero concurrency", func(d *investigations.RunServiceDeps) { d.Concurrency = 0 }},
		{"zero time budget", func(d *investigations.RunServiceDeps) { d.Budget.Time = 0 }},
		{"zero token budget", func(d *investigations.RunServiceDeps) { d.Budget.Tokens = 0 }},
		{"zero turn budget", func(d *investigations.RunServiceDeps) { d.Budget.Turns = 0 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d := e.deps()
			tt.change(&d)
			if svc, err := investigations.NewRunService(d); err == nil || svc != nil {
				t.Errorf("NewRunService = %v, %v; want nil and an error", svc, err)
			}
		})
	}
	d := e.deps()
	d.Clock, d.Logger = nil, nil
	if _, err := investigations.NewRunService(d); err != nil {
		t.Errorf("NewRunService without Clock and Logger: %v", err)
	}
}

func TestKindRegistration(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	k := e.svc.Kind()
	if k.Name != "investigation.run" || investigations.RunKind != "investigation.run" {
		t.Errorf("Name = %q, want investigation.run", k.Name)
	}
	if k.Concurrency != testConcurrency {
		t.Errorf("Concurrency = %d, want %d", k.Concurrency, testConcurrency)
	}
	if k.MaxWaiting != 20 || investigations.MaxWaitingRuns != 20 {
		t.Errorf("MaxWaiting = %d, want 20", k.MaxWaiting)
	}
	if k.Retry != nil || k.NoRetry {
		t.Errorf("Retry = %v, NoRetry = %v; want the default 3 attempts", k.Retry, k.NoRetry)
	}
	if want := e.budget.Time + 2*time.Minute; k.Timeout != want {
		t.Errorf("Timeout = %v, want %v", k.Timeout, want)
	}
	if k.OnFailed == nil || k.Handler == nil {
		t.Error("OnFailed or Handler is nil")
	}
	if k.Every != 0 {
		t.Errorf("Every = %v, want 0", k.Every)
	}
}

func TestOnFailedHook(t *testing.T) {
	t.Parallel()

	t.Run("cancelled", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		_, run := e.openWithRun(t, "hook-cancel", "Disk full")
		e.clock.set(runT0.Add(time.Minute))
		if err := e.hook(t, jobs.Job{ID: run.JobID, Kind: investigations.RunKind, Payload: e.job(t, run.JobID).Payload}, jobs.ReasonCancelled); err != nil {
			t.Fatalf("hook: %v", err)
		}
		got := e.mustRun(t, run.ID)
		if got.State != investigations.RunStopped || got.EndReason != "" ||
			got.FinishedAt == nil || !got.FinishedAt.Equal(runT0.Add(time.Minute)) {
			t.Errorf("run = %s %q finished %v, want stopped with no reason at +1m", got.State, got.EndReason, got.FinishedAt)
		}
	})

	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		_, run := e.openWithRun(t, "hook-failed", "Disk full")
		// The last attempt left the run investigating with a provisional
		// finding.
		e.write(t, func(ctx context.Context) error {
			if ok, err := e.st.Start(ctx, run.ID, runT0); err != nil || !ok {
				return errors.Join(err, errors.New("not started"))
			}
			return e.st.Record(ctx, run.ID, investigations.RunUpdate{SetFinding: true, Finding: "provisional finding"})
		})
		if err := e.hook(t, jobs.Job{ID: run.JobID, Kind: investigations.RunKind, Payload: e.job(t, run.JobID).Payload, Attempt: 3}, jobs.ReasonFailed); err != nil {
			t.Fatalf("hook: %v", err)
		}
		got := e.mustRun(t, run.ID)
		if got.State != investigations.RunFailed || got.EndReason != investigations.ReasonInvestigatorFailed || got.FinishedAt == nil {
			t.Errorf("run = %s %q finished %v, want failed investigator_failed", got.State, got.EndReason, got.FinishedAt)
		}
		// Only budget and stopped ends keep a partial finding (ADR 0024
		// §12.5).
		if got.Report != (investigations.Report{}) {
			t.Errorf("report = %+v, want every report column cleared", got.Report)
		}
	})

	t.Run("failed with a stop request", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		_, run := e.openWithRun(t, "hook-stop", "Disk full")
		e.write(t, func(ctx context.Context) error {
			return e.st.RequestStop(ctx, run.ID, "member@example.com", runT0)
		})
		if err := e.hook(t, jobs.Job{ID: run.JobID, Kind: investigations.RunKind, Payload: e.job(t, run.JobID).Payload}, jobs.ReasonFailed); err != nil {
			t.Fatalf("hook: %v", err)
		}
		got := e.mustRun(t, run.ID)
		if got.State != investigations.RunStopped || got.EndReason != "" || got.FinishedAt == nil {
			t.Errorf("run = %s %q, want stopped", got.State, got.EndReason)
		}
	})

	t.Run("final run unchanged", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		_, run := e.openWithRun(t, "hook-final", "Disk full")
		e.write(t, func(ctx context.Context) error {
			_, err := e.st.Finish(ctx, run.ID, investigations.Finish{
				State: investigations.RunReported, At: runT0,
				Report: &investigations.Report{Summary: "s", Finding: "f"},
			})
			return err
		})
		before := e.mustRun(t, run.ID)
		e.clock.set(runT0.Add(time.Hour))
		if err := e.hook(t, jobs.Job{ID: run.JobID, Kind: investigations.RunKind, Payload: e.job(t, run.JobID).Payload}, jobs.ReasonFailed); err != nil {
			t.Fatalf("hook: %v", err)
		}
		if got := e.mustRun(t, run.ID); got.State != before.State || got.EndReason != before.EndReason ||
			!got.FinishedAt.Equal(*before.FinishedAt) || got.Report != before.Report {
			t.Errorf("run = %+v, want unchanged %+v", got, before)
		}
	})

	t.Run("bad payload or missing run", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		_, run := e.openWithRun(t, "hook-bad", "Disk full")
		for _, payload := range []string{
			``, `{}`, `{"run_id":0}`, `{"run_id":-1}`, `{"run_id":"1"}`, `not json`,
			`{"run_id":1,"other":2}`, `{"run_id":1} {}`, `{"run_id":999999}`,
		} {
			if err := e.hook(t, jobs.Job{ID: run.JobID, Kind: investigations.RunKind, Payload: []byte(payload)}, jobs.ReasonFailed); err != nil {
				t.Errorf("hook(%q) = %v, want nil", payload, err)
			}
		}
		if got := e.mustRun(t, run.ID); got.State != investigations.RunQueued || got.FinishedAt != nil {
			t.Errorf("run = %s, want still queued", got.State)
		}
	})

	t.Run("logs nothing", func(t *testing.T) {
		t.Parallel()
		e := newRunEnv(t)
		_, run := e.openWithRun(t, "hook-quiet", "Disk full")
		_, run2 := e.openWithRun(t, "hook-quiet-2", "Disk full")
		before := e.logs.String()
		if err := e.hook(t, jobs.Job{ID: run.JobID, Kind: investigations.RunKind, Payload: e.job(t, run.JobID).Payload}, jobs.ReasonCancelled); err != nil {
			t.Fatalf("hook: %v", err)
		}
		if err := e.hook(t, jobs.Job{ID: run2.JobID, Kind: investigations.RunKind, Payload: e.job(t, run2.JobID).Payload}, jobs.ReasonFailed); err != nil {
			t.Fatalf("hook: %v", err)
		}
		if err := e.hook(t, jobs.Job{Kind: investigations.RunKind, Payload: []byte("junk")}, jobs.ReasonFailed); err != nil {
			t.Fatalf("hook: %v", err)
		}
		if after := e.logs.String(); after != before {
			t.Errorf("hook logged:\n%s", strings.TrimPrefix(after, before))
		}
	})
}

func TestResetAtStart(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	_, a := e.openWithRun(t, "reset-a", "Disk full")
	_, b := e.openWithRun(t, "reset-b", "Disk full")
	_, c := e.openWithRun(t, "reset-c", "Disk full")
	spend := investigations.Spend{Tokens: 1234, Turns: 3, Running: 4500 * time.Millisecond}
	e.write(t, func(ctx context.Context) error {
		for _, id := range []int64{a.ID, b.ID} {
			if ok, err := e.st.Start(ctx, id, runT0); err != nil || !ok {
				return errors.Join(err, errors.New("not started"))
			}
			if err := e.st.Record(ctx, id, investigations.RunUpdate{AddSpend: spend}); err != nil {
				return err
			}
		}
		return nil
	})
	before := len(e.logs.lines(t))

	if err := e.svc.ResetAtStart(t.Context()); err != nil {
		t.Fatalf("ResetAtStart: %v", err)
	}

	for _, id := range []int64{a.ID, b.ID} {
		got := e.mustRun(t, id)
		if got.State != investigations.RunQueued || got.Spend != spend {
			t.Errorf("run %d = %s spend %+v, want queued with spend %+v", id, got.State, got.Spend, spend)
		}
	}
	if got := e.mustRun(t, c.ID); got.State != investigations.RunQueued || got.Spend != (investigations.Spend{}) {
		t.Errorf("run %d = %s %+v, want queued untouched", c.ID, got.State, got.Spend)
	}
	lines := e.logs.lines(t)[before:]
	if len(lines) != 1 {
		t.Fatalf("got %d log lines, want 1: %v", len(lines), lines)
	}
	if lines[0]["count"] != float64(2) || lines[0]["level"] != "INFO" {
		t.Errorf("log line = %v, want info with count 2", lines[0])
	}
}
