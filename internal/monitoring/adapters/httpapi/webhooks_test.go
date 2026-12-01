package httpapi_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/httpapi"
	monitoringsqlite "github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/sqlite"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// apiNow is the time of every write of these tests, on a whole second.
var apiNow = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

// apiClock is a clock.Clock that always returns t.
type apiClock struct{ t time.Time }

func (c apiClock) Now() time.Time { return c.t }

// The people of these tests. Only example domains appear here.
var (
	apiAdmin  = auth.Principal{Email: "ops@example.com", Name: "Ops Example", Role: auth.RoleAdmin}
	apiMember = auth.Principal{Email: "mia@example.org", Name: "Mia Example", Role: auth.RoleMember}
)

// apiDisplayTZ is the DISPLAY_TZ these tests register.
const apiDisplayTZ = "Asia/Ho_Chi_Minh"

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

// apiEnv is the webhooks admin API on the real service and a real
// database.
type apiEnv struct {
	t      *testing.T
	db     *platformsqlite.DB
	svc    *monitoring.Service
	mux    *http.ServeMux
	logs   *apiLogs
	logger *slog.Logger
}

func newAPIEnv(t *testing.T) *apiEnv {
	t.Helper()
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
	logs := &apiLogs{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc := monitoring.NewService(monitoring.ServiceDeps{
		Repo:      monitoringsqlite.NewStore(db),
		Tx:        db,
		Clock:     apiClock{apiNow},
		PublicURL: testPublicURL,
		Logger:    logger,
	})
	if err := svc.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	mux := http.NewServeMux()
	httpapi.Register(apiMux{mux}, svc, apiDisplayTZ)
	return &apiEnv{t: t, db: db, svc: svc, mux: mux, logs: logs, logger: logger}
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

// webhookJSON is one source of GET /api/webhooks, as the SPA reads it.
type webhookJSON struct {
	Source         string  `json:"source"`
	State          string  `json:"state"`
	PathHint       *string `json:"path_hint"`
	LastAcceptedAt *string `json:"last_accepted_at"`
}

// webhooksJSON is the answer of GET /api/webhooks.
type webhooksJSON struct {
	Webhooks  []webhookJSON `json:"webhooks"`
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

// list answers GET /api/webhooks as the admin, and fails unless it is 200.
func (e *apiEnv) list() webhooksJSON {
	e.t.Helper()
	res := e.do(&apiAdmin, http.MethodGet, "/api/webhooks", "")
	if res.status != http.StatusOK {
		e.t.Fatalf("GET /api/webhooks: status %d, body %s", res.status, res.body)
	}
	return decodeAPI[webhooksJSON](e.t, res)
}

// rotate posts seen as the last4 for src as the admin, fails unless it is
// 200, and returns the token of the URL.
func (e *apiEnv) rotate(src monitoring.Source, seen string) string {
	e.t.Helper()
	res := e.do(&apiAdmin, http.MethodPost, "/api/webhooks/"+string(src), last4Body(seen))
	if res.status != http.StatusOK {
		e.t.Fatalf("POST /api/webhooks/%s: status %d, body %s", src, res.status, res.body)
	}
	return tokenOf(e.t, src, res)
}

// tokenOf returns the token of the URL in a create or rotate answer, after
// checking the URL's form (ADR 0012 §6).
func tokenOf(t *testing.T, src monitoring.Source, res apiResult) string {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal(res.body, &got); err != nil {
		t.Fatalf("decode %s: %v", res.body, err)
	}
	if len(got) != 1 {
		t.Fatalf("answer members = %v, want only url", got)
	}
	prefix := testPublicURL + "/hooks/" + string(src) + "/"
	url := got["url"]
	if !strings.HasPrefix(url, prefix) {
		t.Fatalf("url = %q, want prefix %q", url, prefix)
	}
	token := strings.TrimPrefix(url, prefix)
	if !auth.ValidToken(token) {
		t.Fatalf("url token %q is not a valid token", token)
	}
	return token
}

// last4Body is the JSON of a create or rotate request.
func last4Body(seen string) string {
	b, _ := json.Marshal(map[string]string{"last4": seen})
	return string(b)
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

// TestMaxAPIBodyBytesIs64KiB pins the JSON body bound of ADR 0012 §4; the
// other body tests are relative to it.
func TestMaxAPIBodyBytesIs64KiB(t *testing.T) {
	if httpapi.MaxAPIBodyBytes != 64<<10 {
		t.Errorf("MaxAPIBodyBytes = %d, want %d (64 KiB, ADR 0012 §4)", httpapi.MaxAPIBodyBytes, 64<<10)
	}
}

func TestWebhooksListNotSet(t *testing.T) {
	e := newAPIEnv(t)
	res := e.do(&apiAdmin, http.MethodGet, "/api/webhooks", "")
	if res.status != http.StatusOK {
		t.Fatalf("status = %d, body %s", res.status, res.body)
	}
	wantNoStore(t, res)
	if ct := res.header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	// Every member is present, null when it does not apply.
	want := `{"webhooks":[` +
		`{"source":"newrelic","state":"not_set","path_hint":null,"last_accepted_at":null},` +
		`{"source":"azure","state":"not_set","path_hint":null,"last_accepted_at":null}` +
		`],"display_tz":"Asia/Ho_Chi_Minh"}`
	if got := string(res.body); got != want {
		t.Errorf("body =\n%s\nwant\n%s", got, want)
	}
}

func TestWebhooksCreateShowsTheURLOnce(t *testing.T) {
	e := newAPIEnv(t)
	res := e.do(&apiAdmin, http.MethodPost, "/api/webhooks/azure", `{"last4": ""}`)
	if res.status != http.StatusOK {
		t.Fatalf("status = %d, body %s", res.status, res.body)
	}
	wantNoStore(t, res)
	token := tokenOf(t, monitoring.SourceAzure, res)
	if _, ok := e.svc.Authenticate(monitoring.SourceAzure, token); !ok {
		t.Error("the created token does not authenticate")
	}
	if _, ok := e.svc.Authenticate(monitoring.SourceNewRelic, token); ok {
		t.Error("the Azure token authenticates New Relic")
	}

	list := e.do(&apiAdmin, http.MethodGet, "/api/webhooks", "")
	if bytes.Contains(list.body, []byte(token)) {
		t.Fatalf("GET /api/webhooks returns the token: %s", list.body)
	}
	got := decodeAPI[webhooksJSON](t, list)
	if len(got.Webhooks) != 2 {
		t.Fatalf("webhooks = %+v", got.Webhooks)
	}
	nr, az := got.Webhooks[0], got.Webhooks[1]
	if nr.Source != "newrelic" || nr.State != "not_set" || nr.PathHint != nil {
		t.Errorf("newrelic = %+v, want not_set", nr)
	}
	if az.Source != "azure" || az.State != "set" {
		t.Fatalf("azure = %+v, want set", az)
	}
	wantHint := "/hooks/azure/•••••" + token[len(token)-4:]
	if az.PathHint == nil || *az.PathHint != wantHint {
		t.Errorf("azure path_hint = %v, want %q", az.PathHint, wantHint)
	}
	if az.LastAcceptedAt != nil {
		t.Errorf("azure last_accepted_at = %q, want null", *az.LastAcceptedAt)
	}
	if strings.Contains(e.logs.String(), token) {
		t.Errorf("logs hold the token:\n%s", e.logs)
	}
}

func TestWebhooksRotateStopsTheOldURL(t *testing.T) {
	e := newAPIEnv(t)
	old := e.rotate(monitoring.SourceNewRelic, "")
	next := e.rotate(monitoring.SourceNewRelic, old[len(old)-4:])
	if next == old {
		t.Fatal("rotation returned the same token")
	}
	if _, ok := e.svc.Authenticate(monitoring.SourceNewRelic, old); ok {
		t.Error("the old token still authenticates after a rotation")
	}
	if _, ok := e.svc.Authenticate(monitoring.SourceNewRelic, next); !ok {
		t.Error("the new token does not authenticate")
	}
	nr := e.list().Webhooks[0]
	if nr.PathHint == nil || !strings.HasSuffix(*nr.PathHint, "•••••"+next[len(next)-4:]) {
		t.Errorf("path_hint = %v, want the new last4", nr.PathHint)
	}
}

func TestWebhooksStaleLast4IsADuplicate(t *testing.T) {
	e := newAPIEnv(t)
	shown := e.rotate(monitoring.SourceAzure, "")
	other := "AAAA"
	if strings.HasSuffix(shown, other) {
		other = "BBBB"
	}
	for _, tc := range []struct{ name, seen string }{
		{"create again (double click)", ""},
		{"another last4", other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := e.do(&apiAdmin, http.MethodPost, "/api/webhooks/azure", last4Body(tc.seen))
			got := wantAPIError(t, res, http.StatusConflict, "duplicate")
			if !strings.Contains(got.Error.Message, "already rotated") {
				t.Errorf("message = %q, want it to say already rotated", got.Error.Message)
			}
			// The URL just shown still works.
			if _, ok := e.svc.Authenticate(monitoring.SourceAzure, shown); !ok {
				t.Error("a stale request killed the URL just shown")
			}
		})
	}
	// A rotation of a source without a token, with a last4, is stale too.
	res := e.do(&apiAdmin, http.MethodPost, "/api/webhooks/newrelic", last4Body("AAAA"))
	wantAPIError(t, res, http.StatusConflict, "duplicate")
	if nr := e.list().Webhooks[0]; nr.State != "not_set" {
		t.Errorf("newrelic = %+v, want not_set", nr)
	}
}

// bodyReads is a request body that records whether it was read.
type bodyReads struct {
	r     io.Reader
	reads atomic.Int32
}

func (b *bodyReads) Read(p []byte) (int, error) {
	b.reads.Add(1)
	return b.r.Read(p)
}

func (b *bodyReads) Close() error { return nil }

func TestWebhooksUnknownSourceIsNotFound(t *testing.T) {
	e := newAPIEnv(t)
	for _, src := range []string{"slack", "Azure", "NEWRELIC", "azure%20", "new-relic"} {
		t.Run(src, func(t *testing.T) {
			body := &bodyReads{r: strings.NewReader(last4Body(""))}
			req := httptest.NewRequest(http.MethodPost, "/api/webhooks/"+src, nil)
			req.Body = body
			res := e.serve(&apiAdmin, req)
			wantAPIError(t, res, http.StatusNotFound, "not_found")
			if n := body.reads.Load(); n != 0 {
				t.Errorf("body read %d times before the source was checked", n)
			}
		})
	}
	for _, w := range e.list().Webhooks {
		if w.State != "not_set" {
			t.Errorf("%s = %+v, want not_set", w.Source, w)
		}
	}
}

func TestWebhooksAdminOnly(t *testing.T) {
	e := newAPIEnv(t)
	shown := e.rotate(monitoring.SourceAzure, "")
	for _, tc := range []struct{ name, method, target, body string }{
		{"list", http.MethodGet, "/api/webhooks", ""},
		{"create", http.MethodPost, "/api/webhooks/newrelic", last4Body("")},
		{"rotate", http.MethodPost, "/api/webhooks/azure", last4Body(shown[len(shown)-4:])},
		{"unknown source", http.MethodPost, "/api/webhooks/slack", last4Body("")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := e.do(&apiMember, tc.method, tc.target, tc.body)
			wantAPIError(t, res, http.StatusForbidden, "forbidden")
			if bytes.Contains(res.body, []byte("/hooks/")) {
				t.Errorf("a member's answer names a hook path: %s", res.body)
			}
		})
	}
	if _, ok := e.svc.Authenticate(monitoring.SourceAzure, shown); !ok {
		t.Error("a member's rotate changed the Azure token")
	}
	if nr := e.list().Webhooks[0]; nr.State != "not_set" {
		t.Errorf("a member's create set New Relic: %+v", nr)
	}

	// Mounted outside the guard, with no Principal: 500, never served.
	res := e.do(nil, http.MethodGet, "/api/webhooks", "")
	wantAPIError(t, res, http.StatusInternalServerError, "internal")
}

func TestWebhooksRefusedBodies(t *testing.T) {
	e := newAPIEnv(t)
	big := `{"last4": "` + strings.Repeat(" ", httpapi.MaxAPIBodyBytes) + `"}`
	for _, tc := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"empty", "", http.StatusBadRequest, "bad_request"},
		{"not JSON", "last4=", http.StatusBadRequest, "bad_request"},
		{"not an object", `[""]`, http.StatusBadRequest, "bad_request"},
		{"missing last4", `{}`, http.StatusBadRequest, "bad_request"},
		{"null last4", `{"last4": null}`, http.StatusBadRequest, "bad_request"},
		{"null body", `null`, http.StatusBadRequest, "bad_request"},
		{"number last4", `{"last4": 1234}`, http.StatusBadRequest, "bad_request"},
		{"unknown member", `{"last4": "", "source": "azure"}`, http.StatusBadRequest, "bad_request"},
		{"data after the object", `{"last4": ""} {}`, http.StatusBadRequest, "bad_request"},
		{"last4 too short", `{"last4": "abc"}`, http.StatusBadRequest, "bad_request"},
		{"last4 too long", `{"last4": "abcde"}`, http.StatusBadRequest, "bad_request"},
		{"last4 not base64url", `{"last4": "ab+d"}`, http.StatusBadRequest, "bad_request"},
		{"last4 with a NUL", `{"last4": "ab\u0000d"}`, http.StatusBadRequest, "bad_request"},
		{"too large", big, http.StatusRequestEntityTooLarge, "too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := e.do(&apiAdmin, http.MethodPost, "/api/webhooks/azure", tc.body)
			wantAPIError(t, res, tc.status, tc.code)
		})
	}
	if az := e.list().Webhooks[1]; az.State != "not_set" {
		t.Errorf("a refused body set Azure: %+v", az)
	}
}

func TestWebhooksLastAcceptedAt(t *testing.T) {
	e := newAPIEnv(t)
	token := e.rotate(monitoring.SourceAzure, "")
	id, ok := e.svc.Authenticate(monitoring.SourceAzure, token)
	if !ok {
		t.Fatal("the created token does not authenticate")
	}
	e.svc.Touch(t.Context(), id)

	az := e.list().Webhooks[1]
	want := "2026-12-01T09:30:00Z"
	if az.LastAcceptedAt == nil || *az.LastAcceptedAt != want {
		t.Errorf("last_accepted_at = %v, want %q", az.LastAcceptedAt, want)
	}

	// A rotation starts the new URL with no accepted request.
	e.rotate(monitoring.SourceAzure, token[len(token)-4:])
	if az := e.list().Webhooks[1]; az.LastAcceptedAt != nil {
		t.Errorf("last_accepted_at after a rotation = %q, want null", *az.LastAcceptedAt)
	}
}

func TestWebhooksStoreFaults(t *testing.T) {
	e := newAPIEnv(t)
	if err := e.db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, tc := range []struct{ name, method, target, body string }{
		{"list", http.MethodGet, "/api/webhooks", ""},
		{"create", http.MethodPost, "/api/webhooks/azure", last4Body("")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := e.do(&apiAdmin, tc.method, tc.target, tc.body)
			got := wantAPIError(t, res, http.StatusInternalServerError, "internal")
			if got.Error.Message != "internal error" {
				t.Errorf("message = %q, want no detail", got.Error.Message)
			}
		})
	}
	logs := e.logs.String()
	for _, op := range []string{`"op":"list"`, `"op":"rotate"`} {
		if !strings.Contains(logs, "webhook request failed") || !strings.Contains(logs, op) {
			t.Errorf("logs lack the fault %s:\n%s", op, logs)
		}
	}
	if strings.Contains(logs, "/hooks/") {
		t.Errorf("logs name a hook URL:\n%s", logs)
	}
}

func TestRegisterPanicsWithoutService(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Register with a nil service did not panic")
		}
	}()
	httpapi.Register(apiMux{http.NewServeMux()}, nil, "UTC")
}
