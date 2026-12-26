package httpapi_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	oauthhttp "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/httpapi"
)

// signInURL is the sign-in detour of request id.
func signInURL(id string) string { return signInPath + "?request=" + id }

// consentURL is the consent page of request id.
func consentURL(id string) string { return consentPath + "?request=" + id }

// detour runs GET /oauth/consent/signin for request id and the Google
// callback after it, and returns the callback's response.
func (e *env) detour(id string) *http.Response {
	e.t.Helper()
	start := e.do(get(signInURL(id)))
	if start.StatusCode != http.StatusFound {
		e.t.Fatalf("signin status = %d, want 302", start.StatusCode)
	}
	loc := start.Header.Get("Location")
	if !strings.HasPrefix(loc, providerURL+"?state=") {
		e.t.Fatalf("signin Location = %q, want the provider", loc)
	}
	login := responseCookie(start, loginCookie)
	if login == nil || login.Value == "" {
		e.t.Fatal("signin set no login cookie")
	}
	state, err := url.QueryUnescape(strings.TrimPrefix(loc, providerURL+"?state="))
	if err != nil {
		e.t.Fatal(err)
	}
	req := get(authhttp.GoogleCallbackPath+"?"+url.Values{"state": {state}, "code": {"the-code"}}.Encode(), loginC(login.Value))
	req.RemoteAddr = "192.0.2.10:1234"
	return e.do(req)
}

// The detour starts a Google sign-in whose return target is the consent
// page; after it the consent page shows (ADR 0011 §6).
func TestSignInDetour(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.pending(loopbackCB)

	cb := e.detour(id)
	if cb.StatusCode != http.StatusFound || cb.Header.Get("Location") != consentURL(id) {
		t.Fatalf("callback: %d to %q, want 302 to %q", cb.StatusCode, cb.Header.Get("Location"), consentURL(id))
	}
	session := responseCookie(cb, sessionCookie)
	if session == nil || session.Value == "" {
		t.Fatal("callback set no session")
	}

	resp := e.do(get(consentURL(id), sessionC(session.Value)))
	assertPage(t, resp, http.StatusOK, headConsent)
}

// The detour of a request that is not pending shows the expired page and
// starts no sign-in.
func TestSignInDetourExpired(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		query func(e *env, id string) string
	}{
		{"no request", func(*env, string) string { return "" }},
		{"malformed", func(*env, string) string { return "?request=not-an-id" }},
		{"unknown", func(*env, string) string {
			other, _ := auth.NewToken()
			return "?request=" + other
		}},
		{"twice", func(_ *env, id string) string { return "?request=" + id + "&request=" + id }},
		{"ten minutes old", func(e *env, id string) string {
			e.clock.Advance(10 * time.Minute)
			return "?request=" + id
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			id := e.pending(loopbackCB)

			resp := e.do(get(signInPath + tt.query(e, id)))
			assertPage(t, resp, http.StatusBadRequest, headExpired)
			assertNoCookies(t, resp)
		})
	}
}

// hiddenRE matches a hidden form field.
var hiddenRE = regexp.MustCompile(`<input type="hidden" name="([a-z]+)" value="([^"]*)">`)

// forms returns the hidden fields of each form of body, in order.
func forms(t *testing.T, body string) []map[string]string {
	t.Helper()
	var out []map[string]string
	for _, f := range regexp.MustCompile(`(?s)<form .*?</form>`).FindAllString(body, -1) {
		fields := map[string]string{}
		for _, m := range hiddenRE.FindAllStringSubmatch(f, -1) {
			fields[m[1]] = m[2]
		}
		out = append(out, fields)
	}
	return out
}

// The consent page shows the client, its redirect host and the person, and
// carries the two form tokens of ADR 0011 §7. Showing it leaves the request
// pending.
func TestConsentPage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		redirect string
		want     string
		loopback bool
	}{
		{"loopback", loopbackCB, "It will return you to 127.0.0.1:53172 (this computer)", true},
		{"remote", remoteCB, "It will return you to app.example.test Only allow", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			session := e.session(memberEmail)
			id := e.pending(tt.redirect)

			resp := e.do(get(consentURL(id), sessionC(session)))
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			assertNoStore(t, resp)
			assertNoCookies(t, resp)
			body := bodyOf(t, resp)
			text := textOf(body)
			for _, want := range []string{headConsent, "Signed in as " + memberEmail, clientName, tt.want} {
				if !strings.Contains(text, want) {
					t.Errorf("text lacks %q\ntext: %s", want, text)
				}
			}
			if !tt.loopback && strings.Contains(text, "(this computer)") {
				t.Error("a remote host is marked (this computer)")
			}

			got := forms(t, body)
			if len(got) != 2 {
				t.Fatalf("page has %d forms, want 2", len(got))
			}
			wantSignOut := map[string]string{"request": id, "token": formToken(signOutLabel, session, id)}
			wantConsent := map[string]string{"request": id, "token": formToken(consentLabel, session, id)}
			if fmt.Sprint(got[0]) != fmt.Sprint(wantSignOut) {
				t.Errorf("sign-out form = %v, want %v", got[0], wantSignOut)
			}
			if fmt.Sprint(got[1]) != fmt.Sprint(wantConsent) {
				t.Errorf("consent form = %v, want %v", got[1], wantConsent)
			}
			if _, ok := e.svc.Request(id); !ok {
				t.Error("showing the page consumed the request")
			}
		})
	}
}

// Without a session the consent page asks to sign in, or shows the outcome
// of a sign-in made for this very request (ADR 0011 §6).
func TestConsentPageWithoutSession(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// login returns the login cookie the browser has, or nil.
		login   func(e *env, id string) *http.Cookie
		status  int
		heading string
	}{
		{"no cookie", func(*env, string) *http.Cookie { return nil }, http.StatusOK, headSignIn},
		{"garbage login cookie", func(*env, string) *http.Cookie { return loginC("garbage") }, http.StatusOK, headSignIn},
		{"pending login", func(e *env, id string) *http.Cookie {
			return loginC(responseCookie(e.do(get(signInURL(id))), loginCookie).Value)
		}, http.StatusOK, headSignIn},
		{"refused for this request", func(e *env, id string) *http.Cookie {
			e.provider.set(auth.Identity{Email: refusedEmail, EmailVerified: true}, nil)
			return loginC(responseCookie(e.detour(id), loginCookie).Value)
		}, http.StatusForbidden, refusedTitle},
		{"failed for this request", func(e *env, id string) *http.Cookie {
			e.provider.set(auth.Identity{}, errors.New("exchange down"))
			return loginC(responseCookie(e.detour(id), loginCookie).Value)
		}, http.StatusOK, headFailed},
		{"refused for another request", func(e *env, _ string) *http.Cookie {
			e.provider.set(auth.Identity{Email: refusedEmail, EmailVerified: true}, nil)
			other := e.pending(loopbackCB)
			return loginC(responseCookie(e.detour(other), loginCookie).Value)
		}, http.StatusOK, headSignIn},
		{"refused for the app", func(e *env, _ string) *http.Cookie {
			e.provider.set(auth.Identity{Email: refusedEmail, EmailVerified: true}, nil)
			start := e.do(get("/oauth/google/start?return_to=%2F"))
			login := responseCookie(start, loginCookie).Value
			state, _ := url.QueryUnescape(strings.TrimPrefix(start.Header.Get("Location"), providerURL+"?state="))
			cb := e.do(get(authhttp.GoogleCallbackPath+"?"+url.Values{"state": {state}, "code": {"c"}}.Encode(), loginC(login)))
			return loginC(responseCookie(cb, loginCookie).Value)
		}, http.StatusOK, headSignIn},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			id := e.pending(loopbackCB)
			req := get(consentURL(id))
			if c := tt.login(e, id); c != nil {
				req.AddCookie(c)
			}

			resp := e.do(req)
			if href := assertPage(t, resp, tt.status, tt.heading); href != signInURL(id) {
				t.Errorf("button href = %q, want %q", href, signInURL(id))
			}
			assertNoCookies(t, resp)
			if _, ok := e.svc.Request(id); !ok {
				t.Error("the page consumed the request")
			}
		})
	}
}

// A consent page for a request that is not pending shows the expired page,
// signed in or not.
func TestConsentPageExpired(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		query func(e *env, id string) string
	}{
		{"no request", func(*env, string) string { return "" }},
		{"malformed", func(*env, string) string { return "?request=%3Cscript%3E" }},
		{"unknown", func(*env, string) string {
			other, _ := auth.NewToken()
			return "?request=" + other
		}},
		{"twice", func(_ *env, id string) string { return "?request=" + id + "&request=" + id }},
		{"ten minutes old", func(e *env, id string) string {
			e.clock.Advance(10 * time.Minute)
			return "?request=" + id
		}},
	}
	for _, tt := range tests {
		for _, signedIn := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s signed in %v", tt.name, signedIn), func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				id := e.pending(loopbackCB)
				req := get(consentPath + tt.query(e, id))
				if signedIn {
					req.AddCookie(sessionC(e.session(memberEmail)))
				}
				assertPage(t, e.do(req), http.StatusBadRequest, headExpired)
			})
		}
	}
}

// A store fault while the session is checked shows the can't-complete page
// with 500 and logs the fault, without the session.
func TestConsentPageStoreFault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	session := e.session(memberEmail)
	id := e.pending(loopbackCB)
	e.sessions.failReads(errStore)

	assertPage(t, e.do(get(consentURL(id), sessionC(session))), http.StatusInternalServerError, headCant)
	logs := e.logs.String()
	if !strings.Contains(logs, "store fault") {
		t.Errorf("logs lack the fault:\n%s", logs)
	}
	assertLogsClean(t, logs, session, id)
}

// clientAnswer parses a 303 to the client's redirect URI and returns its
// query.
func clientAnswer(t *testing.T, resp *http.Response, redirect string) url.Values {
	t.Helper()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	assertNoStore(t, resp)
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if base := u.Scheme + "://" + u.Host + u.Path; base != redirect {
		t.Fatalf("redirect to %q, want %q", base, redirect)
	}
	return u.Query()
}

// Allow answers the client with a code, state and iss (303), stores the
// code for the person and consumes the request (ADR 0011 §7).
func TestConsentAllow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	session := e.session(memberEmail)
	id := e.pending(loopbackCB)
	form := consentForm(session, id, "allow")

	q := clientAnswer(t, e.do(post(consentPath, form, sessionC(session))), loopbackCB)
	code := q.Get("code")
	if len(q) != 3 || !auth.ValidToken(code) || q.Get("state") != testState || q.Get("iss") != testPublicURL {
		t.Fatalf("answer = %v, want code, state and iss", q)
	}
	stored, ok, err := e.store.CodeByHash(t.Context(), auth.HashToken(code))
	if err != nil || !ok {
		t.Fatalf("CodeByHash = %v, %v", ok, err)
	}
	if stored.Email != memberEmail || stored.RedirectURI != loopbackCB || stored.Challenge != testChallenge {
		t.Errorf("stored code = %+v", stored)
	}
	if _, ok := e.svc.Request(id); ok {
		t.Error("the request is still pending")
	}

	// The answer consumed the request: the same form again is expired.
	assertPage(t, e.do(post(consentPath, form, sessionC(session))), http.StatusBadRequest, headExpired)
	assertLogsClean(t, e.logs.String(), code, testState, session, id, form.Get("token"))
}

// The consent page shows the host in lower case, and the answer still goes
// to the redirect URI as registered (ADR 0036 §3).
func TestConsentMixedCaseHost(t *testing.T) {
	t.Parallel()
	const redirect = "https://APP.Example.test/cb"
	e := newEnv(t)
	session := e.session(memberEmail)
	id := e.pending(redirect)

	body := bodyOf(t, e.do(get(consentURL(id), sessionC(session))))
	if text := textOf(body); !strings.Contains(text, "It will return you to app.example.test Only allow") {
		t.Errorf("text lacks the lower-case host\ntext: %s", text)
	}
	if strings.Contains(body, "APP.Example.test") {
		t.Error("the page holds the host as registered")
	}

	resp := e.do(post(consentPath, consentForm(session, id, "allow"), sessionC(session)))
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, redirect+"?") {
		t.Errorf("Location = %q, want it at %s", loc, redirect)
	}
}

// Deny answers the client with access_denied, state and iss, and consumes
// the request. It needs the form token, not a live session.
func TestConsentDeny(t *testing.T) {
	t.Parallel()

	for _, live := range []bool{true, false} {
		t.Run(fmt.Sprintf("session live %v", live), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			id := e.pending(remoteCB)
			session := e.session(memberEmail)
			if !live {
				session = e.shortSession(memberEmail, time.Minute)
				e.clock.Advance(2 * time.Minute)
			}

			q := clientAnswer(t, e.do(post(consentPath, consentForm(session, id, "deny"), sessionC(session))), remoteCB)
			want := url.Values{"error": {"access_denied"}, "state": {testState}, "iss": {testPublicURL}}
			if q.Encode() != want.Encode() {
				t.Errorf("answer = %v, want %v", q, want)
			}
			if _, ok := e.svc.Request(id); ok {
				t.Error("the request is still pending")
			}
		})
	}
}

// Allow from a browser whose session is no longer valid goes back to the
// consent page, which asks to sign in; the request stays pending.
func TestConsentAllowWithoutSession(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// lose returns a session cookie value that is no longer valid
		// while the request is still pending.
		lose func(e *env) string
	}{
		{"signed out elsewhere", func(e *env) string {
			session := e.session(memberEmail)
			if err := e.db.Write(e.t.Context(), func(ctx context.Context) error {
				return e.sessions.DeleteSession(ctx, auth.HashToken(session))
			}); err != nil {
				e.t.Fatal(err)
			}
			return session
		}},
		{"expired", func(e *env) string {
			session := e.shortSession(memberEmail, time.Minute)
			e.clock.Advance(2 * time.Minute)
			return session
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			id := e.pending(loopbackCB)
			session := tt.lose(e)

			resp := e.do(post(consentPath, consentForm(session, id, "allow"), sessionC(session)))
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != consentURL(id) {
				t.Fatalf("got %d to %q, want 303 to %q", resp.StatusCode, resp.Header.Get("Location"), consentURL(id))
			}
			assertNoStore(t, resp)
			assertNoCookies(t, resp)
			if _, ok := e.svc.Request(id); !ok {
				t.Error("the request was consumed")
			}
		})
	}
}

// shortSession stores a session for email that ends after d and returns
// its cookie value.
func (e *env) shortSession(email string, d time.Duration) string {
	e.t.Helper()
	id, err := auth.NewToken()
	if err != nil {
		e.t.Fatal(err)
	}
	now := e.clock.Now()
	if err := e.db.Write(e.t.Context(), func(ctx context.Context) error {
		return e.sessions.CreateSession(ctx, auth.Session{
			IDHash: auth.HashToken(id), Email: email, Name: memberName, CreatedAt: now, ExpiresAt: now.Add(d),
		})
	}); err != nil {
		e.t.Fatalf("CreateSession: %v", err)
	}
	return id
}

// A consent form with a bad shape or token is refused with a page; the
// request stays pending.
func TestConsentRefusedForms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		form   func(session, id string) string
		cookie bool // send the session cookie
		status int
	}{
		{"empty", func(string, string) string { return "" }, true, http.StatusBadRequest},
		{"bad encoding", func(string, string) string { return "request=%zz" }, true, http.StatusBadRequest},
		{"no token", func(s, id string) string {
			f := consentForm(s, id, "allow")
			f.Del("token")
			return f.Encode()
		}, true, http.StatusBadRequest},
		{"no decision", func(s, id string) string {
			f := consentForm(s, id, "allow")
			f.Del("decision")
			return f.Encode()
		}, true, http.StatusBadRequest},
		{"other decision", func(s, id string) string { return consentForm(s, id, "maybe").Encode() }, true, http.StatusBadRequest},
		{"request twice", func(s, id string) string {
			f := consentForm(s, id, "allow")
			f.Add("request", id)
			return f.Encode()
		}, true, http.StatusBadRequest},
		{"token twice", func(s, id string) string {
			f := consentForm(s, id, "allow")
			f.Add("token", f.Get("token"))
			return f.Encode()
		}, true, http.StatusBadRequest},
		{"malformed id", func(s, _ string) string { return consentForm(s, "short", "allow").Encode() }, true, http.StatusBadRequest},
		{"wrong token", func(s, id string) string {
			f := consentForm(s, id, "allow")
			f.Set("token", formToken(consentLabel, s, id+"x"))
			return f.Encode()
		}, true, http.StatusForbidden},
		{"sign-out token", func(s, id string) string {
			f := consentForm(s, id, "allow")
			f.Set("token", formToken(signOutLabel, s, id))
			return f.Encode()
		}, true, http.StatusForbidden},
		{"token of another session", func(_ string, id string) string {
			other, _ := auth.NewToken()
			return consentForm(other, id, "allow").Encode()
		}, true, http.StatusForbidden},
		{"no session cookie", func(s, id string) string { return consentForm(s, id, "allow").Encode() }, false, http.StatusForbidden},
		{"deny without session cookie", func(s, id string) string { return consentForm(s, id, "deny").Encode() }, false, http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			session := e.session(memberEmail)
			id := e.pending(loopbackCB)
			req := newRequest(http.MethodPost, consentPath, strings.NewReader(tt.form(session, id)))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if tt.cookie {
				req.AddCookie(sessionC(session))
			}

			resp := e.do(req)
			assertPage(t, resp, tt.status, headCant)
			assertNoCookies(t, resp)
			if _, ok := e.svc.Request(id); !ok {
				t.Error("a refused form consumed the request")
			}
		})
	}
}

// Allow for a client deleted after the request was made shows "Unknown
// app" (ADR 0011 §7).
func TestConsentAllowClientGone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	session := e.session(memberEmail)
	id := e.pending(loopbackCB)
	if err := e.db.Write(t.Context(), func(ctx context.Context) error {
		_, err := e.store.DeleteStaleClients(ctx, e.clock.Now().Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	resp := e.do(post(consentPath, consentForm(session, id, "allow"), sessionC(session)))
	assertPage(t, resp, http.StatusBadRequest, headUnknown)
}

// A store fault while Allow checks the session shows the can't-complete
// page with 500 and keeps the request.
func TestConsentAllowStoreFault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	session := e.session(memberEmail)
	id := e.pending(loopbackCB)
	e.sessions.failReads(errStore)

	resp := e.do(post(consentPath, consentForm(session, id, "allow"), sessionC(session)))
	assertPage(t, resp, http.StatusInternalServerError, headCant)
	if _, ok := e.svc.Request(id); !ok {
		t.Error("the request was consumed")
	}
	assertLogsClean(t, e.logs.String(), session, id)
}

// Sign out ends the session and goes back to the consent page of the
// request, which stays pending (ADR 0011 §7).
func TestSignOut(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	session := e.session(memberEmail)
	id := e.pending(loopbackCB)

	resp := e.do(post(signOutPath, signOutForm(session, id), sessionC(session), loginC("stale")))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != consentURL(id) {
		t.Fatalf("got %d to %q, want 303 to %q", resp.StatusCode, resp.Header.Get("Location"), consentURL(id))
	}
	assertNoStore(t, resp)
	for _, name := range []string{sessionCookie, loginCookie} {
		if c := responseCookie(resp, name); c == nil || c.MaxAge >= 0 {
			t.Errorf("%s not cleared", name)
		}
	}
	if e.hasSession(session) {
		t.Error("the session is still stored")
	}
	if _, ok := e.svc.Request(id); !ok {
		t.Error("sign-out consumed the request")
	}
	// The consent page now asks to sign in.
	assertPage(t, e.do(get(consentURL(id))), http.StatusOK, headSignIn)
	assertLogsClean(t, e.logs.String(), session, id)
}

// A sign-out form with a bad shape or token is refused; the session stays.
func TestSignOutRefusedForms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		form   func(session, id string) url.Values
		cookie bool
		status int
	}{
		{"empty", func(string, string) url.Values { return url.Values{} }, true, http.StatusBadRequest},
		{"no token", func(s, id string) url.Values {
			f := signOutForm(s, id)
			f.Del("token")
			return f
		}, true, http.StatusBadRequest},
		{"malformed id", func(s, _ string) url.Values { return signOutForm(s, "../../x") }, true, http.StatusBadRequest},
		{"request twice", func(s, id string) url.Values {
			f := signOutForm(s, id)
			f.Add("request", id)
			return f
		}, true, http.StatusBadRequest},
		{"consent token", func(s, id string) url.Values {
			f := signOutForm(s, id)
			f.Set("token", formToken(consentLabel, s, id))
			return f
		}, true, http.StatusForbidden},
		{"token of another request", func(s, id string) url.Values {
			other, _ := auth.NewToken()
			f := signOutForm(s, other)
			f.Set("request", id)
			return f
		}, true, http.StatusForbidden},
		{"no session cookie", signOutForm, false, http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			session := e.session(memberEmail)
			id := e.pending(loopbackCB)
			var cookies []*http.Cookie
			if tt.cookie {
				cookies = append(cookies, sessionC(session))
			}

			resp := e.do(post(signOutPath, tt.form(session, id), cookies...))
			assertPage(t, resp, tt.status, headCant)
			assertNoCookies(t, resp)
			if !e.hasSession(session) {
				t.Error("a refused sign-out ended the session")
			}
		})
	}
}

// A store fault while signing out shows the can't-complete page with 500
// and keeps the cookies.
func TestSignOutStoreFault(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	session := e.session(memberEmail)
	id := e.pending(loopbackCB)
	e.sessions.failDeletes(errStore)

	resp := e.do(post(signOutPath, signOutForm(session, id), sessionC(session)))
	assertPage(t, resp, http.StatusInternalServerError, headCant)
	assertNoCookies(t, resp)
	if !e.hasSession(session) {
		t.Error("the session is gone")
	}
	logs := e.logs.String()
	if !strings.Contains(logs, "store fault") {
		t.Errorf("logs lack the fault:\n%s", logs)
	}
	assertLogsClean(t, logs, session, id)
}

// errReader is a body whose reads fail with err.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// A form body over 16 KiB answers 413 and a stalled one 400, each with the
// error page (ADR 0011 §2).
func TestFormBodyLimits(t *testing.T) {
	t.Parallel()
	over := strings.Repeat("a", 17<<10)

	bodies := []struct {
		name   string
		body   func() io.Reader
		status int
	}{
		{"17 KiB declared", func() io.Reader { return strings.NewReader(over) }, http.StatusRequestEntityTooLarge},
		// A reader of unknown length, as a chunked body.
		{"17 KiB unknown length", func() io.Reader { return io.MultiReader(strings.NewReader(over)) }, http.StatusRequestEntityTooLarge},
		{"stalled", func() io.Reader { return errReader{fmt.Errorf("read: %w", os.ErrDeadlineExceeded)} }, http.StatusBadRequest},
		{"unreadable", func() io.Reader { return errReader{errors.New("broken chunk")} }, http.StatusBadRequest},
	}
	for _, path := range []string{consentPath, signOutPath} {
		for _, b := range bodies {
			t.Run(path+" "+b.name, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				session := e.session(memberEmail)
				id := e.pending(loopbackCB)
				req := newRequest(http.MethodPost, path, b.body(), sessionC(session))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

				resp := e.do(req)
				assertPage(t, resp, b.status, headCant)
				assertNoCookies(t, resp)
				if _, ok := e.svc.Request(id); !ok {
					t.Error("the request was consumed")
				}
				if !e.hasSession(session) {
					t.Error("the session is gone")
				}
			})
		}
	}
}

// The POST routes run behind the body policy they are given: on a real
// connection, a body that stops arriving fails at its read deadline and
// answers the 400 page (ADR 0011 §2, ADR 0009 §2).
func TestFormBodyDeadline(t *testing.T) {
	t.Parallel()
	const base = 100 * time.Millisecond
	e := newEnv(t, func(o *oauthhttp.Options) { o.BodyBase, o.BodyMinRate = base, 1<<20 })
	srv := httptest.NewUnstartedServer(e.router)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Start()
	t.Cleanup(srv.Close)

	for _, path := range []string{consentPath, signOutPath} {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		// Closed before the server, so a handler stuck on the body ends.
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		start := time.Now()
		head := "POST " + path + " HTTP/1.1\r\nHost: test\r\n" +
			"Content-Type: application/x-www-form-urlencoded\r\nContent-Length: 8192\r\n\r\nrequest="
		if _, err := io.WriteString(c, head); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("%s: read response: %v", path, err)
		}
		elapsed := time.Since(start)
		assertPage(t, resp, http.StatusBadRequest, headCant)
		if elapsed < base/2 || elapsed > 3*time.Second {
			t.Errorf("%s: answered after %v, want about %v", path, elapsed, base)
		}
	}
}

// With BodyBase and BodyMinRate left 0, Register still runs the POST
// routes behind the 16 KiB policy of ADR 0011 §2.
func TestRegisterDefaultBodyLimits(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *oauthhttp.Options) { o.BodyBase, o.BodyMinRate = 0, 0 })
	session := e.session(memberEmail)
	id := e.pending(loopbackCB)

	for _, path := range []string{consentPath, signOutPath} {
		req := newRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("a", 17<<10)), sessionC(session))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		assertPage(t, e.do(req), http.StatusRequestEntityTooLarge, headCant)
	}
	if _, ok := e.svc.Request(id); !ok {
		t.Error("the request was consumed")
	}
}
