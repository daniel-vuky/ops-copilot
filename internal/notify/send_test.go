package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// isPermanent reports whether err is, or wraps, an error made by
// jobs.Permanent. The jobs package keeps its check unexported, so this
// walks the chain and matches the wrapper's type name.
func isPermanent(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if fmt.Sprintf("%T", err) == "*jobs.permanentError" {
			return true
		}
	}
	return false
}

func TestIsPermanentHelper(t *testing.T) {
	t.Parallel()
	base := errors.New("x")
	if !isPermanent(jobs.Permanent(base)) || !isPermanent(fmt.Errorf("w: %w", jobs.Permanent(base))) || isPermanent(base) {
		t.Error("isPermanent does not tell jobs.Permanent errors apart")
	}
}

// run runs one attempt of send id.
func (e *env) run(t *testing.T, id int64, attempt int) error {
	t.Helper()
	return e.svc.SendKind().Handler(t.Context(), job(id, attempt))
}

// hook runs the OnFailed hook inside a Write, as the scheduler's finish
// does.
func (e *env) hook(t *testing.T, j jobs.Job, reason jobs.Reason, lastErr string) error {
	t.Helper()
	return inTx(t, e.tx, func(ctx context.Context) error {
		return e.svc.SendKind().OnFailed(ctx, j, reason, lastErr)
	})
}

func TestSendKind(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	k := e.svc.SendKind()
	if k.Name != "notify.send" || SendKindName != "notify.send" {
		t.Errorf("Name = %q, want notify.send", k.Name)
	}
	if want := []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}; !slices.Equal(k.Retry, want) {
		t.Errorf("Retry = %v, want %v", k.Retry, want)
	}
	if k.Concurrency != 2 || k.Timeout != 90*time.Second || k.NoRetry || k.MaxWaiting != 0 || k.Every != 0 {
		t.Errorf("kind = %+v, want concurrency 2, timeout 90s, no other option", k)
	}
	if k.Handler == nil || k.OnFailed == nil {
		t.Error("Handler or OnFailed is nil")
	}
	// The kind registers on a real scheduler.
	newSchedulerEnv(t, true, true)
}

func TestHandleFinalSendDoesNothing(t *testing.T) {
	t.Parallel()
	for _, st := range []State{StateSent, StateFailed, StateSkipped} {
		e := newEnv(t, true, true)
		id := e.repo.addSend(testNotification(), Email, []string{"a@example.com"}, st)
		if err := e.run(t, id, 2); err != nil {
			t.Errorf("%s: handler = %v, want nil", st, err)
		}
		if len(e.email.deliveries()) != 0 || len(e.repo.updateList()) != 0 {
			t.Errorf("%s: sent or updated a final send", st)
		}
	}
}

func TestHandleBadPayload(t *testing.T) {
	t.Parallel()
	payloads := []string{"", "{}", "null", `{"send_id":"1"}`, `{"send_id":0}`, `{"send_id":-3}`, `{"send_id":1.5}`, `{"send_id":1} x`, `[1]`}
	for _, p := range payloads {
		e := newEnv(t, true, true)
		e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
		j := job(1, 1)
		j.Payload = []byte(p)
		err := e.svc.SendKind().Handler(t.Context(), j)
		if !isPermanent(err) || err.Error() != "malformed payload" {
			t.Errorf("payload %q: handler = %v, want permanent \"malformed payload\"", p, err)
		}
		if len(e.chat.deliveries()) != 0 {
			t.Errorf("payload %q: sent", p)
		}
	}
}

func TestHandleMissingSend(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	err := e.run(t, 42, 1)
	if !isPermanent(err) || err.Error() != "send not found" {
		t.Errorf("handler = %v, want permanent \"send not found\"", err)
	}
}

func TestHandleLoadErrorIsRetryable(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	e.repo.loadErr = errors.New("database is locked")
	err := e.run(t, id, 1)
	if err == nil || isPermanent(err) {
		t.Errorf("handler = %v, want a retryable error", err)
	}
	if len(e.chat.deliveries()) != 0 {
		t.Error("sent without loading the send")
	}
}

func TestHandleChannelNotConfigured(t *testing.T) {
	t.Parallel()
	e := newEnv(t, false, true)
	id := e.repo.addSend(testNotification(), Email, []string{"a@example.com"}, StateQueued)
	err := e.run(t, id, 1)
	if !isPermanent(err) || err.Error() != "channel not configured" {
		t.Errorf("handler = %v, want permanent \"channel not configured\"", err)
	}
	if ups := e.repo.updateList(); len(ups) != 1 || ups[0].State != "" || ups[0].LastError != nil || ups[0].Attempts != 1 {
		t.Errorf("updates = %+v, want one recording the attempt only; the hook records the failure", ups)
	}
}

func TestHandleEmailSuccess(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	id := e.repo.addSend(testNotification(), Email, []string{"a@example.com", "b@example.com"}, StateQueued)
	if err := e.run(t, id, 1); err != nil {
		t.Fatalf("handler = %v, want nil", err)
	}
	ds := e.email.deliveries()
	if len(ds) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(ds))
	}
	d := ds[0]
	if d.SendID != id || !slices.Equal(d.Recipients, []string{"a@example.com", "b@example.com"}) {
		t.Errorf("delivery = %d %q, want %d to both recipients", d.SendID, d.Recipients, id)
	}
	body := string(d.Body)
	for _, want := range []string{
		"From: Ops Copilot <" + testFrom + ">\r\n",
		"Subject: [Ops Copilot] New CVE in payments\r\n",
		"Message-ID: <notify-" + itoa64(id) + "." + itoa64(testNow.Add(-time.Minute).UnixMilli()) + "@ops.example.com>\r\n",
		"Date: " + testNow.Format(time.RFC1123Z) + "\r\n",
		testOrigin + "/cves/3",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("email body lacks %q:\n%s", want, body)
		}
	}
	s := e.repo.send(id)
	if s.State != StateSent || s.Attempts != 1 || s.Skipped == nil || len(s.Skipped) != 0 ||
		s.FinishedAt == nil || !s.FinishedAt.Equal(testNow) {
		t.Errorf("send = %+v, want sent, 1 attempt, [] skipped, finished now", s)
	}
	if n := len(e.repo.updateList()); n != 1 {
		t.Errorf("updates = %d, want 1", n)
	}
}

func itoa64(n int64) string { return fmt.Sprint(n) }

func TestHandleChatSuccess(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	if err := e.run(t, id, 3); err != nil {
		t.Fatalf("handler = %v, want nil", err)
	}
	ds := e.chat.deliveries()
	if len(ds) != 1 || ds[0].Recipients != nil || ds[0].SendID != id {
		t.Fatalf("deliveries = %+v, want one with nil recipients", ds)
	}
	var v map[string]any
	if err := json.Unmarshal(ds[0].Body, &v); err != nil || v["cardsV2"] == nil {
		t.Errorf("chat body is not a card: %v %s", err, ds[0].Body)
	}
	if s := e.repo.send(id); s.State != StateSent || s.Attempts != 3 {
		t.Errorf("send = %+v, want sent after 3 attempts", s)
	}
}

func TestHandleRecipientChecks(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, false)
	e.allowed["Mixed@Example.com"] = true
	id := e.repo.addSend(testNotification(), Email,
		[]string{"a@example.com", "gone@example.com", "Mixed@Example.com", "b@example.com"}, StateQueued)
	if err := e.run(t, id, 1); err != nil {
		t.Fatalf("handler = %v", err)
	}
	ds := e.email.deliveries()
	if len(ds) != 1 || !slices.Equal(ds[0].Recipients, []string{"a@example.com", "b@example.com"}) {
		t.Fatalf("deliveries = %+v, want one to a and b", ds)
	}
	want := []Skipped{{"gone@example.com", ReasonNotAllowed}, {"Mixed@Example.com", ReasonInvalid}}
	if s := e.repo.send(id); s.State != StateSent || !slices.Equal(s.Skipped, want) {
		t.Errorf("send = %s %+v, want sent %+v", s.State, s.Skipped, want)
	}
}

func TestHandleNoRecipientLeft(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, false)
	id := e.repo.addSend(testNotification(), Email, []string{"gone@example.com", "a@@example.com"}, StateRetrying)
	if err := e.run(t, id, 2); err != nil {
		t.Fatalf("handler = %v, want nil", err)
	}
	if len(e.email.deliveries()) != 0 {
		t.Error("sent with no recipient left")
	}
	want := []Skipped{{"gone@example.com", ReasonNotAllowed}, {"a@@example.com", ReasonInvalid}}
	s := e.repo.send(id)
	if s.State != StateSkipped || s.Attempts != 2 || !slices.Equal(s.Skipped, want) || s.FinishedAt == nil {
		t.Errorf("send = %+v, want skipped after 2 attempts with %+v", s, want)
	}
}

func TestHandleSkippedWriteFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, false)
	id := e.repo.addSend(testNotification(), Email, []string{"gone@example.com"}, StateQueued)
	e.repo.updateErr = func(SendUpdate) error { return errors.New("disk I/O error") }
	err := e.run(t, id, 1)
	if err == nil || isPermanent(err) {
		t.Errorf("handler = %v, want a retryable error", err)
	}
	if s := e.repo.send(id); s.State.Final() {
		t.Errorf("send state = %s, want non-final", s.State)
	}
	checkWriteWarnedOnce(t, e.log.String(), id, "skipped")
}

func TestHandleSanitiserFailure(t *testing.T) {
	t.Parallel()
	t.Run("bad public url", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, true, true)
		e.svc.publicURL = "http://ops.example.com"
		id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
		err := e.run(t, id, 1)
		if !isPermanent(err) || err.Error() != "sanitiser failed" {
			t.Errorf("handler = %v, want permanent \"sanitiser failed\"", err)
		}
		if len(e.chat.deliveries()) != 0 {
			t.Error("sent after a sanitiser failure")
		}
	})
	t.Run("invalid UTF-8 stored raw", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, true, true)
		n := testNotification()
		n.Summary = "bad \xff byte"
		id := e.repo.addSend(n, Email, []string{"a@example.com"}, StateQueued)
		err := e.run(t, id, 1)
		if !isPermanent(err) || err.Error() != "sanitiser failed" {
			t.Errorf("handler = %v, want permanent \"sanitiser failed\"", err)
		}
		if len(e.email.deliveries()) != 0 {
			t.Error("sent after a sanitiser failure")
		}
	})
}

func TestHandleBuilderFailure(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.svc.buildChat = func(Message) ([]byte, error) { return nil, ErrChatTooLarge }
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	err := e.run(t, id, 1)
	if !isPermanent(err) || err.Error() != "message too large" {
		t.Errorf("handler = %v, want permanent \"message too large\"", err)
	}
	if len(e.chat.deliveries()) != 0 {
		t.Error("sent after a builder failure")
	}
}

func TestHandleNonSendErrorIsRetryable(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.chat.err = errors.New(`Post "https://chat.googleapis.com/v1/spaces/X/messages?key=K&token=T": dial`)
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	err := e.run(t, id, 1)
	if err == nil || isPermanent(err) || err.Error() != "send failed" {
		t.Errorf("handler = %v, want retryable \"send failed\"", err)
	}
	if s := e.repo.send(id); s.State != StateRetrying || s.LastError != "send failed" {
		t.Errorf("send = %s %q, want retrying \"send failed\"", s.State, s.LastError)
	}
}

func TestHandleRefusals(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, false)
	e.email.refusals = []Refusal{
		{Email: "a@example.com", Code: "550 5.1.1"},
		{Email: "b@example.com", Code: "550 5.1.1 user unknown"},
		{Email: "stranger@example.com", Code: "550"},
		{Email: "a@example.com", Code: "550 5.1.1"},
	}
	id := e.repo.addSend(testNotification(), Email, []string{"a@example.com", "b@example.com", "c@example.org"}, StateQueued)
	if err := e.run(t, id, 1); err != nil {
		t.Fatalf("handler = %v", err)
	}
	want := []Skipped{{"a@example.com", "550 5.1.1"}, {"b@example.com", ReasonRefused}}
	if s := e.repo.send(id); s.State != StateSent || !slices.Equal(s.Skipped, want) {
		t.Errorf("send = %s %+v, want sent %+v", s.State, s.Skipped, want)
	}
}

func TestRefusalReason(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"550":            "550",
		"450 4.2.1":      "450 4.2.1",
		"552 5.123.456":  "552 5.123.456",
		"550 5.1.1 x":    ReasonRefused,
		"650":            ReasonRefused,
		"55":             ReasonRefused,
		"5500":           ReasonRefused,
		"550 6.1.1":      ReasonRefused,
		"550 5.1234.1":   ReasonRefused,
		"550 5.1.":       ReasonRefused,
		"550  5.1.1":     ReasonRefused,
		"":               ReasonRefused,
		"550 5.1.1\r\nX": ReasonRefused,
		"a@example.com":  ReasonRefused,
	}
	for code, want := range tests {
		if got := refusalReason(code); got != want {
			t.Errorf("refusalReason(%q) = %q, want %q", code, got, want)
		}
	}
}

func TestHandleRetryableErrorBeforeLastAttempt(t *testing.T) {
	t.Parallel()
	for attempt := 1; attempt <= 3; attempt++ {
		e := newEnv(t, true, false)
		e.allowed["gone@example.com"] = false
		e.email.err = &SendError{Text: "smtp: 421 4.7.0", Permanent: false}
		id := e.repo.addSend(testNotification(), Email, []string{"a@example.com", "gone@example.com"}, StateQueued)
		err := e.run(t, id, attempt)
		if err == nil || isPermanent(err) || err.Error() != "smtp: 421 4.7.0" {
			t.Errorf("attempt %d: handler = %v, want retryable \"smtp: 421 4.7.0\"", attempt, err)
		}
		s := e.repo.send(id)
		want := []Skipped{{"gone@example.com", ReasonNotAllowed}}
		if s.State != StateRetrying || s.Attempts != attempt || s.LastError != "smtp: 421 4.7.0" || !slices.Equal(s.Skipped, want) {
			t.Errorf("attempt %d: send = %+v, want retrying with attempts, last error and skipped", attempt, s)
		}
	}
}

func TestHandleRetryableErrorOnLastAttempt(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.chat.err = &SendError{Text: "chat: status 503", Permanent: false}
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateRetrying)
	err := e.run(t, id, 4)
	if err == nil || isPermanent(err) {
		t.Errorf("handler = %v, want the send error", err)
	}
	ups := e.repo.updateList()
	if len(ups) != 1 || ups[0].State != "" || ups[0].Attempts != 4 || ups[0].LastError == nil ||
		*ups[0].LastError != "chat: status 503" || ups[0].Skipped == nil {
		t.Fatalf("updates = %+v, want one keeping the state with attempts 4 and the error", ups)
	}
	if s := e.repo.send(id); s.State != StateRetrying {
		t.Errorf("state = %s, want it left as retrying for the hook", s.State)
	}
}

func TestHandlePermanentSendError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, false)
	e.email.refusals = []Refusal{{"a@example.com", "550 5.1.1"}, {"b@example.com", "553"}}
	e.email.err = &SendError{Text: "smtp: no recipient accepted", Permanent: true}
	id := e.repo.addSend(testNotification(), Email, []string{"a@example.com", "b@example.com"}, StateQueued)
	err := e.run(t, id, 1)
	if !isPermanent(err) || err.Error() != "smtp: no recipient accepted" {
		t.Errorf("handler = %v, want permanent send error", err)
	}
	ups := e.repo.updateList()
	want := []Skipped{{"a@example.com", "550 5.1.1"}, {"b@example.com", "553"}}
	if len(ups) != 1 || ups[0].State != "" || ups[0].Attempts != 1 || !slices.Equal(ups[0].Skipped, want) {
		t.Errorf("updates = %+v, want one keeping the state with the refusals", ups)
	}
	if s := e.repo.send(id); s.State != StateQueued || s.LastError != "smtp: no recipient accepted" {
		t.Errorf("send = %+v, want queued with the error", s)
	}
}

func TestHandleRefusalsWithRetryableError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, false)
	e.email.refusals = []Refusal{{"a@example.com", "550 5.1.1"}}
	e.email.err = &SendError{Text: "smtp: 451 4.3.0", Permanent: false}
	id := e.repo.addSend(testNotification(), Email, []string{"a@example.com", "b@example.com"}, StateQueued)
	if err := e.run(t, id, 1); err == nil || isPermanent(err) {
		t.Errorf("handler = %v, want retryable", err)
	}
	want := []Skipped{{"a@example.com", "550 5.1.1"}}
	if s := e.repo.send(id); s.State != StateRetrying || !slices.Equal(s.Skipped, want) {
		t.Errorf("send = %s %+v, want retrying %+v", s.State, s.Skipped, want)
	}
}

func TestHandleLaterAttemptReplacesSkipped(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, false)
	e.email.err = &SendError{Text: "smtp: dial failed"}
	id := e.repo.addSend(testNotification(), Email, []string{"a@example.com", "late@example.com"}, StateQueued)
	_ = e.run(t, id, 1)
	if s := e.repo.send(id); !slices.Equal(s.Skipped, []Skipped{{"late@example.com", ReasonNotAllowed}}) {
		t.Fatalf("after attempt 1 skipped = %+v", s.Skipped)
	}
	e.allowed["late@example.com"] = true
	e.email.err = nil
	if err := e.run(t, id, 2); err != nil {
		t.Fatalf("attempt 2 = %v", err)
	}
	s := e.repo.send(id)
	if s.State != StateSent || s.Skipped == nil || len(s.Skipped) != 0 {
		t.Errorf("send = %s %#v, want sent with []", s.State, s.Skipped)
	}
	if ds := e.email.deliveries(); !slices.Equal(ds[1].Recipients, []string{"a@example.com", "late@example.com"}) {
		t.Errorf("attempt 2 recipients = %q, want both", ds[1].Recipients)
	}
}

func TestHandleScrubsLastError(t *testing.T) {
	t.Parallel()
	const url = "https://chat.googleapis.com/v1/spaces/X/messages?key=K&token=T"
	e := newEnv(t, true, true)
	e.chat.err = &SendError{Text: `chat: request failed: Post "` + url + `": timeout`}
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	err := e.run(t, id, 1)
	s := e.repo.send(id)
	for _, text := range []string{s.LastError, err.Error()} {
		if strings.Contains(text, "key=") || strings.Contains(text, "token=") || strings.Contains(text, "/v1/spaces") {
			t.Errorf("error text %q holds the webhook path or query", text)
		}
		if !strings.Contains(text, "https://chat.googleapis.com") {
			t.Errorf("error text %q lost the host", text)
		}
	}

	e2 := newEnv(t, true, true)
	e2.svc.filter = func(string, secretfilter.Options) (string, error) { return "", secretfilter.ErrInternal }
	e2.chat.err = &SendError{Text: "chat: status 500"}
	id2 := e2.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	err = e2.run(t, id2, 1)
	if s := e2.repo.send(id2); s.LastError != "error text withheld" || err.Error() != "error text withheld" {
		t.Errorf("last error = %q, returned %q; want \"error text withheld\"", s.LastError, err)
	}
}

func TestHandleSentWriteFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.repo.updateErr = func(u SendUpdate) error {
		if u.State == StateSent {
			return errors.New("disk full")
		}
		return nil
	}
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	err := e.run(t, id, 1)
	if err == nil || isPermanent(err) {
		t.Errorf("handler = %v, want a retryable error", err)
	}
	if s := e.repo.send(id); s.State.Final() {
		t.Errorf("state = %s, want non-final", s.State)
	}
	checkWriteWarnedOnce(t, e.log.String(), id, "sent")
}

// checkWriteWarnedOnce checks that a failed sent or skipped Write is
// warned without the error: the handler returns it, so the scheduler logs
// it.
func checkWriteWarnedOnce(t *testing.T, logs string, id int64, outcome string) {
	t.Helper()
	want := "level=WARN msg=\"notification send attempt\" send_id=" + itoa64(id)
	if !strings.Contains(logs, want) || !strings.Contains(logs, "outcome="+outcome+" recorded=false") {
		t.Errorf("log = %s, want a warning with outcome=%s recorded=false", logs, outcome)
	}
	if strings.Contains(logs, "error=") {
		t.Errorf("log = %s, want no error attribute", logs)
	}
}

func TestHandleRetryingWriteFailsStillReturnsSendError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.repo.updateErr = func(SendUpdate) error { return errors.New("disk full") }
	e.chat.err = &SendError{Text: "chat: status 429"}
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	err := e.run(t, id, 1)
	if err == nil || isPermanent(err) || err.Error() != "chat: status 429" {
		t.Errorf("handler = %v, want the send error", err)
	}
}

func TestHandleStateWriteSurvivesCancel(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.chat.onSend = func(context.Context) { cancel() }
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	if err := e.svc.SendKind().Handler(ctx, job(id, 1)); err != nil {
		t.Fatalf("handler = %v, want nil", err)
	}
	if s := e.repo.send(id); s.State != StateSent {
		t.Errorf("state = %s, want sent after the handler ctx was cancelled", s.State)
	}
	e.tx.mu.Lock()
	defer e.tx.mu.Unlock()
	if n := len(e.tx.cancelled); n != 1 || e.tx.cancelled[0] || e.tx.deadlines[0] <= 0 || e.tx.deadlines[0] > 5*time.Second {
		t.Errorf("Write ctx cancelled=%v deadline left=%v, want live with at most 5s left", e.tx.cancelled, e.tx.deadlines)
	}
}

func TestHandleLogsNoData(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	n := testNotification()
	n.Title = "Title holds secret-title"
	n.Summary = "Summary holds secret-summary"
	n.Project = "secret-project"
	okID := e.repo.addSend(n, Email, []string{"a@example.com", "gone@example.com"}, StateQueued)
	if err := e.run(t, okID, 1); err != nil {
		t.Fatalf("handler = %v", err)
	}
	e.chat.err = &SendError{Text: "chat: request failed: Post \"https://chat.googleapis.com/v1/spaces/X/messages?key=K&token=T\""}
	failID := e.repo.addSend(n, Chat, []string{}, StateQueued)
	_ = e.run(t, failID, 1)
	skipID := e.repo.addSend(n, Email, []string{"gone@example.com"}, StateQueued)
	_ = e.run(t, skipID, 1)
	if err := e.hook(t, job(failID, 4), jobs.ReasonFailed, "chat: request failed: Post \"https://chat.googleapis.com/v1/spaces/X/messages?key=K&token=T\""); err != nil {
		t.Fatalf("hook = %v", err)
	}

	logs := e.log.String()
	lines := strings.Split(strings.TrimSpace(logs), "\n")
	if len(lines) != 4 {
		t.Errorf("log lines = %d, want one per attempt and one for the hook:\n%s", len(lines), logs)
	}
	for _, want := range []string{
		"send_id=" + itoa64(okID) + " channel=email attempt=1 outcome=sent",
		"send_id=" + itoa64(failID) + " channel=chat attempt=1 outcome=retrying",
		"send_id=" + itoa64(skipID) + " channel=email attempt=1 outcome=skipped",
		"send_id=" + itoa64(failID) + " reason=failed attempt=4 outcome=failed",
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
	for _, bad := range []string{"@example.com", "secret-", "https://", "googleapis", "key=", "token="} {
		if strings.Contains(logs, bad) {
			t.Errorf("log holds %q:\n%s", bad, logs)
		}
	}
}

func TestHookSetsFailed(t *testing.T) {
	t.Parallel()
	for _, reason := range []jobs.Reason{jobs.ReasonFailed, jobs.ReasonCancelled} {
		e := newEnv(t, true, true)
		id := e.repo.addSend(testNotification(), Chat, []string{}, StateRetrying)
		j := job(id, 3)
		if err := e.hook(t, j, reason, `chat: request failed: Post "https://chat.googleapis.com/v1/spaces/X/messages?key=K&token=T"`); err != nil {
			t.Fatalf("%s: hook = %v", reason, err)
		}
		s := e.repo.send(id)
		if s.State != StateFailed || s.Attempts != 3 || s.FinishedAt == nil || !s.FinishedAt.Equal(testNow) {
			t.Errorf("%s: send = %+v, want failed, 3 attempts, finished now", reason, s)
		}
		if s.LastError != `chat: request failed: Post "https://chat.googleapis.com"` {
			t.Errorf("%s: last error = %q, want scrubbed", reason, s.LastError)
		}
		if ups := e.repo.updateList(); len(ups) != 1 || ups[0].Skipped != nil {
			t.Errorf("%s: updates = %+v, want one keeping skipped", reason, ups)
		}
	}
}

func TestHookLeavesFinalSend(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateSent)
	before := e.repo.send(id)
	if err := e.hook(t, job(id, 4), jobs.ReasonFailed, "finish not recorded"); err != nil {
		t.Fatalf("hook = %v", err)
	}
	if after := e.repo.send(id); after.State != StateSent || after.LastError != before.LastError || after.Attempts != before.Attempts {
		t.Errorf("send = %+v, want unchanged %+v", after, before)
	}
}

func TestHookKeepsStoredLastErrorWhenEmpty(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	e.repo.sends[id].LastError = "chat: status 503"
	if err := e.hook(t, job(id, 0), jobs.ReasonCancelled, ""); err != nil {
		t.Fatalf("hook = %v", err)
	}
	if s := e.repo.send(id); s.State != StateFailed || s.LastError != "chat: status 503" || s.Attempts != 0 {
		t.Errorf("send = %+v, want failed keeping the stored error", s)
	}
}

func TestHookNULInLastError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	if err := e.hook(t, job(id, 1), jobs.ReasonFailed, "a\x00b"); err != nil {
		t.Fatalf("hook = %v", err)
	}
	if s := e.repo.send(id); s.LastError != "a\uFFFDb" {
		t.Errorf("last error = %q, want NUL as U+FFFD", s.LastError)
	}
}

func TestHookIgnoresBadPayloadAndMissingSend(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	j := job(1, 1)
	j.Payload = []byte("{")
	if err := e.hook(t, j, jobs.ReasonFailed, "x"); err != nil {
		t.Errorf("hook with a bad payload = %v, want nil", err)
	}
	if err := e.hook(t, job(77, 1), jobs.ReasonFailed, "x"); err != nil {
		t.Errorf("hook for a missing send = %v, want nil", err)
	}
}

func TestHookReturnsStoreError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	e.repo.updateErr = func(SendUpdate) error { return errors.New("disk full") }
	if err := e.hook(t, job(id, 1), jobs.ReasonFailed, "x"); err == nil {
		t.Error("hook = nil, want the store error")
	}
}

func TestErrorText(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	var seen []string
	e.svc.filter = func(s string, o secretfilter.Options) (string, error) {
		seen = append(seen, s)
		if o.ToolOutput || o.Identifiers != nil {
			t.Errorf("filter options = %+v, want none", o)
		}
		return secretfilter.Text(s, o)
	}

	long := strings.Repeat("é", 10<<10) + " https://evil.example/path?token=T" // URL after 16 KiB
	got := e.svc.errorText(long)
	if len(seen[0]) > 16<<10 || strings.Contains(seen[0], "evil.example") {
		t.Errorf("filter saw %d bytes holding the tail, want the raw text cut to 16 KiB first", len(seen[0]))
	}
	if len(got) > 1024 || !utf8.ValidString(got) {
		t.Errorf("errorText = %d bytes, valid=%v; want at most 1024 bytes of UTF-8", len(got), utf8.ValidString(got))
	}

	got = e.svc.errorText("x\x00y \xff https://h.example/p?token=T z")
	if strings.Contains(seen[1], "\x00") || !strings.Contains(seen[1], "x\uFFFDy") {
		t.Errorf("filter saw %q, want NUL as U+FFFD", seen[1])
	}
	if got != "x\uFFFDy \uFFFD https://h.example z" {
		t.Errorf("errorText = %q", got)
	}

	e.svc.filter = func(string, secretfilter.Options) (string, error) { return "", secretfilter.ErrInput }
	if got := e.svc.errorText("anything"); got != "error text withheld" {
		t.Errorf("errorText with a failing filter = %q", got)
	}
}

// skipRecipients are recipients whose email attempt
// skips gone@example.com as not_allowed and keeps a@example.com.
var skipRecipients = []string{"a@example.com", "gone@example.com"}

func TestHandleEarlyPermanentFailureRecordsSkips(t *testing.T) {
	t.Parallel()
	want := []Skipped{{"gone@example.com", ReasonNotAllowed}}
	tests := []struct {
		name  string
		setup func(e *env) int64
		text  string
	}{
		{"sanitiser", func(e *env) int64 {
			e.svc.publicURL = "http://ops.example.com"
			return e.repo.addSend(testNotification(), Email, skipRecipients, StateRetrying)
		}, "sanitiser failed"},
		{"builder", func(e *env) int64 {
			e.svc.buildChat = func(Message) ([]byte, error) { return nil, ErrChatTooLarge }
			return e.repo.addSend(testNotification(), Chat, []string{}, StateRetrying)
		}, "message too large"},
		{"channel not configured", func(e *env) int64 {
			delete(e.svc.notifiers, Email)
			return e.repo.addSend(testNotification(), Email, skipRecipients, StateRetrying)
		}, "channel not configured"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, true, true)
			id := tt.setup(e)
			err := e.run(t, id, 2)
			if !isPermanent(err) || err.Error() != tt.text {
				t.Fatalf("handler = %v, want permanent %q", err, tt.text)
			}
			if len(e.email.deliveries())+len(e.chat.deliveries()) != 0 {
				t.Error("sent after an early failure")
			}
			want := want
			if e.repo.send(id).Channel == Chat {
				want = []Skipped{}
			}
			ups := e.repo.updateList()
			if len(ups) != 1 || ups[0].State != "" || ups[0].Attempts != 2 || ups[0].LastError != nil ||
				ups[0].Skipped == nil || !slices.Equal(ups[0].Skipped, want) {
				t.Fatalf("updates = %+v, want one keeping state and error with attempts 2 and %+v", ups, want)
			}
			if s := e.repo.send(id); s.State != StateRetrying {
				t.Errorf("state = %s, want it left for the hook", s.State)
			}
		})
	}
}

func TestHandleEarlyFailureWriteErrorKeepsPermanentError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.svc.publicURL = "http://ops.example.com"
	e.repo.updateErr = func(SendUpdate) error { return errors.New("disk full") }
	id := e.repo.addSend(testNotification(), Email, skipRecipients, StateQueued)
	err := e.run(t, id, 1)
	if !isPermanent(err) || err.Error() != "sanitiser failed" {
		t.Errorf("handler = %v, want permanent \"sanitiser failed\"", err)
	}
	if logs := e.log.String(); !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "error=\"disk full\"") {
		t.Errorf("log = %s, want a warning with the write error", logs)
	}
}

func TestHandleEmptyPermanentSendError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.chat.err = &SendError{Text: "", Permanent: true}
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	err := e.run(t, id, 1)
	if !isPermanent(err) || err.Error() != "send failed" {
		t.Errorf("handler = %v, want permanent \"send failed\"", err)
	}
	if s := e.repo.send(id); s.State != StateQueued || s.LastError != "send failed" {
		t.Errorf("send = %s %q, want the state left alone with \"send failed\"", s.State, s.LastError)
	}
}

func TestHandleLogsUnchangedWhenRowAlreadyFinal(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	e.chat.onSend = func(context.Context) {
		e.repo.mu.Lock()
		e.repo.sends[id].State = StateFailed
		e.repo.mu.Unlock()
	}
	if err := e.run(t, id, 1); err != nil {
		t.Fatalf("handler = %v, want nil", err)
	}
	logs := e.log.String()
	if !strings.Contains(logs, "outcome=unchanged") || strings.Contains(logs, "outcome=sent") {
		t.Errorf("log = %s, want outcome=unchanged", logs)
	}
}

func TestHandleRetryingWriteFailureIsWarned(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.repo.updateErr = func(SendUpdate) error {
		return errors.New("write failed for https://h.example/p?token=T")
	}
	e.chat.err = &SendError{Text: "chat: status 429"}
	id := e.repo.addSend(testNotification(), Chat, []string{}, StateQueued)
	_ = e.run(t, id, 1)
	logs := e.log.String()
	want := "level=WARN msg=\"notification send attempt\" send_id=" + itoa64(id) +
		" channel=chat attempt=1 outcome=retrying recorded=false error=\"write failed for https://h.example\""
	if !strings.Contains(logs, want) {
		t.Errorf("log = %s\nwant %s", logs, want)
	}
	if strings.Contains(logs, "token=") {
		t.Errorf("log holds the query: %s", logs)
	}
}
