package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// Test people. Only example domains appear in this repository.
const (
	memberEmail  = "member@example.com"
	adminEmail   = "admin@example.com"
	refusedEmail = "stranger@example.test"
	memberName   = "Member Person"

	sessionCookie = "__Host-oc_session"
	loginCookie   = "__Host-oc_login"

	providerURL = "https://accounts.example.test/auth"
)

// errStore is the fault the fake session store reports.
var errStore = errors.New("store fault")

// fakeClock is a clock.Clock that tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeTx is a store.Transactor that runs fn directly.
type fakeTx struct{}

func (fakeTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

// memSessions is an in-memory auth.SessionStore. When err is set,
// SessionByHash fails with it.
type memSessions struct {
	mu        sync.Mutex
	rows      map[string]auth.Session
	err       error // SessionByHash fails with it
	createErr error // CreateSession fails with it
	deleteErr error // DeleteSession fails with it
}

func newMemSessions() *memSessions {
	return &memSessions{rows: map[string]auth.Session{}}
}

func (m *memSessions) CreateSession(_ context.Context, s auth.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createErr != nil {
		return m.createErr
	}
	m.rows[string(s.IDHash)] = s
	return nil
}

func (m *memSessions) SessionByHash(_ context.Context, idHash []byte, now time.Time) (auth.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return auth.Session{}, m.err
	}
	s, ok := m.rows[string(idHash)]
	if !ok || !now.Before(s.ExpiresAt) {
		return auth.Session{}, auth.ErrSessionNotFound
	}
	return s, nil
}

func (m *memSessions) DeleteSession(_ context.Context, idHash []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.deleteErr != nil {
		return m.deleteErr
	}
	delete(m.rows, string(idHash))
	return nil
}

func (m *memSessions) has(session string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.rows[string(auth.HashToken(session))]
	return ok
}

func (m *memSessions) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows)
}

func (m *memSessions) setCreateErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.createErr = err
}

func (m *memSessions) setDeleteErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deleteErr = err
}

func (m *memSessions) setErr(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

// fakeProvider is an auth.IdentityProvider. AuthCodeURL returns providerURL
// with the state; Exchange returns identity, or exchangeErr.
type fakeProvider struct {
	mu          sync.Mutex
	authErr     error
	identity    auth.Identity
	exchangeErr error
	exchanges   int
}

func (p *fakeProvider) AuthCodeURL(_ context.Context, state, _, _ string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.authErr != nil {
		return "", p.authErr
	}
	return providerURL + "?state=" + url.QueryEscape(state), nil
}

func (p *fakeProvider) Exchange(context.Context, string, string, string) (auth.Identity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exchanges++
	if p.exchangeErr != nil {
		return auth.Identity{}, p.exchangeErr
	}
	return p.identity, nil
}

func (p *fakeProvider) Exchanges() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exchanges
}

// syncBuffer is a bytes.Buffer safe for concurrent writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// env is a Handlers over fakes, mounted on a real router whose access log
// and the handlers' log share one buffer.
type env struct {
	t        *testing.T
	clock    *fakeClock
	sessions *memSessions
	provider *fakeProvider
	svc      *auth.Service
	h        *httpapi.Handlers
	router   *httpserver.Router
	logs     *syncBuffer
}

// envOption changes the Options an env is built with.
type envOption func(*httpapi.Options)

func newEnv(t *testing.T, opts ...envOption) *env {
	t.Helper()
	sealer, err := auth.NewLoginSealer()
	if err != nil {
		t.Fatalf("NewLoginSealer: %v", err)
	}
	e := &env{
		t:        t,
		clock:    &fakeClock{now: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)},
		sessions: newMemSessions(),
		provider: &fakeProvider{identity: auth.Identity{
			Email: memberEmail, EmailVerified: true, Name: memberName,
		}},
		logs: &syncBuffer{},
	}
	e.svc = auth.NewService(auth.ServiceDeps{
		Sessions:  e.sessions,
		Provider:  e.provider,
		Tx:        fakeTx{},
		Clock:     e.clock,
		Allowlist: auth.NewAllowlist([]string{memberEmail, adminEmail}, nil, []string{adminEmail}),
		Sealer:    sealer,
	})
	logger := slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o := httpapi.Options{Logger: logger, Clock: e.clock}
	for _, f := range opts {
		f(&o)
	}
	e.h = httpapi.New(e.svc, o)
	e.h.HandleAPI("GET /api/admin-only", httpapi.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
	e.h.HandleAPI("GET /api/boom", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	ui := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("spa"))
	})
	e.router = httpserver.NewRouter(logger, nil, ui, e.h.API(), nil)
	e.h.RegisterOAuth(e.router)
	return e
}

// session stores a session for email valid for an hour and returns its
// cookie value.
func (e *env) session(email string) string {
	e.t.Helper()
	id, err := auth.NewToken()
	if err != nil {
		e.t.Fatalf("NewToken: %v", err)
	}
	now := e.clock.Now()
	if err := e.sessions.CreateSession(context.Background(), auth.Session{
		IDHash: auth.HashToken(id), Email: email, Name: memberName,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		e.t.Fatalf("CreateSession: %v", err)
	}
	return id
}

// do serves req through the router and returns the response.
func (e *env) do(req *http.Request) *http.Response {
	e.t.Helper()
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec.Result()
}

// request builds a request for method and target with the given cookies.
func request(method, target string, cookies ...*http.Cookie) *http.Request {
	req := httptest.NewRequest(method, target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

// responseCookie returns the Set-Cookie of name in resp, or nil.
func responseCookie(t *testing.T, resp *http.Response, name string) *http.Cookie {
	t.Helper()
	var found *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == name {
			if found != nil {
				t.Fatalf("two Set-Cookie headers for %s", name)
			}
			found = c
		}
	}
	return found
}

// assertCleared fails unless resp clears cookie name with the __Host-
// attributes.
func assertCleared(t *testing.T, resp *http.Response, name string) {
	t.Helper()
	c := responseCookie(t, resp, name)
	if c == nil {
		t.Fatalf("no Set-Cookie for %s, want it cleared", name)
	}
	if c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("%s: MaxAge = %d, Value = %q, want cleared", name, c.MaxAge, c.Value)
	}
	assertHostAttrs(t, c)
}

// assertHostAttrs fails unless c has the attributes every cookie of ADR 0007
// §4 carries.
func assertHostAttrs(t *testing.T, c *http.Cookie) {
	t.Helper()
	if c.Path != "/" || c.Domain != "" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("%s attributes: Path=%q Domain=%q Secure=%v HttpOnly=%v SameSite=%v; raw %q",
			c.Name, c.Path, c.Domain, c.Secure, c.HttpOnly, c.SameSite, c.Raw)
	}
	if strings.Contains(strings.ToLower(c.Raw), "domain=") || strings.Contains(strings.ToLower(c.Raw), "expires=") {
		t.Errorf("%s raw %q carries Domain or Expires", c.Name, c.Raw)
	}
}

// assertNoStore fails unless resp carries Cache-Control: no-store.
func assertNoStore(t *testing.T, resp *http.Response) {
	t.Helper()
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// assertJSONError fails unless resp is status with the JSON envelope code.
func assertJSONError(t *testing.T, resp *http.Response, status int, code string) {
	t.Helper()
	if resp.StatusCode != status {
		t.Errorf("status = %d, want %d", resp.StatusCode, status)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want JSON", ct)
	}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body.Error.Code != code || body.Error.Message == "" {
		t.Errorf("error = %+v, want code %q and a message", body.Error, code)
	}
}

// accessLogRoutes returns the route field of every access-log line.
func accessLogRoutes(t *testing.T, logs string) []string {
	t.Helper()
	var routes []string
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["msg"] == "http request" {
			route, _ := rec["route"].(string)
			routes = append(routes, route)
		}
	}
	return routes
}

// signInLines returns the "sign-in" log lines.
func signInLines(t *testing.T, logs string) []map[string]any {
	t.Helper()
	return linesWithMsg(t, logs, "sign-in")
}

// linesWithMsg returns the log lines whose msg is msg.
func linesWithMsg(t *testing.T, logs, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}
