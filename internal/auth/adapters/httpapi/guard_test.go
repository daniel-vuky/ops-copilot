package httpapi_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
)

func sessionC(v string) *http.Cookie { return reqCookie(sessionCookie, v) }

// reqCookie returns a request cookie. A request sends only name and value;
// the attributes are set so the value reads like the cookies the server
// sets.
func reqCookie(name, value string) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

func TestGuardUnauthenticated(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		cookie func(e *env) *http.Cookie
	}{
		{"empty", func(*env) *http.Cookie { return sessionC("") }},
		{"malformed", func(*env) *http.Cookie { return sessionC("not-a-token") }},
		{"unknown", func(*env) *http.Cookie {
			id, _ := auth.NewToken()
			return sessionC(id)
		}},
		{"expired", func(e *env) *http.Cookie {
			id := e.session(memberEmail)
			e.clock.Advance(2 * time.Hour)
			return sessionC(id)
		}},
		{"removed email", func(e *env) *http.Cookie {
			return sessionC(e.session("removed@example.com"))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			req := request(http.MethodGet, "/api/me")
			if c := tt.cookie(e); c != nil {
				req.AddCookie(c)
			}
			resp := e.do(req)
			assertJSONError(t, resp, http.StatusUnauthorized, "unauthenticated")
			assertCleared(t, resp, sessionCookie)
			assertNoStore(t, resp)
		})
	}
}

// TestGuardNoCookieSetsNoCookie checks that a request without a session
// cookie is not answered with a clearing Set-Cookie, which could race a
// fresh session cookie from a concurrent callback.
func TestGuardNoCookieSetsNoCookie(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	for _, req := range []*http.Request{
		request(http.MethodGet, "/api/me"),
		request(http.MethodGet, "/api/me", reqCookie(loginCookie, "x")),
	} {
		resp := e.do(req)
		assertJSONError(t, resp, http.StatusUnauthorized, "unauthenticated")
		if got := resp.Header.Values("Set-Cookie"); len(got) != 0 {
			t.Errorf("Set-Cookie = %q, want none without a session cookie", got)
		}
		assertNoStore(t, resp)
	}
}

func TestSignOutStoreErrorKeepsCookie(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.session(memberEmail)
	e.sessions.setDeleteErr(errStore)

	req := request(http.MethodPost, "/api/auth/signout", sessionC(id))
	req.Header.Set("X-CSRF-Token", auth.CSRFToken(id))
	resp := e.do(req)
	assertJSONError(t, resp, http.StatusInternalServerError, "internal")
	if got := resp.Header.Values("Set-Cookie"); len(got) != 0 {
		t.Errorf("Set-Cookie = %q, want the cookie kept", got)
	}
	assertNoStore(t, resp)
	if !e.sessions.has(id) {
		t.Error("session gone after a failed sign-out")
	}
}

func TestHandleAPIRefusesPatternsOutsideAPI(t *testing.T) {
	t.Parallel()

	for _, p := range []string{
		"/me", "GET /me", "/api", "GET /api", "/api/", "GET /api/", "example.com/api/",
		"GET example.com/x", "/apix/y", "POST /oauth/google/x",
	} {
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			defer func() {
				if recover() == nil {
					t.Errorf("HandleAPI(%q) did not panic", p)
				}
			}()
			e.h.HandleAPI(p, http.NotFoundHandler())
		})
	}

	for _, p := range []string{"GET /api/x", "/api/y", "POST /api/z/{id}", "GET example.com/api/w"} {
		t.Run(p, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.h.HandleAPI(p, http.NotFoundHandler())
		})
	}
}

func TestGuardStoreErrorKeepsCookie(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.session(memberEmail)
	e.sessions.setErr(errStore)

	resp := e.do(request(http.MethodGet, "/api/me", sessionC(id)))
	assertJSONError(t, resp, http.StatusInternalServerError, "internal")
	if c := responseCookie(t, resp, sessionCookie); c != nil {
		t.Errorf("Set-Cookie %q on a store error, want the cookie kept", c.Raw)
	}
	assertNoStore(t, resp)
}

func TestGuardCSRF(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		token  func(id string) string
		status int
		code   string
	}{
		{"missing", func(string) string { return "" }, http.StatusForbidden, "csrf"},
		{"wrong", func(string) string { return auth.CSRFToken("x") }, http.StatusForbidden, "csrf"},
		{"other session", func(string) string {
			other, _ := auth.NewToken()
			return auth.CSRFToken(other)
		}, http.StatusForbidden, "csrf"},
		{"right", auth.CSRFToken, http.StatusNoContent, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			id := e.session(memberEmail)
			req := request(http.MethodPost, "/api/auth/signout", sessionC(id))
			if tok := tt.token(id); tok != "" {
				req.Header.Set("X-CSRF-Token", tok)
			}
			resp := e.do(req)
			assertNoStore(t, resp)
			if tt.code != "" {
				assertJSONError(t, resp, tt.status, tt.code)
				if !e.sessions.has(id) {
					t.Error("session deleted despite a CSRF failure")
				}
				return
			}
			if resp.StatusCode != tt.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.status)
			}
		})
	}
}

func TestGuardSafeMethodsSkipCSRF(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.session(memberEmail)

	resp := e.do(request(http.MethodHead, "/api/me", sessionC(id)))
	if resp.StatusCode != http.StatusOK {
		t.Errorf("HEAD /api/me status = %d, want 200", resp.StatusCode)
	}
	assertNoStore(t, resp)

	// OPTIONS passes the guard without a token and reaches the inner mux,
	// which has no OPTIONS route.
	resp = e.do(request(http.MethodOptions, "/api/me", sessionC(id)))
	assertJSONError(t, resp, http.StatusMethodNotAllowed, "method_not_allowed")
	if got := resp.Header.Get("Allow"); got != "GET, HEAD" {
		t.Errorf("Allow = %q, want %q", got, "GET, HEAD")
	}
}

func TestGuardUnknownPath(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	resp := e.do(request(http.MethodGet, "/api/nope"))
	assertJSONError(t, resp, http.StatusUnauthorized, "unauthenticated")

	id := e.session(memberEmail)
	resp = e.do(request(http.MethodGet, "/api/nope", sessionC(id)))
	assertJSONError(t, resp, http.StatusNotFound, "not_found")
	assertNoStore(t, resp)
	if c := responseCookie(t, resp, sessionCookie); c != nil {
		t.Errorf("Set-Cookie %q on a 404", c.Raw)
	}
}

func TestGuardWrongMethodIsJSON405(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.session(memberEmail)

	resp := e.do(request(http.MethodGet, "/api/auth/signout", sessionC(id)))
	assertJSONError(t, resp, http.StatusMethodNotAllowed, "method_not_allowed")
	if got := resp.Header.Get("Allow"); got != "POST" {
		t.Errorf("Allow = %q, want POST", got)
	}
	assertNoStore(t, resp)
	if !e.sessions.has(id) {
		t.Error("GET signout deleted the session")
	}

	req := request(http.MethodDelete, "/api/me", sessionC(id))
	req.Header.Set("X-CSRF-Token", auth.CSRFToken(id))
	resp = e.do(req)
	assertJSONError(t, resp, http.StatusMethodNotAllowed, "method_not_allowed")
	if got := resp.Header.Get("Allow"); got != "GET, HEAD" {
		t.Errorf("Allow = %q, want %q", got, "GET, HEAD")
	}
}

func TestGuardEscapedSlashIsOneSegment(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	// At guard level, an escaped slash names no route and still needs a
	// session first.
	rec := httptest.NewRecorder()
	e.h.API().ServeHTTP(rec, request(http.MethodPost, "/api/auth%2Fsignout"))
	assertJSONError(t, rec.Result(), http.StatusUnauthorized, "unauthenticated")

	id := e.session(memberEmail)
	req := request(http.MethodPost, "/api/auth%2Fsignout", sessionC(id))
	req.Header.Set("X-CSRF-Token", auth.CSRFToken(id))
	rec = httptest.NewRecorder()
	e.h.API().ServeHTTP(rec, req)
	assertJSONError(t, rec.Result(), http.StatusNotFound, "not_found")
	if !e.sessions.has(id) {
		t.Error("escaped signout path deleted the session")
	}

	// At router level, /api%2Fme is one segment and belongs to the SPA.
	resp := e.do(request(http.MethodGet, "/api%2Fme"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api%%2Fme status = %d, want 200 from the SPA", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "spa" {
		t.Errorf("GET /api%%2Fme body = %q, want the SPA", body)
	}
}

func TestMe(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		email, role string
	}{{memberEmail, "member"}, {adminEmail, "admin"}} {
		t.Run(tt.role, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			id := e.session(tt.email)
			resp := e.do(request(http.MethodGet, "/api/me", sessionC(id)))
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			assertNoStore(t, resp)
			if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Errorf("Content-Type = %q", ct)
			}
			var got map[string]string
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{
				"email": tt.email, "name": memberName, "role": tt.role, "csrfToken": auth.CSRFToken(id),
			}
			if len(got) != len(want) {
				t.Errorf("body = %v, want %v", got, want)
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s = %q, want %q", k, got[k], v)
				}
			}
		})
	}
}

func TestSignOut(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.session(memberEmail)
	other := e.session(memberEmail)

	req := request(http.MethodPost, "/api/auth/signout", sessionC(id))
	req.Header.Set("X-CSRF-Token", auth.CSRFToken(id))
	resp := e.do(req)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	assertCleared(t, resp, sessionCookie)
	assertNoStore(t, resp)
	if e.sessions.has(id) {
		t.Error("session still stored after sign-out")
	}
	if !e.sessions.has(other) {
		t.Error("sign-out deleted another session")
	}

	resp = e.do(request(http.MethodGet, "/api/me", sessionC(id)))
	assertJSONError(t, resp, http.StatusUnauthorized, "unauthenticated")
}

func TestRequireAdmin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	resp := e.do(request(http.MethodGet, "/api/admin-only", sessionC(e.session(memberEmail))))
	assertJSONError(t, resp, http.StatusForbidden, "forbidden")
	assertNoStore(t, resp)

	resp = e.do(request(http.MethodGet, "/api/admin-only", sessionC(e.session(adminEmail))))
	if resp.StatusCode != http.StatusOK {
		t.Errorf("admin status = %d, want 200", resp.StatusCode)
	}
}

func TestRequireAdminWithoutPrincipal(t *testing.T) {
	t.Parallel()
	called := false
	h := httpapi.RequireAdmin(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(http.MethodGet, "/api/admin-only"))
	assertJSONError(t, rec.Result(), http.StatusInternalServerError, "internal")
	if called {
		t.Error("next ran without a principal")
	}
}

func TestAccessLogRecordsInnerRoute(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.session(memberEmail)

	e.do(request(http.MethodGet, "/api/me", sessionC(id)))
	resp := e.do(request(http.MethodGet, "/api/boom", sessionC(id)))
	assertJSONError(t, resp, http.StatusInternalServerError, "internal")

	routes := accessLogRoutes(t, e.logs.String())
	if !slices.Equal(routes, []string{"GET /api/me", "GET /api/boom"}) {
		t.Errorf("access-log routes = %q, want [GET /api/me GET /api/boom]", routes)
	}
}

func TestSessionPrincipal(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	p, ok, err := httpapi.SessionPrincipal(request(http.MethodGet, "/oauth/authorize"), e.svc)
	if ok || err != nil || p != (auth.Principal{}) {
		t.Errorf("no cookie: %+v, %v, %v; want zero, false, nil", p, ok, err)
	}

	p, ok, err = httpapi.SessionPrincipal(request(http.MethodGet, "/", sessionC("bad")), e.svc)
	if ok || err != nil {
		t.Errorf("malformed: %+v, %v, %v; want false, nil", p, ok, err)
	}

	p, ok, err = httpapi.SessionPrincipal(request(http.MethodGet, "/", sessionC(e.session("removed@example.com"))), e.svc)
	if ok || err != nil {
		t.Errorf("removed: %+v, %v, %v; want false, nil", p, ok, err)
	}

	id := e.session(adminEmail)
	p, ok, err = httpapi.SessionPrincipal(request(http.MethodGet, "/", sessionC(id)), e.svc)
	if !ok || err != nil || p.Email != adminEmail || p.Role != auth.RoleAdmin {
		t.Errorf("valid: %+v, %v, %v", p, ok, err)
	}

	e.sessions.setErr(errStore)
	_, ok, err = httpapi.SessionPrincipal(request(http.MethodGet, "/", sessionC(id)), e.svc)
	if ok || !errors.Is(err, errStore) {
		t.Errorf("store error: ok=%v err=%v; want false and the store error", ok, err)
	}
}
