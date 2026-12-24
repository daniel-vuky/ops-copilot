// Package localfs is the file side of the daily backup (ADR 0025): it
// implements backup.Files on the local file system under DATA_DIR. It lists
// and deletes backups and pre-migration snapshots, builds a backup in
// backups/<name>.tmp/, hard-links the uploads into it and renames it to its
// final name when complete.
//
// It never follows a symlink: every check uses os.Lstat or a directory
// entry's type, and a tree is removed only after Lstat shows a real
// directory. It assumes one process per DATA_DIR (ADR 0001 §6).
package localfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/platform/backup"
)

// Names inside DATA_DIR (ADR 0005 Layout, ADR 0008 §1 and ADR 0025
// decision 3, restated). TestDatabaseNameMatchesStore keeps dbName and
// snapshotsDirName in step with the store adapter.
const (
	backupsDirName   = "backups"
	snapshotsDirName = "snapshots"
	uploadsDirName   = "uploads"
	dbName           = "ops-copilot.db"
	walSuffix        = "-wal"
)

// dirMode is the mode of every directory a backup creates (ADR 0025
// decision 3).
const dirMode fs.FileMode = 0o700

// Files is backup.Files on the local file system under one DATA_DIR.
type Files struct {
	dataDir string

	// link hard-links oldname to newname. Tests replace it.
	link func(oldname, newname string) error
	// sync flushes a file or directory to disk. Tests replace it.
	sync func(*os.File) error
}

var _ backup.Files = (*Files)(nil)

// New returns Files on dataDir, made absolute. It refuses an empty
// dataDir and touches no file.
func New(dataDir string) (*Files, error) {
	if dataDir == "" {
		return nil, errors.New("localfs: data dir is required")
	}
	dir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("localfs: resolve data dir: %w", err)
	}
	return &Files{
		dataDir: dir,
		link:    os.Link,
		sync:    (*os.File).Sync,
	}, nil
}

// ListBackups creates backups/ with mode 0700 and syncs DATA_DIR when it
// is missing, sets it to 0700 when present, refuses it unless it is a real
// directory, and returns every entry in it. A directory whose
// ops-copilot.db cannot be checked fails the listing only when its name is
// a backup's (backup.IsName), so retention never takes an unreadable
// backup for incomplete; a foreign one, such as a root-owned stray
// directory, is reported incomplete and does not stop every run.
func (f *Files) ListBackups() ([]backup.Entry, error) {
	dir := f.backupsDir()
	created := false
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(dir, dirMode); err != nil {
			return nil, fmt.Errorf("localfs: create %s: %w", dir, err)
		}
		created = true
	}
	if err := requireDir(dir); err != nil {
		return nil, err
	}
	// The gap between the Lstat in requireDir and this Chmod is the one
	// prepareFiles in internal/platform/adapters/sqlite/sqlite.go accepts:
	// only a principal that can already write in DATA_DIR could swap the
	// directory in between (one process per DATA_DIR, ADR 0001 §6), and
	// the chmod only tightens a mode.
	if err := os.Chmod(dir, dirMode); err != nil {
		return nil, fmt.Errorf("localfs: set %s mode: %w", dir, err)
	}
	if created {
		if err := f.syncPath(f.dataDir); err != nil {
			return nil, fmt.Errorf("localfs: sync data dir: %w", err)
		}
	}

	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("localfs: read %s: %w", dir, err)
	}
	entries := make([]backup.Entry, 0, len(des))
	for _, de := range des {
		e := backup.Entry{Name: de.Name(), Dir: de.Type().IsDir()}
		if e.Dir {
			complete, err := isRegular(filepath.Join(dir, e.Name, dbName))
			if err != nil && backup.IsName(e.Name) {
				return nil, err
			}
			e.Complete = complete
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// RemoveDir removes backups/<name> and everything in it when it is a real
// directory. A missing entry is not an error; anything else fails.
func (f *Files) RemoveDir(name string) error {
	path, err := f.backupPath(name)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("localfs: stat %s: %w", path, err)
	case !fi.IsDir():
		return fmt.Errorf("localfs: %s is not a directory", path)
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("localfs: remove %s: %w", path, err)
	}
	return nil
}

// Retire renames the real directory backups/<name> to <name>.tmp, syncs
// backups/, then removes that directory (ADR 0025 decision 6). It refuses
// when <name>.tmp already exists, so the rename never replaces anything.
func (f *Files) Retire(name string) error {
	path, err := f.backupPath(name)
	if err != nil {
		return err
	}
	if err := requireDir(path); err != nil {
		return err
	}
	tmp := path + backup.TmpSuffix
	if err := requireAbsent(tmp); err != nil {
		return err
	}
	if err := os.Rename(path, tmp); err != nil {
		return fmt.Errorf("localfs: rename %s: %w", path, err)
	}
	if err := f.syncPath(f.backupsDir()); err != nil {
		return fmt.Errorf("localfs: sync %s: %w", f.backupsDir(), err)
	}
	if err := os.RemoveAll(tmp); err != nil {
		return fmt.Errorf("localfs: remove %s: %w", tmp, err)
	}
	return nil
}

// ListSnapshots returns the names of the regular files in snapshots/. A
// missing snapshots/ gives nil, nil; anything but a real directory fails.
func (f *Files) ListSnapshots() ([]string, error) {
	dir := filepath.Join(f.dataDir, snapshotsDirName)
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("localfs: stat %s: %w", dir, err)
	case !fi.IsDir():
		return nil, fmt.Errorf("localfs: %s is not a directory", dir)
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("localfs: read %s: %w", dir, err)
	}
	var names []string
	for _, de := range des {
		if de.Type().IsRegular() {
			names = append(names, de.Name())
		}
	}
	return names, nil
}

// RemoveSnapshot removes the regular file snapshots/<name>.
func (f *Files) RemoveSnapshot(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	path := filepath.Join(f.dataDir, snapshotsDirName, name)
	if err := requireRegular(path); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("localfs: remove %s: %w", path, err)
	}
	return nil
}

// FreeBytes is the space available to the process on the filesystem that
// holds backups/ (ADR 0025 decision 7).
func (f *Files) FreeBytes() (int64, error) {
	dir := f.backupsDir()
	n, err := freeBytes(dir)
	if err != nil {
		return 0, fmt.Errorf("localfs: free space of %s: %w", dir, err)
	}
	return n, nil
}

// LiveBytes is the size of <DATA_DIR>/ops-copilot.db plus its -wal file (0
// when the -wal file is missing), both read with Lstat. Either one that is
// not a regular file fails.
func (f *Files) LiveBytes() (int64, error) {
	db := filepath.Join(f.dataDir, dbName)
	fi, err := os.Lstat(db)
	if err != nil {
		return 0, fmt.Errorf("localfs: stat %s: %w", db, err)
	}
	if !fi.Mode().IsRegular() {
		return 0, fmt.Errorf("localfs: %s is not a regular file", db)
	}
	size := fi.Size()

	wal := db + walSuffix
	fi, err = os.Lstat(wal)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return size, nil
	case err != nil:
		return 0, fmt.Errorf("localfs: stat %s: %w", wal, err)
	case !fi.Mode().IsRegular():
		return 0, fmt.Errorf("localfs: %s is not a regular file", wal)
	}
	return size + fi.Size(), nil
}

// Begin refuses when backups/<name> or backups/<name>.tmp exists, creates
// backups/<name>.tmp/ and its uploads/ (0700) and returns the absolute
// path backups/<name>.tmp/ops-copilot.db, which it does not create.
func (f *Files) Begin(name string) (string, error) {
	final, err := f.backupPath(name)
	if err != nil {
		return "", err
	}
	tmp := final + backup.TmpSuffix
	for _, p := range []string{final, tmp} {
		if err := requireAbsent(p); err != nil {
			return "", err
		}
	}
	for _, d := range []string{tmp, filepath.Join(tmp, uploadsDirName)} {
		if err := os.Mkdir(d, dirMode); err != nil {
			return "", fmt.Errorf("localfs: create %s: %w", d, err)
		}
	}
	return filepath.Join(tmp, dbName), nil
}

// Finish syncs, in this order, backups/<name>.tmp/ops-copilot.db (a
// regular file), each uploads/<hh>/ of the backup, its uploads/ and
// backups/<name>.tmp/; refuses when backups/<name> exists; renames
// <name>.tmp to <name>; syncs backups/ (ADR 0025 decision 3). When that
// last sync fails, Finish returns its error with the rename done: the
// backup is whole under <name>, and the retry's done path syncs backups/
// again with SyncBackups.
func (f *Files) Finish(name string) error {
	final, err := f.backupPath(name)
	if err != nil {
		return err
	}
	tmp := final + backup.TmpSuffix
	if err := requireDir(tmp); err != nil {
		return err
	}
	db := filepath.Join(tmp, dbName)
	if err := requireRegular(db); err != nil {
		return err
	}
	if err := f.syncPath(db); err != nil {
		return fmt.Errorf("localfs: sync %s: %w", db, err)
	}

	uploads := filepath.Join(tmp, uploadsDirName)
	if err := requireDir(uploads); err != nil {
		return err
	}
	des, err := os.ReadDir(uploads)
	if err != nil {
		return fmt.Errorf("localfs: read %s: %w", uploads, err)
	}
	for _, de := range des {
		if !de.Type().IsDir() || !validPrefix(de.Name()) {
			continue
		}
		hh := filepath.Join(uploads, de.Name())
		if err := f.syncPath(hh); err != nil {
			return fmt.Errorf("localfs: sync %s: %w", hh, err)
		}
	}
	for _, d := range []string{uploads, tmp} {
		if err := f.syncPath(d); err != nil {
			return fmt.Errorf("localfs: sync %s: %w", d, err)
		}
	}

	if err := requireAbsent(final); err != nil {
		return err
	}
	if err := os.Rename(tmp, final); err != nil {
		return fmt.Errorf("localfs: rename %s: %w", tmp, err)
	}
	return f.SyncBackups()
}

// SyncBackups syncs backups/, so a rename in it is on disk (ADR 0025
// decision 3).
func (f *Files) SyncBackups() error {
	if err := f.syncPath(f.backupsDir()); err != nil {
		return fmt.Errorf("localfs: sync %s: %w", f.backupsDir(), err)
	}
	return nil
}

// backupsDir returns <DATA_DIR>/backups.
func (f *Files) backupsDir() string {
	return filepath.Join(f.dataDir, backupsDirName)
}

// backupPath returns backups/<name> after checking name.
func (f *Files) backupPath(name string) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	return filepath.Join(f.backupsDir(), name), nil
}

// syncPath flushes the file or directory at path to disk. Every fsync of
// the package goes through it.
func (f *Files) syncPath(path string) (err error) {
	file, err := os.Open(path) //nolint:gosec // G304: path is DATA_DIR plus a checked entry name
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	return f.sync(file)
}

// checkName refuses a name that is not a plain entry name: empty, ".",
// ".." or holding a path separator.
func checkName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("localfs: invalid entry name %q", name)
	}
	return nil
}

// requireDir refuses path unless it is a real directory, not a symlink.
func requireDir(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("localfs: stat %s: %w", path, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("localfs: %s is not a directory", path)
	}
	return nil
}

// requireRegular refuses path unless it is a regular file, not a symlink.
func requireRegular(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("localfs: stat %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("localfs: %s is not a regular file", path)
	}
	return nil
}

// requireAbsent refuses path when anything is there, a symlink included.
func requireAbsent(path string) error {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return fmt.Errorf("localfs: %s already exists", path)
	case errors.Is(err, fs.ErrNotExist):
		return nil
	}
	return fmt.Errorf("localfs: stat %s: %w", path, err)
}

// isRegular reports whether path is a regular file, not a symlink. A
// missing path is false.
func isRegular(path string) (bool, error) {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("localfs: stat %s: %w", path, err)
	}
	return fi.Mode().IsRegular(), nil
}
