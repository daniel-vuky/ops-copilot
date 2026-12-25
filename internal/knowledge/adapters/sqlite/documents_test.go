package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// docNow is the upload time of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var docNow = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// hashOf returns a valid 64-character lower-case hex hash for n.
func hashOf(n int) string {
	return fmt.Sprintf("%064x", n)
}

// openDocs opens a database with the embedded migrations in a temp dir and
// returns it with a document repository on it.
func openDocs(t *testing.T) (*platformsqlite.DB, *Documents) {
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
	return db, NewDocuments(db)
}

// newDoc returns a live, extracting document with hash h uploaded at at.
func newDoc(h string, at time.Time) knowledge.Document {
	return knowledge.Document{
		Name:           "runbook.md",
		Type:           knowledge.TypeMarkdown,
		SizeBytes:      1024,
		Hash:           h,
		State:          knowledge.StateExtracting,
		UploadedAt:     at,
		UploadedBy:     "ana@example.test",
		UploadedByName: "Ana Example",
	}
}

// write runs fn in its own Write and returns the Write's error.
func write(t *testing.T, db *platformsqlite.DB, fn func(ctx context.Context) error) error {
	t.Helper()
	return db.Write(t.Context(), fn)
}

// mustInsert inserts d in its own Write and returns its id.
func mustInsert(t *testing.T, db *platformsqlite.DB, r *Documents, d knowledge.Document) int64 {
	t.Helper()
	var id int64
	err := write(t, db, func(ctx context.Context) error {
		var err error
		id, err = r.Insert(ctx, d)
		return err
	})
	if err != nil {
		t.Fatalf("Insert: %v", err)
	}
	return id
}

// mustSetJob records jobID as the current job of id in its own Write.
func mustSetJob(t *testing.T, db *platformsqlite.DB, r *Documents, id, jobID int64) {
	t.Helper()
	if err := write(t, db, func(ctx context.Context) error { return r.SetJob(ctx, id, jobID) }); err != nil {
		t.Fatalf("SetJob: %v", err)
	}
}

// mustDelete marks id deleted in its own Write.
func mustDelete(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) {
	t.Helper()
	err := write(t, db, func(ctx context.Context) error {
		return r.MarkDeleted(ctx, id, docNow.Add(time.Hour), "bo@example.test")
	})
	if err != nil {
		t.Fatalf("MarkDeleted: %v", err)
	}
}

// markExtracted runs MarkExtracted in its own Write.
func markExtracted(t *testing.T, db *platformsqlite.DB, r *Documents, id, jobID int64, h string,
	pages []knowledge.Page, state knowledge.State, textBytes int64,
) (bool, error) {
	t.Helper()
	var ok bool
	err := write(t, db, func(ctx context.Context) error {
		var err error
		ok, err = r.MarkExtracted(ctx, id, jobID, h, pages, state, textBytes)
		return err
	})
	return ok, err
}

// markFailed runs MarkFailed in its own Write.
func markFailed(t *testing.T, db *platformsqlite.DB, r *Documents, id, jobID int64, h, reason string) (bool, error) {
	t.Helper()
	var ok bool
	err := write(t, db, func(ctx context.Context) error {
		var err error
		ok, err = r.MarkFailed(ctx, id, jobID, h, reason)
		return err
	})
	return ok, err
}

// mustGet returns document id or fails the test.
func mustGet(t *testing.T, r *Documents, id int64) knowledge.Document {
	t.Helper()
	d, err := r.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("Get(%d): %v", id, err)
	}
	return d
}

// docString renders d with its DeletedAt dereferenced, for comparisons.
func docString(d knowledge.Document) string {
	del := "live"
	if d.DeletedAt != nil {
		del = d.DeletedAt.String()
	}
	d.DeletedAt = nil
	return fmt.Sprintf("%+v deleted=%s", d, del)
}

// storedPage is one row of document_pages.
type storedPage struct {
	page  int
	title sql.NullString
	text  string
}

// pagesOf returns the stored pages of h in page order.
func pagesOf(t *testing.T, db *platformsqlite.DB, h string) []storedPage {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(),
		"SELECT page, title, text FROM document_pages WHERE hash = ? ORDER BY page", h)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []storedPage
	for rows.Next() {
		var p storedPage
		if err := rows.Scan(&p.page, &p.title, &p.text); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// insertPage stores one page of h directly.
func insertPage(t *testing.T, db *platformsqlite.DB, h string, page int, text string) {
	t.Helper()
	err := write(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "INSERT INTO document_pages (hash, page, title, text) VALUES (?, ?, NULL, ?)",
			h, page, text)
		return err
	})
	if err != nil {
		t.Fatalf("insert page: %v", err)
	}
}

func TestInsertGetRoundTrip(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	want := newDoc(hashOf(1), docNow)
	want.Type = knowledge.TypePDF
	want.Name = "Guide.pdf"
	id := mustInsert(t, db, r, want)
	if id <= 0 {
		t.Fatalf("Insert id = %d, want > 0", id)
	}

	got := mustGet(t, r, id)
	want.ID = id
	if got.UploadedAt.Location() != time.UTC {
		t.Errorf("UploadedAt location = %v, want UTC", got.UploadedAt.Location())
	}
	if !got.UploadedAt.Equal(want.UploadedAt) {
		t.Errorf("UploadedAt = %v, want %v", got.UploadedAt, want.UploadedAt)
	}
	got.UploadedAt = want.UploadedAt
	if got.DeletedAt != nil {
		t.Errorf("DeletedAt = %v, want nil", got.DeletedAt)
	}
	got.DeletedAt = nil
	if got != want {
		t.Errorf("Get = %+v, want %+v", got, want)
	}

	// No job and no failure reason are stored as NULL, as the schema needs.
	var jobNull, reasonNull bool
	err := db.Reader().QueryRowContext(t.Context(),
		"SELECT job_id IS NULL, failure_reason IS NULL FROM documents WHERE id = ?", id).Scan(&jobNull, &reasonNull)
	if err != nil || !jobNull || !reasonNull {
		t.Errorf("job_id IS NULL, failure_reason IS NULL = %v, %v, %v; want true, true", jobNull, reasonNull, err)
	}
}

func TestGetUnknownIsNotFound(t *testing.T) {
	t.Parallel()
	_, r := openDocs(t)
	if _, err := r.Get(t.Context(), 42); !errors.Is(err, knowledge.ErrNotFound) {
		t.Errorf("Get(42) = %v, want ErrNotFound", err)
	}
}

func TestGetReturnsDeletedRow(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustDelete(t, db, r, id)

	got := mustGet(t, r, id)
	if got.DeletedAt == nil || !got.DeletedAt.Equal(docNow.Add(time.Hour)) || got.DeletedAt.Location() != time.UTC {
		t.Errorf("DeletedAt = %v, want %v in UTC", got.DeletedAt, docNow.Add(time.Hour))
	}
	if got.DeletedBy != "bo@example.test" {
		t.Errorf("DeletedBy = %q, want bo@example.test", got.DeletedBy)
	}
	if got.Hash != hashOf(1) || got.Name != "runbook.md" {
		t.Errorf("deleted row = %+v, want its hash and name kept", got)
	}
}

func TestLiveHashIsUnique(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	mustInsert(t, db, r, newDoc(hashOf(1), docNow))

	err := write(t, db, func(ctx context.Context) error {
		_, err := r.Insert(ctx, newDoc(hashOf(1), docNow))
		return err
	})
	assertUniqueHash(t, "second live Insert", err)

	// UpdateFile cannot move a live document onto another live document's
	// hash either.
	other := mustInsert(t, db, r, newDoc(hashOf(2), docNow))
	d := newDoc(hashOf(1), docNow)
	d.ID = other
	err = write(t, db, func(ctx context.Context) error { return r.UpdateFile(ctx, d) })
	assertUniqueHash(t, "UpdateFile onto a live hash", err)
}

// assertUniqueHash fails unless err comes from the unique index on the hash
// of live documents.
func assertUniqueHash(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed: documents.hash") {
		t.Errorf("%s = %v, want the UNIQUE constraint on documents.hash", what, err)
	}
}

// TestUpdateFileFailedDocumentWithItsOwnHash checks the retry of ADR 0008
// §2: a failed document replaced by its own file is not refused by the
// unique index.
func TestUpdateFileFailedDocumentWithItsOwnHash(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustSetJob(t, db, r, id, 7)
	if ok, err := markFailed(t, db, r, id, 7, hashOf(1), knowledge.ReasonUnparseable); err != nil || !ok {
		t.Fatalf("MarkFailed = %v, %v", ok, err)
	}
	d := newDoc(hashOf(1), docNow.Add(time.Hour))
	d.ID = id
	if err := write(t, db, func(ctx context.Context) error { return r.UpdateFile(ctx, d) }); err != nil {
		t.Fatalf("UpdateFile with the same hash: %v", err)
	}
	if got := mustGet(t, r, id); got.State != knowledge.StateExtracting || got.FailureReason != "" {
		t.Errorf("after retry = %q %q, want extracting and no reason", got.State, got.FailureReason)
	}
}

func TestDeletedAndLiveRowMayShareHash(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	first := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustDelete(t, db, r, first)
	second := mustInsert(t, db, r, newDoc(hashOf(1), docNow))

	got, ok, err := r.LiveByHash(t.Context(), hashOf(1))
	if err != nil || !ok || got.ID != second {
		t.Errorf("LiveByHash = %d, %v, %v; want %d, true, nil", got.ID, ok, err, second)
	}
}

func TestIDsAreNeverReused(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	a := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	b := mustInsert(t, db, r, newDoc(hashOf(2), docNow))
	mustDelete(t, db, r, b)
	c := mustInsert(t, db, r, newDoc(hashOf(3), docNow))
	if a >= b || b >= c {
		t.Fatalf("ids = %d, %d, %d; want increasing", a, b, c)
	}

	// Rows are never removed; even if the highest row were, AUTOINCREMENT
	// keeps its id from coming back.
	err := write(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "DELETE FROM documents WHERE id = ?", c)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	d := mustInsert(t, db, r, newDoc(hashOf(4), docNow))
	if d <= c {
		t.Errorf("id after removing %d = %d, want > %d", c, d, c)
	}
}

func TestLiveByHash(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	if _, ok, err := r.LiveByHash(t.Context(), hashOf(1)); err != nil || ok {
		t.Errorf("LiveByHash on empty = %v, %v; want false, nil", ok, err)
	}
	id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	got, ok, err := r.LiveByHash(t.Context(), hashOf(1))
	if err != nil || !ok || got.ID != id || got.Hash != hashOf(1) {
		t.Errorf("LiveByHash = %+v, %v, %v; want doc %d", got, ok, err, id)
	}
	mustDelete(t, db, r, id)
	if _, ok, err := r.LiveByHash(t.Context(), hashOf(1)); err != nil || ok {
		t.Errorf("LiveByHash after delete = %v, %v; want false, nil", ok, err)
	}
}

func TestListLiveOrder(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	early := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	lateA := mustInsert(t, db, r, newDoc(hashOf(2), docNow.Add(time.Minute)))
	lateB := mustInsert(t, db, r, newDoc(hashOf(3), docNow.Add(time.Minute)))
	gone := mustInsert(t, db, r, newDoc(hashOf(4), docNow.Add(time.Hour)))
	mustDelete(t, db, r, gone)

	list, err := r.ListLive(t.Context())
	if err != nil {
		t.Fatalf("ListLive: %v", err)
	}
	var ids []int64
	for _, d := range list {
		ids = append(ids, d.ID)
	}
	want := []int64{lateB, lateA, early}
	if fmt.Sprint(ids) != fmt.Sprint(want) {
		t.Errorf("ListLive ids = %v, want %v", ids, want)
	}

	_, empty := openDocs(t)
	if list, err := empty.ListLive(t.Context()); err != nil || list == nil || len(list) != 0 {
		t.Errorf("ListLive on empty = %#v, %v; want an empty non-nil slice", list, err)
	}
}

func TestLiveBytesIgnoreDeletedRows(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	if n, err := r.LiveBytes(t.Context()); err != nil || n != 0 {
		t.Errorf("LiveBytes on empty = %d, %v; want 0", n, err)
	}
	if n, err := r.LiveTextBytes(t.Context()); err != nil || n != 0 {
		t.Errorf("LiveTextBytes on empty = %d, %v; want 0", n, err)
	}

	add := func(h string, size, text int64) int64 {
		d := newDoc(h, docNow)
		d.SizeBytes = size
		id := mustInsert(t, db, r, d)
		mustSetJob(t, db, r, id, 7)
		ok, err := markExtracted(t, db, r, id, 7, h, []knowledge.Page{{Number: 1, Text: "x"}},
			knowledge.StateExtracted, text)
		if err != nil || !ok {
			t.Fatalf("MarkExtracted = %v, %v", ok, err)
		}
		return id
	}
	add(hashOf(1), 100, 10)
	add(hashOf(2), 200, 20)
	gone := add(hashOf(3), 400, 40)
	mustDelete(t, db, r, gone)

	if n, err := r.LiveBytes(t.Context()); err != nil || n != 300 {
		t.Errorf("LiveBytes = %d, %v; want 300", n, err)
	}
	if n, err := r.LiveTextBytes(t.Context()); err != nil || n != 30 {
		t.Errorf("LiveTextBytes = %d, %v; want 30", n, err)
	}
}

func TestTotals(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	if got, err := r.Totals(t.Context()); err != nil || got != (knowledge.Totals{}) {
		t.Errorf("Totals on empty = %+v, %v; want zeros", got, err)
	}

	add := func(n int, state knowledge.State, size int64) int64 {
		d := newDoc(hashOf(n), docNow)
		d.State = state
		d.SizeBytes = size
		if state == knowledge.StateFailed {
			d.FailureReason = knowledge.ReasonUnparseable
		}
		return mustInsert(t, db, r, d)
	}
	// Each size is its own bit, so a wrong sum names the document.
	add(1, knowledge.StateExtracting, 1)
	add(2, knowledge.StateExtracted, 2)
	add(3, knowledge.StateIndexed, 4)
	add(4, knowledge.StateNoText, 8)
	add(5, knowledge.StateFailed, 16)
	mustDelete(t, db, r, add(6, knowledge.StateNoText, 32))

	want := knowledge.Totals{Count: 5, SizeBytes: 31, WithoutText: 1}
	if got, err := r.Totals(t.Context()); err != nil || got != want {
		t.Errorf("Totals = %+v, %v; want %+v", got, err, want)
	}
}

func TestLiveHashes(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustInsert(t, db, r, newDoc(hashOf(2), docNow))
	gone := mustInsert(t, db, r, newDoc(hashOf(3), docNow))
	mustDelete(t, db, r, gone)

	got, err := r.LiveHashes(t.Context())
	if err != nil {
		t.Fatalf("LiveHashes: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("LiveHashes = %v, want 2 hashes", got)
	}
	for _, h := range []string{hashOf(1), hashOf(2)} {
		if _, ok := got[h]; !ok {
			t.Errorf("LiveHashes misses %s", h)
		}
	}
}

func TestUpdateFile(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustSetJob(t, db, r, id, 7)
	if ok, err := markFailed(t, db, r, id, 7, hashOf(1), knowledge.ReasonUnparseable); err != nil || !ok {
		t.Fatalf("MarkFailed = %v, %v", ok, err)
	}

	repl := knowledge.Document{
		ID:             id,
		Name:           "Design.drawio",
		Type:           knowledge.TypeDrawio,
		SizeBytes:      2048,
		Hash:           hashOf(2),
		State:          knowledge.StateExtracted, // ignored
		FailureReason:  "ignored",
		TextBytes:      99, // ignored
		JobID:          99, // ignored
		UploadedAt:     docNow.Add(time.Hour),
		UploadedBy:     "bo@example.test",
		UploadedByName: "Bo Example",
	}
	if err := write(t, db, func(ctx context.Context) error { return r.UpdateFile(ctx, repl) }); err != nil {
		t.Fatalf("UpdateFile: %v", err)
	}
	got := mustGet(t, r, id)
	if got.Name != repl.Name || got.Type != repl.Type || got.SizeBytes != repl.SizeBytes || got.Hash != repl.Hash ||
		!got.UploadedAt.Equal(repl.UploadedAt) || got.UploadedBy != repl.UploadedBy ||
		got.UploadedByName != repl.UploadedByName {
		t.Errorf("after UpdateFile = %+v, want the file and uploader of %+v", got, repl)
	}
	if got.State != knowledge.StateExtracting || got.TextBytes != 0 || got.FailureReason != "" {
		t.Errorf("after UpdateFile state, text, reason = %q, %d, %q; want extracting, 0, none",
			got.State, got.TextBytes, got.FailureReason)
	}
	if got.JobID != 0 {
		t.Errorf("after UpdateFile JobID = %d, want 0 (no current job until SetJob)", got.JobID)
	}
	var jobNull bool
	err := db.Reader().QueryRowContext(t.Context(), "SELECT job_id IS NULL FROM documents WHERE id = ?", id).
		Scan(&jobNull)
	if err != nil || !jobNull {
		t.Errorf("job_id IS NULL = %v, %v; want true", jobNull, err)
	}
}

// TestUpdateFileResetsTextBytes checks that a replaced document's text no
// longer counts towards the library text limit.
func TestUpdateFileResetsTextBytes(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustSetJob(t, db, r, id, 7)
	ok, err := markExtracted(t, db, r, id, 7, hashOf(1), []knowledge.Page{{Number: 1, Text: "hello"}},
		knowledge.StateExtracted, 500)
	if err != nil || !ok {
		t.Fatalf("MarkExtracted = %v, %v", ok, err)
	}
	if n, err := r.LiveTextBytes(t.Context()); err != nil || n != 500 {
		t.Fatalf("LiveTextBytes before = %d, %v; want 500", n, err)
	}
	d := newDoc(hashOf(2), docNow.Add(time.Hour))
	d.ID = id
	if err := write(t, db, func(ctx context.Context) error { return r.UpdateFile(ctx, d) }); err != nil {
		t.Fatalf("UpdateFile: %v", err)
	}
	if got := mustGet(t, r, id); got.TextBytes != 0 {
		t.Errorf("TextBytes after UpdateFile = %d, want 0", got.TextBytes)
	}
	if n, err := r.LiveTextBytes(t.Context()); err != nil || n != 0 {
		t.Errorf("LiveTextBytes after UpdateFile = %d, %v; want 0", n, err)
	}
}

func TestLiveOnlyWritesRefuseUnknownAndDeleted(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	gone := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustDelete(t, db, r, gone)

	for _, id := range []int64{gone, 42} {
		d := newDoc(hashOf(2), docNow)
		d.ID = id
		writes := map[string]func(ctx context.Context) error{
			"UpdateFile": func(ctx context.Context) error { return r.UpdateFile(ctx, d) },
			"SetJob":     func(ctx context.Context) error { return r.SetJob(ctx, id, 1) },
			"MarkDeleted": func(ctx context.Context) error {
				return r.MarkDeleted(ctx, id, docNow.Add(2*time.Hour), "cy@example.test")
			},
		}
		for name, fn := range writes {
			if err := write(t, db, fn); !errors.Is(err, knowledge.ErrNotFound) {
				t.Errorf("%s(%d) = %v, want ErrNotFound", name, id, err)
			}
		}
	}
	// The deleted row keeps its first deletion.
	got := mustGet(t, r, gone)
	if got.DeletedBy != "bo@example.test" || got.Hash != hashOf(1) {
		t.Errorf("deleted row = %+v, want it unchanged", got)
	}
}

func TestSetJob(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustSetJob(t, db, r, id, 11)
	if got := mustGet(t, r, id); got.JobID != 11 {
		t.Errorf("JobID = %d, want 11", got.JobID)
	}
	mustSetJob(t, db, r, id, 12)
	if got := mustGet(t, r, id); got.JobID != 12 {
		t.Errorf("JobID = %d, want 12", got.JobID)
	}
	for _, job := range []int64{0, -1} {
		if err := write(t, db, func(ctx context.Context) error { return r.SetJob(ctx, id, job) }); err == nil {
			t.Errorf("SetJob(%d) succeeded, want an error", job)
		}
	}
	if got := mustGet(t, r, id); got.JobID != 12 {
		t.Errorf("JobID after refused SetJob = %d, want 12", got.JobID)
	}
}

func TestMarkExtractedWritesPagesInBatchesAndReplacesOldOnes(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	h := hashOf(1)
	id := mustInsert(t, db, r, newDoc(h, docNow))
	mustSetJob(t, db, r, id, 7)
	// Pages left from an earlier extraction of the same hash.
	insertPage(t, db, h, 1, "old first")
	insertPage(t, db, h, 300, "old last")
	// Another hash's pages stay.
	insertPage(t, db, hashOf(2), 1, "other")

	var pages []knowledge.Page
	for i := 1; i <= 250; i++ {
		p := knowledge.Page{Number: i, Text: fmt.Sprintf("text %d", i)}
		if i%2 == 0 {
			p.Title = fmt.Sprintf("Page %d", i)
		}
		pages = append(pages, p)
	}
	ok, err := markExtracted(t, db, r, id, 7, h, pages, knowledge.StateExtracted, 12345)
	if err != nil || !ok {
		t.Fatalf("MarkExtracted = %v, %v; want true, nil", ok, err)
	}

	got := pagesOf(t, db, h)
	if len(got) != 250 {
		t.Fatalf("stored %d pages, want 250", len(got))
	}
	for i, p := range got {
		n := i + 1
		if p.page != n || p.text != fmt.Sprintf("text %d", n) {
			t.Fatalf("page %d = %d %q", n, p.page, p.text)
		}
		if n%2 == 0 {
			if !p.title.Valid || p.title.String != fmt.Sprintf("Page %d", n) {
				t.Errorf("page %d title = %v, want %q", n, p.title, fmt.Sprintf("Page %d", n))
			}
		} else if p.title.Valid {
			t.Errorf("page %d title = %q, want NULL", n, p.title.String)
		}
	}
	if other := pagesOf(t, db, hashOf(2)); len(other) != 1 {
		t.Errorf("other hash pages = %d, want 1", len(other))
	}
	d := mustGet(t, r, id)
	if d.State != knowledge.StateExtracted || d.TextBytes != 12345 || d.FailureReason != "" {
		t.Errorf("after MarkExtracted = %q %d %q, want extracted 12345 none", d.State, d.TextBytes, d.FailureReason)
	}
}

func TestMarkExtractedNoText(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	h := hashOf(1)
	id := mustInsert(t, db, r, newDoc(h, docNow))
	mustSetJob(t, db, r, id, 7)
	insertPage(t, db, h, 1, "old")
	ok, err := markExtracted(t, db, r, id, 7, h, nil, knowledge.StateNoText, 0)
	if err != nil || !ok {
		t.Fatalf("MarkExtracted = %v, %v", ok, err)
	}
	if got := pagesOf(t, db, h); len(got) != 0 {
		t.Errorf("pages = %d, want 0", len(got))
	}
	if d := mustGet(t, r, id); d.State != knowledge.StateNoText {
		t.Errorf("state = %q, want no_text", d.State)
	}
}

func TestMarkExtractedRefusesOtherStates(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustSetJob(t, db, r, id, 7)
	for _, s := range []knowledge.State{knowledge.StateExtracting, knowledge.StateFailed, "bogus"} {
		if _, err := markExtracted(t, db, r, id, 7, hashOf(1), nil, s, 0); err == nil {
			t.Errorf("MarkExtracted with state %q succeeded, want an error", s)
		}
	}
	if d := mustGet(t, r, id); d.State != knowledge.StateExtracting {
		t.Errorf("state = %q, want extracting", d.State)
	}
}

func TestMarkFailed(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	mustSetJob(t, db, r, id, 7)
	if _, err := markFailed(t, db, r, id, 7, hashOf(1), ""); err == nil {
		t.Error("MarkFailed with no reason succeeded, want an error")
	}
	ok, err := markFailed(t, db, r, id, 7, hashOf(1), knowledge.ReasonTimeLimit)
	if err != nil || !ok {
		t.Fatalf("MarkFailed = %v, %v; want true, nil", ok, err)
	}
	d := mustGet(t, r, id)
	if d.State != knowledge.StateFailed || d.FailureReason != knowledge.ReasonTimeLimit {
		t.Errorf("after MarkFailed = %q %q, want failed %q", d.State, d.FailureReason, knowledge.ReasonTimeLimit)
	}
}

// TestMarkConditions checks that MarkExtracted and MarkFailed return false
// and write nothing unless the job is current, the document is live, holds
// the hash and is extracting (ADR 0008 §8); MarkFailed also applies to an
// extracted document (ADR 0010 §5), which TestMarkFailedFromExtracted covers.
func TestMarkConditions(t *testing.T) {
	t.Parallel()
	type setup struct {
		jobID int64
		hash  string
	}
	cases := []struct {
		name    string
		noJob   bool
		prepare func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64)
		call    setup
		// only names the one method the case applies to; "" means both.
		only string
	}{
		{name: "wrong job", call: setup{jobID: 8, hash: hashOf(1)}},
		{name: "no job yet", noJob: true, call: setup{jobID: 0, hash: hashOf(1)}},
		{name: "other hash", call: setup{jobID: 7, hash: hashOf(2)}},
		{
			name:    "deleted row",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) { mustDelete(t, db, r, id) },
			call:    setup{jobID: 7, hash: hashOf(1)},
		},
		{
			name: "state extracted",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) {
				if ok, err := markExtracted(t, db, r, id, 7, hashOf(1),
					[]knowledge.Page{{Number: 1, Text: "kept"}}, knowledge.StateExtracted, 4); err != nil || !ok {
					t.Fatalf("MarkExtracted = %v, %v", ok, err)
				}
			},
			call: setup{jobID: 7, hash: hashOf(1)},
			only: "MarkExtracted",
		},
		{
			name: "final state indexed",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) {
				if ok, err := markExtracted(t, db, r, id, 7, hashOf(1),
					[]knowledge.Page{{Number: 1, Text: "kept"}}, knowledge.StateExtracted, 4); err != nil || !ok {
					t.Fatalf("MarkExtracted = %v, %v", ok, err)
				}
				if ok, err := markIndexed(t, db, r, id, 7, hashOf(1), 1); err != nil || !ok {
					t.Fatalf("MarkIndexed = %v, %v", ok, err)
				}
			},
			call: setup{jobID: 7, hash: hashOf(1)},
		},
		{
			name: "final state no_text",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) {
				if ok, err := markExtracted(t, db, r, id, 7, hashOf(1), nil, knowledge.StateNoText, 0); err != nil || !ok {
					t.Fatalf("MarkExtracted = %v, %v", ok, err)
				}
			},
			call: setup{jobID: 7, hash: hashOf(1)},
		},
		{
			name: "final state failed",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) {
				if ok, err := markFailed(t, db, r, id, 7, hashOf(1), knowledge.ReasonUnparseable); err != nil || !ok {
					t.Fatalf("MarkFailed = %v, %v", ok, err)
				}
			},
			call: setup{jobID: 7, hash: hashOf(1)},
		},
		{
			name: "unknown document",
			call: setup{jobID: 7, hash: hashOf(1)},
		},
	}
	for _, tc := range cases {
		for _, method := range []string{"MarkExtracted", "MarkFailed"} {
			if tc.only != "" && tc.only != method {
				continue
			}
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				t.Parallel()
				db, r := openDocs(t)
				id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
				if !tc.noJob {
					mustSetJob(t, db, r, id, 7)
				}
				if tc.prepare != nil {
					tc.prepare(t, db, r, id)
				}
				target := id
				if tc.name == "unknown document" {
					target = id + 100
				}
				before := mustGet(t, r, id)
				pagesBefore := pagesOf(t, db, hashOf(1))

				var (
					ok  bool
					err error
				)
				if method == "MarkExtracted" {
					ok, err = markExtracted(t, db, r, target, tc.call.jobID, tc.call.hash,
						[]knowledge.Page{{Number: 1, Text: "new"}}, knowledge.StateExtracted, 3)
				} else {
					ok, err = markFailed(t, db, r, target, tc.call.jobID, tc.call.hash, knowledge.ReasonFailed)
				}
				if err != nil || ok {
					t.Fatalf("%s = %v, %v; want false, nil", method, ok, err)
				}
				after := mustGet(t, r, id)
				if docString(after) != docString(before) {
					t.Errorf("row changed: %+v, want %+v", after, before)
				}
				if got := pagesOf(t, db, hashOf(1)); fmt.Sprint(got) != fmt.Sprint(pagesBefore) {
					t.Errorf("pages changed: %v, want %v", got, pagesBefore)
				}
				if got := pagesOf(t, db, hashOf(2)); len(got) != 0 {
					t.Errorf("pages of the other hash = %v, want none", got)
				}
			})
		}
	}
}

func TestMarkDeletedKeepsRow(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	if err := write(t, db, func(ctx context.Context) error {
		return r.MarkDeleted(ctx, id, time.Time{}, "bo@example.test")
	}); err == nil {
		t.Error("MarkDeleted with a zero time succeeded, want an error")
	}
	mustDelete(t, db, r, id)
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), "SELECT count(*) FROM documents").Scan(&n); err != nil || n != 1 {
		t.Errorf("documents rows = %d, %v; want 1", n, err)
	}
}

// A deleted document has a chunk count of 0, as in every state but a
// live indexed one (ADR 0010 §5); its state is kept.
func TestMarkDeletedResetsChunkCount(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := indexedDoc(t, db, r, hashOf(1), "a.md", textChunk(1, 1, "", "one"), textChunk(2, 1, "", "two"))
	if d, err := r.Get(t.Context(), id); err != nil || d.ChunkCount != 2 {
		t.Fatalf("before delete: %+v, %v; want 2 chunks", d, err)
	}
	mustDelete(t, db, r, id)
	d, err := r.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if d.DeletedAt == nil || d.ChunkCount != 0 || d.State != knowledge.StateIndexed {
		t.Errorf("after delete: %+v; want deleted, indexed, 0 chunks", d)
	}
}

func TestDeletePages(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	insertPage(t, db, hashOf(1), 1, "a")
	insertPage(t, db, hashOf(1), 2, "b")
	insertPage(t, db, hashOf(2), 1, "c")
	if err := write(t, db, func(ctx context.Context) error { return r.DeletePages(ctx, hashOf(1)) }); err != nil {
		t.Fatalf("DeletePages: %v", err)
	}
	if got := pagesOf(t, db, hashOf(1)); len(got) != 0 {
		t.Errorf("pages of deleted hash = %v, want none", got)
	}
	if got := pagesOf(t, db, hashOf(2)); len(got) != 1 {
		t.Errorf("pages of other hash = %v, want 1", got)
	}
}

func TestReadsInsideWriteSeeUncommittedRows(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	err := write(t, db, func(ctx context.Context) error {
		id, err := r.Insert(ctx, newDoc(hashOf(1), docNow))
		if err != nil {
			return err
		}
		if _, err := r.Get(ctx, id); err != nil {
			return fmt.Errorf("Get in Write: %w", err)
		}
		if _, ok, err := r.LiveByHash(ctx, hashOf(1)); err != nil || !ok {
			return fmt.Errorf("LiveByHash in Write = %v, %w", ok, err)
		}
		if n, err := r.LiveBytes(ctx); err != nil || n != 1024 {
			return fmt.Errorf("LiveBytes in Write = %d, %w", n, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWritesOutsideWriteFail(t *testing.T) {
	t.Parallel()
	_, r := openDocs(t)
	ctx := t.Context()
	d := newDoc(hashOf(1), docNow)
	d.ID = 1
	writes := map[string]func() error{
		"Insert":     func() error { _, err := r.Insert(ctx, d); return err },
		"UpdateFile": func() error { return r.UpdateFile(ctx, d) },
		"SetJob":     func() error { return r.SetJob(ctx, 1, 1) },
		"MarkExtracted": func() error {
			_, err := r.MarkExtracted(ctx, 1, 1, hashOf(1), nil, knowledge.StateNoText, 0)
			return err
		},
		"MarkFailed": func() error {
			_, err := r.MarkFailed(ctx, 1, 1, hashOf(1), knowledge.ReasonFailed)
			return err
		},
		"MarkDeleted":  func() error { return r.MarkDeleted(ctx, 1, docNow, "bo@example.test") },
		"DeletePages":  func() error { return r.DeletePages(ctx, hashOf(1)) },
		"DeleteChunks": func() error { return r.DeleteChunks(ctx, hashOf(1)) },
		"InsertChunks": func() error { return r.InsertChunks(ctx, hashOf(1), []knowledge.Chunk{chunk(1, "x")}) },
		"StillIndexing": func() error {
			_, err := r.StillIndexing(ctx, 1, 1, hashOf(1))
			return err
		},
		"MarkIndexed": func() error {
			_, err := r.MarkIndexed(ctx, 1, 1, hashOf(1), 1)
			return err
		},
	}
	for name, fn := range writes {
		if err := fn(); !errors.Is(err, store.ErrNoWriteTx) {
			t.Errorf("%s outside Write = %v, want ErrNoWriteTx", name, err)
		}
	}
}

// TestInsertRequiresUploadedAt checks that a zero time never reaches the
// table as 1 Jan 1 AD.
func TestInsertRequiresUploadedAt(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	d := newDoc(hashOf(1), time.Time{})
	err := write(t, db, func(ctx context.Context) error { _, err := r.Insert(ctx, d); return err })
	if err == nil || !strings.Contains(err.Error(), "UploadedAt") {
		t.Errorf("Insert with zero UploadedAt = %v, want an UploadedAt error", err)
	}
}

// countingQuerier wraps a Querier and records the argument count of each
// ExecContext.
type countingQuerier struct {
	platformsqlite.Querier
	execArgs []int
}

func (c *countingQuerier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	c.execArgs = append(c.execArgs, len(args))
	return c.Querier.ExecContext(ctx, query, args...)
}

func TestInsertPageBatches(t *testing.T) {
	t.Parallel()
	db, _ := openDocs(t)
	pages := make([]knowledge.Page, 250)
	for i := range pages {
		pages[i] = knowledge.Page{Number: i + 1, Text: fmt.Sprintf("text %d", i+1)}
	}
	var batches, empty []int
	err := write(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		c := &countingQuerier{Querier: q}
		if err := insertPageBatches(ctx, c, hashOf(1), pages); err != nil {
			return err
		}
		batches = c.execArgs

		c = &countingQuerier{Querier: q}
		if err := insertPageBatches(ctx, c, hashOf(2), nil); err != nil {
			return err
		}
		if err := insertPages(ctx, c, hashOf(2), nil); err != nil {
			return err
		}
		empty = c.execArgs
		return nil
	})
	if err != nil {
		t.Fatalf("insert pages: %v", err)
	}
	if fmt.Sprint(batches) != "[500 500 250]" {
		t.Errorf("INSERT argument counts = %v, want [500 500 250]", batches)
	}
	if len(empty) != 0 {
		t.Errorf("no pages ran %d statements, want none", len(empty))
	}
	if got := pagesOf(t, db, hashOf(1)); len(got) != 250 {
		t.Errorf("stored %d pages, want 250", len(got))
	}
}

// migrationsThrough returns the embedded migrations up to version last, so
// a test can build a database as an older binary left it.
func migrationsThrough(t *testing.T, last int) fstest.MapFS {
	t.Helper()
	src := platformsqlite.EmbeddedMigrations()
	entries, err := fs.ReadDir(src, ".")
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, e := range entries {
		var v int
		if _, err := fmt.Sscanf(e.Name(), "%04d_", &v); err != nil || v > last {
			continue
		}
		data, err := fs.ReadFile(src, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = &fstest.MapFile{Data: data}
	}
	if len(out) != last {
		t.Fatalf("found %d migrations up to %d, want %d", len(out), last, last)
	}
	return out
}

// openAt opens the database in dir with migrations. The caller closes it.
func openAt(t *testing.T, dir string, migrations fs.FS) *platformsqlite.DB {
	t.Helper()
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        dir,
		Migrations: migrations,
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return db
}

// execSQL runs one statement in its own Write.
func execSQL(t *testing.T, db *platformsqlite.DB, query string, args ...any) {
	t.Helper()
	err := write(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
	if err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

// v3Doc inserts a document row into a 0003 schema and returns its id.
// state is its state; reason, deletedAt and textBytes are bound as given.
func v3Doc(t *testing.T, db *platformsqlite.DB, h, state string, reason any, textBytes int64, jobID int64,
	deletedAt any,
) int64 {
	t.Helper()
	var deletedBy any
	if deletedAt != nil {
		deletedBy = "bo@example.test"
	}
	var id int64
	err := write(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		res, err := q.ExecContext(ctx, `INSERT INTO documents
			(name, type, size_bytes, hash, state, failure_reason, text_bytes, job_id,
			 uploaded_at, uploaded_by, uploaded_by_name, deleted_at, deleted_by)
			VALUES ('runbook.md', 'markdown', 10, ?, ?, ?, ?, ?, ?, 'ana@example.test', 'Ana Example', ?, ?)`,
			h, state, reason, textBytes, jobID, docNow.UnixMilli(), deletedAt, deletedBy)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		t.Fatalf("insert 0003 document: %v", err)
	}
	return id
}

// v3Rows renders every documents row in the columns of migration 0003, by
// id, so a migration can be checked to keep them.
func v3Rows(t *testing.T, db *platformsqlite.DB) string {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), `SELECT id, name, type, size_bytes, hash, state,
		failure_reason, text_bytes, job_id, uploaded_at, uploaded_by, uploaded_by_name, deleted_at, deleted_by
		FROM documents ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var b strings.Builder
	for rows.Next() {
		vals := make([]any, 14)
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&b, vals...)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// sequenceOf returns the AUTOINCREMENT sequence of table, and false when it
// has none.
func sequenceOf(t *testing.T, db *platformsqlite.DB, table string) (int64, bool) {
	t.Helper()
	var seq int64
	err := db.Reader().QueryRowContext(t.Context(), "SELECT seq FROM sqlite_sequence WHERE name = ?", table).
		Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return seq, true
}

// TestMigrationResetsExtracted checks ADR 0010 §5: migration 0004 sets every
// live extracted document back to extracting, with no pages and a text size
// of 0, and leaves the other states and deleted rows alone.
func TestMigrationResetsExtracted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old := openAt(t, dir, migrationsThrough(t, 3))
	extracted := v3Doc(t, old, hashOf(1), "extracted", nil, 12, 5, nil)
	noText := v3Doc(t, old, hashOf(2), "no_text", nil, 0, 6, nil)
	failed := v3Doc(t, old, hashOf(3), "failed", knowledge.ReasonUnparseable, 0, 7, nil)
	gone := v3Doc(t, old, hashOf(4), "extracted", nil, 9, 8, docNow.Add(time.Hour).UnixMilli())
	extracting := v3Doc(t, old, hashOf(5), "extracting", nil, 0, 9, nil)
	insertPage(t, old, hashOf(1), 1, "first")
	insertPage(t, old, hashOf(1), 2, "second")
	insertPage(t, old, hashOf(4), 1, "deleted document")
	insertPage(t, old, hashOf(6), 1, "no document")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	db := openAt(t, dir, platformsqlite.EmbeddedMigrations())
	t.Cleanup(func() { _ = db.Close() })
	r := NewDocuments(db)

	d := mustGet(t, r, extracted)
	if d.State != knowledge.StateExtracting || d.TextBytes != 0 || d.ChunkCount != 0 || d.JobID != 5 {
		t.Errorf("extracted document after 0004 = %+v, want extracting, text 0, chunks 0, job 5", d)
	}
	if got := pagesOf(t, db, hashOf(1)); len(got) != 0 {
		t.Errorf("pages of the reset document = %v, want none", got)
	}
	if d := mustGet(t, r, noText); d.State != knowledge.StateNoText || d.JobID != 6 {
		t.Errorf("no_text document after 0004 = %+v, want it unchanged", d)
	}
	if d := mustGet(t, r, failed); d.State != knowledge.StateFailed || d.FailureReason != knowledge.ReasonUnparseable {
		t.Errorf("failed document after 0004 = %+v, want it unchanged", d)
	}
	if d := mustGet(t, r, gone); d.State != knowledge.StateExtracted || d.TextBytes != 9 || d.DeletedAt == nil {
		t.Errorf("deleted extracted document after 0004 = %+v, want it unchanged", d)
	}
	if got := pagesOf(t, db, hashOf(4)); len(got) != 1 {
		t.Errorf("pages of the deleted document = %v, want 1", got)
	}
	if got := pagesOf(t, db, hashOf(6)); len(got) != 1 {
		t.Errorf("pages of a hash with no document = %v, want 1", got)
	}
	if d := mustGet(t, r, extracting); d.State != knowledge.StateExtracting || d.JobID != 9 {
		t.Errorf("extracting document after 0004 = %+v, want it unchanged", d)
	}
}

// TestMigrationKeepsNumbers checks that the rebuild of documents in 0004
// keeps every row and column and the AUTOINCREMENT sequence, so a document
// number is never reused (ADR 0008 §2).
func TestMigrationKeepsNumbers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// seed fills the 0003 database.
		seed    func(t *testing.T, db *platformsqlite.DB)
		wantSeq bool
		wantID  int64
	}{
		{name: "empty table never used", seed: func(*testing.T, *platformsqlite.DB) {}, wantID: 1},
		{
			name: "empty table after removal",
			seed: func(t *testing.T, db *platformsqlite.DB) {
				v3Doc(t, db, hashOf(1), "extracting", nil, 0, 1, nil)
				v3Doc(t, db, hashOf(2), "extracting", nil, 0, 2, nil)
				execSQL(t, db, "DELETE FROM documents")
			},
			wantSeq: true, wantID: 3,
		},
		{
			name: "sequence at the highest id",
			seed: func(t *testing.T, db *platformsqlite.DB) {
				v3Doc(t, db, hashOf(1), "no_text", nil, 0, 1, nil)
				v3Doc(t, db, hashOf(2), "failed", knowledge.ReasonFailed, 0, 2, docNow.UnixMilli())
				v3Doc(t, db, hashOf(3), "extracting", nil, 0, 3, nil)
			},
			wantSeq: true, wantID: 4,
		},
		{
			name: "sequence above the highest id",
			seed: func(t *testing.T, db *platformsqlite.DB) {
				v3Doc(t, db, hashOf(1), "no_text", nil, 0, 1, nil)
				v3Doc(t, db, hashOf(2), "extracting", nil, 0, 2, nil)
				execSQL(t, db, "UPDATE sqlite_sequence SET seq = 50 WHERE name = 'documents'")
			},
			wantSeq: true, wantID: 51,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			old := openAt(t, dir, migrationsThrough(t, 3))
			tc.seed(t, old)
			before := v3Rows(t, old)
			seqBefore, _ := sequenceOf(t, old, "documents")
			if err := old.Close(); err != nil {
				t.Fatal(err)
			}

			db := openAt(t, dir, platformsqlite.EmbeddedMigrations())
			t.Cleanup(func() { _ = db.Close() })
			if after := v3Rows(t, db); after != before {
				t.Errorf("rows after 0004:\n%s\nwant:\n%s", after, before)
			}
			seq, ok := sequenceOf(t, db, "documents")
			if ok != tc.wantSeq || seq != seqBefore {
				t.Errorf("documents sequence = %d, %v; want %d, %v", seq, ok, seqBefore, tc.wantSeq)
			}
			if _, ok := sequenceOf(t, db, "documents_new"); ok {
				t.Error("sqlite_sequence keeps a documents_new row")
			}
			r := NewDocuments(db)
			if id := mustInsert(t, db, r, newDoc(hashOf(9), docNow)); id != tc.wantID {
				t.Errorf("first id after 0004 = %d, want %d", id, tc.wantID)
			}
		})
	}
}

// extractedDoc inserts a live document of h with job 7, records pages for
// it and returns its id. It is left extracted.
func extractedDoc(t *testing.T, db *platformsqlite.DB, r *Documents, h string, pages []knowledge.Page,
	textBytes int64,
) int64 {
	t.Helper()
	id := mustInsert(t, db, r, newDoc(h, docNow))
	mustSetJob(t, db, r, id, 7)
	ok, err := markExtracted(t, db, r, id, 7, h, pages, knowledge.StateExtracted, textBytes)
	if err != nil || !ok {
		t.Fatalf("MarkExtracted = %v, %v", ok, err)
	}
	return id
}

func TestHeadingsRoundTrip(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	h := hashOf(1)
	pages := []knowledge.Page{
		{Number: 1, Text: "# Intro\nbody\n## Détails \"x\"\nmore", Headings: []knowledge.Heading{
			{Offset: 0, Level: 1, Title: "Intro"},
			{Offset: 13, Level: 2, Title: `Détails "x"`},
		}},
		{Number: 2, Title: "Plain", Text: "no headings"},
		{Number: 4, Text: "x", Headings: []knowledge.Heading{{Offset: 1, Level: 6, Title: "文 end"}}},
	}
	extractedDoc(t, db, r, h, pages, 40)
	insertPage(t, db, hashOf(2), 1, "other")

	got, err := r.Pages(t.Context(), h)
	if err != nil {
		t.Fatalf("Pages: %v", err)
	}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", pages) {
		t.Errorf("Pages = %+v\nwant %+v", got, pages)
	}
	if got[1].Headings != nil {
		t.Errorf("page without headings = %#v, want nil", got[1].Headings)
	}

	// Stored as JSON, NULL when a page has none (ADR 0010 §1).
	var first, second sql.NullString
	err = db.Reader().QueryRowContext(t.Context(), `SELECT
		(SELECT headings FROM document_pages WHERE hash = ? AND page = 1),
		(SELECT headings FROM document_pages WHERE hash = ? AND page = 2)`, h, h).Scan(&first, &second)
	if err != nil {
		t.Fatal(err)
	}
	const wantJSON = `[{"offset":0,"level":1,"title":"Intro"},{"offset":13,"level":2,"title":"Détails \"x\""}]`
	if first.String != wantJSON {
		t.Errorf("stored headings = %s, want %s", first.String, wantJSON)
	}
	if second.Valid {
		t.Errorf("stored headings of a page without = %q, want NULL", second.String)
	}

	// Inside a Write, and for a hash with no pages.
	err = write(t, db, func(ctx context.Context) error {
		got, err := r.Pages(ctx, h)
		if err != nil || len(got) != 3 {
			return fmt.Errorf("Pages in Write = %d pages, %w", len(got), err)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
	if got, err := r.Pages(t.Context(), hashOf(3)); err != nil || len(got) != 0 {
		t.Errorf("Pages of an unknown hash = %v, %v; want none", got, err)
	}
}

// chunk returns a valid chunk with seq on page 1.
func chunk(seq int, body string) knowledge.Chunk {
	return knowledge.Chunk{
		Seq: seq, Page: 1, Start: (seq - 1) * 100, End: seq * 100,
		FirstSection: 1, LastSection: 2, Section: 1,
		SectionTitle: "Gateway Setup", FoldedTitle: "gateway setup",
		Body: body,
	}
}

// insertChunks runs InsertChunks in its own Write.
func insertChunks(t *testing.T, db *platformsqlite.DB, r *Documents, h string, chunks []knowledge.Chunk) error {
	t.Helper()
	return write(t, db, func(ctx context.Context) error { return r.InsertChunks(ctx, h, chunks) })
}

// matchFTS returns the rowids the FTS5 index finds for query, in order.
func matchFTS(t *testing.T, db *platformsqlite.DB, query string) []int64 {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(),
		"SELECT rowid FROM document_chunks_fts WHERE document_chunks_fts MATCH ? ORDER BY rowid", query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// chunkIDs returns the ids of the chunks of h in seq order.
func chunkIDs(t *testing.T, db *platformsqlite.DB, h string) []int64 {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), "SELECT id FROM document_chunks WHERE hash = ? ORDER BY seq", h)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// ftsIntegrity runs the FTS5 integrity-check, which also compares the index
// with its external content table.
func ftsIntegrity(t *testing.T, db *platformsqlite.DB) {
	t.Helper()
	execSQL(t, db, "INSERT INTO document_chunks_fts(document_chunks_fts, rank) VALUES ('integrity-check', 1)")
}

func TestInsertChunksAndIndex(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	h := hashOf(1)
	plain := chunk(3, "routes through the gateways of the cluster")
	plain.SectionTitle, plain.FoldedTitle = "", ""
	chunks := []knowledge.Chunk{chunk(1, "the gateway restarts"), chunk(2, "only the title matches"), plain}
	if err := insertChunks(t, db, r, h, chunks); err != nil {
		t.Fatalf("InsertChunks: %v", err)
	}
	if err := insertChunks(t, db, r, hashOf(2), []knowledge.Chunk{chunk(1, "another gateway")}); err != nil {
		t.Fatalf("InsertChunks other hash: %v", err)
	}
	ids := chunkIDs(t, db, h)
	other := chunkIDs(t, db, hashOf(2))
	if len(ids) != 3 || len(other) != 1 {
		t.Fatalf("chunk ids = %v and %v, want 3 and 1", ids, other)
	}

	// The stored columns, and NULL for no section title.
	var (
		seq, page, first, last, section, start, end int
		sectionTitle                                sql.NullString
		title, body                                 string
		embeddingNull                               bool
	)
	err := db.Reader().QueryRowContext(t.Context(), `SELECT seq, page, first_section, last_section, section,
		section_title, start_byte, end_byte, title, body, embedding IS NULL
		FROM document_chunks WHERE id = ?`, ids[0]).
		Scan(&seq, &page, &first, &last, &section, &sectionTitle, &start, &end, &title, &body, &embeddingNull)
	if err != nil {
		t.Fatal(err)
	}
	c := chunks[0]
	if seq != c.Seq || page != c.Page || first != c.FirstSection || last != c.LastSection || section != c.Section ||
		sectionTitle.String != c.SectionTitle || start != c.Start || end != c.End || title != c.FoldedTitle ||
		body != c.Body || !embeddingNull {
		t.Errorf("stored chunk = %d %d %d %d %d %v %d %d %q %q %v, want %+v and no embedding",
			seq, page, first, last, section, sectionTitle, start, end, title, body, embeddingNull, c)
	}
	var titleNull bool
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT section_title IS NULL FROM document_chunks WHERE id = ?", ids[2]).Scan(&titleNull); err != nil ||
		!titleNull {
		t.Errorf("section_title IS NULL = %v, %v; want true", titleNull, err)
	}

	want := append(append([]int64{}, ids...), other...)
	if got := matchFTS(t, db, `"gateway"`); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("MATCH gateway = %v, want %v", got, want)
	}
	ftsIntegrity(t, db)

	if err := write(t, db, func(ctx context.Context) error { return r.DeleteChunks(ctx, h) }); err != nil {
		t.Fatalf("DeleteChunks: %v", err)
	}
	ftsIntegrity(t, db)
	if got := matchFTS(t, db, `"gateway"`); fmt.Sprint(got) != fmt.Sprint(other) {
		t.Errorf("MATCH gateway after DeleteChunks = %v, want %v", got, other)
	}
	if got := chunkIDs(t, db, h); len(got) != 0 {
		t.Errorf("chunks after DeleteChunks = %v, want none", got)
	}
}

func TestInsertChunksRefusesMarkers(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	cases := map[string]func(c *knowledge.Chunk){
		"body U+0002":  func(c *knowledge.Chunk) { c.Body = "a\x02b" },
		"body U+0003":  func(c *knowledge.Chunk) { c.Body = "a\x03b" },
		"title U+0002": func(c *knowledge.Chunk) { c.FoldedTitle = "a\x02b" },
		"title U+0003": func(c *knowledge.Chunk) { c.FoldedTitle = "a\x03b" },
	}
	for name, edit := range cases {
		bad := chunk(2, "fine")
		edit(&bad)
		if err := insertChunks(t, db, r, hashOf(1), []knowledge.Chunk{chunk(1, "fine"), bad}); err == nil {
			t.Errorf("InsertChunks with %s succeeded, want an error", name)
		}
		// The schema refuses it too.
		err := write(t, db, func(ctx context.Context) error {
			q, err := db.WriteTx(ctx)
			if err != nil {
				return err
			}
			_, err = q.ExecContext(ctx, `INSERT INTO document_chunks
				(hash, seq, page, first_section, last_section, section, start_byte, end_byte, title, body)
				VALUES (?, 1, 1, 0, 0, 0, 0, 1, ?, ?)`, hashOf(1), bad.FoldedTitle, bad.Body)
			return err
		})
		if err == nil {
			t.Errorf("raw INSERT with %s succeeded, want a check error", name)
		}
	}
	if got := chunkIDs(t, db, hashOf(1)); len(got) != 0 {
		t.Errorf("chunks = %v, want none", got)
	}
}

func TestInsertChunksBatchLimit(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	many := func(n int) []knowledge.Chunk {
		out := make([]knowledge.Chunk, n)
		for i := range out {
			out[i] = chunk(i+1, fmt.Sprintf("chunk %d", i+1))
		}
		return out
	}
	if err := insertChunks(t, db, r, hashOf(1), many(201)); err == nil {
		t.Error("InsertChunks of 201 succeeded, want an error")
	}
	if got := chunkIDs(t, db, hashOf(1)); len(got) != 0 {
		t.Errorf("chunks after a refused batch = %d, want none", len(got))
	}
	if err := insertChunks(t, db, r, hashOf(1), many(200)); err != nil {
		t.Errorf("InsertChunks of 200: %v", err)
	}
	if got := chunkIDs(t, db, hashOf(1)); len(got) != 200 {
		t.Errorf("chunks = %d, want 200", len(got))
	}
	if err := insertChunks(t, db, r, hashOf(2), nil); err != nil {
		t.Errorf("InsertChunks of none: %v", err)
	}
}

// mustMarkExtracted records pages for document id of hashOf(1) with job 7,
// leaving it extracted.
func mustMarkExtracted(t *testing.T, db *platformsqlite.DB, r *Documents, id int64, pages []knowledge.Page) {
	t.Helper()
	if ok, err := markExtracted(t, db, r, id, 7, hashOf(1), pages, knowledge.StateExtracted, 4); err != nil || !ok {
		t.Fatalf("MarkExtracted = %v, %v", ok, err)
	}
}

// stillIndexing runs StillIndexing in its own Write.
func stillIndexing(t *testing.T, db *platformsqlite.DB, r *Documents, id, jobID int64, h string) (bool, error) {
	t.Helper()
	var ok bool
	err := write(t, db, func(ctx context.Context) error {
		var err error
		ok, err = r.StillIndexing(ctx, id, jobID, h)
		return err
	})
	return ok, err
}

// markIndexed runs MarkIndexed in its own Write.
func markIndexed(t *testing.T, db *platformsqlite.DB, r *Documents, id, jobID int64, h string, n int64) (bool, error) {
	t.Helper()
	var ok bool
	err := write(t, db, func(ctx context.Context) error {
		var err error
		ok, err = r.MarkIndexed(ctx, id, jobID, h, n)
		return err
	})
	return ok, err
}

// TestStillIndexingAndMarkIndexed checks the conditions of ADR 0010 §5:
// the job is current and the document is live, holds the hash and is
// extracted.
func TestStillIndexingAndMarkIndexed(t *testing.T) {
	t.Parallel()
	page := []knowledge.Page{{Number: 1, Text: "text"}}
	cases := []struct {
		name    string
		prepare func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64)
		jobID   int64
		hash    string
		unknown bool
	}{
		{name: "wrong job", jobID: 8, hash: hashOf(1)},
		{name: "other hash", jobID: 7, hash: hashOf(2)},
		{name: "unknown document", jobID: 7, hash: hashOf(1), unknown: true},
		{
			name:    "deleted",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) { mustDelete(t, db, r, id) },
			jobID:   7, hash: hashOf(1),
		},
		{name: "extracting", prepare: func(*testing.T, *platformsqlite.DB, *Documents, int64) {}, jobID: 7, hash: hashOf(1)},
		{
			name: "no_text",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) {
				if ok, err := markExtracted(t, db, r, id, 7, hashOf(1), nil, knowledge.StateNoText, 0); err != nil || !ok {
					t.Fatalf("MarkExtracted = %v, %v", ok, err)
				}
			},
			jobID: 7, hash: hashOf(1),
		},
		{
			name: "failed",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) {
				if ok, err := markFailed(t, db, r, id, 7, hashOf(1), knowledge.ReasonFailed); err != nil || !ok {
					t.Fatalf("MarkFailed = %v, %v", ok, err)
				}
			},
			jobID: 7, hash: hashOf(1),
		},
		{
			name: "indexed",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) {
				mustMarkExtracted(t, db, r, id, page)
				if ok, err := markIndexed(t, db, r, id, 7, hashOf(1), 2); err != nil || !ok {
					t.Fatalf("MarkIndexed = %v, %v", ok, err)
				}
			},
			jobID: 7, hash: hashOf(1),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, r := openDocs(t)
			id := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
			mustSetJob(t, db, r, id, 7)
			if tc.prepare == nil {
				mustMarkExtracted(t, db, r, id, page)
			} else {
				tc.prepare(t, db, r, id)
			}
			target := id
			if tc.unknown {
				target = id + 100
			}
			before := mustGet(t, r, id)
			if ok, err := stillIndexing(t, db, r, target, tc.jobID, tc.hash); err != nil || ok {
				t.Errorf("StillIndexing = %v, %v; want false, nil", ok, err)
			}
			if ok, err := markIndexed(t, db, r, target, tc.jobID, tc.hash, 5); err != nil || ok {
				t.Errorf("MarkIndexed = %v, %v; want false, nil", ok, err)
			}
			if after := mustGet(t, r, id); docString(after) != docString(before) {
				t.Errorf("row changed: %+v, want %+v", after, before)
			}
		})
	}

	t.Run("current", func(t *testing.T) {
		t.Parallel()
		db, r := openDocs(t)
		id := extractedDoc(t, db, r, hashOf(1), page, 4)
		if ok, err := stillIndexing(t, db, r, id, 7, hashOf(1)); err != nil || !ok {
			t.Errorf("StillIndexing = %v, %v; want true, nil", ok, err)
		}
		if _, err := markIndexed(t, db, r, id, 7, hashOf(1), -1); err == nil {
			t.Error("MarkIndexed with -1 chunks succeeded, want an error")
		}
		if ok, err := markIndexed(t, db, r, id, 7, hashOf(1), 3); err != nil || !ok {
			t.Fatalf("MarkIndexed = %v, %v; want true, nil", ok, err)
		}
		d := mustGet(t, r, id)
		if d.State != knowledge.StateIndexed || d.ChunkCount != 3 || d.TextBytes != 4 {
			t.Errorf("after MarkIndexed = %+v, want indexed, 3 chunks, text 4", d)
		}
		list, err := r.ListLive(t.Context())
		if err != nil || len(list) != 1 || list[0].ChunkCount != 3 {
			t.Errorf("ListLive = %+v, %v; want one document with 3 chunks", list, err)
		}
		if ok, err := stillIndexing(t, db, r, id, 7, hashOf(1)); err != nil || ok {
			t.Errorf("StillIndexing after MarkIndexed = %v, %v; want false, nil", ok, err)
		}
	})
}

// TestMarkFailedFromExtracted checks ADR 0010 §5: a document that fails
// while extracted loses its pages, headings and chunks, and its text size.
func TestMarkFailedFromExtracted(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	h := hashOf(1)
	pages := []knowledge.Page{{Number: 1, Text: "# A\ngateway", Headings: []knowledge.Heading{{Level: 1, Title: "A"}}}}
	id := extractedDoc(t, db, r, h, pages, 11)
	if err := insertChunks(t, db, r, h, []knowledge.Chunk{chunk(1, "gateway one"), chunk(2, "gateway two")}); err != nil {
		t.Fatal(err)
	}
	insertPage(t, db, hashOf(2), 1, "other")
	if err := insertChunks(t, db, r, hashOf(2), []knowledge.Chunk{chunk(1, "gateway other")}); err != nil {
		t.Fatal(err)
	}
	other := chunkIDs(t, db, hashOf(2))

	ok, err := markFailed(t, db, r, id, 7, h, knowledge.ReasonFailed)
	if err != nil || !ok {
		t.Fatalf("MarkFailed = %v, %v; want true, nil", ok, err)
	}
	d := mustGet(t, r, id)
	if d.State != knowledge.StateFailed || d.FailureReason != knowledge.ReasonFailed || d.TextBytes != 0 ||
		d.ChunkCount != 0 {
		t.Errorf("after MarkFailed = %+v, want failed, text 0, chunks 0", d)
	}
	if got := pagesOf(t, db, h); len(got) != 0 {
		t.Errorf("pages = %v, want none", got)
	}
	if got := chunkIDs(t, db, h); len(got) != 0 {
		t.Errorf("chunks = %v, want none", got)
	}
	ftsIntegrity(t, db)
	if got := matchFTS(t, db, `"gateway"`); fmt.Sprint(got) != fmt.Sprint(other) {
		t.Errorf("MATCH gateway = %v, want only the other hash's %v", got, other)
	}
	if got := pagesOf(t, db, hashOf(2)); len(got) != 1 {
		t.Errorf("pages of the other hash = %v, want 1", got)
	}
	if n, err := r.LiveTextBytes(t.Context()); err != nil || n != 0 {
		t.Errorf("LiveTextBytes = %d, %v; want 0", n, err)
	}
}

func TestUpdateFileResetsChunks(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	id := extractedDoc(t, db, r, hashOf(1), []knowledge.Page{{Number: 1, Text: "text"}}, 4)
	if ok, err := markIndexed(t, db, r, id, 7, hashOf(1), 3); err != nil || !ok {
		t.Fatalf("MarkIndexed = %v, %v", ok, err)
	}
	d := newDoc(hashOf(2), docNow.Add(time.Hour))
	d.ID = id
	if err := write(t, db, func(ctx context.Context) error { return r.UpdateFile(ctx, d) }); err != nil {
		t.Fatalf("UpdateFile: %v", err)
	}
	if got := mustGet(t, r, id); got.State != knowledge.StateExtracting || got.ChunkCount != 0 || got.TextBytes != 0 {
		t.Errorf("after UpdateFile = %+v, want extracting, no chunks, no text", got)
	}
}

func TestDeletePagesDeletesChunks(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	insertPage(t, db, hashOf(1), 1, "a")
	insertPage(t, db, hashOf(2), 1, "b")
	if err := insertChunks(t, db, r, hashOf(1), []knowledge.Chunk{chunk(1, "gateway a"), chunk(2, "gateway b")}); err != nil {
		t.Fatal(err)
	}
	if err := insertChunks(t, db, r, hashOf(2), []knowledge.Chunk{chunk(1, "gateway c")}); err != nil {
		t.Fatal(err)
	}
	other := chunkIDs(t, db, hashOf(2))
	if err := write(t, db, func(ctx context.Context) error { return r.DeletePages(ctx, hashOf(1)) }); err != nil {
		t.Fatalf("DeletePages: %v", err)
	}
	if got := chunkIDs(t, db, hashOf(1)); len(got) != 0 {
		t.Errorf("chunks of the deleted hash = %v, want none", got)
	}
	if got := chunkIDs(t, db, hashOf(2)); fmt.Sprint(got) != fmt.Sprint(other) {
		t.Errorf("chunks of the other hash = %v, want %v", got, other)
	}
	ftsIntegrity(t, db)
	if got := matchFTS(t, db, `"gateway"`); fmt.Sprint(got) != fmt.Sprint(other) {
		t.Errorf("MATCH gateway = %v, want %v", got, other)
	}
}

func TestNeedsExtractJob(t *testing.T) {
	t.Parallel()
	db, r := openDocs(t)
	if got, err := r.NeedsExtractJob(t.Context()); err != nil || len(got) != 0 {
		t.Errorf("NeedsExtractJob on empty = %v, %v; want none", got, err)
	}
	page := []knowledge.Page{{Number: 1, Text: "text"}}
	extracting := mustInsert(t, db, r, newDoc(hashOf(1), docNow))
	extracted := extractedDoc(t, db, r, hashOf(2), page, 4)
	indexed := extractedDoc(t, db, r, hashOf(3), page, 4)
	if ok, err := markIndexed(t, db, r, indexed, 7, hashOf(3), 1); err != nil || !ok {
		t.Fatalf("MarkIndexed = %v, %v", ok, err)
	}
	noText := mustInsert(t, db, r, newDoc(hashOf(4), docNow))
	mustSetJob(t, db, r, noText, 7)
	if ok, err := markExtracted(t, db, r, noText, 7, hashOf(4), nil, knowledge.StateNoText, 0); err != nil || !ok {
		t.Fatalf("MarkExtracted = %v, %v", ok, err)
	}
	failed := mustInsert(t, db, r, newDoc(hashOf(5), docNow))
	mustSetJob(t, db, r, failed, 7)
	if ok, err := markFailed(t, db, r, failed, 7, hashOf(5), knowledge.ReasonFailed); err != nil || !ok {
		t.Fatalf("MarkFailed = %v, %v", ok, err)
	}
	gone := mustInsert(t, db, r, newDoc(hashOf(6), docNow))
	mustDelete(t, db, r, gone)
	goneExtracted := extractedDoc(t, db, r, hashOf(7), page, 4)
	mustDelete(t, db, r, goneExtracted)

	got, err := r.NeedsExtractJob(t.Context())
	if err != nil {
		t.Fatalf("NeedsExtractJob: %v", err)
	}
	var ids []int64
	for _, d := range got {
		ids = append(ids, d.ID)
	}
	if fmt.Sprint(ids) != fmt.Sprint([]int64{extracting, extracted}) {
		t.Errorf("NeedsExtractJob ids = %v, want %v", ids, []int64{extracting, extracted})
	}
	if len(got) == 2 && (got[1].JobID != 7 || got[1].Hash != hashOf(2) || got[1].State != knowledge.StateExtracted) {
		t.Errorf("NeedsExtractJob[1] = %+v, want the full extracted row", got[1])
	}
}
