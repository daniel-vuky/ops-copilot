package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testBefore is the "before" of the retention tests.
var testBefore = testNow.Add(-90 * 24 * time.Hour)

// older is a time retention takes in these tests.
var older = testBefore.Add(-time.Hour)

// addOfKind stores a notification of kind, created at at, with one Chat
// send in each of states, and returns its id.
func addOfKind(t *testing.T, db *platformsqlite.DB, st *Store, kind string, at time.Time, states ...notify.State) int64 {
	t.Helper()
	n := fullNotification
	n.Kind = kind
	id := addNotification(t, db, st, n, at)
	for _, state := range states {
		setState(t, db, st, addSend(t, db, st, id, notify.Chat, nil, at), state)
	}
	return id
}

// setState moves send id to state; queued, its first one, is no change.
func setState(t *testing.T, db *platformsqlite.DB, st *Store, id int64, state notify.State) {
	t.Helper()
	if state == notify.StateQueued {
		return
	}
	if !update(t, db, st, notify.SendUpdate{ID: id, State: state, Attempts: 1, At: testNow}) {
		t.Fatalf("send %d was not updated", id)
	}
}

// rowCount returns the result of a count query on the reader pool.
func rowCount(t *testing.T, db *platformsqlite.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// assertStays checks whether notification id is still stored with its
// sends, or gone with all of them.
func assertStays(t *testing.T, db *platformsqlite.DB, name string, id int64, sends int, want bool) {
	t.Helper()
	rows := 0
	if want {
		rows = 1
	} else {
		sends = 0
	}
	if n := rowCount(t, db, "SELECT count(*) FROM notifications WHERE id = ?", id); n != rows {
		t.Errorf("notification %q: %d rows, want %d", name, n, rows)
	}
	if n := rowCount(t, db, "SELECT count(*) FROM notification_sends WHERE notification_id = ?", id); n != sends {
		t.Errorf("notification %q: %d sends, want %d", name, n, sends)
	}
}

// deleteReports runs DeleteReports in its own Write.
func deleteReports(t *testing.T, db *platformsqlite.DB, st *Store, ids ...int64) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error { return st.DeleteReports(ctx, ids) })
}

// assertDeletesOld runs DeleteOld in its own Write and checks its count.
func assertDeletesOld(t *testing.T, db *platformsqlite.DB, st *Store, limit, want int) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		if n, err := st.DeleteOld(ctx, testBefore, limit); err != nil || n != want {
			t.Errorf("DeleteOld with limit %d = %d, %v, want %d", limit, n, err, want)
		}
		return nil
	})
}

// assertPlan checks that every part is in the plan of query, and that the
// plan neither scans a table nor sorts.
func assertPlan(t *testing.T, db *platformsqlite.DB, query string, args []any, parts ...string) {
	t.Helper()
	plan := queryPlan(t, db, query, args...)
	t.Logf("plan:\n%s", plan)
	for _, part := range parts {
		if !strings.Contains(plan, part) {
			t.Errorf("plan lacks %q:\n%s", part, plan)
		}
	}
	if strings.Contains(plan, "SCAN ") || strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("plan scans or sorts:\n%s", plan)
	}
}

// TestDeleteReports deletes more reports than one statement holds, with
// their sends, and only reports.
func TestDeleteReports(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	const reports = 250
	ids := make([]int64, 0, reports+1)
	mustWrite(t, db, func(ctx context.Context) error {
		n := fullNotification
		n.Kind = notify.KindReport
		for range reports {
			id, err := st.InsertNotification(ctx, n, testNow)
			if err != nil {
				return err
			}
			if _, err := st.InsertSend(ctx, id, notify.Email, []string{"a@example.com"}, testNow); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	unnamed := addOfKind(t, db, st, notify.KindReport, older, notify.StateSent)
	other := addOfKind(t, db, st, notify.KindCVE, older, notify.StateSent)

	deleteReports(t, db, st, append(ids, other)...)

	assertStays(t, db, "report not named", unnamed, 1, true)
	assertStays(t, db, "named, of another kind", other, 1, true)
	if n := rowCount(t, db, "SELECT count(*) FROM notifications"); n != 2 {
		t.Errorf("notifications = %d, want 2", n)
	}
	if n := rowCount(t, db, "SELECT count(*) FROM notification_sends"); n != 2 {
		t.Errorf("sends = %d, want 2", n)
	}
}

func TestDeleteReportsNoIDs(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	id := addOfKind(t, db, st, notify.KindReport, older)
	deleteReports(t, db, st)
	assertStays(t, db, "report", id, 0, true)
}

func TestDeleteReportsOutsideAWrite(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	id := addOfKind(t, db, st, notify.KindReport, older)
	if err := st.DeleteReports(t.Context(), []int64{id}); !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("DeleteReports = %v, want ErrNoWriteTx", err)
	}
	assertStays(t, db, "report", id, 0, true)
}

func TestDeleteReportsPlan(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	assertPlan(t, db, deleteReportsQuery+inList(2), []any{notify.KindReport, 1, 2},
		"SEARCH notifications USING INTEGER PRIMARY KEY (rowid=?)")
}

func TestDeleteOldBoundary(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	past := testBefore.Add(-time.Millisecond)
	notifications := []struct {
		name  string
		kind  string
		at    time.Time
		stays bool
		id    int64
	}{
		{name: "test, 1 ms older", kind: notify.KindTest, at: past},
		{name: "cve, 1 ms older", kind: notify.KindCVE, at: past},
		{name: "queue full, 1 ms older", kind: notify.KindQueueFull, at: past},
		{name: "admin, 1 ms older", kind: notify.KindAdmin, at: past},
		{name: "at before", kind: notify.KindCVE, at: testBefore, stays: true},
		{name: "new", kind: notify.KindCVE, at: testNow, stays: true},
		// A report goes with its investigation, whatever its age.
		{name: "report, 1 ms older", kind: notify.KindReport, at: past, stays: true},
		{name: "report, years older", kind: notify.KindReport, at: past.AddDate(-3, 0, 0), stays: true},
	}
	for i := range notifications {
		n := &notifications[i]
		n.id = addOfKind(t, db, st, n.kind, n.at, notify.StateSent, notify.StateFailed, notify.StateSkipped)
	}
	bare := addOfKind(t, db, st, notify.KindCVE, past) // no channel was configured

	assertDeletesOld(t, db, st, 500, 5)

	for _, n := range notifications {
		assertStays(t, db, n.name, n.id, 3, n.stays)
	}
	assertStays(t, db, "without a send", bare, 0, false)
}

func TestDeleteOldLimit(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	newest := addOfKind(t, db, st, notify.KindCVE, older, notify.StateSent)
	oldest := addOfKind(t, db, st, notify.KindCVE, older.Add(-2*time.Hour), notify.StateSent)
	middle := addOfKind(t, db, st, notify.KindTest, older.Add(-time.Hour), notify.StateSent)

	assertDeletesOld(t, db, st, 2, 2)
	assertStays(t, db, "oldest", oldest, 1, false)
	assertStays(t, db, "middle", middle, 1, false)
	assertStays(t, db, "newest", newest, 1, true)
	assertDeletesOld(t, db, st, 2, 1)
	assertDeletesOld(t, db, st, 2, 0)
}

// TestDeleteOldPassesOverPendingOnes checks that a notification still
// being sent takes no place in a batch, and goes once its sends are final
// (ADR 0032 §7).
func TestDeleteOldPassesOverPendingOnes(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	at := func(hours int) time.Time { return older.Add(-time.Duration(hours) * time.Hour) }
	queued := addOfKind(t, db, st, notify.KindCVE, at(5), notify.StateQueued)
	retrying := addOfKind(t, db, st, notify.KindCVE, at(4), notify.StateRetrying)
	mixed := addOfKind(t, db, st, notify.KindCVE, at(3), notify.StateSent, notify.StateRetrying)
	idle1 := addOfKind(t, db, st, notify.KindCVE, at(2), notify.StateSent)
	idle2 := addOfKind(t, db, st, notify.KindCVE, at(1), notify.StateFailed)

	assertDeletesOld(t, db, st, 2, 2)

	assertStays(t, db, "queued", queued, 1, true)
	assertStays(t, db, "retrying", retrying, 1, true)
	assertStays(t, db, "sent and retrying", mixed, 2, true)
	assertStays(t, db, "idle 1", idle1, 1, false)
	assertStays(t, db, "idle 2", idle2, 1, false)

	if err := exec(t.Context(), db, "UPDATE notification_sends SET state = 'failed', finished_at = ?", testNow); err != nil {
		t.Fatal(err)
	}
	assertDeletesOld(t, db, st, 500, 3)
}

func TestDeleteOldRefusals(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	id := addOfKind(t, db, st, notify.KindCVE, older)
	if n, err := st.DeleteOld(t.Context(), testBefore, 10); !errors.Is(err, store.ErrNoWriteTx) || n != 0 {
		t.Errorf("outside a Write = %d, %v, want ErrNoWriteTx", n, err)
	}
	for _, tc := range []struct {
		name   string
		before time.Time
		limit  int
	}{
		{"zero before", time.Time{}, 10},
		{"limit 0", testBefore, 0},
		// SQLite reads a negative LIMIT as no limit at all.
		{"limit -1", testBefore, -1},
	} {
		mustWrite(t, db, func(ctx context.Context) error {
			if n, err := st.DeleteOld(ctx, tc.before, tc.limit); err == nil || n != 0 {
				t.Errorf("%s = %d, %v, want an error", tc.name, n, err)
			}
			return nil
		})
	}
	assertStays(t, db, "old", id, 0, true)
}

func TestDeleteOldPlan(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	assertPlan(t, db, deleteOldQuery, []any{testBefore, 500},
		"notifications_created (created_at<?)", "notification_sends_notification (notification_id=?)")
}
