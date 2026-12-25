package sqlite

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// TestImageLargeDocument indexes a document of 26,000 chunks, about the most
// a file of the default size limit gives, takes a snapshot of the store, sorts
// the chunks and deletes the document, where only DATA_DIR is writable (ADR
// 0029 decisions 11 and 12). build/image/smoke.sh runs it inside the release
// images; anywhere else it skips.
//
// The four steps report their failures and go on, so one run shows which
// of them needs a temporary file.
func TestImageLargeDocument(t *testing.T) {
	if os.Getenv("OC_IMAGE_CHECK") != "1" {
		t.Skip("runs only inside the release images (make smoke-images)")
	}
	requireNoTempDir(t)
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		t.Fatal("DATA_DIR is not set")
	}
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:    dir,
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	r := NewDocuments(db)

	const chunks = 26_000
	h := hashOf(1)
	id := extractedDoc(t, db, r, h, []knowledge.Page{{Number: 1, Text: "text"}}, 4)
	stored := 0
	for stored < chunks {
		batch := make([]knowledge.Chunk, 0, knowledge.ChunkBatch)
		for i := range min(knowledge.ChunkBatch, chunks-stored) {
			seq := stored + i + 1
			batch = append(batch, chunk(seq, largeBody(seq)))
		}
		if err := insertChunks(t, db, r, h, batch); err != nil {
			t.Errorf("index: after %d chunks: %v", stored, err)
			break
		}
		stored += len(batch)
	}
	if stored == chunks {
		if ok, err := markIndexed(t, db, r, id, 7, h, chunks); err != nil || !ok {
			t.Errorf("MarkIndexed = %v, %v", ok, err)
		}
	}

	// The daily backup's VACUUM INTO, on a connection without temp_store.
	snapshot := filepath.Join(dir, "imagecheck-snapshot.db")
	if _, err := db.Snapshot(t.Context(), snapshot); err != nil {
		t.Errorf("snapshot: %v", err)
	}
	if info, err := os.Stat(snapshot); err != nil { //nolint:gosec // G703: a file in the DATA_DIR of the check
		t.Errorf("snapshot: %v", err)
	} else if info.Size() == 0 {
		t.Error("snapshot: the file is empty")
	}
	if err := os.Remove(snapshot); err != nil { //nolint:gosec // G703: a file in the DATA_DIR of the check
		t.Errorf("snapshot: remove: %v", err)
	}

	if n, err := sortBodies(t.Context(), db); err != nil {
		t.Errorf("sort on a reader: after %d rows: %v", n, err)
	} else if n != stored {
		t.Errorf("sort on a reader gave %d rows, want %d", n, stored)
	}

	// The one Write of knowledge.Service.Delete.
	err = write(t, db, func(ctx context.Context) error {
		if err := r.MarkDeleted(ctx, id, docNow, "bo@example.test"); err != nil {
			return err
		}
		return r.DeletePages(ctx, h)
	})
	if err != nil {
		t.Errorf("delete: %v", err)
	}
	if left := len(chunkIDs(t, db, h)); left != 0 {
		t.Errorf("%d chunks left after the delete, want none", left)
	}
}

// requireNoTempDir fails the test when SQLite could put a temporary file
// somewhere: the check would then pass whatever temp_store is. The places
// are those SQLite tries, in its order.
func requireNoTempDir(t *testing.T) {
	t.Helper()
	for _, name := range []string{"SQLITE_TMPDIR", "TMPDIR"} {
		if v, ok := os.LookupEnv(name); ok {
			t.Fatalf("%s is set to %q: this check would prove nothing", name, v)
		}
	}
	for _, dir := range []string{"/var/tmp", "/usr/tmp", "/tmp", "."} {
		f, err := os.CreateTemp(dir, "imagecheck-*")
		if err != nil {
			continue
		}
		_ = f.Close()
		_ = os.Remove(f.Name())
		t.Fatalf("%s is writable: this check would prove nothing", dir)
	}
}

// largeBody returns the text of chunk seq: about 1,000 bytes, as the
// indexer makes them, of words that differ from chunk to chunk.
func largeBody(seq int) string {
	var b strings.Builder
	for i := range 100 {
		fmt.Fprintf(&b, "term%05d ", (seq*7919+i*104729)%50_000)
	}
	return b.String()
}

// sortBodies reads every chunk body in order on a reader. No index gives
// that order and the bodies outgrow the page cache, so SQLite has to sort
// them outside it. It returns the number of rows read.
func sortBodies(ctx context.Context, db *platformsqlite.DB) (int, error) {
	rows, err := db.Reader().QueryContext(ctx, "SELECT body FROM document_chunks ORDER BY body")
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		n++
	}
	return n, rows.Err()
}
