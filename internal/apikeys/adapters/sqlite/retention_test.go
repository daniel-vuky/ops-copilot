package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testBefore is the "before" of the retention tests.
var testBefore = testNow.Add(-30 * day)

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

// endedKey stores a key that expires at expires and, unless revoked is
// zero, was revoked at revoked.
func endedKey(t *testing.T, db *platformsqlite.DB, s *Store, tag string, expires, revoked time.Time) int64 {
	t.Helper()
	k, hash := keyFor(amy, tag, testBefore.Add(-60*day), 1)
	k.ExpiresAt = expires
	id := insert(t, db, s, k, hash)
	if !revoked.IsZero() {
		mustWrite(t, db, func(ctx context.Context) error { return s.Revoke(ctx, id, revoked) })
	}
	return id
}

// assertKeyStays checks whether key id is still stored.
func assertKeyStays(t *testing.T, s *Store, name string, id int64, want bool) {
	t.Helper()
	if _, ok, err := s.Get(t.Context(), id); ok != want || err != nil {
		t.Errorf("key %q present = %v, %v, want %v", name, ok, err, want)
	}
}

func TestDeleteEndedBoundary(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	older, live := testBefore.Add(-time.Millisecond), testNow.Add(day)
	keys := []struct {
		name             string
		expires, revoked time.Time
		stays            bool
		id               int64
	}{
		{name: "expired 1 ms older", expires: older},
		{name: "expired at before", expires: testBefore, stays: true},
		{name: "revoked 1 ms older", expires: live, revoked: older},
		{name: "revoked at before", expires: live, revoked: testBefore, stays: true},
		{name: "revoked, then expired", expires: older, revoked: older.Add(-time.Hour)},
		{name: "live", expires: live, stays: true},
	}
	for i := range keys {
		k := &keys[i]
		k.id = endedKey(t, db, s, string(rune('a'+i)), k.expires, k.revoked)
	}

	assertDeletes(t, db, s.DeleteEnded, testBefore, 500, 3)

	for _, k := range keys {
		assertKeyStays(t, s, k.name, k.id, k.stays)
	}
}

func TestDeleteEndedLimit(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	older, live := testBefore.Add(-time.Hour), testNow.Add(day)
	endedKey(t, db, s, "a", older, time.Time{})
	endedKey(t, db, s, "b", live, older)
	endedKey(t, db, s, "c", older, older.Add(-time.Hour))

	for _, want := range []int{2, 1, 0} {
		assertDeletes(t, db, s.DeleteEnded, testBefore, 2, want)
	}
}

func TestDeleteEndedRefusals(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	id := endedKey(t, db, s, "a", testBefore.Add(-time.Hour), time.Time{})
	assertRefusals(t, db, s.DeleteEnded, testBefore)
	assertKeyStays(t, s, "expired", id, true)
}

func TestDeleteEndedPlan(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	assertPlan(t, db, deleteEnded, "api_keys",
		"MULTI-INDEX OR", "api_keys_expiry (expires_at<?)", "api_keys_revoked (revoked_at<?)")
}
