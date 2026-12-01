package httpapi_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
)

// consentTarget returns a consent target for a fresh request id and the
// text it holds.
func consentTarget(t *testing.T) (auth.ReturnTarget, string) {
	t.Helper()
	id, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	return auth.ConsentTarget(id), "/oauth/consent?request=" + id
}

// startSignIn serves StartSignIn for target outside any route and returns
// the response.
func (e *env) startSignIn(target auth.ReturnTarget) *http.Response {
	e.t.Helper()
	rec := httptest.NewRecorder()
	e.h.StartSignIn(rec, request(http.MethodGet, "/oauth/consent/signin"), target)
	return rec.Result()
}

func TestStartSignIn(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	target, _ := consentTarget(t)

	resp := e.startSignIn(target)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	assertNoStore(t, resp)
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, providerURL+"?state=") {
		t.Errorf("Location = %q, want the provider URL", loc)
	}
	c := responseCookie(t, resp, loginCookie)
	if c == nil {
		t.Fatal("no login cookie")
	}
	assertHostAttrs(t, c)
	if c.MaxAge != 600 {
		t.Errorf("login MaxAge = %d, want 600", c.MaxAge)
	}
	// A pending login reports no outcome.
	if got := e.h.SignInResult(request(http.MethodGet, "/", reqCookie(loginCookie, c.Value))); got != (auth.Result{State: auth.SignInNone}) {
		t.Errorf("pending: SignInResult = %+v, want none", got)
	}
	if lines := signInLines(t, e.logs.String()); len(lines) != 0 {
		t.Errorf("sign-in log lines = %v, want none for a started sign-in", lines)
	}
}

// TestStartSignInProviderDown checks that StartSignIn, like the start
// route, stores a failed outcome for the target and sends the browser back
// to it when the provider cannot start a sign-in.
func TestStartSignInProviderDown(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.provider.authErr = errors.New("discovery down")
	target, to := consentTarget(t)

	resp := e.startSignIn(target)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	assertNoStore(t, resp)
	if got := resp.Header.Get("Location"); got != to {
		t.Errorf("Location = %q, want %q", got, to)
	}
	out := loginOf(t, resp)
	assertHostAttrs(t, responseCookie(t, resp, loginCookie))
	want := auth.Result{State: auth.SignInFailed, ReturnTo: to}
	if got := e.h.SignInResult(request(http.MethodGet, to, out)); got != want {
		t.Errorf("SignInResult = %+v, want %+v", got, want)
	}

	lines := signInLines(t, e.logs.String())
	if len(lines) != 1 || lines[0]["outcome"] != "failed" || lines[0]["reason"] != auth.ReasonProviderUnavailable {
		t.Errorf("sign-in log lines = %v, want one failed provider_unavailable", lines)
	}
}

// TestConsentSignInRefused runs a sign-in started for the consent target
// through the real callback: the browser returns to the target and
// SignInResult reports the refusal with that target, while
// /oauth/google/result keeps its ADR 0007 §2 shape.
func TestConsentSignInRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.provider.identity = auth.Identity{Email: refusedEmail, EmailVerified: true, Name: memberName}
	target, to := consentTarget(t)

	start := e.startSignIn(target)
	login := loginOf(t, start)
	state := strings.TrimPrefix(start.Header.Get("Location"), providerURL+"?state=")

	resp := e.callback("192.0.2.1:1234", state, login)
	if got := resp.Header.Get("Location"); got != to {
		t.Fatalf("callback Location = %q, want %q", got, to)
	}
	out := loginOf(t, resp)

	want := auth.Result{State: auth.SignInRefused, Email: refusedEmail, ReturnTo: to}
	if got := e.h.SignInResult(request(http.MethodGet, to, out)); got != want {
		t.Errorf("SignInResult = %+v, want %+v", got, want)
	}
	if got := e.result(out); got["state"] != "refused" || got["email"] != refusedEmail || len(got) != 2 {
		t.Errorf("/oauth/google/result = %v, want only state and email", got)
	}
	assertLogsClean(t, e.logs.String(), state, login.Value)
}

func TestSignInResultWithoutCookie(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	for name, req := range map[string]*http.Request{
		"no cookie": request(http.MethodGet, "/"),
		"garbage":   request(http.MethodGet, "/", reqCookie(loginCookie, "garbage")),
	} {
		if got := e.h.SignInResult(req); got != (auth.Result{State: auth.SignInNone}) {
			t.Errorf("%s: SignInResult = %+v, want none", name, got)
		}
	}
}

func TestSessionValue(t *testing.T) {
	t.Parallel()

	if got := httpapi.SessionValue(request(http.MethodGet, "/")); got != "" {
		t.Errorf("no cookie: SessionValue = %q, want empty", got)
	}
	if got := httpapi.SessionValue(request(http.MethodGet, "/", reqCookie(loginCookie, "x"))); got != "" {
		t.Errorf("login cookie only: SessionValue = %q, want empty", got)
	}
	id, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if got := httpapi.SessionValue(request(http.MethodGet, "/", sessionC(id))); got != id {
		t.Errorf("SessionValue = %q, want the cookie value", got)
	}
}

func TestSignOutBrowser(t *testing.T) {
	t.Parallel()

	t.Run("with a login cookie", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		id := e.session(memberEmail)
		other := e.session(memberEmail)

		rec := httptest.NewRecorder()
		err := e.h.SignOutBrowser(rec, request(http.MethodPost, "/oauth/signout", sessionC(id), reqCookie(loginCookie, "x")))
		if err != nil {
			t.Fatalf("SignOutBrowser: %v", err)
		}
		resp := rec.Result()
		assertCleared(t, resp, sessionCookie)
		assertCleared(t, resp, loginCookie)
		if e.sessions.has(id) {
			t.Error("session still stored after sign-out")
		}
		if !e.sessions.has(other) {
			t.Error("sign-out deleted another session")
		}
		if resp.StatusCode != http.StatusOK || rec.Body.Len() != 0 {
			t.Errorf("SignOutBrowser wrote status %d and %d bytes; the caller answers", resp.StatusCode, rec.Body.Len())
		}
	})

	t.Run("without a login cookie", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		id := e.session(memberEmail)

		rec := httptest.NewRecorder()
		if err := e.h.SignOutBrowser(rec, request(http.MethodPost, "/oauth/signout", sessionC(id))); err != nil {
			t.Fatalf("SignOutBrowser: %v", err)
		}
		resp := rec.Result()
		assertCleared(t, resp, sessionCookie)
		if c := responseCookie(t, resp, loginCookie); c != nil {
			t.Errorf("Set-Cookie %q for the login cookie, want none", c.Raw)
		}
	})

	t.Run("store error keeps the cookies", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		id := e.session(memberEmail)
		e.sessions.setDeleteErr(errStore)

		rec := httptest.NewRecorder()
		err := e.h.SignOutBrowser(rec, request(http.MethodPost, "/oauth/signout", sessionC(id), reqCookie(loginCookie, "x")))
		if !errors.Is(err, errStore) {
			t.Errorf("err = %v, want the store error", err)
		}
		if got := rec.Result().Header.Values("Set-Cookie"); len(got) != 0 {
			t.Errorf("Set-Cookie = %q, want the cookies kept", got)
		}
		if !e.sessions.has(id) {
			t.Error("session gone after a failed sign-out")
		}
	})
}
