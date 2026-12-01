package oauth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
)

// testVerifier is a code_verifier of every unreserved character class
// (RFC 7636 §4.1), and verifierChallenge its S256 challenge.
const testVerifier = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~"

var verifierChallenge = s256(testVerifier)

func s256(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// registerConfidential registers a confidential client with method and
// authRedirect, and returns its client_id and secret.
func registerConfidential(t *testing.T, e *env, method string) (id, secret string) {
	t.Helper()
	resp, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{
		RedirectURIs:            []string{authRedirect, authLoopback},
		TokenEndpointAuthMethod: strp(method),
	})
	if rerr != nil {
		t.Fatalf("Register: %+v", rerr)
	}
	return resp.ClientID, resp.ClientSecret
}

// issueCode runs an authorization request of clientID, with the
// challenge of testVerifier and mods applied, and Ana's consent, and
// returns the code it redirects with.
func issueCode(t *testing.T, e *env, clientID string, mods ...func(url.Values)) string {
	t.Helper()
	return issueCodeFor(t, e.svc, clientID, ana, mods...)
}

// issueCodeFor is issueCode on svc with p's consent.
func issueCodeFor(t *testing.T, svc *oauth.Service, clientID string, p auth.Principal, mods ...func(url.Values)) string {
	t.Helper()
	mods = append([]func(url.Values){func(q url.Values) { q.Set("code_challenge", verifierChallenge) }}, mods...)
	reqID := pendingRequest(t, svc, clientID, mods...)
	r, ok := svc.Decide(t.Context(), reqID, p, true).(oauth.RedirectTo)
	if !ok {
		t.Fatalf("Decide: want a redirect")
	}
	u, err := url.Parse(r.URL)
	if err != nil {
		t.Fatalf("redirect %q: %v", r.URL, err)
	}
	code := u.Query().Get("code")
	if !auth.ValidToken(code) {
		t.Fatalf("redirect has no code")
	}
	return code
}

// exchangeForm is the body of a valid exchange of code.
func exchangeForm(code string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {authRedirect},
		"code_verifier": {testVerifier},
		"resource":      {testPublicURL + "/mcp"},
	}
}

// public is the credentials of a public client: its client_id only.
func public(id string) oauth.ClientCredentials {
	return oauth.ClientCredentials{ID: id}
}

// wantTokenError checks that terr is the error code with status.
func wantTokenError(t *testing.T, terr *oauth.TokenError, status int, code string) {
	t.Helper()
	if terr == nil {
		t.Fatalf("Token succeeded, want %d %s", status, code)
	}
	if terr.Status != status || terr.Code != code {
		t.Errorf("Token error = %d %s (%q), want %d %s", terr.Status, terr.Code, terr.Description, status, code)
	}
	if terr.Description == "" {
		t.Errorf("Token error %s has no description", terr.Code)
	}
}

// codeUsed reports whether the code is marked used.
func codeUsed(t *testing.T, e *env, code string) bool {
	t.Helper()
	c, ok, err := e.store.CodeByHash(t.Context(), auth.HashToken(code))
	if err != nil || !ok {
		t.Fatalf("CodeByHash = %v, %v", ok, err)
	}
	return c.UsedAt != nil
}

func TestTokenClientAuth(t *testing.T) {
	type creds func(id, secret string) oauth.ClientCredentials
	basic := func(id, secret string) oauth.ClientCredentials {
		return oauth.ClientCredentials{ID: id, Secret: secret, ViaBasic: true}
	}
	post := func(id, secret string) oauth.ClientCredentials {
		return oauth.ClientCredentials{ID: id, Secret: secret, ViaPost: true}
	}
	tests := []struct {
		name      string
		method    string // registered; "none" is public
		creds     creds
		status    int    // 0: success
		code      string // the error
		challenge bool
	}{
		{name: "public, client_id only", method: "none",
			creds: func(id, _ string) oauth.ClientCredentials { return public(id) }},
		{name: "public sends a secret in the body", method: "none",
			creds:  func(id, _ string) oauth.ClientCredentials { return post(id, "x") },
			status: 401, code: "invalid_client"},
		// An empty client_secret is absent (RFC 6749 §3.1), even when the
		// adapter set ViaPost.
		{name: "public sends an empty client_secret", method: "none",
			creds: func(id, _ string) oauth.ClientCredentials { return post(id, "") }},
		{name: "confidential sends an empty client_secret", method: "client_secret_post",
			creds:  func(id, _ string) oauth.ClientCredentials { return post(id, "") },
			status: 401, code: "invalid_client"},
		// The adapter leaves ViaPost false for an empty body secret, so
		// Basic with one is Basic only.
		{name: "Basic with an empty body client_secret", method: "client_secret_basic",
			creds: func(id, s string) oauth.ClientCredentials { return basic(id, s) }},
		{name: "public uses Basic", method: "none",
			creds:  func(id, _ string) oauth.ClientCredentials { return basic(id, "") },
			status: 401, code: "invalid_client", challenge: true},
		{name: "basic client via Basic", method: "client_secret_basic", creds: basic},
		{name: "basic client via post", method: "client_secret_basic", creds: post},
		{name: "post client via post", method: "client_secret_post", creds: post},
		{name: "post client via Basic", method: "client_secret_post", creds: basic},
		{name: "wrong secret via Basic", method: "client_secret_basic",
			creds:  func(id, s string) oauth.ClientCredentials { return basic(id, s+"x") },
			status: 401, code: "invalid_client", challenge: true},
		{name: "wrong secret via post", method: "client_secret_post",
			creds:  func(id, _ string) oauth.ClientCredentials { return post(id, fixtureID("wrong secret")) },
			status: 401, code: "invalid_client"},
		{name: "empty secret via Basic", method: "client_secret_basic",
			creds:  func(id, _ string) oauth.ClientCredentials { return basic(id, "") },
			status: 401, code: "invalid_client", challenge: true},
		{name: "confidential sends no secret", method: "client_secret_basic",
			creds:  func(id, _ string) oauth.ClientCredentials { return public(id) },
			status: 401, code: "invalid_client"},
		{name: "secret via Basic and post at once", method: "client_secret_basic",
			creds: func(id, s string) oauth.ClientCredentials {
				return oauth.ClientCredentials{ID: id, Secret: s, ViaBasic: true, ViaPost: true}
			},
			status: 400, code: "invalid_request"},
		{name: "unknown client", method: "none",
			creds:  func(string, string) oauth.ClientCredentials { return public(fixtureID("nobody")) },
			status: 401, code: "invalid_client"},
		{name: "unknown client via Basic", method: "client_secret_basic",
			creds:  func(_, s string) oauth.ClientCredentials { return basic(fixtureID("nobody"), s) },
			status: 401, code: "invalid_client", challenge: true},
		{name: "malformed client_id", method: "none",
			creds:  func(id, _ string) oauth.ClientCredentials { return public(id + "x") },
			status: 401, code: "invalid_client"},
		{name: "no client_id", method: "none",
			creds:  func(string, string) oauth.ClientCredentials { return public("") },
			status: 401, code: "invalid_client"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			var id, secret string
			if tt.method == "none" {
				id = registerPublic(t, e, "Test app", authRedirect)
			} else {
				id, secret = registerConfidential(t, e, tt.method)
			}
			code := issueCode(t, e, id)

			resp, terr := e.svc.Token(t.Context(), exchangeForm(code), tt.creds(id, secret))
			if tt.status == 0 {
				if terr != nil {
					t.Fatalf("Token = %+v, want success", terr)
				}
				if !auth.ValidToken(resp.AccessToken) {
					t.Errorf("access token %q is not a token", resp.AccessToken)
				}
				return
			}
			wantTokenError(t, terr, tt.status, tt.code)
			if terr.BasicChallenge != tt.challenge {
				t.Errorf("BasicChallenge = %v, want %v", terr.BasicChallenge, tt.challenge)
			}
			if codeUsed(t, e, code) {
				t.Errorf("a refused client used the code")
			}
		})
	}
}

func TestTokenGrantType(t *testing.T) {
	tests := []struct {
		name   string
		form   url.Values
		status int
		code   string
	}{
		{name: "missing", form: url.Values{}, status: 400, code: "invalid_request"},
		{name: "empty", form: url.Values{"grant_type": {""}}, status: 400, code: "invalid_request"},
		{name: "sent twice", form: url.Values{"grant_type": {"authorization_code", "authorization_code"}},
			status: 400, code: "invalid_request"},
		{name: "password", form: url.Values{"grant_type": {"password"}}, status: 400, code: "unsupported_grant_type"},
		{name: "client_credentials", form: url.Values{"grant_type": {"client_credentials"}},
			status: 400, code: "unsupported_grant_type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id := registerPublic(t, e, "Test app", authRedirect)
			_, terr := e.svc.Token(t.Context(), tt.form, public(id))
			wantTokenError(t, terr, tt.status, tt.code)
		})
	}
}

func TestCodeExchange(t *testing.T) {
	tests := []struct {
		name     string
		mods     []func(url.Values) // of the authorization request
		form     func(url.Values)   // of the exchange
		redirect string
	}{
		{name: "all parameters", redirect: authRedirect},
		{name: "no resource", form: func(f url.Values) { f.Del("resource") }, redirect: authRedirect},
		{name: "empty resource is no resource", form: func(f url.Values) { f.Set("resource", "") },
			redirect: authRedirect},
		{name: "loopback redirect with the port sent",
			mods:     []func(url.Values){func(q url.Values) { q.Set("redirect_uri", "http://127.0.0.1:4321/callback") }},
			form:     func(f url.Values) { f.Set("redirect_uri", "http://127.0.0.1:4321/callback") },
			redirect: "http://127.0.0.1:4321/callback"},
		{name: "shortest verifier", redirect: authRedirect,
			mods: []func(url.Values){func(q url.Values) { q.Set("code_challenge", s256(strings.Repeat("a", 43))) }},
			form: func(f url.Values) { f.Set("code_verifier", strings.Repeat("a", 43)) }},
		{name: "longest verifier", redirect: authRedirect,
			mods: []func(url.Values){func(q url.Values) { q.Set("code_challenge", s256(strings.Repeat("~", 128))) }},
			form: func(f url.Values) { f.Set("code_verifier", strings.Repeat("~", 128)) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id := registerPublic(t, e, "Test app", authRedirect, authLoopback)
			client := e.client(t, id)
			code := issueCode(t, e, id, tt.mods...)
			codeCreated := testNow

			// The exchange happens later, on a clock with a fraction of a
			// second.
			e.clock.Advance(3*time.Minute + 250*time.Millisecond)
			now := e.clock.Now()
			form := exchangeForm(code)
			if tt.form != nil {
				tt.form(form)
			}
			resp, terr := e.svc.Token(t.Context(), form, public(id))
			if terr != nil {
				t.Fatalf("Token = %+v, want success", terr)
			}

			if !auth.ValidToken(resp.AccessToken) || !auth.ValidToken(resp.RefreshToken) ||
				resp.AccessToken == resp.RefreshToken || resp.AccessToken == code || resp.RefreshToken == code {
				t.Errorf("tokens %q, %q are not two new 43-character tokens", resp.AccessToken, resp.RefreshToken)
			}
			if resp.TokenType != "Bearer" || resp.ExpiresIn != 3600 || resp.Scope != "docs:read" {
				t.Errorf("response = %q %d %q, want Bearer 3600 docs:read", resp.TokenType, resp.ExpiresIn, resp.Scope)
			}

			conn, ok, err := e.store.ConnectionByCode(t.Context(), auth.HashToken(code))
			if err != nil || !ok {
				t.Fatalf("ConnectionByCode = %v, %v", ok, err)
			}
			connExpiry := codeCreated.Add(30 * 24 * time.Hour)
			if conn.ClientRowID != client.RowID || conn.RedirectURI != tt.redirect ||
				conn.Email != "ana@example.test" || conn.HostedDomain != "" ||
				conn.Resource != testPublicURL+"/mcp" || conn.Scope != "docs:read" ||
				!conn.CreatedAt.Equal(codeCreated) || !conn.ExpiresAt.Equal(connExpiry) ||
				conn.RevokedAt != nil || conn.LastUsedAt != nil {
				t.Errorf("connection = %+v", conn)
			}

			access, ok, err := e.store.TokenByHash(t.Context(), auth.HashToken(resp.AccessToken))
			if err != nil || !ok {
				t.Fatalf("access TokenByHash = %v, %v", ok, err)
			}
			if access.Kind != oauth.KindAccess || access.ConnectionID != conn.ID ||
				!access.CreatedAt.Equal(now.Truncate(time.Millisecond)) ||
				!access.ExpiresAt.Equal(now.Add(time.Hour).Truncate(time.Millisecond)) || access.RotatedAt != nil {
				t.Errorf("access token = %+v", access)
			}
			refresh, ok, err := e.store.TokenByHash(t.Context(), auth.HashToken(resp.RefreshToken))
			if err != nil || !ok {
				t.Fatalf("refresh TokenByHash = %v, %v", ok, err)
			}
			if refresh.Kind != oauth.KindRefresh || refresh.ConnectionID != conn.ID ||
				!refresh.CreatedAt.Equal(now.Truncate(time.Millisecond)) ||
				!refresh.ExpiresAt.Equal(connExpiry) || refresh.RotatedAt != nil {
				t.Errorf("refresh token = %+v", refresh)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_tokens"); n != 2 {
				t.Errorf("tokens = %d, want 2", n)
			}
			if !codeUsed(t, e, code) {
				t.Errorf("code not marked used")
			}
			if c := e.client(t, id); c.CompletedAt == nil || !c.CompletedAt.Equal(now.Truncate(time.Millisecond)) {
				t.Errorf("client CompletedAt = %v, want %v", c.CompletedAt, now)
			}
		})
	}
}

// withAllowlist returns a Service on e's store and clock with al.
func withAllowlist(e *env, al auth.Allowlist) *oauth.Service {
	return oauth.NewService(oauth.ServiceDeps{
		Repo: e.store, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: al, Logger: slog.New(slog.DiscardHandler),
	})
}

// TestCodeExchangeHostedDomain: a person admitted only through
// ALLOWED_DOMAINS and the hd claim gets a connection that keeps the hd,
// and loses the code once the domain is no longer admitted (ADR 0007 §1).
func TestCodeExchangeHostedDomain(t *testing.T) {
	bo := auth.Principal{Email: "bo@corp.example.test", HostedDomain: "corp.example.test", Role: auth.RoleMember}
	byDomain := auth.NewAllowlist(nil, []string{"corp.example.test"}, nil)
	tests := []struct {
		name  string
		later auth.Allowlist // at the exchange
		ok    bool
	}{
		{name: "domain admitted", later: byDomain, ok: true},
		{name: "domain removed", later: auth.NewAllowlist([]string{"ana@example.test"}, []string{"other.example.test"}, nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id := registerPublic(t, e, "Test app", authRedirect)
			code := issueCodeFor(t, withAllowlist(e, byDomain), id, bo)

			_, terr := withAllowlist(e, tt.later).Token(t.Context(), exchangeForm(code), public(id))
			if !tt.ok {
				wantTokenError(t, terr, 400, "invalid_grant")
				if !codeUsed(t, e, code) {
					t.Errorf("a failed check left the code unused")
				}
				if n := e.count(t, "SELECT count(*) FROM oauth_connections"); n != 0 {
					t.Errorf("connections = %d, want 0", n)
				}
				return
			}
			if terr != nil {
				t.Fatalf("Token = %+v, want success", terr)
			}
			conn, found, err := e.store.ConnectionByCode(t.Context(), auth.HashToken(code))
			if err != nil || !found {
				t.Fatalf("ConnectionByCode = %v, %v", found, err)
			}
			if conn.Email != "bo@corp.example.test" || conn.HostedDomain != "corp.example.test" {
				t.Errorf("connection person = %q, %q; want bo@corp.example.test, corp.example.test",
					conn.Email, conn.HostedDomain)
			}
		})
	}
}

// TestCodeExchangeKeepsCompletedAt: a second authorization of a client
// leaves its completed_at as the first exchange set it.
func TestCodeExchangeKeepsCompletedAt(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	for range 2 {
		if _, terr := e.svc.Token(t.Context(), exchangeForm(issueCode(t, e, id)), public(id)); terr != nil {
			t.Fatalf("Token = %+v", terr)
		}
		e.clock.Advance(time.Hour)
	}
	if c := e.client(t, id); c.CompletedAt == nil || !c.CompletedAt.Equal(testNow) {
		t.Errorf("CompletedAt = %v, want %v", c.CompletedAt, testNow)
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_connections"); n != 2 {
		t.Errorf("connections = %d, want 2", n)
	}
}

// TestCodeExchangeFailedCheckBurnsCode: each failed check answers
// invalid_grant, creates nothing and still marks the code used, so the
// right exchange afterwards is refused too (ADR 0011 §11).
func TestCodeExchangeFailedCheckBurnsCode(t *testing.T) {
	tests := []struct {
		name    string
		form    func(url.Values)
		advance time.Duration
		refuse  bool // the person is no longer allowlisted
	}{
		{name: "code expired", advance: 10 * time.Minute},
		{name: "redirect_uri missing", form: func(f url.Values) { f.Del("redirect_uri") }},
		{name: "redirect_uri empty", form: func(f url.Values) { f.Set("redirect_uri", "") }},
		{name: "redirect_uri differs", form: func(f url.Values) { f.Set("redirect_uri", authLoopback) }},
		{name: "redirect_uri differs in case", form: func(f url.Values) {
			f.Set("redirect_uri", strings.Replace(authRedirect, "a.example", "A.example", 1))
		}},
		{name: "code_verifier missing", form: func(f url.Values) { f.Del("code_verifier") }},
		{name: "code_verifier wrong", form: func(f url.Values) { f.Set("code_verifier", strings.Repeat("b", 64)) }},
		{name: "code_verifier is the challenge", form: func(f url.Values) { f.Set("code_verifier", verifierChallenge) }},
		{name: "code_verifier of 42 characters", form: func(f url.Values) { f.Set("code_verifier", testVerifier[:42]) }},
		{name: "code_verifier of 129 characters", form: func(f url.Values) {
			f.Set("code_verifier", testVerifier+testVerifier[:63])
		}},
		{name: "code_verifier with a reserved character", form: func(f url.Values) {
			f.Set("code_verifier", testVerifier[:50]+"+")
		}},
		{name: "resource differs", form: func(f url.Values) { f.Set("resource", testPublicURL+"/other") }},
		{name: "person removed from the allowlist", refuse: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id := registerPublic(t, e, "Test app", authRedirect, authLoopback)
			code := issueCode(t, e, id)
			e.clock.Advance(tt.advance)

			svc := e.svc
			if tt.refuse {
				svc = oauth.NewService(oauth.ServiceDeps{
					Repo: e.store, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
					Allowlist: auth.NewAllowlist([]string{"bob@example.test"}, nil, nil),
					Logger:    slog.New(slog.DiscardHandler),
				})
			}
			form := exchangeForm(code)
			if tt.form != nil {
				tt.form(form)
			}
			_, terr := svc.Token(t.Context(), form, public(id))
			wantTokenError(t, terr, 400, "invalid_grant")
			if !codeUsed(t, e, code) {
				t.Errorf("a failed check left the code unused")
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_connections"); n != 0 {
				t.Errorf("connections = %d, want 0", n)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_tokens"); n != 0 {
				t.Errorf("tokens = %d, want 0", n)
			}
			if e.client(t, id).CompletedAt != nil {
				t.Errorf("a failed exchange completed the client")
			}

			_, terr = e.svc.Token(t.Context(), exchangeForm(code), public(id))
			wantTokenError(t, terr, 400, "invalid_grant")
			if n := e.count(t, "SELECT count(*) FROM oauth_connections"); n != 0 {
				t.Errorf("connections after a retry = %d, want 0", n)
			}
		})
	}
}

// TestCodeExchangeJustBeforeExpiry: a code is good until its expiry.
func TestCodeExchangeJustBeforeExpiry(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	code := issueCode(t, e, id)
	e.clock.Advance(10*time.Minute - time.Millisecond)
	if _, terr := e.svc.Token(t.Context(), exchangeForm(code), public(id)); terr != nil {
		t.Fatalf("Token = %+v, want success", terr)
	}
}

// TestCodeExchangeUnknownCode: an unknown code, a malformed one and
// another client's code answer invalid_grant and change nothing, so the
// code still works for its own client.
func TestCodeExchangeUnknownCode(t *testing.T) {
	tests := []struct {
		name  string
		code  func(code string) string
		other bool // exchanged by another client
	}{
		{name: "unknown", code: func(string) string { return fixtureID("unknown code") }},
		{name: "malformed", code: func(c string) string { return c + "A" }},
		{name: "another client's", code: func(c string) string { return c }, other: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id := registerPublic(t, e, "Test app", authRedirect)
			otherID := registerPublic(t, e, "Other app", authRedirect)
			code := issueCode(t, e, id)

			creds := public(id)
			if tt.other {
				creds = public(otherID)
			}
			_, terr := e.svc.Token(t.Context(), exchangeForm(tt.code(code)), creds)
			wantTokenError(t, terr, 400, "invalid_grant")
			if codeUsed(t, e, code) {
				t.Errorf("the code was marked used")
			}
			if e.client(t, otherID).CompletedAt != nil {
				t.Errorf("the other client was completed")
			}
			if _, terr := e.svc.Token(t.Context(), exchangeForm(code), public(id)); terr != nil {
				t.Errorf("own exchange afterwards = %+v, want success", terr)
			}
		})
	}
}

// TestCodeExchangeMalformedRequest: a missing code, or a parameter sent
// twice, answers invalid_request before the code is tried.
func TestCodeExchangeMalformedRequest(t *testing.T) {
	tests := []struct {
		name string
		form func(f url.Values, code string)
	}{
		{name: "no code", form: func(f url.Values, _ string) { f.Del("code") }},
		{name: "empty code", form: func(f url.Values, _ string) { f.Set("code", "") }},
		{name: "code twice", form: func(f url.Values, c string) { f["code"] = []string{c, c} }},
		{name: "redirect_uri twice", form: func(f url.Values, _ string) {
			f["redirect_uri"] = []string{authRedirect, authRedirect}
		}},
		{name: "code_verifier twice", form: func(f url.Values, _ string) {
			f["code_verifier"] = []string{testVerifier, testVerifier}
		}},
		{name: "resource twice", form: func(f url.Values, _ string) {
			f["resource"] = []string{testPublicURL + "/mcp", testPublicURL + "/mcp"}
		}},
		{name: "client_id twice", form: func(f url.Values, _ string) { f["client_id"] = []string{"a", "b"} }},
		{name: "client_secret twice", form: func(f url.Values, _ string) { f["client_secret"] = []string{"a", "b"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id := registerPublic(t, e, "Test app", authRedirect)
			code := issueCode(t, e, id)
			form := exchangeForm(code)
			tt.form(form, code)
			_, terr := e.svc.Token(t.Context(), form, public(id))
			wantTokenError(t, terr, 400, "invalid_request")
			if codeUsed(t, e, code) {
				t.Errorf("a malformed request used the code")
			}
		})
	}
}

// TestCodeExchangeReuseRevokes: a second exchange of a code revokes the
// connection the first one made, deleting its tokens (ADR 0002 §10, ADR
// 0011 §3 and §11).
func TestCodeExchangeReuseRevokes(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	code := issueCode(t, e, id)
	if _, terr := e.svc.Token(t.Context(), exchangeForm(code), public(id)); terr != nil {
		t.Fatalf("first Token = %+v", terr)
	}
	// A second, unrelated connection is left alone.
	other := issueCode(t, e, id)
	if _, terr := e.svc.Token(t.Context(), exchangeForm(other), public(id)); terr != nil {
		t.Fatalf("other Token = %+v", terr)
	}

	e.clock.Advance(time.Minute)
	_, terr := e.svc.Token(t.Context(), exchangeForm(code), public(id))
	wantTokenError(t, terr, 400, "invalid_grant")

	conn, ok, err := e.store.ConnectionByCode(t.Context(), auth.HashToken(code))
	if err != nil || !ok {
		t.Fatalf("ConnectionByCode = %v, %v", ok, err)
	}
	if conn.RevokedAt == nil || !conn.RevokedAt.Equal(testNow.Add(time.Minute)) {
		t.Errorf("RevokedAt = %v, want %v", conn.RevokedAt, testNow.Add(time.Minute))
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_tokens WHERE connection_id = ?", conn.ID); n != 0 {
		t.Errorf("tokens of the revoked connection = %d, want 0", n)
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_tokens"); n != 2 {
		t.Errorf("tokens = %d, want the other connection's 2", n)
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_connections WHERE revoked_at IS NULL"); n != 1 {
		t.Errorf("live connections = %d, want 1", n)
	}

	// A third presentation keeps the first revocation time.
	e.clock.Advance(time.Minute)
	_, terr = e.svc.Token(t.Context(), exchangeForm(code), public(id))
	wantTokenError(t, terr, 400, "invalid_grant")
	conn, _, _ = e.store.ConnectionByCode(t.Context(), auth.HashToken(code))
	if conn.RevokedAt == nil || !conn.RevokedAt.Equal(testNow.Add(time.Minute)) {
		t.Errorf("RevokedAt after a third try = %v", conn.RevokedAt)
	}
}

// TestCodeExchangeRace: two exchanges of one code at once give one
// success and one invalid_grant, never a server error, and the reuse
// revokes the connection the success made.
func TestCodeExchangeRace(t *testing.T) {
	for range 5 {
		e := newEnv(t)
		id := registerPublic(t, e, "Test app", authRedirect)
		code := issueCode(t, e, id)

		var wg sync.WaitGroup
		errs := make([]*oauth.TokenError, 2)
		for i := range errs {
			wg.Go(func() { _, errs[i] = e.svc.Token(t.Context(), exchangeForm(code), public(id)) })
		}
		wg.Wait()

		ok, grant := 0, 0
		for _, terr := range errs {
			switch {
			case terr == nil:
				ok++
			case terr.Status == 400 && terr.Code == "invalid_grant":
				grant++
			default:
				t.Errorf("Token error = %+v", terr)
			}
		}
		if ok != 1 || grant != 1 {
			t.Fatalf("successes %d, invalid_grant %d; want 1 and 1", ok, grant)
		}
		conn, found, err := e.store.ConnectionByCode(t.Context(), auth.HashToken(code))
		if err != nil || !found {
			t.Fatalf("ConnectionByCode = %v, %v", found, err)
		}
		if conn.RevokedAt == nil {
			t.Errorf("the reuse did not revoke the connection")
		}
		if n := e.count(t, "SELECT count(*) FROM oauth_tokens"); n != 0 {
			t.Errorf("tokens = %d, want 0", n)
		}
	}
}

// failingRepo methods for the store-error cases.
type (
	useCodeFailingRepo    struct{ oauth.Repository }
	insertTokenFailingRep struct{ oauth.Repository }
	clientByIDFailingRepo struct{ oauth.Repository }
)

func (useCodeFailingRepo) UseCode(context.Context, []byte, time.Time) (bool, error) {
	return false, errors.New("disk on fire")
}

func (insertTokenFailingRep) InsertToken(context.Context, oauth.Token) error {
	return errors.New("disk on fire")
}

// revokeFailingRepo is a Repository whose RevokeConnection fails.
type revokeFailingRepo struct{ oauth.Repository }

func (revokeFailingRepo) RevokeConnection(context.Context, int64, time.Time) error {
	return errors.New("disk on fire")
}

// TestCodeExchangeReuseStoreError: when the reuse's revocation fails, the
// answer is 500 and the transaction rolls back: the connection stays live
// with its tokens, and the code stays used from its first exchange.
func TestCodeExchangeReuseStoreError(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	code := issueCode(t, e, id)
	resp, terr := e.svc.Token(t.Context(), exchangeForm(code), public(id))
	if terr != nil {
		t.Fatalf("first Token = %+v", terr)
	}

	var logs bytes.Buffer
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo: revokeFailingRepo{e.store}, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
		Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
	})
	_, terr = svc.Token(t.Context(), exchangeForm(code), public(id))
	wantTokenError(t, terr, http.StatusInternalServerError, "server_error")

	if !codeUsed(t, e, code) {
		t.Errorf("the code is no longer used")
	}
	conn, found, err := e.store.ConnectionByCode(t.Context(), auth.HashToken(code))
	if err != nil || !found {
		t.Fatalf("ConnectionByCode = %v, %v", found, err)
	}
	if conn.RevokedAt != nil {
		t.Errorf("RevokedAt = %v, want nil after a rolled-back revocation", conn.RevokedAt)
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_tokens WHERE connection_id = ?", conn.ID); n != 2 {
		t.Errorf("tokens = %d, want 2", n)
	}
	if !strings.Contains(logs.String(), "disk on fire") {
		t.Errorf("logs %q do not record the store error", logs.String())
	}
	for _, secret := range []string{code, testVerifier, id, "ana@example.test", resp.AccessToken, resp.RefreshToken} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs contain %q: %s", secret, logs.String())
		}
	}
}

func (clientByIDFailingRepo) ClientByID(context.Context, string) (oauth.Client, bool, error) {
	return oauth.Client{}, false, errors.New("disk on fire")
}

// TestTokenStoreError: a store failure answers 500 server_error, writes
// nothing and logs the error without a code, token, verifier or person.
func TestTokenStoreError(t *testing.T) {
	for name, wrap := range map[string]func(oauth.Repository) oauth.Repository{
		"use code":     func(r oauth.Repository) oauth.Repository { return useCodeFailingRepo{r} },
		"insert token": func(r oauth.Repository) oauth.Repository { return insertTokenFailingRep{r} },
		"read client":  func(r oauth.Repository) oauth.Repository { return clientByIDFailingRepo{r} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			var logs bytes.Buffer
			svc := oauth.NewService(oauth.ServiceDeps{
				Repo: wrap(e.store), Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
				Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
				Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
			})
			id := registerPublic(t, e, "Test app", authRedirect)
			code := issueCode(t, e, id)

			_, terr := svc.Token(t.Context(), exchangeForm(code), public(id))
			wantTokenError(t, terr, http.StatusInternalServerError, "server_error")
			if codeUsed(t, e, code) {
				t.Errorf("a failed exchange left the code used")
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_connections"); n != 0 {
				t.Errorf("connections = %d, want 0", n)
			}
			if !strings.Contains(logs.String(), "disk on fire") {
				t.Errorf("logs %q do not record the store error", logs.String())
			}
			for _, secret := range []string{code, testVerifier, id, "ana@example.test"} {
				if strings.Contains(logs.String(), secret) {
					t.Errorf("logs contain %q: %s", secret, logs.String())
				}
			}
		})
	}
}
