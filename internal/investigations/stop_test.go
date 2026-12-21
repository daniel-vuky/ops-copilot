package investigations_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

const (
	stopper      = "stopper@example.com"
	laterStopper = "later@example.com"
)

func TestStopQueuedRun(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv, run := e.openWithRun(t, "stop-queued", "Disk full")
	e.clock.set(runT0.Add(time.Minute))

	got, err := e.svc.Stop(t.Context(), inv.ID, run.Number, stopper)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	at := runT0.Add(time.Minute)
	if got.ID != run.ID || got.State != investigations.RunStopped || got.StoppedBy != stopper ||
		got.StopRequestedAt == nil || !got.StopRequestedAt.Equal(at) ||
		got.FinishedAt == nil || !got.FinishedAt.Equal(at) || got.EndReason != "" {
		t.Errorf("run = %+v, want stopped by %s at %v", got, stopper, at)
	}
	if stored := e.mustRun(t, run.ID); stored.State != investigations.RunStopped || stored.StoppedBy != stopper {
		t.Errorf("stored run = %s by %q, want stopped by %s", stored.State, stored.StoppedBy, stopper)
	}
	if row := e.job(t, run.JobID); row.State != jobs.StateCancelled {
		t.Errorf("job = %s, want cancelled", row.State)
	}
	if s := e.jobs.stopCalls(); len(s) != 0 {
		t.Errorf("Stop calls = %+v, want none", s)
	}
}

func TestStopRunningRun(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv, run := e.openWithRun(t, "stop-running", "Disk full")
	e.claim(t, run.JobID)
	e.write(t, func(ctx context.Context) error {
		_, err := e.st.Start(ctx, run.ID, runT0)
		return err
	})
	e.jobs.watchRun = run.ID

	got, err := e.svc.Stop(t.Context(), inv.ID, run.Number, stopper)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got.State != investigations.RunInvestigating || got.StoppedBy != stopper ||
		got.StopRequestedAt == nil || got.FinishedAt != nil {
		t.Errorf("run = %+v, want investigating with the stop request recorded", got)
	}
	calls := e.jobs.stopCalls()
	if len(calls) != 1 || calls[0].kind != investigations.RunKind || calls[0].id != run.JobID {
		t.Fatalf("Stop calls = %+v, want one for job %d", calls, run.JobID)
	}
	if v := calls[0].visible; v.StopRequestedAt == nil || v.StoppedBy != stopper {
		t.Errorf("run seen by the readers at Stop = %+v, want the stop request committed", v)
	}
	if row := e.job(t, run.JobID); row.State != jobs.StateRunning {
		t.Errorf("job = %s, want still running", row.State)
	}
}

func TestStopRetryQueuedRun(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv, run := e.openWithRun(t, "stop-retry", "Disk full")
	// The run shows investigating while its job waits for a retry.
	e.write(t, func(ctx context.Context) error {
		_, err := e.st.Start(ctx, run.ID, runT0)
		return err
	})

	got, err := e.svc.Stop(t.Context(), inv.ID, run.Number, stopper)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got.State != investigations.RunStopped || got.StoppedBy != stopper || got.FinishedAt == nil {
		t.Errorf("run = %+v, want stopped", got)
	}
	if row := e.job(t, run.JobID); row.State != jobs.StateCancelled {
		t.Errorf("job = %s, want cancelled", row.State)
	}
	if s := e.jobs.stopCalls(); len(s) != 0 {
		t.Errorf("Stop calls = %+v, want none", s)
	}
}

func TestStopFinalRun(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv, run := e.openWithRun(t, "stop-final", "Disk full")
	e.write(t, func(ctx context.Context) error {
		_, err := e.st.Finish(ctx, run.ID, investigations.Finish{
			State: investigations.RunFailed, Reason: investigations.ReasonInvestigatorOff, At: runT0,
		})
		return err
	})

	if _, err := e.svc.Stop(t.Context(), inv.ID, run.Number, stopper); !errors.Is(err, investigations.ErrConflict) {
		t.Errorf("Stop = %v, want ErrConflict", err)
	}
	if got := e.mustRun(t, run.ID); got.StoppedBy != "" || got.StopRequestedAt != nil || got.State != investigations.RunFailed {
		t.Errorf("run = %+v, want unchanged", got)
	}
}

func TestStopUnknown(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv, _ := e.openWithRun(t, "stop-unknown", "Disk full")
	if _, err := e.svc.Stop(t.Context(), 987654, 1, stopper); !errors.Is(err, investigations.ErrNotFound) {
		t.Errorf("Stop of an unknown investigation = %v, want ErrNotFound", err)
	}
	if _, err := e.svc.Stop(t.Context(), inv.ID, 2, stopper); !errors.Is(err, investigations.ErrNotFound) {
		t.Errorf("Stop of an unknown number = %v, want ErrNotFound", err)
	}
}

func TestStopTwiceKeepsFirstEmail(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv, run := e.openWithRun(t, "stop-twice", "Disk full")
	e.claim(t, run.JobID) // running, so the first stop leaves the run open
	e.clock.set(runT0.Add(time.Minute))
	if _, err := e.svc.Stop(t.Context(), inv.ID, run.Number, stopper); err != nil {
		t.Fatalf("first Stop: %v", err)
	}
	e.clock.set(runT0.Add(2 * time.Minute))
	got, err := e.svc.Stop(t.Context(), inv.ID, run.Number, laterStopper)
	if err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if got.StoppedBy != stopper || got.StopRequestedAt == nil || !got.StopRequestedAt.Equal(runT0.Add(time.Minute)) {
		t.Errorf("run = %+v, want the first request kept", got)
	}
	if n := len(e.jobs.stopCalls()); n != 2 {
		t.Errorf("Stop calls = %d, want 2", n)
	}
}

func TestStopNoEmail(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv, run := e.openWithRun(t, "stop-noemail", "Disk full")
	if _, err := e.svc.Stop(t.Context(), inv.ID, run.Number, ""); err == nil {
		t.Error("Stop with no email = nil, want an error")
	}
	if got := e.mustRun(t, run.ID); got.State != investigations.RunQueued || got.StopRequestedAt != nil {
		t.Errorf("run = %+v, want unchanged", got)
	}
}

func TestStopRunWithoutJob(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv, eventID := e.openInvestigation(t, newInv("stop-nojob", "Disk full"))
	var run investigations.Run
	e.write(t, func(ctx context.Context) error {
		var err error
		run, err = e.st.InsertRun(ctx, investigations.NewRun{
			InvestigationID: inv.ID, AlertEventID: eventID, Origin: investigations.OriginAlert, At: runT0,
		})
		return err
	})
	if run.JobID != 0 || run.State != investigations.RunQueued {
		t.Fatalf("run = %+v, want queued with no job", run)
	}
	e.clock.set(runT0.Add(time.Minute))

	got, err := e.svc.Stop(t.Context(), inv.ID, run.Number, stopper)
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	at := runT0.Add(time.Minute)
	if got.State != investigations.RunStopped || got.StoppedBy != stopper || got.StopRequestedAt == nil ||
		!got.StopRequestedAt.Equal(at) || got.FinishedAt == nil || !got.FinishedAt.Equal(at) {
		t.Errorf("run = %+v, want stopped by %s at %v", got, stopper, at)
	}
	if stored := e.mustRun(t, run.ID); stored.State != investigations.RunStopped {
		t.Errorf("stored run = %s, want stopped", stored.State)
	}
	if s := e.jobs.stopCalls(); len(s) != 0 {
		t.Errorf("Stop calls = %+v, want none", s)
	}
	if _, err := e.svc.Rerun(t.Context(), inv.ID, stopper); err != nil {
		t.Errorf("Rerun after the stop = %v, want a new run", err)
	}
}

func TestStopCancelFailureRollsBack(t *testing.T) {
	t.Parallel()
	e := newRunEnv(t)
	inv, run := e.openWithRun(t, "stop-cancelfail", "Disk full")
	e.jobs.cancelErr = errors.New("jobs: cancel \"investigation.run\" job 1: failure hook: disk I/O error")

	_, err := e.svc.Stop(t.Context(), inv.ID, run.Number, stopper)
	if err == nil {
		t.Fatal("Stop = nil, want the cancel error")
	}
	if errors.Is(err, investigations.ErrNotFound) || errors.Is(err, investigations.ErrConflict) {
		t.Errorf("Stop = %v, want neither ErrNotFound nor ErrConflict", err)
	}
	if strings.Contains(err.Error(), stopper) {
		t.Errorf("error %q holds the email", err)
	}
	if got := e.mustRun(t, run.ID); got.State != investigations.RunQueued || got.StoppedBy != "" ||
		got.StopRequestedAt != nil || got.FinishedAt != nil {
		t.Errorf("run = %+v, want unchanged", got)
	}
	if row := e.job(t, run.JobID); row.State != jobs.StateQueued {
		t.Errorf("job = %s, want still queued", row.State)
	}
	if s := e.jobs.stopCalls(); len(s) != 0 {
		t.Errorf("Stop calls = %+v, want none", s)
	}
}
