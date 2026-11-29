package sqlite

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// sessNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var sessNow = time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC)

// openSessions opens a database with the embedded migrations in a temp dir
// and returns it with a session store on it.
func openSessions(t *testing.T) (*platformsqlite.DB, *SessionStore) {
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
	return db, NewSessionStore(db)
}

// newSession returns a session for raw created at sessNow, valid 7 days.
func newSession(raw, hd string) auth.Session {
	return auth.Session{
		IDHash:       auth.HashToken(raw),
		Email:        "ana@example.com",
		Name:         "Ana Example",
		HostedDomain: hd,
		CreatedAt:    sessNow,
		ExpiresAt:    sessNow.Add(7 * 24 * time.Hour),
	}
}

// create inserts s in its own Write and returns the Write's error.
func create(t *testing.T, db *platformsqlite.DB, st *SessionStore, s auth.Session) error {
	t.Helper()
	return db.Write(t.Context(), func(ctx context.Context) error {
		return st.CreateSession(ctx, s)
	})
}

// mustCreate inserts s in its own Write and fails the test on error.
func mustCreate(t *testing.T, db *platformsqlite.DB, st *SessionStore, s auth.Session) {
	t.Helper()
	if err := create(t, db, st, s); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
}

// sessionCount returns the number of rows in sessions.
func sessionCount(t *testing.T, db *platformsqlite.DB) int {
	t.Helper()
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), "SELECT count(*) FROM sessions").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func assertSession(t *testing.T, got, want auth.Session) {
	t.Helper()
	if !bytes.Equal(got.IDHash, want.IDHash) {
		t.Errorf("IDHash = %x, want %x", got.IDHash, want.IDHash)
	}
	if got.Email != want.Email || got.Name != want.Name || got.HostedDomain != want.HostedDomain {
		t.Errorf("session = %q %q %q, want %q %q %q",
			got.Email, got.Name, got.HostedDomain, want.Email, want.Name, want.HostedDomain)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) || got.CreatedAt.Location() != time.UTC {
		t.Errorf("CreatedAt = %v, want %v in UTC", got.CreatedAt, want.CreatedAt)
	}
	if !got.ExpiresAt.Equal(want.ExpiresAt) || got.ExpiresAt.Location() != time.UTC {
		t.Errorf("ExpiresAt = %v, want %v in UTC", got.ExpiresAt, want.ExpiresAt)
	}
}

func TestSessionRoundTrip(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	want := newSession("session-a", "example.com")
	mustCreate(t, db, st, want)

	got, err := st.SessionByHash(t.Context(), auth.HashToken("session-a"), sessNow.Add(time.Hour))
	if err != nil {
		t.Fatalf("SessionByHash: %v", err)
	}
	assertSession(t, got, want)

	var hd string
	err = db.Reader().QueryRowContext(t.Context(),
		"SELECT hosted_domain FROM sessions WHERE id_hash = ?", want.IDHash).Scan(&hd)
	if err != nil || hd != "example.com" {
		t.Errorf("stored hosted_domain = %q, %v, want %q", hd, err, "example.com")
	}
}

func TestSessionEmptyHostedDomainIsNull(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	want := newSession("session-gmail", "")
	mustCreate(t, db, st, want)

	var isNull bool
	err := db.Reader().QueryRowContext(t.Context(),
		"SELECT hosted_domain IS NULL FROM sessions WHERE id_hash = ?", want.IDHash).Scan(&isNull)
	if err != nil {
		t.Fatal(err)
	}
	if !isNull {
		t.Error("hosted_domain is not NULL for an empty HostedDomain")
	}

	got, err := st.SessionByHash(t.Context(), want.IDHash, sessNow)
	if err != nil {
		t.Fatalf("SessionByHash: %v", err)
	}
	assertSession(t, got, want)
}

func TestSessionByHashExpired(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	s := newSession("session-old", "")
	mustCreate(t, db, st, s)

	tests := []struct {
		name string
		now  time.Time
		want error
	}{
		{"just before expiry", s.ExpiresAt.Add(-time.Millisecond), nil},
		{"at expiry", s.ExpiresAt, auth.ErrSessionNotFound},
		{"after expiry", s.ExpiresAt.Add(time.Hour), auth.ErrSessionNotFound},
	}
	for _, tt := range tests {
		// Not parallel: the row count below must run after every lookup.
		t.Run(tt.name, func(t *testing.T) {
			_, err := st.SessionByHash(t.Context(), s.IDHash, tt.now)
			if !errors.Is(err, tt.want) {
				t.Errorf("SessionByHash at %v = %v, want %v", tt.now, err, tt.want)
			}
		})
	}
	if n := sessionCount(t, db); n != 1 {
		t.Errorf("sessions = %d, want 1 (an expired row is left to retention)", n)
	}
}

func TestSessionByHashMissing(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	mustCreate(t, db, st, newSession("session-a", ""))

	for _, idHash := range [][]byte{auth.HashToken("session-b"), nil, {}} {
		_, err := st.SessionByHash(t.Context(), idHash, sessNow)
		if !errors.Is(err, auth.ErrSessionNotFound) {
			t.Errorf("SessionByHash(%x) = %v, want ErrSessionNotFound", idHash, err)
		}
	}
}

func TestSessionByHashRejectsZeroNow(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	s := newSession("session-a", "")
	mustCreate(t, db, st, s)

	_, err := st.SessionByHash(t.Context(), s.IDHash, time.Time{})
	if err == nil || errors.Is(err, auth.ErrSessionNotFound) {
		t.Errorf("SessionByHash with a zero now = %v, want a store error", err)
	}
}

func TestSessionByHashInsideWriteSeesUncommitted(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	s := newSession("session-a", "")

	err := db.Write(t.Context(), func(ctx context.Context) error {
		if err := st.CreateSession(ctx, s); err != nil {
			return err
		}
		got, err := st.SessionByHash(ctx, s.IDHash, sessNow)
		if err != nil {
			return err
		}
		assertSession(t, got, s)
		return nil
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
}

func TestDeleteSession(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	a, b := newSession("session-a", ""), newSession("session-b", "")
	mustCreate(t, db, st, a)
	mustCreate(t, db, st, b)

	del := func(idHash []byte) error {
		return db.Write(t.Context(), func(ctx context.Context) error {
			return st.DeleteSession(ctx, idHash)
		})
	}
	if err := del(a.IDHash); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := st.SessionByHash(t.Context(), a.IDHash, sessNow); !errors.Is(err, auth.ErrSessionNotFound) {
		t.Errorf("SessionByHash after delete = %v, want ErrSessionNotFound", err)
	}
	if _, err := st.SessionByHash(t.Context(), b.IDHash, sessNow); err != nil {
		t.Errorf("SessionByHash of the other session = %v, want it kept", err)
	}
	if err := del(a.IDHash); err != nil {
		t.Errorf("DeleteSession of a missing session = %v, want nil", err)
	}
	if n := sessionCount(t, db); n != 1 {
		t.Errorf("sessions = %d, want 1", n)
	}
}

func TestSessionWritesOutsideWriteFail(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	s := newSession("session-a", "")

	if err := st.CreateSession(t.Context(), s); !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("CreateSession outside Write = %v, want ErrNoWriteTx", err)
	}
	if n := sessionCount(t, db); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}

	mustCreate(t, db, st, s)
	if err := st.DeleteSession(t.Context(), s.IDHash); !errors.Is(err, store.ErrNoWriteTx) {
		t.Errorf("DeleteSession outside Write = %v, want ErrNoWriteTx", err)
	}
	if n := sessionCount(t, db); n != 1 {
		t.Errorf("sessions = %d, want 1", n)
	}
}

func TestCreateSessionRejectsZeroTimes(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)

	noCreated := newSession("session-a", "")
	noCreated.CreatedAt = time.Time{}
	noExpiry := newSession("session-b", "")
	noExpiry.ExpiresAt = time.Time{}
	for _, s := range []auth.Session{noCreated, noExpiry} {
		if err := create(t, db, st, s); err == nil {
			t.Errorf("CreateSession(created %v, expires %v) = nil, want an error", s.CreatedAt, s.ExpiresAt)
		}
	}
	if n := sessionCount(t, db); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
}

func TestSessionsConstraints(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)

	withID := func(id []byte) auth.Session {
		s := newSession("x", "")
		s.IDHash = id
		return s
	}
	tests := []struct {
		name string
		s    auth.Session
		want string
	}{
		{"31-byte id", withID(bytes.Repeat([]byte{1}, 31)), "CHECK constraint failed: length(id_hash) = 32"},
		{"33-byte id", withID(bytes.Repeat([]byte{1}, 33)), "CHECK constraint failed: length(id_hash) = 32"},
		{"short email", func() auth.Session { s := newSession("y", ""); s.Email = "a@"; return s }(),
			"CHECK constraint failed: length(email) BETWEEN 3 AND 254"},
		{"long name", func() auth.Session { s := newSession("z", ""); s.Name = strings.Repeat("n", 201); return s }(),
			"CHECK constraint failed: length(name) <= 200"},
		{"long hosted domain", newSession("v", strings.Repeat("d", 254)),
			"CHECK constraint failed: hosted_domain IS NULL OR length(hosted_domain) BETWEEN 1 AND 253"},
		{"expiry not after creation", func() auth.Session { s := newSession("w", ""); s.ExpiresAt = s.CreatedAt; return s }(),
			"CHECK constraint failed: expires_at > created_at"},
	}
	for _, tt := range tests {
		if err := create(t, db, st, tt.s); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: CreateSession = %v, want %q", tt.name, err, tt.want)
		}
	}

	// A NULL id is refused by the schema, whatever the adapter binds.
	err := db.Write(t.Context(), func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, `INSERT INTO sessions
			(id_hash, email, name, hosted_domain, created_at, expires_at)
			VALUES (NULL, 'ana@example.com', 'Ana', NULL, 1, 2)`)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "NOT NULL constraint failed") {
		t.Errorf("inserting a NULL id_hash = %v, want a NOT NULL constraint error", err)
	}
	if err := create(t, db, st, withID(nil)); err == nil {
		t.Error("CreateSession with a nil IDHash = nil, want an error")
	}

	if n := sessionCount(t, db); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
}

func TestSessionsDuplicateID(t *testing.T) {
	t.Parallel()
	db, st := openSessions(t)
	s := newSession("session-a", "")
	mustCreate(t, db, st, s)
	if err := create(t, db, st, s); err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed") {
		t.Errorf("CreateSession with a used id = %v, want a UNIQUE constraint error", err)
	}
}
