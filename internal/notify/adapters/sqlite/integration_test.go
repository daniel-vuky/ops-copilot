package sqlite

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// These tests run the notify.send kind on the real scheduler, job store
// and notify store, on one database with the embedded migrations (ADR
// 0017 decision 12): the retry delays the scheduler applies, and the
// states the handler and the OnFailed hook leave.

// pollFor bounds each wait for the scheduler; its tick runs every second.
const pollFor = 3 * time.Second

// retryText is the error text of the fake notifier's retryable failure.
const retryText = "chat: request failed: status 503"

// fakeClock is a clock.Clock that moves only when a test advances it.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeNotifier is a Chat notifier that answers each attempt from a
// script: the i-th Send returns script[i], nil once the script runs out.
type fakeNotifier struct {
	script []error

	mu    sync.Mutex
	calls int
}

func (n *fakeNotifier) Channel() notify.Channel { return notify.Chat }

func (n *fakeNotifier) Target() string { return "space test" }

func (n *fakeNotifier) Send(context.Context, notify.Delivery) ([]notify.Refusal, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	i := n.calls
	n.calls++
	if i < len(n.script) {
		return nil, n.script[i]
	}
	return nil, nil
}

func (n *fakeNotifier) Calls() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.calls
}

// recordingJobs passes Enqueue on to the scheduler and keeps the job ids.
type recordingJobs struct {
	inner *jobs.Scheduler

	mu  sync.Mutex
	ids []int64
}

func (r *recordingJobs) Enqueue(ctx context.Context, kind string, payload []byte,
	opts ...jobs.EnqueueOption,
) (int64, error) {
	id, err := r.inner.Enqueue(ctx, kind, payload, opts...)
	if err == nil {
		r.mu.Lock()
		r.ids = append(r.ids, id)
		r.mu.Unlock()
	}
	return id, err
}

func (r *recordingJobs) only(t *testing.T) int64 {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ids) != 1 {
		t.Fatalf("enqueued %d jobs, want 1", len(r.ids))
	}
	return r.ids[0]
}

// integration is a notify Service whose notify.send kind runs on a real
// scheduler.
type integration struct {
	st       *Store
	clk      *fakeClock
	sched    *jobs.Scheduler
	jobs     *recordingJobs
	notifier *fakeNotifier
	svc      *notify.Service
}

// newIntegration wires the service on a fresh database, registers the
// send kind, recovers, and runs the scheduler until the test ends.
func newIntegration(t *testing.T, script []error) *integration {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	db, st := openStore(t) // platformsqlite.Open with the embedded migrations
	clk := &fakeClock{now: testNow}
	sched := jobs.New(platformsqlite.NewJobStore(db), db, jobs.Options{Clock: clk, Logger: logger})
	e := &integration{
		st:       st,
		clk:      clk,
		sched:    sched,
		jobs:     &recordingJobs{inner: sched},
		notifier: &fakeNotifier{script: script},
	}
	svc, err := notify.NewService(notify.ServiceDeps{
		Repo:         st,
		Tx:           db,
		Clock:        clk,
		Jobs:         e.jobs,
		Notifiers:    []notify.Notifier{e.notifier},
		ReceivesMail: func(string) bool { return true },
		PublicURL:    "https://ops.example.com",
		Logger:       logger,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	e.svc = svc
	if err := sched.Register(svc.SendKind()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := sched.Recover(t.Context()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()
	// Registered after openStore's Close, so it runs first.
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return e
}

// queueTest queues the Chat test send and returns its send and job ids.
func (e *integration) queueTest(t *testing.T) (sendID, jobID int64) {
	t.Helper()
	sendID, err := e.svc.QueueTest(t.Context(), notify.Chat, "admin@example.com")
	if err != nil {
		t.Fatalf("QueueTest: %v", err)
	}
	return sendID, e.jobs.only(t)
}

// waitJob polls job id until done reports true, for up to pollFor, and
// returns the row.
func (e *integration) waitJob(t *testing.T, id int64, what string, done func(jobs.Row) bool) jobs.Row {
	t.Helper()
	deadline := time.Now().Add(pollFor)
	for {
		row, found, err := e.sched.Get(t.Context(), notify.SendKindName, id)
		if err != nil {
			t.Fatalf("Get(%d): %v", id, err)
		}
		if found && done(row) {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %d: not %s after %v; row = %+v", id, what, pollFor, row)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// send returns the stored send id.
func (e *integration) send(t *testing.T, id int64) notify.Send {
	t.Helper()
	return load(t, e.st, id).Send
}

func retryable() error { return &notify.SendError{Text: retryText} }

func TestIntegrationRetriesThenFails(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real scheduler for several seconds")
	}
	t.Parallel()
	e := newIntegration(t, []error{retryable(), retryable(), retryable(), retryable()})
	sendID, jobID := e.queueTest(t)

	for i, delay := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute} {
		attempt := i + 1
		row := e.waitJob(t, jobID, "queued for a retry", func(r jobs.Row) bool {
			return r.State == jobs.StateQueued && r.Attempts == attempt
		})
		if want := e.clk.Now().Add(delay); !row.RunAfter.Equal(want) {
			t.Fatalf("after attempt %d: run after = %v, want %v", attempt, row.RunAfter, want)
		}
		s := e.send(t, sendID)
		if s.State != notify.StateRetrying || s.Attempts != attempt || s.LastError != retryText || s.FinishedAt != nil {
			t.Fatalf("after attempt %d: send = %+v, want retrying with attempt %d", attempt, s, attempt)
		}
		e.clk.Advance(delay)
	}

	row := e.waitJob(t, jobID, "failed", func(r jobs.Row) bool { return r.State == jobs.StateFailed })
	if row.Attempts != 4 {
		t.Errorf("job attempts = %d, want 4", row.Attempts)
	}
	s := e.send(t, sendID)
	if s.State != notify.StateFailed || s.Attempts != 4 || s.LastError != retryText ||
		s.FinishedAt == nil || !s.FinishedAt.Equal(e.clk.Now()) {
		t.Errorf("send = %+v, want failed with 4 attempts, finished at %v", s, e.clk.Now())
	}
	if got := e.notifier.Calls(); got != 4 {
		t.Errorf("Send calls = %d, want 4", got)
	}
}

func TestIntegrationSucceedsOnTheSecondAttempt(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real scheduler for several seconds")
	}
	t.Parallel()
	e := newIntegration(t, []error{retryable()})
	sendID, jobID := e.queueTest(t)

	row := e.waitJob(t, jobID, "queued for a retry", func(r jobs.Row) bool {
		return r.State == jobs.StateQueued && r.Attempts == 1
	})
	if want := e.clk.Now().Add(time.Minute); !row.RunAfter.Equal(want) {
		t.Fatalf("after attempt 1: run after = %v, want %v", row.RunAfter, want)
	}
	if s := e.send(t, sendID); s.State != notify.StateRetrying || s.Attempts != 1 {
		t.Fatalf("after attempt 1: send = %+v, want retrying with attempt 1", s)
	}
	e.clk.Advance(time.Minute)

	row = e.waitJob(t, jobID, "succeeded", func(r jobs.Row) bool { return r.State == jobs.StateSucceeded })
	if row.Attempts != 2 {
		t.Errorf("job attempts = %d, want 2", row.Attempts)
	}
	s := e.send(t, sendID)
	if s.State != notify.StateSent || s.Attempts != 2 || s.FinishedAt == nil || !s.FinishedAt.Equal(e.clk.Now()) {
		t.Errorf("send = %+v, want sent with 2 attempts, finished at %v", s, e.clk.Now())
	}
	if got := e.notifier.Calls(); got != 2 {
		t.Errorf("Send calls = %d, want 2", got)
	}
}
