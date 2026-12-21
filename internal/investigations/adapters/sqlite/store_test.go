package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// t0 is the base time of these tests. It has a millisecond part, which
// survives the round trip through Unix ms.
var t0 = time.Date(2026, 12, 1, 9, 0, 0, 123_000_000, time.UTC)

// unassigned is the id of the built-in project migration 0006 inserts.
const unassigned = 1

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

// key returns a dedupe key derived from name, shaped as ADR 0015 §8 makes
// them.
func key(name string) string {
	sum := sha256.Sum256([]byte("newrelic\x00" + name))
	return hex.EncodeToString(sum[:])
}

// newInvestigation returns an investigation of the built-in project with
// dedupe key key(name), opened at at.
func newInvestigation(name string, at time.Time) investigations.Investigation {
	return investigations.Investigation{
		ProjectID:   unassigned,
		Source:      "newrelic",
		DedupeKey:   key(name),
		Severity:    investigations.SeverityHigh,
		Title:       "High error rate on checkout",
		IncidentRef: "incident-" + name,
		OpenedAt:    at,
		LastEventAt: at,
	}
}

// firing returns a firing event of severity high received at at, with a
// payload.
func firing(at time.Time) investigations.Event {
	return investigations.Event{
		State:    investigations.StateFiring,
		Severity: investigations.SeverityHigh,
		At:       at,
		Payload:  []byte(`{"id":"x","state":"ACTIVATED"}`),
	}
}

// open runs Open in its own Write and returns the new id.
func open(t *testing.T, db *platformsqlite.DB, s *Store, inv investigations.Investigation, first investigations.Event) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, _, err = s.Open(ctx, inv, first)
		return err
	})
	return id
}

// attach runs Attach in its own Write.
func attach(t *testing.T, db *platformsqlite.DB, s *Store, id int64, ev investigations.Event) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		return s.Attach(ctx, id, ev)
	})
}

// mustGet returns investigation id, failing the test when it is missing.
func mustGet(t *testing.T, s *Store, id int64) investigations.Investigation {
	t.Helper()
	inv, ok, err := s.Get(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("Get(%d) = %v, %v", id, ok, err)
	}
	return inv
}

// payloads returns, in insert order, the payload of each event row of
// investigation id, with NULL as nil.
func payloads(t *testing.T, db *platformsqlite.DB, id int64) []*string {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(),
		"SELECT payload FROM alert_events WHERE investigation_id = ? ORDER BY id", id)
	if err != nil {
		t.Fatalf("read payloads: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []*string
	for rows.Next() {
		var p sql.NullString
		if err := rows.Scan(&p); err != nil {
			t.Fatalf("scan payload: %v", err)
		}
		if p.Valid {
			out = append(out, &p.String)
		} else {
			out = append(out, nil)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read payloads: %v", err)
	}
	return out
}

func TestOpenAndGet(t *testing.T) {
	db, s := openStore(t)
	// Another investigation with two events first, so the ids under test
	// differ: investigation 2, first event 3.
	other := open(t, db, s, newInvestigation("other", t0), firing(t0))
	attach(t, db, s, other, firing(t0))
	want := newInvestigation("a", t0)
	want.Severity = investigations.SeverityCritical
	want.LastEventAt = t0.Add(time.Second)
	// Open ignores both.
	want.ID = 77
	resolved := t0
	want.AlertResolvedAt = &resolved
	first := firing(t0)
	first.Severity = investigations.SeverityCritical

	var id, eventID int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, eventID, err = s.Open(ctx, want, first)
		return err
	})
	if id <= 0 {
		t.Fatalf("Open id = %d, want > 0", id)
	}
	if id == 77 {
		t.Errorf("Open id = 77, want the store's own id, not inv.ID")
	}

	got := mustGet(t, s, id)
	want.ID = id
	want.AlertResolvedAt = nil
	if got.ID != want.ID || got.ProjectID != want.ProjectID || got.Source != want.Source ||
		got.DedupeKey != want.DedupeKey || got.Severity != want.Severity ||
		got.Title != want.Title || got.IncidentRef != want.IncidentRef {
		t.Errorf("Get = %+v, want %+v", got, want)
	}
	if !got.OpenedAt.Equal(want.OpenedAt) || got.OpenedAt.Location() != time.UTC {
		t.Errorf("OpenedAt = %v, want %v in UTC", got.OpenedAt, want.OpenedAt)
	}
	if !got.LastEventAt.Equal(want.LastEventAt) || got.LastEventAt.Location() != time.UTC {
		t.Errorf("LastEventAt = %v, want %v in UTC", got.LastEventAt, want.LastEventAt)
	}
	if got.AlertResolvedAt != nil {
		t.Errorf("AlertResolvedAt = %v, want nil", *got.AlertResolvedAt)
	}

	// The first event is stored with its state, severity, time and payload.
	// Open returns the first event's row id (ADR 0024 §7).
	var (
		state, severity, payload string
		received, rowID          int64
	)
	err := db.Reader().QueryRowContext(t.Context(),
		"SELECT id, state, severity, received_at, payload FROM alert_events WHERE investigation_id = ?", id,
	).Scan(&rowID, &state, &severity, &received, &payload)
	if err != nil {
		t.Fatalf("read first event: %v", err)
	}
	if eventID != rowID || eventID == id {
		t.Errorf("Open first event id = %d (investigation %d), want the event's row id %d", eventID, id, rowID)
	}
	if state != "firing" || severity != "critical" || received != t0.UnixMilli() || payload != string(first.Payload) {
		t.Errorf("first event = %q %q %d %q, want firing critical %d %q",
			state, severity, received, payload, t0.UnixMilli(), first.Payload)
	}

	if _, ok, err := s.Get(t.Context(), id+1); ok || err != nil {
		t.Errorf("Get(unknown) = %v, %v, want false, nil", ok, err)
	}
}

func TestOpenNilPayloadStoresNull(t *testing.T) {
	db, s := openStore(t)
	first := firing(t0)
	first.Payload = nil
	id := open(t, db, s, newInvestigation("a", t0), first)
	if p := payloads(t, db, id); len(p) != 1 || p[0] != nil {
		t.Errorf("payloads = %v, want one NULL", p)
	}
}

func TestFindRecentWindow(t *testing.T) {
	db, s := openStore(t)
	open(t, db, s, newInvestigation("a", t0), firing(t0))
	second := open(t, db, s, newInvestigation("a", t0.Add(time.Hour)), firing(t0.Add(time.Hour)))

	got, ok, err := s.FindRecent(t.Context(), key("a"), t0.Add(30*time.Minute))
	if err != nil || !ok {
		t.Fatalf("FindRecent(t0+30m) = %v, %v, want a row", ok, err)
	}
	if got.ID != second {
		t.Errorf("FindRecent(t0+30m).ID = %d, want %d", got.ID, second)
	}

	// The newest of two in the window is returned.
	got, ok, err = s.FindRecent(t.Context(), key("a"), t0)
	if err != nil || !ok || got.ID != second {
		t.Errorf("FindRecent(t0) = %d, %v, %v, want %d", got.ID, ok, err, second)
	}

	if _, ok, err := s.FindRecent(t.Context(), key("a"), t0.Add(2*time.Hour)); ok || err != nil {
		t.Errorf("FindRecent(t0+2h) = %v, %v, want false, nil", ok, err)
	}
	if _, ok, err := s.FindRecent(t.Context(), key("b"), t0); ok || err != nil {
		t.Errorf("FindRecent(other key) = %v, %v, want false, nil", ok, err)
	}

	// Inside a Write, FindRecent sees the Write's rows.
	mustWrite(t, db, func(ctx context.Context) error {
		id, _, err := s.Open(ctx, newInvestigation("c", t0), firing(t0))
		if err != nil {
			return err
		}
		got, ok, err := s.FindRecent(ctx, key("c"), t0)
		if err != nil {
			return err
		}
		if !ok || got.ID != id {
			t.Errorf("FindRecent in Write = %d, %v, want %d", got.ID, ok, id)
		}
		return nil
	})
}

func TestAttachUpdatesInvestigation(t *testing.T) {
	db, s := openStore(t)
	id := open(t, db, s, newInvestigation("a", t0), firing(t0))
	t1, t2, t3, t4 := t0.Add(time.Minute), t0.Add(2*time.Minute), t0.Add(3*time.Minute), t0.Add(4*time.Minute)

	attach(t, db, s, id, investigations.Event{State: investigations.StateFiring, Severity: investigations.SeverityCritical, At: t1})
	got := mustGet(t, s, id)
	if !got.LastEventAt.Equal(t1) || got.Severity != investigations.SeverityCritical || got.AlertResolvedAt != nil {
		t.Errorf("after firing: %v %s %v, want %v critical nil", got.LastEventAt, got.Severity, got.AlertResolvedAt, t1)
	}

	attach(t, db, s, id, investigations.Event{State: investigations.StateResolved, Severity: investigations.SeverityLow, At: t2})
	got = mustGet(t, s, id)
	if !got.LastEventAt.Equal(t2) || got.Severity != investigations.SeverityLow ||
		got.AlertResolvedAt == nil || !got.AlertResolvedAt.Equal(t2) {
		t.Errorf("after resolved: %v %s %v, want %v low %v", got.LastEventAt, got.Severity, got.AlertResolvedAt, t2, t2)
	}

	attach(t, db, s, id, investigations.Event{State: investigations.StateResolved, Severity: investigations.SeverityLow, At: t3})
	got = mustGet(t, s, id)
	if !got.LastEventAt.Equal(t3) || got.AlertResolvedAt == nil || !got.AlertResolvedAt.Equal(t2) {
		t.Errorf("after second resolved: %v %v, want %v %v", got.LastEventAt, got.AlertResolvedAt, t3, t2)
	}

	attach(t, db, s, id, investigations.Event{State: investigations.StateFiring, Severity: investigations.SeverityMedium, At: t4})
	got = mustGet(t, s, id)
	if !got.LastEventAt.Equal(t4) || got.Severity != investigations.SeverityMedium || got.AlertResolvedAt != nil {
		t.Errorf("after firing again: %v %s %v, want %v medium nil", got.LastEventAt, got.Severity, got.AlertResolvedAt, t4)
	}

	if p := payloads(t, db, id); len(p) != 5 {
		t.Errorf("event rows = %d, want 5", len(p))
	}
}

func TestAttachPayloadBound(t *testing.T) {
	db, s := openStore(t)
	id := open(t, db, s, newInvestigation("a", t0), firing(t0))

	// Events 2 to 100 keep their payload.
	mustWrite(t, db, func(ctx context.Context) error {
		for i := 1; i < investigations.MaxStoredPayloads; i++ {
			if err := s.Attach(ctx, id, firing(t0.Add(time.Duration(i)*time.Second))); err != nil {
				return err
			}
		}
		return nil
	})
	p := payloads(t, db, id)
	if len(p) != investigations.MaxStoredPayloads {
		t.Fatalf("event rows = %d, want %d", len(p), investigations.MaxStoredPayloads)
	}
	for i, v := range p {
		if v == nil {
			t.Fatalf("event %d payload is NULL, want stored", i+1)
		}
	}

	// The 101st event is recorded and applied without its payload.
	t101 := t0.Add(time.Hour)
	attach(t, db, s, id, firing(t101))
	p = payloads(t, db, id)
	if len(p) != 101 || p[100] != nil {
		t.Fatalf("event rows = %d, 101st payload = %v, want 101 rows and NULL", len(p), p[len(p)-1])
	}
	if got := mustGet(t, s, id); !got.LastEventAt.Equal(t101) {
		t.Errorf("LastEventAt = %v, want %v", got.LastEventAt, t101)
	}

	// The bound counts rows, not stored payloads, so clearing payloads
	// (retention) does not reopen it.
	mustWrite(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "UPDATE alert_events SET payload = NULL")
		return err
	})
	attach(t, db, s, id, firing(t101.Add(time.Second)))
	p = payloads(t, db, id)
	if len(p) != 102 || p[101] != nil {
		t.Errorf("event rows = %d, 102nd payload = %v, want 102 rows and NULL", len(p), p[len(p)-1])
	}
}

func TestAttachUnknownInvestigation(t *testing.T) {
	db, s := openStore(t)
	err := db.Write(t.Context(), func(ctx context.Context) error {
		return s.Attach(ctx, 42, firing(t0))
	})
	if err == nil {
		t.Fatal("Attach(unknown id) = nil, want an error")
	}
}

func TestWritesOutsideWriteFail(t *testing.T) {
	db, s := openStore(t)
	if _, _, err := s.Open(t.Context(), newInvestigation("a", t0), firing(t0)); !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("Open outside a Write: %v, want ErrNoWriteTx", err)
	}
	id := open(t, db, s, newInvestigation("b", t0), firing(t0))
	if err := s.Attach(t.Context(), id, firing(t0)); !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("Attach outside a Write: %v, want ErrNoWriteTx", err)
	}
}

func TestUnknownProjectRefused(t *testing.T) {
	db, s := openStore(t)
	inv := newInvestigation("a", t0)
	inv.ProjectID = 999
	err := db.Write(t.Context(), func(ctx context.Context) error {
		_, _, err := s.Open(ctx, inv, firing(t0))
		return err
	})
	if err == nil {
		t.Fatal("Open with an unknown project = nil, want an error")
	}
	if _, ok, err := s.FindRecent(t.Context(), inv.DedupeKey, t0); ok || err != nil {
		t.Errorf("FindRecent after refused Open = %v, %v, want false, nil", ok, err)
	}
}

func TestSchemaRefusesBadValues(t *testing.T) {
	db, s := openStore(t)
	cases := []struct {
		name string
		edit func(inv *investigations.Investigation, ev *investigations.Event)
	}{
		{"upper-case dedupe key", func(inv *investigations.Investigation, _ *investigations.Event) {
			inv.DedupeKey = strings.ToUpper(inv.DedupeKey)
		}},
		{"short dedupe key", func(inv *investigations.Investigation, _ *investigations.Event) { inv.DedupeKey = inv.DedupeKey[:63] }},
		{"unknown source", func(inv *investigations.Investigation, _ *investigations.Event) { inv.Source = "pagerduty" }},
		{"unknown severity", func(inv *investigations.Investigation, _ *investigations.Event) { inv.Severity = "urgent" }},
		{"title over 200 characters", func(inv *investigations.Investigation, _ *investigations.Event) {
			inv.Title = strings.Repeat("é", 201)
		}},
		{"NUL in title", func(inv *investigations.Investigation, _ *investigations.Event) { inv.Title = "a\x00b" }},
		{"incident_ref over 256 bytes", func(inv *investigations.Investigation, _ *investigations.Event) {
			inv.IncidentRef = strings.Repeat("é", 129)
		}},
		{"NUL in incident_ref", func(inv *investigations.Investigation, _ *investigations.Event) { inv.IncidentRef = "a\x00b" }},
		{"unknown state", func(_ *investigations.Investigation, ev *investigations.Event) { ev.State = "acknowledged" }},
		{"NUL in payload", func(_ *investigations.Investigation, ev *investigations.Event) { ev.Payload = []byte("{\x00}") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv, ev := newInvestigation(tc.name, t0), firing(t0)
			tc.edit(&inv, &ev)
			err := db.Write(t.Context(), func(ctx context.Context) error {
				_, _, err := s.Open(ctx, inv, ev)
				return err
			})
			if err == nil {
				t.Error("Open = nil, want a CHECK failure")
			}
		})
	}

	// The bounds themselves are accepted: 200 characters, 256 bytes, empty.
	inv := newInvestigation("bounds", t0)
	inv.Title = strings.Repeat("é", 200)
	inv.IncidentRef = strings.Repeat("é", 128)
	open(t, db, s, inv, firing(t0))
	inv = newInvestigation("empty", t0)
	inv.Title, inv.IncidentRef = "", ""
	open(t, db, s, inv, firing(t0))
}
