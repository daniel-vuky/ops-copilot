package oauth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// The people of these tests: Ana and Bo are members, Ad is an admin.
var (
	anaP = auth.Principal{Email: "ana@example.test", Role: auth.RoleMember}
	boP  = auth.Principal{Email: "bo@example.test", Role: auth.RoleMember}
	adP  = auth.Principal{Email: "ad@example.test", Role: auth.RoleAdmin}
)

// connEnv is an env whose Service admits Ana, Bo and Ad, Ad as an admin.
type connEnv struct {
	*env
	svc *oauth.Service
}

func newConnEnv(t *testing.T) *connEnv {
	t.Helper()
	e := newEnv(t)
	al := auth.NewAllowlist([]string{anaP.Email, boP.Email, adP.Email}, nil, []string{adP.Email})
	return &connEnv{env: e, svc: withAllowlist(e, al)}
}

// connectAs registers a public client named app with redirect, runs an
// authorization of p's for it and exchanges the code. It returns the
// client_id, the token answer and the connection's id.
func (e *connEnv) connectAs(t *testing.T, p auth.Principal, app, redirect string) (string, oauth.TokenResponse, int64) {
	t.Helper()
	id := registerPublic(t, e.env, app, redirect)
	setRedirect := func(q url.Values) { q.Set("redirect_uri", redirect) }
	code := issueCodeFor(t, e.svc, id, p, setRedirect)
	form := exchangeForm(code)
	form.Set("redirect_uri", redirect)
	resp, terr := e.svc.Token(t.Context(), form, public(id))
	if terr != nil {
		t.Fatalf("exchange: %+v", terr)
	}
	tok, ok := storedToken(t, e.env, resp.AccessToken)
	if !ok {
		t.Fatal("the access token is not stored")
	}
	return id, resp, tok.ConnectionID
}

// connection returns the stored connection id.
func (e *connEnv) connection(t *testing.T, id int64) oauth.Connection {
	t.Helper()
	c, ok, err := e.store.ConnectionByID(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("ConnectionByID(%d) = %v, %v", id, ok, err)
	}
	return c
}

// exec runs one raw statement in its own Write.
func (e *env) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	e.write(t, func(ctx context.Context) error {
		q, err := e.db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
}

// tokensOf counts the stored tokens of connection id.
func (e *env) tokensOf(t *testing.T, id int64) int {
	t.Helper()
	return e.count(t, "SELECT count(*) FROM oauth_tokens WHERE connection_id = ?", id)
}

// TestCheckAccessToken: an access token is valid only when it is of kind
// access and unexpired, its connection neither revoked nor expired and for
// PUBLIC_URL/mcp, and the allowlist admits the person (ADR 0011 §15, ADR
// 0014 decision 4). Every refusal is ErrRefused.
func TestCheckAccessToken(t *testing.T) {
	tests := []struct {
		name string
		// change alters the store, the clock or the service after the
		// connection is made, and returns the token to check.
		change func(t *testing.T, e *connEnv, conn int64, resp oauth.TokenResponse) (*oauth.Service, string)
		want   auth.Principal
	}{
		{
			name: "fresh access token",
			change: func(_ *testing.T, e *connEnv, _ int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				return e.svc, resp.AccessToken
			},
			want: anaP,
		},
		{
			name: "just before its expiry",
			change: func(_ *testing.T, e *connEnv, _ int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				e.clock.Advance(time.Hour - time.Millisecond)
				return e.svc, resp.AccessToken
			},
			want: anaP,
		},
		{
			name: "refresh token",
			change: func(_ *testing.T, e *connEnv, _ int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				return e.svc, resp.RefreshToken
			},
		},
		{
			name: "malformed",
			change: func(_ *testing.T, e *connEnv, _ int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				return e.svc, resp.AccessToken + "x"
			},
		},
		{
			name: "empty",
			change: func(_ *testing.T, e *connEnv, _ int64, _ oauth.TokenResponse) (*oauth.Service, string) {
				return e.svc, ""
			},
		},
		{
			name: "unknown",
			change: func(_ *testing.T, e *connEnv, _ int64, _ oauth.TokenResponse) (*oauth.Service, string) {
				return e.svc, "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
			},
		},
		{
			name: "expired access token",
			change: func(_ *testing.T, e *connEnv, _ int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				e.clock.Advance(time.Hour)
				return e.svc, resp.AccessToken
			},
		},
		{
			name: "revoked connection",
			change: func(t *testing.T, e *connEnv, conn int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				// revoked_at alone, the tokens kept, so the connection
				// check is what refuses.
				e.exec(t, "UPDATE oauth_connections SET revoked_at = ? WHERE id = ?", e.clock.Now(), conn)
				return e.svc, resp.AccessToken
			},
		},
		{
			name: "expired connection",
			change: func(t *testing.T, e *connEnv, conn int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				e.exec(t, "UPDATE oauth_connections SET expires_at = ? WHERE id = ?", testNow.Add(30*time.Minute), conn)
				e.clock.Advance(30 * time.Minute)
				return e.svc, resp.AccessToken
			},
		},
		{
			name: "connection for another resource",
			change: func(t *testing.T, e *connEnv, conn int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				e.exec(t, "UPDATE oauth_connections SET resource = ? WHERE id = ?", "https://other.example.test/mcp", conn)
				return e.svc, resp.AccessToken
			},
		},
		{
			name: "person removed from the allowlist",
			change: func(_ *testing.T, e *connEnv, _ int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				return withAllowlist(e.env, auth.NewAllowlist([]string{boP.Email}, nil, nil)), resp.AccessToken
			},
		},
		{
			name: "connection revoked through RevokeOwned",
			change: func(t *testing.T, e *connEnv, conn int64, resp oauth.TokenResponse) (*oauth.Service, string) {
				if err := e.svc.RevokeOwned(t.Context(), anaP, conn); err != nil {
					t.Fatalf("RevokeOwned: %v", err)
				}
				return e.svc, resp.AccessToken
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newConnEnv(t)
			_, resp, conn := e.connectAs(t, anaP, "Test app", authRedirect)
			svc, token := tt.change(t, e, conn, resp)
			p, id, err := svc.CheckAccessToken(t.Context(), token)
			if tt.want == (auth.Principal{}) {
				if !errors.Is(err, oauth.ErrRefused) {
					t.Fatalf("CheckAccessToken = %+v, %d, %v; want ErrRefused", p, id, err)
				}
				if p != (auth.Principal{}) || id != 0 {
					t.Errorf("a refusal returned %+v, %d; want zero values", p, id)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckAccessToken: %v", err)
			}
			if p != tt.want || id != conn {
				t.Errorf("CheckAccessToken = %+v, %d; want %+v, %d", p, id, tt.want, conn)
			}
		})
	}
}

// TestCheckAccessTokenRoleAndDomain: the role comes from the allowlist at
// the check, and a person admitted only through ALLOWED_DOMAINS with the
// hd of the sign-in is accepted with that hd (ADR 0007 §1).
func TestCheckAccessTokenRoleAndDomain(t *testing.T) {
	e := newConnEnv(t)
	_, resp, conn := e.connectAs(t, adP, "Admin app", authRedirect)
	p, id, err := e.svc.CheckAccessToken(t.Context(), resp.AccessToken)
	if err != nil || p != adP || id != conn {
		t.Errorf("admin: CheckAccessToken = %+v, %d, %v; want %+v, %d", p, id, err, adP, conn)
	}

	cy := auth.Principal{Email: "cy@corp.example.test", HostedDomain: "corp.example.test", Role: auth.RoleMember}
	byDomain := withAllowlist(e.env, auth.NewAllowlist(nil, []string{"corp.example.test"}, nil))
	e.svc = byDomain
	_, resp, conn = e.connectAs(t, cy, "Domain app", authRedirect)
	p, id, err = byDomain.CheckAccessToken(t.Context(), resp.AccessToken)
	if err != nil || p != cy || id != conn {
		t.Errorf("by domain: CheckAccessToken = %+v, %d, %v; want %+v, %d", p, id, err, cy, conn)
	}
}

// tokenReadFailingRepo and connReadFailingRepo fail one read.
type (
	tokenReadFailingRepo struct{ oauth.Repository }
	connReadFailingRepo  struct{ oauth.Repository }
)

func (tokenReadFailingRepo) TokenByHash(context.Context, []byte) (oauth.Token, bool, error) {
	return oauth.Token{}, false, errors.New("disk on fire")
}

func (connReadFailingRepo) ConnectionByID(context.Context, int64) (oauth.Connection, bool, error) {
	return oauth.Connection{}, false, errors.New("disk on fire")
}

// TestCheckAccessTokenStoreError: a store failure is an error that is not
// ErrRefused, so /mcp answers 500 rather than 401 (ADR 0014 decision 4),
// and it never holds the token.
func TestCheckAccessTokenStoreError(t *testing.T) {
	e := newConnEnv(t)
	_, resp, _ := e.connectAs(t, anaP, "Test app", authRedirect)
	for name, repo := range map[string]oauth.Repository{
		"token read":      tokenReadFailingRepo{e.store},
		"connection read": connReadFailingRepo{e.store},
	} {
		svc := oauth.NewService(oauth.ServiceDeps{
			Repo: repo, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
			Allowlist: auth.NewAllowlist([]string{anaP.Email}, nil, nil), Logger: slog.New(slog.DiscardHandler),
		})
		_, _, err := svc.CheckAccessToken(t.Context(), resp.AccessToken)
		if err == nil || errors.Is(err, oauth.ErrRefused) {
			t.Errorf("%s fails: CheckAccessToken = %v, want an error that is not ErrRefused", name, err)
			continue
		}
		if strings.Contains(err.Error(), resp.AccessToken) {
			t.Errorf("%s fails: the error holds the token: %v", name, err)
		}
	}
}

// countingRepo counts TokenByHash calls.
type countingRepo struct {
	oauth.Repository
	tokenReads int
}

func (r *countingRepo) TokenByHash(ctx context.Context, hash []byte) (oauth.Token, bool, error) {
	r.tokenReads++
	return r.Repository.TokenByHash(ctx, hash)
}

// TestCheckAccessTokenWrongShapeNoRead: a value that is not 43 base64url
// characters is refused without a store read (ADR 0014 decision 4).
func TestCheckAccessTokenWrongShapeNoRead(t *testing.T) {
	e := newConnEnv(t)
	_, resp, _ := e.connectAs(t, anaP, "Test app", authRedirect)
	repo := &countingRepo{Repository: e.store}
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo: repo, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist([]string{anaP.Email}, nil, nil), Logger: slog.New(slog.DiscardHandler),
	})
	for _, token := range []string{"", resp.AccessToken + "x", resp.AccessToken[:42], "oc_" + resp.AccessToken} {
		if _, _, err := svc.CheckAccessToken(t.Context(), token); !errors.Is(err, oauth.ErrRefused) {
			t.Errorf("CheckAccessToken(%d bytes) = %v, want ErrRefused", len(token), err)
		}
	}
	if repo.tokenReads != 0 {
		t.Errorf("TokenByHash calls = %d, want 0", repo.tokenReads)
	}
	if _, _, err := svc.CheckAccessToken(t.Context(), resp.AccessToken); err != nil || repo.tokenReads != 1 {
		t.Errorf("a well-formed token: %v, %d reads; want nil, 1", err, repo.tokenReads)
	}
}

// writeSpyRepo records whether ConnectionByID and RevokeConnection run
// inside a write transaction.
type writeSpyRepo struct {
	oauth.Repository
	readInWrite, revokeInWrite []bool
}

func (r *writeSpyRepo) ConnectionByID(ctx context.Context, id int64) (oauth.Connection, bool, error) {
	r.readInWrite = append(r.readInWrite, store.InWrite(ctx))
	return r.Repository.ConnectionByID(ctx, id)
}

func (r *writeSpyRepo) RevokeConnection(ctx context.Context, id int64, at time.Time) error {
	r.revokeInWrite = append(r.revokeInWrite, store.InWrite(ctx))
	return r.Repository.RevokeConnection(ctx, id, at)
}

// TestRevokeOwnedOneWrite: the owner check reads the connection inside the
// Write that revokes it (ADR 0014 decision 9).
func TestRevokeOwnedOneWrite(t *testing.T) {
	e := newConnEnv(t)
	_, _, conn := e.connectAs(t, anaP, "Test app", authRedirect)
	repo := &writeSpyRepo{Repository: e.store}
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo: repo, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist([]string{anaP.Email}, nil, nil), Logger: slog.New(slog.DiscardHandler),
	})
	if err := svc.RevokeOwned(t.Context(), anaP, conn); err != nil {
		t.Fatalf("RevokeOwned: %v", err)
	}
	if len(repo.readInWrite) != 1 || !repo.readInWrite[0] {
		t.Errorf("ConnectionByID in a write = %v, want [true]", repo.readInWrite)
	}
	if len(repo.revokeInWrite) != 1 || !repo.revokeInWrite[0] {
		t.Errorf("RevokeConnection in a write = %v, want [true]", repo.revokeInWrite)
	}
}

// TestRevokeOwnedErrorWrappedOnce: a failed revocation names the
// operation once.
func TestRevokeOwnedErrorWrappedOnce(t *testing.T) {
	e := newConnEnv(t)
	_, _, conn := e.connectAs(t, anaP, "Test app", authRedirect)
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo: revokeFailingRepo{e.store}, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist([]string{anaP.Email}, nil, nil), Logger: slog.New(slog.DiscardHandler),
	})
	err := svc.RevokeOwned(t.Context(), anaP, conn)
	if err == nil || strings.Count(err.Error(), "oauth: revoke connection") > 1 {
		t.Errorf("RevokeOwned = %v, want one \"oauth: revoke connection\" prefix", err)
	}
}

// TestConnections: the live connections only, newest first; a member sees
// their own, an admin everyone's; each view carries the app's name and the
// redirect URI's host and loopback flag (ADR 0014 decision 9).
func TestConnections(t *testing.T) {
	e := newConnEnv(t)
	_, _, anaLoop := e.connectAs(t, anaP, "Claude Code", authLoopback)
	e.clock.Advance(time.Minute)
	_, _, boWeb := e.connectAs(t, boP, "claude.ai", authRedirect)
	e.clock.Advance(time.Minute)
	_, _, anaRevoked := e.connectAs(t, anaP, "Revoked app", authRedirect)
	if err := e.svc.RevokeOwned(t.Context(), anaP, anaRevoked); err != nil {
		t.Fatalf("RevokeOwned: %v", err)
	}
	_, _, anaExpiring := e.connectAs(t, anaP, "Expiring app", authRedirect)
	e.exec(t, "UPDATE oauth_connections SET expires_at = ? WHERE id = ?", e.clock.Now().Add(time.Minute), anaExpiring)
	e.clock.Advance(time.Minute)

	month := 30 * 24 * time.Hour
	wantAna := oauth.ConnectionView{
		ID: anaLoop, App: "Claude Code", RedirectHost: "127.0.0.1:1234", Loopback: true, Email: anaP.Email,
		CreatedAt: testNow, ExpiresAt: testNow.Add(month),
	}
	wantBo := oauth.ConnectionView{
		ID: boWeb, App: "claude.ai", RedirectHost: "a.example.test", Email: boP.Email,
		CreatedAt: testNow.Add(time.Minute), ExpiresAt: testNow.Add(time.Minute + month),
	}
	tests := []struct {
		name string
		p    auth.Principal
		want []oauth.ConnectionView
	}{
		{"member sees their own", anaP, []oauth.ConnectionView{wantAna}},
		{"another member", boP, []oauth.ConnectionView{wantBo}},
		{"admin sees everyone's", adP, []oauth.ConnectionView{wantBo, wantAna}},
	}
	for _, tt := range tests {
		got, err := e.svc.Connections(t.Context(), tt.p)
		if err != nil {
			t.Fatalf("%s: Connections: %v", tt.name, err)
		}
		if len(got) != len(tt.want) {
			t.Fatalf("%s: Connections = %+v, want %+v", tt.name, got, tt.want)
		}
		for i := range got {
			g, w := got[i], tt.want[i]
			if g.ID != w.ID || g.App != w.App || g.RedirectHost != w.RedirectHost || g.Loopback != w.Loopback ||
				g.Email != w.Email || !g.CreatedAt.Equal(w.CreatedAt) || !g.ExpiresAt.Equal(w.ExpiresAt) ||
				g.LastUsedAt != nil {
				t.Errorf("%s: [%d] = %+v, want %+v", tt.name, i, g, w)
			}
		}
	}

	// A member without an email sees nothing, never everyone's.
	got, err := e.svc.Connections(t.Context(), auth.Principal{Role: auth.RoleMember})
	if err != nil || len(got) != 0 {
		t.Errorf("Connections(no email) = %+v, %v; want none", got, err)
	}
}

// TestRevokeOwned: a member revokes their own connections only, an admin
// anyone's; another person's id and an unknown id are ErrNotFound and
// change nothing. A revocation follows ADR 0011 §3: revoked_at set, its
// tokens deleted, its grace entries dropped (ADR 0014 decision 9).
func TestRevokeOwned(t *testing.T) {
	tests := []struct {
		name    string
		owner   auth.Principal
		caller  auth.Principal
		wantErr error
	}{
		{"owner", anaP, anaP, nil},
		{"admin, another's", anaP, adP, nil},
		{"admin, own", adP, adP, nil},
		{"member, another's", anaP, boP, oauth.ErrNotFound},
		{"member, an admin's", adP, boP, oauth.ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newConnEnv(t)
			clientID, resp, conn := e.connectAs(t, tt.owner, "Test app", authRedirect)
			// A refresh leaves a grace entry behind (ADR 0011 §12).
			if _, terr := e.svc.Token(t.Context(), refreshForm(resp.RefreshToken), public(clientID)); terr != nil {
				t.Fatalf("refresh: %+v", terr)
			}
			if n := oauth.GraceLen(e.svc); n != 1 {
				t.Fatalf("grace entries before = %d, want 1", n)
			}
			e.clock.Advance(time.Second)

			err := e.svc.RevokeOwned(t.Context(), tt.caller, conn)
			if !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Fatalf("RevokeOwned = %v, want %v", err, tt.wantErr)
			}
			c := e.connection(t, conn)
			if tt.wantErr != nil {
				if c.RevokedAt != nil || e.tokensOf(t, conn) == 0 || oauth.GraceLen(e.svc) != 1 {
					t.Errorf("a refused revocation changed something: revoked %v, tokens %d, grace %d",
						c.RevokedAt, e.tokensOf(t, conn), oauth.GraceLen(e.svc))
				}
				return
			}
			if c.RevokedAt == nil || !c.RevokedAt.Equal(testNow.Add(time.Second)) {
				t.Errorf("RevokedAt = %v, want %v", c.RevokedAt, testNow.Add(time.Second))
			}
			if n := e.tokensOf(t, conn); n != 0 {
				t.Errorf("tokens left = %d, want 0", n)
			}
			if n := oauth.GraceLen(e.svc); n != 0 {
				t.Errorf("grace entries left = %d, want 0", n)
			}
		})
	}
}

// TestRevokeOwnedIdempotent: revoking a connection the caller may revoke
// that is already revoked or expired succeeds and changes nothing; an
// unknown id is ErrNotFound (ADR 0014 decision 9).
func TestRevokeOwnedIdempotent(t *testing.T) {
	e := newConnEnv(t)
	_, _, conn := e.connectAs(t, anaP, "Test app", authRedirect)
	if err := e.svc.RevokeOwned(t.Context(), anaP, conn); err != nil {
		t.Fatalf("first RevokeOwned: %v", err)
	}
	e.clock.Advance(time.Hour)
	if err := e.svc.RevokeOwned(t.Context(), anaP, conn); err != nil {
		t.Fatalf("second RevokeOwned: %v", err)
	}
	if c := e.connection(t, conn); c.RevokedAt == nil || !c.RevokedAt.Equal(testNow) {
		t.Errorf("RevokedAt after a second revocation = %v, want %v", c.RevokedAt, testNow)
	}

	// An expired connection: nothing changes, its tokens stay until
	// retention (SU-12).
	_, _, expired := e.connectAs(t, anaP, "Old app", authRedirect)
	e.clock.Advance(30 * 24 * time.Hour)
	tokens := e.tokensOf(t, expired)
	if err := e.svc.RevokeOwned(t.Context(), anaP, expired); err != nil {
		t.Fatalf("RevokeOwned(expired): %v", err)
	}
	if c := e.connection(t, expired); c.RevokedAt != nil {
		t.Errorf("an expired connection got RevokedAt %v", c.RevokedAt)
	}
	if n := e.tokensOf(t, expired); n != tokens || n == 0 {
		t.Errorf("tokens of the expired connection = %d, want %d", n, tokens)
	}
	// Another member still gets ErrNotFound for it.
	if err := e.svc.RevokeOwned(t.Context(), boP, expired); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("RevokeOwned(another's expired) = %v, want ErrNotFound", err)
	}

	for _, id := range []int64{0, -1, 9999} {
		if err := e.svc.RevokeOwned(t.Context(), adP, id); !errors.Is(err, oauth.ErrNotFound) {
			t.Errorf("RevokeOwned(%d) = %v, want ErrNotFound", id, err)
		}
	}
}

// TestRevokeOwnedStoreError: a store failure is an error that is neither
// nil nor ErrNotFound, and the connection stays live.
func TestRevokeOwnedStoreError(t *testing.T) {
	e := newConnEnv(t)
	_, _, conn := e.connectAs(t, anaP, "Test app", authRedirect)
	al := auth.NewAllowlist([]string{anaP.Email}, nil, nil)
	for name, repo := range map[string]oauth.Repository{
		"read":   connReadFailingRepo{e.store},
		"revoke": revokeFailingRepo{e.store},
	} {
		svc := oauth.NewService(oauth.ServiceDeps{
			Repo: repo, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL, Allowlist: al,
			Logger: slog.New(slog.DiscardHandler),
		})
		err := svc.RevokeOwned(t.Context(), anaP, conn)
		if err == nil || errors.Is(err, oauth.ErrNotFound) {
			t.Errorf("%s fails: RevokeOwned = %v, want a store error", name, err)
		}
	}
	if c := e.connection(t, conn); c.RevokedAt != nil {
		t.Errorf("RevokedAt = %v after failed revocations, want nil", c.RevokedAt)
	}
}

// TestTouchConnection: the last-used stamp is written at most once a
// minute per connection, keyed by the connection, and skipped inside a
// write transaction (ADR 0014 decision 5).
func TestTouchConnection(t *testing.T) {
	e := newConnEnv(t)
	_, _, a := e.connectAs(t, anaP, "A", authRedirect)
	_, _, b := e.connectAs(t, anaP, "B", authRedirect)
	lastUsed := func(id int64) *time.Time { return e.connection(t, id).LastUsedAt }
	wantAt := func(what string, got *time.Time, want time.Time) {
		t.Helper()
		if got == nil || !got.Equal(want) {
			t.Errorf("%s: LastUsedAt = %v, want %v", what, got, want)
		}
	}

	e.svc.TouchConnection(t.Context(), a)
	wantAt("first touch", lastUsed(a), testNow)
	e.clock.Advance(59 * time.Second)
	e.svc.TouchConnection(t.Context(), a)
	wantAt("within the minute", lastUsed(a), testNow)
	e.svc.TouchConnection(t.Context(), b)
	wantAt("another connection", lastUsed(b), testNow.Add(59*time.Second))
	e.clock.Advance(time.Second)
	e.svc.TouchConnection(t.Context(), a)
	wantAt("a minute later", lastUsed(a), testNow.Add(time.Minute))

	// Inside a Write the stamp is skipped, not nested.
	e.clock.Advance(time.Hour)
	e.write(t, func(ctx context.Context) error {
		if !store.InWrite(ctx) {
			t.Fatal("not in a write")
		}
		e.svc.TouchConnection(ctx, a)
		return nil
	})
	wantAt("inside a write", lastUsed(a), testNow.Add(time.Minute))

	// With the request's context already cancelled, as after the answer
	// is flushed, the stamp is still written.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	e.svc.TouchConnection(cancelled, a)
	wantAt("cancelled context", lastUsed(a), testNow.Add(time.Hour+time.Minute))
	e.svc.TouchConnection(t.Context(), 0)
}

// lastUsedSpyRepo counts the last-used writes and fails each with err
// while err is set.
type lastUsedSpyRepo struct {
	oauth.Repository
	calls int
	err   error
}

func (r *lastUsedSpyRepo) SetConnectionLastUsed(ctx context.Context, id int64, at, notAfter time.Time) error {
	r.calls++
	if r.err != nil {
		return r.err
	}
	return r.Repository.SetConnectionLastUsed(ctx, id, at, notAfter)
}

// spyService returns a Service on repo that admits Ana and logs to logs.
func (e *connEnv) spyService(repo oauth.Repository, logs *bytes.Buffer) *oauth.Service {
	return oauth.NewService(oauth.ServiceDeps{
		Repo: repo, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist([]string{anaP.Email}, nil, nil), Logger: slog.New(slog.NewTextHandler(logs, nil)),
	})
}

// TestTouchConnectionThrottleInMemory: inside the minute the second touch
// does not take the writer at all (ADR 0001 §3, ADR 0014 decision 5); the
// SQL guard alone would only make it change nothing.
func TestTouchConnectionThrottleInMemory(t *testing.T) {
	e := newConnEnv(t)
	_, _, conn := e.connectAs(t, anaP, "Test app", authRedirect)
	repo := &lastUsedSpyRepo{Repository: e.store}
	svc := e.spyService(repo, &bytes.Buffer{})

	svc.TouchConnection(t.Context(), conn)
	e.clock.Advance(59 * time.Second)
	svc.TouchConnection(t.Context(), conn)
	if repo.calls != 1 {
		t.Errorf("SetConnectionLastUsed called %d times after two touches inside the minute, want 1", repo.calls)
	}
	e.clock.Advance(time.Second)
	svc.TouchConnection(t.Context(), conn)
	if repo.calls != 2 {
		t.Errorf("SetConnectionLastUsed called %d times after the minute, want 2", repo.calls)
	}
	if c := e.connection(t, conn); c.LastUsedAt == nil || !c.LastUsedAt.Equal(testNow.Add(time.Minute)) {
		t.Errorf("LastUsedAt = %v, want %v", c.LastUsedAt, testNow.Add(time.Minute))
	}
}

// TestTouchConnectionWriterBusyWaitsAMinute: a stamp refused for a busy
// writer counts as done for the minute, so the connection's next requests
// inside it do not each wait for the writer again; it is stamped a minute
// later.
func TestTouchConnectionWriterBusyWaitsAMinute(t *testing.T) {
	e := newConnEnv(t)
	_, _, conn := e.connectAs(t, anaP, "Test app", authRedirect)
	repo := &lastUsedSpyRepo{Repository: e.store,
		err: fmt.Errorf("store: waiting for the writer: %w after 2s", store.ErrWriterBusy)}
	var logs bytes.Buffer
	svc := e.spyService(repo, &logs)

	svc.TouchConnection(t.Context(), conn)
	if !strings.Contains(logs.String(), "connection last-use stamp skipped: writer busy") {
		t.Errorf("logs = %q, want the busy-writer line", logs.String())
	}
	if strings.Contains(logs.String(), "last-use stamp failed") {
		t.Errorf("logs = %q, want no failed-stamp line for a busy writer", logs.String())
	}

	repo.err = nil
	e.clock.Advance(59 * time.Second)
	svc.TouchConnection(t.Context(), conn)
	if repo.calls != 1 {
		t.Errorf("SetConnectionLastUsed called %d times inside the minute after a busy writer, want 1", repo.calls)
	}
	if c := e.connection(t, conn); c.LastUsedAt != nil {
		t.Errorf("LastUsedAt = %v inside the minute after a busy writer, want nil", c.LastUsedAt)
	}

	e.clock.Advance(time.Second)
	svc.TouchConnection(t.Context(), conn)
	if repo.calls != 2 {
		t.Errorf("SetConnectionLastUsed called %d times a minute after a busy writer, want 2", repo.calls)
	}
	if c := e.connection(t, conn); c.LastUsedAt == nil || !c.LastUsedAt.Equal(testNow.Add(time.Minute)) {
		t.Errorf("LastUsedAt = %v a minute after a busy writer, want %v", c.LastUsedAt, testNow.Add(time.Minute))
	}
}

// setLastUsedFailingRepo fails the last-used write.
type setLastUsedFailingRepo struct{ oauth.Repository }

func (setLastUsedFailingRepo) SetConnectionLastUsed(context.Context, int64, time.Time, time.Time) error {
	return errors.New("disk on fire")
}

// TestTouchConnectionStoreError: a failed stamp is logged and ignored, and
// the next touch tries again.
func TestTouchConnectionStoreError(t *testing.T) {
	e := newConnEnv(t)
	_, _, conn := e.connectAs(t, anaP, "Test app", authRedirect)
	var logs bytes.Buffer
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo: setLastUsedFailingRepo{e.store}, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist([]string{anaP.Email}, nil, nil), Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	svc.TouchConnection(t.Context(), conn)
	if !strings.Contains(logs.String(), "last-use stamp failed") {
		t.Errorf("logs = %q, want the failed stamp logged", logs.String())
	}
	if c := e.connection(t, conn); c.LastUsedAt != nil {
		t.Errorf("LastUsedAt = %v, want nil", c.LastUsedAt)
	}
}
