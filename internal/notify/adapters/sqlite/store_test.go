package sqlite

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var testNow = time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)

// openStore opens a database with the embedded migrations in a temp dir
// and returns it with a store on it.
func openStore(t *testing.T) (*platformsqlite.DB, *Store) {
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
	return db, NewStore(db)
}

// mustWrite runs fn in its own Write and fails the test on error.
func mustWrite(t *testing.T, db *platformsqlite.DB, fn func(ctx context.Context) error) {
	t.Helper()
	if err := db.Write(t.Context(), fn); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// exec runs one statement in its own Write.
func exec(ctx context.Context, db *platformsqlite.DB, query string, args ...any) error {
	return db.Write(ctx, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
}

// fullNotification has every field set.
var fullNotification = notify.Notification{
	Kind:      notify.KindTest,
	Title:     "Disk almost full",
	Severity:  "high",
	Project:   "Billing",
	Summary:   "The disk of the billing host is 95% full.",
	LinkPath:  "/investigations/7",
	CreatedBy: "admin@example.com",
}

// addNotification stores n at at and returns its id.
func addNotification(t *testing.T, db *platformsqlite.DB, st *Store, n notify.Notification, at time.Time) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = st.InsertNotification(ctx, n, at)
		return err
	})
	return id
}

// addSend stores a queued send of nid on ch to recipients and returns its
// id.
func addSend(t *testing.T, db *platformsqlite.DB, st *Store, nid int64, ch notify.Channel, recipients []string,
	at time.Time,
) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = st.InsertSend(ctx, nid, ch, recipients, at)
		return err
	})
	return id
}

// update applies u in its own Write and returns whether it changed the
// row.
func update(t *testing.T, db *platformsqlite.DB, st *Store, u notify.SendUpdate) bool {
	t.Helper()
	var changed bool
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		changed, err = st.UpdateSend(ctx, u)
		return err
	})
	return changed
}

// load returns send id, failing the test when it is missing.
func load(t *testing.T, st *Store, id int64) notify.Loaded {
	t.Helper()
	l, found, err := st.LoadSend(t.Context(), id)
	if err != nil {
		t.Fatalf("LoadSend(%d): %v", id, err)
	}
	if !found {
		t.Fatalf("LoadSend(%d): not found", id)
	}
	return l
}

func strPtr(s string) *string { return &s }

func timePtr(t time.Time) *time.Time { return &t }

// equalSend compares two sends field by field, times by instant.
func equalSend(a, b notify.Send) bool {
	return a.ID == b.ID && a.NotificationID == b.NotificationID && a.Channel == b.Channel &&
		slices.Equal(a.Recipients, b.Recipients) && slices.Equal(a.Skipped, b.Skipped) &&
		(a.Skipped == nil) == (b.Skipped == nil) && (a.Recipients == nil) == (b.Recipients == nil) &&
		a.State == b.State && a.Attempts == b.Attempts && a.LastError == b.LastError &&
		a.CreatedAt.Equal(b.CreatedAt) && a.UpdatedAt.Equal(b.UpdatedAt) &&
		((a.FinishedAt == nil && b.FinishedAt == nil) ||
			(a.FinishedAt != nil && b.FinishedAt != nil && a.FinishedAt.Equal(*b.FinishedAt)))
}

func TestInsertAndLoadRoundTrip(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	// A sub-millisecond part is dropped by the Unix ms round trip.
	created := testNow.Add(123 * time.Microsecond)
	nid := addNotification(t, db, st, fullNotification, created)
	rcpts := []string{"a@example.com", "b@example.org"}
	sid := addSend(t, db, st, nid, notify.Email, rcpts, testNow.Add(time.Second))

	got := load(t, st, sid)
	if got.Notification != fullNotification {
		t.Errorf("notification = %+v, want %+v", got.Notification, fullNotification)
	}
	if !got.NotificationCreatedAt.Equal(testNow) || got.NotificationCreatedAt.Location() != time.UTC {
		t.Errorf("notification created at = %v, want %v UTC", got.NotificationCreatedAt, testNow)
	}
	want := notify.Send{
		ID:             sid,
		NotificationID: nid,
		Channel:        notify.Email,
		Recipients:     rcpts,
		Skipped:        []notify.Skipped{},
		State:          notify.StateQueued,
		CreatedAt:      testNow.Add(time.Second),
		UpdatedAt:      testNow.Add(time.Second),
	}
	if !equalSend(got.Send, want) {
		t.Errorf("send = %+v, want %+v", got.Send, want)
	}

	// The stored columns: times in ms, JSON arrays, NULL last_error and
	// finished_at.
	var (
		rcptJSON, skippedJSON         string
		createdMs, updatedMs, nCreate int64
		lastErrNull, finishedNull     bool
	)
	err := db.Reader().QueryRowContext(t.Context(),
		`SELECT s.recipients, s.skipped_recipients, s.created_at, s.updated_at, n.created_at,
		        s.last_error IS NULL, s.finished_at IS NULL
		 FROM notification_sends s JOIN notifications n ON n.id = s.notification_id WHERE s.id = ?`, sid).
		Scan(&rcptJSON, &skippedJSON, &createdMs, &updatedMs, &nCreate, &lastErrNull, &finishedNull)
	if err != nil {
		t.Fatal(err)
	}
	if rcptJSON != `["a@example.com","b@example.org"]` || skippedJSON != "[]" {
		t.Errorf("recipients = %s, skipped = %s", rcptJSON, skippedJSON)
	}
	if createdMs != testNow.Add(time.Second).UnixMilli() || updatedMs != createdMs || nCreate != testNow.UnixMilli() {
		t.Errorf("times = %d, %d, %d", createdMs, updatedMs, nCreate)
	}
	if !lastErrNull || !finishedNull {
		t.Errorf("last_error NULL = %v, finished_at NULL = %v, want both", lastErrNull, finishedNull)
	}
}

func TestChatSendHasEmptyRecipients(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	nid := addNotification(t, db, st, fullNotification, testNow)
	for _, rcpts := range [][]string{nil, {}} {
		sid := addSend(t, db, st, nid, notify.Chat, rcpts, testNow)
		got := load(t, st, sid).Send
		if got.Recipients == nil || len(got.Recipients) != 0 || got.Channel != notify.Chat {
			t.Errorf("chat send recipients = %#v, channel %q; want [] on chat", got.Recipients, got.Channel)
		}
	}
}

func TestEmptyFieldsAreNull(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	n := notify.Notification{Kind: notify.KindCVE, Title: "CVE found", Summary: ""}
	nid := addNotification(t, db, st, n, testNow)
	sid := addSend(t, db, st, nid, notify.Chat, nil, testNow)
	if got := load(t, st, sid).Notification; got != n {
		t.Errorf("notification = %+v, want %+v", got, n)
	}
	var nulls int
	err := db.Reader().QueryRowContext(t.Context(),
		`SELECT (severity IS NULL) + (project IS NULL) + (link_path IS NULL) + (created_by IS NULL)
		 FROM notifications WHERE id = ?`, nid).Scan(&nulls)
	if err != nil {
		t.Fatal(err)
	}
	if nulls != 4 {
		t.Errorf("%d of severity, project, link_path, created_by are NULL, want 4", nulls)
	}
}

func TestCallerTextWithNULIsStored(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	n := notify.Notification{
		Kind:      notify.KindReport,
		Title:     "a\x00b",
		Project:   "p\x00q",
		Summary:   "line\x00\x00end",
		CreatedBy: "x\x00@example.com",
	}
	nid := addNotification(t, db, st, n, testNow)
	sid := addSend(t, db, st, nid, notify.Chat, nil, testNow)
	if got := load(t, st, sid).Notification; got != n {
		t.Errorf("notification = %q, want %q", got, n)
	}
	update(t, db, st, notify.SendUpdate{ID: sid, Attempts: 1, LastError: strPtr("panic: \x00"), At: testNow})
	if got := load(t, st, sid).Send.LastError; got != "panic: \x00" {
		t.Errorf("last error = %q, want the NUL kept", got)
	}
}

func TestLoadSendMissing(t *testing.T) {
	t.Parallel()
	_, st := openStore(t)
	if _, found, err := st.LoadSend(t.Context(), 42); err != nil || found {
		t.Errorf("LoadSend(42) = found %v, %v; want false, nil", found, err)
	}
}

func TestLoadSendInsideWriteSeesUncommittedRows(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	mustWrite(t, db, func(ctx context.Context) error {
		nid, err := st.InsertNotification(ctx, fullNotification, testNow)
		if err != nil {
			return err
		}
		sid, err := st.InsertSend(ctx, nid, notify.Chat, nil, testNow)
		if err != nil {
			return err
		}
		if _, found, err := st.LoadSend(ctx, sid); err != nil || !found {
			t.Errorf("LoadSend in the Write = found %v, %v", found, err)
		}
		return nil
	})
}

func TestUpdateSend(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	nid := addNotification(t, db, st, fullNotification, testNow)
	sid := addSend(t, db, st, nid, notify.Email, []string{"a@example.com", "b@example.com"}, testNow)
	t1, t2, t3, t4 := testNow.Add(time.Minute), testNow.Add(2*time.Minute), testNow.Add(3*time.Minute),
		testNow.Add(4*time.Minute)

	// A retry with skips and an error.
	skipped := []notify.Skipped{{Email: "b@example.com", Reason: notify.ReasonNotAllowed}}
	if !update(t, db, st, notify.SendUpdate{
		ID: sid, State: notify.StateRetrying, Attempts: 1, Skipped: skipped, LastError: strPtr("chat: status 503"), At: t1,
	}) {
		t.Fatal("retrying update: changed = false")
	}
	got := load(t, st, sid).Send
	if got.State != notify.StateRetrying || got.Attempts != 1 || !slices.Equal(got.Skipped, skipped) ||
		got.LastError != "chat: status 503" || !got.UpdatedAt.Equal(t1) || got.FinishedAt != nil ||
		!got.CreatedAt.Equal(testNow) {
		t.Fatalf("after retrying = %+v", got)
	}

	// State "", nil Skipped and nil LastError keep the stored values and
	// finished_at; attempts and updated_at always change.
	if !update(t, db, st, notify.SendUpdate{ID: sid, Attempts: 2, At: t2}) {
		t.Fatal("keeping update: changed = false")
	}
	got = load(t, st, sid).Send
	if got.State != notify.StateRetrying || got.Attempts != 2 || !slices.Equal(got.Skipped, skipped) ||
		got.LastError != "chat: status 503" || !got.UpdatedAt.Equal(t2) || got.FinishedAt != nil {
		t.Fatalf("after keeping update = %+v", got)
	}

	// An empty, non-nil Skipped stores [].
	if !update(t, db, st, notify.SendUpdate{ID: sid, Attempts: 3, Skipped: []notify.Skipped{}, At: t3}) {
		t.Fatal("empty skipped update: changed = false")
	}
	var skippedJSON string
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT skipped_recipients FROM notification_sends WHERE id = ?", sid).Scan(&skippedJSON); err != nil {
		t.Fatal(err)
	}
	if skippedJSON != "[]" {
		t.Errorf("skipped_recipients = %s, want []", skippedJSON)
	}
	if got := load(t, st, sid).Send.Skipped; got == nil || len(got) != 0 {
		t.Errorf("Skipped = %#v, want an empty slice", got)
	}

	// A final state sets finished_at = At.
	refused := []notify.Skipped{{Email: "a@example.com", Reason: "550 5.1.1"}}
	if !update(t, db, st, notify.SendUpdate{ID: sid, State: notify.StateSent, Attempts: 4, Skipped: refused, At: t4}) {
		t.Fatal("sent update: changed = false")
	}
	sent := load(t, st, sid).Send
	want := notify.Send{
		ID: sid, NotificationID: nid, Channel: notify.Email,
		Recipients: []string{"a@example.com", "b@example.com"}, Skipped: refused,
		State: notify.StateSent, Attempts: 4, LastError: "chat: status 503",
		CreatedAt: testNow, UpdatedAt: t4, FinishedAt: timePtr(t4),
	}
	if !equalSend(sent, want) {
		t.Fatalf("after sent = %+v, want %+v", sent, want)
	}

	// A final row never changes again.
	for _, u := range []notify.SendUpdate{
		{ID: sid, State: notify.StateFailed, Attempts: 5, LastError: strPtr("late"), At: t4.Add(time.Hour)},
		{ID: sid, Attempts: 9, Skipped: []notify.Skipped{}, At: t4.Add(time.Hour)},
		{ID: sid, State: notify.StateRetrying, Attempts: 1, At: t4.Add(time.Hour)},
	} {
		if update(t, db, st, u) {
			t.Errorf("update %+v of a sent row: changed = true", u)
		}
		if got := load(t, st, sid).Send; !equalSend(got, want) {
			t.Errorf("after update %+v of a sent row = %+v, want unchanged", u, got)
		}
	}

	// A missing row is not changed and is not an error.
	if update(t, db, st, notify.SendUpdate{ID: sid + 100, State: notify.StateFailed, Attempts: 1, At: t4}) {
		t.Error("update of a missing row: changed = true")
	}
}

func TestUpdateSendEveryFinalStateIsFinal(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	nid := addNotification(t, db, st, fullNotification, testNow)
	for _, final := range []notify.State{notify.StateSent, notify.StateFailed, notify.StateSkipped} {
		sid := addSend(t, db, st, nid, notify.Email, []string{"a@example.com"}, testNow)
		if !update(t, db, st, notify.SendUpdate{ID: sid, State: final, Attempts: 1, At: testNow.Add(time.Minute)}) {
			t.Fatalf("%s: changed = false", final)
		}
		got := load(t, st, sid).Send
		if got.FinishedAt == nil || !got.FinishedAt.Equal(testNow.Add(time.Minute)) {
			t.Errorf("%s: finished at = %v", final, got.FinishedAt)
		}
		if update(t, db, st, notify.SendUpdate{ID: sid, State: notify.StateRetrying, Attempts: 2, At: testNow}) {
			t.Errorf("%s: a later update changed the row", final)
		}
	}
}

func TestUpdateSendFromQueuedKeepsFinishedAtNull(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	nid := addNotification(t, db, st, fullNotification, testNow)
	sid := addSend(t, db, st, nid, notify.Chat, nil, testNow)
	if !update(t, db, st, notify.SendUpdate{ID: sid, Attempts: 1, At: testNow.Add(time.Second)}) {
		t.Fatal("changed = false")
	}
	got := load(t, st, sid).Send
	if got.State != notify.StateQueued || got.FinishedAt != nil || got.Attempts != 1 {
		t.Errorf("send = %+v, want queued, attempt 1, no finished_at", got)
	}
}

func TestWritesOutsideAWriteFail(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	ctx := t.Context()
	_, err := st.InsertNotification(ctx, fullNotification, testNow)
	if !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("InsertNotification outside a Write = %v, want ErrNoWriteTx", err)
	}
	nid := addNotification(t, db, st, fullNotification, testNow)
	_, err = st.InsertSend(ctx, nid, notify.Chat, nil, testNow)
	if !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("InsertSend outside a Write = %v, want ErrNoWriteTx", err)
	}
	sid := addSend(t, db, st, nid, notify.Chat, nil, testNow)
	_, err = st.UpdateSend(ctx, notify.SendUpdate{ID: sid, State: notify.StateSent, Attempts: 1, At: testNow})
	if !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("UpdateSend outside a Write = %v, want ErrNoWriteTx", err)
	}
	if got := load(t, st, sid).Send.State; got != notify.StateQueued {
		t.Errorf("state = %q after the refused update, want queued", got)
	}
}

func TestZeroTimesAreRefused(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	nid := addNotification(t, db, st, fullNotification, testNow)
	sid := addSend(t, db, st, nid, notify.Chat, nil, testNow)
	err := db.Write(t.Context(), func(ctx context.Context) error {
		_, err := st.InsertNotification(ctx, fullNotification, time.Time{})
		return err
	})
	if err == nil {
		t.Error("InsertNotification with a zero time succeeded")
	}
	err = db.Write(t.Context(), func(ctx context.Context) error {
		_, err := st.InsertSend(ctx, nid, notify.Chat, nil, time.Time{})
		return err
	})
	if err == nil {
		t.Error("InsertSend with a zero time succeeded")
	}
	err = db.Write(t.Context(), func(ctx context.Context) error {
		_, err := st.UpdateSend(ctx, notify.SendUpdate{ID: sid, Attempts: 1})
		return err
	})
	if err == nil {
		t.Error("UpdateSend with a zero time succeeded")
	}
}

func TestStoreErrorsQuoteNoRowData(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	secret := "secret-title-text"
	err := db.Write(t.Context(), func(ctx context.Context) error {
		// An unknown kind fails the CHECK; the error must not echo the row.
		_, err := st.InsertNotification(ctx, notify.Notification{Kind: "Bad-Kind", Title: secret}, testNow)
		return err
	})
	if err == nil {
		t.Fatal("insert with a bad kind succeeded")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "Bad-Kind") {
		t.Errorf("error quotes row data: %v", err)
	}

	// A malformed stored row is reported without its text.
	nid := addNotification(t, db, st, fullNotification, testNow)
	sid := addSend(t, db, st, nid, notify.Email, []string{"leak@example.com"}, testNow)
	if err := exec(t.Context(), db, "UPDATE notification_sends SET recipients = ? WHERE id = ?",
		`[1,"leak@example.com"]`, sid); err != nil {
		t.Fatal(err)
	}
	_, _, err = st.LoadSend(t.Context(), sid)
	if err == nil {
		t.Fatal("LoadSend of malformed recipients succeeded")
	}
	if strings.Contains(err.Error(), "leak@example.com") {
		t.Errorf("error quotes row data: %v", err)
	}
}

// chanRow inserts a send of nid on ch with state, updated at updated, and
// returns its id.
func chanRow(t *testing.T, db *platformsqlite.DB, nid int64, ch notify.Channel, state notify.State,
	updated time.Time,
) int64 {
	t.Helper()
	var finished any
	if state.Final() {
		finished = updated
	}
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		res, err := q.ExecContext(ctx,
			`INSERT INTO notification_sends (notification_id, channel, recipients, skipped_recipients, state,
			 attempts, last_error, created_at, updated_at, finished_at) VALUES (?, ?, '[]', '[]', ?, 1, NULL, ?, ?, ?)`,
			nid, string(ch), string(state), testNow, updated, finished)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id
}

func TestChannelState(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	nid := addNotification(t, db, st, fullNotification, testNow)

	row, err := st.ChannelState(t.Context(), notify.Chat)
	if err != nil {
		t.Fatal(err)
	}
	if row.Latest != nil || row.Pending {
		t.Errorf("empty channel = %+v, want no latest, not pending", row)
	}

	// queued and skipped rows are never the latest; a queued one is
	// pending.
	chanRow(t, db, nid, notify.Chat, notify.StateQueued, testNow.Add(time.Hour))
	chanRow(t, db, nid, notify.Chat, notify.StateSkipped, testNow.Add(time.Hour))
	row, err = st.ChannelState(t.Context(), notify.Chat)
	if err != nil {
		t.Fatal(err)
	}
	if row.Latest != nil || !row.Pending {
		t.Errorf("queued and skipped only = %+v, want no latest, pending", row)
	}

	// The newest of sent, retrying and failed by updated_at, then id.
	chanRow(t, db, nid, notify.Chat, notify.StateSent, testNow.Add(time.Minute))
	older := chanRow(t, db, nid, notify.Chat, notify.StateFailed, testNow.Add(2*time.Minute))
	newest := chanRow(t, db, nid, notify.Chat, notify.StateFailed, testNow.Add(2*time.Minute))
	chanRow(t, db, nid, notify.Email, notify.StateSent, testNow.Add(3*time.Minute)) // another channel
	row, err = st.ChannelState(t.Context(), notify.Chat)
	if err != nil {
		t.Fatal(err)
	}
	if row.Latest == nil || row.Latest.ID != newest || row.Latest.State != notify.StateFailed {
		t.Fatalf("latest = %+v, want send %d (not %d)", row.Latest, newest, older)
	}
	if !row.Latest.UpdatedAt.Equal(testNow.Add(2*time.Minute)) || row.Latest.FinishedAt == nil ||
		row.Latest.Recipients == nil || row.Latest.Skipped == nil {
		t.Errorf("latest = %+v", row.Latest)
	}

	// Only a queued or retrying row is pending.
	email, err := st.ChannelState(t.Context(), notify.Email)
	if err != nil {
		t.Fatal(err)
	}
	if email.Pending || email.Latest == nil || email.Latest.State != notify.StateSent {
		t.Errorf("email = %+v, want latest sent, not pending", email)
	}
	retrying := chanRow(t, db, nid, notify.Email, notify.StateRetrying, testNow.Add(time.Minute))
	email, err = st.ChannelState(t.Context(), notify.Email)
	if err != nil {
		t.Fatal(err)
	}
	if !email.Pending || email.Latest == nil || email.Latest.State != notify.StateSent {
		t.Errorf("email with an older retrying row = %+v, want latest sent, pending", email)
	}
	update(t, db, st, notify.SendUpdate{ID: retrying, Attempts: 2, At: testNow.Add(4 * time.Minute)})
	email, err = st.ChannelState(t.Context(), notify.Email)
	if err != nil {
		t.Fatal(err)
	}
	if !email.Pending || email.Latest == nil || email.Latest.ID != retrying {
		t.Errorf("email with a newer retrying row = %+v, want latest %d, pending", email, retrying)
	}
}

func TestChannelStateInsideWrite(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	mustWrite(t, db, func(ctx context.Context) error {
		nid, err := st.InsertNotification(ctx, fullNotification, testNow)
		if err != nil {
			return err
		}
		if _, err := st.InsertSend(ctx, nid, notify.Chat, nil, testNow); err != nil {
			return err
		}
		row, err := st.ChannelState(ctx, notify.Chat)
		if err != nil {
			return err
		}
		if !row.Pending {
			t.Error("ChannelState in the Write does not see the uncommitted send")
		}
		return nil
	})
}

// queryPlan returns the detail column of EXPLAIN QUERY PLAN for query.
func queryPlan(t *testing.T, db *platformsqlite.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "\n")
}

func TestQueriesUseTheIndexes(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	for _, tc := range []struct {
		name, query string
		args        []any
		want        string
	}{
		{"latest send", latestSendQuery, []any{"chat"},
			"SEARCH notification_sends USING INDEX notification_sends_latest (channel=?)"},
		{"pending", pendingQuery, []any{"chat"},
			"SEARCH notification_sends USING INDEX notification_sends_pending (channel=?)"},
		{"cascade by notification", "DELETE FROM notification_sends WHERE notification_id = ?", []any{1},
			"SEARCH notification_sends USING COVERING INDEX notification_sends_notification (notification_id=?)"},
	} {
		if plan := queryPlan(t, db, tc.query, tc.args...); plan != tc.want {
			t.Errorf("%s: plan = %q, want %q", tc.name, plan, tc.want)
		}
	}
}

func TestMigrationChecks(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	nid := addNotification(t, db, st, fullNotification, testNow)
	ctx := t.Context()
	note := func(kind, title string, severity, project any, summary string, link any) error {
		return exec(ctx, db,
			`INSERT INTO notifications (kind, title, severity, project, summary, link_path, created_at, created_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?, NULL)`, kind, title, severity, project, summary, link, testNow)
	}
	send := func(channel, rcpts, skipped, state string, attempts int, lastErr, finished any) error {
		return exec(ctx, db,
			`INSERT INTO notification_sends (notification_id, channel, recipients, skipped_recipients, state,
			 attempts, last_error, created_at, updated_at, finished_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			nid, channel, rcpts, skipped, state, attempts, lastErr, testNow, testNow, finished)
	}
	long := func(n int) string { return strings.Repeat("x", n) }
	for _, tc := range []struct {
		name string
		err  error
		ok   bool
	}{
		{"minimal notification", note("test", "t", nil, nil, "", nil), true},
		{"32-byte kind", note(strings.Repeat("a", 31)+"_", "t", nil, nil, "", nil), true},
		{"33-byte kind", note(long(33), "t", nil, nil, "", nil), false},
		{"empty kind", note("", "t", nil, nil, "", nil), false},
		{"upper-case kind", note("Test", "t", nil, nil, "", nil), false},
		{"kind with a digit", note("test1", "t", nil, nil, "", nil), false},
		{"NUL in kind", note("te\x00st", "t", nil, nil, "", nil), false},
		{"200-byte title", note("test", strings.Repeat("é", 100), nil, nil, "", nil), true},
		{"201-byte title", note("test", strings.Repeat("é", 100)+"x", nil, nil, "", nil), false},
		{"empty title", note("test", "", nil, nil, "", nil), false},
		{"severity critical", note("test", "t", "critical", nil, "", nil), true},
		{"severity low", note("test", "t", "low", nil, "", nil), true},
		{"unknown severity", note("test", "t", "info", nil, "", nil), false},
		{"empty severity", note("test", "t", "", nil, "", nil), false},
		{"NUL in severity", note("test", "t", "low\x00", nil, "", nil), false},
		{"400-byte project", note("test", "t", nil, long(400), "", nil), true},
		{"401-byte project", note("test", "t", nil, long(401), "", nil), false},
		{"4000-byte summary", note("test", "t", nil, nil, long(4000), nil), true},
		{"4001-byte summary", note("test", "t", nil, nil, long(4001), nil), false},
		{"200-byte link path", note("test", "t", nil, nil, "", "/"+long(199)), true},
		{"201-byte link path", note("test", "t", nil, nil, "", "/"+long(200)), false},
		{"relative link path", note("test", "t", nil, nil, "", "settings"), false},
		{"empty link path", note("test", "t", nil, nil, "", ""), false},
		{"NUL in link path", note("test", "t", nil, nil, "", "/a\x00b"), false},

		{"queued send", send("email", `["a@example.com"]`, "[]", "queued", 0, nil, nil), true},
		{"retrying send", send("chat", "[]", "[]", "retrying", 1, "x", nil), true},
		{"sent send", send("chat", "[]", "[]", "sent", 1, nil, testNow), true},
		{"failed send", send("chat", "[]", "[]", "failed", 4, "x", testNow), true},
		{"skipped send", send("email", `["a@example.com"]`, `[{"email":"a@example.com","reason":"invalid"}]`,
			"skipped", 1, nil, testNow), true},
		{"unknown channel", send("sms", "[]", "[]", "queued", 0, nil, nil), false},
		{"NUL in channel", send("chat\x00", "[]", "[]", "queued", 0, nil, nil), false},
		{"unknown state", send("chat", "[]", "[]", "running", 0, nil, nil), false},
		{"negative attempts", send("chat", "[]", "[]", "queued", -1, nil, nil), false},
		{"recipients object", send("chat", "{}", "[]", "queued", 0, nil, nil), false},
		{"recipients not JSON", send("chat", "nope", "[]", "queued", 0, nil, nil), false},
		{"NUL in recipients", send("chat", "[\x00]", "[]", "queued", 0, nil, nil), false},
		{"skipped object", send("chat", "[]", "{}", "queued", 0, nil, nil), false},
		{"skipped null", send("chat", "[]", "null", "queued", 0, nil, nil), false},
		{"queued with finished_at", send("chat", "[]", "[]", "queued", 0, nil, testNow), false},
		{"retrying with finished_at", send("chat", "[]", "[]", "retrying", 1, nil, testNow), false},
		{"sent without finished_at", send("chat", "[]", "[]", "sent", 1, nil, nil), false},
		{"failed without finished_at", send("chat", "[]", "[]", "failed", 1, nil, nil), false},
		{"skipped without finished_at", send("chat", "[]", "[]", "skipped", 1, nil, nil), false},
		{"1024-byte last error", send("chat", "[]", "[]", "retrying", 1, long(1024), nil), true},
		{"1025-byte last error", send("chat", "[]", "[]", "retrying", 1, long(1025), nil), false},
		{"unknown notification", exec(ctx, db,
			`INSERT INTO notification_sends (notification_id, channel, recipients, skipped_recipients, state,
			 attempts, created_at, updated_at) VALUES (9999, 'chat', '[]', '[]', 'queued', 0, ?, ?)`,
			testNow, testNow), false},
	} {
		if tc.ok && tc.err != nil {
			t.Errorf("%s: %v, want success", tc.name, tc.err)
		}
		if !tc.ok && tc.err == nil {
			t.Errorf("%s: succeeded, want a CHECK failure", tc.name)
		}
	}
}

func TestDeletingANotificationCascades(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	nid := addNotification(t, db, st, fullNotification, testNow)
	sid := addSend(t, db, st, nid, notify.Chat, nil, testNow)
	if err := exec(t.Context(), db, "DELETE FROM notifications WHERE id = ?", nid); err != nil {
		t.Fatal(err)
	}
	if _, found, err := st.LoadSend(t.Context(), sid); err != nil || found {
		t.Errorf("LoadSend after the cascade = found %v, %v; want false, nil", found, err)
	}
}

func TestIDsAreNotReused(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	nid := addNotification(t, db, st, fullNotification, testNow)
	sid := addSend(t, db, st, nid, notify.Chat, nil, testNow)
	if err := exec(t.Context(), db, "DELETE FROM notifications WHERE id = ?", nid); err != nil {
		t.Fatal(err)
	}
	nid2 := addNotification(t, db, st, fullNotification, testNow)
	sid2 := addSend(t, db, st, nid2, notify.Chat, nil, testNow)
	if nid2 <= nid || sid2 <= sid {
		t.Errorf("ids after a delete = %d, %d; want above %d, %d", nid2, sid2, nid, sid)
	}
}
