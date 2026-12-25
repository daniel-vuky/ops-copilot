package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	notifysqlite "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/sqlite"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// resender is the member who resends a report in these tests.
const resender = "member@example.com"

// deliveryRow is one stored delivery, its times in Unix ms.
type deliveryRow struct {
	runID          int64
	notificationID sql.NullInt64
	requestedBy    sql.NullString
	createdAt      int64
}

// addNotification stores a report notification without a send and returns
// its id.
func addNotification(t *testing.T, db *platformsqlite.DB) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = notifysqlite.NewStore(db).InsertNotification(ctx, notify.Notification{
			Kind: notify.KindReport, Title: "Report: High error rate on checkout", Summary: "A summary.",
		}, t0)
		return err
	})
	return id
}

// addSend stores a send of notification id on ch in state.
func addSend(t *testing.T, db *platformsqlite.DB, id int64, ch notify.Channel, state notify.State) {
	t.Helper()
	sends := notifysqlite.NewStore(db)
	mustWrite(t, db, func(ctx context.Context) error {
		sendID, err := sends.InsertSend(ctx, id, ch, nil, t0)
		if err != nil || state == notify.StateQueued {
			return err
		}
		ok, err := sends.UpdateSend(ctx, notify.SendUpdate{ID: sendID, State: state, Attempts: 1, At: t0})
		if err == nil && !ok {
			err = errors.New("the send was not updated")
		}
		return err
	})
}

// tryDelivery runs InsertDelivery in its own Write and returns its error.
func tryDelivery(t *testing.T, db *platformsqlite.DB, s *Store, d investigations.NewDelivery) error {
	t.Helper()
	return db.Write(t.Context(), func(ctx context.Context) error {
		return s.InsertDelivery(ctx, d)
	})
}

// addDelivery stores a delivery of run runID with notification
// notificationID, made at t0; requestedBy "" is the automatic one.
func addDelivery(t *testing.T, db *platformsqlite.DB, s *Store, runID, notificationID int64, requestedBy string) {
	t.Helper()
	d := investigations.NewDelivery{RunID: runID, NotificationID: notificationID, RequestedBy: requestedBy, At: t0}
	if err := tryDelivery(t, db, s, d); err != nil {
		t.Fatalf("InsertDelivery(%+v): %v", d, err)
	}
}

// deliveries returns the stored deliveries of run runID in insert order.
func deliveries(t *testing.T, db *platformsqlite.DB, runID int64) []deliveryRow {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), `SELECT run_id, notification_id, requested_by, created_at
		FROM investigation_deliveries WHERE run_id = ? ORDER BY id`, runID)
	if err != nil {
		t.Fatalf("read deliveries: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []deliveryRow
	for rows.Next() {
		var r deliveryRow
		if err := rows.Scan(&r.runID, &r.notificationID, &r.requestedBy, &r.createdAt); err != nil {
			t.Fatalf("scan delivery: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read deliveries: %v", err)
	}
	return out
}

// pending returns SendPending of run runID.
func pending(t *testing.T, s *Store, runID int64) bool {
	t.Helper()
	ok, err := s.SendPending(t.Context(), runID)
	if err != nil {
		t.Fatalf("SendPending(%d): %v", runID, err)
	}
	return ok
}

func TestInsertDelivery(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	run := insertRun(t, db, s, alertRun(inv, ev))
	// Notifications the runs do not use, so a swapped id shows.
	for range 3 {
		addNotification(t, db)
	}
	first, second, third := addNotification(t, db), addNotification(t, db), addNotification(t, db)

	addDelivery(t, db, s, run.ID, first, "")
	for i, id := range []int64{second, third} {
		err := tryDelivery(t, db, s, investigations.NewDelivery{
			RunID: run.ID, NotificationID: id, RequestedBy: resender, At: t0.Add(time.Duration(i+1) * time.Minute),
		})
		if err != nil {
			t.Fatalf("resend %d: %v", i+1, err)
		}
	}
	by := sql.NullString{String: resender, Valid: true}
	want := []deliveryRow{
		{run.ID, sql.NullInt64{Int64: first, Valid: true}, sql.NullString{}, t0.UnixMilli()},
		{run.ID, sql.NullInt64{Int64: second, Valid: true}, by, t0.Add(time.Minute).UnixMilli()},
		{run.ID, sql.NullInt64{Int64: third, Valid: true}, by, t0.Add(2 * time.Minute).UnixMilli()},
	}
	if got := deliveries(t, db, run.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("deliveries = %+v, want %+v", got, want)
	}

	valid := investigations.NewDelivery{RunID: run.ID, NotificationID: first, RequestedBy: resender, At: t0}
	for _, tc := range []struct {
		name string
		edit func(d *investigations.NewDelivery)
	}{
		{"second automatic delivery", func(d *investigations.NewDelivery) { d.RequestedBy = "" }},
		{"unknown run", func(d *investigations.NewDelivery) { d.RunID += 1000 }},
		{"unknown notification", func(d *investigations.NewDelivery) { d.NotificationID += 1000 }},
		{"no run", func(d *investigations.NewDelivery) { d.RunID = 0 }},
		{"negative run", func(d *investigations.NewDelivery) { d.RunID = -1 }},
		{"no notification", func(d *investigations.NewDelivery) { d.NotificationID = 0 }},
		{"negative notification", func(d *investigations.NewDelivery) { d.NotificationID = -1 }},
		{"zero time", func(d *investigations.NewDelivery) { d.At = time.Time{} }},
		{"NUL in requested_by", func(d *investigations.NewDelivery) { d.RequestedBy += "\x00" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := valid
			tc.edit(&d)
			err := tryDelivery(t, db, s, d)
			if err == nil {
				t.Fatal("InsertDelivery = nil, want an error")
			}
			if strings.Contains(err.Error(), resender) {
				t.Errorf("error %q holds the email", err)
			}
		})
	}
	if got := deliveries(t, db, run.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("deliveries after refused inserts = %+v, want %+v", got, want)
	}
}

func TestDeliveryNeedsWriteTx(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	run := insertRun(t, db, s, alertRun(inv, ev))
	d := investigations.NewDelivery{RunID: run.ID, NotificationID: addNotification(t, db), At: t0}

	if err := s.InsertDelivery(t.Context(), d); !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("InsertDelivery outside a Write: %v, want ErrNoWriteTx", err)
	}
	if got := deliveries(t, db, run.ID); len(got) != 0 {
		t.Errorf("deliveries = %+v, want none", got)
	}
}

func TestDeliveryForeignKeys(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	other, otherEv := openInv(t, db, s, "b")
	run := insertRun(t, db, s, alertRun(inv, ev))
	kept := insertRun(t, db, s, alertRun(other, otherEv))
	gone, left := addNotification(t, db), addNotification(t, db)
	addDelivery(t, db, s, run.ID, gone, resender)
	addDelivery(t, db, s, kept.ID, left, "")

	if err := exec(t, db, "DELETE FROM notifications WHERE id = ?", gone); err != nil {
		t.Fatalf("delete notification: %v", err)
	}
	want := []deliveryRow{{
		runID: run.ID, requestedBy: sql.NullString{String: resender, Valid: true}, createdAt: t0.UnixMilli(),
	}}
	if got := deliveries(t, db, run.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("deliveries after the notification's delete = %+v, want %+v", got, want)
	}

	if err := exec(t, db, "DELETE FROM investigations WHERE id = ?", inv); err != nil {
		t.Fatalf("delete investigation: %v", err)
	}
	if got := deliveries(t, db, run.ID); len(got) != 0 {
		t.Errorf("deliveries after the investigation's delete = %+v, want none", got)
	}
	want = []deliveryRow{{
		runID: kept.ID, notificationID: sql.NullInt64{Int64: left, Valid: true}, createdAt: t0.UnixMilli(),
	}}
	if got := deliveries(t, db, kept.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("the other investigation's deliveries = %+v, want %+v", got, want)
	}
}

func TestLatestFinishedRun(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)

	type storedRun struct {
		state   investigations.RunState
		reason  investigations.EndReason
		summary string // "" stores NULL
	}
	// addStored inserts runs of investigation invID, numbered from 1.
	addStored := func(t *testing.T, invID, eventID int64, runs []storedRun) {
		t.Helper()
		mustWrite(t, db, func(ctx context.Context) error {
			for i, r := range runs {
				var finished any
				if r.state.Final() {
					finished = t0.UnixMilli()
				}
				if _, err := insertRow(ctx, db, `INSERT INTO investigation_runs
					(investigation_id, number, alert_event_id, origin, state, end_reason, created_at, finished_at, summary)
					VALUES (?, ?, ?, 'alert', ?, ?, ?, ?, ?)`, invID, i+1, eventID, string(r.state),
					nullText(string(r.reason)), t0.UnixMilli(), finished, nullText(r.summary)); err != nil {
					return err
				}
			}
			return nil
		})
	}
	reported := storedRun{investigations.RunReported, "", "The first report."}

	for _, tc := range []struct {
		name string
		runs []storedRun
		want int // the run's number; 0 for none
	}{
		{"no run", nil, 0},
		{"reported", []storedRun{reported}, 1},
		{"the later of two reported", []storedRun{reported, reported}, 2},
		{"failed without a summary", []storedRun{
			reported, {investigations.RunFailed, investigations.ReasonInvestigatorFailed, ""},
		}, 1},
		{"failed with a budget summary", []storedRun{
			reported, {investigations.RunFailed, investigations.ReasonBudgetTokens, "The run reached its budget."},
		}, 2},
		{"stopped with a summary", []storedRun{reported, {investigations.RunStopped, "", "A partial one."}}, 2},
		{"stopped without a summary", []storedRun{reported, {investigations.RunStopped, "", ""}}, 1},
		{"skipped", []storedRun{reported, {investigations.RunSkipped, investigations.ReasonQueueFull, "A stray one."}}, 1},
		{"queued", []storedRun{reported, {investigations.RunQueued, "", "A provisional one."}}, 1},
		{"investigating", []storedRun{reported, {investigations.RunInvestigating, "", "A provisional one."}}, 1},
		{"none with a summary", []storedRun{
			{investigations.RunFailed, investigations.ReasonInvestigatorOff, ""},
			{investigations.RunSkipped, investigations.ReasonQueueFull, ""},
			{investigations.RunInvestigating, "", "A provisional one."},
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv, ev := openInv(t, db, s, tc.name)
			other, otherEv := openInv(t, db, s, tc.name+" other")
			addStored(t, inv, ev, tc.runs)
			// Higher numbers and higher ids, of another investigation.
			addStored(t, other, otherEv, []storedRun{reported, reported, reported, reported})

			got, ok, err := s.LatestFinishedRun(t.Context(), inv)
			if err != nil {
				t.Fatalf("LatestFinishedRun: %v", err)
			}
			if tc.want == 0 {
				if ok || !reflect.DeepEqual(got, investigations.Run{}) {
					t.Errorf("LatestFinishedRun = %+v, %v, want none", got, ok)
				}
				return
			}
			want, found, err := s.RunByNumber(t.Context(), inv, tc.want)
			if err != nil || !found {
				t.Fatalf("RunByNumber(%d) = %v, %v", tc.want, found, err)
			}
			if !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("LatestFinishedRun = %+v, %v, want run %d %+v", got, ok, tc.want, want)
			}
		})
	}
}

func TestSendPending(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	newRun := func(t *testing.T) int64 {
		t.Helper()
		return insertRun(t, db, s, alertRun(inv, ev)).ID
	}
	// Another run's pending send never counts.
	busy, busyNotification := newRun(t), addNotification(t, db)
	addSend(t, db, busyNotification, notify.Email, notify.StateQueued)
	addDelivery(t, db, s, busy, busyNotification, "")

	for _, tc := range []struct {
		state notify.State
		want  bool
	}{
		{notify.StateQueued, true},
		{notify.StateRetrying, true},
		{notify.StateSent, false},
		{notify.StateFailed, false},
		{notify.StateSkipped, false},
	} {
		for ch, other := range map[notify.Channel]notify.Channel{
			notify.Email: notify.Chat,
			notify.Chat:  notify.Email,
		} {
			t.Run(string(ch)+" "+string(tc.state), func(t *testing.T) {
				run, n := newRun(t), addNotification(t, db)
				addSend(t, db, n, ch, tc.state)
				addSend(t, db, n, other, notify.StateSent)
				addDelivery(t, db, s, run, n, "")
				if got := pending(t, s, run); got != tc.want {
					t.Errorf("SendPending = %v, want %v", got, tc.want)
				}
			})
		}
	}

	t.Run("no delivery", func(t *testing.T) {
		if pending(t, s, newRun(t)) {
			t.Error("SendPending = true, want false")
		}
	})
	t.Run("a delivery with no send", func(t *testing.T) {
		run := newRun(t)
		addDelivery(t, db, s, run, addNotification(t, db), "")
		if pending(t, s, run) {
			t.Error("SendPending = true, want false")
		}
	})
	t.Run("only the latest delivery", func(t *testing.T) {
		run, first, second := newRun(t), addNotification(t, db), addNotification(t, db)
		addSend(t, db, first, notify.Chat, notify.StateRetrying)
		addSend(t, db, second, notify.Chat, notify.StateSent)
		addDelivery(t, db, s, run, first, "")
		addDelivery(t, db, s, run, second, resender)
		if pending(t, s, run) {
			t.Error("SendPending with an earlier delivery retrying = true, want false")
		}

		third := addNotification(t, db)
		addSend(t, db, third, notify.Chat, notify.StateQueued)
		addDelivery(t, db, s, run, third, resender)
		if !pending(t, s, run) {
			t.Error("SendPending with the latest delivery queued = false, want true")
		}

		// The latest delivery stays the latest once its notification is
		// gone, so the earlier retrying one still does not count.
		if err := exec(t, db, "DELETE FROM notifications WHERE id = ?", third); err != nil {
			t.Fatalf("delete notification: %v", err)
		}
		if pending(t, s, run) {
			t.Error("SendPending with the latest notification gone = true, want false")
		}
	})
	t.Run("inside a Write", func(t *testing.T) {
		run, n := newRun(t), addNotification(t, db)
		addSend(t, db, n, notify.Email, notify.StateQueued)
		mustWrite(t, db, func(ctx context.Context) error {
			if err := s.InsertDelivery(ctx, investigations.NewDelivery{RunID: run, NotificationID: n, At: t0}); err != nil {
				return err
			}
			ok, err := s.SendPending(ctx, run)
			if err == nil && !ok {
				t.Error("SendPending = false, want it to see the Write's own delivery")
			}
			return err
		})
	})
}

func TestDeliveryQueryPlans(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	for _, tc := range []struct {
		name    string
		query   string
		indexes []string
	}{
		{"latest finished run", latestFinishedRunSQL, []string{"investigation_runs_number"}},
		{"send pending", sendPendingSQL, []string{"investigation_deliveries_run", "notification_sends_notification"}},
	} {
		plan := queryPlan(t, s, tc.query, 1)
		t.Logf("%s:\n%s", tc.name, strings.Join(plan, "\n"))
		for _, index := range tc.indexes {
			if !planHas(plan, "SEARCH ", index) {
				t.Errorf("%s: plan = %q, want a search of %s", tc.name, plan, index)
			}
		}
		for _, line := range plan {
			// The one row of a SELECT with no FROM reads no table.
			if strings.Contains(line, "TEMP B-TREE") ||
				(strings.Contains(line, "SCAN ") && line != "SCAN CONSTANT ROW") {
				t.Errorf("%s: plan = %q, want no scan and no sort", tc.name, plan)
			}
		}
	}
}
