package backup_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/blobfs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/backup"
	"github.com/daniel-vuky/ops-copilot/internal/platform/backup/adapters/localfs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// restoreDoc is the restore runbook of ADR 0025 decision 9, from this
// package's directory.
const restoreDoc = "../../../docs/restore-a-backup.md"

// restoreSteps are the first words of the doc's five steps, in order (ADR
// 0025 decision 9).
var restoreSteps = []string{
	"Stop the container",
	"Remove the database's `-wal` and `-shm` files",
	"Copy the backup's `ops-copilot.db`",
	"Replace `uploads/`",
	"Start the container",
}

// fixedClock is a clock.Clock that always gives the same time.
type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

// notesMigrations is a one-table schema for the restore test.
func notesMigrations() fstest.MapFS {
	return fstest.MapFS{
		"0001_notes.sql": {Data: []byte("CREATE TABLE notes (body TEXT NOT NULL) STRICT;")},
	}
}

// openNotes opens the store on dataDir with notesMigrations.
func openNotes(t *testing.T, dataDir string) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(t.Context(), sqlite.Options{
		Dir:        dataDir,
		Migrations: notesMigrations(),
		Clock:      fixedClock(time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)),
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return db
}

// insertNote inserts body into notes.
func insertNote(t *testing.T, db *sqlite.DB, body string) {
	t.Helper()
	err := db.Write(t.Context(), func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, "INSERT INTO notes (body) VALUES (?)", body)
		return err
	})
	if err != nil {
		t.Fatalf("insert %q: %v", body, err)
	}
}

// notes returns every body in notes.
func notes(t *testing.T, db *sqlite.DB) []string {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), "SELECT body FROM notes ORDER BY rowid")
	if err != nil {
		t.Fatalf("select notes: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			t.Fatalf("scan note: %v", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read notes: %v", err)
	}
	return out
}

// publish stores body in the upload folder and returns its hash.
func publish(t *testing.T, blobs *blobfs.Store, body string) string {
	t.Helper()
	st, err := blobs.Stage(strings.NewReader(body), 1<<20)
	if err != nil {
		t.Fatalf("stage %q: %v", body, err)
	}
	if _, err := blobs.Publish(st); err != nil {
		t.Fatalf("publish %q: %v", body, err)
	}
	return st.Hash
}

// permOf returns the permission bits of path, without following a symlink.
func permOf(t *testing.T, path string) fs.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return fi.Mode().Perm()
}

// mustMkdir creates path with mode, whatever the umask.
func mustMkdir(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, mode); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

// mustWrite writes b to path with mode 0600.
func mustWrite(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

// assertGone fails when path exists.
func assertGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s: want gone, lstat err = %v", path, err)
	}
}

// assertUploadModes checks that uploads/ and each <hh>/ under it are real
// directories with mode 0700 (ADR 0025 decision 9 step 4).
func assertUploadModes(t *testing.T, dataDir string) {
	t.Helper()
	uploads := filepath.Join(dataDir, "uploads")
	if got := permOf(t, uploads); got != 0o700 {
		t.Errorf("uploads/ mode = %o, want 700", got)
	}
	entries, err := os.ReadDir(uploads)
	if err != nil {
		t.Fatalf("read uploads/: %v", err)
	}
	for _, e := range entries {
		if e.Name() == ".tmp" {
			continue
		}
		fi, err := os.Lstat(filepath.Join(uploads, e.Name()))
		if err != nil {
			t.Fatalf("lstat uploads/%s: %v", e.Name(), err)
		}
		if !fi.IsDir() {
			t.Errorf("uploads/%s is not a real directory", e.Name())
			continue
		}
		if got := fi.Mode().Perm(); got != 0o700 {
			t.Errorf("uploads/%s mode = %o, want 700", e.Name(), got)
		}
	}
}

// TestRestoreBackup runs the real backup job on the real adapters, changes
// the data after it, restores the backup by the doc's steps and opens the
// result with the store and the upload folder (ADR 0025 decision 9, ADR
// 0005 "How to restore").
func TestRestoreBackup(t *testing.T) {
	ctx := t.Context()
	dataDir := t.TempDir()

	db := openNotes(t, dataDir)
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = db.Close()
		}
	})
	insertNote(t, db, "before")

	blobs, err := blobfs.New(dataDir)
	if err != nil {
		t.Fatalf("blobfs.New: %v", err)
	}
	hashA := publish(t, blobs, "doc A (test)")

	// An expired pre-migration snapshot and an expired complete backup.
	oldSnap := filepath.Join(dataDir, "snapshots", "pre-migration-v0-to-v1-20261101T000000Z.db")
	mustMkdir(t, filepath.Dir(oldSnap), 0o700)
	mustWrite(t, oldSnap, []byte("old snapshot (test)"))
	oldBackup := filepath.Join(dataDir, "backups", "20261101T030000Z")
	mustMkdir(t, filepath.Join(oldBackup, "uploads"), 0o700)
	mustWrite(t, filepath.Join(oldBackup, "ops-copilot.db"), []byte("old backup (test)"))

	files, err := localfs.New(dataDir)
	if err != nil {
		t.Fatalf("localfs.New: %v", err)
	}
	svc, err := backup.New(backup.Deps{
		Snapshots: db,
		Files:     files,
		Clock:     fixedClock(time.Date(2026, 12, 19, 3, 1, 0, 0, time.UTC)),
		Location:  time.UTC,
	})
	if err != nil {
		t.Fatalf("backup.New: %v", err)
	}
	period := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	job := jobs.Job{ID: 1, Kind: backup.KindBackup, Attempt: 1, MaxAttempts: 3, PeriodAt: &period}
	if err := svc.BackupKind().Handler(ctx, job); err != nil {
		t.Fatalf("backup handler: %v", err)
	}
	assertGone(t, oldSnap)
	assertGone(t, oldBackup)

	// Changes after the backup, which the restore must undo.
	insertNote(t, db, "after")
	hashB := publish(t, blobs, "doc B (test)")
	if err := blobs.Remove(hashA); err != nil {
		t.Fatalf("remove A: %v", err)
	}
	// Step 1 stops the container: the store is closed.
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	closed = true

	// Close removes the -wal and -shm files; stand-ins prove step 2 does.
	dbPath := filepath.Join(dataDir, "ops-copilot.db")
	mustWrite(t, dbPath+"-wal", []byte("stale wal (test)"))
	mustWrite(t, dbPath+"-shm", []byte("stale shm (test)"))

	const name = "20261219T030000Z"
	restoreByTheDoc(t, dataDir, name)

	if got := permOf(t, dbPath); got != 0o600 {
		t.Errorf("restored database mode = %o, want 600", got)
	}
	assertUploadModes(t, dataDir)
	assertGone(t, dbPath+"-wal")
	assertGone(t, dbPath+"-shm")

	// Step 5 starts the container: the store and the upload folder open.
	db2 := openNotes(t, dataDir)
	t.Cleanup(func() { _ = db2.Close() })
	if got := notes(t, db2); len(got) != 1 || got[0] != "before" {
		t.Errorf("notes after restore = %q, want [before]", got)
	}
	if got := permOf(t, dbPath); got != 0o600 {
		t.Errorf("database mode after reopen = %o, want 600", got)
	}

	blobs2, err := blobfs.New(dataDir)
	if err != nil {
		t.Fatalf("blobfs.New after restore: %v", err)
	}
	rc, err := blobs2.Open(hashA)
	if err != nil {
		t.Fatalf("open A after restore: %v", err)
	}
	body, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read A after restore: %v", err)
	}
	if string(body) != "doc A (test)" {
		t.Errorf("A after restore = %q, want %q", body, "doc A (test)")
	}
	if rc, err := blobs2.Open(hashB); err == nil {
		_ = rc.Close()
		t.Error("B opens after restore; want it gone")
	}
	assertUploadModes(t, dataDir)
	if fi, err := os.Lstat(filepath.Join(dataDir, "uploads", ".tmp")); err != nil || !fi.IsDir() {
		t.Errorf("uploads/.tmp not recreated: %v", err)
	}

	backupDB := filepath.Join(dataDir, "backups", name, "ops-copilot.db")
	if fi, err := os.Lstat(backupDB); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("backup's ops-copilot.db not kept: %v", err)
	}
}

// TestRetentionReadsStoreSnapshotNames ties the name the store gives a
// pre-migration snapshot (ADR 0005 decision 3) to the name the backup job
// parses for retention (ADR 0005 decision 4, ADR 0025 decision 6): a real
// snapshot is deleted 15 days after its name time and kept 13 days after.
func TestRetentionReadsStoreSnapshotNames(t *testing.T) {
	written := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	v1 := notesMigrations()
	v2 := notesMigrations()
	v2["0002_tags.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE tags (name TEXT NOT NULL) STRICT;")}

	for _, tc := range []struct {
		name  string
		after time.Duration
		kept  bool
	}{
		{name: "15 days later deleted", after: 15 * 24 * time.Hour, kept: false},
		{name: "13 days later kept", after: 13 * 24 * time.Hour, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			db, err := sqlite.Open(t.Context(), sqlite.Options{
				Dir: dataDir, Migrations: v1, Clock: fixedClock(written.Add(-time.Hour)),
			})
			if err != nil {
				t.Fatalf("open at v1: %v", err)
			}
			if err := db.Close(); err != nil {
				t.Fatalf("close at v1: %v", err)
			}
			db, err = sqlite.Open(t.Context(), sqlite.Options{
				Dir: dataDir, Migrations: v2, Clock: fixedClock(written),
			})
			if err != nil {
				t.Fatalf("open at v2: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })

			snapDir := filepath.Join(dataDir, "snapshots")
			snap := storeSnapshot(t, snapDir, "pre-migration-v1-to-v2-")

			// As at start, blobfs.New makes uploads/ before the first backup.
			if _, err := blobfs.New(dataDir); err != nil {
				t.Fatalf("blobfs.New: %v", err)
			}
			files, err := localfs.New(dataDir)
			if err != nil {
				t.Fatalf("localfs.New: %v", err)
			}
			now := written.Add(tc.after)
			svc, err := backup.New(backup.Deps{
				Snapshots: db, Files: files, Clock: fixedClock(now), Location: time.UTC,
			})
			if err != nil {
				t.Fatalf("backup.New: %v", err)
			}
			period := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, time.UTC)
			job := jobs.Job{ID: 1, Kind: backup.KindBackup, Attempt: 1, MaxAttempts: 3, PeriodAt: &period}
			if err := svc.BackupKind().Handler(t.Context(), job); err != nil {
				t.Fatalf("backup handler: %v", err)
			}

			_, err = os.Lstat(filepath.Join(snapDir, snap))
			switch {
			case tc.kept && err != nil:
				t.Errorf("snapshot %s: want kept, lstat err = %v", snap, err)
			case !tc.kept && !errors.Is(err, fs.ErrNotExist):
				t.Errorf("snapshot %s: want deleted, lstat err = %v", snap, err)
			}
		})
	}
}

// storeSnapshot returns the name of the one regular file in dir whose name
// starts with prefix: a snapshot the store wrote.
func storeSnapshot(t *testing.T, dir, prefix string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var found []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), prefix) {
			found = append(found, e.Name())
		}
	}
	if len(found) != 1 {
		t.Fatalf("snapshots starting %q in %s = %q, want one", prefix, dir, found)
	}
	return found[0]
}

// restoreByTheDoc restores backups/<name> into dataDir by steps 2 to 4 of
// docs/restore-a-backup.md. Steps 1 and 5 (stop and start the container)
// are the caller's close and reopen.
func restoreByTheDoc(t *testing.T, dataDir, name string) {
	t.Helper()
	src := filepath.Join(dataDir, "backups", name)
	dbPath := filepath.Join(dataDir, "ops-copilot.db")

	// Step 2: remove the database's -wal and -shm files.
	for _, p := range []string{dbPath + "-wal", dbPath + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("step 2: remove %s: %v", p, err)
		}
	}

	// Step 3: copy the backup's ops-copilot.db to a temporary name in
	// DATA_DIR with mode 0600 and rename it over the database. The owner is
	// already the test's user, as the database it replaces.
	tmp := filepath.Join(dataDir, "ops-copilot.db.restore")
	copyFile(t, filepath.Join(src, "ops-copilot.db"), tmp)
	if err := os.Chmod(tmp, 0o600); err != nil {
		t.Fatalf("step 3: chmod: %v", err)
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		t.Fatalf("step 3: rename over the database: %v", err)
	}

	// Step 4: replace uploads/ with a hard-link copy of the backup's
	// uploads/; uploads/ and each <hh>/ are real directories with mode
	// 0700. The binary recreates .tmp/.
	uploads := filepath.Join(dataDir, "uploads")
	if err := os.RemoveAll(uploads); err != nil {
		t.Fatalf("step 4: remove uploads/: %v", err)
	}
	mustMkdir(t, uploads, 0o700)
	srcUploads := filepath.Join(src, "uploads")
	dirs, err := os.ReadDir(srcUploads)
	if err != nil {
		t.Fatalf("step 4: read backup uploads/: %v", err)
	}
	for _, d := range dirs {
		if !d.IsDir() {
			t.Fatalf("step 4: backup uploads/%s is not a directory", d.Name())
		}
		mustMkdir(t, filepath.Join(uploads, d.Name()), 0o700)
		blobsIn, err := os.ReadDir(filepath.Join(srcUploads, d.Name()))
		if err != nil {
			t.Fatalf("step 4: read backup uploads/%s: %v", d.Name(), err)
		}
		for _, b := range blobsIn {
			from := filepath.Join(srcUploads, d.Name(), b.Name())
			to := filepath.Join(uploads, d.Name(), b.Name())
			if err := os.Link(from, to); err != nil {
				t.Fatalf("step 4: link %s: %v", b.Name(), err)
			}
		}
	}
}

// copyFile copies src to a new file dst with mode 0600 and syncs it.
func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src) //nolint:gosec // G304: test path under t.TempDir
	if err != nil {
		t.Fatalf("step 3: open backup database: %v", err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: test path under t.TempDir
	if err != nil {
		t.Fatalf("step 3: create %s: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("step 3: copy: %v", err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		t.Fatalf("step 3: sync: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("step 3: close: %v", err)
	}
}

// TestRestoreDocListsTheSteps checks that docs/restore-a-backup.md lists
// the five steps of ADR 0025 decision 9 in order, as a numbered list, and
// says what the decision requires it to say.
func TestRestoreDocListsTheSteps(t *testing.T) {
	b, err := os.ReadFile(restoreDoc)
	if err != nil {
		t.Fatalf("read restore doc: %v", err)
	}
	doc := string(b)

	item := regexp.MustCompile(`^(\d+)\. (.*)$`)
	next := 0
	for _, line := range strings.Split(doc, "\n") {
		m := item.FindStringSubmatch(line)
		if m == nil || next == len(restoreSteps) {
			continue
		}
		if strings.HasPrefix(m[2], restoreSteps[next]) {
			if want := next + 1; m[1] != strconv.Itoa(want) {
				t.Errorf("step %q is numbered %s, want %d", restoreSteps[next], m[1], want)
			}
			next++
		}
	}
	if next != len(restoreSteps) {
		t.Errorf("numbered steps found in order: %d of %d; missing %q", next, len(restoreSteps), restoreSteps[next])
	}

	for _, want := range []string{
		"period start",
		"sent twice",
		"schema newer than the image",
		"The binary recreates `.tmp/`.",
		"helper container",
		"${DATA_DIR:?}",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("doc does not contain %q", want)
		}
	}
	if !strings.Contains(strings.ToLower(doc), "revocations made after the backup") {
		t.Error(`doc does not contain "revocations made after the backup" (any case)`)
	}
	for _, bad := range []string{"$DATA_DIR", "${DATA_DIR}"} {
		if strings.Contains(doc, bad) {
			t.Errorf("doc contains %q; write the data directory as ${DATA_DIR:?}", bad)
		}
	}
}
