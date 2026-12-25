package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testBefore is the "before" of the retention tests.
var testBefore = testNow.Add(-30 * 24 * time.Hour)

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

// assertTokenStays checks whether webhook token id is still stored.
func assertTokenStays(t *testing.T, db *platformsqlite.DB, name string, id int64, want bool) {
	t.Helper()
	var ok bool
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT EXISTS (SELECT 1 FROM webhook_tokens WHERE id = ?)", id).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	if ok != want {
		t.Errorf("token %q present = %v, want %v", name, ok, want)
	}
}

// TestDeleteReplacedBoundary rotates each source once: a rotation sets the
// replaced_at of the token before it. The current tokens are older than
// before too, and stay.
func TestDeleteReplacedBoundary(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	first := testBefore.Add(-60 * 24 * time.Hour)
	older := replace(t, db, s, tokenFor(monitoring.SourceNewRelic, "a", first))
	currentNR := replace(t, db, s, tokenFor(monitoring.SourceNewRelic, "b", testBefore.Add(-time.Millisecond)))
	exact := replace(t, db, s, tokenFor(monitoring.SourceAzure, "c", first))
	currentAzure := replace(t, db, s, tokenFor(monitoring.SourceAzure, "d", testBefore))

	assertDeletes(t, db, s.DeleteReplaced, testBefore, 500, 1)

	assertTokenStays(t, db, "replaced 1 ms older", older, false)
	assertTokenStays(t, db, "replaced at before", exact, true)
	assertTokenStays(t, db, "current New Relic", currentNR, true)
	assertTokenStays(t, db, "current Azure", currentAzure, true)

	// However late the job runs, the current tokens stay.
	assertDeletes(t, db, s.DeleteReplaced, testNow.Add(10*365*24*time.Hour), 500, 1)
	assertTokenStays(t, db, "current New Relic", currentNR, true)
	assertTokenStays(t, db, "current Azure", currentAzure, true)
}

func TestDeleteReplacedLimit(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	// The rows are inserted newest first, so the order of the ids is not
	// the order of replaced_at.
	at := func(hours int) time.Time { return testBefore.Add(-time.Duration(hours) * time.Hour) }
	ids := map[string]int64{}
	for i, name := range []string{"newest", "middle", "oldest"} {
		id := replace(t, db, s, tokenFor(monitoring.SourceAzure, name, at(100)))
		if err := execSQL(t, db, "UPDATE webhook_tokens SET replaced_at = ? WHERE id = ?", at(i+1), id); err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}

	assertDeletes(t, db, s.DeleteReplaced, testBefore, 2, 2)
	assertTokenStays(t, db, "oldest", ids["oldest"], false)
	assertTokenStays(t, db, "middle", ids["middle"], false)
	assertTokenStays(t, db, "newest", ids["newest"], true)
	assertDeletes(t, db, s.DeleteReplaced, testBefore, 2, 1)
	assertDeletes(t, db, s.DeleteReplaced, testBefore, 2, 0)
}

func TestDeleteReplacedRefusals(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	id := replace(t, db, s, tokenFor(monitoring.SourceAzure, "a", testBefore.Add(-2*time.Hour)))
	replace(t, db, s, tokenFor(monitoring.SourceAzure, "b", testBefore.Add(-time.Hour)))
	assertRefusals(t, db, s.DeleteReplaced, testBefore)
	assertTokenStays(t, db, "replaced", id, true)
}

func TestDeleteReplacedPlan(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	assertPlan(t, db, deleteReplaced, "webhook_tokens", "webhook_tokens_replaced (replaced_at<?)")
}
