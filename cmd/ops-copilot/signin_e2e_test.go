package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// The people of the end-to-end tests. Only example domains appear here.
const (
	e2eAdmin    = "owner@example.com"
	e2eMember   = "member@example.com"
	e2eStranger = "stranger@example.com"

	// e2eIDPOrigin is where the fake provider sends the browser; the tests
	// never follow that redirect.
	e2eIDPOrigin = "https://idp.example.test"

	sessionCookie = "__Host-oc_session"
	loginCookie   = "__Host-oc_login"
)

// fakeIDP is an auth.IdentityProvider that signs in whoever it is told to.
// AuthCodeURL remembers the nonce and verifier of each state; Exchange
// accepts the code "code-<state>" only with that state's verifier and
// nonce, as a real provider would.
type fakeIDP struct {
	mu       sync.Mutex
	identity auth.Identity
	pending  map[string]idpLogin // by code
}

// idpLogin is what the fake provider remembers of one authorization
// request.
type idpLogin struct {
	nonce, verifier string
}

func newFakeIDP() *fakeIDP {
	return &fakeIDP{pending: map[string]idpLogin{}}
}

// signInAs makes the next exchanges return id.
func (p *fakeIDP) signInAs(id auth.Identity) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.identity = id
}

func (p *fakeIDP) AuthCodeURL(_ context.Context, state, nonce, verifier string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending["code-"+state] = idpLogin{nonce: nonce, verifier: verifier}
	return e2eIDPOrigin + "/authorize?" + url.Values{"state": {state}}.Encode(), nil
}

func (p *fakeIDP) Exchange(_ context.Context, code, verifier, nonce string) (auth.Identity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	l, ok := p.pending[code]
	if !ok {
		return auth.Identity{}, errors.New("fake idp: unknown code")
	}
	delete(p.pending, code)
	if l.verifier != verifier || l.nonce != nonce {
		return auth.Identity{}, errors.New("fake idp: verifier or nonce mismatch")
	}
	return p.identity, nil
}

// lockedBuffer is a bytes.Buffer safe for the server's goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// e2eConfig is the configuration of the end-to-end tests: the admin and
// the member are allowed, unless allowed narrows the list.
func e2eConfig(allowed ...string) config.Config {
	if allowed == nil {
		allowed = []string{e2eMember, e2eAdmin}
	}
	return config.Config{
		PublicURL:          "https://ops.example.test",
		GoogleClientID:     "client.apps.example",
		GoogleClientSecret: config.NewSecret("example-client-secret-value"),
		AllowedEmails:      allowed,
		AdminEmails:        []string{e2eAdmin},
	}
}

// openE2EDB opens a fresh store in a temporary directory.
func openE2EDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(context.Background(), sqlite.Options{
		Dir:    t.TempDir(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	return db
}

// browser is a test client that carries the cookies by hand: the Secure
// __Host- cookies are kept by name, as a browser on the https origin
// would, and no redirect is followed.
type browser struct {
	t       *testing.T
	srv     *httptest.Server
	client  *http.Client
	cookies map[string]string
}

// startE2E serves newHTTPHandler(cfg, db, idp) on a TLS test server and
// returns a browser for it and the log buffer. The server closes at the
// end of the test, before the store does.
func startE2E(t *testing.T, cfg config.Config, db *sqlite.DB, idp auth.IdentityProvider) (*browser, *lockedBuffer) {
	t.Helper()
	return startE2EWith(t, httpDeps{Config: cfg, DB: db, Provider: idp})
}

// startE2EWith is startE2E on d, whose Clock, Logger, Ready and UI it sets:
// the system clock, a debug logger into the returned buffer, a ready
// /healthz and the placeholder page.
func startE2EWith(t *testing.T, d httpDeps) (*browser, *lockedBuffer) {
	t.Helper()
	logs := &lockedBuffer{}
	return startE2ELogged(t, d, logs), logs
}

// startE2ELogged is startE2EWith logging into logs, so that a service the
// test builds itself, such as the OAuth server, can log into the same
// buffer.
func startE2ELogged(t *testing.T, d httpDeps, logs *lockedBuffer) *browser {
	t.Helper()
	ready := &httpserver.Readiness{}
	ready.SetReady(true)
	d.Clock = clock.System{}
	d.Logger = logging.New(logs, slog.LevelDebug)
	d.Ready = ready
	d.UI = nil
	h, err := newHTTPHandler(d)
	if err != nil {
		t.Fatalf("newHTTPHandler: %v", err)
	}
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &browser{t: t, srv: srv, client: client, cookies: map[string]string{}}
}

// do sends method target with the browser's cookies and the given headers,
// applies the Set-Cookie headers of the answer and returns the response
// with its body read.
func (b *browser) do(method, target string, header http.Header) (*http.Response, []byte) {
	b.t.Helper()
	return b.doBody(method, target, header, nil)
}

// doBody is do with a request body.
func (b *browser) doBody(method, target string, header http.Header, body io.Reader) (*http.Response, []byte) {
	b.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, b.srv.URL+target, body)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, target, err)
	}
	for k, vs := range header {
		req.Header[k] = vs
	}
	// A request Cookie header carries only name=value pairs; the values
	// are base64url and need no quoting.
	for name, value := range b.cookies {
		req.Header.Add("Cookie", name+"="+value)
	}
	res, err := b.client.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer func() { _ = res.Body.Close() }()
	resBody, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatalf("%s %s: read body: %v", method, target, err)
	}
	for _, c := range res.Cookies() {
		checkCookieAttrs(b.t, c)
		if c.MaxAge < 0 {
			delete(b.cookies, c.Name)
			continue
		}
		b.cookies[c.Name] = c.Value
	}
	return res, resBody
}

// checkCookieAttrs checks the attributes every cookie of ADR 0007 §4
// carries.
func checkCookieAttrs(t *testing.T, c *http.Cookie) {
	t.Helper()
	if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("cookie %s: Secure=%v HttpOnly=%v SameSite=%v Path=%q Domain=%q; want Secure, HttpOnly, Lax, Path=/ and no Domain",
			c.Name, c.Secure, c.HttpOnly, c.SameSite, c.Path, c.Domain)
	}
}

// signInTrace is what a sign-in sent that must never reach the log.
type signInTrace struct {
	state string // the state sent to the provider
	login string // the login cookie set by start
}

// signIn runs start and callback for returnTo and returns the callback's
// response and the state and login cookie it used. The browser keeps
// whatever cookies they set.
func (b *browser) signIn(returnTo string) (*http.Response, signInTrace) {
	b.t.Helper()
	res, _ := b.do(http.MethodGet, "/oauth/google/start?"+url.Values{"return_to": {returnTo}}.Encode(), nil)
	if res.StatusCode != http.StatusFound {
		b.t.Fatalf("start: status %d, want 302", res.StatusCode)
	}
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), e2eIDPOrigin+"/authorize?") {
		b.t.Fatalf("start: Location %q, want the provider (%v)", res.Header.Get("Location"), err)
	}
	if b.cookies[loginCookie] == "" {
		b.t.Fatal("start: no login cookie set")
	}
	tr := signInTrace{state: loc.Query().Get("state"), login: b.cookies[loginCookie]}
	if tr.state == "" {
		b.t.Fatal("start: no state sent to the provider")
	}
	state := tr.state
	res, _ = b.do(http.MethodGet, httpapi.GoogleCallbackPath+"?"+url.Values{
		"state": {state},
		"code":  {"code-" + state},
	}.Encode(), nil)
	if res.StatusCode != http.StatusFound {
		b.t.Fatalf("callback: status %d, want 302", res.StatusCode)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		b.t.Errorf("callback: Cache-Control %q, want no-store", got)
	}
	return res, tr
}

// signInLogLine returns the one "sign-in" log line in out, failing unless
// there is exactly one.
func signInLogLine(t *testing.T, out string) map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		if rec["msg"] == "sign-in" {
			found = append(found, rec)
		}
	}
	if len(found) != 1 {
		t.Fatalf("sign-in log lines = %v, want exactly one; log %s", found, out)
	}
	return found[0]
}

// assertLogOmits fails if the log out holds any of secrets (compared
// case-insensitively), naming each by its label.
func assertLogOmits(t *testing.T, out string, secrets map[string]string) {
	t.Helper()
	lower := strings.ToLower(out)
	for label, v := range secrets {
		if v == "" {
			t.Fatalf("assertLogOmits: empty %s", label)
		}
		if strings.Contains(lower, strings.ToLower(v)) {
			t.Errorf("the log holds the %s: %s", label, out)
		}
	}
}

// meBody is the JSON of GET /api/me.
type meBody struct {
	Email     string `json:"email"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	CSRFToken string `json:"csrfToken"`
	PublicURL string `json:"publicUrl"`
}

// errorCode returns the code of an /api error envelope.
func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("error body %q is not the envelope: %v", body, err)
	}
	return env.Error.Code
}

// me fetches GET /api/me and checks it answers 200 with no-store.
func (b *browser) me() meBody {
	b.t.Helper()
	res, body := b.do(http.MethodGet, "/api/me", nil)
	if res.StatusCode != http.StatusOK {
		b.t.Fatalf("GET /api/me: status %d, body %s; want 200", res.StatusCode, body)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		b.t.Errorf("GET /api/me: Cache-Control %q, want no-store", got)
	}
	var m meBody
	if err := json.Unmarshal(body, &m); err != nil {
		b.t.Fatalf("GET /api/me: body %q: %v", body, err)
	}
	return m
}

// wantUnauthenticated checks that GET /api/me answers 401 unauthenticated.
func (b *browser) wantUnauthenticated(when string) {
	b.t.Helper()
	res, body := b.do(http.MethodGet, "/api/me", nil)
	if res.StatusCode != http.StatusUnauthorized {
		b.t.Fatalf("%s: GET /api/me status %d, body %s; want 401", when, res.StatusCode, body)
	}
	if code := errorCode(b.t, body); code != "unauthenticated" {
		b.t.Errorf("%s: GET /api/me error code %q, want unauthenticated", when, code)
	}
}

func TestSignInEndToEnd(t *testing.T) {
	idp := newFakeIDP()
	idp.signInAs(auth.Identity{Email: "Owner@Example.com", EmailVerified: true, Name: "Owner Example"})
	b, logs := startE2E(t, e2eConfig(), openE2EDB(t), idp)

	// The SPA and /healthz are still served by the same handler.
	if res, _ := b.do(http.MethodGet, "/healthz", nil); res.StatusCode != http.StatusOK {
		t.Errorf("GET /healthz: status %d, want 200", res.StatusCode)
	}
	if res, _ := b.do(http.MethodGet, "/alerts", nil); res.StatusCode != http.StatusOK {
		t.Errorf("GET /alerts (UI): status %d, want 200", res.StatusCode)
	}

	b.wantUnauthenticated("before sign-in")
	// The guard runs before routing: an unknown /api path is 401, not 404,
	// so it does not reveal which routes exist.
	if res, body := b.do(http.MethodGet, "/api/does-not-exist", nil); res.StatusCode != http.StatusUnauthorized ||
		errorCode(t, body) != "unauthenticated" {
		t.Errorf("GET /api/does-not-exist before sign-in: status %d, body %s; want 401 unauthenticated",
			res.StatusCode, body)
	}

	res, tr := b.signIn("/alerts?x=1")
	if got := res.Header.Get("Location"); got != "/alerts?x=1" {
		t.Errorf("callback: Location %q, want the return target %q", got, "/alerts?x=1")
	}
	session := b.cookies[sessionCookie]
	if len(session) != 43 {
		t.Fatalf("callback: session cookie %q, want 43 characters", session)
	}
	if _, ok := b.cookies[loginCookie]; ok {
		t.Error("callback: login cookie not cleared after a successful sign-in")
	}

	m := b.me()
	if m.Email != e2eAdmin || m.Name != "Owner Example" || m.Role != "admin" {
		t.Errorf("GET /api/me = %+v, want %s, Owner Example, admin", m, e2eAdmin)
	}
	if m.CSRFToken == "" {
		t.Fatal("GET /api/me: empty csrfToken")
	}
	// The Knowledge page builds the claude mcp add command from it (ADR 0014
	// decision 11).
	if want := e2eConfig().PublicURL; m.PublicURL != want {
		t.Errorf("GET /api/me: publicUrl %q, want PUBLIC_URL %q", m.PublicURL, want)
	}

	// Sign-out needs the CSRF token.
	res, body := b.do(http.MethodPost, "/api/auth/signout", nil)
	if res.StatusCode != http.StatusForbidden || errorCode(t, body) != "csrf" {
		t.Errorf("POST /api/auth/signout without token: status %d, body %s; want 403 csrf", res.StatusCode, body)
	}
	res, body = b.do(http.MethodPost, "/api/auth/signout", http.Header{"X-Csrf-Token": {m.CSRFToken}})
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /api/auth/signout: status %d, body %s; want 204", res.StatusCode, body)
	}
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("sign-out did not clear the session cookie")
	}
	b.wantUnauthenticated("after sign-out")

	// The old cookie value no longer names a session: the row is gone.
	b.cookies[sessionCookie] = session
	b.wantUnauthenticated("old session cookie after sign-out")

	b.srv.Close() // waits for every handler, so the log is complete
	out := logs.String()
	if l := signInLogLine(t, out); l["outcome"] != "ok" {
		t.Errorf("sign-in log line = %v, want outcome ok", l)
	}
	assertLogOmits(t, out, map[string]string{
		"email":        e2eAdmin,
		"display name": "Owner Example",
		"session id":   session,
		"state":        tr.state,
		"login cookie": tr.login,
		"csrf token":   m.CSRFToken,
	})
}

func TestSignInEndToEndRefused(t *testing.T) {
	idp := newFakeIDP()
	idp.signInAs(auth.Identity{Email: e2eStranger, EmailVerified: true, Name: "Stranger"})
	b, logs := startE2E(t, e2eConfig(), openE2EDB(t), idp)

	res, tr := b.signIn("/alerts")
	if got := res.Header.Get("Location"); got != "/alerts" {
		t.Errorf("callback: Location %q, want %q", got, "/alerts")
	}
	if strings.Contains(res.Header.Get("Location"), "stranger") {
		t.Errorf("callback: Location %q holds the refused email", res.Header.Get("Location"))
	}
	if _, ok := b.cookies[sessionCookie]; ok {
		t.Error("a refused sign-in set a session cookie")
	}

	res, body := b.do(http.MethodGet, "/oauth/google/result", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /oauth/google/result: status %d, want 200", res.StatusCode)
	}
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /oauth/google/result: Cache-Control %q, want no-store", got)
	}
	var result struct {
		State string `json:"state"`
		Email string `json:"email"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("GET /oauth/google/result: body %q: %v", body, err)
	}
	if result.State != "refused" || result.Email != e2eStranger {
		t.Errorf("GET /oauth/google/result = %+v, want refused for %s", result, e2eStranger)
	}
	b.wantUnauthenticated("after a refused sign-in")

	b.srv.Close()
	out := logs.String()
	if l := signInLogLine(t, out); l["outcome"] != "refused" {
		t.Errorf("sign-in log line = %v, want outcome refused", l)
	}
	assertLogOmits(t, out, map[string]string{
		"refused email": e2eStranger,
		"display name":  "Stranger",
		"state":         tr.state,
		"login cookie":  tr.login,
	})
}

func TestSignInEndToEndRemovedEmail(t *testing.T) {
	db := openE2EDB(t)
	idp := newFakeIDP()
	idp.signInAs(auth.Identity{Email: e2eMember, EmailVerified: true, Name: "Member Example"})
	before, _ := startE2E(t, e2eConfig(), db, idp)

	before.signIn("/")
	if m := before.me(); m.Email != e2eMember || m.Role != "member" {
		t.Fatalf("GET /api/me = %+v, want %s as member", m, e2eMember)
	}
	session := before.cookies[sessionCookie]

	// The same store under a configuration that no longer lists the member,
	// as after a restart with a smaller ALLOWED_EMAILS.
	after, _ := startE2E(t, e2eConfig(e2eAdmin), db, idp)
	after.cookies[sessionCookie] = session
	after.wantUnauthenticated("email removed from the allowlist")
	if _, ok := after.cookies[sessionCookie]; ok {
		t.Error("the 401 for a removed email did not clear the session cookie")
	}
}
