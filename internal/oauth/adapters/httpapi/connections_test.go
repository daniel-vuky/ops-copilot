package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	oauthhttp "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// The people of the connection routes' tests: two members and an admin.
const (
	anaEmail   = "ana@example.test"
	boEmail    = "bo@example.test"
	adminEmail = "admin@example.test"
	testTZ     = "Asia/Ho_Chi_Minh"

	connectionsPath = "/api/connections"
)

// newConnEnv is an env admitting Ana, Bo and the admin, with DISPLAY_TZ
// testTZ.
func newConnEnv(t *testing.T) *env {
	t.Helper()
	allow := auth.NewAllowlist([]string{anaEmail, boEmail, adminEmail}, nil, []string{adminEmail})
	return newEnvAllowing(t, allow, func(o *oauthhttp.Options) { o.DisplayTZ = testTZ })
}

// connection stores a connection of email for a new client with redirect,
// made now and expiring in 30 days, with an access and a refresh token. It
// returns the connection's id and its access token.
func (e *env) connection(email, redirect string) (int64, string) {
	e.t.Helper()
	client, ok, err := e.store.ClientByID(e.t.Context(), e.client(redirect))
	if err != nil || !ok {
		e.t.Fatalf("ClientByID = %v, %v", ok, err)
	}
	code, access, refresh := newToken(e.t), newToken(e.t), newToken(e.t)
	now := e.clock.Now()
	var id int64
	err = e.db.Write(e.t.Context(), func(ctx context.Context) error {
		var err error
		id, err = e.store.CreateConnection(ctx, oauth.Connection{
			ClientRowID: client.RowID, CodeHash: auth.HashToken(code), RedirectURI: redirect, Email: email,
			Resource: testPublicURL + "/mcp", Scope: oauth.ScopeDocsRead,
			CreatedAt: now, ExpiresAt: now.Add(30 * 24 * time.Hour),
		})
		if err != nil {
			return err
		}
		for _, tok := range []oauth.Token{
			{Hash: auth.HashToken(access), ConnectionID: id, Kind: oauth.KindAccess, CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
			{Hash: auth.HashToken(refresh), ConnectionID: id, Kind: oauth.KindRefresh, CreatedAt: now,
				ExpiresAt: now.Add(30 * 24 * time.Hour)},
		} {
			if err := e.store.InsertToken(ctx, tok); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		e.t.Fatalf("store a connection: %v", err)
	}
	return id, access
}

func newToken(t *testing.T) string {
	t.Helper()
	v, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// apiGet is a GET of path in the browser of session.
func apiGet(path, session string) *http.Request {
	return get(path, sessionC(session))
}

// apiPost is a POST of path, with no body, in the browser of session, with
// its CSRF token (ADR 0007 §5).
func apiPost(path, session string) *http.Request {
	req := newRequest(http.MethodPost, path, nil, sessionC(session))
	req.Header.Set("X-CSRF-Token", auth.CSRFToken(session))
	return req
}

func revokePathOf(id int64) string {
	return connectionsPath + "/" + strconv.FormatInt(id, 10) + "/revoke"
}

// connectionsOf answers GET /api/connections for session and returns its
// items, checking the envelope: exactly connections and display_tz.
func (e *env) connectionsOf(session string) []map[string]any {
	e.t.Helper()
	resp := e.do(apiGet(connectionsPath, session))
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("GET %s = %d %s", connectionsPath, resp.StatusCode, bodyOf(e.t, resp))
	}
	assertNoStore(e.t, resp)
	var body map[string]json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		e.t.Fatal(err)
	}
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range body {
			if !yield(k) {
				return
			}
		}
	})
	if !slices.Equal(keys, []string{"connections", "display_tz"}) {
		e.t.Errorf("members = %v, want connections and display_tz", keys)
	}
	var tz string
	if err := json.Unmarshal(body["display_tz"], &tz); err != nil || tz != testTZ {
		e.t.Errorf("display_tz = %s, want %q", body["display_tz"], testTZ)
	}
	var items []map[string]any
	if err := json.Unmarshal(body["connections"], &items); err != nil || items == nil {
		e.t.Fatalf("connections = %s, want a JSON array", body["connections"])
	}
	return items
}

// TestListConnectionsRoute: GET /api/connections answers the live
// connections, own for a member and everyone's for an admin, newest first,
// each with exactly the members of ADR 0014 decision 9, and DISPLAY_TZ.
func TestListConnectionsRoute(t *testing.T) {
	e := newConnEnv(t)
	anaConn, _ := e.connection(anaEmail, loopbackCB)
	e.clock.Advance(time.Minute)
	boConn, _ := e.connection(boEmail, remoteCB)
	revoked, _ := e.connection(anaEmail, remoteCB)
	if err := e.svc.RevokeOwned(t.Context(), auth.Principal{Email: anaEmail, Role: auth.RoleMember}, revoked); err != nil {
		t.Fatal(err)
	}
	e.svc.TouchConnection(t.Context(), boConn)

	month := 30 * 24 * time.Hour
	wantAna := map[string]any{
		"id": float64(anaConn), "app": clientName, "redirect_host": "127.0.0.1:53172", "loopback": true,
		"email": anaEmail, "created_at": "2026-12-01T09:00:00Z", "last_used_at": nil,
		"expires_at": testNow.Add(month).Format(time.RFC3339),
	}
	wantBo := map[string]any{
		"id": float64(boConn), "app": clientName, "redirect_host": "app.example.test", "loopback": false,
		"email": boEmail, "created_at": "2026-12-01T09:01:00Z", "last_used_at": "2026-12-01T09:01:00Z",
		"expires_at": testNow.Add(time.Minute + month).Format(time.RFC3339),
	}
	tests := []struct {
		name  string
		email string
		want  []map[string]any
	}{
		{"member", anaEmail, []map[string]any{wantAna}},
		{"other member", boEmail, []map[string]any{wantBo}},
		{"admin", adminEmail, []map[string]any{wantBo, wantAna}},
	}
	for _, tt := range tests {
		got := e.connectionsOf(e.session(tt.email))
		if len(got) != len(tt.want) {
			t.Fatalf("%s: connections = %v, want %v", tt.name, got, tt.want)
		}
		for i := range got {
			if !mapsEqual(got[i], tt.want[i]) {
				t.Errorf("%s: [%d] = %v\nwant %v", tt.name, i, got[i], tt.want[i])
			}
		}
	}

	// Nobody's connections: an empty array, never null.
	e2 := newConnEnv(t)
	if got := e2.connectionsOf(e2.session(anaEmail)); len(got) != 0 {
		t.Errorf("connections = %v, want []", got)
	}
}

func mapsEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || v != w {
			return false
		}
	}
	return true
}

// TestRevokeConnectionRoute: POST /api/connections/{id}/revoke answers 204
// for the owner and for an admin, and again for a connection already
// revoked or expired, changing nothing; another person's id answers 404
// not_found byte-equal to an unknown id's, so a member learns nothing of
// it. After the revocation the access token is refused (ADR 0014 decision
// 9, ADR 0011 §3).
func TestRevokeConnectionRoute(t *testing.T) {
	e := newConnEnv(t)
	ana, bo, admin := e.session(anaEmail), e.session(boEmail), e.session(adminEmail)
	anaConn, anaAccess := e.connection(anaEmail, loopbackCB)
	boConn, boAccess := e.connection(boEmail, remoteCB)

	// Bo cannot revoke Ana's connection, nor learn it exists.
	foreign := e.do(apiPost(revokePathOf(anaConn), bo))
	unknown := e.do(apiPost(revokePathOf(9999), bo))
	foreignBody, unknownBody := bodyOf(t, foreign), bodyOf(t, unknown)
	if foreign.StatusCode != http.StatusNotFound || unknown.StatusCode != http.StatusNotFound {
		t.Errorf("foreign, unknown = %d, %d; want 404, 404", foreign.StatusCode, unknown.StatusCode)
	}
	if foreignBody != unknownBody {
		t.Errorf("foreign body %q differs from unknown body %q", foreignBody, unknownBody)
	}
	var env struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal([]byte(unknownBody), &env); err != nil || env.Error.Code != "not_found" ||
		env.Error.Message == "" {
		t.Errorf("404 body = %q, want the not_found envelope", unknownBody)
	}
	for _, h := range []string{"Content-Type", "Cache-Control"} {
		if foreign.Header.Get(h) != unknown.Header.Get(h) {
			t.Errorf("%s: foreign %q, unknown %q", h, foreign.Header.Get(h), unknown.Header.Get(h))
		}
	}
	if _, _, err := e.svc.CheckAccessToken(t.Context(), anaAccess); err != nil {
		t.Fatalf("Ana's token after Bo's attempt: %v", err)
	}

	// Ana revokes her own, twice: 204 both times, revoked_at unchanged.
	e.clock.Advance(time.Second)
	for i := range 2 {
		resp := e.do(apiPost(revokePathOf(anaConn), ana))
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("revoke %d = %d %s, want 204", i+1, resp.StatusCode, bodyOf(t, resp))
		}
		if b := bodyOf(t, resp); b != "" {
			t.Errorf("revoke %d body = %q, want none", i+1, b)
		}
		assertNoStore(t, resp)
		e.clock.Advance(time.Minute)
	}
	c, _, err := e.store.ConnectionByID(t.Context(), anaConn)
	if err != nil || c.RevokedAt == nil || !c.RevokedAt.Equal(testNow.Add(time.Second)) {
		t.Errorf("RevokedAt = %v, %v; want %v", c.RevokedAt, err, testNow.Add(time.Second))
	}
	if _, _, err := e.svc.CheckAccessToken(t.Context(), anaAccess); !errors.Is(err, oauth.ErrRefused) {
		t.Errorf("Ana's token after the revocation: %v, want ErrRefused", err)
	}
	if _, ok, _ := e.store.TokenByHash(t.Context(), auth.HashToken(anaAccess)); ok {
		t.Error("Ana's access token is still stored")
	}

	// The admin revokes Bo's.
	if resp := e.do(apiPost(revokePathOf(boConn), admin)); resp.StatusCode != http.StatusNoContent {
		t.Errorf("admin revoke = %d %s, want 204", resp.StatusCode, bodyOf(t, resp))
	}
	if _, _, err := e.svc.CheckAccessToken(t.Context(), boAccess); !errors.Is(err, oauth.ErrRefused) {
		t.Errorf("Bo's token after the admin's revocation: %v, want ErrRefused", err)
	}

	// An expired connection: 204, nothing changes.
	expired, _ := e.connection(anaEmail, remoteCB)
	e.clock.Advance(31 * 24 * time.Hour)
	ana = e.session(anaEmail)
	if resp := e.do(apiPost(revokePathOf(expired), ana)); resp.StatusCode != http.StatusNoContent {
		t.Errorf("revoke expired = %d, want 204", resp.StatusCode)
	}
	if c, _, _ := e.store.ConnectionByID(t.Context(), expired); c.RevokedAt != nil {
		t.Errorf("an expired connection got RevokedAt %v", c.RevokedAt)
	}
}

// TestRevokeConnectionRouteBadID: an id that is not a positive decimal
// number written the canonical way answers 404 not_found, as no connection
// has it.
func TestRevokeConnectionRouteBadID(t *testing.T) {
	e := newConnEnv(t)
	admin := e.session(adminEmail)
	id, _ := e.connection(anaEmail, remoteCB)
	want := bodyOf(t, e.do(apiPost(revokePathOf(9999), admin)))
	for _, raw := range []string{"abc", "0", "-1", "0" + strconv.FormatInt(id, 10), "+1", "1.0", "99999999999999999999"} {
		resp := e.do(apiPost(connectionsPath+"/"+raw+"/revoke", admin))
		if got := bodyOf(t, resp); resp.StatusCode != http.StatusNotFound || got != want {
			t.Errorf("id %q = %d %q, want 404 %q", raw, resp.StatusCode, got, want)
		}
	}
	if c, _, _ := e.store.ConnectionByID(t.Context(), id); c.RevokedAt != nil {
		t.Error("a malformed id revoked a connection")
	}
}

// TestConnectionRoutesGuarded: the routes sit behind the /api guard: no
// session is 401, a revoke without the CSRF token is refused, and the
// wrong method is 405 (ADR 0007 §6).
func TestConnectionRoutesGuarded(t *testing.T) {
	e := newConnEnv(t)
	id, _ := e.connection(anaEmail, remoteCB)
	ana := e.session(anaEmail)

	if resp := e.do(get(connectionsPath)); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET without a session = %d, want 401", resp.StatusCode)
	}
	if resp := e.do(newRequest(http.MethodPost, revokePathOf(id), nil)); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("revoke without a session = %d, want 401", resp.StatusCode)
	}
	noCSRF := newRequest(http.MethodPost, revokePathOf(id), nil, sessionC(ana))
	if resp := e.do(noCSRF); resp.StatusCode != http.StatusForbidden {
		t.Errorf("revoke without CSRF = %d, want 403", resp.StatusCode)
	}
	if resp := e.do(apiGet(revokePathOf(id), ana)); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET revoke = %d, want 405", resp.StatusCode)
	}
	if resp := e.do(apiPost(connectionsPath, ana)); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST list = %d, want 405", resp.StatusCode)
	}
	if c, _, _ := e.store.ConnectionByID(t.Context(), id); c.RevokedAt != nil {
		t.Error("a refused request revoked the connection")
	}
}

// failingConnRepo fails every connection list and connection read.
type failingConnRepo struct{ oauth.Repository }

func (failingConnRepo) ListConnections(context.Context, string, time.Time) ([]oauth.ConnectionView, error) {
	return nil, errStore
}

func (failingConnRepo) ConnectionByID(context.Context, int64) (oauth.Connection, bool, error) {
	return oauth.Connection{}, false, errStore
}

// TestConnectionRoutesStoreError: a store fault answers 500 internal with
// no detail, and is logged without the session or a token.
func TestConnectionRoutesStoreError(t *testing.T) {
	e := newConnEnv(t)
	ana := e.session(anaEmail)
	id, access := e.connection(anaEmail, remoteCB)

	// The routes again, on the same sessions and a failing repository.
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo: failingConnRepo{e.store}, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist([]string{anaEmail}, nil, nil), Logger: logger,
	})
	signIn := authhttp.New(e.authSvc, authhttp.Options{Logger: logger, Clock: e.clock})
	router := httpserver.NewRouter(logger, nil, nil, signIn.API(), nil)
	oauthhttp.Register(router, svc, e.authSvc, signIn, oauthhttp.Options{
		PublicURL: testPublicURL, Clock: e.clock, Logger: logger, DisplayTZ: testTZ,
	})

	for _, req := range []*http.Request{apiGet(connectionsPath, ana), apiPost(revokePathOf(id), ana)} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		resp := rec.Result()
		var body struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusInternalServerError || body.Error.Code != "internal" ||
			body.Error.Message != "internal error" {
			t.Errorf("%s %s = %d %+v, want 500 internal", req.Method, req.URL.Path, resp.StatusCode, body)
		}
	}
	if !strings.Contains(logs.String(), errStore.Error()) {
		t.Errorf("logs lack the store fault:\n%s", logs.String())
	}
	assertLogsClean(t, logs.String(), access, ana, auth.CSRFToken(ana))
}
