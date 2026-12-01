package oauth_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
)

// TestRevoke: revoking a client's own access or refresh token, rotated or
// not, revokes its connection by the rule of ADR 0011 §3: revoked_at set,
// tokens deleted, grace entries dropped; other connections stay (ADR 0011
// §14, RFC 7009).
func TestRevoke(t *testing.T) {
	tests := []struct {
		name  string
		token func(first, second oauth.TokenResponse) string
	}{
		{name: "access token", token: func(_, s oauth.TokenResponse) string { return s.AccessToken }},
		{name: "refresh token", token: func(_, s oauth.TokenResponse) string { return s.RefreshToken }},
		{name: "rotated refresh token", token: func(f, _ oauth.TokenResponse) string { return f.RefreshToken }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id, first := connect(t, e)
			other := connectClient(t, e, id, public(id))
			second := refresh(t, e.svc, id, first.RefreshToken)

			e.clock.Advance(time.Second)
			if terr := e.svc.Revoke(t.Context(), tt.token(first, second), public(id)); terr != nil {
				t.Fatalf("Revoke = %+v, want success", terr)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_connections WHERE revoked_at = ?",
				testNow.Add(time.Second).UnixMilli()); n != 1 {
				t.Errorf("connections revoked now = %d, want 1", n)
			}
			if n := revokedConnections(t, e); n != 1 {
				t.Errorf("revoked connections = %d, want 1", n)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_tokens"); n != 2 {
				t.Errorf("tokens = %d, want the other connection's 2", n)
			}
			if n := oauth.GraceLen(e.svc); n != 0 {
				t.Errorf("grace entries = %d, want 0", n)
			}
			// The grace pair is gone with the connection, and its refresh
			// token refreshes no more.
			for _, v := range []string{first.RefreshToken, second.RefreshToken} {
				_, terr := e.svc.Token(t.Context(), refreshForm(v), public(id))
				wantTokenError(t, terr, 400, "invalid_grant")
			}
			refresh(t, e.svc, id, other.RefreshToken)

			// Revoking again is a no-op that keeps the first time.
			e.clock.Advance(time.Minute)
			if terr := e.svc.Revoke(t.Context(), tt.token(first, second), public(id)); terr != nil {
				t.Errorf("second Revoke = %+v", terr)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_connections WHERE revoked_at = ?",
				testNow.Add(time.Second).UnixMilli()); n != 1 {
				t.Errorf("connections revoked at the first time = %d, want 1", n)
			}
		})
	}
}

// TestRevokeConfidential: a confidential client revokes with its secret,
// by either method (ADR 0011 §13 and §14).
func TestRevokeConfidential(t *testing.T) {
	e := newEnv(t)
	id, secret := registerConfidential(t, e, "client_secret_basic")
	basic := oauth.ClientCredentials{ID: id, Secret: secret, ViaBasic: true}
	pair := connectClient(t, e, id, basic)
	if terr := e.svc.Revoke(t.Context(), pair.AccessToken, oauth.ClientCredentials{ID: id, Secret: secret, ViaPost: true}); terr != nil {
		t.Fatalf("Revoke = %+v", terr)
	}
	if n := revokedConnections(t, e); n != 1 {
		t.Errorf("revoked connections = %d, want 1", n)
	}
}

// TestRevokeNothing: an unknown, malformed or foreign token answers
// success and changes nothing (RFC 7009 §2.2, ADR 0011 §14).
func TestRevokeNothing(t *testing.T) {
	tests := []struct {
		name  string
		token func(p oauth.TokenResponse) string
		other bool // revoked by another client
	}{
		{name: "unknown", token: func(oauth.TokenResponse) string { return fixtureID("unknown token") }},
		{name: "malformed", token: func(p oauth.TokenResponse) string { return p.AccessToken + "A" }},
		{name: "another client's access token", token: func(p oauth.TokenResponse) string { return p.AccessToken },
			other: true},
		{name: "another client's refresh token", token: func(p oauth.TokenResponse) string { return p.RefreshToken },
			other: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id, pair := connect(t, e)
			creds := public(id)
			if tt.other {
				creds = public(registerPublic(t, e, "Other app", authRedirect))
			}
			if terr := e.svc.Revoke(t.Context(), tt.token(pair), creds); terr != nil {
				t.Fatalf("Revoke = %+v, want success", terr)
			}
			if n := revokedConnections(t, e); n != 0 {
				t.Errorf("revoked connections = %d, want 0", n)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_tokens"); n != 2 {
				t.Errorf("tokens = %d, want 2", n)
			}
			refresh(t, e.svc, id, pair.RefreshToken)
		})
	}
}

// TestRevokeRefused: a client that fails authentication, or a request
// without a token, revokes nothing.
func TestRevokeRefused(t *testing.T) {
	tests := []struct {
		name      string
		token     func(p oauth.TokenResponse) string
		creds     func(id string) oauth.ClientCredentials
		status    int
		code      string
		challenge bool
	}{
		{name: "no token", token: func(oauth.TokenResponse) string { return "" },
			creds: public, status: 400, code: "invalid_request"},
		{name: "unknown client", token: func(p oauth.TokenResponse) string { return p.AccessToken },
			creds:  func(string) oauth.ClientCredentials { return public(fixtureID("nobody")) },
			status: 401, code: "invalid_client"},
		{name: "public client with Basic", token: func(p oauth.TokenResponse) string { return p.AccessToken },
			creds:  func(id string) oauth.ClientCredentials { return oauth.ClientCredentials{ID: id, ViaBasic: true} },
			status: 401, code: "invalid_client", challenge: true},
		{name: "no client_id", token: func(p oauth.TokenResponse) string { return p.AccessToken },
			creds:  func(string) oauth.ClientCredentials { return public("") },
			status: 401, code: "invalid_client"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id, pair := connect(t, e)
			terr := e.svc.Revoke(t.Context(), tt.token(pair), tt.creds(id))
			wantTokenError(t, terr, tt.status, tt.code)
			if terr != nil && terr.BasicChallenge != tt.challenge {
				t.Errorf("BasicChallenge = %v, want %v", terr.BasicChallenge, tt.challenge)
			}
			if n := revokedConnections(t, e); n != 0 {
				t.Errorf("revoked connections = %d, want 0", n)
			}
		})
	}
}

// TestRevokeStoreError: a store failure answers 500, revokes nothing and
// logs no token or person.
func TestRevokeStoreError(t *testing.T) {
	for name, wrap := range map[string]func(oauth.Repository) oauth.Repository{
		"read token": func(r oauth.Repository) oauth.Repository { return tokenByHashFailingRepo{r} },
		"revoke":     func(r oauth.Repository) oauth.Repository { return revokeFailingRepo{r} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id, pair := connect(t, e)
			var logs bytes.Buffer
			svc := oauth.NewService(oauth.ServiceDeps{
				Repo: wrap(e.store), Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
				Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
				Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
			})
			terr := svc.Revoke(t.Context(), pair.RefreshToken, public(id))
			wantTokenError(t, terr, http.StatusInternalServerError, "server_error")
			if n := revokedConnections(t, e); n != 0 {
				t.Errorf("revoked connections = %d, want 0", n)
			}
			if !strings.Contains(logs.String(), "disk on fire") {
				t.Errorf("logs %q do not record the store error", logs.String())
			}
			for _, secret := range []string{pair.RefreshToken, pair.AccessToken, id, "ana@example.test"} {
				if strings.Contains(logs.String(), secret) {
					t.Errorf("logs contain %q: %s", secret, logs.String())
				}
			}
		})
	}
}
