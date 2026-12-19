package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strconv"

	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// errSnapshotInWrite reports a Snapshot called with the context of a
// Write: ADR 0025 decision 4 rules that out.
var errSnapshotInWrite = errors.New("store: snapshot inside a write transaction")

// Snapshot writes a copy of the database to path with VACUUM INTO and
// returns its size (ADR 0025 decision 4). path must not exist: Snapshot
// creates it empty with mode 0600, fills it, syncs it and never removes
// it, so on error the caller removes what it made.
//
// The copy runs on the sixth, short-lived connection of ADR 0025 (Status):
// opened read-only for this one call and closed before Snapshot returns.
// It is never the writer, never a pool reader, and never inside a Write.
// In WAL mode its read transaction neither waits for nor blocks the
// writer, and the copy holds the database at one commit.
func (db *DB) Snapshot(ctx context.Context, path string) (size int64, err error) {
	if store.InWrite(ctx) {
		return 0, errSnapshotInWrite
	}
	switch _, err := os.Lstat(path); {
	case err == nil:
		return 0, fmt.Errorf("store: snapshot target %s already exists", path)
	case !errors.Is(err, fs.ErrNotExist):
		return 0, fmt.Errorf("store: snapshot: stat target: %w", err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode) //nolint:gosec // G304: path is under DATA_DIR, built by the backup adapter
	if err != nil {
		return 0, fmt.Errorf("store: snapshot: create target: %w", err)
	}
	if err := f.Close(); err != nil {
		return 0, fmt.Errorf("store: snapshot: create target: %w", err)
	}

	conn, err := sql.Open(driverName, snapshotDSN(db.path))
	if err != nil {
		return 0, fmt.Errorf("store: snapshot: open connection: %w", err)
	}
	conn.SetMaxOpenConns(1)
	closed := false
	defer func() {
		if !closed {
			if cerr := conn.Close(); cerr != nil {
				err = errors.Join(err, fmt.Errorf("store: snapshot: close connection: %w", cerr))
			}
		}
	}()

	if _, err := conn.ExecContext(ctx, "VACUUM INTO ?", path); err != nil {
		return 0, fmt.Errorf("store: snapshot: vacuum into: %w", err)
	}
	if err := syncPath(path); err != nil {
		return 0, fmt.Errorf("store: snapshot: sync: %w", err)
	}
	closed = true
	if err := conn.Close(); err != nil {
		return 0, fmt.Errorf("store: snapshot: close connection: %w", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("store: snapshot: stat: %w", err)
	}
	return fi.Size(), nil
}

// snapshotDSN returns the driver name of the snapshot connection for path
// (ADR 0025 decision 4): read-only with the 5 s busy timeout, and nothing
// else. Without query_only, SQLite accepts VACUUM INTO on it. Like dsn,
// the path is escaped as a file URI, so '?', '#' or '%' in it stay part
// of the path.
func snapshotDSN(path string) string {
	q := url.Values{}
	q.Set("mode", "ro")
	q.Set("_busy_timeout", strconv.Itoa(busyTimeoutMS))
	u := url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}
	return u.String()
}
