package sqlite

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testBefore is the "before" of the retention tests.
var testBefore = t0.Add(-90 * 24 * time.Hour)

// older is a time retention takes in these tests.
var older = testBefore.Add(-time.Hour)

// openAt opens investigation name with a firing first event, both at at,
// and returns its id and the event's.
func openAt(t *testing.T, db *platformsqlite.DB, s *Store, name string, at time.Time) (id, eventID int64) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, eventID, err = s.Open(ctx, newInvestigation(name, at), firing(at))
		return err
	})
	return id, eventID
}

// endRun ends run id as reported.
func endRun(t *testing.T, db *platformsqlite.DB, s *Store, id int64) {
	t.Helper()
	if !finish(t, db, s, id, investigations.Finish{State: investigations.RunReported, At: t0}) {
		t.Fatalf("run %d did not end", id)
	}
}

// endedRun stores a run of event eventID that ended, and returns its id.
func endedRun(t *testing.T, db *platformsqlite.DB, s *Store, invID, eventID int64) int64 {
	t.Helper()
	id := insertRun(t, db, s, alertRun(invID, eventID)).ID
	endRun(t, db, s, id)
	return id
}

// oldInvestigations runs OldInvestigations in its own Write.
func oldInvestigations(t *testing.T, db *platformsqlite.DB, s *Store, limit int) []int64 {
	t.Helper()
	var ids []int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		ids, err = s.OldInvestigations(ctx, testBefore, limit)
		return err
	})
	return ids
}

// assertOld checks the ids OldInvestigations returns, in order.
func assertOld(t *testing.T, db *platformsqlite.DB, s *Store, limit int, want ...int64) {
	t.Helper()
	if got := oldInvestigations(t, db, s, limit); !slices.Equal(got, want) {
		t.Errorf("OldInvestigations with limit %d = %v, want %v", limit, got, want)
	}
}

// reportNotifications runs ReportNotifications in its own Write and
// returns the ids sorted.
func reportNotifications(t *testing.T, db *platformsqlite.DB, s *Store, ids ...int64) []int64 {
	t.Helper()
	var out []int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		out, err = s.ReportNotifications(ctx, ids)
		return err
	})
	slices.Sort(out)
	return out
}

// deleteInvestigations runs DeleteInvestigations in its own Write.
func deleteInvestigations(t *testing.T, db *platformsqlite.DB, s *Store, ids ...int64) int {
	t.Helper()
	var n int
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		n, err = s.DeleteInvestigations(ctx, ids)
		return err
	})
	return n
}

// clearPayloads runs ClearPayloads in its own Write.
func clearPayloads(t *testing.T, db *platformsqlite.DB, s *Store, limit int) int {
	t.Helper()
	var n int
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		n, err = s.ClearPayloads(ctx, testBefore, limit)
		return err
	})
	return n
}

// assertPayload checks whether event id is stored with a payload.
func assertPayload(t *testing.T, db *platformsqlite.DB, name string, id int64, want bool) {
	t.Helper()
	if n := count(t, db, "SELECT count(*) FROM alert_events WHERE id = ?", id); n != 1 {
		t.Errorf("event %q: %d rows, want 1", name, n)
	}
	n := count(t, db, "SELECT count(*) FROM alert_events WHERE id = ? AND payload IS NOT NULL", id)
	if (n == 1) != want {
		t.Errorf("event %q has a payload = %v, want %v", name, n == 1, want)
	}
}

// assertRefusals checks that fn, which returns how many rows it took,
// fails outside a Write, without a before and with a limit below 1.
func assertRefusals(t *testing.T, db *platformsqlite.DB, fn func(ctx context.Context, before time.Time, limit int) (int, error)) {
	t.Helper()
	if n, err := fn(t.Context(), testBefore, 10); !errors.Is(err, store.ErrNoWriteTx) || n != 0 {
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
			if n, err := fn(ctx, tc.before, tc.limit); err == nil || n != 0 {
				t.Errorf("%s = %d, %v, want an error", tc.name, n, err)
			}
			return nil
		})
	}
}

// assertSearches checks that the plan of query searches each of indexes
// and neither scans a table nor sorts.
func assertSearches(t *testing.T, s *Store, query string, args []any, indexes ...string) {
	t.Helper()
	plan := queryPlan(t, s, query, args...)
	t.Logf("plan:\n%s", strings.Join(plan, "\n"))
	for _, index := range indexes {
		if !planHas(plan, "SEARCH ", index) {
			t.Errorf("plan = %q, want a search of %s", plan, index)
		}
	}
	for _, line := range plan {
		if strings.Contains(line, "SCAN ") || strings.Contains(line, "TEMP B-TREE") {
			t.Errorf("plan = %q, want no scan and no sort", plan)
		}
	}
}

func TestOldInvestigationsBoundary(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	openAt(t, db, s, "at before", testBefore)
	past, _ := openAt(t, db, s, "1 ms older", testBefore.Add(-time.Millisecond))
	assertOld(t, db, s, 10, past)
}

// TestOldInvestigationsLimit checks the order: opened_at, then id.
func TestOldInvestigationsLimit(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	newest, _ := openAt(t, db, s, "newest", older)
	tie1, _ := openAt(t, db, s, "tie 1", older.Add(-time.Hour))
	tie2, _ := openAt(t, db, s, "tie 2", older.Add(-time.Hour))
	oldest, _ := openAt(t, db, s, "oldest", older.Add(-2*time.Hour))
	assertOld(t, db, s, 2, oldest, tie1)
	assertOld(t, db, s, 10, oldest, tie1, tie2, newest)
}

// TestOldInvestigationsPassOverBusyOnes checks that a busy investigation
// takes no place in a batch, and is taken once it is idle (ADR 0032 §6
// and §7).
func TestOldInvestigationsPassOverBusyOnes(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)

	queued, queuedEvent := openAt(t, db, s, "queued", older.Add(-5*time.Hour))
	queuedRun := insertRun(t, db, s, alertRun(queued, queuedEvent)).ID

	working, workingEvent := openAt(t, db, s, "investigating", older.Add(-4*time.Hour))
	endedRun(t, db, s, working, workingEvent)
	workingRun := insertRun(t, db, s, alertRun(working, workingEvent)).ID
	start(t, db, s, workingRun, t0)

	// The pending send is of the earlier run; the latest one's is final.
	sending, sendingEvent := openAt(t, db, s, "sending", older.Add(-3*time.Hour))
	pendingNote, sentNote := addNotification(t, db), addNotification(t, db)
	addSend(t, db, pendingNote, notify.Email, notify.StateSent)
	addSend(t, db, pendingNote, notify.Chat, notify.StateRetrying)
	addSend(t, db, sentNote, notify.Chat, notify.StateSent)
	addDelivery(t, db, s, endedRun(t, db, s, sending, sendingEvent), pendingNote, "")
	addDelivery(t, db, s, endedRun(t, db, s, sending, sendingEvent), sentNote, "")

	idle1, idleEvent := openAt(t, db, s, "idle 1", older.Add(-2*time.Hour))
	failedNote := addNotification(t, db)
	addSend(t, db, failedNote, notify.Chat, notify.StateFailed)
	addSend(t, db, failedNote, notify.Email, notify.StateSkipped)
	addDelivery(t, db, s, endedRun(t, db, s, idle1, idleEvent), failedNote, "")
	idle2, _ := openAt(t, db, s, "idle 2", older.Add(-time.Hour))

	assertOld(t, db, s, 2, idle1, idle2)

	endRun(t, db, s, queuedRun)
	assertOld(t, db, s, 10, queued, idle1, idle2)
	endRun(t, db, s, workingRun)
	assertOld(t, db, s, 10, queued, working, idle1, idle2)
	// A queued send counts as a retrying one does.
	setSends := func(state notify.State, finished any) {
		t.Helper()
		err := exec(t, db, "UPDATE notification_sends SET state = ?, finished_at = ? WHERE notification_id = ? AND channel = 'chat'",
			string(state), finished, pendingNote)
		if err != nil {
			t.Fatal(err)
		}
	}
	setSends(notify.StateQueued, nil)
	assertOld(t, db, s, 10, queued, working, idle1, idle2)
	setSends(notify.StateSent, t0)
	assertOld(t, db, s, 10, queued, working, sending, idle1, idle2)
}

// TestOldInvestigationsAgeIsOpenedAt checks that a run again does not
// extend an investigation (ADR 0032 §6).
func TestOldInvestigationsAgeIsOpenedAt(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	inv, event := openAt(t, db, s, "a", older)
	attach(t, db, s, inv, firing(t0))
	endedRun(t, db, s, inv, event) // created and ended at t0
	assertOld(t, db, s, 10, inv)
}

func TestOldInvestigationsRefusals(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	openAt(t, db, s, "a", older)
	assertRefusals(t, db, func(ctx context.Context, before time.Time, limit int) (int, error) {
		ids, err := s.OldInvestigations(ctx, before, limit)
		return len(ids), err
	})
}

func TestOldInvestigationsPlan(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	assertSearches(t, s, oldInvestigationsSQL, []any{testBefore, 10},
		"investigations_opened (opened_at<?)", "investigation_runs_number (investigation_id=?)",
		"investigation_deliveries_run (run_id=?)", "notification_sends_notification (notification_id=?)")
}

func TestReportNotifications(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	// Notifications no delivery names, so a swapped id shows.
	for range 5 {
		addNotification(t, db)
	}
	a, aEvent := openAt(t, db, s, "a", older)
	b, bEvent := openAt(t, db, s, "b", older)
	other, otherEvent := openAt(t, db, s, "other", older)
	bare, _ := openAt(t, db, s, "no run", older)

	var want []int64
	deliver := func(runID int64, requestedBy string) int64 {
		t.Helper()
		id := addNotification(t, db)
		addDelivery(t, db, s, runID, id, requestedBy)
		return id
	}
	run1, run2 := endedRun(t, db, s, a, aEvent), endedRun(t, db, s, a, aEvent)
	want = append(want, deliver(run1, ""), deliver(run1, resender), deliver(run2, ""))
	want = append(want, deliver(endedRun(t, db, s, b, bEvent), ""))
	deliver(endedRun(t, db, s, other, otherEvent), "")
	// A delivery outlives its notification with a NULL id.
	gone := deliver(run2, resender)
	if err := exec(t, db, "DELETE FROM notifications WHERE id = ?", gone); err != nil {
		t.Fatal(err)
	}

	if got := reportNotifications(t, db, s, a, b, bare); !slices.Equal(got, want) {
		t.Errorf("ReportNotifications = %v, want %v", got, want)
	}
	// b is past the ids of the first statement, behind ones not stored.
	long := []int64{a}
	for i := range idsPerStatement {
		long = append(long, bare+1000+int64(i))
	}
	if got := reportNotifications(t, db, s, append(long, b)...); !slices.Equal(got, want) {
		t.Errorf("ReportNotifications of %d ids = %v, want %v", len(long)+1, got, want)
	}
	if got := reportNotifications(t, db, s, bare); len(got) != 0 {
		t.Errorf("ReportNotifications without a delivery = %v, want none", got)
	}
	if got := reportNotifications(t, db, s); len(got) != 0 {
		t.Errorf("ReportNotifications of no investigation = %v, want none", got)
	}
	if got, err := s.ReportNotifications(t.Context(), []int64{a}); !errors.Is(err, store.ErrNoWriteTx) || got != nil {
		t.Errorf("outside a Write = %v, %v, want ErrNoWriteTx", got, err)
	}
}

func TestReportNotificationsPlan(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	assertSearches(t, s, reportNotificationsSQL+inList(2), []any{1, 2},
		"investigation_runs_number (investigation_id=?)", "investigation_deliveries_run (run_id=?)")
}

// TestDeleteInvestigationsCascade checks what goes with an investigation,
// uncounted, and that another keeps its own.
func TestDeleteInvestigationsCascade(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	gone := make([]int64, 0, 2)
	var goneRuns []int64
	fill := func(name string) (invID, runID int64) {
		t.Helper()
		inv, event := openAt(t, db, s, name, older)
		attach(t, db, s, inv, firing(older))
		run := insertRun(t, db, s, alertRun(inv, event)).ID
		start(t, db, s, run, t0)
		record(t, db, s, run, investigations.RunUpdate{
			Steps: []investigations.StoredStep{step("1", 0), step("2", 0)},
		})
		endRun(t, db, s, run)
		addDelivery(t, db, s, run, addNotification(t, db), "")
		return inv, run
	}
	for _, name := range []string{"a", "b"} {
		inv, run := fill(name)
		gone, goneRuns = append(gone, inv), append(goneRuns, run)
	}
	kept, keptRun := fill("kept")

	if n := deleteInvestigations(t, db, s, gone...); n != 2 {
		t.Errorf("DeleteInvestigations = %d, want 2", n)
	}

	for _, tc := range []struct {
		table, column string
		gone          []int64
		kept          int64
		want          int
	}{
		{"investigations", "id", gone, kept, 1},
		{"alert_events", "investigation_id", gone, kept, 2},
		{"investigation_runs", "investigation_id", gone, kept, 1},
		{"investigation_steps", "run_id", goneRuns, keptRun, 2},
		{"investigation_deliveries", "run_id", goneRuns, keptRun, 1},
	} {
		query := "SELECT count(*) FROM " + tc.table + " WHERE " + tc.column + " = ?" //nolint:gosec // G202: constants of this test
		for _, id := range tc.gone {
			if n := count(t, db, query, id); n != 0 {
				t.Errorf("%s of a deleted investigation = %d, want 0", tc.table, n)
			}
		}
		if n := count(t, db, query, tc.kept); n != tc.want {
			t.Errorf("%s of the kept investigation = %d, want %d", tc.table, n, tc.want)
		}
	}
	if n := count(t, db, "SELECT count(*) FROM pragma_foreign_key_check"); n != 0 {
		t.Errorf("foreign_key_check has %d rows, want 0", n)
	}
	// The notifications are DeleteReports' to delete.
	if n := count(t, db, "SELECT count(*) FROM notifications"); n != 3 {
		t.Errorf("notifications = %d, want 3", n)
	}
}

// TestDeleteInvestigationsIDs checks the ends of the id list: none, one
// that is not stored, and more than one statement holds.
func TestDeleteInvestigationsIDs(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	ids := make([]int64, 0, idsPerStatement+5)
	mustWrite(t, db, func(ctx context.Context) error {
		for i := range cap(ids) {
			id, _, err := s.Open(ctx, newInvestigation(fmt.Sprint(i), older), firing(older))
			if err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return nil
	})
	if n := deleteInvestigations(t, db, s); n != 0 {
		t.Errorf("DeleteInvestigations of no id = %d, want 0", n)
	}
	if n := deleteInvestigations(t, db, s, ids[len(ids)-1]+1000); n != 0 {
		t.Errorf("DeleteInvestigations of an unknown id = %d, want 0", n)
	}
	if n, err := s.DeleteInvestigations(t.Context(), ids); !errors.Is(err, store.ErrNoWriteTx) || n != 0 {
		t.Errorf("outside a Write = %d, %v, want ErrNoWriteTx", n, err)
	}
	if n := count(t, db, "SELECT count(*) FROM investigations"); n != len(ids) {
		t.Errorf("investigations = %d, want all %d", n, len(ids))
	}
	if n := deleteInvestigations(t, db, s, ids...); n != len(ids) {
		t.Errorf("DeleteInvestigations = %d, want %d", n, len(ids))
	}
	if n := count(t, db, "SELECT count(*) FROM investigations"); n != 0 {
		t.Errorf("investigations left = %d, want 0", n)
	}
}

func TestDeleteInvestigationsPlan(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	assertSearches(t, s, deleteInvestigationsSQL+inList(2), []any{1, 2}, "INTEGER PRIMARY KEY (rowid=?)")
}

func TestClearPayloadsBoundary(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	inv, past := openAt(t, db, s, "a", testBefore.Add(-time.Millisecond))
	attach(t, db, s, inv, firing(testBefore))
	attach(t, db, s, inv, firing(t0))
	events := eventIDs(t, db, inv)
	run := insertRun(t, db, s, alertRun(inv, past)) // names the event
	const columns = `SELECT count(*) FROM alert_events WHERE id = ? AND investigation_id = ?
		AND state = 'firing' AND severity = 'high' AND received_at = ?`

	if n := clearPayloads(t, db, s, 50); n != 1 {
		t.Errorf("ClearPayloads = %d, want 1", n)
	}

	assertPayload(t, db, "1 ms older", past, false)
	assertPayload(t, db, "at before", events[1], true)
	assertPayload(t, db, "new", events[2], true)
	if n := count(t, db, columns, past, inv, testBefore.Add(-time.Millisecond).UnixMilli()); n != 1 {
		t.Error("the other columns of the cleared event changed")
	}
	if got := mustRun(t, s, run.ID); got.AlertEventID != past {
		t.Errorf("the run names event %d, want %d", got.AlertEventID, past)
	}
	if n := clearPayloads(t, db, s, 50); n != 0 {
		t.Errorf("ClearPayloads again = %d, want 0", n)
	}
}

// TestClearPayloadsLimit checks that the oldest go first and that an
// event without a payload takes no place in a batch.
func TestClearPayloadsLimit(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	bare := firing(older.Add(-9 * time.Hour))
	bare.Payload = nil
	open(t, db, s, newInvestigation("bare", bare.At), bare)
	_, newest := openAt(t, db, s, "newest", older)
	_, oldest := openAt(t, db, s, "oldest", older.Add(-2*time.Hour))
	_, middle := openAt(t, db, s, "middle", older.Add(-time.Hour))

	if n := clearPayloads(t, db, s, 2); n != 2 {
		t.Errorf("ClearPayloads = %d, want 2", n)
	}
	assertPayload(t, db, "oldest", oldest, false)
	assertPayload(t, db, "middle", middle, false)
	assertPayload(t, db, "newest", newest, true)
	for _, want := range []int{1, 0} {
		if n := clearPayloads(t, db, s, 2); n != want {
			t.Errorf("ClearPayloads = %d, want %d", n, want)
		}
	}
}

// TestClearPayloadsKeepsTheBound checks that a cleared payload does not
// make room for a new one: the bound counts rows (ADR 0015 §3).
func TestClearPayloadsKeepsTheBound(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	inv, first := openAt(t, db, s, "a", older)
	mustWrite(t, db, func(ctx context.Context) error {
		for range investigations.MaxStoredPayloads - 1 {
			if err := s.Attach(ctx, inv, firing(t0)); err != nil {
				return err
			}
		}
		return nil
	})

	if n := clearPayloads(t, db, s, 50); n != 1 {
		t.Errorf("ClearPayloads = %d, want 1", n)
	}
	assertPayload(t, db, "first", first, false)

	attach(t, db, s, inv, firing(t0))
	events := eventIDs(t, db, inv)
	if len(events) != investigations.MaxStoredPayloads+1 {
		t.Fatalf("events = %d, want %d", len(events), investigations.MaxStoredPayloads+1)
	}
	assertPayload(t, db, "past the bound", events[len(events)-1], false)
}

func TestClearPayloadsRefusals(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	_, event := openAt(t, db, s, "a", older)
	assertRefusals(t, db, s.ClearPayloads)
	assertPayload(t, db, "a", event, true)
}

func TestClearPayloadsPlan(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	assertSearches(t, s, clearPayloadsSQL, []any{testBefore, 50}, "alert_events_payload_received (received_at<?)")
}
