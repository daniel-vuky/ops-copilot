package sqlite

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
)

// retentionMigration is the migration under test (ADR 0032 decision 7).
const retentionMigration = "0016_retention.sql"

func TestRetentionMigration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old, err := Open(t.Context(), Options{Dir: dir, Migrations: migrationsBefore(t, retentionMigration),
		Clock: fixedClock{testNow}, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("Open at version 15: %v", err)
	}
	if got := userVersion(t, old); got != 15 {
		t.Fatalf("user_version = %d, want 15", got)
	}
	// Rows to carry across the migration: a live and a revoked connection
	// and key, a token, and a notification on each side of the condition
	// of notifications_created.
	mustExec(t, old, `INSERT INTO oauth_clients (id, client_id, auth_method, name, redirect_uris, created_at)
		VALUES (1, ?, 'none', 'A client', '["http://127.0.0.1/callback"]', 1)`, strings.Repeat("a", 43))
	for id, revokedAt := range map[int]any{1: nil, 2: 5} {
		mustExec(t, old, `INSERT INTO oauth_connections
			(id, client_row_id, code_hash, redirect_uri, email, resource, scope, created_at, expires_at, revoked_at)
			VALUES (?1, 1, CAST(printf('%032d', ?1) AS BLOB), 'http://127.0.0.1/callback', 'ana@example.test',
				'https://ops.example.test/mcp', 'docs:read', 1, 10, ?2)`, id, revokedAt)
		mustExec(t, old, `INSERT INTO api_keys
			(id, key_hash, prefix, name, owner, scope, created_at, expires_at, revoked_at)
			VALUES (?1, CAST(printf('%032d', ?1) AS BLOB), 'oc_abcd', 'A key', 'ana@example.test', 'docs:read', 1, 10, ?2)`,
			id, revokedAt)
	}
	mustExec(t, old, `INSERT INTO oauth_tokens (token_hash, connection_id, kind, created_at, expires_at)
		VALUES (zeroblob(32), 1, 'access', 1, 10)`)
	for _, kind := range []string{"report", "test"} {
		mustExec(t, old, `INSERT INTO notifications (kind, title, summary, created_at)
			VALUES (?, 'A title', 'A summary', 1)`, kind)
	}
	mustClose(t, old)

	db := openEmbedded(t, dir)
	if got, want := userVersion(t, db), latestVersion(t); got != want {
		t.Errorf("user_version = %d, want %d", got, want)
	}
	for table, want := range map[string]int{
		"oauth_clients": 1, "oauth_connections": 2, "oauth_tokens": 1, "api_keys": 2, "notifications": 2,
	} {
		if got := countRows(t, db, "SELECT count(*) FROM "+table); got != want {
			t.Errorf("%s has %d rows, want %d", table, got, want)
		}
	}
	for _, ix := range []struct {
		name, table, column string
		partial             string // the condition of a partial index, "" for a full one
		rows                int    // the rows stored before the migration that the index holds
	}{
		{name: "oauth_connections_expiry", table: "oauth_connections", column: "expires_at", rows: 2},
		{name: "oauth_connections_revoked", table: "oauth_connections", column: "revoked_at",
			partial: "revoked_at IS NOT NULL", rows: 1},
		{name: "oauth_tokens_expiry", table: "oauth_tokens", column: "expires_at", rows: 1},
		{name: "api_keys_revoked", table: "api_keys", column: "revoked_at", partial: "revoked_at IS NOT NULL", rows: 1},
		{name: "notifications_created", table: "notifications", column: "created_at", partial: "kind <> 'report'", rows: 1},
	} {
		if got := indexColumns(t, db, ix.name); !slices.Equal(got, []string{ix.column}) {
			t.Errorf("index %s has columns %q, want %q", ix.name, got, ix.column)
			continue
		}
		var ddl string
		if err := db.Reader().QueryRowContext(t.Context(),
			"SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", ix.name).Scan(&ddl); err != nil {
			t.Fatalf("index %s: %v", ix.name, err)
		}
		if _, got, _ := strings.Cut(ddl, " WHERE "); got != ix.partial {
			t.Errorf("index %s has the condition %q, want %q", ix.name, got, ix.partial)
		}
		// SQLite ignores INDEXED BY for a count without a WHERE clause.
		where := ix.partial
		if where == "" {
			where = ix.column + " > 0"
		}
		query := "SELECT count(*) FROM " + ix.table + " INDEXED BY " + ix.name + " WHERE " + where
		if got := countRows(t, db, query); got != ix.rows {
			t.Errorf("%s = %d, want %d", query, got, ix.rows)
		}
	}
	if n := foreignKeyProblems(t, db); n != 0 {
		t.Errorf("foreign_key_check has %d rows, want 0", n)
	}
}
