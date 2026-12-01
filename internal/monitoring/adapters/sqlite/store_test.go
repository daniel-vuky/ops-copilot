package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// testNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var testNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const testAdmin = "admin@example.test"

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

// tokenFor returns a token row of src whose hash is derived from name.
func tokenFor(src monitoring.Source, name string, at time.Time) monitoring.Token {
	return monitoring.Token{
		Source:    src,
		Hash:      auth.HashToken("token:" + name),
		Last4:     "ab_" + name[:1],
		CreatedAt: at,
		CreatedBy: testAdmin,
	}
}

// replace runs Replace in its own Write and returns the new row id.
func replace(t *testing.T, db *platformsqlite.DB, s *Store, tok monitoring.Token) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = s.Replace(ctx, tok)
		return err
	})
	return id
}

// current returns src's current token and fails when there is none.
func current(t *testing.T, s *Store, src monitoring.Source) monitoring.Token {
	t.Helper()
	tok, ok, err := s.Current(t.Context(), src)
	if err != nil || !ok {
		t.Fatalf("Current(%s) = %v, %v; want a token", src, ok, err)
	}
	return tok
}

// lastUsed returns row id's last_used_at, nil when NULL.
func lastUsed(t *testing.T, db *platformsqlite.DB, id int64) *time.Time {
	t.Helper()
	var v sql.NullInt64
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT last_used_at FROM webhook_tokens WHERE id = ?", id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if !v.Valid {
		return nil
	}
	at := time.UnixMilli(v.Int64).UTC()
	return &at
}

func TestCurrentNotSet(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	if _, ok, err := s.Current(t.Context(), monitoring.SourceNewRelic); ok || err != nil {
		t.Fatalf("Current = %v, %v; want false, nil", ok, err)
	}
}

func TestReplaceInsertsTheFirstToken(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	want := tokenFor(monitoring.SourceAzure, "first", testNow)

	id := replace(t, db, s, want)

	got := current(t, s, monitoring.SourceAzure)
	if got.ID != id || got.Source != want.Source || !bytes.Equal(got.Hash, want.Hash) || got.Last4 != want.Last4 ||
		!got.CreatedAt.Equal(want.CreatedAt) || got.CreatedBy != want.CreatedBy ||
		got.ReplacedAt != nil || got.LastUsedAt != nil {
		t.Errorf("Current = %+v, want %+v with id %d", got, want, id)
	}
	if _, ok, _ := s.Current(t.Context(), monitoring.SourceNewRelic); ok {
		t.Error("Current(newrelic) found azure's token")
	}
}

func TestReplaceMarksTheCurrentRowReplaced(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	oldID := replace(t, db, s, tokenFor(monitoring.SourceNewRelic, "old", testNow))
	otherID := replace(t, db, s, tokenFor(monitoring.SourceAzure, "other", testNow))

	at := testNow.Add(time.Hour)
	newID := replace(t, db, s, tokenFor(monitoring.SourceNewRelic, "new", at))

	if newID <= oldID {
		t.Errorf("new id %d not after old id %d", newID, oldID)
	}
	if got := current(t, s, monitoring.SourceNewRelic); got.ID != newID {
		t.Errorf("Current(newrelic).ID = %d, want %d", got.ID, newID)
	}
	var replaced sql.NullInt64
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT replaced_at FROM webhook_tokens WHERE id = ?", oldID).Scan(&replaced); err != nil {
		t.Fatal(err)
	}
	if !replaced.Valid || replaced.Int64 != at.UnixMilli() {
		t.Errorf("old row replaced_at = %v, want %d", replaced, at.UnixMilli())
	}
	if got := current(t, s, monitoring.SourceAzure); got.ID != otherID || got.ReplacedAt != nil {
		t.Errorf("Current(azure) = %+v, want row %d untouched", got, otherID)
	}
}

func TestReplaceNeedsAWrite(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	if _, err := s.Replace(t.Context(), tokenFor(monitoring.SourceAzure, "x", testNow)); err == nil {
		t.Fatal("Replace outside a Write = nil error")
	}
	if err := s.MarkUsed(t.Context(), 1, testNow, testNow.Add(-time.Minute)); err == nil {
		t.Fatal("MarkUsed outside a Write = nil error")
	}
}

func TestReplaceRefusesZeroCreatedAt(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	err := db.Write(t.Context(), func(ctx context.Context) error {
		_, err := s.Replace(ctx, tokenFor(monitoring.SourceAzure, "x", time.Time{}))
		return err
	})
	if err == nil {
		t.Fatal("Replace with a zero CreatedAt = nil error")
	}
}

func TestMarkUsedGuards(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	id := replace(t, db, s, tokenFor(monitoring.SourceAzure, "a", testNow))

	mark := func(at time.Time) {
		t.Helper()
		mustWrite(t, db, func(ctx context.Context) error {
			return s.MarkUsed(ctx, id, at, at.Add(-time.Minute))
		})
	}

	mark(testNow)
	if got := lastUsed(t, db, id); got == nil || !got.Equal(testNow) {
		t.Fatalf("last_used_at = %v, want %v", got, testNow)
	}

	// Within the minute: the guard keeps the earlier stamp.
	mark(testNow.Add(59 * time.Second))
	if got := lastUsed(t, db, id); got == nil || !got.Equal(testNow) {
		t.Errorf("last_used_at = %v within the minute, want %v", got, testNow)
	}

	// A minute later: written.
	later := testNow.Add(time.Minute)
	mark(later)
	if got := lastUsed(t, db, id); got == nil || !got.Equal(later) {
		t.Errorf("last_used_at = %v, want %v", got, later)
	}

	// A replaced row is never stamped.
	replace(t, db, s, tokenFor(monitoring.SourceAzure, "b", later))
	mark(later.Add(time.Hour))
	if got := lastUsed(t, db, id); got == nil || !got.Equal(later) {
		t.Errorf("replaced row last_used_at = %v, want unchanged %v", got, later)
	}
}

func TestOneCurrentRowPerSource(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	replace(t, db, s, tokenFor(monitoring.SourceAzure, "a", testNow))

	err := execSQL(t, db, `INSERT INTO webhook_tokens (source, token_hash, last4, created_at, created_by)
		VALUES ('azure', ?, 'abcd', ?, ?)`, auth.HashToken("second"), testNow, testAdmin)
	if err == nil {
		t.Fatal("a second current azure row was accepted")
	}
}

func TestSchemaRefusesBadRows(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	hash := auth.HashToken("schema")

	for name, args := range map[string][]any{
		"unknown source": {"github", hash, "abcd", testAdmin},
		"short hash":     {"azure", hash[:31], "abcd", testAdmin},
		"short last4":    {"azure", hash, "abc", testAdmin},
		"bad last4":      {"azure", hash, "ab+/", testAdmin},
		"empty by":       {"azure", hash, "abcd", ""},
		"long by":        {"azure", hash, "abcd", strings.Repeat("a", 255)},
	} {
		err := execSQL(t, db, `INSERT INTO webhook_tokens (source, token_hash, last4, created_at, created_by)
			VALUES (?, ?, ?, ?, ?)`, args[0], args[1], args[2], testNow, args[3])
		if err == nil {
			t.Errorf("%s: insert accepted", name)
		}
	}

	if err := execSQL(t, db, `INSERT INTO webhook_tokens (source, token_hash, last4, created_at, created_by, replaced_at)
		VALUES ('azure', ?, 'abcd', ?, ?, ?)`, hash, testNow, testAdmin, testNow); err != nil {
		t.Fatalf("replaced row: %v", err)
	}
	if err := execSQL(t, db, `INSERT INTO webhook_tokens (source, token_hash, last4, created_at, created_by)
		VALUES ('newrelic', ?, 'abcd', ?, ?)`, hash, testNow, testAdmin); err == nil {
		t.Error("a hash already used was accepted")
	}
}

func TestIndexes(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	for name, where := range map[string]string{
		"webhook_tokens_current":  "WHERE replaced_at IS NULL",
		"webhook_tokens_replaced": "WHERE replaced_at IS NOT NULL",
	} {
		var sqlText string
		err := db.Reader().QueryRowContext(t.Context(),
			"SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", name).Scan(&sqlText)
		if err != nil {
			t.Errorf("index %s: %v", name, err)
			continue
		}
		if !strings.Contains(sqlText, where) {
			t.Errorf("index %s = %q, want partial %q", name, sqlText, where)
		}
	}
}

// TestStoredRowHoldsOnlyHashAndLast4 creates a URL through the Service and
// reads the row back: the token appears in no column, only its SHA-256 and
// its last 4 characters are stored (ADR 0002 §14, ADR 0012 §5).
func TestStoredRowHoldsOnlyHashAndLast4(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	svc := monitoring.NewService(monitoring.ServiceDeps{
		Repo:      s,
		Tx:        db,
		PublicURL: "https://ops.example.test",
		Logger:    slog.New(slog.DiscardHandler),
	})
	if err := svc.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	url, err := svc.CreateOrRotate(t.Context(), monitoring.SourceNewRelic, "", testAdmin)
	if err != nil {
		t.Fatalf("CreateOrRotate: %v", err)
	}
	token := url[strings.LastIndex(url, "/")+1:]
	if !auth.ValidToken(token) {
		t.Fatalf("token is not valid (len %d)", len(token))
	}

	rows, err := db.Reader().QueryContext(t.Context(), "SELECT * FROM webhook_tokens")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		n++
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		row := map[string]any{}
		for i, c := range cols {
			row[c] = vals[i]
			var text string
			switch v := vals[i].(type) {
			case string:
				text = v
			case []byte:
				text = string(v)
			}
			if strings.Contains(text, token) || (text != "" && len(text) > 4 && strings.Contains(token, text)) {
				t.Errorf("column %s holds the token or a part of it longer than 4 characters", c)
			}
		}
		if h, _ := row["token_hash"].([]byte); !bytes.Equal(h, auth.HashToken(token)) {
			t.Error("token_hash is not SHA-256 of the token")
		}
		if l4, _ := row["last4"].(string); l4 != token[len(token)-4:] {
			t.Errorf("last4 = %q, want %q", l4, token[len(token)-4:])
		}
		if by, _ := row["created_by"].(string); by != testAdmin {
			t.Errorf("created_by = %q, want %q", by, testAdmin)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
	wantCols := []string{"id", "source", "token_hash", "last4", "created_at", "created_by", "replaced_at", "last_used_at"}
	if strings.Join(cols, ",") != strings.Join(wantCols, ",") {
		t.Errorf("columns = %v, want %v", cols, wantCols)
	}
}
