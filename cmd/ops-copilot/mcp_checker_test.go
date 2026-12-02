package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/docstools/adapters/mcpsdk"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	oauthsqlite "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
)

// The checker is the /mcp middleware's port.
var _ mcpsdk.Checker = mcpChecker{}

// newTestCheckerServices returns the OAuth and API key services as run
// builds them, on db with e2eConfig's allowlist.
func newTestCheckerServices(db *sqlite.DB) (*oauth.Service, *apikeys.Service) {
	cfg := e2eConfig()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return newOAuthService(cfg, db, clock.System{}, logger), newAPIKeysService(cfg, db, clock.System{}, logger)
}

// storeConnection stores a connection of email for PUBLIC_URL/mcp with one
// live access token through the OAuth store, as a code exchange would, and
// returns the token and the connection's id.
func storeConnection(t *testing.T, db *sqlite.DB, email string) (string, int64) {
	t.Helper()
	store := oauthsqlite.NewStore(db)
	now := time.Now().UTC()
	clientID, token, code := newVerifier(t), newVerifier(t), newVerifier(t)
	var connID int64
	err := db.Write(t.Context(), func(ctx context.Context) error {
		if _, err := store.InsertClient(ctx, oauth.Client{
			ClientID:     clientID,
			AuthMethod:   oauth.AuthNone,
			RedirectURIs: []string{loopbackRegistered},
			CreatedAt:    now,
		}, 100); err != nil {
			return err
		}
		c, ok, err := store.ClientByID(ctx, clientID)
		if err != nil || !ok {
			return errors.Join(errors.New("client not stored"), err)
		}
		connID, err = store.CreateConnection(ctx, oauth.Connection{
			ClientRowID: c.RowID,
			CodeHash:    auth.HashToken(code),
			RedirectURI: loopbackRegistered,
			Email:       email,
			Resource:    oauthResource,
			Scope:       oauth.ScopeDocsRead,
			CreatedAt:   now,
			ExpiresAt:   now.Add(30 * 24 * time.Hour),
		})
		if err != nil {
			return err
		}
		return store.InsertToken(ctx, oauth.Token{
			Hash:         auth.HashToken(token),
			ConnectionID: connID,
			Kind:         oauth.KindAccess,
			CreatedAt:    now,
			ExpiresAt:    now.Add(time.Hour),
		})
	})
	if err != nil {
		t.Fatalf("store connection: %v", err)
	}
	return token, connID
}

// TestMCPCheckerMapsRefusals checks the /mcp credential checker of the
// binary (ADR 0014 decisions 4, 5 and 10): a refusal of either service is
// mcpsdk.ErrRefused, so the middleware answers 401 or 429; a store error
// is passed through unmapped, so it answers 500; a valid credential
// returns its person and id; each touch stamps its own row only.
func TestMCPCheckerMapsRefusals(t *testing.T) {
	db := openE2EDB(t)
	oauthSvc, keys := newTestCheckerServices(db)
	c := mcpChecker{oauth: oauthSvc, keys: keys}
	ctx := t.Context()

	member := auth.Principal{Email: e2eMember, Role: auth.RoleMember}
	key, full, err := keys.Create(ctx, member, "checker test", 30)
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	token, connID := storeConnection(t, db, e2eMember)

	// Refusals: well-formed but unknown, and the other service's shape.
	unknownToken, unknownKey := newVerifier(t), "oc_"+newVerifier(t)
	refusals := []struct {
		name  string
		check func(context.Context, string) (auth.Principal, int64, error)
		v     string
	}{
		{"unknown token", c.CheckAccessToken, unknownToken},
		{"unknown key", c.CheckKey, unknownKey},
		{"key as a token", c.CheckAccessToken, full},
		{"token as a key", c.CheckKey, token},
	}
	for _, tt := range refusals {
		p, id, err := tt.check(ctx, tt.v)
		if !errors.Is(err, mcpsdk.ErrRefused) || p != (auth.Principal{}) || id != 0 {
			t.Errorf("%s: = %+v, %d, %v; want mcpsdk.ErrRefused", tt.name, p, id, err)
		}
	}

	// Valid credentials.
	p, id, err := c.CheckAccessToken(ctx, token)
	if err != nil || p.Email != e2eMember || id != connID {
		t.Errorf("CheckAccessToken(valid) = %+v, %d, %v; want %s and connection %d", p, id, err, e2eMember, connID)
	}
	p, id, err = c.CheckKey(ctx, full)
	if err != nil || p.Email != e2eMember || id != key.ID {
		t.Errorf("CheckKey(valid) = %+v, %d, %v; want %s and key %d", p, id, err, e2eMember, key.ID)
	}

	// Each touch reaches its own service: the connection's stamp leaves
	// the key alone, and the other way round.
	keyLastUsed := func() *time.Time {
		t.Helper()
		ks, err := keys.List(ctx, member)
		if err != nil || len(ks) != 1 {
			t.Fatalf("List = %v, %v; want the one key", ks, err)
		}
		return ks[0].LastUsedAt
	}
	connLastUsed := func() *time.Time {
		t.Helper()
		conn, ok, err := oauthsqlite.NewStore(db).ConnectionByID(ctx, connID)
		if err != nil || !ok {
			t.Fatalf("ConnectionByID = %v, %v", ok, err)
		}
		return conn.LastUsedAt
	}
	c.TouchConnection(ctx, connID)
	if connLastUsed() == nil {
		// Fatal: the stamp is read through a pointer below.
		t.Fatal("TouchConnection did not stamp the connection")
	}
	if keyLastUsed() != nil {
		t.Error("TouchConnection stamped the key")
	}
	stamped := *connLastUsed()
	c.TouchKey(ctx, key.ID)
	if keyLastUsed() == nil {
		t.Error("TouchKey did not stamp the key")
	}
	if got := connLastUsed(); got == nil || !got.Equal(stamped) {
		t.Errorf("TouchKey changed the connection's last use to %v, want %v", got, stamped)
	}

	// A request that ended is not a refusal either: the context error is
	// passed through, so the middleware answers 500 and counts nothing
	// against the client's address (ADR 0014 decision 4).
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	ended := []struct {
		name  string
		check func(context.Context, string) (auth.Principal, int64, error)
		v     string
	}{
		{"valid token", c.CheckAccessToken, token},
		{"unknown token", c.CheckAccessToken, unknownToken},
		{"valid key", c.CheckKey, full},
		{"unknown key", c.CheckKey, unknownKey},
	}
	for _, tt := range ended {
		p, id, err := tt.check(cancelled, tt.v)
		if !errors.Is(err, context.Canceled) || errors.Is(err, mcpsdk.ErrRefused) || p != (auth.Principal{}) || id != 0 {
			t.Errorf("%s on a cancelled context: = %+v, %d, %v; want a context.Canceled error that is not a refusal",
				tt.name, p, id, err)
		}
	}

	// A store error is not a refusal: it is passed through.
	closed, err := sqlite.Open(ctx, sqlite.Options{Dir: t.TempDir(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := closed.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	brokenOAuth, brokenKeys := newTestCheckerServices(closed)
	broken := mcpChecker{oauth: brokenOAuth, keys: brokenKeys}
	faults := []struct {
		name  string
		check func(context.Context, string) (auth.Principal, int64, error)
		v     string
	}{
		{"token", broken.CheckAccessToken, token},
		{"key", broken.CheckKey, full},
	}
	for _, tt := range faults {
		_, _, err := tt.check(ctx, tt.v)
		if err == nil || errors.Is(err, mcpsdk.ErrRefused) || errors.Is(err, oauth.ErrRefused) ||
			errors.Is(err, apikeys.ErrRefused) {
			t.Errorf("%s on a closed store: error %v, want a store error that is not a refusal", tt.name, err)
		}
	}
}
