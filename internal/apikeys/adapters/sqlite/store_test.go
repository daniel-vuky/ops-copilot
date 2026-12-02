package sqlite

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
	"github.com/daniel-vuky/ops-copilot/internal/auth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// testNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var testNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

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

// execSQL runs one raw statement in its own Write.
func execSQL(t *testing.T, db *platformsqlite.DB, query string, args ...any) error {
	t.Helper()
	return db.Write(t.Context(), func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
}

// keyFor returns a key of owner created at at, valid for days, whose
// prefix and hash are derived from tag.
func keyFor(owner, tag string, at time.Time, days int) (apikeys.Key, []byte) {
	return apikeys.Key{
		Name:      "key " + tag,
		Owner:     owner,
		Prefix:    "oc_" + (tag + "xxxx")[:4],
		Scope:     apikeys.Scope,
		CreatedAt: at,
		ExpiresAt: at.Add(time.Duration(days) * day),
	}, auth.HashToken("key:" + owner + ":" + tag)
}

// insert stores k in its own Write and returns its id.
func insert(t *testing.T, db *platformsqlite.DB, s *Store, k apikeys.Key, hash []byte) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = s.Insert(ctx, k, hash)
		return err
	})
	return id
}

const (
	amy = "amy@example.test"
	bob = "bob@example.test"
)

func TestInsertGetRoundTrip(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	k, hash := keyFor(amy, "a", testNow, 30)
	k.HostedDomain = "example.test"
	id := insert(t, db, s, k, hash)
	if id <= 0 {
		t.Fatalf("id = %d", id)
	}
	got, ok, err := s.Get(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
	k.ID = id
	if got.ID != k.ID || got.Name != k.Name || got.Owner != k.Owner || got.HostedDomain != k.HostedDomain ||
		got.Prefix != k.Prefix || got.Scope != k.Scope || !got.CreatedAt.Equal(k.CreatedAt) ||
		!got.ExpiresAt.Equal(k.ExpiresAt) || got.LastUsedAt != nil {
		t.Errorf("Get = %+v, want %+v", got, k)
	}
	if got.CreatedAt.Location() != time.UTC {
		t.Errorf("CreatedAt location = %v, want UTC", got.CreatedAt.Location())
	}
	if _, ok, err := s.Get(t.Context(), id+1); err != nil || ok {
		t.Errorf("Get(unknown) = %v, %v; want false, nil", ok, err)
	}

	// An empty hosted domain is stored as NULL and read back as "".
	k2, hash2 := keyFor(amy, "b", testNow, 30)
	id2 := insert(t, db, s, k2, hash2)
	var hd *string
	if err := db.Reader().QueryRowContext(t.Context(), "SELECT hosted_domain FROM api_keys WHERE id = ?", id2).
		Scan(&hd); err != nil {
		t.Fatalf("read: %v", err)
	}
	if hd != nil {
		t.Errorf("hosted_domain = %q, want NULL", *hd)
	}
	if got, _, _ := s.Get(t.Context(), id2); got.HostedDomain != "" {
		t.Errorf("HostedDomain = %q, want empty", got.HostedDomain)
	}
}

func TestIDsAreNeverReused(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	k, hash := keyFor(amy, "a", testNow, 30)
	id := insert(t, db, s, k, hash)
	if err := execSQL(t, db, "DELETE FROM api_keys WHERE id = ?", id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	k2, hash2 := keyFor(amy, "b", testNow, 30)
	if id2 := insert(t, db, s, k2, hash2); id2 <= id {
		t.Errorf("id after delete = %d, want > %d (AUTOINCREMENT)", id2, id)
	}
}

func TestWritesNeedAWrite(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	k, hash := keyFor(amy, "a", testNow, 30)
	if _, err := s.Insert(t.Context(), k, hash); err == nil {
		t.Error("Insert outside a Write succeeded")
	}
	if err := s.Revoke(t.Context(), 1, testNow); err == nil {
		t.Error("Revoke outside a Write succeeded")
	}
	if err := s.MarkUsed(t.Context(), 1, testNow, testNow.Add(-time.Minute)); err == nil {
		t.Error("MarkUsed outside a Write succeeded")
	}
}

func TestLiveQueries(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	ids := map[string]int64{}
	hashes := map[string][]byte{}
	add := func(owner, tag string, at time.Time, days int) {
		k, hash := keyFor(owner, tag, at, days)
		ids[tag] = insert(t, db, s, k, hash)
		hashes[tag] = hash
	}
	add(amy, "a1", testNow, 30)
	add(bob, "b1", testNow.Add(time.Second), 30)
	add(amy, "a2", testNow.Add(2*time.Second), 30)
	add(amy, "rv", testNow.Add(3*time.Second), 30)
	add(amy, "ex", testNow.Add(4*time.Second), 1)
	mustWrite(t, db, func(ctx context.Context) error {
		return s.Revoke(ctx, ids["rv"], testNow.Add(5*time.Second))
	})
	now := testNow.Add(4*time.Second + day) // "ex" expires exactly now

	n, err := s.CountLive(t.Context(), amy, now)
	if err != nil || n != 2 {
		t.Errorf("CountLive(amy) = %d, %v; want 2", n, err)
	}
	n, err = s.CountLive(t.Context(), amy, now.Add(-time.Millisecond))
	if err != nil || n != 3 {
		t.Errorf("CountLive(amy) 1 ms before expiry = %d, %v; want 3", n, err)
	}

	list, err := s.List(t.Context(), amy, now)
	if err != nil {
		t.Fatalf("List(amy): %v", err)
	}
	if len(list) != 2 || list[0].ID != ids["a2"] || list[1].ID != ids["a1"] {
		t.Errorf("List(amy) = %+v, want a2, a1", list)
	}
	all, err := s.List(t.Context(), "", now)
	if err != nil {
		t.Fatalf("List(all): %v", err)
	}
	if len(all) != 3 || all[0].ID != ids["a2"] || all[1].ID != ids["b1"] || all[2].ID != ids["a1"] {
		t.Errorf("List(all) = %+v, want a2, b1, a1", all)
	}
	none, err := s.List(t.Context(), "nobody@example.test", now)
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("List(nobody) = %#v, %v; want empty and not nil", none, err)
	}

	for tag, wantLive := range map[string]bool{"a1": true, "b1": true, "rv": false, "ex": false} {
		k, ok, err := s.LiveByHash(t.Context(), hashes[tag], now)
		if err != nil {
			t.Fatalf("LiveByHash(%s): %v", tag, err)
		}
		if ok != wantLive {
			t.Errorf("LiveByHash(%s) ok = %v, want %v", tag, ok, wantLive)
		}
		if ok && k.ID != ids[tag] {
			t.Errorf("LiveByHash(%s) id = %d, want %d", tag, k.ID, ids[tag])
		}
	}
	if _, ok, err := s.LiveByHash(t.Context(), auth.HashToken("unknown"), now); err != nil || ok {
		t.Errorf("LiveByHash(unknown) = %v, %v; want false, nil", ok, err)
	}
}

func TestRevokeOnlyALiveKey(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	k, hash := keyFor(amy, "a", testNow, 1)
	id := insert(t, db, s, k, hash)
	revokedAt := func() *int64 {
		t.Helper()
		var v *int64
		if err := db.Reader().QueryRowContext(t.Context(), "SELECT revoked_at FROM api_keys WHERE id = ?", id).
			Scan(&v); err != nil {
			t.Fatalf("read: %v", err)
		}
		return v
	}

	// At expiry the key is no longer live: nothing changes.
	mustWrite(t, db, func(ctx context.Context) error { return s.Revoke(ctx, id, testNow.Add(day)) })
	if v := revokedAt(); v != nil {
		t.Fatalf("revoked_at = %d on an expired key, want NULL", *v)
	}
	at := testNow.Add(time.Hour)
	mustWrite(t, db, func(ctx context.Context) error { return s.Revoke(ctx, id, at) })
	if v := revokedAt(); v == nil || *v != at.UnixMilli() {
		t.Fatalf("revoked_at = %v, want %d", v, at.UnixMilli())
	}
	mustWrite(t, db, func(ctx context.Context) error { return s.Revoke(ctx, id, at.Add(time.Minute)) })
	if v := revokedAt(); v == nil || *v != at.UnixMilli() {
		t.Errorf("revoked_at after a second revoke = %v, want unchanged %d", v, at.UnixMilli())
	}
	// An unknown id is not an error.
	mustWrite(t, db, func(ctx context.Context) error { return s.Revoke(ctx, id+1, at) })
}

func TestMarkUsedIsGuarded(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	k, hash := keyFor(amy, "a", testNow, 30)
	id := insert(t, db, s, k, hash)
	lastUsed := func() *time.Time {
		t.Helper()
		got, _, err := s.Get(t.Context(), id)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		return got.LastUsedAt
	}
	mark := func(at time.Time) {
		t.Helper()
		mustWrite(t, db, func(ctx context.Context) error { return s.MarkUsed(ctx, id, at, at.Add(-time.Minute)) })
	}

	mark(testNow)
	if got := lastUsed(); got == nil || !got.Equal(testNow) {
		t.Fatalf("LastUsedAt = %v, want %v", got, testNow)
	}
	mark(testNow.Add(59 * time.Second)) // within the minute: kept across restarts
	if got := lastUsed(); got == nil || !got.Equal(testNow) {
		t.Errorf("LastUsedAt = %v within the minute, want unchanged", got)
	}
	mark(testNow.Add(time.Minute))
	if got := lastUsed(); got == nil || !got.Equal(testNow.Add(time.Minute)) {
		t.Errorf("LastUsedAt = %v, want %v", got, testNow.Add(time.Minute))
	}

	// A revoked key is never stamped.
	mustWrite(t, db, func(ctx context.Context) error { return s.Revoke(ctx, id, testNow.Add(2*time.Minute)) })
	mark(testNow.Add(10 * time.Minute))
	if got := lastUsed(); got == nil || !got.Equal(testNow.Add(time.Minute)) {
		t.Errorf("LastUsedAt of a revoked key = %v, want unchanged", got)
	}
}

// TestSchemaRefusesBadRows checks the CHECK constraints and column types
// of migration 0008 (ADR 0014 decision 8), row by row. Each bad row has a
// hash of its own unless the case is about the hash, so the UNIQUE index
// on key_hash never refuses it in a constraint's place, and the error must
// name the constraint or datatype failure the case is about.
func TestSchemaRefusesBadRows(t *testing.T) {
	t.Parallel()
	const insertSQL = `INSERT INTO api_keys
		(key_hash, prefix, name, owner, hosted_domain, scope, created_at, expires_at, revoked_at, last_used_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	const (
		check    = "CHECK constraint failed"
		notNull  = "NOT NULL constraint failed"
		datatype = "cannot store TEXT value in"
		unique   = "UNIQUE constraint failed"
	)
	created := testNow.UnixMilli()
	expires := testNow.Add(day).UnixMilli()
	goodHash := auth.HashToken("good")
	good := func() []any {
		return []any{goodHash, "oc_AbC-", "laptop", amy, nil, "docs:read", created, expires, nil, nil}
	}
	const (
		colHash = iota
		colPrefix
		colName
		colOwner
		colHD
		colScope
		colCreated
		colExpires
		colRevoked
	)
	tests := []struct {
		name string
		col  int
		v    any
		want string
	}{
		{"hash 31 bytes", colHash, make([]byte, 31), check},
		{"hash 33 bytes", colHash, make([]byte, 33), check},
		{"hash as text", colHash, strings.Repeat("a", 32), datatype},
		{"hash NULL", colHash, nil, notNull},
		{"prefix 6 characters", colPrefix, "oc_abc", check},
		{"prefix 8 characters", colPrefix, "oc_abcde", check},
		{"prefix without oc_", colPrefix, "ab_abcd", check},
		{"prefix upper case", colPrefix, "OC_abcd", check},
		{"prefix not base64url", colPrefix, "oc_ab+d", check},
		{"prefix with NUL", colPrefix, "oc_ab\x00d", check},
		{"prefix with NUL past 7", colPrefix, "oc_abcd\x00ef", check},
		{"empty name", colName, "", check},
		{"name 101 characters", colName, strings.Repeat("é", 101), check},
		{"name with NUL", colName, "lap\x00top", check},
		{"owner too short", colOwner, "a@", check},
		{"owner 255 characters", colOwner, strings.Repeat("a", 242) + "@example.test", check},
		{"owner with NUL", colOwner, "amy\x00@example.test", check},
		{"empty hosted domain", colHD, "", check},
		{"hosted domain 254 characters", colHD, strings.Repeat("a", 254), check},
		{"hosted domain with NUL", colHD, "example\x00.test", check},
		{"other scope", colScope, "docs:write", check},
		{"expires at creation", colExpires, created, check},
		{"expires before creation", colExpires, created - 1, check},
		{"time as text (STRICT)", colCreated, "2026-12-01", datatype},
		{"revoked as text (STRICT)", colRevoked, "x", datatype},
	}
	db, _ := openStore(t)
	if err := execSQL(t, db, insertSQL, good()...); err != nil {
		t.Fatalf("good row refused: %v", err)
	}
	if err := execSQL(t, db, insertSQL, good()...); err == nil || !strings.Contains(err.Error(), unique) {
		t.Errorf("a second row with the same key_hash: err = %v, want %q", err, unique)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := good()
			if tt.col != colHash {
				args[colHash] = auth.HashToken("bad:" + tt.name)
			}
			args[tt.col] = tt.v
			err := execSQL(t, db, insertSQL, args...)
			if err == nil {
				t.Fatal("row accepted, want refused")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
	ok := []struct {
		name string
		col  int
		v    any
	}{
		{"name 100 characters", colName, strings.Repeat("é", 100)},
		{"owner 254 characters", colOwner, strings.Repeat("a", 241) + "@example.test"},
		{"hosted domain 253 characters", colHD, strings.Repeat("a", 253)},
		{"hosted domain set", colHD, "example.test"},
	}
	for i, tt := range ok {
		args := good()
		args[colHash] = auth.HashToken("ok:" + tt.name)
		args[tt.col] = tt.v
		if err := execSQL(t, db, insertSQL, args...); err != nil {
			t.Errorf("%d %s: refused: %v", i, tt.name, err)
		}
	}
}

func TestIndexes(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	for name, col := range map[string]string{"api_keys_owner": "owner", "api_keys_expiry": "expires_at"} {
		rows, err := db.Reader().QueryContext(t.Context(), "SELECT name FROM pragma_index_info(?)", name)
		if err != nil {
			t.Fatalf("index_info(%s): %v", name, err)
		}
		var cols []string
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				t.Fatalf("scan: %v", err)
			}
			cols = append(cols, c)
		}
		if err := rows.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
		if len(cols) != 1 || cols[0] != col {
			t.Errorf("index %s on %v, want [%s]", name, cols, col)
		}
	}
}
