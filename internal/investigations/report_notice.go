package investigations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// msgReportNotQueued is logged when the notification queue refused the
// values of a run's report notification: the run ended without one (ADR
// 0030 §4).
const msgReportNotQueued = "investigations: report notification not queued"

// errInvestigationGone is a run whose investigation is missing, which the
// run's foreign key rules out. Its text is fixed.
var errInvestigationGone = errors.New("investigations: the run's investigation is gone")

// queueRunReport queues the report notification of run, as read back after
// the caller's Write ended it, to its project's recipients, and records the
// automatic delivery (ADR 0030 §1, §3, §4). For a run that did not end
// reported or failed it does nothing.
//
// Call it in the Write that made the run final, only when that Write did,
// so a run is sent once. Values the queue refuses are reported as refused,
// not as an error: the run ends without its notification, and the caller
// logs it with logReportRefused after the commit. Any other error must fail
// the Write.
func (s *RunService) queueRunReport(ctx context.Context, run Run) (refused bool, err error) {
	if run.State != RunReported && run.State != RunFailed {
		return false, nil
	}
	inv, found, err := s.investigations.Get(ctx, run.InvestigationID)
	if err != nil {
		return false, err
	}
	if !found {
		return false, errInvestigationGone
	}
	name, recipients, err := s.projects.NameAndRecipients(ctx, inv.ProjectID)
	if err != nil {
		return false, fmt.Errorf("investigations: project %d of the report notification: %w", inv.ProjectID, err)
	}
	err = s.queueReport(ctx, inv, run, name, recipients, "")
	if invalid := (*notify.InvalidError)(nil); errors.As(err, &invalid) {
		return true, nil
	}
	return false, err
}

// queueReport queues run's report notification to recipients and records
// its delivery, in the caller's Write (ADR 0030 §4, §5). requestedBy is the
// email of the member who resends the report, "" for the automatic send.
// When the queue refuses the values, nothing is written and the error
// matches *notify.InvalidError; after any other error the caller must fail
// its Write.
func (s *RunService) queueReport(ctx context.Context, inv Investigation, run Run, projectName string,
	recipients []string, requestedBy string,
) error {
	id, err := s.notify.Queue(ctx, reportNotification(inv, run, projectName, requestedBy), recipients)
	if err != nil {
		return fmt.Errorf("investigations: queue the report notification of run %d: %w", run.ID, err)
	}
	if err := s.deliveries.InsertDelivery(ctx, NewDelivery{
		RunID: run.ID, NotificationID: id, RequestedBy: requestedBy, At: s.clock.Now(),
	}); err != nil {
		return fmt.Errorf("investigations: record the delivery of run %d: %w", run.ID, err)
	}
	return nil
}

// logReportRefused writes the warning of ADR 0030 §4 for run, with its ids
// only. Call it after the Write that ended run commits.
func (s *RunService) logReportRefused(ctx context.Context, run Run) {
	s.log.WarnContext(ctx, msgReportNotQueued,
		slog.Int64("investigation_id", run.InvestigationID), slog.Int64("run_id", run.ID))
}

// reportNotification returns the notification of ADR 0030 §2 for run, a
// reported, failed or stopped run of inv as stored, whose project is called
// projectName. requestedBy is the member who resends it, "" for the
// automatic send.
//
// Of run.Report it reads the summary only: the finding and the fix are
// never sent (ADR 0003 §6). The title and the summary are stored output of
// the secret filter and pass no further one.
func reportNotification(inv Investigation, run Run, projectName, requestedBy string) notify.Notification {
	prefix := "Report: "
	switch run.State {
	case RunFailed:
		prefix = "Investigation failed: "
	case RunStopped:
		prefix = "Investigation stopped: "
	}
	summary := run.Report.Summary
	if summary == "" && run.State == RunFailed {
		summary = noReportSentence(run.EndReason)
	}
	return notify.Notification{
		Kind:      notify.KindReport,
		Title:     prefix + alertTitle(inv),
		Severity:  string(inv.Severity),
		Project:   projectLabel(inv.ProjectID, projectName),
		Summary:   summary,
		LinkPath:  "/investigations/" + strconv.FormatInt(inv.ID, 10),
		CreatedBy: requestedBy,
	}
}

// noReportSentence is the summary of a failed run that has none, by its end
// reason (ADR 0030 §2).
func noReportSentence(r EndReason) string {
	switch r {
	case ReasonBudgetTokens, ReasonBudgetTurns, ReasonBudgetTime:
		return "The run reached its budget and kept no finding."
	case ReasonFilterFailed:
		return "A check for secrets failed, so this run has no report."
	case ReasonInvestigatorOff:
		return "This alert was not investigated: the investigator is off or disabled on this server."
	case ReasonInvestigatorFailed:
		return "The investigator stopped with an error, so there is no report."
	case ReasonCredentialExpired:
		return "The Claude CLI must sign in again, so there is no report."
	default:
		return "The run failed, so there is no report."
	}
}
