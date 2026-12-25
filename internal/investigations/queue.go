package investigations

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// QueueFirstRun inserts run 1 of investigation inv (as opened, ID set),
// origin alert, on its first event firstEventID, and enqueues its job
// (ADR 0024 §7). On a full queue the run is skipped with queue_full and
// the queue_full notification is queued (§8). It returns the run as
// stored.
//
// Call it inside the ingest Write, with its ctx: any error must roll that
// Write back. It logs nothing; call Created after the Write commits.
func (s *RunService) QueueFirstRun(ctx context.Context, inv Investigation, firstEventID int64) (Run, error) {
	return s.queue(ctx, inv, NewRun{
		InvestigationID: inv.ID,
		AlertEventID:    firstEventID,
		Origin:          OriginAlert,
		At:              s.clock.Now(),
	})
}

// Created writes the "run created" line of ADR 0024 §16 for r. Call it
// after the Write that created r commits.
func (s *RunService) Created(ctx context.Context, r Run) {
	s.logRun(ctx, "investigations: run created", r, 0)
}

// Rerun creates the next run of investigation investigationID for the
// member email (ADR 0024 §9), in one Write: ErrNotFound when the
// investigation does not exist, ErrConflict while its latest run is
// queued or investigating. A full queue makes the run skipped with
// queue_full and queues no notification. It returns the run as stored.
func (s *RunService) Rerun(ctx context.Context, investigationID int64, email string) (Run, error) {
	if email == "" {
		return Run{}, errors.New("investigations: run again: no member email")
	}
	var run Run
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		inv, found, err := s.investigations.Get(ctx, investigationID)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		latest, found, err := s.runs.LatestRun(ctx, investigationID)
		if err != nil {
			return err
		}
		if found && !latest.State.Final() {
			return ErrConflict
		}
		eventID, err := s.runs.RerunEvent(ctx, investigationID)
		if err != nil {
			return err
		}
		run, err = s.queue(ctx, inv, NewRun{
			InvestigationID: investigationID,
			AlertEventID:    eventID,
			Origin:          OriginRerun,
			RequestedBy:     email,
			At:              s.clock.Now(),
		})
		return err
	})
	if err != nil {
		return Run{}, fmt.Errorf("investigations: run investigation %d again: %w", investigationID, err)
	}
	s.log.InfoContext(ctx, "investigations: run again",
		"investigation_id", run.InvestigationID, "run_id", run.ID, "number", run.Number)
	s.Created(ctx, run)
	return run, nil
}

// queue inserts nr queued and enqueues its job, inside the caller's
// Write (ADR 0024 §7–§9). On a full queue the run is finished skipped
// with queue_full and, for an alert run, the queue_full notification of
// inv is queued. It returns the run re-read in the Write.
func (s *RunService) queue(ctx context.Context, inv Investigation, nr NewRun) (Run, error) {
	run, err := s.runs.InsertRun(ctx, nr)
	if err != nil {
		return Run{}, err
	}
	payload, err := encodeRunPayload(run.ID)
	if err != nil {
		return Run{}, err
	}
	jobID, err := s.jobs.Enqueue(ctx, RunKind, payload)
	switch {
	case errors.Is(err, jobs.ErrQueueFull):
		if err := s.skipQueueFull(ctx, inv, run); err != nil {
			return Run{}, err
		}
	case err != nil:
		return Run{}, err
	default:
		if err := s.runs.SetJob(ctx, run.ID, jobID); err != nil {
			return Run{}, err
		}
	}
	got, found, err := s.runs.GetRun(ctx, run.ID)
	if err != nil {
		return Run{}, err
	}
	if !found {
		return Run{}, fmt.Errorf("investigations: run %d not found after insert", run.ID)
	}
	return got, nil
}

// skipQueueFull finishes run skipped with queue_full and, for an alert
// run, queues the queue_full notification (ADR 0024 §8).
func (s *RunService) skipQueueFull(ctx context.Context, inv Investigation, run Run) error {
	if _, err := s.runs.Finish(ctx, run.ID, Finish{
		State: RunSkipped, Reason: ReasonQueueFull, At: s.clock.Now(),
	}); err != nil {
		return err
	}
	if run.Origin != OriginAlert {
		return nil
	}
	name, recipients, err := s.projects.NameAndRecipients(ctx, inv.ProjectID)
	if err != nil {
		return fmt.Errorf("investigations: project %d of the queue_full notification: %w", inv.ProjectID, err)
	}
	if _, err := s.notify.Queue(ctx, queueFullNotification(inv, name, s.concurrency), recipients); err != nil {
		return fmt.Errorf("investigations: queue the queue_full notification of investigation %d: %w", inv.ID, err)
	}
	return nil
}

// queueFullNotification returns the queue_full notification of ADR 0024
// §8 for inv, whose project is called name and which runs concurrency
// runs at once. The title is the ingest filter's output and passes no
// further filter.
func queueFullNotification(inv Investigation, name string, concurrency int) notify.Notification {
	return notify.Notification{
		Kind:     notify.KindQueueFull,
		Title:    "Not investigated: " + alertTitle(inv),
		Severity: string(inv.Severity),
		Project:  projectLabel(inv.ProjectID, name),
		Summary: "The investigation queue was full (" + strconv.Itoa(concurrency) + " running, " +
			strconv.Itoa(MaxWaitingRuns) + " waiting), so this alert was not investigated. " +
			"Anyone can run it again from its page.",
		LinkPath: "/investigations/" + strconv.FormatInt(inv.ID, 10),
	}
}

// projectLabel returns how a notification names project id, called name: the
// name after secretfilter.Text with no exemption, or "project <id>" when the
// filter fails or leaves nothing (ADR 0024 §8).
func projectLabel(id int64, name string) string {
	if out, err := secretfilter.Text(name, secretfilter.Options{}); err == nil && out != "" {
		return out
	}
	return "project " + strconv.FormatInt(id, 10)
}

// alertTitle returns how a notification's title names inv's alert: by its
// title, or by its source when that is empty.
func alertTitle(inv Investigation) string {
	if inv.Title == "" {
		return "alert from " + sourceLabel(inv.Source)
	}
	return inv.Title
}

// sourceLabel returns the name an empty title shows for an alert source.
func sourceLabel(source string) string {
	switch source {
	case "newrelic":
		return "New Relic"
	case "azure":
		return "Azure Monitor"
	default:
		return "an unknown source"
	}
}
