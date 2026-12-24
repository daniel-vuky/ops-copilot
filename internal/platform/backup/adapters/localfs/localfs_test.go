package localfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/backup"
)

// testName is a backup name in the layout of ADR 0025 decision 3.
const testName = "20261219T030000Z"

// newFiles returns Files on a fresh data dir, and that dir.
func newFiles(t *testing.T) (*Files, string) {
	t.Helper()
	dir := t.TempDir()
	f, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return f, dir
}

// newReady returns Files whose backups/ exists, and the data dir.
func newReady(t *testing.T) (*Files, string) {
	t.Helper()
	f, dir := newFiles(t)
	if _, err := f.ListBackups(); err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	return f, dir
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

// mkdir creates path and its parents with mode.
func mkdir(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, mode); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

// writeFile writes b to path with mode 0600.
func writeFile(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// symlink makes link point at target.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s: %v", link, err)
	}
}

// exists reports whether something is at path, without following a symlink.
func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return true
	case errors.Is(err, fs.ErrNotExist):
		return false
	}
	t.Fatalf("lstat %s: %v", path, err)
	return false
}

func TestDatabaseNameMatchesStore(t *testing.T) {
	if dbName != sqlite.FileName {
		t.Errorf("dbName = %q, want sqlite.FileName %q", dbName, sqlite.FileName)
	}
	if snapshotsDirName != sqlite.SnapshotDirName {
		t.Errorf("snapshotsDirName = %q, want sqlite.SnapshotDirName %q", snapshotsDirName, sqlite.SnapshotDirName)
	}
}

func TestNewRefusesEmptyAndTouchesNothing(t *testing.T) {
	if _, err := New(""); err == nil {
		t.Fatal(`New("") = nil error, want an error`)
	}
	f, dir := newFiles(t)
	if !filepath.IsAbs(f.dataDir) {
		t.Errorf("dataDir = %q, want an absolute path", f.dataDir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read data dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("New created %d entries in the data dir, want 0", len(entries))
	}
}

func TestListBackupsCreatesDir(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		f, dir := newFiles(t)
		var synced []string
		f.sync = func(file *os.File) error {
			synced = append(synced, file.Name())
			return nil
		}
		got, err := f.ListBackups()
		if err != nil {
			t.Fatalf("ListBackups: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("ListBackups = %v, want none", got)
		}
		if perm := permOf(t, filepath.Join(dir, backupsDirName)); perm != dirMode {
			t.Errorf("backups mode = %04o, want %04o", perm, dirMode)
		}
		if !slices.Contains(synced, dir) {
			t.Errorf("synced %q, want the data dir %q synced after creating backups/", synced, dir)
		}
	})
	t.Run("existing 0755", func(t *testing.T) {
		f, dir := newFiles(t)
		mkdir(t, filepath.Join(dir, backupsDirName), 0o755)
		if _, err := f.ListBackups(); err != nil {
			t.Fatalf("ListBackups: %v", err)
		}
		if perm := permOf(t, filepath.Join(dir, backupsDirName)); perm != dirMode {
			t.Errorf("backups mode = %04o, want %04o", perm, dirMode)
		}
	})
	t.Run("symlink to a directory", func(t *testing.T) {
		f, dir := newFiles(t)
		target := filepath.Join(t.TempDir(), "elsewhere")
		mkdir(t, target, 0o755)
		symlink(t, target, filepath.Join(dir, backupsDirName))
		if _, err := f.ListBackups(); err == nil {
			t.Fatal("ListBackups = nil error, want an error")
		}
		if perm := permOf(t, target); perm != 0o755 {
			t.Errorf("target mode = %04o, want 0755 unchanged", perm)
		}
	})
	t.Run("regular file", func(t *testing.T) {
		f, dir := newFiles(t)
		writeFile(t, filepath.Join(dir, backupsDirName), []byte("x"))
		if _, err := f.ListBackups(); err == nil {
			t.Fatal("ListBackups = nil error, want an error")
		}
	})
}

func TestListBackupsEntries(t *testing.T) {
	f, dir := newReady(t)
	b := filepath.Join(dir, backupsDirName)

	mkdir(t, filepath.Join(b, "full"), 0o700)
	writeFile(t, filepath.Join(b, "full", dbName), []byte("db"))
	mkdir(t, filepath.Join(b, "empty"), 0o700)
	mkdir(t, filepath.Join(b, "linked"), 0o700)
	other := filepath.Join(t.TempDir(), "other.db")
	writeFile(t, other, []byte("db"))
	symlink(t, other, filepath.Join(b, "linked", dbName))
	target := filepath.Join(t.TempDir(), "target")
	mkdir(t, target, 0o700)
	writeFile(t, filepath.Join(target, dbName), []byte("db"))
	symlink(t, target, filepath.Join(b, "symdir"))
	writeFile(t, filepath.Join(b, "file"), []byte("x"))

	got, err := f.ListBackups()
	if err != nil {
		t.Fatalf("ListBackups: %v", err)
	}
	want := []backup.Entry{
		{Name: "empty", Dir: true},
		{Name: "file"},
		{Name: "full", Dir: true, Complete: true},
		{Name: "linked", Dir: true},
		{Name: "symdir"},
	}
	slices.SortFunc(got, func(a, b backup.Entry) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	if !slices.Equal(got, want) {
		t.Errorf("ListBackups =\n%+v\nwant\n%+v", got, want)
	}
}

// TestListBackupsUnreadableEntry checks that a directory the process
// cannot search stops the listing only when its name is a backup's: a
// foreign entry is reported incomplete, a backup-named one fails closed so
// retention never takes it for incomplete.
func TestListBackupsUnreadableEntry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entry   string
		wantErr bool
	}{
		{"foreign", "lost+found", false},
		{"backup", testName, true},
		{"backup tmp", testName + backup.TmpSuffix, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, dir := newReady(t)
			d := filepath.Join(dir, backupsDirName, tc.entry)
			mkdir(t, d, 0o700)
			writeFile(t, filepath.Join(d, dbName), []byte("db"))
			if err := os.Chmod(d, 0); err != nil {
				t.Fatalf("chmod %s: %v", d, err)
			}
			t.Cleanup(func() { _ = os.Chmod(d, dirMode) })
			if _, err := os.Lstat(filepath.Join(d, dbName)); !errors.Is(err, fs.ErrPermission) {
				t.Skipf("lstat in a mode-0 directory = %v, want a permission error (running with CAP_DAC_OVERRIDE?)", err)
			}

			got, err := f.ListBackups()
			if tc.wantErr {
				if err == nil {
					t.Errorf("ListBackups = %+v, nil error; want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ListBackups: %v", err)
			}
			if want := []backup.Entry{{Name: tc.entry, Dir: true}}; !slices.Equal(got, want) {
				t.Errorf("ListBackups = %+v, want %+v", got, want)
			}
		})
	}
}

func TestListSnapshots(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		f, _ := newFiles(t)
		got, err := f.ListSnapshots()
		if err != nil || got != nil {
			t.Fatalf("ListSnapshots = %v, %v; want nil, nil", got, err)
		}
	})
	t.Run("regular files only", func(t *testing.T) {
		f, dir := newFiles(t)
		s := filepath.Join(dir, snapshotsDirName)
		mkdir(t, s, 0o700)
		writeFile(t, filepath.Join(s, "a.db"), []byte("a"))
		symlink(t, filepath.Join(s, "a.db"), filepath.Join(s, "b.db"))
		mkdir(t, filepath.Join(s, "c.db"), 0o700)
		got, err := f.ListSnapshots()
		if err != nil {
			t.Fatalf("ListSnapshots: %v", err)
		}
		if want := []string{"a.db"}; !slices.Equal(got, want) {
			t.Errorf("ListSnapshots = %v, want %v", got, want)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		f, dir := newFiles(t)
		target := filepath.Join(t.TempDir(), "snaps")
		mkdir(t, target, 0o700)
		symlink(t, target, filepath.Join(dir, snapshotsDirName))
		if _, err := f.ListSnapshots(); err == nil {
			t.Fatal("ListSnapshots = nil error, want an error")
		}
	})
}

func TestRemoveDirAndRetire(t *testing.T) {
	f, dir := newReady(t)
	b := filepath.Join(dir, backupsDirName)

	// RemoveDir removes a whole tree.
	mkdir(t, filepath.Join(b, "tree", "uploads", "ab"), 0o700)
	writeFile(t, filepath.Join(b, "tree", dbName), []byte("db"))
	writeFile(t, filepath.Join(b, "tree", "uploads", "ab", "f"), []byte("f"))
	if err := f.RemoveDir("tree"); err != nil {
		t.Fatalf("RemoveDir: %v", err)
	}
	if exists(t, filepath.Join(b, "tree")) {
		t.Error("RemoveDir left the tree")
	}

	// A missing name is not an error.
	if err := f.RemoveDir("missing" + backup.TmpSuffix); err != nil {
		t.Errorf("RemoveDir(missing) = %v, want nil", err)
	}

	// A symlink to a directory is refused and its target kept.
	target := filepath.Join(t.TempDir(), "target")
	mkdir(t, target, 0o700)
	writeFile(t, filepath.Join(target, "keep"), []byte("k"))
	symlink(t, target, filepath.Join(b, "link"))
	if err := f.RemoveDir("link"); err == nil {
		t.Error("RemoveDir(symlink) = nil error, want an error")
	}
	if !exists(t, filepath.Join(target, "keep")) {
		t.Error("RemoveDir(symlink) removed the target's file")
	}

	// Retire leaves neither the name nor its .tmp.
	mkdir(t, filepath.Join(b, "old", "uploads"), 0o700)
	writeFile(t, filepath.Join(b, "old", dbName), []byte("db"))
	if err := f.Retire("old"); err != nil {
		t.Fatalf("Retire: %v", err)
	}
	if exists(t, filepath.Join(b, "old")) || exists(t, filepath.Join(b, "old"+backup.TmpSuffix)) {
		t.Error("Retire left old or old.tmp")
	}

	// Retire refuses when <name>.tmp already exists, even empty, and keeps
	// <name>.
	mkdir(t, filepath.Join(b, "kept"), 0o700)
	writeFile(t, filepath.Join(b, "kept", dbName), []byte("db"))
	mkdir(t, filepath.Join(b, "kept"+backup.TmpSuffix), 0o700)
	if err := f.Retire("kept"); err == nil {
		t.Error("Retire with <name>.tmp present = nil error, want an error")
	}
	if !exists(t, filepath.Join(b, "kept", dbName)) {
		t.Error("refused Retire did not keep <name>")
	}

	// Retire refuses a symlink.
	if err := f.Retire("link"); err == nil {
		t.Error("Retire(symlink) = nil error, want an error")
	}
	if !exists(t, filepath.Join(target, "keep")) {
		t.Error("Retire(symlink) removed the target's file")
	}

	// Every method that takes a name refuses one that is not a plain entry
	// name.
	for _, name := range []string{"", ".", "..", "a/b"} {
		if err := f.RemoveDir(name); err == nil {
			t.Errorf("RemoveDir(%q) = nil error, want an error", name)
		}
		if err := f.Retire(name); err == nil {
			t.Errorf("Retire(%q) = nil error, want an error", name)
		}
		if err := f.RemoveSnapshot(name); err == nil {
			t.Errorf("RemoveSnapshot(%q) = nil error, want an error", name)
		}
		if _, err := f.Begin(name); err == nil {
			t.Errorf("Begin(%q) = nil error, want an error", name)
		}
		if err := f.Finish(name); err == nil {
			t.Errorf("Finish(%q) = nil error, want an error", name)
		}
	}
}

func TestRemoveSnapshot(t *testing.T) {
	f, dir := newFiles(t)
	s := filepath.Join(dir, snapshotsDirName)
	mkdir(t, s, 0o700)
	writeFile(t, filepath.Join(s, "a.db"), []byte("a"))
	symlink(t, filepath.Join(s, "a.db"), filepath.Join(s, "b.db"))
	mkdir(t, filepath.Join(s, "c.db"), 0o700)

	if err := f.RemoveSnapshot("a.db"); err != nil {
		t.Fatalf("RemoveSnapshot: %v", err)
	}
	if exists(t, filepath.Join(s, "a.db")) {
		t.Error("RemoveSnapshot left a.db")
	}
	if err := f.RemoveSnapshot("b.db"); err == nil {
		t.Error("RemoveSnapshot(symlink) = nil error, want an error")
	}
	if !exists(t, filepath.Join(s, "b.db")) {
		t.Error("RemoveSnapshot(symlink) removed it")
	}
	if err := f.RemoveSnapshot("c.db"); err == nil {
		t.Error("RemoveSnapshot(directory) = nil error, want an error")
	}
	if !exists(t, filepath.Join(s, "c.db")) {
		t.Error("RemoveSnapshot(directory) removed it")
	}
}

func TestFinishSyncOrder(t *testing.T) {
	f, dir := newReady(t)
	dbPath, err := f.Begin(testName)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	tmp := filepath.Join(dir, backupsDirName, testName+backup.TmpSuffix)
	writeFile(t, dbPath, []byte("db"))
	mkdir(t, filepath.Join(tmp, uploadsDirName, "ab"), 0o700)
	mkdir(t, filepath.Join(tmp, uploadsDirName, "cd"), 0o700)

	backupsDir := filepath.Join(dir, backupsDirName)
	final := filepath.Join(backupsDir, testName)
	var synced []string
	f.sync = func(file *os.File) error {
		name := file.Name()
		// backups/ must be synced after the rename, not before it.
		if name == backupsDir && (!exists(t, final) || exists(t, tmp)) {
			name += " (before rename)"
		}
		synced = append(synced, name)
		return nil
	}
	if err := f.Finish(testName); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	want := []string{
		filepath.Join(tmp, dbName),
		filepath.Join(tmp, uploadsDirName, "ab"),
		filepath.Join(tmp, uploadsDirName, "cd"),
		filepath.Join(tmp, uploadsDirName),
		tmp,
		backupsDir,
	}
	if !slices.Equal(synced, want) {
		t.Errorf("synced =\n%q\nwant\n%q", synced, want)
	}
}

// TestFinishBackupsSyncFails checks Finish's documented case: when the
// sync of backups/ after the rename fails, Finish returns the error but
// the backup is already under its final name, whole.
func TestFinishBackupsSyncFails(t *testing.T) {
	f, dir := newReady(t)
	dbPath, err := f.Begin(testName)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	writeFile(t, dbPath, []byte("db"))
	backupsDir := filepath.Join(dir, backupsDirName)
	errSync := errors.New("fake sync failure")
	f.sync = func(file *os.File) error {
		if file.Name() == backupsDir {
			return errSync
		}
		return nil
	}
	if err := f.Finish(testName); !errors.Is(err, errSync) {
		t.Fatalf("Finish = %v, want the backups/ sync error", err)
	}
	if !exists(t, filepath.Join(backupsDir, testName, dbName)) {
		t.Error("backup not under its final name after a failed backups/ sync")
	}
	if exists(t, filepath.Join(backupsDir, testName+backup.TmpSuffix)) {
		t.Error("<name>.tmp left after the rename")
	}
}

// TestSyncBackups checks that SyncBackups syncs backups/ and returns the
// sync's error.
func TestSyncBackups(t *testing.T) {
	f, dir := newReady(t)
	backupsDir := filepath.Join(dir, backupsDirName)
	var synced []string
	f.sync = func(file *os.File) error {
		synced = append(synced, file.Name())
		return nil
	}
	if err := f.SyncBackups(); err != nil {
		t.Fatalf("SyncBackups: %v", err)
	}
	if want := []string{backupsDir}; !slices.Equal(synced, want) {
		t.Errorf("synced %q, want %q", synced, want)
	}

	errSync := errors.New("fake sync failure")
	f.sync = func(*os.File) error { return errSync }
	if err := f.SyncBackups(); !errors.Is(err, errSync) {
		t.Errorf("SyncBackups = %v, want the sync error", err)
	}
}

func TestBeginFinish(t *testing.T) {
	f, dir := newReady(t)
	b := filepath.Join(dir, backupsDirName)
	tmp := filepath.Join(b, testName+backup.TmpSuffix)

	dbPath, err := f.Begin(testName)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if want := filepath.Join(tmp, dbName); dbPath != want {
		t.Errorf("Begin = %q, want %q", dbPath, want)
	}
	if !filepath.IsAbs(dbPath) {
		t.Errorf("Begin = %q, want an absolute path", dbPath)
	}
	if exists(t, dbPath) {
		t.Error("Begin created the database file")
	}
	for _, d := range []string{tmp, filepath.Join(tmp, uploadsDirName)} {
		if perm := permOf(t, d); perm != dirMode {
			t.Errorf("%s mode = %04o, want %04o", d, perm, dirMode)
		}
	}

	// Begin refuses while <name>.tmp exists.
	if _, err := f.Begin(testName); err == nil {
		t.Error("Begin with <name>.tmp present = nil error, want an error")
	}

	// Finish without the database file fails.
	if err := f.Finish(testName); err == nil {
		t.Error("Finish without the database file = nil error, want an error")
	}
	if !exists(t, tmp) {
		t.Fatal("failed Finish removed <name>.tmp")
	}

	writeFile(t, dbPath, []byte("db"))
	if err := f.Finish(testName); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if !exists(t, filepath.Join(b, testName, dbName)) {
		t.Error("Finish left no <name>/ops-copilot.db")
	}
	if exists(t, tmp) {
		t.Error("Finish left <name>.tmp")
	}

	// Begin refuses while <name> exists.
	if _, err := f.Begin(testName); err == nil {
		t.Error("Begin with <name> present = nil error, want an error")
	}

	// Finish refuses when <name> exists, even as an empty directory a
	// rename could replace, and keeps <name>.tmp.
	if err := os.RemoveAll(filepath.Join(b, testName)); err != nil {
		t.Fatalf("remove <name>: %v", err)
	}
	if err := os.Mkdir(filepath.Join(b, testName), 0o700); err != nil {
		t.Fatalf("mkdir <name>: %v", err)
	}
	mkdir(t, filepath.Join(tmp, uploadsDirName), 0o700)
	writeFile(t, filepath.Join(tmp, dbName), []byte("db2"))
	if err := f.Finish(testName); err == nil {
		t.Error("Finish with <name> present = nil error, want an error")
	}
	if !exists(t, filepath.Join(tmp, dbName)) {
		t.Error("refused Finish did not keep <name>.tmp")
	}
	if exists(t, filepath.Join(b, testName, dbName)) {
		t.Error("refused Finish moved the database into <name>")
	}
}

func TestFreeAndLiveBytes(t *testing.T) {
	f, dir := newReady(t)
	free, err := f.FreeBytes()
	if err != nil {
		t.Fatalf("FreeBytes: %v", err)
	}
	if free <= 0 {
		t.Errorf("FreeBytes = %d, want > 0", free)
	}

	if _, err := f.LiveBytes(); err == nil {
		t.Error("LiveBytes without the database = nil error, want an error")
	}
	db := filepath.Join(dir, dbName)
	writeFile(t, db, []byte("12345"))
	if got, err := f.LiveBytes(); err != nil || got != 5 {
		t.Errorf("LiveBytes without -wal = %d, %v; want 5, nil", got, err)
	}
	writeFile(t, db+walSuffix, []byte("1234567"))
	if got, err := f.LiveBytes(); err != nil || got != 5+7 {
		t.Errorf("LiveBytes = %d, %v; want 12, nil", got, err)
	}
}
