package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	authsqlite "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	oauthhttp "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/httpapi"
	oauthsqlite "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// Test values. Only example domains appear in this repository.
const (
	testPublicURL = "https://ops.example.test"
	memberEmail   = "member@example.com"
	refusedEmail  = "stranger@example.test"
	memberName    = "Member Person"
	clientName    = "Claude Code"
	loopbackCB    = "http://127.0.0.1:53172/callback"
	remoteCB      = "https://app.example.test/oauth/callback"
	testState     = "state-value-xyz"
	// testChallenge is 43 base64url characters, an S256 code_challenge.
	testChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

	sessionCookie = "__Host-oc_session"
	loginCookie   = "__Host-oc_login"
	providerURL   = "https://accounts.example.test/auth"

	authorizePath = "/oauth/authorize"
	signInPath    = "/oauth/consent/signin"
	consentPath   = "/oauth/consent"
	signOutPath   = "/oauth/signout"
	cssPath       = "/oauth/assets/consent.css"

	// The form-token labels of ADR 0011 §7, spelled out here so the tests
	// pin them.
	consentLabel = "ops-copilot consent v1"
	signOutLabel = "ops-copilot oauth signout v1"
)

var (
	testNow  = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	errStore = errors.New("store fault")
)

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

// faultySessions is the real session store, whose reads or deletes fail
// with a store error once set.
type faultySessions struct {
	auth.SessionStore
	mu        sync.Mutex
	readErr   error
	deleteErr error
}

func (s *faultySessions) SessionByHash(ctx context.Context, h []byte, now time.Time) (auth.Session, error) {
	s.mu.Lock()
	err := s.readErr
	s.mu.Unlock()
	if err != nil {
		return auth.Session{}, err
	}
	return s.SessionStore.SessionByHash(ctx, h, now)
}

func (s *faultySessions) DeleteSession(ctx context.Context, h []byte) error {
	s.mu.Lock()
	err := s.deleteErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.SessionStore.DeleteSession(ctx, h)
}

func (s *faultySessions) failReads(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readErr = err
}

func (s *faultySessions) failDeletes(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteErr = err
}

// fakeProvider is an auth.IdentityProvider: AuthCodeURL returns providerURL
// with the state, Exchange returns identity or exchangeErr.
type fakeProvider struct {
	mu          sync.Mutex
	identity    auth.Identity
	exchangeErr error
}

func (p *fakeProvider) AuthCodeURL(_ context.Context, state, _, _ string) (string, error) {
	return providerURL + "?state=" + url.QueryEscape(state), nil
}

func (p *fakeProvider) Exchange(context.Context, string, string, string) (auth.Identity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exchangeErr != nil {
		return auth.Identity{}, p.exchangeErr
	}
	return p.identity, nil
}

func (p *fakeProvider) set(id auth.Identity, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.identity, p.exchangeErr = id, err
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

// env is the OAuth routes and web sign-in mounted on a real router, over a
// real database, with a fake identity provider and clock.
type env struct {
	t        *testing.T
	clock    *fakeClock
	db       *platformsqlite.DB
	store    *oauthsqlite.Store
	svc      *oauth.Service
	sessions *faultySessions
	authSvc  *auth.Service
	provider *fakeProvider
	router   *httpserver.Router
	logs     *syncBuffer
}

// newEnv builds an env whose allowlist admits memberEmail only; opts
// change the Options Register is given.
func newEnv(t *testing.T, opts ...func(*oauthhttp.Options)) *env {
	t.Helper()
	return newEnvAllowing(t, auth.NewAllowlist([]string{memberEmail}, nil, nil), opts...)
}

// newEnvAllowing builds an env whose services check allow.
func newEnvAllowing(t *testing.T, allow auth.Allowlist, opts ...func(*oauthhttp.Options)) *env {
	t.Helper()
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        t.TempDir(),
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	sealer, err := auth.NewLoginSealer()
	if err != nil {
		t.Fatalf("NewLoginSealer: %v", err)
	}
	e := &env{
		t:        t,
		clock:    &fakeClock{now: testNow},
		db:       db,
		store:    oauthsqlite.NewStore(db),
		sessions: &faultySessions{SessionStore: authsqlite.NewSessionStore(db)},
		provider: &fakeProvider{identity: auth.Identity{Email: memberEmail, EmailVerified: true, Name: memberName}},
		logs:     &syncBuffer{},
	}
	logger := slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	e.svc = oauth.NewService(oauth.ServiceDeps{
		Repo: e.store, Tx: db, Clock: e.clock, Allowlist: allow, PublicURL: testPublicURL, Logger: logger,
	})
	e.authSvc = auth.NewService(auth.ServiceDeps{
		Sessions: e.sessions, Provider: e.provider, Tx: db, Clock: e.clock, Allowlist: allow, Sealer: sealer,
	})
	signIn := authhttp.New(e.authSvc, authhttp.Options{Logger: logger, Clock: e.clock})
	o := oauthhttp.Options{
		PublicURL: testPublicURL,
		Clock:     e.clock,
		Logger:    logger,
	}
	for _, f := range opts {
		f(&o)
	}
	e.router = httpserver.NewRouter(logger, nil, nil, signIn.API(), nil)
	signIn.RegisterOAuth(e.router)
	oauthhttp.Register(e.router, e.svc, e.authSvc, signIn, o)
	return e
}

// client registers a public client with redirect and returns its client_id.
func (e *env) client(redirect string) string {
	e.t.Helper()
	name := clientName
	method := string(oauth.AuthNone)
	resp, rerr := e.svc.Register(e.t.Context(), oauth.RegistrationRequest{
		RedirectURIs: []string{redirect}, ClientName: &name, TokenEndpointAuthMethod: &method,
	})
	if rerr != nil {
		e.t.Fatalf("Register: %+v", rerr)
	}
	return resp.ClientID
}

// completedClient is client for a client that has completed an
// authorization, as its first code exchange does (ADR 0011 §11).
func (e *env) completedClient(redirect string) string {
	e.t.Helper()
	id := e.client(redirect)
	c, ok, err := e.store.ClientByID(e.t.Context(), id)
	if err != nil || !ok {
		e.t.Fatalf("ClientByID = %v, %v", ok, err)
	}
	if err := e.db.Write(e.t.Context(), func(ctx context.Context) error {
		return e.store.MarkCompleted(ctx, c.RowID, e.clock.Now())
	}); err != nil {
		e.t.Fatalf("MarkCompleted: %v", err)
	}
	return id
}

// session stores a session for email valid for an hour and returns its
// cookie value.
func (e *env) session(email string) string {
	e.t.Helper()
	id, err := auth.NewToken()
	if err != nil {
		e.t.Fatal(err)
	}
	now := e.clock.Now()
	if err := e.db.Write(e.t.Context(), func(ctx context.Context) error {
		return e.sessions.CreateSession(ctx, auth.Session{
			IDHash: auth.HashToken(id), Email: email, Name: memberName, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		})
	}); err != nil {
		e.t.Fatalf("CreateSession: %v", err)
	}
	return id
}

// hasSession reports whether the session of cookie value id is stored.
func (e *env) hasSession(id string) bool {
	e.t.Helper()
	_, err := e.sessions.SessionStore.SessionByHash(e.t.Context(), auth.HashToken(id), e.clock.Now())
	return err == nil
}

// authorizeQuery is a valid authorization request for clientID and
// redirect.
func authorizeQuery(clientID, redirect string) url.Values {
	return url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirect},
		"response_type":         {"code"},
		"code_challenge":        {testChallenge},
		"code_challenge_method": {"S256"},
		"state":                 {testState},
	}
}

// pending makes a pending request for a new client with redirect, through
// GET /oauth/authorize without a session, and returns its id.
func (e *env) pending(redirect string) string {
	e.t.Helper()
	resp := e.do(get(authorizePath + "?" + authorizeQuery(e.client(redirect), redirect).Encode()))
	if resp.StatusCode != http.StatusFound {
		e.t.Fatalf("authorize status = %d, want 302", resp.StatusCode)
	}
	return requestIDOf(e.t, resp.Header.Get("Location"), signInPath)
}

// requestIDOf returns the request id of location, which must be path with
// a request parameter only.
func requestIDOf(t *testing.T, location, path string) string {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil || u.Path != path || u.Host != "" {
		t.Fatalf("Location = %q, want %s?request=<id>", location, path)
	}
	q := u.Query()
	if len(q) != 1 || len(q["request"]) != 1 || !auth.ValidToken(q.Get("request")) {
		t.Fatalf("Location = %q, want only a well-formed request id", location)
	}
	return q.Get("request")
}

// do serves req through the router.
func (e *env) do(req *http.Request) *http.Response {
	e.t.Helper()
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec.Result()
}

// get builds a GET for target with cookies.
func get(target string, cookies ...*http.Cookie) *http.Request {
	return newRequest(http.MethodGet, target, nil, cookies...)
}

// post builds a form POST of form to target with cookies.
func post(target string, form url.Values, cookies ...*http.Cookie) *http.Request {
	req := newRequest(http.MethodPost, target, strings.NewReader(form.Encode()), cookies...)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func newRequest(method, target string, body io.Reader, cookies ...*http.Cookie) *http.Request {
	req := httptest.NewRequest(method, target, body)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

// sessionC and loginC are request cookies. A request sends only name and
// value; the attributes are set so they read like the cookies the server
// sets.
func sessionC(v string) *http.Cookie { return reqCookie(sessionCookie, v) }
func loginC(v string) *http.Cookie   { return reqCookie(loginCookie, v) }

func reqCookie(name, value string) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

// formToken is the form token of ADR 0011 §7, computed from its definition.
func formToken(label, session, id string) string {
	sum := sha256.Sum256([]byte(label + "\x00" + session + "\x00" + id))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// consentForm is the Allow/Deny form for request id in the browser of
// session.
func consentForm(session, id, decision string) url.Values {
	return url.Values{"request": {id}, "token": {formToken(consentLabel, session, id)}, "decision": {decision}}
}

// signOutForm is the Sign out form for request id in the browser of
// session.
func signOutForm(session, id string) url.Values {
	return url.Values{"request": {id}, "token": {formToken(signOutLabel, session, id)}}
}

// responseCookie returns the Set-Cookie of name in resp, or nil.
func responseCookie(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

var (
	tagRE   = regexp.MustCompile(`<[^>]*>`)
	spaceRE = regexp.MustCompile(`\s+`)
	hrefRE  = regexp.MustCompile(`<a class="btn[^"]*" href="([^"]*)"`)
)

// bodyOf returns the body of resp.
func bodyOf(t *testing.T, resp *http.Response) string {
	t.Helper()
	var b bytes.Buffer
	if _, err := b.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// textOf is the visible text of a page.
func textOf(body string) string {
	t := html.UnescapeString(tagRE.ReplaceAllString(body, ""))
	return strings.TrimSpace(spaceRE.ReplaceAllString(t, " "))
}

// assertNoStore fails unless resp carries Cache-Control: no-store.
func assertNoStore(t *testing.T, resp *http.Response) {
	t.Helper()
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// assertPage fails unless resp is an HTML page with status whose text holds
// heading, and returns the page's button href ("" when it has none).
func assertPage(t *testing.T, resp *http.Response, status int, heading string) string {
	t.Helper()
	if resp.StatusCode != status {
		t.Errorf("status = %d, want %d", resp.StatusCode, status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q, want text/html", ct)
	}
	assertNoStore(t, resp)
	body := bodyOf(t, resp)
	if text := textOf(body); !strings.Contains(text, heading) {
		t.Errorf("page text lacks %q\ntext: %s", heading, text)
	}
	if m := hrefRE.FindStringSubmatch(body); m != nil {
		return html.UnescapeString(m[1])
	}
	return ""
}

// assertNoCookies fails when resp sets any cookie.
func assertNoCookies(t *testing.T, resp *http.Response) {
	t.Helper()
	if got := resp.Header.Values("Set-Cookie"); len(got) != 0 {
		t.Errorf("Set-Cookie = %q, want none", got)
	}
}

// assertLogsClean fails when the logs hold any of secrets.
func assertLogsClean(t *testing.T, logs string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(logs, s) {
			t.Errorf("logs contain %q:\n%s", s, logs)
		}
	}
}

// Headings of the pages (ADR 0011 §4–8).
const (
	headCant     = "This request can't be completed"
	headUnknown  = "Unknown app"
	headExpired  = "This request has expired"
	headTooMany  = "Too many requests, try again in a minute"
	headSignIn   = "Sign in to continue"
	headFailed   = "Sign-in did not complete"
	headConsent  = "Allow an app to read Ops Copilot documents?"
	refusedTitle = refusedEmail + " is not allowed to use Ops Copilot"
)
