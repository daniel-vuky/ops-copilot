package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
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
// the hash and is extracting (ADR 0008 §8).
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
			name: "final state extracted",
			prepare: func(t *testing.T, db *platformsqlite.DB, r *Documents, id int64) {
				if ok, err := markExtracted(t, db, r, id, 7, hashOf(1),
					[]knowledge.Page{{Number: 1, Text: "kept"}}, knowledge.StateExtracted, 4); err != nil || !ok {
					t.Fatalf("MarkExtracted = %v, %v", ok, err)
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
		"MarkDeleted": func() error { return r.MarkDeleted(ctx, 1, docNow, "bo@example.test") },
		"DeletePages": func() error { return r.DeletePages(ctx, hashOf(1)) },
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
	if fmt.Sprint(batches) != "[400 400 200]" {
		t.Errorf("INSERT argument counts = %v, want [400 400 200]", batches)
	}
	if len(empty) != 0 {
		t.Errorf("no pages ran %d statements, want none", len(empty))
	}
	if got := pagesOf(t, db, hashOf(1)); len(got) != 250 {
		t.Errorf("stored %d pages, want 250", len(got))
	}
}
