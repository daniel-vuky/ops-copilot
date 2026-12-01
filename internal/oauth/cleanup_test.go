package oauth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"log/slog"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// fixtureID returns a valid client_id or code challenge derived from name.
func fixtureID(name string) string {
	sum := sha256.Sum256([]byte(name))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestCleanupKind(t *testing.T) {
	e := newEnv(t)
	k := e.svc.CleanupKind()
	if k.Name != "oauth.cleanup" {
		t.Errorf("Name = %q, want oauth.cleanup", k.Name)
	}
	if k.Every != time.Hour {
		t.Errorf("Every = %v, want 1h", k.Every)
	}
	if k.Handler == nil {
		t.Fatal("Handler is nil")
	}
	sched := jobs.New(platformsqlite.NewJobStore(e.db), e.db, jobs.Options{
		Clock: e.clock, Logger: slog.New(slog.DiscardHandler),
	})
	if err := sched.Register(k); err != nil {
		t.Errorf("Register: %v", err)
	}
}

// TestCleanup checks ADR 0011 §10: clients without completed_at created
// more than 24 hours ago and codes expired more than 10 minutes ago are
// deleted; everything else stays.
func TestCleanup(t *testing.T) {
	e := newEnv(t)
	now := testNow
	ms := time.Millisecond

	clients := []struct {
		name      string
		created   time.Time
		completed bool
		kept      bool
	}{
		{"stale", now.Add(-24*time.Hour - ms), false, false},
		{"very stale", now.Add(-72 * time.Hour), false, false},
		{"exactly 24h", now.Add(-24 * time.Hour), false, true},
		{"recent", now.Add(-time.Hour), false, true},
		{"old but completed", now.Add(-72 * time.Hour), true, true},
	}
	e.write(t, func(ctx context.Context) error {
		for _, c := range clients {
			cl := oauth.Client{
				ClientID:     fixtureID("client:" + c.name),
				AuthMethod:   oauth.AuthNone,
				Name:         c.name,
				RedirectURIs: []string{goodURI},
				CreatedAt:    c.created,
			}
			if _, err := e.store.InsertClient(ctx, cl, 500); err != nil {
				return err
			}
			if !c.completed {
				continue
			}
			got, _, err := e.store.ClientByID(ctx, cl.ClientID)
			if err != nil {
				return err
			}
			if err := e.store.MarkCompleted(ctx, got.RowID, c.created.Add(time.Minute)); err != nil {
				return err
			}
		}
		return nil
	})
	owner := e.client(t, fixtureID("client:old but completed")).RowID

	codes := []struct {
		name    string
		expires time.Time
		kept    bool
	}{
		{"expired 10min+1ms ago", now.Add(-10*time.Minute - ms), false},
		{"expired a day ago", now.Add(-24 * time.Hour), false},
		{"expired exactly 10min ago", now.Add(-10 * time.Minute), true},
		{"expired 5min ago", now.Add(-5 * time.Minute), true},
		{"live", now.Add(5 * time.Minute), true},
	}
	e.write(t, func(ctx context.Context) error {
		for _, c := range codes {
			err := e.store.InsertCode(ctx, oauth.Code{
				Hash:        auth.HashToken("code:" + c.name),
				ClientRowID: owner,
				RedirectURI: goodURI,
				Challenge:   fixtureID("verifier:" + c.name),
				Resource:    testPublicURL + "/mcp",
				Scope:       "docs:read",
				Email:       "ana@example.test",
				CreatedAt:   c.expires.Add(-10 * time.Minute),
				ExpiresAt:   c.expires,
			})
			if err != nil {
				return err
			}
		}
		return nil
	})

	run := func() {
		t.Helper()
		if err := e.svc.CleanupKind().Handler(t.Context(), jobs.Job{Kind: oauth.KindCleanup, Attempt: 1}); err != nil {
			t.Fatalf("cleanup: %v", err)
		}
	}
	run()
	// Delivery is at least once: a second run changes nothing.
	run()

	for _, c := range clients {
		if got := e.exists(t, fixtureID("client:"+c.name)); got != c.kept {
			t.Errorf("client %q kept = %v, want %v", c.name, got, c.kept)
		}
	}
	for _, c := range codes {
		_, got, err := e.store.CodeByHash(t.Context(), auth.HashToken("code:"+c.name))
		if err != nil {
			t.Fatalf("CodeByHash: %v", err)
		}
		if got != c.kept {
			t.Errorf("code %q kept = %v, want %v", c.name, got, c.kept)
		}
	}
}

func TestCleanupError(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := e.svc.CleanupKind().Handler(ctx, jobs.Job{Kind: oauth.KindCleanup, Attempt: 1}); err == nil {
		t.Error("cleanup with a cancelled context returned nil")
	}
}
