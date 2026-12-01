package oauth_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	oauthsqlite "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/sqlite"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// testNow is the "now" of these tests, on a whole second so it survives
// the round trip through Unix ms and Unix seconds.
var testNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const testPublicURL = "https://ops.example.test"

// fakeClock is a clock.Clock that tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// env is a Service on a real database with the embedded migrations.
type env struct {
	svc   *oauth.Service
	db    *platformsqlite.DB
	store *oauthsqlite.Store
	clock *fakeClock
}

// newEnv opens a database in a temp dir and builds a Service on it, with
// a fake clock at testNow.
func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        t.TempDir(),
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	st := oauthsqlite.NewStore(db)
	clk := &fakeClock{now: testNow}
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo:      st,
		Tx:        db,
		Clock:     clk,
		Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
		PublicURL: testPublicURL,
		Logger:    slog.New(slog.DiscardHandler),
	})
	return &env{svc: svc, db: db, store: st, clock: clk}
}

// write runs fn in its own Write and fails the test on error.
func (e *env) write(t *testing.T, fn func(ctx context.Context) error) {
	t.Helper()
	if err := e.db.Write(t.Context(), fn); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// count runs a count(*) query and returns its result.
func (e *env) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.Reader().QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// client returns the stored client of clientID, failing the test if it
// is missing.
func (e *env) client(t *testing.T, clientID string) oauth.Client {
	t.Helper()
	c, ok, err := e.store.ClientByID(t.Context(), clientID)
	if err != nil || !ok {
		t.Fatalf("ClientByID(%q) = %v, %v", clientID, ok, err)
	}
	return c
}

// exists reports whether a client with clientID is stored.
func (e *env) exists(t *testing.T, clientID string) bool {
	t.Helper()
	_, ok, err := e.store.ClientByID(t.Context(), clientID)
	if err != nil {
		t.Fatalf("ClientByID(%q): %v", clientID, err)
	}
	return ok
}

func TestResource(t *testing.T) {
	e := newEnv(t)
	if got, want := e.svc.Resource(), testPublicURL+"/mcp"; got != want {
		t.Errorf("Resource() = %q, want %q", got, want)
	}
}
