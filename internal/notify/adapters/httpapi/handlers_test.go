package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/notify/adapters/httpapi"
	notifysqlite "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/sqlite"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// apiNow is the time of every write of these tests, on a whole second.
var apiNow = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

// apiClock is a clock.Clock that always returns t.
type apiClock struct{ t time.Time }

func (c apiClock) Now() time.Time { return c.t }

// The people and places of these tests. Only example domains appear here.
var (
	apiAdmin  = auth.Principal{Email: "lead@example.com", Name: "Lead Example", Role: auth.RoleAdmin}
	apiMember = auth.Principal{Email: "mia@example.org", Name: "Mia Example", Role: auth.RoleMember}
)

const (
	apiPublicURL = "https://ops.example.com"
	apiDisplayTZ = "Asia/Ho_Chi_Minh"
	apiMailFrom  = "notify@example.com"
	emailTarget  = "smtp.example.com:587 · notify@example.com"
	chatTarget   = "space AAAAexample"
)

// chatURLError is the text of a transport error that quotes the whole
// Chat webhook URL, key and token included, as a *url.Error would.
const chatURLError = `Post "https://chat.googleapis.com/v1/spaces/X/messages?key=K&token=T": dial tcp`

// fakeNotifier is a Notifier of one channel whose every Send returns err.
type fakeNotifier struct {
	ch     notify.Channel
	target string
	err    error

	mu    sync.Mutex
	calls int
}

func (n *fakeNotifier) Channel() notify.Channel { return n.ch }

func (n *fakeNotifier) Target() string { return n.target }

func (n *fakeNotifier) Send(context.Context, notify.Delivery) ([]notify.Refusal, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls++
	return nil, n.err
}

func (n *fakeNotifier) Calls() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.calls
}

// apiMux is the APIMux of these tests: a plain mux, with the Principal put
// in the context by apiEnv.serve as the /api guard would.
type apiMux struct{ mux *http.ServeMux }

func (m apiMux) HandleAPI(pattern string, h http.Handler) { m.mux.Handle(pattern, h) }

// apiLogs is a bytes.Buffer safe for concurrent writes.
type apiLogs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *apiLogs) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *apiLogs) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// recordingJobs passes Enqueue on to the scheduler and keeps the job ids.
type recordingJobs struct {
	inner *jobs.Scheduler

	mu  sync.Mutex
	ids []int64
}

func (r *recordingJobs) Enqueue(ctx context.Context, kind string, payload []byte,
	opts ...jobs.EnqueueOption,
) (int64, error) {
	id, err := r.inner.Enqueue(ctx, kind, payload, opts...)
	if err == nil {
		r.mu.Lock()
		r.ids = append(r.ids, id)
		r.mu.Unlock()
	}
	return id, err
}

func (r *recordingJobs) all() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.ids...)
}

// apiEnv is the notifications API on the real service, the SQLite store
// and the real scheduler, with the notify.send kind registered. The
// scheduler runs only when the test calls runScheduler, so a queued test
// send stays queued otherwise.
type apiEnv struct {
	t      *testing.T
	db     *platformsqlite.DB
	st     *notifysqlite.Store
	sched  *jobs.Scheduler
	jobs   *recordingJobs
	svc    *notify.Service
	mux    *http.ServeMux
	logs   *apiLogs
	logger *slog.Logger
}

// newAPIEnv builds the API with notifiers (none means no channel is
// configured).
func newAPIEnv(t *testing.T, notifiers ...notify.Notifier) *apiEnv {
	t.Helper()
	logs := &apiLogs{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        t.TempDir(),
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Close is idempotent, so a test may close db early to make the store
	// fail.
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	// The scheduler stores error texts as the handler gives them: Scrub is
	// the identity, so a clean jobs.last_error proves the service never
	// hands the scheduler a raw URL (the binary's Scrub would hide it).
	sched := jobs.New(platformsqlite.NewJobStore(db), db, jobs.Options{
		Clock:  apiClock{apiNow},
		Logger: logger,
		Scrub:  func(s string) string { return s },
	})
	rec := &recordingJobs{inner: sched}
	st := notifysqlite.NewStore(db)
	svc, err := notify.NewService(notify.ServiceDeps{
		Repo:         st,
		Tx:           db,
		Clock:        apiClock{apiNow},
		Jobs:         rec,
		Notifiers:    notifiers,
		ReceivesMail: func(string) bool { return true },
		PublicURL:    apiPublicURL,
		MailFrom:     apiMailFrom,
		Logger:       logger,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if err := sched.Register(svc.SendKind()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := sched.Recover(t.Context()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	mux := http.NewServeMux()
	httpapi.Register(apiMux{mux}, svc, apiDisplayTZ)
	return &apiEnv{t: t, db: db, st: st, sched: sched, jobs: rec, svc: svc, mux: mux, logs: logs, logger: logger}
}

// bothChannels returns a configured email and Chat notifier whose sends
// succeed.
func bothChannels() []notify.Notifier {
	return []notify.Notifier{
		&fakeNotifier{ch: notify.Email, target: emailTarget},
		&fakeNotifier{ch: notify.Chat, target: chatTarget},
	}
}

// runScheduler runs the scheduler until the test ends.
func (e *apiEnv) runScheduler() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.sched.Run(ctx) }()
	// Registered after the database's Close, so it runs first.
	e.t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			e.t.Errorf("Run: %v", err)
		}
	})
}

// apiResult is a response with its body read.
type apiResult struct {
	status int
	header http.Header
	body   []byte
}

// apiErr is the JSON error envelope of ADR 0007 §6.
type apiErr struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// channelJSON is one channel of GET /api/notifications/channels, as the
// SPA reads it.
type channelJSON struct {
	Channel        string  `json:"channel"`
	Configured     bool    `json:"configured"`
	Target         *string `json:"target"`
	State          string  `json:"state"`
	FailedAttempts int     `json:"failed_attempts"`
	LastAt         *string `json:"last_at"`
	Pending        bool    `json:"pending"`
}

// channelsJSON is the answer of GET /api/notifications/channels.
type channelsJSON struct {
	Channels  []channelJSON `json:"channels"`
	DisplayTZ string        `json:"display_tz"`
}

// serve sends req as p (no Principal when p is nil) with the test logger
// in the context, as the request logger middleware would.
func (e *apiEnv) serve(p *auth.Principal, req *http.Request) apiResult {
	e.t.Helper()
	ctx := logging.WithLogger(req.Context(), e.logger)
	if p != nil {
		ctx = auth.WithPrincipal(ctx, *p)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req.WithContext(ctx))
	res := rec.Result()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatalf("read body: %v", err)
	}
	return apiResult{status: res.StatusCode, header: res.Header, body: body}
}

// do sends method target with body (none when "") as p.
func (e *apiEnv) do(p *auth.Principal, method, target, body string) apiResult {
	e.t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	return e.serve(p, httptest.NewRequest(method, target, r))
}

// channels answers GET /api/notifications/channels as p, and fails unless
// it is 200.
func (e *apiEnv) channels(p auth.Principal) channelsJSON {
	e.t.Helper()
	res := e.do(&p, http.MethodGet, "/api/notifications/channels", "")
	if res.status != http.StatusOK {
		e.t.Fatalf("GET channels: status %d, body %s", res.status, res.body)
	}
	wantNoStore(e.t, res)
	return decodeAPI[channelsJSON](e.t, res)
}

// testSend posts a test send on ch as p and returns the result.
func (e *apiEnv) testSend(p auth.Principal, ch string) apiResult {
	e.t.Helper()
	return e.do(&p, http.MethodPost, "/api/notifications/test", `{"channel":"`+ch+`"}`)
}

// sendID returns the send_id of a 202 answer, after checking its form.
func sendID(t *testing.T, res apiResult) int64 {
	t.Helper()
	if res.status != http.StatusAccepted {
		t.Fatalf("test send: status %d, body %s; want 202", res.status, res.body)
	}
	wantNoStore(t, res)
	var got map[string]json.RawMessage
	if err := json.Unmarshal(res.body, &got); err != nil {
		t.Fatalf("decode %s: %v", res.body, err)
	}
	if len(got) != 1 {
		t.Fatalf("answer members = %s, want only send_id", res.body)
	}
	var id int64
	if err := json.Unmarshal(got["send_id"], &id); err != nil || id <= 0 {
		t.Fatalf("send_id in %s is not a positive integer", res.body)
	}
	return id
}

// loadSend returns the stored send id and its notification.
func (e *apiEnv) loadSend(id int64) notify.Loaded {
	e.t.Helper()
	l, found, err := e.st.LoadSend(e.t.Context(), id)
	if err != nil || !found {
		e.t.Fatalf("LoadSend(%d) = found %v, err %v", id, found, err)
	}
	return l
}

// countRows returns the rows of table (a constant of these tests).
func (e *apiEnv) countRows(table string) int {
	e.t.Helper()
	var n int
	if err := e.db.Reader().QueryRowContext(e.t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil { //nolint:gosec // G202: table is a constant of these tests
		e.t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// decodeAPI decodes the body of res into a T.
func decodeAPI[T any](t *testing.T, res apiResult) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(res.body, &v); err != nil {
		t.Fatalf("decode %s: %v", res.body, err)
	}
	return v
}

// wantAPIError checks the status and the error code of res.
func wantAPIError(t *testing.T, res apiResult, status int, code string) apiErr {
	t.Helper()
	if res.status != status {
		t.Fatalf("status = %d, want %d; body %s", res.status, status, res.body)
	}
	got := decodeAPI[apiErr](t, res)
	if got.Error.Code != code {
		t.Fatalf("code = %q, want %q; body %s", got.Error.Code, code, res.body)
	}
	return got
}

// wantNoStore checks that res may not be cached (ADR 0007 §6).
func wantNoStore(t *testing.T, res apiResult) {
	t.Helper()
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestMaxTestBodyBytesIs64KiB(t *testing.T) {
	if httpapi.MaxTestBodyBytes != 64<<10 {
		t.Fatalf("MaxTestBodyBytes = %d, want 65536 (ADR 0017 decision 18)", httpapi.MaxTestBodyBytes)
	}
}

func TestRegisterPanicsWithoutService(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Register(nil service) did not panic")
		}
	}()
	httpapi.Register(apiMux{http.NewServeMux()}, nil, apiDisplayTZ)
}

// TestChannelsNotConfigured: with no Notifier, both channels answer
// not_configured with null target and last_at, email first, to a member.
func TestChannelsNotConfigured(t *testing.T) {
	e := newAPIEnv(t)
	res := e.do(&apiMember, http.MethodGet, "/api/notifications/channels", "")
	if res.status != http.StatusOK {
		t.Fatalf("status %d, body %s", res.status, res.body)
	}
	if got, want := res.header.Get("Content-Type"), "application/json; charset=utf-8"; got != want {
		t.Errorf("Content-Type = %q, want %q", got, want)
	}
	want := `{"channels":[` +
		`{"channel":"email","configured":false,"target":null,"state":"not_configured","failed_attempts":0,"last_at":null,"pending":false},` +
		`{"channel":"chat","configured":false,"target":null,"state":"not_configured","failed_attempts":0,"last_at":null,"pending":false}` +
		`],"display_tz":"Asia/Ho_Chi_Minh"}`
	if got := string(res.body); got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
}

// TestChannelsConfiguredAndPending: configured channels show their target
// and none, then pending once a test send is queued on that channel only.
func TestChannelsConfiguredAndPending(t *testing.T) {
	e := newAPIEnv(t, bothChannels()...)
	got := e.channels(apiMember)
	if len(got.Channels) != 2 || got.DisplayTZ != apiDisplayTZ {
		t.Fatalf("answer = %+v", got)
	}
	for i, want := range []struct{ ch, target string }{{"email", emailTarget}, {"chat", chatTarget}} {
		c := got.Channels[i]
		if c.Channel != want.ch || !c.Configured || c.Target == nil || *c.Target != want.target ||
			c.State != notify.StatusNone || c.FailedAttempts != 0 || c.LastAt != nil || c.Pending {
			t.Errorf("channel %d = %+v, want %s configured, target %q, none, not pending", i, c, want.ch, want.target)
		}
	}

	sendID(t, e.testSend(apiAdmin, "email"))
	got = e.channels(apiMember)
	if !got.Channels[0].Pending || got.Channels[0].State != notify.StatusNone {
		t.Errorf("email after a queued test = %+v, want pending, none", got.Channels[0])
	}
	if got.Channels[1].Pending {
		t.Errorf("chat after an email test = %+v, want not pending", got.Channels[1])
	}
}

// TestChannelsStates: the latest send's state, failed attempts and
// updated_at (RFC 3339, UTC) show on the channel.
func TestChannelsStates(t *testing.T) {
	e := newAPIEnv(t, bothChannels()...)
	emailID := sendID(t, e.testSend(apiAdmin, "email"))
	chatID := sendID(t, e.testSend(apiAdmin, "chat"))
	retryAt := time.Date(2026, 12, 1, 16, 31, 2, 0, time.FixedZone("ICT", 7*3600))
	sentAt := time.Date(2026, 12, 1, 9, 45, 7, 0, time.UTC)
	errText := "chat: request failed: status 503"
	if err := e.db.Write(t.Context(), func(ctx context.Context) error {
		if _, err := e.st.UpdateSend(ctx, notify.SendUpdate{
			ID: emailID, State: notify.StateRetrying, Attempts: 2, LastError: &errText, At: retryAt,
		}); err != nil {
			return err
		}
		_, err := e.st.UpdateSend(ctx, notify.SendUpdate{ID: chatID, State: notify.StateSent, Attempts: 1, At: sentAt})
		return err
	}); err != nil {
		t.Fatalf("update sends: %v", err)
	}

	got := e.channels(apiMember)
	email, chat := got.Channels[0], got.Channels[1]
	if email.State != notify.StatusRetrying || email.FailedAttempts != 2 || !email.Pending ||
		email.LastAt == nil || *email.LastAt != "2026-12-01T09:31:02Z" {
		t.Errorf("email = %+v, want retrying, 2 failed attempts, pending, last_at 2026-12-01T09:31:02Z", email)
	}
	if chat.State != notify.StatusWorking || chat.FailedAttempts != 0 || chat.Pending ||
		chat.LastAt == nil || *chat.LastAt != "2026-12-01T09:45:07Z" {
		t.Errorf("chat = %+v, want working, not pending, last_at 2026-12-01T09:45:07Z", chat)
	}
}

// TestTestSendQueues: an admin's test send answers 202 with the send id;
// email goes to the admin only, Chat to the space (ADR 0017 decision 17).
func TestTestSendQueues(t *testing.T) {
	e := newAPIEnv(t, bothChannels()...)

	emailID := sendID(t, e.testSend(apiAdmin, "email"))
	l := e.loadSend(emailID)
	if l.Send.Channel != notify.Email || len(l.Send.Recipients) != 1 || l.Send.Recipients[0] != apiAdmin.Email ||
		l.Send.State != notify.StateQueued {
		t.Errorf("email send = %+v, want queued to %s only", l.Send, apiAdmin.Email)
	}
	if l.Notification.Kind != notify.KindTest || l.Notification.Title != notify.TestTitle ||
		l.Notification.CreatedBy != apiAdmin.Email {
		t.Errorf("notification = %+v, want the test message created by the admin", l.Notification)
	}

	chatID := sendID(t, e.testSend(apiAdmin, "chat"))
	l = e.loadSend(chatID)
	if l.Send.Channel != notify.Chat || len(l.Send.Recipients) != 0 {
		t.Errorf("chat send = %+v, want Chat with no recipient", l.Send)
	}
	if n := len(e.jobs.all()); n != 2 {
		t.Errorf("enqueued %d jobs, want 2", n)
	}
}

// TestTestSendMember: a member is refused 403 on the test send, nothing
// is stored, and the channels still answer 200 for them.
func TestTestSendMember(t *testing.T) {
	e := newAPIEnv(t, bothChannels()...)
	for _, ch := range []string{"email", "chat"} {
		wantAPIError(t, e.testSend(apiMember, ch), http.StatusForbidden, "forbidden")
	}
	if n := e.countRows("notifications"); n != 0 {
		t.Errorf("notifications = %d after member refusals, want 0", n)
	}
	e.channels(apiMember)
}

// TestTestSendActive: a second test send on a channel while the first is
// queued answers 409 duplicate; the other channel still queues.
func TestTestSendActive(t *testing.T) {
	e := newAPIEnv(t, bothChannels()...)
	sendID(t, e.testSend(apiAdmin, "chat"))
	got := wantAPIError(t, e.testSend(apiAdmin, "chat"), http.StatusConflict, "duplicate")
	if got.Error.Message != "a test send on this channel is still queued or retrying; wait for it to finish" {
		t.Errorf("message = %q", got.Error.Message)
	}
	if n := e.countRows("notification_sends"); n != 1 {
		t.Errorf("sends = %d, want 1 (the refused one rolled back)", n)
	}
	sendID(t, e.testSend(apiAdmin, "email"))
}

// TestTestSendNotConfigured: a channel without a Notifier answers 409
// duplicate and stores nothing.
func TestTestSendNotConfigured(t *testing.T) {
	e := newAPIEnv(t, &fakeNotifier{ch: notify.Email, target: emailTarget})
	got := wantAPIError(t, e.testSend(apiAdmin, "chat"), http.StatusConflict, "duplicate")
	if got.Error.Message != "this channel is not configured" {
		t.Errorf("message = %q", got.Error.Message)
	}
	if n := e.countRows("notifications"); n != 0 {
		t.Errorf("notifications = %d, want 0", n)
	}
}

// TestTestSendInvalidAdmin: an admin whose email is not a valid address
// is refused 400 (notify.InvalidError).
func TestTestSendInvalidAdmin(t *testing.T) {
	e := newAPIEnv(t, bothChannels()...)
	odd := auth.Principal{Email: "not an address", Name: "Odd", Role: auth.RoleAdmin}
	wantAPIError(t, e.testSend(odd, "email"), http.StatusBadRequest, "bad_request")
	if n := e.countRows("notifications"); n != 0 {
		t.Errorf("notifications = %d, want 0", n)
	}
}

// stalledReader is a body whose read ran past its deadline.
type stalledReader struct{}

func (stalledReader) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

// brokenReader is a body whose read fails for another reason.
type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// TestTestSendBodies: bad bodies answer 400, one over 64 KiB 413, and
// nothing is stored for any of them; a body of exactly 64 KiB is read.
func TestTestSendBodies(t *testing.T) {
	e := newAPIEnv(t, bothChannels()...)
	bad := []struct{ name, body string }{
		{"empty", ""},
		{"not JSON", "channel=email"},
		{"null", "null"},
		{"array", `["email"]`},
		{"string", `"email"`},
		{"no channel", `{}`},
		{"null channel", `{"channel":null}`},
		{"number channel", `{"channel":1}`},
		{"unknown channel", `{"channel":"sms"}`},
		{"upper case channel", `{"channel":"EMAIL"}`},
		{"padded channel", `{"channel":" email"}`},
		{"empty channel", `{"channel":""}`},
		{"unknown member", `{"channel":"email","to":"x@example.com"}`},
		{"member in another case", `{"Channel":"email"}`},
		{"member twice", `{"channel":"chat","channel":"email"}`},
		{"second object", `{"channel":"email"}{}`},
		{"trailing data", `{"channel":"email"} x`},
		{"invalid UTF-8", "{\"channel\":\"email\xff\"}"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			wantAPIError(t, e.do(&apiAdmin, http.MethodPost, "/api/notifications/test", tc.body),
				http.StatusBadRequest, "bad_request")
		})
	}
	readers := []struct {
		name string
		body io.Reader
	}{{"stalled", stalledReader{}}, {"unreadable", brokenReader{}}}
	for _, tc := range readers {
		t.Run(tc.name, func(t *testing.T) {
			wantAPIError(t, e.serve(&apiAdmin, httptest.NewRequest(http.MethodPost, "/api/notifications/test", tc.body)),
				http.StatusBadRequest, "bad_request")
		})
	}
	t.Run("too large", func(t *testing.T) {
		body := `{"channel":"email"}` + strings.Repeat(" ", httpapi.MaxTestBodyBytes-len(`{"channel":"email"}`)+1)
		wantAPIError(t, e.do(&apiAdmin, http.MethodPost, "/api/notifications/test", body),
			http.StatusRequestEntityTooLarge, "too_large")
	})
	if n := e.countRows("notifications"); n != 0 {
		t.Fatalf("notifications = %d after refusals, want 0", n)
	}
	t.Run("exactly 64 KiB", func(t *testing.T) {
		body := `{"channel":"email"}` + strings.Repeat(" ", httpapi.MaxTestBodyBytes-len(`{"channel":"email"}`))
		sendID(t, e.do(&apiAdmin, http.MethodPost, "/api/notifications/test", body))
	})
}

// TestFaults: a store failure answers 500 internal on both routes and is
// logged with the route's op, never with the admin's email.
func TestFaults(t *testing.T) {
	e := newAPIEnv(t, bothChannels()...)
	if err := e.db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	wantAPIError(t, e.do(&apiMember, http.MethodGet, "/api/notifications/channels", ""),
		http.StatusInternalServerError, "internal")
	wantAPIError(t, e.testSend(apiAdmin, "email"), http.StatusInternalServerError, "internal")
	logs := e.logs.String()
	for _, op := range []string{`"op":"channels"`, `"op":"test"`} {
		if !strings.Contains(logs, op) {
			t.Errorf("logs lack %s: %s", op, logs)
		}
	}
	if !strings.Contains(logs, `"msg":"notification request failed"`) {
		t.Errorf("logs lack the fault line: %s", logs)
	}
	if strings.Contains(logs, apiAdmin.Email) {
		t.Errorf("logs hold the admin's email: %s", logs)
	}
}

// TestSendErrorSecrecy (Review Focus 4): a notifier whose error quotes the
// Chat webhook URL with its key and token. After the job runs on the real
// scheduler, neither notification_sends.last_error, jobs.last_error, the
// captured log nor the channels answer holds the key, the token, the space
// path or the recipient; the send and the job are both failed after one
// attempt, committed together by the OnFailed hook in the finish Write.
func TestSendErrorSecrecy(t *testing.T) {
	sendErr := &notify.SendError{Text: chatURLError, Permanent: true}
	email := &fakeNotifier{ch: notify.Email, target: emailTarget, err: sendErr}
	chat := &fakeNotifier{ch: notify.Chat, target: chatTarget, err: sendErr}
	e := newAPIEnv(t, email, chat)
	e.runScheduler()

	ids := []int64{sendID(t, e.testSend(apiAdmin, "email")), sendID(t, e.testSend(apiAdmin, "chat"))}
	jobIDs := e.jobs.all()
	if len(jobIDs) != 2 {
		t.Fatalf("enqueued %d jobs, want 2", len(jobIDs))
	}

	forbidden := []string{"key=", "token=", "/v1/spaces", "spaces/X", apiAdmin.Email}
	clean := func(what, s string) {
		t.Helper()
		for _, f := range forbidden {
			if strings.Contains(s, f) {
				t.Errorf("%s holds %q: %s", what, f, s)
			}
		}
	}

	for i, jobID := range jobIDs {
		row := waitFailed(t, e, jobID)
		// The job is read first: once it is failed, the send must be too,
		// since the hook updates it in the same Write.
		l := e.loadSend(ids[i])
		if l.Send.State != notify.StateFailed || l.Send.Attempts != 1 || l.Send.FinishedAt == nil {
			t.Errorf("send %d = %+v, want failed, attempts 1, finished, with its job", ids[i], l.Send)
		}
		if row.Attempts != 1 {
			t.Errorf("job %d attempts = %d, want 1", jobID, row.Attempts)
		}
		if l.Send.LastError == "" || row.LastError == "" {
			t.Errorf("send %d last_error %q, job last_error %q: want both set", ids[i], l.Send.LastError, row.LastError)
		}
		clean(fmt.Sprintf("send %d last_error", ids[i]), l.Send.LastError)
		clean(fmt.Sprintf("job %d last_error", jobID), row.LastError)
	}
	if email.Calls() != 1 || chat.Calls() != 1 {
		t.Errorf("Send calls = email %d, chat %d; want 1 each", email.Calls(), chat.Calls())
	}

	res := e.do(&apiMember, http.MethodGet, "/api/notifications/channels", "")
	if res.status != http.StatusOK {
		t.Fatalf("GET channels: status %d, body %s", res.status, res.body)
	}
	clean("channels answer", string(res.body))
	got := decodeAPI[channelsJSON](t, res)
	for _, c := range got.Channels {
		if c.State != notify.StatusFailed || c.Pending || c.LastAt == nil {
			t.Errorf("channel %+v, want failed, not pending, with last_at", c)
		}
	}
	clean("captured log", e.logs.String())
}

// waitFailed polls job id until it is failed, for up to 5 s (the
// scheduler's tick is a second), and returns its row.
func waitFailed(t *testing.T, e *apiEnv, id int64) jobs.Row {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		row, found, err := e.sched.Get(t.Context(), notify.SendKindName, id)
		if err != nil {
			t.Fatalf("Get(%d): %v", id, err)
		}
		if found && row.State == jobs.StateFailed {
			return row
		}
		if found && (row.State == jobs.StateSucceeded || row.State == jobs.StateCancelled) {
			t.Fatalf("job %d ended %s, want failed; row %+v", id, row.State, row)
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %d not failed after 5 s; row %+v", id, row)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
