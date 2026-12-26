package httpapi_test

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	oauthhttp "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// Without a web session, a valid request is stored and the browser goes to
// the sign-in detour (ADR 0011 §6).
func TestAuthorizeWithoutSession(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		cookie func(e *env) *http.Cookie
	}{
		{"no cookie", func(*env) *http.Cookie { return nil }},
		{"malformed cookie", func(*env) *http.Cookie { return sessionC("garbage") }},
		{"unknown session", func(*env) *http.Cookie {
			id, _ := auth.NewToken()
			return sessionC(id)
		}},
		{"expired session", func(e *env) *http.Cookie {
			id := e.session(memberEmail)
			e.clock.Advance(2 * time.Hour)
			return sessionC(id)
		}},
		{"person no longer allowed", func(e *env) *http.Cookie { return sessionC(e.session(refusedEmail)) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			clientID := e.client(loopbackCB)
			req := get(authorizePath + "?" + authorizeQuery(clientID, loopbackCB).Encode())
			if c := tt.cookie(e); c != nil {
				req.AddCookie(c)
			}

			resp := e.do(req)
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("status = %d, want 302", resp.StatusCode)
			}
			assertNoStore(t, resp)
			assertNoCookies(t, resp)
			id := requestIDOf(t, resp.Header.Get("Location"), signInPath)
			if _, ok := e.svc.Request(id); !ok {
				t.Error("the request is not pending")
			}
		})
	}
}

// With a web session, the browser goes straight to the consent page.
func TestAuthorizeWithSession(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.client(loopbackCB)
	session := e.session(memberEmail)

	resp := e.do(get(authorizePath+"?"+authorizeQuery(clientID, loopbackCB).Encode(), sessionC(session)))
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	assertNoStore(t, resp)
	assertNoCookies(t, resp)
	id := requestIDOf(t, resp.Header.Get("Location"), consentPath)
	if _, ok := e.svc.Request(id); !ok {
		t.Error("the request is not pending")
	}
}

// A store fault while the session is checked still sends the browser to the
// consent page, which checks again; the fault is logged.
func TestAuthorizeSessionStoreFault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.client(loopbackCB)
	session := e.session(memberEmail)
	e.sessions.failReads(errStore)

	resp := e.do(get(authorizePath+"?"+authorizeQuery(clientID, loopbackCB).Encode(), sessionC(session)))
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	id := requestIDOf(t, resp.Header.Get("Location"), consentPath)
	logs := e.logs.String()
	if !strings.Contains(logs, "store fault") || !strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("logs lack the store fault at ERROR:\n%s", logs)
	}
	assertLogsClean(t, logs, session, id, testState, clientID)
}

// A request that cannot be trusted with a redirect shows a page with 400
// (ADR 0011 §5).
func TestAuthorizePages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		query   func(clientID string) string
		heading string
	}{
		{"no client_id", func(string) string {
			q := authorizeQuery("", loopbackCB)
			q.Del("client_id")
			return q.Encode()
		}, headUnknown},
		{"unknown client_id", func(string) string {
			id, _ := auth.NewToken()
			return authorizeQuery(id, loopbackCB).Encode()
		}, headUnknown},
		{"unregistered redirect", func(c string) string { return authorizeQuery(c, remoteCB).Encode() }, headCant},
		{"no redirect", func(c string) string {
			q := authorizeQuery(c, loopbackCB)
			q.Del("redirect_uri")
			return q.Encode()
		}, headCant},
		{"state over 512 bytes", func(c string) string {
			q := authorizeQuery(c, loopbackCB)
			q.Set("state", strings.Repeat("s", 513))
			return q.Encode()
		}, headCant},
		{"query over 8 KiB", func(c string) string {
			q := authorizeQuery(c, loopbackCB)
			q.Set("pad", strings.Repeat("p", 8<<10))
			return q.Encode()
		}, headCant},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			clientID := e.client(loopbackCB)

			resp := e.do(get(authorizePath + "?" + tt.query(clientID)))
			assertPage(t, resp, http.StatusBadRequest, tt.heading)
			assertNoCookies(t, resp)
			if loc := resp.Header.Get("Location"); loc != "" {
				t.Errorf("Location = %q, want none", loc)
			}
		})
	}
}

// badRequests are authorization requests with a registered redirect_uri
// that fail a later check, with the error code of each (ADR 0011 §5.4).
var badRequests = []struct {
	name  string
	edit  func(q url.Values)
	error string
}{
	{"response_type token", func(q url.Values) { q.Set("response_type", "token") }, "unsupported_response_type"},
	{"plain challenge", func(q url.Values) { q.Set("code_challenge_method", "plain") }, "invalid_request"},
	{"other resource", func(q url.Values) { q.Set("resource", "https://other.example.test/mcp") }, "invalid_request"},
	{"other scope", func(q url.Values) { q.Set("scope", "docs:write") }, "invalid_scope"},
}

// Errors go back to a client that has completed an authorization, with
// error, state and iss (ADR 0011 §5.4, ADR 0034 §1).
func TestAuthorizeRedirectsErrors(t *testing.T) {
	t.Parallel()

	for _, tt := range badRequests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			q := authorizeQuery(e.completedClient(loopbackCB), loopbackCB)
			tt.edit(q)

			resp := e.do(get(authorizePath + "?" + q.Encode()))
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("status = %d, want 302", resp.StatusCode)
			}
			assertNoStore(t, resp)
			u, err := url.Parse(resp.Header.Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if base := u.Scheme + "://" + u.Host + u.Path; base != loopbackCB {
				t.Errorf("redirect to %q, want %q", base, loopbackCB)
			}
			want := url.Values{"error": {tt.error}, "state": {testState}, "iss": {testPublicURL}}
			if got := u.Query(); got.Encode() != want.Encode() {
				t.Errorf("redirect query = %v, want %v", got, want)
			}
		})
	}
}

// A client that has never completed an authorization gets no error
// redirect: the browser stays on a page that tells nothing of the client,
// whatever its redirect URI and whether or not the person is signed in
// (ADR 0034 §1).
func TestAuthorizeErrorsOfUnprovenClientShowPage(t *testing.T) {
	t.Parallel()

	for _, redirect := range []string{remoteCB, loopbackCB} {
		for _, signedIn := range []bool{false, true} {
			for _, tt := range badRequests {
				t.Run(fmt.Sprintf("%s to %s signed in %v", tt.name, redirect, signedIn), func(t *testing.T) {
					t.Parallel()
					e := newEnv(t)
					clientID := e.client(redirect)
					q := authorizeQuery(clientID, redirect)
					tt.edit(q)
					req := get(authorizePath + "?" + q.Encode())
					if signedIn {
						req.AddCookie(sessionC(e.session(memberEmail)))
					}

					resp := e.do(req)
					if loc := resp.Header.Values("Location"); len(loc) != 0 {
						t.Errorf("Location = %q, want none", loc)
					}
					assertNoCookies(t, resp)
					body := bodyOf(t, resp)
					u, err := url.Parse(redirect)
					if err != nil {
						t.Fatal(err)
					}
					for _, s := range []string{u.Host, clientName, testState, clientID} {
						if strings.Contains(body, s) {
							t.Errorf("the page holds %q", s)
						}
					}
					resp.Body = io.NopCloser(strings.NewReader(body))
					if href := assertPage(t, resp, http.StatusBadRequest, headCant); href != "/" {
						t.Errorf("the page's button goes to %q, want /", href)
					}
				})
			}
		}
	}
}

// GET /oauth/authorize allows 30 requests a minute per client address,
// then shows the 429 page (ADR 0011 §16) with the minute as Retry-After (ADR
// 0037 decision 6).
func TestAuthorizeRateLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *oauthhttp.Options) { o.TrustedIPHeader = "X-Client-IP" })
	clientID := e.client(loopbackCB)
	target := authorizePath + "?" + authorizeQuery(clientID, loopbackCB).Encode()
	from := func(ip string) *http.Request {
		req := get(target)
		req.Header.Set("X-Client-IP", ip)
		return req
	}

	for i := range 30 {
		resp := e.do(from("192.0.2.1"))
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("request %d: status = %d, want 302", i+1, resp.StatusCode)
		}
		assertRetryAfter(t, resp, "")
	}
	resp := e.do(from("192.0.2.1"))
	assertRetryAfter(t, resp, "60")
	assertPage(t, resp, http.StatusTooManyRequests, headTooMany)
	if loc := resp.Header.Get("Location"); loc != "" {
		t.Errorf("Location = %q, want none", loc)
	}
	// Another address has its own count, an IPv6 /64 counts as one.
	if resp := e.do(from("192.0.2.2")); resp.StatusCode != http.StatusFound {
		t.Errorf("another address: status = %d, want 302", resp.StatusCode)
	}
	for i := range 30 {
		if resp := e.do(from("2001:db8::" + string(rune('a'+i%6)))); resp.StatusCode != http.StatusFound {
			t.Fatalf("v6 request %d: status = %d, want 302", i+1, resp.StatusCode)
		}
	}
	if resp := e.do(from("2001:db8::ffff")); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("same /64: status = %d, want 429", resp.StatusCode)
	}
	// A new window admits the address again.
	e.clock.Advance(time.Minute)
	if resp := e.do(from("192.0.2.1")); resp.StatusCode != http.StatusFound {
		t.Errorf("next minute: status = %d, want 302", resp.StatusCode)
	}
}

// Only GET reaches the handler: HEAD and any other method answer 405
// without storing a request (ADR 0011 §2).
func TestBrowserRouteMethods(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	clientID := e.client(loopbackCB)
	query := "?" + authorizeQuery(clientID, loopbackCB).Encode()

	tests := []struct {
		method, path, allow string
	}{
		{http.MethodHead, authorizePath + query, "GET"},
		{http.MethodPost, authorizePath + query, "GET"},
		{http.MethodHead, signInPath + "?request=x", "GET"},
		{http.MethodPost, signInPath + "?request=x", "GET"},
		{http.MethodHead, consentPath + "?request=x", "GET, POST"},
		{http.MethodPut, consentPath, "GET, POST"},
		{http.MethodGet, signOutPath, "POST"},
		{http.MethodHead, signOutPath, "POST"},
		{http.MethodHead, cssPath, "GET"},
		{http.MethodPost, cssPath, "GET"},
	}
	for _, tt := range tests {
		resp := e.do(newRequest(tt.method, tt.path, nil))
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: status = %d, want 405", tt.method, tt.path, resp.StatusCode)
		}
		if got := resp.Header.Get("Allow"); got != tt.allow {
			t.Errorf("%s %s: Allow = %q, want %q", tt.method, tt.path, got, tt.allow)
		}
		assertNoStore(t, resp)
		assertNoCookies(t, resp)
	}
	// The limiter counted none of the refused methods: 30 GETs still pass.
	for i := range 30 {
		if resp := e.do(get(authorizePath + query)); resp.StatusCode != http.StatusFound {
			t.Fatalf("GET %d after refused methods: status = %d, want 302", i+1, resp.StatusCode)
		}
	}
}

// Each of the six browser routes answers with Cache-Control: no-store and
// no CORS header, whatever the outcome (ADR 0011 §2, §18).
func TestBrowserRoutesHeaders(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	session := e.session(memberEmail)
	id := e.pending(loopbackCB)
	limited := newEnv(t)
	limitedQuery := authorizePath + "?" + authorizeQuery(limited.client(loopbackCB), loopbackCB).Encode()
	for range 30 {
		limited.do(get(limitedQuery))
	}

	tests := []struct {
		name   string
		e      *env
		req    *http.Request
		status int
	}{
		{"authorize", e, get(authorizePath + "?" + authorizeQuery(e.client(loopbackCB), loopbackCB).Encode()), http.StatusFound},
		{"authorize page", e, get(authorizePath), http.StatusBadRequest},
		{"authorize 429", limited, get(limitedQuery), http.StatusTooManyRequests},
		{"signin", e, get(signInPath + "?request=" + id), http.StatusFound},
		{"signin expired", e, get(signInPath + "?request=x"), http.StatusBadRequest},
		{"consent page", e, get(consentPath+"?request="+id, sessionC(session)), http.StatusOK},
		{"consent sign in", e, get(consentPath + "?request=" + id), http.StatusOK},
		{"consent post", e, post(consentPath, url.Values{}), http.StatusBadRequest},
		{"signout post", e, post(signOutPath, url.Values{}), http.StatusBadRequest},
		{"stylesheet", e, get(cssPath), http.StatusOK},
		{"method", e, newRequest(http.MethodDelete, consentPath, nil), http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		tt.req.Header.Set("Origin", "https://evil.example.test")
		resp := tt.e.do(tt.req)
		if resp.StatusCode != tt.status {
			t.Errorf("%s: status = %d, want %d", tt.name, resp.StatusCode, tt.status)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", tt.name, got)
		}
		for k := range resp.Header {
			if strings.HasPrefix(http.CanonicalHeaderKey(k), "Access-Control-") {
				t.Errorf("%s: CORS header %s", tt.name, k)
			}
		}
		if got := resp.Header.Get("Content-Security-Policy"); !strings.HasPrefix(got, "default-src 'self'") {
			t.Errorf("%s: Content-Security-Policy = %q, want the router's", tt.name, got)
		}
	}
}

// A nil Service mounts nothing: the /oauth/ fallback answers.
func TestRegisterNilService(t *testing.T) {
	t.Parallel()
	router := httpserver.NewRouter(nil, nil, nil, nil, nil)
	oauthhttp.Register(router, nil, nil, nil, oauthhttp.Options{})
	e := &env{t: t, router: router}
	for _, path := range []string{authorizePath, consentPath, signInPath, cssPath,
		"/.well-known/oauth-authorization-server", "/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/mcp"} {
		if resp := e.do(get(path)); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status = %d, want 404", path, resp.StatusCode)
		}
	}
	for _, path := range []string{"/oauth/register", "/oauth/token", "/oauth/revoke", signOutPath} {
		if resp := e.do(post(path, nil)); resp.StatusCode != http.StatusNotFound {
			t.Errorf("POST %s: status = %d, want 404", path, resp.StatusCode)
		}
	}
}
