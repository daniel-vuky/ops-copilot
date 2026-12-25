package investigations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// msgReportResent is logged once per resend, with ids and the run's number
// only (ADR 0030 §6).
const msgReportResent = "investigations: report resent"

// Refusals of Resend beside ErrNotFound (ADR 0030 §6). Match them with
// errors.Is. None matches ErrConflict, so each keeps its own message.
var (
	// ErrNotResendable: the run is not its investigation's latest finished
	// run with a summary.
	ErrNotResendable = errors.New("investigations: not the latest finished run with a report")
	// ErrSendPending: a send of the run's latest delivery is queued or
	// retrying.
	ErrSendPending = errors.New("investigations: the report is still being sent")
	// ErrNoChannel: no configured channel would get the report.
	ErrNoChannel = errors.New("investigations: no channel would get the report")
)

// Resend sends the report of run number of investigation investigationID
// again for the member email, to its project's current recipients and the
// Chat space (ADR 0030 §3, §6). In one Write it checks, in this order, that
// the run exists (else ErrNotFound), is the investigation's latest finished
// run (else ErrNotResendable), has no send of its latest delivery pending
// (else ErrSendPending) and would reach a channel (else ErrNoChannel), then
// queues the notification and records the delivery. The run does not
// change; it returns it as stored.
//
// Any other error is a fault, one from values the queue refuses included:
// no end of a run depends on this Write.
func (s *RunService) Resend(ctx context.Context, investigationID int64, number int, email string) (Run, error) {
	// A delivery with no member is the automatic send (ADR 0030 §5).
	if email == "" {
		return Run{}, errors.New("investigations: resend report: no member email")
	}
	var run Run
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		r, found, err := s.runs.RunByNumber(ctx, investigationID, number)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		latest, found, err := s.deliveries.LatestFinishedRun(ctx, investigationID)
		if err != nil {
			return err
		}
		if !found || latest.ID != r.ID {
			return ErrNotResendable
		}
		pending, err := s.deliveries.SendPending(ctx, r.ID)
		if err != nil {
			return err
		}
		if pending {
			return ErrSendPending
		}
		inv, found, err := s.investigations.Get(ctx, investigationID)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		name, recipients, err := s.projects.NameAndRecipients(ctx, inv.ProjectID)
		if err != nil {
			return fmt.Errorf("investigations: project %d of the report notification: %w", inv.ProjectID, err)
		}
		if !s.reachesChannel(recipients) {
			return ErrNoChannel
		}
		run = r
		return s.queueReport(ctx, inv, r, name, recipients, email)
	})
	if err != nil {
		return Run{}, fmt.Errorf("investigations: resend the report of run %d of investigation %d: %w",
			number, investigationID, err)
	}
	s.log.InfoContext(ctx, msgReportResent, slog.Int64("investigation_id", run.InvestigationID),
		slog.Int64("run_id", run.ID), slog.Int("number", run.Number))
	return run, nil
}

// reachesChannel reports whether a notification to recipients gets a send
// on a configured channel: Chat always, email only with a recipient (ADR
// 0017 §10).
func (s *RunService) reachesChannel(recipients []string) bool {
	for _, c := range s.channels {
		if c.Channel == notify.Chat || (c.Channel == notify.Email && len(recipients) > 0) {
			return true
		}
	}
	return false
}
