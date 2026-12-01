package knowledge_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// The schema of migrations 0003_documents.sql (ADR 0008 §3, §4 and §7) and
// 0004_document_search.sql (ADR 0010 §1, §2 and §5), checked on a real
// database with the embedded migrations.

const (
	hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hashB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// schemaNow is a whole millisecond, bound as Unix ms like every time column.
var schemaNow = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC).UnixMilli()

func openSchemaDB(t *testing.T) *platformsqlite.DB {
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
	return db
}

// exec runs one statement in its own Write and returns its error.
func exec(t *testing.T, db *platformsqlite.DB, query string, args ...any) error {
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

const insertDoc = `INSERT INTO documents
	(name, type, size_bytes, hash, state, failure_reason, text_bytes, chunk_count, uploaded_at, uploaded_by,
	 uploaded_by_name, deleted_at, deleted_by)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// doc holds the columns insertDoc binds, with valid defaults.
type doc struct {
	name, typ, hash, state string
	size                   int64
	reason                 any
	deletedAt, deletedBy   any
	uploadedBy             string
	uploadedByName         string
	textBytes              int64
	chunkCount             int64
}

func validDoc() doc {
	return doc{
		name: "runbook.md", typ: "markdown", hash: hashA, state: "extracting", size: 10,
		uploadedBy: "ana@example.test", uploadedByName: "Ana Example",
	}
}

func insert(t *testing.T, db *platformsqlite.DB, d doc) error {
	t.Helper()
	return exec(t, db, insertDoc, d.name, d.typ, d.size, d.hash, d.state, d.reason, d.textBytes, d.chunkCount,
		schemaNow, d.uploadedBy, d.uploadedByName, d.deletedAt, d.deletedBy)
}

func TestDocumentsMigrationApplies(t *testing.T) {
	t.Parallel()
	db := openSchemaDB(t)

	want := map[string]string{
		"documents":           "table",
		"document_pages":      "table",
		"documents_live_hash": "index",
		"documents_live":      "index",
		"document_chunks":     "table",
		"document_chunks_fts": "table",
		"document_chunks_ai":  "trigger",
		"document_chunks_ad":  "trigger",
	}
	for name, typ := range want {
		var got string
		err := db.Reader().QueryRowContext(t.Context(),
			"SELECT type FROM sqlite_schema WHERE name = ?", name).Scan(&got)
		if err != nil || got != typ {
			t.Errorf("sqlite_schema %s: type %q, err %v; want %q", name, got, err, typ)
		}
	}
	for _, table := range []string{"documents", "document_pages", "document_chunks"} {
		var strict int
		err := db.Reader().QueryRowContext(t.Context(),
			"SELECT strict FROM pragma_table_list WHERE name = ?", table).Scan(&strict)
		if err != nil || strict != 1 {
			t.Errorf("%s strict = %d, err %v; want 1", table, strict, err)
		}
	}
}

func TestDocumentsLiveHashUnique(t *testing.T) {
	t.Parallel()
	db := openSchemaDB(t)

	if err := insert(t, db, validDoc()); err != nil {
		t.Fatalf("insert first: %v", err)
	}
	if err := insert(t, db, validDoc()); err == nil {
		t.Fatal("insert a second live document with the same hash: want an error, got nil")
	}
	other := validDoc()
	other.hash = hashB
	if err := insert(t, db, other); err != nil {
		t.Fatalf("insert another hash: %v", err)
	}

	// A deleted document no longer uses its hash (ADR 0008 §3 and §7).
	if err := exec(t, db, "UPDATE documents SET deleted_at = ?, deleted_by = ? WHERE id = 1",
		schemaNow, "ben@example.test"); err != nil {
		t.Fatalf("mark deleted: %v", err)
	}
	if err := insert(t, db, validDoc()); err != nil {
		t.Fatalf("insert the hash again after a delete: %v", err)
	}
	gone := validDoc()
	gone.deletedAt, gone.deletedBy = schemaNow, "ben@example.test"
	if err := insert(t, db, gone); err != nil {
		t.Fatalf("insert a deleted row with a live hash: %v", err)
	}

	// Numbers only increase and are never reused: the table keeps an
	// AUTOINCREMENT sequence (ADR 0008 §2), which a plain rowid does not.
	var seq int64
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT seq FROM sqlite_sequence WHERE name = 'documents'").Scan(&seq); err != nil {
		t.Fatalf("sqlite_sequence: %v", err)
	}
	if seq != 4 {
		t.Errorf("documents sequence = %d, want 4", seq)
	}
}

func TestDocumentsChecks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		edit   func(d *doc)
		wantOK bool
	}{
		{"valid", func(*doc) {}, true},
		{"name 255 bytes of three-byte runes", func(d *doc) { d.name = strings.Repeat("€", 85) }, true},
		{"name 256 bytes", func(d *doc) { d.name = strings.Repeat("€", 85) + "a" }, false},
		{"empty name", func(d *doc) { d.name = "" }, false},
		{"empty file", func(d *doc) { d.size = 0 }, true},
		{"negative size", func(d *doc) { d.size = -1 }, false},
		{"unknown type", func(d *doc) { d.typ = "txt" }, false},
		{"unknown state", func(d *doc) { d.state = "bogus" }, false},
		{"indexed with chunks", func(d *doc) { d.state, d.chunkCount = "indexed", 3 }, true},
		{"indexed with no chunks", func(d *doc) { d.state = "indexed" }, true},
		{"chunks while extracting", func(d *doc) { d.chunkCount = 1 }, false},
		{"chunks while extracted", func(d *doc) { d.state, d.chunkCount = "extracted", 1 }, false},
		{"negative chunk count", func(d *doc) { d.state, d.chunkCount = "indexed", -1 }, false},
		{"short hash", func(d *doc) { d.hash = hashA[:63] }, false},
		{"upper-case hash", func(d *doc) { d.hash = strings.ToUpper(hashA) }, false},
		{"failed with a reason", func(d *doc) { d.state, d.reason = "failed", "cannot be parsed" }, true},
		{"failed without a reason", func(d *doc) { d.state = "failed" }, false},
		{"reason without failed", func(d *doc) { d.reason = "cannot be parsed" }, false},
		{"deleted without who", func(d *doc) { d.deletedAt = schemaNow }, false},
		{"who without deleted", func(d *doc) { d.deletedBy = "ben@example.test" }, false},
		{"uploader email too short", func(d *doc) { d.uploadedBy = "a@" }, false},
		{"uploader email too long", func(d *doc) { d.uploadedBy = strings.Repeat("a", 243) + "@example.test" }, false},
		{"uploader name too long", func(d *doc) { d.uploadedByName = strings.Repeat("n", 201) }, false},
		{"deleter email too long", func(d *doc) {
			d.deletedAt, d.deletedBy = schemaNow, strings.Repeat("a", 243)+"@example.test"
		}, false},
		{"negative text bytes", func(d *doc) { d.textBytes = -1 }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openSchemaDB(t)
			d := validDoc()
			tt.edit(&d)
			err := insert(t, db, d)
			if tt.wantOK && err != nil {
				t.Errorf("insert: unexpected error: %v", err)
			}
			if !tt.wantOK && err == nil {
				t.Error("insert: want a constraint error, got nil")
			}
		})
	}
}

func TestDocumentPagesSchema(t *testing.T) {
	t.Parallel()
	db := openSchemaDB(t)

	const ins = "INSERT INTO document_pages (hash, page, title, text) VALUES (?, ?, ?, ?)"
	if err := exec(t, db, ins, hashA, 1, nil, "first page"); err != nil {
		t.Fatalf("insert page 1: %v", err)
	}
	if err := exec(t, db, ins, hashA, 3, "Diagram", "third page"); err != nil {
		t.Fatalf("insert page 3: %v", err)
	}
	if err := exec(t, db, ins, hashB, 1, nil, "other file"); err != nil {
		t.Fatalf("insert page 1 of another hash: %v", err)
	}
	if err := exec(t, db, ins, hashA, 1, nil, "again"); err == nil {
		t.Error("insert page 1 twice: want a primary key error, got nil")
	}
	if err := exec(t, db, ins, hashA, 0, nil, "zero"); err == nil {
		t.Error("insert page 0: want a check error, got nil")
	}
	if err := exec(t, db, ins, hashA, 5000, nil, "last allowed"); err != nil {
		t.Errorf("insert page 5000: %v", err)
	}
	if err := exec(t, db, ins, hashA, 5001, nil, "too many"); err == nil {
		t.Error("insert page 5001: want a check error, got nil")
	}
	if err := exec(t, db, ins, "short", 2, nil, "bad hash"); err == nil {
		t.Error("insert page with a bad hash: want a check error, got nil")
	}
	if err := exec(t, db, ins, hashA, 2, nil, nil); err == nil {
		t.Error("insert page with NULL text: want an error, got nil")
	}
}

func TestDocumentPagesHeadings(t *testing.T) {
	t.Parallel()
	db := openSchemaDB(t)
	const ins = "INSERT INTO document_pages (hash, page, title, text, headings) VALUES (?, ?, NULL, 'text', ?)"
	if err := exec(t, db, ins, hashA, 1, nil); err != nil {
		t.Errorf("insert a page without headings: %v", err)
	}
	if err := exec(t, db, ins, hashA, 2, `[{"offset":0,"level":1,"title":"A"}]`); err != nil {
		t.Errorf("insert a page with headings: %v", err)
	}
	if err := exec(t, db, ins, hashA, 3, `[{"offset":0,`); err == nil {
		t.Error("insert headings that are not JSON: want a check error, got nil")
	}
}

// TestSchemaChunkColumns checks the vector column kept for hybrid search
// (ADR 0010 §2, ADR 0001 §9): it exists and is nullable.
func TestSchemaChunkColumns(t *testing.T) {
	t.Parallel()
	db := openSchemaDB(t)
	var (
		typ     string
		notNull int
	)
	err := db.Reader().QueryRowContext(t.Context(),
		`SELECT type, "notnull" FROM pragma_table_info('document_chunks') WHERE name = 'embedding'`).
		Scan(&typ, &notNull)
	if err != nil {
		t.Fatalf("document_chunks.embedding: %v", err)
	}
	if typ != "BLOB" || notNull != 0 {
		t.Errorf("document_chunks.embedding = %s, notnull %d; want a nullable BLOB", typ, notNull)
	}
}

func TestDocumentChunksChecks(t *testing.T) {
	t.Parallel()
	type row struct {
		hash                                        string
		seq, page, first, last, section, start, end int
		title, body                                 string
	}
	valid := func() row {
		return row{hash: hashA, seq: 1, page: 1, first: 0, last: 2, section: 1, start: 0, end: 10, body: "body"}
	}
	tests := []struct {
		name   string
		edit   func(r *row)
		wantOK bool
	}{
		{"valid", func(*row) {}, true},
		{"bad hash", func(r *row) { r.hash = "short" }, false},
		{"seq 0", func(r *row) { r.seq = 0 }, false},
		{"page 0", func(r *row) { r.page = 0 }, false},
		{"page 5001", func(r *row) { r.page = 5001 }, false},
		{"negative first section", func(r *row) { r.first = -1 }, false},
		{"last before first", func(r *row) { r.first, r.last, r.section = 2, 1, 1 }, false},
		{"section before first", func(r *row) { r.first, r.section = 1, 0 }, false},
		{"section after last", func(r *row) { r.section = 3 }, false},
		{"negative start", func(r *row) { r.start = -1 }, false},
		{"empty range", func(r *row) { r.end = r.start }, false},
		{"body marker", func(r *row) { r.body = "a\x02" }, false},
		{"title marker", func(r *row) { r.title = "a\x03" }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openSchemaDB(t)
			r := valid()
			tt.edit(&r)
			err := exec(t, db, `INSERT INTO document_chunks
				(hash, seq, page, first_section, last_section, section, start_byte, end_byte, title, body)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				r.hash, r.seq, r.page, r.first, r.last, r.section, r.start, r.end, r.title, r.body)
			if tt.wantOK && err != nil {
				t.Errorf("insert: unexpected error: %v", err)
			}
			if !tt.wantOK && err == nil {
				t.Error("insert: want a constraint error, got nil")
			}
			if tt.wantOK {
				if err := exec(t, db, `INSERT INTO document_chunks
					(hash, seq, page, first_section, last_section, section, start_byte, end_byte, body)
					VALUES (?, 1, 1, 0, 0, 0, 0, 1, 'again')`, r.hash); err == nil {
					t.Error("insert the same hash and seq twice: want a unique error, got nil")
				}
			}
		})
	}
}
