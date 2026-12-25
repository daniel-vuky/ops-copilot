package jobs_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// lastStartedStore is a flakyStore that counts its LastStarted calls and
// fails them while fail is set.
type lastStartedStore struct {
	*flakyStore
	fail  atomic.Bool
	calls atomic.Int64
}

// LastStarted counts the call and fails while fail is set.
func (l *lastStartedStore) LastStarted(ctx context.Context) (time.Time, bool, error) {
	l.calls.Add(1)
	if l.fail.Load() {
		return time.Time{}, false, errInjected
	}
	return l.flakyStore.LastStarted(ctx)
}

// wantRunning checks the Running of s.Status; when says at which point of
// the test.
func wantRunning(t *testing.T, s *jobs.Scheduler, want bool, when string) {
	t.Helper()
	if got := s.Status().Running; got != want {
		t.Errorf("%s: Running = %v, want %v", when, got, want)
	}
}

// wantLastRun checks the LastRunAt of s.Status; a zero want means nil.
func wantLastRun(t *testing.T, s *jobs.Scheduler, want time.Time, when string) {
	t.Helper()
	got := s.Status().LastRunAt
	switch {
	case want.IsZero():
		if got != nil {
			t.Errorf("%s: LastRunAt = %v, want nil", when, *got)
		}
	case got == nil:
		t.Errorf("%s: LastRunAt = nil, want %v", when, want)
	case !got.Equal(want):
		t.Errorf("%s: LastRunAt = %v, want %v", when, *got, want)
	}
}

// tickEverySecond moves clk forward by d, one second and one tick at a
// time, as Run's loop does.
func tickEverySecond(t *testing.T, s *jobs.Scheduler, clk *fakeClock, d time.Duration) {
	t.Helper()
	for range int(d / time.Second) {
		clk.Advance(time.Second)
		tickAndWait(t, s)
	}
}

func TestStatusBeforeRecover(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	s := newScheduler(t, db, st, newFakeClock())
	register(t, s, jobs.Kind{Name: "work", Handler: noop})

	wantRunning(t, s, false, "before Recover")
	wantLastRun(t, s, time.Time{}, "before Recover")
}

// TestStatusRunning checks ADR 0031 decision 12: the end of Recover stands
// in for the first due read, and a read counts for 60 s.
func TestStatusRunning(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	clk := newFakeClock()
	s := newScheduler(t, db, st, clk)
	register(t, s, jobs.Kind{Name: "work", Handler: noop})
	mustRecover(t, s)

	wantRunning(t, s, true, "after Recover, no tick yet")
	clk.Advance(time.Minute)
	wantRunning(t, s, true, "60 s after Recover")
	clk.Advance(time.Second)
	wantRunning(t, s, false, "61 s after Recover, no due read")

	tickAndWait(t, s)
	wantRunning(t, s, true, "after a good tick")
	clk.Advance(61 * time.Second)
	wantRunning(t, s, false, "61 s after the last tick")
}

// TestStatusClockSetBack checks a due read far in the future of a clock
// that was set back does not count, so a dispatcher that stopped shows.
func TestStatusClockSetBack(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	clk := newFakeClock()
	s := newScheduler(t, db, st, clk)
	register(t, s, jobs.Kind{Name: "work", Handler: noop})
	mustRecover(t, s)

	clk.Advance(-time.Second)
	wantRunning(t, s, true, "clock set back by 1 s")
	clk.Advance(-time.Hour)
	wantRunning(t, s, false, "clock set back by an hour, no tick since")
	tickAndWait(t, s)
	wantRunning(t, s, true, "after a tick on the clock set back")
}

func TestStatusDueReadFails(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	clk := newFakeClock()
	s, fs, _ := newFlakyScheduler(t, db, st, clk)
	register(t, s, jobs.Kind{Name: "work", Handler: noop})
	mustRecover(t, s)

	fs.failDue.Store(true)
	tickAndWait(t, s)
	wantRunning(t, s, true, "after one failed due read")
	tickEverySecond(t, s, clk, 61*time.Second)
	wantRunning(t, s, false, "after 61 s of failed due reads")

	fs.failDue.Store(false)
	tickEverySecond(t, s, clk, 30*time.Second) // the longest backoff
	wantRunning(t, s, true, "after the due read succeeded")
}

// failClaims returns a recovered scheduler with one job of kind "work" whose
// claims fail until fs.failRunning is set to 0, and the job's id. The job
// has been due for a day, so it stays due when a test sets the clock back.
func failClaims(t *testing.T, clk *fakeClock) (*sqlite.DB, *jobs.Scheduler, *flakyStore, int64) {
	t.Helper()
	db, st := openStore(t)
	s, fs, _ := newFlakyScheduler(t, db, st, clk)
	register(t, s, jobs.Kind{Name: "work", Handler: noop})
	mustRecover(t, s)
	id := enqueue(t, db, s, "work", nil, jobs.RunAfter(testNow.Add(-24*time.Hour)))
	fs.failRunning.Store(1 << 20)
	return db, s, fs, id
}

// failThreeClaims ticks through three failing claims, 0, 1 and 3 s from
// now. The third one's backoff ends 4 s after it returns.
func failThreeClaims(t *testing.T, s *jobs.Scheduler, clk *fakeClock) {
	t.Helper()
	tickAndWait(t, s)
	clk.Advance(time.Second)
	tickAndWait(t, s)
	wantRunning(t, s, true, "after 2 failed claims")
	clk.Advance(2 * time.Second)
	tickAndWait(t, s)
	wantRunning(t, s, false, "after 3 failed claims")
}

// TestStatusClaimFails checks ADR 0031 decision 12 for a step that fails
// while the due read succeeds.
func TestStatusClaimFails(t *testing.T) {
	t.Parallel()

	t.Run("succeeds again", func(t *testing.T) {
		t.Parallel()
		clk := newFakeClock()
		_, s, fs, _ := failClaims(t, clk)
		failThreeClaims(t, s, clk)

		fs.failRunning.Store(0)
		clk.Advance(3 * time.Second)
		tickAndWait(t, s)
		wantRunning(t, s, false, "in the backoff of the third failure")
		clk.Advance(time.Second)
		tickAndWait(t, s)
		wantRunning(t, s, true, "after the claim succeeded")
	})

	t.Run("each try waits 30 s for the writer", func(t *testing.T) {
		t.Parallel()
		clk := newFakeClock()
		_, s, fs, _ := failClaims(t, clk)
		failThreeClaims(t, s, clk)
		tickEverySecond(t, s, clk, 60*time.Second) // up to the longest backoff
		wantRunning(t, s, false, "at the longest backoff")
		clk.Advance(30 * time.Second)

		tries := 0
		fs.onRunning = func() { // inside the claim's Write
			tries++
			for range 30 {
				clk.Advance(time.Second)
				wantRunning(t, s, false, "while a claim waits")
			}
		}
		for range 5 {
			tickAndWait(t, s) // fails 30 s later
			wantRunning(t, s, false, "after a claim that took 30 s to fail")
			for range 31 {
				clk.Advance(time.Second)
				wantRunning(t, s, false, "between two claims 61 s apart")
			}
		}
		if tries != 5 {
			t.Errorf("claims = %d, want 5, one a round", tries)
		}
	})

	t.Run("clock set back", func(t *testing.T) {
		t.Parallel()
		clk := newFakeClock()
		db, s, fs, id := failClaims(t, clk)
		failThreeClaims(t, s, clk)

		// Stalled until a tick, because the last due read is now an hour
		// ahead. That tick tries the claim again: its backoff has run out.
		clk.Advance(-time.Hour)
		wantRunning(t, s, false, "clock set back, before the next try")
		tries := 0
		fs.onRunning = func() { tries++ }
		tickAndWait(t, s)
		if tries != 1 {
			t.Fatalf("claims on the clock set back = %d, want 1", tries)
		}
		wantRunning(t, s, false, "after the claim failed again")

		// That failure's backoff, 8 s, runs on the new clock.
		write(t, db, func(ctx context.Context) error { return s.Cancel(ctx, "work", id) })
		tickEverySecond(t, s, clk, 67*time.Second)
		wantRunning(t, s, false, "59 s after the new backoff's end")
		tickEverySecond(t, s, clk, time.Second)
		wantRunning(t, s, true, "60 s after the new backoff's end")
	})

	t.Run("clock set back, work not due", func(t *testing.T) {
		t.Parallel()
		clk := newFakeClock()
		_, s, fs, _ := failClaims(t, clk)
		failThreeClaims(t, s, clk)

		// The job is due an hour from now on the new clock, so no claim is
		// tried, and the old backoff's end, 25 h ahead, does not count.
		clk.Advance(-25 * time.Hour)
		tries := 0
		fs.onRunning = func() { tries++ }
		tickAndWait(t, s)
		wantRunning(t, s, true, "after one tick on the clock set back")
		for range 61 {
			tickEverySecond(t, s, clk, time.Second)
			wantRunning(t, s, true, "while the job is not due")
		}
		if tries != 0 {
			t.Errorf("claims while the job is not due = %d, want 0", tries)
		}
	})

	t.Run("work goes away", func(t *testing.T) {
		t.Parallel()
		clk := newFakeClock()
		db, s, _, id := failClaims(t, clk)
		failThreeClaims(t, s, clk)

		write(t, db, func(ctx context.Context) error { return s.Cancel(ctx, "work", id) })
		tickEverySecond(t, s, clk, 63*time.Second)
		wantRunning(t, s, false, "59 s after the backoff's end")
		tickEverySecond(t, s, clk, time.Second)
		wantRunning(t, s, true, "60 s after the backoff's end")
	})
}

func TestStatusPeriodInsertAndSweepFail(t *testing.T) {
	t.Parallel()

	t.Run("period insert", func(t *testing.T) {
		t.Parallel()
		db, st := openStore(t)
		clk := newFakeClock()
		tx := &failingWriteTx{Transactor: db}
		s, _ := newLoggedSchedulerTx(t, st, tx, clk)
		register(t, s, jobs.Kind{Name: "hourly", Every: time.Hour, Handler: noop})
		mustRecover(t, s)

		tx.fail.Store(true)
		tickAndWait(t, s)
		tickEverySecond(t, s, clk, time.Second)
		wantRunning(t, s, true, "after 2 failed inserts")
		tickEverySecond(t, s, clk, 2*time.Second)
		wantRunning(t, s, false, "after 3 failed inserts")

		tx.fail.Store(false)
		tickEverySecond(t, s, clk, 4*time.Second)
		wantRunning(t, s, true, "after the insert succeeded")
	})

	t.Run("sweep", func(t *testing.T) {
		t.Parallel()
		db, st := openStore(t)
		clk := newFakeClock()
		s, fs, _ := newFlakyScheduler(t, db, st, clk)
		register(t, s, jobs.Kind{Name: "work", Handler: noop})
		mustRecover(t, s)

		fs.failRunningIDs.Store(true)
		tickEverySecond(t, s, clk, 61*time.Second) // sweeps at 60 and 61 s
		wantRunning(t, s, true, "after 2 failed sweeps")
		tickEverySecond(t, s, clk, 2*time.Second)
		wantRunning(t, s, false, "after 3 failed sweeps")

		fs.failRunningIDs.Store(false)
		tickEverySecond(t, s, clk, 4*time.Second)
		wantRunning(t, s, true, "after the sweep succeeded")
	})
}

func TestStatusLastRun(t *testing.T) {
	t.Parallel()

	t.Run("follows claims and survives a restart", func(t *testing.T) {
		t.Parallel()
		db, st := openStore(t)
		clk := newFakeClock()
		s, fs, _ := newFlakyScheduler(t, db, st, clk)
		register(t, s, jobs.Kind{Name: "work", Handler: noop})
		mustRecover(t, s)
		wantLastRun(t, s, time.Time{}, "empty table")

		clk.Advance(time.Minute)
		first := clk.Now()
		enqueue(t, db, s, "work", nil)
		tickAndWait(t, s)
		wantLastRun(t, s, first, "after a job started")

		// The caller gets its own copy.
		*s.Status().LastRunAt = testNow.Add(-time.Hour)
		wantLastRun(t, s, first, "after a caller changed its copy")

		// A claim that rolls back starts no job.
		clk.Advance(time.Minute)
		enqueue(t, db, s, "work", nil)
		fs.failRunning.Store(1)
		tickAndWait(t, s)
		wantLastRun(t, s, first, "after a claim that rolled back")

		clk.Advance(time.Minute)
		second := clk.Now()
		tickAndWait(t, s)
		wantLastRun(t, s, second, "after the claim was tried again")

		clk.Advance(time.Hour)
		restarted := newScheduler(t, db, st, clk)
		register(t, restarted, jobs.Kind{Name: "work", Handler: noop})
		mustRecover(t, restarted)
		wantLastRun(t, restarted, second, "after a restart")
	})

	t.Run("read once, in Recover", func(t *testing.T) {
		t.Parallel()
		db, st := openStore(t)
		ls := &lastStartedStore{flakyStore: newFlakyStore(st)}
		s := jobs.New(ls, db, jobs.Options{Clock: newFakeClock(), Logger: discard()})
		register(t, s, jobs.Kind{Name: "work", Handler: noop})

		ls.fail.Store(true)
		err := s.Recover(t.Context())
		if !errors.Is(err, errInjected) || !strings.HasPrefix(err.Error(), "jobs: recover: ") {
			t.Fatalf("Recover with a failing LastStarted = %v, want jobs: recover: the store error", err)
		}
		wantRunning(t, s, false, "after a failed Recover")

		ls.fail.Store(false)
		ls.calls.Store(0)
		mustRecover(t, s)
		tickAndWait(t, s)
		wantRunning(t, s, true, "after Recover succeeded")
		if n := ls.calls.Load(); n != 1 {
			t.Errorf("LastStarted calls = %d, want 1", n)
		}
	})
}

// TestStatusConcurrent calls Status while jobs are claimed and run.
func TestStatusConcurrent(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	clk := newFakeClock()
	s := newScheduler(t, db, st, clk)
	var ran atomic.Int64
	register(t, s, jobs.Kind{Name: "work", Concurrency: 2, Handler: func(context.Context, jobs.Job) error {
		s.Status() // a handler may ask too
		ran.Add(1)
		return nil
	}})
	mustRecover(t, s)
	const n = 20
	for range n {
		enqueue(t, db, s, "work", nil)
	}

	stop := startTickers(t, s, 2)
	within(t, "Status during ticks", func() {
		for ran.Load() < n {
			if !s.Status().Running {
				t.Error("Running = false while ticks succeed, want true")
				return
			}
		}
	})
	stop()
	s.WaitJobsForTest()
	wantLastRun(t, s, testNow, "after every job ran")
}
