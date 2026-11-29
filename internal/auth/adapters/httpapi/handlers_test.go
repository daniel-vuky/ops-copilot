package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
)

const (
	startPath    = "/oauth/google/start"
	callbackPath = "/oauth/google/callback"
	resultPath   = "/oauth/google/result"

	// rawProviderError is a raw "error" parameter that must never be logged.
	rawProviderError = "access_denied_marker"
	// exchangeErrText is the provider's error text that must never be logged.
	exchangeErrText = "exchange exploded marker"
)

// start begins a sign-in returning to target and returns the login cookie
// and the state sent to the provider.
func (e *env) start(target string) (*http.Cookie, string) {
	e.t.Helper()
	resp := e.do(request(http.MethodGet, startPath+"?return_to="+url.QueryEscape(target)))
	if resp.StatusCode != http.StatusFound {
		e.t.Fatalf("start status = %d, want 302", resp.StatusCode)
	}
	c := responseCookie(e.t, resp, loginCookie)
	if c == nil {
		e.t.Fatal("start set no login cookie")
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		e.t.Fatal(err)
	}
	return reqCookie(loginCookie, c.Value), loc.Query().Get("state")
}

// callback serves a callback with state and code from remoteAddr.
func (e *env) callback(remoteAddr, state string, cookies ...*http.Cookie) *http.Response {
	e.t.Helper()
	req := request(http.MethodGet, callbackPath+"?state="+url.QueryEscape(state)+"&code=the-code", cookies...)
	req.RemoteAddr = remoteAddr
	return e.do(req)
}

// result reads /oauth/google/result with the login cookie c (nil for none).
func (e *env) result(c *http.Cookie) map[string]string {
	e.t.Helper()
	req := request(http.MethodGet, resultPath)
	if c != nil {
		req.AddCookie(c)
	}
	resp := e.do(req)
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("result status = %d, want 200", resp.StatusCode)
	}
	assertNoStore(e.t, resp)
	var got map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		e.t.Fatal(err)
	}
	return got
}

// assertLogsClean fails if the logs carry anything ADR 0007 keeps out.
func assertLogsClean(t *testing.T, logs string, extra ...string) {
	t.Helper()
	for _, s := range append([]string{memberEmail, refusedEmail, memberName, rawProviderError, exchangeErrText, "the-code"}, extra...) {
		if strings.Contains(logs, s) {
			t.Errorf("logs contain %q:\n%s", s, logs)
		}
	}
}

// loginOf returns the request cookie of the login Set-Cookie in resp.
func loginOf(t *testing.T, resp *http.Response) *http.Cookie {
	t.Helper()
	c := responseCookie(t, resp, loginCookie)
	if c == nil || c.Value == "" {
		t.Fatal("no login outcome cookie")
	}
	return reqCookie(loginCookie, c.Value)
}

func TestStart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	for _, method := range []string{http.MethodGet} {
		resp := e.do(request(method, startPath+"?return_to=%2Fprojects%3Fx%3D1"))
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("%s start status = %d, want 302", method, resp.StatusCode)
		}
		assertNoStore(t, resp)
		loc := resp.Header.Get("Location")
		if !strings.HasPrefix(loc, providerURL+"?state=") {
			t.Errorf("%s Location = %q, want the provider URL", method, loc)
		}
		c := responseCookie(t, resp, loginCookie)
		if c == nil {
			t.Fatalf("%s: no login cookie", method)
		}
		assertHostAttrs(t, c)
		if c.MaxAge != 600 {
			t.Errorf("login MaxAge = %d, want 600", c.MaxAge)
		}
		if c.Value == "" || len(c.Value) > 3800 {
			t.Errorf("login cookie length %d", len(c.Value))
		}
	}
	assertLogsClean(t, e.logs.String())
}

func TestStartProviderDown(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// A long error text with a multi-byte rune across the 256-byte cut.
	e.provider.authErr = errors.New("discovery down " + strings.Repeat("x", 240) + strings.Repeat("é", 20))

	resp := e.do(request(http.MethodGet, startPath+"?return_to=%2Fprojects"))
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	assertNoStore(t, resp)
	if got := resp.Header.Get("Location"); got != "/projects" {
		t.Errorf("Location = %q, want /projects", got)
	}
	c := responseCookie(t, resp, loginCookie)
	if c == nil {
		t.Fatal("no failed login cookie")
	}
	assertHostAttrs(t, c)
	if got := e.result(loginOf(t, resp)); got["state"] != "failed" || len(got) != 1 {
		t.Errorf("result = %v, want failed", got)
	}

	lines := signInLines(t, e.logs.String())
	if len(lines) != 1 {
		t.Fatalf("sign-in log lines = %v, want one", lines)
	}
	l := lines[0]
	if l["outcome"] != "failed" || l["reason"] != auth.ReasonProviderUnavailable || l["level"] != "INFO" {
		t.Errorf("sign-in line = %v, want INFO failed provider_unavailable", l)
	}
	msg, _ := l["error"].(string)
	if !strings.HasPrefix(msg, "auth: identity provider unavailable") && !strings.Contains(msg, "discovery down") {
		t.Errorf("error = %q, want the provider's error", msg)
	}
	if len(msg) > 256 || !utf8.ValidString(msg) || strings.ContainsRune(msg, utf8.RuneError) {
		t.Errorf("error is %d bytes or invalid UTF-8, want at most 256 valid bytes: %q", len(msg), msg)
	}
}

func TestStartProviderDownCancelledNotLogged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.provider.authErr = errors.New("discovery down")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resp := e.do(request(http.MethodGet, startPath+"?return_to=%2Fprojects").WithContext(ctx))
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	if lines := signInLines(t, e.logs.String()); len(lines) != 0 {
		t.Errorf("sign-in log lines = %v, want none for a cancelled request", lines)
	}
}

func TestCallbackStoreErrorLoggedAtError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.sessions.setCreateErr(errStore)
	login, state := e.start("/projects")

	resp := e.callback("192.0.2.1:1234", state, login)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	if got := e.result(loginOf(t, resp)); got["state"] != "failed" {
		t.Errorf("result = %v, want failed", got)
	}
	lines := signInLines(t, e.logs.String())
	if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["reason"] != auth.ReasonStoreError {
		t.Errorf("sign-in lines = %v, want one ERROR store_error", lines)
	}
	assertLogsClean(t, e.logs.String(), state, login.Value)
}

func TestStartBadTargetGoesHome(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.provider.authErr = errors.New("down")

	resp := e.do(request(http.MethodGet, startPath+"?return_to="+url.QueryEscape("//evil.example.test/x")))
	if got := resp.Header.Get("Location"); got != "/" {
		t.Errorf("Location = %q, want /", got)
	}
}

func TestCallbackSuccess(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	old := e.session(memberEmail)
	login, state := e.start("/projects?x=1")

	resp := e.callback("192.0.2.1:1234", state, login, sessionC(old))
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	assertNoStore(t, resp)
	if got := resp.Header.Get("Location"); got != "/projects?x=1" {
		t.Errorf("Location = %q, want /projects?x=1", got)
	}
	sess := responseCookie(t, resp, sessionCookie)
	if sess == nil || !auth.ValidToken(sess.Value) {
		t.Fatalf("session cookie = %+v", sess)
	}
	assertHostAttrs(t, sess)
	if sess.MaxAge != 7*24*3600 {
		t.Errorf("session MaxAge = %d, want 604800", sess.MaxAge)
	}
	assertCleared(t, resp, loginCookie)
	if !e.sessions.has(sess.Value) {
		t.Error("new session not stored")
	}
	if e.sessions.has(old) {
		t.Error("old session not replaced")
	}

	lines := signInLines(t, e.logs.String())
	if len(lines) != 1 || lines[0]["outcome"] != "ok" {
		t.Errorf("sign-in log lines = %v, want one ok", lines)
	}
	assertLogsClean(t, e.logs.String(), sess.Value, state, login.Value)

	me := e.do(request(http.MethodGet, "/api/me", sessionC(sess.Value)))
	if me.StatusCode != http.StatusOK {
		t.Errorf("/api/me with the new session = %d", me.StatusCode)
	}
}

func TestCallbackRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.provider.identity = auth.Identity{Email: refusedEmail, EmailVerified: true, Name: memberName}
	login, state := e.start("/projects")

	resp := e.callback("192.0.2.1:1234", state, login)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	assertNoStore(t, resp)
	loc := resp.Header.Get("Location")
	if loc != "/projects" || strings.Contains(loc, "stranger") {
		t.Errorf("Location = %q, want /projects with no email", loc)
	}
	if c := responseCookie(t, resp, sessionCookie); c != nil {
		t.Errorf("session cookie set on a refusal: %q", c.Raw)
	}
	out := loginOf(t, resp)
	assertHostAttrs(t, responseCookie(t, resp, loginCookie))
	if e.sessions.count() != 0 {
		t.Error("a refused sign-in wrote a session")
	}

	got := e.result(out)
	if got["state"] != "refused" || got["email"] != refusedEmail || len(got) != 2 {
		t.Errorf("result = %v, want refused with the email", got)
	}

	lines := signInLines(t, e.logs.String())
	if len(lines) != 1 || lines[0]["outcome"] != "refused" || lines[0]["reason"] != auth.ReasonNotAllowed {
		t.Errorf("sign-in log lines = %v, want one refused not_allowed", lines)
	}
	assertLogsClean(t, e.logs.String(), state, login.Value)
}

func TestCallbackFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		setup  func(e *env, state string) (*http.Request, string)
		reason string
		target string
	}{
		{"provider error", func(_ *env, state string) (*http.Request, string) {
			return request(http.MethodGet, callbackPath+"?state="+url.QueryEscape(state)+"&error="+rawProviderError), ""
		}, auth.ReasonProviderError, "/projects"},
		{"exchange failed", func(e *env, state string) (*http.Request, string) {
			e.provider.exchangeErr = errors.New(exchangeErrText)
			return request(http.MethodGet, callbackPath+"?state="+url.QueryEscape(state)+"&code=the-code"), ""
		}, auth.ReasonExchangeFailed, "/projects"},
		{"state mismatch", func(_ *env, _ string) (*http.Request, string) {
			return request(http.MethodGet, callbackPath+"?state=wrong&code=the-code"), ""
		}, auth.ReasonStateMismatch, "/projects"},
		{"no login cookie", func(_ *env, state string) (*http.Request, string) {
			return request(http.MethodGet, callbackPath+"?state="+url.QueryEscape(state)+"&code=the-code"), "none"
		}, auth.ReasonLoginCookieInvalid, "/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			login, state := e.start("/projects")
			req, cookie := tt.setup(e, state)
			if cookie != "none" {
				req.AddCookie(login)
			}
			resp := e.do(req)
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("status = %d, want 302", resp.StatusCode)
			}
			assertNoStore(t, resp)
			if got := resp.Header.Get("Location"); got != tt.target {
				t.Errorf("Location = %q, want %q", got, tt.target)
			}
			if got := e.result(loginOf(t, resp)); got["state"] != "failed" {
				t.Errorf("result = %v, want failed", got)
			}
			lines := signInLines(t, e.logs.String())
			if len(lines) != 1 || lines[0]["outcome"] != "failed" || lines[0]["reason"] != tt.reason {
				t.Errorf("sign-in log lines = %v, want one failed %s", lines, tt.reason)
			}
			assertLogsClean(t, e.logs.String(), state, login.Value)
		})
	}
}

func TestCallbackRateLimited(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	for range 10 {
		resp := e.callback("192.0.2.1:1000", "x")
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("status = %d, want 302", resp.StatusCode)
		}
	}
	login, state := e.start("/projects")
	resp := e.callback("192.0.2.1:2000", state, login)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	assertNoStore(t, resp)
	if got := resp.Header.Get("Location"); got != "/projects" {
		t.Errorf("Location = %q, want the pending target /projects", got)
	}
	if e.provider.Exchanges() != 0 {
		t.Errorf("exchanges = %d, want 0 for a rate-limited callback", e.provider.Exchanges())
	}
	if got := e.result(loginOf(t, resp)); got["state"] != "failed" {
		t.Errorf("result = %v, want failed", got)
	}
	lines := signInLines(t, e.logs.String())
	last := lines[len(lines)-1]
	if last["outcome"] != "failed" || last["reason"] != auth.ReasonRateLimited {
		t.Errorf("last sign-in line = %v, want failed rate_limited", last)
	}

	// Another address is not limited.
	resp = e.callback("198.51.100.7:1000", state, login)
	if resp.StatusCode != http.StatusFound || e.provider.Exchanges() != 1 {
		t.Errorf("other address: status %d, exchanges %d; want 302 and one exchange", resp.StatusCode, e.provider.Exchanges())
	}
}

func TestCallbackTrustedIPHeader(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *httpapi.Options) { o.TrustedIPHeader = "X-Real-Ip" })

	call := func(remote, client string) {
		req := request(http.MethodGet, callbackPath+"?state=x")
		req.RemoteAddr = remote
		req.Header.Set("X-Real-Ip", client)
		e.do(req)
	}
	// Ten callbacks through one proxy address from ten clients use none of
	// the proxy's budget.
	for i := range 10 {
		call("10.0.0.1:1", "203.0.113."+strconv.Itoa(i))
	}
	for range 10 {
		call("10.0.0.1:1", "198.51.100.9")
	}
	login, state := e.start("/")
	req := request(http.MethodGet, callbackPath+"?state="+url.QueryEscape(state)+"&code=c", login)
	req.RemoteAddr = "10.0.0.2:1"
	req.Header.Set("X-Real-Ip", "198.51.100.9")
	e.do(req)
	if e.provider.Exchanges() != 0 {
		t.Fatal("11th callback from one client address reached the exchange")
	}
	req = request(http.MethodGet, callbackPath+"?state="+url.QueryEscape(state)+"&code=c", login)
	req.RemoteAddr = "10.0.0.1:1"
	req.Header.Set("X-Real-Ip", "203.0.113.200")
	e.do(req)
	if e.provider.Exchanges() != 1 {
		t.Error("a fresh client address behind the busy proxy was limited")
	}
}

func TestResultShapes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	if got := e.result(nil); got["state"] != "none" || len(got) != 1 {
		t.Errorf("no cookie: %v, want none", got)
	}
	if got := e.result(reqCookie(loginCookie, "garbage")); got["state"] != "none" {
		t.Errorf("garbage: %v, want none", got)
	}
	login, _ := e.start("/")
	if got := e.result(login); got["state"] != "none" {
		t.Errorf("pending: %v, want none", got)
	}
}

func TestOAuthRoutesRefuseOtherMethods(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	for _, p := range []string{startPath, callbackPath, resultPath} {
		for _, m := range []string{http.MethodHead, http.MethodPost, http.MethodPut, http.MethodDelete} {
			resp := e.do(request(m, p))
			assertJSONError(t, resp, http.StatusMethodNotAllowed, "method_not_allowed")
			if got := resp.Header.Get("Allow"); got != "GET" {
				t.Errorf("%s %s Allow = %q, want GET", m, p, got)
			}
			if len(resp.Cookies()) != 0 {
				t.Errorf("%s %s set cookies %v", m, p, resp.Header.Values("Set-Cookie"))
			}
			assertNoStore(t, resp)
		}
	}
	if e.provider.Exchanges() != 0 {
		t.Error("a non-GET callback reached the exchange")
	}
}

func TestHeadRefusedOnSignInRoutes(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	login, state := e.start("/projects")

	for _, target := range []string{
		startPath + "?return_to=%2Fprojects",
		callbackPath + "?state=" + url.QueryEscape(state) + "&code=c",
	} {
		resp := e.do(request(http.MethodHead, target, login))
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("HEAD %s status = %d, want 405", target, resp.StatusCode)
		}
		if got := resp.Header.Get("Allow"); got != "GET" {
			t.Errorf("HEAD %s Allow = %q, want GET", target, got)
		}
		if len(resp.Cookies()) != 0 {
			t.Errorf("HEAD %s set cookies %v", target, resp.Header.Values("Set-Cookie"))
		}
		assertNoStore(t, resp)
	}
	if e.provider.Exchanges() != 0 {
		t.Errorf("exchanges = %d, want 0", e.provider.Exchanges())
	}
	if e.sessions.count() != 0 {
		t.Error("HEAD callback stored a session")
	}
}

// TestGoogleCallbackPath pins the exported callback path that both the route
// and the redirect URI the binary gives Google are built from.
func TestGoogleCallbackPath(t *testing.T) {
	t.Parallel()
	if httpapi.GoogleCallbackPath != callbackPath {
		t.Errorf("GoogleCallbackPath = %q, want %q", httpapi.GoogleCallbackPath, callbackPath)
	}
}
