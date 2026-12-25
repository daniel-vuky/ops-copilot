package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
)

// The redirect URIs the test client registers.
const (
	authRedirect     = "https://a.example.test/cb?x=1&a=2"
	authLoopback     = "http://127.0.0.1:1234/callback"
	authOtherClients = "https://b.example.test/cb"
)

// testChallenge is the S256 challenge of a verifier: 43 base64url
// characters.
var testChallenge = func() string {
	sum := sha256.Sum256([]byte("a verifier of these tests"))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}()

// registerPublic registers a public client with uris and returns its
// client_id.
func registerPublic(t *testing.T, e *env, name string, uris ...string) string {
	t.Helper()
	resp, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{
		RedirectURIs:            uris,
		ClientName:              strp(name),
		TokenEndpointAuthMethod: strp("none"),
	})
	if rerr != nil {
		t.Fatalf("Register: %+v", rerr)
	}
	return resp.ClientID
}

// completeClient marks clientID as a client that has completed an
// authorization, as its first code exchange does (ADR 0011 §11).
func completeClient(t *testing.T, e *env, clientID string) {
	t.Helper()
	row := e.client(t, clientID).RowID
	e.write(t, func(ctx context.Context) error {
		return e.store.MarkCompleted(ctx, row, e.clock.Now())
	})
}

// goodQuery returns the parameters of a valid authorization request of
// clientID.
func goodQuery(clientID string) url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {authRedirect},
		"state":                 {"st/at e&=1"},
		"code_challenge":        {testChallenge},
		"code_challenge_method": {"S256"},
		"resource":              {testPublicURL + "/mcp"},
		"scope":                 {"docs:read"},
	}
}

// queryOfLen returns q encoded and padded with an ignored parameter to
// exactly n bytes.
func queryOfLen(t *testing.T, q url.Values, n int) string {
	t.Helper()
	s := q.Encode() + "&pad="
	if len(s) > n {
		t.Fatalf("query is already %d bytes, want %d", len(s), n)
	}
	return s + strings.Repeat("p", n-len(s))
}

// want is the expected outcome of an authorization request: a page, an
// error redirect, or a pending request.
type want struct {
	page    oauth.PageKind
	err     string
	pending bool
}

// TestAuthorizeOrder checks the outcome of each request for a client that
// has completed an authorization, whose want.err is a redirect, and for one
// that never has, which gets the page "This request can't be completed" in
// its place (ADR 0011 §5, ADR 0034 §1).
func TestAuthorizeOrder(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect, authLoopback)
	completeClient(t, e, id)
	unproven := registerPublic(t, e, "New app", authRedirect, authLoopback)
	registerPublic(t, e, "Other app", authOtherClients)

	set := func(k, v string) func(url.Values) { return func(q url.Values) { q.Set(k, v) } }
	del := func(k string) func(url.Values) { return func(q url.Values) { q.Del(k) } }
	add := func(k, v string) func(url.Values) { return func(q url.Values) { q.Add(k, v) } }

	tests := []struct {
		name string
		mods []func(url.Values)
		// raw, when set, is the query as sent instead of the modified one.
		raw  func(q url.Values) string
		want want
	}{
		{name: "valid", want: want{pending: true}},
		{name: "query of 8 KiB", raw: func(q url.Values) string { return queryOfLen(t, q, 8<<10) },
			want: want{pending: true}},
		{name: "state of 512 bytes", mods: []func(url.Values){set("state", strings.Repeat("s", 512))},
			want: want{pending: true}},
		{name: "no state", mods: []func(url.Values){del("state")}, want: want{pending: true}},
		{name: "empty state", mods: []func(url.Values){set("state", "")}, want: want{pending: true}},
		{name: "empty state not echoed", mods: []func(url.Values){set("state", ""), set("scope", "admin")},
			want: want{err: "invalid_scope"}},

		// 1. Size.
		{name: "query over 8 KiB", raw: func(q url.Values) string { return queryOfLen(t, q, 8<<10+1) },
			want: want{page: oauth.PageCannotComplete}},
		{name: "state over 512 bytes", mods: []func(url.Values){set("state", strings.Repeat("s", 513))},
			want: want{page: oauth.PageCannotComplete}},
		{name: "repeated state", mods: []func(url.Values){add("state", "two")},
			want: want{page: oauth.PageCannotComplete}},
		{name: "unparsable query", raw: func(q url.Values) string { return q.Encode() + "&x=%zz" },
			want: want{page: oauth.PageCannotComplete}},
		{name: "long state before unknown client",
			mods: []func(url.Values){set("state", strings.Repeat("s", 513)), set("client_id", "nope")},
			want: want{page: oauth.PageCannotComplete}},

		// 2. Client.
		{name: "no client_id", mods: []func(url.Values){del("client_id")}, want: want{page: oauth.PageUnknownApp}},
		{name: "empty client_id", mods: []func(url.Values){set("client_id", "")}, want: want{page: oauth.PageUnknownApp}},
		{name: "unknown client_id", mods: []func(url.Values){set("client_id", strings.Repeat("A", 43))},
			want: want{page: oauth.PageUnknownApp}},
		{name: "malformed client_id", mods: []func(url.Values){set("client_id", "x")},
			want: want{page: oauth.PageUnknownApp}},
		{name: "repeated client_id", mods: []func(url.Values){add("client_id", id)},
			want: want{page: oauth.PageCannotComplete}},
		{name: "unknown client before bad redirect",
			mods: []func(url.Values){set("client_id", "nope"), set("redirect_uri", "https://evil.example.test/")},
			want: want{page: oauth.PageUnknownApp}},

		// 3. Redirect URI.
		{name: "no redirect_uri", mods: []func(url.Values){del("redirect_uri")},
			want: want{page: oauth.PageCannotComplete}},
		{name: "unregistered redirect_uri", mods: []func(url.Values){set("redirect_uri", "https://evil.example.test/cb")},
			want: want{page: oauth.PageCannotComplete}},
		{name: "another client's redirect_uri", mods: []func(url.Values){set("redirect_uri", authOtherClients)},
			want: want{page: oauth.PageCannotComplete}},
		{name: "registered query dropped", mods: []func(url.Values){set("redirect_uri", "https://a.example.test/cb")},
			want: want{page: oauth.PageCannotComplete}},
		{name: "redirect_uri over 2048 bytes",
			mods: []func(url.Values){set("redirect_uri", authRedirect+"&"+strings.Repeat("y", 2048-len(authRedirect)))},
			want: want{page: oauth.PageCannotComplete}},
		{name: "repeated redirect_uri", mods: []func(url.Values){add("redirect_uri", authRedirect)},
			want: want{page: oauth.PageCannotComplete}},
		{name: "loopback other port", mods: []func(url.Values){set("redirect_uri", "http://127.0.0.1:9999/callback")},
			want: want{pending: true}},
		{name: "bad redirect before bad response_type",
			mods: []func(url.Values){set("redirect_uri", "https://evil.example.test/cb"), set("response_type", "token")},
			want: want{page: oauth.PageCannotComplete}},
		{name: "bad redirect before bad challenge",
			mods: []func(url.Values){set("redirect_uri", "https://evil.example.test/cb"), del("code_challenge")},
			want: want{page: oauth.PageCannotComplete}},

		// 4a. Response type.
		{name: "response_type token", mods: []func(url.Values){set("response_type", "token")},
			want: want{err: "unsupported_response_type"}},
		{name: "no response_type", mods: []func(url.Values){del("response_type")},
			want: want{err: "unsupported_response_type"}},
		{name: "response_type code id_token", mods: []func(url.Values){set("response_type", "code id_token")},
			want: want{err: "unsupported_response_type"}},
		{name: "repeated response_type", mods: []func(url.Values){add("response_type", "code")},
			want: want{err: "unsupported_response_type"}},
		{name: "bad response_type before bad challenge",
			mods: []func(url.Values){set("response_type", "token"), del("code_challenge")},
			want: want{err: "unsupported_response_type"}},

		// 4b. Invalid request.
		{name: "challenge 42 chars", mods: []func(url.Values){set("code_challenge", testChallenge[:42])},
			want: want{err: "invalid_request"}},
		{name: "challenge 44 chars", mods: []func(url.Values){set("code_challenge", testChallenge+"A")},
			want: want{err: "invalid_request"}},
		{name: "challenge not base64url", mods: []func(url.Values){set("code_challenge", testChallenge[:42]+"+")},
			want: want{err: "invalid_request"}},
		{name: "challenge padded", mods: []func(url.Values){set("code_challenge", testChallenge[:42]+"=")},
			want: want{err: "invalid_request"}},
		{name: "no challenge", mods: []func(url.Values){del("code_challenge")}, want: want{err: "invalid_request"}},
		{name: "repeated challenge", mods: []func(url.Values){add("code_challenge", testChallenge)},
			want: want{err: "invalid_request"}},
		{name: "method plain", mods: []func(url.Values){set("code_challenge_method", "plain")},
			want: want{err: "invalid_request"}},
		{name: "method lowercase", mods: []func(url.Values){set("code_challenge_method", "s256")},
			want: want{err: "invalid_request"}},
		{name: "no method", mods: []func(url.Values){del("code_challenge_method")},
			want: want{err: "invalid_request"}},
		{name: "repeated method", mods: []func(url.Values){add("code_challenge_method", "S256")},
			want: want{err: "invalid_request"}},
		{name: "wrong resource", mods: []func(url.Values){set("resource", testPublicURL)},
			want: want{err: "invalid_request"}},
		{name: "empty resource", mods: []func(url.Values){set("resource", "")}, want: want{err: "invalid_request"}},
		{name: "resource with slash", mods: []func(url.Values){set("resource", testPublicURL+"/mcp/")},
			want: want{err: "invalid_request"}},
		{name: "repeated resource", mods: []func(url.Values){add("resource", testPublicURL+"/mcp")},
			want: want{err: "invalid_request"}},
		{name: "bad challenge before bad scope",
			mods: []func(url.Values){set("code_challenge", "short"), set("scope", "admin")},
			want: want{err: "invalid_request"}},

		// 4c. Scope.
		{name: "other scope", mods: []func(url.Values){set("scope", "admin")}, want: want{err: "invalid_scope"}},
		{name: "extra scope", mods: []func(url.Values){set("scope", "docs:read admin")}, want: want{err: "invalid_scope"}},
		{name: "repeated scope", mods: []func(url.Values){add("scope", "docs:read")}, want: want{err: "invalid_scope"}},
		{name: "empty scope taken as absent", mods: []func(url.Values){set("scope", "")}, want: want{pending: true}},
	}
	for _, client := range []struct {
		name, id  string
		completed bool
	}{
		{"completed client", id, true},
		{"never completed client", unproven, false},
	} {
		t.Run(client.name, func(t *testing.T) {
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					q := goodQuery(client.id)
					for _, m := range tt.mods {
						m(q)
					}
					raw := q.Encode()
					if tt.raw != nil {
						raw = tt.raw(q)
					}
					w := tt.want
					if w.err != "" && !client.completed {
						w = want{page: oauth.PageCannotComplete}
					}
					checkOutcome(t, e.svc.Authorize(t.Context(), raw), w, q)
				})
			}
		})
	}
}

// checkOutcome checks got against w. An error redirect must go to the
// redirect_uri of q as sent, with error, iss, and state when q has one.
func checkOutcome(t *testing.T, got oauth.AuthorizeOutcome, w want, q url.Values) {
	t.Helper()
	switch {
	case w.page != "":
		p, ok := got.(oauth.ShowPage)
		if !ok || p.Page != w.page {
			t.Fatalf("Authorize = %#v, want page %q", got, w.page)
		}
	case w.err != "":
		r, ok := got.(oauth.RedirectTo)
		if !ok {
			t.Fatalf("Authorize = %#v, want a redirect with %q", got, w.err)
		}
		base := q.Get("redirect_uri")
		if !strings.HasPrefix(r.URL, base+"&") && !strings.HasPrefix(r.URL, base+"?") {
			t.Fatalf("redirect %q does not start with the redirect_uri sent %q", r.URL, base)
		}
		u, err := url.Parse(r.URL)
		if err != nil {
			t.Fatalf("redirect %q: %v", r.URL, err)
		}
		got := u.Query()
		if g := got.Get("error"); g != w.err {
			t.Errorf("error = %q, want %q", g, w.err)
		}
		if g := got.Get("iss"); g != testPublicURL {
			t.Errorf("iss = %q, want %q", g, testPublicURL)
		}
		if states, sent := q["state"]; sent && states[0] != "" {
			if g := got["state"]; len(g) != 1 || g[0] != states[0] {
				t.Errorf("state = %q, want %q", g, states[0])
			}
		} else if got.Has("state") {
			t.Errorf("state %q in the redirect, none sent", got["state"])
		}
		if got.Has("code") {
			t.Errorf("an error redirect carries a code")
		}
	case w.pending:
		p, ok := got.(oauth.Pending)
		if !ok {
			t.Fatalf("Authorize = %#v, want pending", got)
		}
		if !auth.ValidToken(p.RequestID) {
			t.Errorf("request id %q is not a 43-character token", p.RequestID)
		}
	}
}

func TestAuthorizeErrorRedirectKeepsQueryAndState(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	completeClient(t, e, id)
	q := goodQuery(id)
	q.Set("scope", "admin")
	r, ok := e.svc.Authorize(t.Context(), q.Encode()).(oauth.RedirectTo)
	if !ok {
		t.Fatalf("want a redirect")
	}
	want := authRedirect + "&" + url.Values{
		"error": {"invalid_scope"},
		"state": {"st/at e&=1"},
		"iss":   {testPublicURL},
	}.Encode()
	if r.URL != want {
		t.Errorf("redirect = %q, want %q", r.URL, want)
	}
}

// A client gets error redirects only once it has completed an
// authorization, for an https redirect URI and for a loopback one on any
// port; another client's completion does not count (ADR 0034 §1).
func TestAuthorizeErrorBeforeCompletion(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect, authLoopback)
	other := registerPublic(t, e, "New app", authRedirect, authLoopback)
	badScope := func(clientID, redirect string) url.Values {
		q := goodQuery(clientID)
		q.Set("redirect_uri", redirect)
		q.Set("scope", "admin")
		return q
	}
	check := func(clientID string, w want) {
		t.Helper()
		for _, redirect := range []string{authRedirect, "http://127.0.0.1:4321/callback"} {
			q := badScope(clientID, redirect)
			checkOutcome(t, e.svc.Authorize(t.Context(), q.Encode()), w, q)
		}
	}
	page, redirected := want{page: oauth.PageCannotComplete}, want{err: "invalid_scope"}

	check(id, page)
	check(other, page)
	if n := oauth.PendingLen(e.svc); n != 0 {
		t.Errorf("%d requests are pending after refused ones, want 0", n)
	}
	completeClient(t, e, id)
	check(id, redirected)
	check(other, page)
}

// Revoking a client's only connection does not take its error redirects
// away: completed_at stays (ADR 0034 §1). The client completes through a
// real code exchange here.
func TestAuthorizeErrorAfterRevocation(t *testing.T) {
	e := newEnv(t)
	id, tokens := connect(t, e)
	if terr := e.svc.Revoke(t.Context(), tokens.RefreshToken, public(id)); terr != nil {
		t.Fatalf("Revoke: %+v", terr)
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_connections WHERE revoked_at IS NULL"); n != 0 {
		t.Fatalf("%d live connections after the revocation, want 0", n)
	}
	q := goodQuery(id)
	q.Set("scope", "admin")
	checkOutcome(t, e.svc.Authorize(t.Context(), q.Encode()), want{err: "invalid_scope"}, q)
}

func TestAuthorizePending(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test <app>", authRedirect, authLoopback)
	rowID := e.client(t, id).RowID

	tests := []struct {
		name         string
		mods         func(url.Values)
		wantRedirect string
		wantState    string
	}{
		{"all sent", func(url.Values) {}, authRedirect, "st/at e&=1"},
		{"defaults", func(q url.Values) { q.Del("resource"); q.Del("scope"); q.Del("state") }, authRedirect, ""},
		{"loopback port as sent", func(q url.Values) { q.Set("redirect_uri", "http://127.0.0.1:4321/callback") },
			"http://127.0.0.1:4321/callback", "st/at e&=1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := goodQuery(id)
			tt.mods(q)
			p, ok := e.svc.Authorize(t.Context(), q.Encode()).(oauth.Pending)
			if !ok {
				t.Fatalf("want pending")
			}
			got, ok := e.svc.Request(p.RequestID)
			if !ok {
				t.Fatalf("Request(%q) not found", p.RequestID)
			}
			wantReq := oauth.Request{
				ID:          p.RequestID,
				ClientRowID: rowID,
				ClientName:  "Test <app>",
				RedirectURI: tt.wantRedirect,
				State:       tt.wantState,
				Challenge:   testChallenge,
				Resource:    testPublicURL + "/mcp",
				Scope:       "docs:read",
				CreatedAt:   testNow,
			}
			if got != wantReq {
				t.Errorf("Request = %+v\nwant      %+v", got, wantReq)
			}
		})
	}
}

// failingRepo is a Repository whose ClientByID fails.
type failingRepo struct{ oauth.Repository }

func (failingRepo) ClientByID(_ context.Context, _ string) (oauth.Client, bool, error) {
	return oauth.Client{}, false, errors.New("disk on fire")
}

func TestAuthorizeStoreError(t *testing.T) {
	e := newEnv(t)
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo: failingRepo{e.store}, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Logger: slog.New(slog.DiscardHandler),
	})
	got := svc.Authorize(t.Context(), goodQuery(strings.Repeat("A", 43)).Encode())
	if p, ok := got.(oauth.ShowPage); !ok || p.Page != oauth.PageCannotComplete {
		t.Errorf("Authorize = %#v, want page %q", got, oauth.PageCannotComplete)
	}
}

func TestRequestStoreBound(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	q := goodQuery(id).Encode()
	authorize := func() string {
		t.Helper()
		p, ok := e.svc.Authorize(t.Context(), q).(oauth.Pending)
		if !ok {
			t.Fatalf("want pending")
		}
		if len(p.RequestID) != 43 || !auth.ValidToken(p.RequestID) {
			t.Fatalf("request id %q is not a 43-character token", p.RequestID)
		}
		return p.RequestID
	}

	t.Run("cap drops the oldest", func(t *testing.T) {
		ids := make([]string, 1001)
		seen := make(map[string]bool, len(ids))
		for i := range ids {
			ids[i] = authorize()
			if seen[ids[i]] {
				t.Fatalf("request id repeated")
			}
			seen[ids[i]] = true
		}
		if _, ok := e.svc.Request(ids[0]); ok {
			t.Errorf("the first of 1,001 requests is still pending")
		}
		for _, rid := range ids[1:] {
			if _, ok := e.svc.Request(rid); !ok {
				t.Fatalf("a request after the first is gone")
			}
		}
		for _, rid := range ids[1:] {
			e.svc.TakeRequest(rid)
		}
	})

	t.Run("expiry after 10 minutes", func(t *testing.T) {
		rid := authorize()
		e.clock.Advance(10*time.Minute - time.Nanosecond)
		if _, ok := e.svc.Request(rid); !ok {
			t.Fatalf("request gone before 10 minutes")
		}
		e.clock.Advance(time.Nanosecond)
		if _, ok := e.svc.Request(rid); ok {
			t.Errorf("request pending after 10 minutes")
		}
		if _, ok := e.svc.TakeRequest(rid); ok {
			t.Errorf("TakeRequest of an expired request succeeded")
		}
	})

	t.Run("take expired", func(t *testing.T) {
		rid := authorize()
		e.clock.Advance(10 * time.Minute)
		if _, ok := e.svc.TakeRequest(rid); ok {
			t.Errorf("TakeRequest after 10 minutes succeeded")
		}
	})

	t.Run("take once", func(t *testing.T) {
		rid := authorize()
		r, ok := e.svc.TakeRequest(rid)
		if !ok || r.ID != rid {
			t.Fatalf("TakeRequest = %+v, %v", r, ok)
		}
		if _, ok := e.svc.TakeRequest(rid); ok {
			t.Errorf("second TakeRequest succeeded")
		}
		if _, ok := e.svc.Request(rid); ok {
			t.Errorf("Request after TakeRequest succeeded")
		}
	})

	t.Run("unknown ids", func(t *testing.T) {
		for _, rid := range []string{"", "x", strings.Repeat("A", 43)} {
			if _, ok := e.svc.Request(rid); ok {
				t.Errorf("Request(%q) found", rid)
			}
			if _, ok := e.svc.TakeRequest(rid); ok {
				t.Errorf("TakeRequest(%q) found", rid)
			}
		}
	})
}
