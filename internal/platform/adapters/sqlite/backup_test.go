package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	msqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// wantReadOnly fails the test unless err is a SQLite SQLITE_READONLY error.
func wantReadOnly(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("statement succeeded, want SQLITE_READONLY")
	}
	var serr *msqlite.Error
	if !errors.As(err, &serr) || serr.Code()&0xff != sqlite3.SQLITE_READONLY {
		t.Errorf("error = %v, want SQLITE_READONLY", err)
	}
}

// countFile returns the number of rows in kv of the database file at path,
// read on its own read-only pool.
func countFile(t *testing.T, path string) int {
	t.Helper()
	n, err := countWith(t.Context(), openRaw(t, path, "mode=ro"))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSnapshotCopiesCommittedRows(t *testing.T) {
	t.Parallel()
	db := openKV(t)
	writeOne(t, db, "a")
	p := filepath.Join(t.TempDir(), "copy.db")

	size, err := db.Snapshot(t.Context(), p)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if size != fi.Size() {
		t.Errorf("size = %d, want the file size %d", size, fi.Size())
	}
	if got := permOf(t, p); got != 0o600 {
		t.Errorf("snapshot mode = %#o, want 0600", got)
	}
	copyPool := openRaw(t, p, "mode=ro")
	if n, err := countWith(t.Context(), copyPool); err != nil || n != 1 {
		t.Errorf("rows in the copy = %d, %v; want 1", n, err)
	}
	var check string
	if err := copyPool.QueryRowContext(t.Context(), "PRAGMA integrity_check").Scan(&check); err != nil {
		t.Fatal(err)
	}
	if check != "ok" {
		t.Errorf("integrity_check = %q, want ok", check)
	}
}

func TestSnapshotDoesNotWaitForAWrite(t *testing.T) {
	t.Parallel()
	db := openKV(t)
	writeOne(t, db, "a")
	p := filepath.Join(t.TempDir(), "copy.db")

	inside := make(chan struct{})
	release := make(chan struct{})
	writeErr := make(chan error, 1)
	go func() {
		writeErr <- db.Write(t.Context(), func(ctx context.Context) error {
			if err := insert(ctx, db, "b"); err != nil {
				close(inside)
				return err
			}
			close(inside)
			<-release
			return nil
		})
	}()
	<-inside

	// Shorter than the 5 s busy timeout and the 30 s writer wait: a
	// snapshot that waited for the open write would fail here.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	_, snapErr := db.Snapshot(ctx, p)
	cancel()
	close(release)
	if err := <-writeErr; err != nil {
		t.Fatalf("Write: %v", err)
	}
	if snapErr != nil {
		t.Fatalf("Snapshot during a write: %v", snapErr)
	}
	if n := countFile(t, p); n != 1 {
		t.Errorf("rows in the copy = %d, want 1 (the open write must not appear)", n)
	}
	if n := count(t, db); n != 2 {
		t.Errorf("rows in the live database = %d, want 2", n)
	}
}

func TestPoolReaderRefusesVacuumInto(t *testing.T) {
	t.Parallel()
	db := openKV(t)
	p := filepath.Join(t.TempDir(), "copy.db")

	_, err := db.Reader().ExecContext(t.Context(), "VACUUM INTO ?", p)
	wantReadOnly(t, err)
}

func TestSnapshotDSN(t *testing.T) {
	t.Parallel()
	db := openKV(t)

	pool, err := sql.Open(driverName, snapshotDSN(db.Path()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetMaxOpenConns(1)

	var queryOnly, busy int
	if err := pool.QueryRowContext(t.Context(), "PRAGMA query_only").Scan(&queryOnly); err != nil {
		t.Fatal(err)
	}
	if queryOnly != 0 {
		t.Errorf("query_only = %d, want 0", queryOnly)
	}
	if err := pool.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&busy); err != nil {
		t.Fatal(err)
	}
	if busy != busyTimeoutMS {
		t.Errorf("busy_timeout = %d, want %d", busy, busyTimeoutMS)
	}
	_, err = pool.ExecContext(t.Context(), "CREATE TABLE t(x INTEGER) STRICT")
	wantReadOnly(t, err)

	path := "/data/odd?name#frag/" + FileName
	u, err := url.Parse(snapshotDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != path {
		t.Errorf("DSN path = %q, want %q", u.Path, path)
	}
	keys := make([]string, 0, len(u.Query()))
	for k := range u.Query() {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"_busy_timeout", "mode"}; !slices.Equal(keys, want) {
		t.Errorf("DSN query keys = %v, want %v", keys, want)
	}
}

func TestSnapshotRefusesExistingTarget(t *testing.T) {
	t.Parallel()
	db := openKV(t)
	dir := t.TempDir()

	file := filepath.Join(dir, "file.db")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Snapshot(t.Context(), file); err == nil {
		t.Error("Snapshot over a regular file succeeded, want an error")
	}
	got, err := os.ReadFile(file) //nolint:gosec // G304: a test temp path
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep" {
		t.Errorf("file contents = %q, want keep", got)
	}

	// VACUUM INTO itself refuses a non-empty target but accepts an empty
	// one, so only Snapshot's own checks refuse this file.
	empty := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Snapshot(t.Context(), empty); err == nil {
		t.Error("Snapshot over an empty file succeeded, want an error")
	}
	fi, err := os.Stat(empty)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() != 0 {
		t.Errorf("empty file size = %d, want 0", fi.Size())
	}

	target := filepath.Join(dir, "missing.db")
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Snapshot(t.Context(), link); err == nil {
		t.Error("Snapshot over a dangling symlink succeeded, want an error")
	}
	if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("symlink target: Lstat = %v, want not exist", err)
	}
}

func TestSnapshotRefusesInsideWrite(t *testing.T) {
	t.Parallel()
	db := openKV(t)
	p := filepath.Join(t.TempDir(), "copy.db")

	var snapErr error
	err := db.Write(t.Context(), func(ctx context.Context) error {
		_, snapErr = db.Snapshot(ctx, p)
		return nil
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !errors.Is(snapErr, errSnapshotInWrite) {
		t.Errorf("Snapshot inside a Write = %v, want errSnapshotInWrite", snapErr)
	}
	if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("snapshot target: Lstat = %v, want not exist", err)
	}
}

func TestSnapshotHonoursContext(t *testing.T) {
	t.Parallel()
	db := openKV(t)
	p := filepath.Join(t.TempDir(), "copy.db")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := db.Snapshot(ctx, p); !errors.Is(err, context.Canceled) {
		t.Errorf("Snapshot with a cancelled context = %v, want context.Canceled", err)
	}
}
