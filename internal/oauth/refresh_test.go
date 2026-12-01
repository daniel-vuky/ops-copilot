package oauth_test

import (
	"bytes"
	"context"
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

// connect registers a public client, exchanges a code of Ana's for it
// and returns the client_id and the exchange's pair.
func connect(t *testing.T, e *env) (string, oauth.TokenResponse) {
	t.Helper()
	id := registerPublic(t, e, "Test app", authRedirect)
	return id, connectClient(t, e, id, public(id))
}

// connectClient exchanges a code of Ana's for clientID with creds.
func connectClient(t *testing.T, e *env, clientID string, creds oauth.ClientCredentials) oauth.TokenResponse {
	t.Helper()
	resp, terr := e.svc.Token(t.Context(), exchangeForm(issueCode(t, e, clientID)), creds)
	if terr != nil {
		t.Fatalf("exchange: %+v", terr)
	}
	return resp
}

// refreshForm is the body of a refresh with token.
func refreshForm(token string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}}
}

// refresh refreshes token as clientID on svc and fails the test on error.
func refresh(t *testing.T, svc *oauth.Service, clientID, token string) oauth.TokenResponse {
	t.Helper()
	resp, terr := svc.Token(t.Context(), refreshForm(token), public(clientID))
	if terr != nil {
		t.Fatalf("refresh: %+v", terr)
	}
	return resp
}

// storedToken returns the stored token of value, and whether it exists.
func storedToken(t *testing.T, e *env, value string) (oauth.Token, bool) {
	t.Helper()
	tok, ok, err := e.store.TokenByHash(t.Context(), auth.HashToken(value))
	if err != nil {
		t.Fatalf("TokenByHash: %v", err)
	}
	return tok, ok
}

// revokedConnections counts the revoked connections.
func revokedConnections(t *testing.T, e *env) int {
	t.Helper()
	return e.count(t, "SELECT count(*) FROM oauth_connections WHERE revoked_at IS NOT NULL")
}

// wantRotated checks whether the refresh token value is marked rotated.
func wantRotated(t *testing.T, e *env, value string, rotated bool) {
	t.Helper()
	tok, ok := storedToken(t, e, value)
	if !ok {
		t.Fatalf("the refresh token is gone")
	}
	if (tok.RotatedAt != nil) != rotated {
		t.Errorf("RotatedAt = %v, want rotated %v", tok.RotatedAt, rotated)
	}
}

// TestRefresh: a refresh rotates the token, deletes the connection's
// access tokens and issues a new pair of the right lifetimes (ADR 0011
// §3, §12 and §15).
func TestRefresh(t *testing.T) {
	for name, mod := range map[string]func(url.Values){
		"plain":                 nil,
		"scope docs:read":       func(f url.Values) { f.Set("scope", "docs:read") },
		"empty scope":           func(f url.Values) { f.Set("scope", "") },
		"resource of the grant": func(f url.Values) { f.Set("resource", testPublicURL+"/mcp") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id, first := connect(t, e)
			e.clock.Advance(time.Hour)
			now := testNow.Add(time.Hour)

			form := refreshForm(first.RefreshToken)
			if mod != nil {
				mod(form)
			}
			resp, terr := e.svc.Token(t.Context(), form, public(id))
			if terr != nil {
				t.Fatalf("refresh = %+v", terr)
			}
			if !auth.ValidToken(resp.AccessToken) || !auth.ValidToken(resp.RefreshToken) ||
				resp.AccessToken == first.AccessToken || resp.RefreshToken == first.RefreshToken ||
				resp.AccessToken == resp.RefreshToken {
				t.Errorf("the new pair is not two new tokens")
			}
			if resp.TokenType != "Bearer" || resp.ExpiresIn != 3600 || resp.Scope != "docs:read" {
				t.Errorf("response = %s, %d, %s; want Bearer, 3600, docs:read", resp.TokenType, resp.ExpiresIn, resp.Scope)
			}

			old, _ := storedToken(t, e, first.RefreshToken)
			if old.RotatedAt == nil || !old.RotatedAt.Equal(now) {
				t.Errorf("old RotatedAt = %v, want %v", old.RotatedAt, now)
			}
			if _, ok := storedToken(t, e, first.AccessToken); ok {
				t.Errorf("the old access token was kept")
			}
			conn, _, _ := e.store.ConnectionByID(t.Context(), old.ConnectionID)
			access, ok := storedToken(t, e, resp.AccessToken)
			if !ok || access.Kind != oauth.KindAccess || access.ConnectionID != conn.ID ||
				!access.CreatedAt.Equal(now) || !access.ExpiresAt.Equal(now.Add(time.Hour)) {
				t.Errorf("new access token = %+v, %v", access, ok)
			}
			ref, ok := storedToken(t, e, resp.RefreshToken)
			if !ok || ref.Kind != oauth.KindRefresh || ref.ConnectionID != conn.ID ||
				!ref.ExpiresAt.Equal(conn.ExpiresAt) || ref.RotatedAt != nil {
				t.Errorf("new refresh token = %+v, %v; want expiry %v", ref, ok, conn.ExpiresAt)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_tokens WHERE kind = 'access'"); n != 1 {
				t.Errorf("access tokens = %d, want 1", n)
			}

			// The new refresh token refreshes in turn.
			e.clock.Advance(time.Minute)
			refresh(t, e.svc, id, resp.RefreshToken)
		})
	}
}

// TestRefreshConnectionExpiry: the new access token ends at the
// connection's expiry when that is under an hour away, and a connection
// past its 30 days refreshes no more (ADR 0002 §11).
func TestRefreshConnectionExpiry(t *testing.T) {
	e := newEnv(t)
	id, first := connect(t, e)
	expiry := testNow.Add(30 * 24 * time.Hour)
	e.clock.Advance(expiry.Sub(testNow) - 10*time.Second)

	resp := refresh(t, e.svc, id, first.RefreshToken)
	if resp.ExpiresIn != 10 {
		t.Errorf("ExpiresIn = %d, want 10", resp.ExpiresIn)
	}
	if access, _ := storedToken(t, e, resp.AccessToken); !access.ExpiresAt.Equal(expiry) {
		t.Errorf("access expiry = %v, want %v", access.ExpiresAt, expiry)
	}

	// Within the grace, but past the connection's expiry: no pair.
	e.clock.Advance(10 * time.Second)
	_, terr := e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(id))
	wantTokenError(t, terr, 400, "invalid_grant")

	_, terr = e.svc.Token(t.Context(), refreshForm(resp.RefreshToken), public(id))
	wantTokenError(t, terr, 400, "invalid_grant")
	wantRotated(t, e, resp.RefreshToken, false)
	if n := revokedConnections(t, e); n != 0 {
		t.Errorf("revoked connections = %d, want 0", n)
	}
}

// TestRefreshConcurrent: two refreshes of one token at once both get the
// same pair, and a retry within 30 seconds gets it too (ADR 0011 §12).
func TestRefreshConcurrent(t *testing.T) {
	for range 5 {
		e := newEnv(t)
		id, first := connect(t, e)

		var wg sync.WaitGroup
		resps := make([]oauth.TokenResponse, 2)
		errs := make([]*oauth.TokenError, 2)
		for i := range resps {
			wg.Go(func() { resps[i], errs[i] = e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(id)) })
		}
		wg.Wait()
		for _, terr := range errs {
			if terr != nil {
				t.Fatalf("refresh = %+v, want success", terr)
			}
		}
		if resps[0] != resps[1] {
			t.Fatalf("the two refreshes got different pairs")
		}
		if n := e.count(t, "SELECT count(*) FROM oauth_tokens WHERE rotated_at IS NULL"); n != 2 {
			t.Errorf("live tokens = %d, want one pair", n)
		}

		e.clock.Advance(graceWithin)
		again := refresh(t, e.svc, id, first.RefreshToken)
		want := resps[0]
		want.ExpiresIn = int64((time.Hour - graceWithin) / time.Second) // 3570
		if again != want {
			t.Errorf("retry within 30 s: same pair %v, expires_in %d; want the same pair with expires_in %d",
				again.AccessToken == want.AccessToken && again.RefreshToken == want.RefreshToken,
				again.ExpiresIn, want.ExpiresIn)
		}
		if n := revokedConnections(t, e); n != 0 {
			t.Errorf("revoked connections = %d, want 0", n)
		}
	}
}

// graceWithin is a delay inside the 30-second grace.
const graceWithin = 29*time.Second + 999*time.Millisecond

// TestRefreshAfterGraceRevokes: a rotated token presented 30 seconds
// after its rotation or later revokes the connection (ADR 0011 §3, §12).
func TestRefreshAfterGraceRevokes(t *testing.T) {
	for name, delay := range map[string]time.Duration{"at 30 s": 30 * time.Second, "after a day": 24 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id, first := connect(t, e)
			// Another connection of the same client is left alone.
			other := connectClient(t, e, id, public(id))
			second := refresh(t, e.svc, id, first.RefreshToken)

			e.clock.Advance(delay)
			_, terr := e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(id))
			wantTokenError(t, terr, 400, "invalid_grant")

			tok, _ := storedToken(t, e, other.RefreshToken)
			if n := revokedConnections(t, e); n != 1 {
				t.Fatalf("revoked connections = %d, want 1", n)
			}
			for _, v := range []string{first.RefreshToken, second.AccessToken, second.RefreshToken} {
				if _, ok := storedToken(t, e, v); ok {
					t.Errorf("a token of the revoked connection was kept")
				}
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_connections WHERE revoked_at = ?",
				testNow.Add(delay).UnixMilli()); n != 1 {
				t.Errorf("connections revoked at the presentation = %d, want 1", n)
			}
			if oauth.GraceLen(e.svc) != 0 {
				t.Errorf("grace entries = %d, want 0", oauth.GraceLen(e.svc))
			}
			if tok.RotatedAt != nil {
				t.Errorf("the other connection's token was rotated")
			}
			_, terr = e.svc.Token(t.Context(), refreshForm(second.RefreshToken), public(id))
			wantTokenError(t, terr, 400, "invalid_grant")
			refresh(t, e.svc, id, other.RefreshToken)
		})
	}
}

// TestRefreshGraceDroppedOnRotation: once the grace pair's refresh token
// rotates, the old token gets nothing, and is not taken as a replay
// within its 30 seconds (ADR 0011 §12).
func TestRefreshGraceDroppedOnRotation(t *testing.T) {
	e := newEnv(t)
	id, first := connect(t, e)
	second := refresh(t, e.svc, id, first.RefreshToken)
	e.clock.Advance(time.Second)
	third := refresh(t, e.svc, id, second.RefreshToken)
	if third == second {
		t.Fatalf("the second refresh returned the grace pair")
	}
	if n := oauth.GraceLen(e.svc); n != 1 {
		t.Errorf("grace entries = %d, want only the second rotation's", n)
	}

	_, terr := e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(id))
	wantTokenError(t, terr, 400, "invalid_grant")
	if n := revokedConnections(t, e); n != 0 {
		t.Errorf("revoked connections = %d, want 0", n)
	}
	if got := refresh(t, e.svc, id, second.RefreshToken); got.AccessToken != third.AccessToken {
		t.Errorf("the second token's retry did not get the third pair")
	}
}

// TestRefreshNoGraceEntry: a rotated token within 30 seconds with no
// entry, as after a restart, answers invalid_grant without revoking (ADR
// 0011 §12).
func TestRefreshNoGraceEntry(t *testing.T) {
	e := newEnv(t)
	id, first := connect(t, e)
	second := refresh(t, e.svc, id, first.RefreshToken)

	restarted := withAllowlist(e, auth.NewAllowlist([]string{"ana@example.test"}, nil, nil))
	e.clock.Advance(graceWithin)
	_, terr := restarted.Token(t.Context(), refreshForm(first.RefreshToken), public(id))
	wantTokenError(t, terr, 400, "invalid_grant")
	if n := revokedConnections(t, e); n != 0 {
		t.Errorf("revoked connections = %d, want 0", n)
	}
	refresh(t, restarted, id, second.RefreshToken)
}

// TestRefreshOtherClient: a refresh token presented by another client
// answers invalid_grant and changes nothing, rotated or not (ADR 0011
// §12).
func TestRefreshOtherClient(t *testing.T) {
	e := newEnv(t)
	id, first := connect(t, e)
	otherID := registerPublic(t, e, "Other app", authRedirect)

	_, terr := e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(otherID))
	wantTokenError(t, terr, 400, "invalid_grant")
	wantRotated(t, e, first.RefreshToken, false)
	if _, ok := storedToken(t, e, first.AccessToken); !ok {
		t.Errorf("the access token was deleted")
	}

	second := refresh(t, e.svc, id, first.RefreshToken)
	// Within the grace the other client gets no pair, and after it no
	// revocation.
	for _, d := range []time.Duration{time.Second, time.Minute} {
		e.clock.Advance(d)
		_, terr = e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(otherID))
		wantTokenError(t, terr, 400, "invalid_grant")
		if n := revokedConnections(t, e); n != 0 {
			t.Errorf("revoked connections = %d, want 0", n)
		}
	}
	refresh(t, e.svc, id, second.RefreshToken)
}

// TestRefreshAllowlist: a person no longer admitted cannot refresh, nor
// get the grace pair, and nothing is rotated or revoked (ADR 0011 §12).
func TestRefreshAllowlist(t *testing.T) {
	bob := auth.NewAllowlist([]string{"bob@example.test"}, nil, nil)
	t.Run("refresh", func(t *testing.T) {
		e := newEnv(t)
		id, first := connect(t, e)
		_, terr := withAllowlist(e, bob).Token(t.Context(), refreshForm(first.RefreshToken), public(id))
		wantTokenError(t, terr, 400, "invalid_grant")
		wantRotated(t, e, first.RefreshToken, false)
		if _, ok := storedToken(t, e, first.AccessToken); !ok {
			t.Errorf("the access token was deleted")
		}
	})
	t.Run("grace pair", func(t *testing.T) {
		e := newEnv(t)
		id, first := connect(t, e)
		refresh(t, e.svc, id, first.RefreshToken)
		oauth.SetAllowlist(e.svc, bob)
		e.clock.Advance(time.Second)
		_, terr := e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(id))
		wantTokenError(t, terr, 400, "invalid_grant")
		if n := revokedConnections(t, e); n != 0 {
			t.Errorf("revoked connections = %d, want 0", n)
		}
	})
	t.Run("domain admitted through hd", func(t *testing.T) {
		e := newEnv(t)
		byDomain := auth.NewAllowlist(nil, []string{"corp.example.test"}, nil)
		bo := auth.Principal{Email: "bo@corp.example.test", HostedDomain: "corp.example.test", Role: auth.RoleMember}
		svc := withAllowlist(e, byDomain)
		id := registerPublic(t, e, "Test app", authRedirect)
		code := issueCodeFor(t, svc, id, bo)
		first, terr := svc.Token(t.Context(), exchangeForm(code), public(id))
		if terr != nil {
			t.Fatalf("exchange = %+v", terr)
		}
		refresh(t, svc, id, first.RefreshToken)
	})
}

// TestRefreshInvalid: malformed requests answer invalid_request or
// invalid_scope, and tokens that are not this client's live refresh
// tokens answer invalid_grant; none rotates the token.
func TestRefreshInvalid(t *testing.T) {
	tests := []struct {
		name string
		form func(f url.Values, pair oauth.TokenResponse)
		code string
	}{
		{name: "no refresh_token", form: func(f url.Values, _ oauth.TokenResponse) { f.Del("refresh_token") },
			code: "invalid_request"},
		{name: "empty refresh_token", form: func(f url.Values, _ oauth.TokenResponse) { f.Set("refresh_token", "") },
			code: "invalid_request"},
		{name: "refresh_token twice", form: func(f url.Values, p oauth.TokenResponse) {
			f["refresh_token"] = []string{p.RefreshToken, p.RefreshToken}
		}, code: "invalid_request"},
		{name: "scope twice", form: func(f url.Values, _ oauth.TokenResponse) {
			f["scope"] = []string{"docs:read", "docs:read"}
		}, code: "invalid_request"},
		{name: "resource twice", form: func(f url.Values, _ oauth.TokenResponse) {
			f["resource"] = []string{testPublicURL + "/mcp", testPublicURL + "/mcp"}
		}, code: "invalid_request"},
		{name: "wider scope", form: func(f url.Values, _ oauth.TokenResponse) { f.Set("scope", "docs:read docs:write") },
			code: "invalid_scope"},
		{name: "another resource", form: func(f url.Values, _ oauth.TokenResponse) {
			f.Set("resource", testPublicURL+"/other")
		}, code: "invalid_grant"},
		{name: "malformed token", form: func(f url.Values, p oauth.TokenResponse) {
			f.Set("refresh_token", p.RefreshToken+"A")
		}, code: "invalid_grant"},
		{name: "unknown token", form: func(f url.Values, _ oauth.TokenResponse) {
			f.Set("refresh_token", fixtureID("unknown refresh"))
		}, code: "invalid_grant"},
		{name: "the access token", form: func(f url.Values, p oauth.TokenResponse) {
			f.Set("refresh_token", p.AccessToken)
		}, code: "invalid_grant"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			id, first := connect(t, e)
			form := refreshForm(first.RefreshToken)
			tt.form(form, first)
			_, terr := e.svc.Token(t.Context(), form, public(id))
			wantTokenError(t, terr, 400, tt.code)
			wantRotated(t, e, first.RefreshToken, false)
			if _, ok := storedToken(t, e, first.AccessToken); !ok {
				t.Errorf("the access token was deleted")
			}
			if n := oauth.GraceLen(e.svc); n != 0 {
				t.Errorf("grace entries = %d, want 0", n)
			}
		})
	}
}

// TestRefreshLockBounded: a flood of random refresh tokens on a public
// client writes nothing and holds nothing in memory: the grace map stays
// empty and the locks are a fixed 256 (ADR 0011 §12).
func TestRefreshLockBounded(t *testing.T) {
	e := newEnv(t)
	id, _ := connect(t, e)
	before := e.count(t, "SELECT count(*) FROM oauth_tokens")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 250 {
				token, err := auth.NewToken()
				if err != nil {
					t.Errorf("NewToken: %v", err)
					return
				}
				_, terr := e.svc.Token(t.Context(), refreshForm(token), public(id))
				if terr == nil || terr.Code != "invalid_grant" {
					t.Errorf("random token = %+v, want invalid_grant", terr)
					return
				}
			}
		})
	}
	wg.Wait()
	if n := e.count(t, "SELECT count(*) FROM oauth_tokens"); n != before {
		t.Errorf("tokens = %d, want %d", n, before)
	}
	if n := oauth.GraceLen(e.svc); n != 0 {
		t.Errorf("grace entries = %d, want 0", n)
	}
}

// failing repositories for the refresh's store errors.
type (
	rotateFailingRepo      struct{ oauth.Repository }
	deleteAccessFailingRep struct{ oauth.Repository }
	tokenByHashFailingRepo struct{ oauth.Repository }
)

func (rotateFailingRepo) RotateRefresh(context.Context, []byte, time.Time) (bool, error) {
	return false, errors.New("disk on fire")
}

func (deleteAccessFailingRep) DeleteAccessTokens(context.Context, int64) error {
	return errors.New("disk on fire")
}

func (tokenByHashFailingRepo) TokenByHash(context.Context, []byte) (oauth.Token, bool, error) {
	return oauth.Token{}, false, errors.New("disk on fire")
}

// TestRefreshStoreError: a store failure answers 500, rolls the rotation
// back, holds no grace entry and logs no token or person.
func TestRefreshStoreError(t *testing.T) {
	for name, wrap := range map[string]func(oauth.Repository) oauth.Repository{
		"read token":    func(r oauth.Repository) oauth.Repository { return tokenByHashFailingRepo{r} },
		"rotate":        func(r oauth.Repository) oauth.Repository { return rotateFailingRepo{r} },
		"delete access": func(r oauth.Repository) oauth.Repository { return deleteAccessFailingRep{r} },
		"insert token":  func(r oauth.Repository) oauth.Repository { return insertTokenFailingRep{r} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id, first := connect(t, e)
			var logs bytes.Buffer
			svc := oauth.NewService(oauth.ServiceDeps{
				Repo: wrap(e.store), Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
				Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
				Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
			})
			_, terr := svc.Token(t.Context(), refreshForm(first.RefreshToken), public(id))
			wantTokenError(t, terr, http.StatusInternalServerError, "server_error")
			wantRotated(t, e, first.RefreshToken, false)
			if _, ok := storedToken(t, e, first.AccessToken); !ok {
				t.Errorf("the access token was deleted")
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_tokens"); n != 2 {
				t.Errorf("tokens = %d, want 2", n)
			}
			if n := oauth.GraceLen(svc); n != 0 {
				t.Errorf("grace entries = %d, want 0", n)
			}
			if !strings.Contains(logs.String(), "disk on fire") {
				t.Errorf("logs %q do not record the store error", logs.String())
			}
			for _, secret := range []string{first.RefreshToken, first.AccessToken, id, "ana@example.test"} {
				if strings.Contains(logs.String(), secret) {
					t.Errorf("logs contain %q: %s", secret, logs.String())
				}
			}
			// The rotation rolled back, so the token still refreshes.
			refresh(t, e.svc, id, first.RefreshToken)
		})
	}
}

// TestRefreshGraceRechecksStore: a grace entry that outlives a change
// the store already holds serves nothing, since every hit reads the store
// again (ADR 0011 §3 and §12): a revocation committed while a refresh put
// its entry back, or the pair's refresh token rotated by a refresh that
// has not yet dropped the entry.
func TestRefreshGraceRechecksStore(t *testing.T) {
	for name, change := range map[string]func(ctx context.Context, e *env, conn int64, next string) error{
		"connection revoked": func(ctx context.Context, e *env, conn int64, _ string) error {
			return e.store.RevokeConnection(ctx, conn, testNow)
		},
		"pair rotated": func(ctx context.Context, e *env, _ int64, next string) error {
			_, err := e.store.RotateRefresh(ctx, auth.HashToken(next), testNow)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			id, first := connect(t, e)
			second := refresh(t, e.svc, id, first.RefreshToken)
			old, _ := storedToken(t, e, first.RefreshToken)
			// Change the store only, leaving the grace entry.
			e.write(t, func(ctx context.Context) error { return change(ctx, e, old.ConnectionID, second.RefreshToken) })
			if n := oauth.GraceLen(e.svc); n != 1 {
				t.Fatalf("grace entries = %d, want 1", n)
			}
			e.clock.Advance(time.Second)
			_, terr := e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(id))
			wantTokenError(t, terr, 400, "invalid_grant")
		})
	}
}
