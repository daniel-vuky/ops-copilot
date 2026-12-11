package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// SendKindName is the job kind that sends one notification on one channel
// (ADR 0017 decision 12).
const SendKindName = "notify.send"

// The notify.send kind: delays before attempts 2, 3 and 4, running sends,
// and the deadline of one attempt (ADR 0017 decision 12).
var sendRetry = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

const (
	sendConcurrency = 2
	sendTimeout     = 90 * time.Second
	// stateWriteTimeout bounds a state Write of the handler, which runs
	// under context.WithoutCancel of the handler's ctx (decision 13).
	stateWriteTimeout = 5 * time.Second
)

// Outcomes of an attempt, as logged. They are fixed constants: no log line
// holds a recipient, message text, URL or reply text (ADR 0017 decision
// 18).
const (
	outcomeSent          = "sent"
	outcomeSkipped       = "skipped"
	outcomeRetrying      = "retrying"
	outcomeFailed        = "failed"
	outcomeAlreadyFinal  = "already_final"
	outcomeBadPayload    = "bad_payload"
	outcomeNotFound      = "not_found"
	outcomeLoadFailed    = "load_failed"
	outcomeNotConfigured = "not_configured"
	outcomeSanitiser     = "sanitiser_failed"
	outcomeBuildFailed   = "build_failed"
	outcomeUnchanged     = "unchanged"
)

// refusalCode is the reply code a kept Refusal must have: a 4xx or 5xx
// code, optionally followed by one space and an enhanced status code.
var refusalCode = regexp.MustCompile(`^[45][0-9]{2}( [245]\.[0-9]{1,3}\.[0-9]{1,3})?$`)

// SendKind returns the notify.send job kind: retry after 1, 5 and 15
// minutes (4 attempts), 2 running at once, 90 s per attempt, and the hook
// that marks a send failed (ADR 0017 decision 12). Register it before the
// scheduler's Recover.
func (s *Service) SendKind() jobs.Kind {
	return jobs.Kind{
		Name:        SendKindName,
		Handler:     s.handleSend,
		OnFailed:    s.sendFailed,
		Concurrency: sendConcurrency,
		Retry:       slices.Clone(sendRetry),
		Timeout:     sendTimeout,
	}
}

// parsePayload returns the send id of a notify.send payload, and false
// when the payload is not {"send_id": N} with N > 0.
func parsePayload(b []byte) (int64, bool) {
	var p sendPayload
	if err := json.Unmarshal(b, &p); err != nil || p.SendID <= 0 {
		return 0, false
	}
	return p.SendID, true
}

// handleSend runs one attempt of a send (ADR 0017 decision 13). It loads
// the send and returns at once when it is final; fails permanently when
// the channel has no Notifier now; for email, skips the recipients that
// fail the address syntax or ReceivesMail, and makes the send skipped when
// none is left; prepares and builds the message, failing permanently with
// a fixed phrase when that fails; then calls Send and records the outcome
// in one Write. A permanent failure before Send (channel not configured,
// sanitiser, builder) still records, best effort, the attempts and that
// attempt's skipped recipients, leaving the state and last_error to the
// hook.
//
// State Writes run under context.WithoutCancel of ctx with a 5 s limit. A
// failed sent or skipped Write returns a retryable error, so the handler
// never returns nil while the send is not final. A failed retrying Write
// still returns the send error; the hook brings the row up to date.
func (s *Service) handleSend(ctx context.Context, job jobs.Job) error {
	id, ok := parsePayload(job.Payload)
	if !ok {
		s.log.Info("notification send attempt", "job_id", job.ID, "attempt", job.Attempt, "outcome", outcomeBadPayload)
		return jobs.Permanent(errors.New(textBadPayload))
	}
	loaded, found, err := s.repo.LoadSend(ctx, id)
	if err != nil {
		s.logAttempt(id, "", job.Attempt, outcomeLoadFailed)
		return fmt.Errorf("notify: load send: %w", err)
	}
	if !found {
		s.logAttempt(id, "", job.Attempt, outcomeNotFound)
		return jobs.Permanent(errors.New(textSendMissing))
	}
	send := loaded.Send
	if send.State.Final() {
		s.logAttempt(send.ID, send.Channel, job.Attempt, outcomeAlreadyFinal)
		return nil
	}

	// The recipient check is pure, so it runs before the channel check:
	// an attempt that fails before Send still records its skips.
	var to []string
	skipped := []Skipped{}
	if send.Channel == Email {
		to, skipped = s.checkRecipients(send.Recipients)
	}
	// failEarly records the attempt and its skips, leaving the state and
	// last_error to the hook, and fails permanently with text.
	failEarly := func(outcome, text string) error {
		changed, err := s.update(ctx, SendUpdate{ID: send.ID, Attempts: job.Attempt, Skipped: skipped})
		s.logWrite(send, job.Attempt, outcome, changed, err)
		return jobs.Permanent(errors.New(text))
	}

	notifier := s.notifiers[send.Channel]
	if notifier == nil {
		return failEarly(outcomeNotConfigured, textNotConfigured)
	}
	if send.Channel == Email && len(to) == 0 {
		changed, err := s.update(ctx, SendUpdate{ID: send.ID, State: StateSkipped, Attempts: job.Attempt, Skipped: skipped})
		s.logWrite(send, job.Attempt, outcomeSkipped, changed, err)
		if err != nil {
			return fmt.Errorf("notify: record skipped send: %w", err)
		}
		return nil
	}

	body, outcome, err := s.build(loaded, to)
	if err != nil {
		return failEarly(outcome, err.Error())
	}

	refusals, sendErr := notifier.Send(ctx, Delivery{SendID: send.ID, Recipients: to, Body: body})
	skipped = append(skipped, keepRefusals(refusals, to)...)
	if sendErr == nil {
		changed, err := s.update(ctx, SendUpdate{ID: send.ID, State: StateSent, Attempts: job.Attempt, Skipped: skipped})
		s.logWrite(send, job.Attempt, outcomeSent, changed, err)
		if err != nil {
			return fmt.Errorf("notify: record sent send: %w", err)
		}
		return nil
	}

	text, permanent := textSendFailed, false
	var se *SendError
	if errors.As(sendErr, &se) && se != nil {
		permanent = se.Permanent
		if se.Text != "" {
			text = se.Text
		}
	}
	stored := s.errorText(text)
	u := SendUpdate{ID: send.ID, Attempts: job.Attempt, Skipped: skipped, LastError: &stored}
	outcome = outcomeFailed
	if !permanent && job.Attempt < job.MaxAttempts {
		u.State = StateRetrying
		outcome = outcomeRetrying
	}
	changed, werr := s.update(ctx, u)
	s.logWrite(send, job.Attempt, outcome, changed, werr)
	if permanent {
		return jobs.Permanent(errors.New(stored))
	}
	return errors.New(stored)
}

// sendFailed is the notify.send OnFailed hook (ADR 0017 decision 12). For
// ReasonFailed and ReasonCancelled alike it sets the send failed, with the
// attempts started and the job's last error scrubbed again (the stored
// last_error is kept when lastErr is ""), only when the send is not final.
// It runs inside the scheduler's finish Write and returns nil for a
// malformed payload or a missing send, since an error would only make the
// scheduler retry the finish.
func (s *Service) sendFailed(ctx context.Context, job jobs.Job, reason jobs.Reason, lastErr string) error {
	id, ok := parsePayload(job.Payload)
	if !ok {
		s.log.Info("notification send ended", "job_id", job.ID, "reason", reason.String(), "outcome", outcomeBadPayload)
		return nil
	}
	u := SendUpdate{ID: id, State: StateFailed, Attempts: job.Attempt, At: s.clock.Now()}
	if lastErr != "" {
		text := s.errorText(lastErr)
		u.LastError = &text
	}
	changed, err := s.repo.UpdateSend(ctx, u)
	if err != nil {
		return fmt.Errorf("notify: mark send failed: %w", err)
	}
	outcome := outcomeFailed
	if !changed {
		outcome = outcomeUnchanged
	}
	s.log.Info("notification send ended", "send_id", id, "reason", reason.String(), "attempt", job.Attempt, "outcome", outcome)
	return nil
}

// checkRecipients splits recipients into those to send to and those
// skipped: an address that fails ValidAddress is invalid, one ReceivesMail
// refuses is not_allowed (ADR 0017 decision 13.3). skipped is never nil.
func (s *Service) checkRecipients(recipients []string) (to []string, skipped []Skipped) {
	skipped = []Skipped{}
	for _, r := range recipients {
		switch {
		case !ValidAddress(r):
			skipped = append(skipped, Skipped{Email: r, Reason: ReasonInvalid})
		case !s.receivesMail(r):
			skipped = append(skipped, Skipped{Email: r, Reason: ReasonNotAllowed})
		default:
			to = append(to, r)
		}
	}
	return to, skipped
}

// keepRefusals returns the refusals whose Email is one of to, once each,
// as Skipped entries whose Reason is the reply code, or ReasonRefused when
// the code does not have the expected form.
func keepRefusals(refusals []Refusal, to []string) []Skipped {
	var out []Skipped
	seen := make(map[string]bool, len(refusals))
	for _, r := range refusals {
		if seen[r.Email] || !slices.Contains(to, r.Email) {
			continue
		}
		seen[r.Email] = true
		out = append(out, Skipped{Email: r.Email, Reason: refusalReason(r.Code)})
	}
	return out
}

// refusalReason returns code when it is a 4xx or 5xx reply code with an
// optional enhanced status code, and ReasonRefused otherwise.
func refusalReason(code string) string {
	if refusalCode.MatchString(code) {
		return code
	}
	return ReasonRefused
}

// build prepares the message of loaded and builds it for its channel. On
// failure it returns the logged outcome and an error with a fixed text:
// sanitiser failed, message too large, or message build failed.
func (s *Service) build(loaded Loaded, to []string) ([]byte, string, error) {
	m, err := Prepare(loaded.Notification, s.publicURL)
	if err != nil {
		return nil, outcomeSanitiser, errors.New(textSanitiser)
	}
	var body []byte
	if loaded.Send.Channel == Email {
		body, err = BuildEmail(m, EmailHeader{
			From:      s.mailFrom,
			To:        to,
			SendID:    loaded.Send.ID,
			CreatedAt: loaded.NotificationCreatedAt,
			Date:      s.clock.Now(),
			Host:      s.host,
		})
	} else {
		body, err = s.buildChat(m)
	}
	switch {
	case errors.Is(err, ErrChatTooLarge), errors.Is(err, errLongHeader):
		return nil, outcomeBuildFailed, errors.New(textTooLarge)
	case err != nil:
		return nil, outcomeBuildFailed, errors.New(textBuild)
	}
	return body, "", nil
}

// update applies u in its own Write, under context.WithoutCancel of ctx
// with a 5 s limit, so a state change survives the attempt's deadline. At
// is set to now. It reports whether the row changed: a send already final,
// or gone, is left as it is.
func (s *Service) update(ctx context.Context, u SendUpdate) (bool, error) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stateWriteTimeout)
	defer cancel()
	var changed bool
	err := s.tx.Write(wctx, func(ctx context.Context) error {
		u.At = s.clock.Now()
		var err error
		changed, err = s.repo.UpdateSend(ctx, u)
		return err
	})
	return changed && err == nil, err
}

// logWrite logs the outcome of an attempt that ended with a state Write:
// a warning when the Write failed, outcome unchanged when the row was
// already final or gone, else outcome. The warning holds the scrubbed
// error except for a sent or skipped Write: the handler returns that
// error, so the scheduler logs it.
func (s *Service) logWrite(send Send, attempt int, outcome string, changed bool, err error) {
	switch {
	case err != nil && (outcome == outcomeSent || outcome == outcomeSkipped):
		s.log.Warn("notification send attempt", "send_id", send.ID, "channel", string(send.Channel),
			"attempt", attempt, "outcome", outcome, "recorded", false)
	case err != nil:
		s.log.Warn("notification send attempt", "send_id", send.ID, "channel", string(send.Channel),
			"attempt", attempt, "outcome", outcome, "recorded", false, "error", s.errorText(err.Error()))
	case !changed:
		s.logAttempt(send.ID, send.Channel, attempt, outcomeUnchanged)
	default:
		s.logAttempt(send.ID, send.Channel, attempt, outcome)
	}
}

// logAttempt logs one attempt's outcome with ids and fixed values only.
func (s *Service) logAttempt(id int64, ch Channel, attempt int, outcome string) {
	s.log.Info("notification send attempt", "send_id", id, "channel", string(ch), "attempt", attempt, "outcome", outcome)
}
