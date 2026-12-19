package investigations

import (
	"context"
	"errors"
	"fmt"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// Stop asks to stop run number of investigation investigationID for the
// member email (ADR 0024 §10). In one Write it checks that the run exists
// (else ErrNotFound) and is queued or investigating (else ErrConflict),
// records the stop request when none is recorded yet, and cancels the
// run's job, whose hook makes the run stopped in the same Write. When the
// job is running, Cancel refuses, and the job is stopped after the Write
// commits. It returns the run as the Write left it.
func (s *RunService) Stop(ctx context.Context, investigationID int64, number int, email string) (Run, error) {
	if email == "" {
		return Run{}, errors.New("investigations: stop run: no member email")
	}
	var (
		run     Run
		stopJob int64
	)
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		stopJob = 0
		r, found, err := s.runs.RunByNumber(ctx, investigationID, number)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		if r.State != RunQueued && r.State != RunInvestigating {
			return ErrConflict
		}
		if err := s.runs.RequestStop(ctx, r.ID, email, s.clock.Now()); err != nil {
			return err
		}
		cancelled := false
		if r.JobID != 0 {
			err := s.jobs.Cancel(ctx, RunKind, r.JobID)
			switch {
			case errors.Is(err, jobs.ErrNotCancellable):
				stopJob = r.JobID
			case err != nil:
				return err
			default:
				cancelled = true
			}
		}
		got, err := s.rereadRun(ctx, r.ID)
		if err != nil {
			return err
		}
		// A run with no job, or whose job was cancelled without its hook
		// moving it, has nothing left to end it: stop it here.
		if !got.State.Final() && (r.JobID == 0 || cancelled) {
			if _, err := s.runs.Finish(ctx, r.ID, Finish{
				State: RunStopped, At: s.clock.Now(), BudgetSummary: SummaryStopped,
			}); err != nil {
				return err
			}
			if got, err = s.rereadRun(ctx, r.ID); err != nil {
				return err
			}
		}
		run = got
		return nil
	})
	if err != nil {
		return Run{}, fmt.Errorf("investigations: stop run %d of investigation %d: %w", number, investigationID, err)
	}
	if stopJob != 0 {
		s.jobs.Stop(RunKind, stopJob)
	}
	s.log.InfoContext(ctx, "investigations: run stop requested",
		"investigation_id", run.InvestigationID, "run_id", run.ID, "number", run.Number)
	if run.State.Final() {
		s.logRun(ctx, "investigations: run ended", run, 0)
	}
	return run, nil
}

// rereadRun returns run id as stored, read in the Write ctx carries.
func (s *RunService) rereadRun(ctx context.Context, id int64) (Run, error) {
	r, found, err := s.runs.GetRun(ctx, id)
	if err != nil {
		return Run{}, err
	}
	if !found {
		return Run{}, fmt.Errorf("investigations: run %d not found after the stop request", id)
	}
	return r, nil
}
