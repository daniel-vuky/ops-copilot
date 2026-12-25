package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testBefore is the "before" of the retention tests.
var testBefore = sessNow.Add(-30 * 24 * time.Hour)

// deleteFunc is the shape of the retention deletes (ADR 0032 decision 1).
type deleteFunc func(ctx context.Context, before time.Time, limit int) (int, error)

// runDelete runs fn in its own Write. The Write commits even when fn
// fails, so a test sees what fn deleted before its error.
func runDelete(t *testing.T, db *platformsqlite.DB, fn deleteFunc, before time.Time, limit int) (int, error) {
	t.Helper()
	var (
		n     int
		fnErr error
	)
	err := db.Write(t.Context(), func(ctx context.Context) error {
		n, fnErr = fn(ctx, before, limit)
		return nil
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	return n, fnErr
}

// assertDeletes runs fn in its own Write and checks its count.
func assertDeletes(t *testing.T, db *platformsqlite.DB, fn deleteFunc, before time.Time, limit, want int) {
	t.Helper()
	if n, err := runDelete(t, db, fn, before, limit); err != nil || n != want {
		t.Errorf("delete with limit %d = %d, %v, want %d", limit, n, err, want)
	}
}

// assertRefusals checks that fn fails outside a Write, without a before
// and with a limit below 1.
func assertRefusals(t *testing.T, db *platformsqlite.DB, fn deleteFunc, before time.Time) {
	t.Helper()
	if n, err := fn(t.Context(), before, 10); !errors.Is(err, store.ErrNoWriteTx) || n != 0 {
		t.Errorf("outside a Write = %d, %v, want ErrNoWriteTx", n, err)
	}
	if n, err := runDelete(t, db, fn, time.Time{}, 10); err == nil || n != 0 {
		t.Errorf("zero before = %d, %v, want an error", n, err)
	}
	// SQLite reads a negative LIMIT as no limit at all.
	for _, limit := range []int{0, -1} {
		if n, err := runDelete(t, db, fn, before, limit); err == nil || n != 0 {
			t.Errorf("limit %d = %d, %v, want an error", limit, n, err)
		}
	}
}

// assertPlan checks that every part is in the plan of query and that the
// plan never scans table and never sorts.
func assertPlan(t *testing.T, db *platformsqlite.DB, query, table string, parts ...string) {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, testBefore, 500)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var lines []string
	for rows.Next() {
		var (
			id, parent, unused int64
			detail             string
		)
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain: %v", err)
	}
	plan := strings.Join(lines, "\n")
	t.Logf("plan:\n%s", plan)
	for _, part := range parts {
		if !strings.Contains(plan, part) {
			t.Errorf("plan lacks %q:\n%s", part, plan)
		}
	}
	if strings.Contains(plan, "SCAN "+table) {
		t.Errorf("plan scans %s:\n%s", table, plan)
	}
	if strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("plan sorts:\n%s", plan)
	}
}

// expiringSession stores a session for raw that expires at expires.
func expiringSession(t *testing.T, db *platformsqlite.DB, st *SessionStore, raw string, expires time.Time) {
	t.Helper()
	s := newSession(raw, "")
	s.CreatedAt = expires.Add(-7 * 24 * time.Hour)
	s.ExpiresAt = expires
	mustCreate(t, db, st, s)
}

// assertSessionStays checks whether the session for raw is still stored.
func assertSessionStays(t *testing.T, db *platformsqlite.DB, raw string, want bool) {
	t.Helper()
	var ok bool
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT EXISTS (SELECT 1 FROM sessions WHERE id_hash = ?)", auth.HashToken(raw)).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	if ok != want {
		t.Errorf("session %q present = %v, want %v", raw, ok, want)
	}
}

func TestDeleteExpiredBoundary(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	expiringSession(t, db, st, "older", testBefore.Add(-time.Millisecond))
	expiringSession(t, db, st, "at before", testBefore)
	expiringSession(t, db, st, "live", sessNow.Add(time.Hour))

	assertDeletes(t, db, st.DeleteExpired, testBefore, 500, 1)

	assertSessionStays(t, db, "older", false)
	assertSessionStays(t, db, "at before", true)
	assertSessionStays(t, db, "live", true)
}

func TestDeleteExpiredLimit(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	expiringSession(t, db, st, "newest", testBefore.Add(-time.Hour))
	expiringSession(t, db, st, "oldest", testBefore.Add(-3*time.Hour))
	expiringSession(t, db, st, "middle", testBefore.Add(-2*time.Hour))

	assertDeletes(t, db, st.DeleteExpired, testBefore, 2, 2)
	assertSessionStays(t, db, "oldest", false)
	assertSessionStays(t, db, "middle", false)
	assertSessionStays(t, db, "newest", true)
	assertDeletes(t, db, st.DeleteExpired, testBefore, 2, 1)
	assertDeletes(t, db, st.DeleteExpired, testBefore, 2, 0)
}

func TestDeleteExpiredRefusals(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	expiringSession(t, db, st, "expired", testBefore.Add(-time.Hour))
	assertRefusals(t, db, st.DeleteExpired, testBefore)
	assertSessionStays(t, db, "expired", true)
}

func TestDeleteExpiredPlan(t *testing.T) {
	t.Parallel()
	db, _ := openSessions(t)
	assertPlan(t, db, deleteExpired, "sessions", "sessions_expiry (expires_at<?)")
}
