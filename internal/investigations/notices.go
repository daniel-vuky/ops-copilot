package investigations

import (
	"context"
	"log/slog"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// msgNoticeNotQueued is logged when a notice to the admins could not be
// queued, with the attribute notice: noticeDisabled or noticeCredential.
const msgNoticeNotQueued = "investigations: admin notice not queued"

// The names of the notices in the log.
const (
	noticeDisabled   = "disabled"
	noticeCredential = "credential"
)

// The texts of the notices (ADR 0029 decision 8). They name no file: the
// sanitiser takes a dotted name for a link (ADR 0017 decision 14).
const (
	disabledTitle   = "Investigations are disabled"
	disabledSummary = "Alerts are still received, but not investigated, until Ops Copilot restarts and its check " +
		"of the Claude CLI passes. Reason: " // then a text of reasonTexts and a full stop
	credentialTitle   = "The Claude CLI must sign in again" //nolint:gosec // G101: a notice title, not a credential
	credentialSummary = "The Claude CLI has no working credential, so investigations fail. " +
		"An admin must sign it in, as the deployment notes describe. No restart is needed."
)

// reasonTexts says each CheckReason in the notice.
var reasonTexts = map[CheckReason]string{
	CheckLockBroken:   "the CLI did not keep to the read-only tools, or is not the pinned version",
	CheckRunsAsRoot:   "the process runs as root",
	CheckRootWritable: "the root file system is writable; run the installer again, then recreate the container",
	CheckNotStarted:   "the CLI did not start, or did not reach the internal tools",
}

// tellDisabled queues the notice that the investigator is disabled for
// reason. The caller is the one whose disable returned true, so it is sent
// once for each start.
func (s *RunService) tellDisabled(ctx context.Context, reason CheckReason) {
	s.queueNotice(ctx, noticeDisabled, disabledTitle, disabledSummary+reasonTexts[reason]+".")
}

// tellCredentialExpired queues the notice that the CLI must sign in, unless
// it was sent since the model answered last. Call it after the Write that
// ended the run commits.
func (s *RunService) tellCredentialExpired(ctx context.Context) {
	mark, ok := s.status.takeCredentialMark()
	if !ok {
		return
	}
	if !s.queueNotice(ctx, noticeCredential, credentialTitle, credentialSummary) {
		s.status.giveCredentialMarkBack(mark)
	}
}

// queueNotice queues one notice to the admins in a Write of its own and
// reports whether it did. A failure is logged with the notice's name only.
func (s *RunService) queueNotice(ctx context.Context, name, title, summary string) bool {
	err := s.stateWrite(ctx, func(ctx context.Context) error {
		_, err := s.notify.Queue(ctx, notify.Notification{
			Kind:     notify.KindAdmin,
			Title:    title,
			Summary:  summary,
			LinkPath: "/settings",
		}, s.admins)
		return err
	})
	if err != nil {
		s.log.WarnContext(ctx, msgNoticeNotQueued, slog.String("notice", name))
		return false
	}
	return true
}
