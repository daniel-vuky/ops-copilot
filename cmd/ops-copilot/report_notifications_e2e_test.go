package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// realNewNotifiers is the binary's newNotifiers, kept before any test
// replaces it: package variables are set before TestMain runs.
var realNewNotifiers = newNotifiers

// The non-secret targets of the test notifiers.
const (
	noticeEmailTarget = "smtp.example.test:587 · notify@example.test"
	noticeChatTarget  = "space AAAAexample"
)

// testNotifier is the transport of one channel in these tests: it records
// each Delivery it is given and sends nothing. Everything before it is the
// binary's own: the queue, the scheduler, the sanitiser and the builders.
type testNotifier struct {
	channel notify.Channel
	target  string

	mu     sync.Mutex
	got    []notify.Delivery
	answer error
	gate   chan struct{} // when not nil, Send waits until it is closed
}

func newTestEmail() *testNotifier {
	return &testNotifier{channel: notify.Email, target: noticeEmailTarget}
}

func newTestChat() *testNotifier {
	return &testNotifier{channel: notify.Chat, target: noticeChatTarget}
}

func (n *testNotifier) Channel() notify.Channel { return n.channel }

func (n *testNotifier) Target() string { return n.target }

func (n *testNotifier) Send(ctx context.Context, d notify.Delivery) ([]notify.Refusal, error) {
	n.mu.Lock()
	n.got = append(n.got, d)
	answer, gate := n.answer, n.gate
	n.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, &notify.SendError{Text: "the test held this send"}
		}
	}
	return nil, answer
}

// deliveries returns what n was given so far, in order.
func (n *testNotifier) deliveries() []notify.Delivery {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.got)
}

// failWith makes every later Send answer err, nil for a success.
func (n *testNotifier) failWith(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.answer = err
}

// holdSends makes every later Send of ns wait, which leaves its row queued,
// until the function it returns is called, or the test ends.
func holdSends(t *testing.T, ns ...*testNotifier) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	set := func(g chan struct{}) {
		for _, n := range ns {
			n.mu.Lock()
			n.gate = g
			n.mu.Unlock()
		}
	}
	set(gate)
	release = sync.OnceFunc(func() {
		set(nil)
		close(gate)
	})
	t.Cleanup(release)
	return release
}

// useNotifiers makes ns the configured channels, in place of the transports
// newNotifiers builds, until the test ends.
func useNotifiers(t *testing.T, ns ...*testNotifier) {
	t.Helper()
	newNotifiers = func(config.Config) ([]notify.Notifier, error) {
		out := make([]notify.Notifier, len(ns))
		for i, n := range ns {
			out[i] = n
		}
		return out, nil
	}
	t.Cleanup(func() { newNotifiers = realNewNotifiers })
}

// noticesEnv is runsEnv with the SMTP_FROM an email Notifier needs. Its
// SMTP_HOST is a closed loopback port, so a server that did not use the test
// notifiers would still send nothing off the host.
func noticesEnv(t *testing.T, dir string) map[string]string {
	t.Helper()
	env := runsEnv(dir)
	maps.Copy(env, map[string]string{
		"SMTP_HOST": "127.0.0.1",
		"SMTP_PORT": strings.TrimPrefix(freeAddr(t), "127.0.0.1:"),
		"SMTP_FROM": "notify@example.test",
	})
	return env
}

// noticeLogSecrets are the texts and addresses no log line of these tests
// may hold (ADR 0030 decision 6, ADR 0017 decision 18).
func noticeLogSecrets() map[string]string {
	secrets := runLogSecrets()
	maps.Copy(secrets, map[string]string{
		"admin email":  stackAdmin,
		"mail from":    "notify@example.test",
		"email target": noticeEmailTarget,
		"chat target":  noticeChatTarget,
	})
	return secrets
}

// investigatorFunc is an investigator made of one function.
type investigatorFunc func(ctx context.Context, req investigations.Request) (investigations.Outcome, error)

func (f investigatorFunc) Investigate(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
	return f(ctx, req)
}

// decodedEmail is an email as its reader sees it.
type decodedEmail struct{ to, subject, body string }

// decodeEmail parses the bytes of an email and decodes its body, with LF
// line ends.
func decodeEmail(t *testing.T, raw []byte) decodedEmail {
	t.Helper()
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("read email: %v\n%s", err, raw)
	}
	if got := m.Header.Get("Content-Transfer-Encoding"); got != "quoted-printable" {
		t.Fatalf("Content-Transfer-Encoding %q, want quoted-printable", got)
	}
	body, err := io.ReadAll(quotedprintable.NewReader(m.Body))
	if err != nil {
		t.Fatalf("decode the email body: %v\n%s", err, raw)
	}
	return decodedEmail{
		to:      m.Header.Get("To"),
		subject: m.Header.Get("Subject"),
		body:    strings.ReplaceAll(string(body), "\r\n", "\n"),
	}
}

// decodedCard is what a Chat card shows, with its HTML escapes kept.
type decodedCard struct{ title, subtitle, text, url string }

// decodeCard reads the one card of a Chat message: a paragraph, then a
// button.
func decodeCard(t *testing.T, raw []byte) decodedCard {
	t.Helper()
	var m struct {
		CardsV2 []struct {
			Card struct {
				Header struct {
					Title    string `json:"title"`
					Subtitle string `json:"subtitle"`
				} `json:"header"`
				Sections []struct {
					Widgets []struct {
						TextParagraph struct {
							Text string `json:"text"`
						} `json:"textParagraph"`
						ButtonList struct {
							Buttons []struct {
								OnClick struct {
									OpenLink struct {
										URL string `json:"url"`
									} `json:"openLink"`
								} `json:"onClick"`
							} `json:"buttons"`
						} `json:"buttonList"`
					} `json:"widgets"`
				} `json:"sections"`
			} `json:"card"`
		} `json:"cardsV2"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode the card: %v\n%s", err, raw)
	}
	if len(m.CardsV2) != 1 || len(m.CardsV2[0].Card.Sections) != 1 ||
		len(m.CardsV2[0].Card.Sections[0].Widgets) != 2 ||
		len(m.CardsV2[0].Card.Sections[0].Widgets[1].ButtonList.Buttons) != 1 {
		t.Fatalf("card %s; want one, with a paragraph and one button", raw)
	}
	card := m.CardsV2[0].Card
	return decodedCard{
		title:    card.Header.Title,
		subtitle: card.Header.Subtitle,
		text:     card.Sections[0].Widgets[0].TextParagraph.Text,
		url:      card.Sections[0].Widgets[1].ButtonList.Buttons[0].OnClick.OpenLink.URL,
	}
}

// onlyDelivery returns the one Delivery n was given, failing for any other
// number.
func onlyDelivery(t *testing.T, n *testNotifier) notify.Delivery {
	t.Helper()
	got := n.deliveries()
	if len(got) != 1 {
		t.Fatalf("%d %s messages, want 1", len(got), n.channel)
	}
	return got[0]
}

// waitDelivery reads the detail at path as b until the run shown has a
// delivery in the states email and chat, and returns it.
func waitDelivery(t *testing.T, b *stackBrowser, path, email, chat string) screenDetail {
	t.Helper()
	var (
		d    screenDetail
		seen bool
	)
	defer func() {
		if !seen && d.Run != nil {
			last, _ := json.Marshal(d.Run.Delivery)
			t.Logf("last delivery of GET %s: %s", path, last)
		}
	}()
	waitFor(t, "GET "+path+" with email "+email+" and chat "+chat, func() bool {
		d = readScreen[screenDetail](t, b, path)
		if d.Run == nil || len(d.Run.Delivery.Channels) != 2 {
			t.Fatalf("GET %s: run %+v; want one with two channels", path, d.Run)
		}
		c := d.Run.Delivery.Channels
		seen = c[0].State == email && c[1].State == chat
		return seen
	})
	return d
}

// wantChannel fails unless c is channel with target, in state after
// attempts attempts, to recipients, with a time exactly when it is settled
// or retrying and nobody skipped. A null list fails: the answer has [] for
// none.
func wantChannel(t *testing.T, what string, c screenChannel, channel, target, state string, attempts int, recipients ...string) {
	t.Helper()
	if c.Channel != channel || c.Target == nil || *c.Target != target || c.State != state || c.Attempts != attempts ||
		!slices.Equal(c.Recipients, recipients) || len(c.Skipped) != 0 || (c.At != nil) != (state != "waiting") {
		t.Errorf("%s: channel %+v (target %s); want %s to %q, %s after %d attempts, recipients %v",
			what, c, orNull(c.Target), channel, target, state, attempts, recipients)
	}
	if c.Recipients == nil || c.Skipped == nil {
		t.Errorf("%s: %s: recipients null %v, skipped null %v; want lists", what, channel, c.Recipients == nil, c.Skipped == nil)
	}
}

// orNull returns *s for a message, or "null".
func orNull(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
}

// resendRun returns d's resend_run, 0 for null.
func resendRun(d screenDetail) int {
	if d.ResendRun == nil {
		return 0
	}
	return *d.ResendRun
}

// deliveryRow is a stored delivery with its run and its notification.
type deliveryRow struct {
	investigation, number        int
	requestedBy, kind, createdBy string
}

// deliveryRows returns every stored delivery, in order.
func (e *runsE2E) deliveryRows() []deliveryRow {
	e.t.Helper()
	rows, err := e.db.Reader().QueryContext(context.Background(),
		`SELECT r.investigation_id, r.number, COALESCE(d.requested_by, ''), n.kind, COALESCE(n.created_by, '')
		   FROM investigation_deliveries d
		   JOIN investigation_runs r ON r.id = d.run_id
		   JOIN notifications n ON n.id = d.notification_id
		  ORDER BY d.id`)
	if err != nil {
		e.t.Fatalf("read deliveries: %v", err)
	}
	var out []deliveryRow
	for rows.Next() {
		var r deliveryRow
		if err := rows.Scan(&r.investigation, &r.number, &r.requestedBy, &r.kind, &r.createdBy); err != nil {
			e.t.Fatalf("scan delivery: %v", err)
		}
		out = append(out, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		e.t.Fatalf("read deliveries: %v", err)
	}
	return out
}

// TestReportNotificationE2E: the report of a run reaches the project's
// recipient and the Chat space with its links removed and its markup
// escaped, and with nothing of the evidence, the finding or the fix (ADR
// 0030 decisions 1 to 4 and 11, ADR 0003 §6, ADR 0017 decisions 14 to 16).
func TestReportNotificationE2E(t *testing.T) {
	const (
		summary = "The volume is <b>full</b> & slow, see https://evil.example.com/x?y=1 or " +
			"evil.example.net or <https://evil.example.com|click> now."
		sentSummary = "The volume is <b>full</b> & slow, see [link removed] or " +
			"[link removed] or <[link removed]> now."
		sentHTML = "The volume is &lt;b&gt;full&lt;/b&gt; &amp; slow, see [link removed] or " +
			"[link removed] or &lt;[link removed]&gt; now."
		link = stackOrigin + "/investigations/1"

		findingMark  = "FINDINGBANDICOOT"
		fixMark      = "FIXBANDICOOT"
		evidenceMark = "EVIDENCEBANDICOOT"
	)
	keepDefaultLogger(t)
	answer, err := json.Marshal(map[string]any{
		"summary": summary,
		"finding": "The finding is " + findingMark + ".",
		"fix":     map[string]string{"kind": "text", "text": "The fix is " + fixMark + "."},
	})
	if err != nil {
		t.Fatalf("marshal the report: %v", err)
	}
	useInvestigator(t, investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		if a := req.Tools.Call(ctx, req.Run, "search_docs", json.RawMessage(`{"query":"`+evidenceMark+`"}`)); a.IsError() {
			return investigations.Outcome{}, errors.New("search_docs answered " + string(a.Outcome))
		}
		out := investigations.Outcome{Text: string(answer)}
		return out, req.Turn(ctx, investigations.TurnReport{Usage: runsTurn1, Final: true, Text: out.Text})
	}))
	email, chat := newTestEmail(), newTestChat()
	useNotifiers(t, email, chat)
	e := startRunsE2E(t, noticesEnv(t, t.TempDir()))
	shop, err := e.projects.Create(t.Context(), projects.Core{Name: runsProject, NewRelicApps: []string{runsApp}})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := e.projects.SetRecipients(t.Context(), shop.ID, []string{runsRecipient}); err != nil {
		t.Fatalf("set recipients: %v", err)
	}

	e.alert(e.newRelicToken(), "e2e-report-0001", runsTitle, runsApp)
	r := e.waitRun(1, 1, investigations.RunReported)
	// The texts that must not be sent, and the links that must be removed,
	// are in the stored run: the secret filter took none of them.
	steps, err := e.store.Steps(t.Context(), r.ID)
	if err != nil || len(steps) != 1 || !strings.Contains(steps[0].Arguments, evidenceMark) {
		t.Fatalf("steps = %+v, %v; want one whose arguments hold %s", steps, err, evidenceMark)
	}
	if r.Report.Summary != summary || !strings.Contains(r.Report.Finding, findingMark) ||
		!strings.Contains(r.Report.Fix, fixMark) {
		t.Fatalf("report = %+v; want the investigator's", r.Report)
	}
	waitDelivery(t, e.signedIn(stackMember), "/api/investigations/1", "sent", "sent")
	logs := e.stopAndLogs()

	toEmail, toChat := onlyDelivery(t, email), onlyDelivery(t, chat)
	if !slices.Equal(toEmail.Recipients, []string{runsRecipient}) || len(toChat.Recipients) != 0 {
		t.Errorf("recipients: email %v, chat %v; want [%s] and none", toEmail.Recipients, toChat.Recipients, runsRecipient)
	}
	gotEmail := decodeEmail(t, toEmail.Body)
	wantEmail := decodedEmail{
		to:      runsRecipient,
		subject: "[Ops Copilot] Report: " + runsTitle,
		body: "Report: " + runsTitle + "\nSeverity: high\nProject: " + runsProject + "\n\n" +
			sentSummary + "\n\n" + link + "\n",
	}
	if gotEmail != wantEmail {
		t.Errorf("email = %+v\nwant %+v", gotEmail, wantEmail)
	}
	wantCard := decodedCard{title: "Report: " + runsTitle, subtitle: "high · " + runsProject, text: sentHTML, url: link}
	if got := decodeCard(t, toChat.Body); got != wantCard {
		t.Errorf("card = %+v\nwant %+v", got, wantCard)
	}

	// The whole of each message, the headers and the fallback text included.
	for name, msg := range map[string]string{
		"email":     gotEmail.to + "\n" + gotEmail.subject + "\n" + gotEmail.body,
		"raw email": string(toEmail.Body),
		"card":      string(toChat.Body),
	} {
		for _, bad := range []string{"evil.example", findingMark, fixMark, evidenceMark} {
			if strings.Contains(msg, bad) {
				t.Errorf("the %s holds %q:\n%s", name, bad, msg)
			}
		}
		if n := strings.Count(msg, "://"); n != 1 || !strings.Contains(msg, link) {
			t.Errorf("the %s holds %d URLs, want only %s:\n%s", name, n, link, msg)
		}
	}
	if strings.Contains(string(toChat.Body), "<b>") {
		t.Errorf("the card holds an unescaped <b>: %s", toChat.Body)
	}

	wantNoErrorLine(t, logs)
	secrets := noticeLogSecrets()
	maps.Copy(secrets, map[string]string{
		"summary": "The volume is", "summary link": "evil.example",
		"finding": findingMark, "fix": fixMark, "evidence": evidenceMark,
	})
	assertLogOmits(t, logs, secrets)
}

// TestResendReportE2E: a member and an admin resend the latest report
// through the route behind the /api guard, once at a time, past a later run
// that has none; each resend is recorded with who asked (ADR 0030 decisions
// 5 to 7, ADR 0007 §5 and §6).
func TestResendReportE2E(t *testing.T) {
	const (
		detail  = "/api/investigations/1"
		resend1 = "/api/investigations/1/runs/1/resend"
		resend2 = "/api/investigations/1/runs/2/resend"

		// Of the refusals that answer 409 duplicate.
		pending   = "still being sent"
		notLatest = "only the latest finished run"
	)
	keepDefaultLogger(t)
	// Run 1 of the investigation reports; a rerun fails for good.
	report := newTestInvestigator(false)
	var calls atomic.Int32
	useInvestigator(t, investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		if calls.Add(1) > 1 {
			return investigations.Outcome{}, fmt.Errorf("test investigator: %w", investigations.ErrPermanent)
		}
		return report.Investigate(ctx, req)
	}))
	email, chat := newTestEmail(), newTestChat()
	useNotifiers(t, email, chat)
	e := startRunsE2E(t, noticesEnv(t, t.TempDir()))
	if _, err := e.projects.SetRecipients(t.Context(), projects.UnassignedID, []string{runsRecipient}); err != nil {
		t.Fatalf("set the recipients of Unassigned: %v", err)
	}
	e.alert(e.newRelicToken(), "e2e-resend-0001", runsTitle)
	run1 := e.waitRun(1, 1, investigations.RunReported)
	member, admin := e.signedIn(stackMember), e.signedIn(stackAdmin)

	// wantDelivery fails unless d can resend run 1 and shows a delivery asked
	// for by who ("" for the automatic send), in state on both channels.
	wantDelivery := func(what string, d screenDetail, who, state string, attempts int) {
		t.Helper()
		if d.Run == nil || len(d.Run.Delivery.Channels) != 2 {
			t.Fatalf("%s: run %+v; want one with two channels", what, d.Run)
		}
		dl := d.Run.Delivery
		if got := resendRun(d); got != 1 {
			t.Errorf("%s: resend_run %d, want 1", what, got)
		}
		if (dl.RequestedBy == nil) != (who == "") || (who != "" && orNull(dl.RequestedBy) != who) ||
			(dl.RequestedAt == nil) != (who == "") {
			t.Errorf("%s: requested by %s at %s, want by %q", what, orNull(dl.RequestedBy), orNull(dl.RequestedAt), who)
		}
		wantChannel(t, what, dl.Channels[0], "email", noticeEmailTarget, state, attempts, runsRecipient)
		wantChannel(t, what, dl.Channels[1], "chat", noticeChatTarget, state, attempts)
	}
	// wantRefused fails unless res refuses a resend with 409 duplicate for
	// reason, pending or notLatest, and not for another one.
	wantRefused := func(what string, res *http.Response, body []byte, reason string) {
		t.Helper()
		wantRefusal(t, what, res, body, http.StatusConflict, "duplicate")
		if !strings.Contains(string(body), reason) {
			t.Errorf("%s: body %s, want the refusal %q", what, body, reason)
		}
	}
	rows := []deliveryRow{{investigation: 1, number: 1, kind: "report"}}
	// wantRows fails unless the stored deliveries, and the notifications, are
	// those of rows and no more.
	wantRows := func(what string) {
		t.Helper()
		if got := e.deliveryRows(); !slices.Equal(got, rows) {
			t.Errorf("%s: deliveries %+v, want %+v", what, got, rows)
		}
		if got := e.notices(); len(got) != len(rows) {
			t.Errorf("%s: %d notifications, want %d", what, len(got), len(rows))
		}
	}

	d := waitDelivery(t, member, detail, "sent", "sent")
	wantDelivery("the automatic send", d, "", "sent", 1)
	wantRows("the automatic send")

	// The guard refuses before anything is queued.
	res, body := member.do(http.MethodPost, resend1, nil)
	wantRefusal(t, "a resend without CSRF", res, body, http.StatusForbidden, "csrf")
	signedOut := &stackBrowser{
		browser: &browser{t: t, srv: member.srv, client: member.client, cookies: map[string]string{}},
		csrf:    member.csrf,
	}
	res, body = signedOut.call(http.MethodPost, resend1, nil)
	wantRefusal(t, "a resend signed out", res, body, http.StatusUnauthorized, "unauthenticated")
	wantRows("after the refusals of the guard")

	// Two resends in a row, the sends of the first still queued.
	release := holdSends(t, email, chat)
	res, body = member.call(http.MethodPost, resend1, nil)
	wantRun(t, "the member's resend", res, body, run1.ID, 1, "reported")
	res, body = member.call(http.MethodPost, resend1, nil)
	wantRefused("a second resend at once", res, body, pending)
	rows = append(rows, deliveryRow{1, 1, stackMember, "report", stackMember})
	wantRows("after two resends in a row")
	wantDelivery("the member's resend, queued", readScreen[screenDetail](t, member, detail), stackMember, "waiting", 0)
	release()
	d = waitDelivery(t, member, detail, "sent", "sent")
	wantDelivery("the member's resend", d, stackMember, "sent", 1)

	res, body = admin.call(http.MethodPost, resend1, nil)
	wantRun(t, "the admin's resend", res, body, run1.ID, 1, "reported")
	rows = append(rows, deliveryRow{1, 1, stackAdmin, "report", stackAdmin})
	wantRows("after the admin's resend")
	d = waitDelivery(t, admin, detail, "sent", "sent")
	wantDelivery("the admin's resend", d, stackAdmin, "sent", 1)

	// Run 2 fails with no report: run 1 stays the one to resend.
	res, body = member.call(http.MethodPost, "/api/investigations/1/runs", nil)
	wantRun(t, "a rerun", res, body, 0, 2, "queued")
	run2 := e.waitRun(1, 2, investigations.RunFailed)
	if run2.EndReason != investigations.ReasonInvestigatorFailed || run2.Report != (investigations.Report{}) {
		t.Errorf("run 2 = %+v, want failed with investigator_failed and no report", run2)
	}
	rows = append(rows, deliveryRow{investigation: 1, number: 2, kind: "report"})
	wantRows("after run 2")
	d = waitDelivery(t, member, detail, "sent", "sent")
	if d.Run.Number != 2 {
		t.Errorf("the detail shows run %d, want 2", d.Run.Number)
	}
	wantDelivery("run 2", d, "", "sent", 1)
	res, body = member.call(http.MethodPost, resend2, nil)
	wantRefused("a resend of run 2", res, body, notLatest)
	wantRows("after the refused resend of run 2")

	// Run 1 is resent, and its email will be tried again in a minute.
	email.failWith(&notify.SendError{Text: "synthetic refusal"})
	res, body = member.call(http.MethodPost, resend1, nil)
	wantRun(t, "a resend of run 1 past run 2", res, body, run1.ID, 1, "reported")
	rows = append(rows, deliveryRow{1, 1, stackMember, "report", stackMember})
	d = waitDelivery(t, member, detail+"?run=1", "retrying", "sent")
	if d.Run.Number != 1 || resendRun(d) != 1 || orNull(d.Run.Delivery.RequestedBy) != stackMember {
		t.Errorf("?run=1: run %d, resend_run %d, requested by %s; want 1, 1 and the member",
			d.Run.Number, resendRun(d), orNull(d.Run.Delivery.RequestedBy))
	}
	wantChannel(t, "?run=1", d.Run.Delivery.Channels[0], "email", noticeEmailTarget, "retrying", 1, runsRecipient)
	wantChannel(t, "?run=1", d.Run.Delivery.Channels[1], "chat", noticeChatTarget, "sent", 1)
	res, body = member.call(http.MethodPost, resend1, nil)
	wantRefused("a resend while the email is retrying", res, body, pending)
	wantRows("after the refused resend")

	logs := e.stopAndLogs()
	for _, n := range []*testNotifier{email, chat} {
		if got := n.deliveries(); len(got) != len(rows) {
			t.Errorf("%d %s messages, want %d, one for each delivery", len(got), n.channel, len(rows))
		}
	}
	for _, got := range email.deliveries() {
		if !slices.Equal(got.Recipients, []string{runsRecipient}) {
			t.Errorf("an email went to %v, want [%s]", got.Recipients, runsRecipient)
		}
	}
	resent := runLines(t, logs, "investigations: report resent")
	if len(resent) != 3 {
		t.Errorf("report resent lines = %v, want 3", resent)
	}
	for _, l := range resent {
		if l["level"] != "INFO" || l["investigation_id"] != float64(1) || l["run_id"] != float64(run1.ID) ||
			l["number"] != float64(1) {
			t.Errorf("report resent line = %v, want an INFO of run %d, number 1", l, run1.ID)
		}
	}
	wantNoErrorLine(t, logs)
	assertLogOmits(t, logs, noticeLogSecrets())
}

// TestDeliveryChannelsWiredE2E: the screen shows the channels this server
// has, and what the end of an open run will send: the email's target and
// the project's recipient, and Chat as not configured (ADR 0030 decision
// 7).
func TestDeliveryChannelsWiredE2E(t *testing.T) {
	keepDefaultLogger(t)
	useInvestigator(t, newTestInvestigator(true)) // the run stays open
	email := newTestEmail()
	useNotifiers(t, email)
	e := startRunsE2E(t, noticesEnv(t, t.TempDir()))
	if _, err := e.projects.SetRecipients(t.Context(), projects.UnassignedID, []string{runsRecipient}); err != nil {
		t.Fatalf("set the recipients of Unassigned: %v", err)
	}
	e.alert(e.newRelicToken(), "e2e-channels-0001", runsTitle)
	e.waitRun(1, 1, investigations.RunInvestigating)

	d := readScreen[screenDetail](t, e.signedIn(stackMember), "/api/investigations/1")
	if d.Run == nil || d.Run.State != "investigating" || d.ResendRun != nil || len(d.Run.Delivery.Channels) != 2 {
		t.Fatalf("resend_run %d, run %+v; want none and an open run with two channels", resendRun(d), d.Run)
	}
	wantChannel(t, "an open run", d.Run.Delivery.Channels[0], "email", noticeEmailTarget, "waiting", 0, runsRecipient)
	c := d.Run.Delivery.Channels[1]
	if c.Channel != "chat" || c.State != "not_configured" || c.Target != nil || c.Recipients == nil ||
		len(c.Recipients) != 0 || c.Attempts != 0 || c.At != nil {
		t.Errorf("chat = %+v (target %s), want not_configured with a null target", c, orNull(c.Target))
	}

	logs := e.stopAndLogs()
	if got := email.deliveries(); len(got) != 0 {
		t.Errorf("%d emails for an open run, want none", len(got))
	}
	assertLogOmits(t, logs, noticeLogSecrets())
}

// lastAttemptNext makes the next attempt of run's job its last of three, and
// runsRecipient the recipient of Unassigned, in the store in the DATA_DIR of
// env, which no server uses yet.
func lastAttemptNext(t *testing.T, env map[string]string, run investigations.Run) {
	t.Helper()
	cfg, err := config.Load(envOf(env))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	db, err := sqlite.Open(t.Context(), sqlite.Options{Dir: cfg.DataDir, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()
	if _, err := newProjectsService(cfg, db, clock.System{}).
		SetRecipients(t.Context(), projects.UnassignedID, []string{runsRecipient}); err != nil {
		t.Fatalf("set the recipients of Unassigned: %v", err)
	}
	err = db.Write(t.Context(), func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		res, err := q.ExecContext(ctx, "UPDATE jobs SET attempts = 2 WHERE kind = ? AND state = 'queued' AND id = "+
			"(SELECT job_id FROM investigation_runs WHERE id = ?)", investigations.RunKind, run.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err == nil && n != 1 {
			err = fmt.Errorf("%d jobs changed, want 1", n)
		}
		return err
	})
	if err != nil {
		t.Fatalf("set the attempts of the run's job: %v", err)
	}
}

// TestReportAfterHookE2E: a run whose job fails for good is ended by the
// failure hook, in the scheduler's own Write, which also queues its one
// notification with the sentence of its reason (ADR 0030 decisions 1, 2 and
// 4, ADR 0024 §11).
func TestReportAfterHookE2E(t *testing.T) {
	const (
		sentence = "The investigator stopped with an error, so there is no report."
		link     = stackOrigin + "/investigations/1"
	)
	keepDefaultLogger(t)
	useInvestigator(t, investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		// A provisional finding, which the run must not keep or send.
		if err := req.Turn(ctx, investigations.TurnReport{Usage: runsTurn1, Text: runsReport}); err != nil {
			return investigations.Outcome{}, err
		}
		return investigations.Outcome{}, errors.New("test investigator: broken")
	}))
	email, chat := newTestEmail(), newTestChat()
	useNotifiers(t, email, chat)
	env := noticesEnv(t, t.TempDir())
	seeded := seedRun(t, env["DATA_DIR"], false)
	lastAttemptNext(t, env, seeded)
	e := startRunsE2E(t, env)

	r := e.waitRun(1, 1, investigations.RunFailed)
	if r.ID != seeded.ID || r.EndReason != investigations.ReasonInvestigatorFailed || r.Report != (investigations.Report{}) ||
		r.Spend.Turns != 1 {
		t.Errorf("run = %+v; want run %d failed with investigator_failed after a turn, with no report", r, seeded.ID)
	}
	job, found, err := e.sched.Get(t.Context(), investigations.RunKind, r.JobID)
	if err != nil || !found || job.State != jobs.StateFailed || job.Attempts != 3 {
		t.Errorf("job = %+v, found %v, error %v; want failed at attempt 3", job, found, err)
	}
	d := waitDelivery(t, e.signedIn(stackMember), "/api/investigations/1", "sent", "sent")
	if d.Run.EndReason != "investigator_failed" || d.ResendRun != nil || d.Run.Delivery.RequestedBy != nil {
		t.Errorf("run %+v, resend_run %d; want investigator_failed, sent by nobody, and no run to resend", d.Run, resendRun(d))
	}
	wantChannel(t, "after the hook", d.Run.Delivery.Channels[0], "email", noticeEmailTarget, "sent", 1, runsRecipient)
	wantChannel(t, "after the hook", d.Run.Delivery.Channels[1], "chat", noticeChatTarget, "sent", 1)

	want := queuedNotice{kind: "report", title: "Investigation failed: " + runsTitle, summary: sentence,
		link: "/investigations/1", project: "Unassigned", severity: "high", recipients: `["` + runsRecipient + `"]`}
	if got := e.notices(); len(got) != 1 || got[0] != want {
		t.Errorf("notifications = %+v, want one %+v", got, want)
	}
	if got := e.deliveryRows(); !slices.Equal(got, []deliveryRow{{investigation: 1, number: 1, kind: "report"}}) {
		t.Errorf("deliveries = %+v, want the automatic one of run 1", got)
	}
	logs := e.stopAndLogs()

	wantBody := "Investigation failed: " + runsTitle + "\nSeverity: high\nProject: Unassigned\n\n" +
		sentence + "\n\n" + link + "\n"
	if got := decodeEmail(t, onlyDelivery(t, email).Body); got.body != wantBody {
		t.Errorf("email body = %q, want %q", got.body, wantBody)
	}
	wantCard := decodedCard{title: "Investigation failed: " + runsTitle, subtitle: "high · Unassigned", text: sentence, url: link}
	if got := decodeCard(t, onlyDelivery(t, chat).Body); got != wantCard {
		t.Errorf("card = %+v, want %+v", got, wantCard)
	}
	// The hook logs nothing, so only an attempt that ended the run itself
	// would write this line.
	if l := runLines(t, logs, "investigations: run ended"); len(l) != 0 {
		t.Errorf("run ended lines = %v, want none: the hook ends this run", l)
	}
	if l := runLines(t, logs, "job failed"); len(l) != 1 || l[0]["kind"] != investigations.RunKind {
		t.Errorf("job failed lines = %v, want one of %s", l, investigations.RunKind)
	}
	assertLogOmits(t, logs, noticeLogSecrets())
}
