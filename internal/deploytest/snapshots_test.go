package deploytest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// started is the <started> of the tests on plain files: ten minutes before
// the clock of a new host.
const started = "20261128T115000Z"

// The migrations of the store tests. The third fails until it is corrected.
const (
	migration1   = "CREATE TABLE a(id INTEGER PRIMARY KEY, name TEXT NOT NULL) STRICT;\n"
	migration2   = "CREATE TABLE b(id INTEGER PRIMARY KEY) STRICT;\nDELETE FROM a;\n"
	badMigration = "INSERT INTO missing(id) VALUES (1);\n"
)

// migrationSet numbers scripts as migrations from 1.
func migrationSet(scripts ...string) fstest.MapFS {
	set := fstest.MapFS{}
	for i, sql := range scripts {
		set[fmt.Sprintf("%04d_m.sql", i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	return set
}

// openStore opens the database of h as an image that knows set does.
func openStore(h *host, set fstest.MapFS) (*sqlite.DB, error) {
	return sqlite.Open(h.t.Context(), sqlite.Options{
		Dir: h.data(), Migrations: set, Clock: h, Logger: slog.New(slog.DiscardHandler),
	})
}

// snapshot returns the name of a snapshot.
func snapshot(from, to, at string) string {
	return "pre-migration-v" + from + "-to-v" + to + "-" + at + ".db"
}

// Paths in the data directory of a host.
func dbPath(h *host) string                { return filepath.Join(h.data(), "ops-copilot.db") }
func snapshotDir(h *host) string           { return filepath.Join(h.data(), "snapshots") }
func inSnapshots(h *host, n string) string { return filepath.Join(snapshotDir(h), n) }

// plantDatabase writes a database with its -wal and -shm, as an image that
// was killed leaves them, and the snapshots named, each holding its own name.
func plantDatabase(h *host, snapshots ...string) {
	h.t.Helper()
	writeFile(h.t, dbPath(h), "live")
	writeFile(h.t, dbPath(h)+"-wal", "wal")
	writeFile(h.t, dbPath(h)+"-shm", "shm")
	mkdir(h.t, snapshotDir(h), 0o700)
	for _, name := range snapshots {
		writeFile(h.t, inSnapshots(h, name), name)
	}
}

// plantOtherFiles puts in snapshots/ what is not a snapshot, under names that
// would win over any real one if they counted. It returns the paths, and that
// of a file outside data/ that symlinks among them point to.
func plantOtherFiles(h *host) (paths []string, outside string) {
	h.t.Helper()
	const at = started
	outside = filepath.Join(h.dir, "outside")
	writeFile(h.t, outside, "outside")
	for _, name := range []string{
		snapshot("0", "3", at) + ".tmp",
		snapshot("0", "3", at) + ".tmp-journal",
		snapshot("0", "3", at) + "\n.db",
		snapshot("01", "3", at),
		snapshot("0", "03", at),
		snapshot("-1", "3", at),
		snapshot("", "3", at),
		snapshot("00000000000000000000", "3", at),
		snapshot("18446744073709551616", "3", at), // 2^64, 0 when it wraps
		snapshot("0", "18446744073709551616", at),
		snapshot("0", "3", "2026-11-28T11:50:00Z"),
		snapshot("0", "3", "20261128T115000"),
		snapshot("0", "3", "20261128T115000.5Z"),
		snapshot("0", "3", "20261340T000000Z"),
		snapshot("0", "3", "20270229T000000Z"),
		snapshot("0", "3", "20261128T240000Z"),
		snapshot("0", "3", "20261128T115960Z"),
		"x" + snapshot("0", "3", at),
		"notes.db",
	} {
		writeFile(h.t, inSnapshots(h, name), "other")
		paths = append(paths, inSnapshots(h, name))
	}
	link := inSnapshots(h, snapshot("0", "4", at))
	symlink(h.t, outside, link)
	dir := inSnapshots(h, snapshot("0", "5", at))
	mkdir(h.t, dir, 0o700)
	return append(paths, link, dir), outside
}

// restore runs snapshots.sh restore on the data directory of h.
func restore(h *host, since string) result {
	h.t.Helper()
	return h.run("snapshots.sh", "restore", h.data(), since)
}

// checkRestored fails unless got is a restore of the snapshot name.
func checkRestored(t *testing.T, got result, name string) {
	t.Helper()
	if want := (result{stdout: name + "\n"}); got != want {
		t.Errorf("restore = %+v, want %+v", got, want)
	}
}

// checkContent fails unless the file at path holds want.
func checkContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path) //nolint:gosec // G304: a path of the test's host
	if err != nil {
		t.Error(err)
	} else if string(got) != want {
		t.Errorf("%s holds %q, want %q", filepath.Base(path), got, want)
	}
}

// exists reports whether anything is at path.
func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func TestRestorePicksTheOldestSchema(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	previous := migrationSet(migration1)
	failing := migrationSet(migration1, migration2, badMigration)

	db, err := openStore(h, previous)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Write(t.Context(), func(ctx context.Context) error {
		tx, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO a(id, name) VALUES (1, 'kept')")
		return err
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}

	// The new image starts, applies v2, fails v3 and is restarted.
	h.advance(time.Hour)
	since := h.Now().Format(startedLayout)
	for range 2 {
		h.advance(time.Second)
		if db, err := openStore(h, failing); err == nil {
			_ = db.Close()
			t.Fatal("the failing migration was applied")
		}
	}
	oldest := snapshot("1", "3", h.Now().Add(-time.Second).Format(startedLayout))
	partly := snapshot("2", "3", h.Now().Format(startedLayout))
	for _, name := range []string{oldest, partly} {
		if !exists(t, inSnapshots(h, name)) {
			t.Fatalf("the store did not write %s", name)
		}
	}
	if db, err := openStore(h, previous); !errors.Is(err, sqlite.ErrSchemaTooNew) {
		if err == nil {
			_ = db.Close()
		}
		t.Fatalf("the previous image before the restore: %v, want ErrSchemaTooNew", err)
	}

	checkRestored(t, restore(h, since), oldest)

	db, err = openStore(h, previous)
	if err != nil {
		t.Fatalf("the previous image after the restore: %v", err)
	}
	defer func() { _ = db.Close() }()
	var name string
	if err := db.Reader().QueryRowContext(t.Context(), "SELECT name FROM a WHERE id = 1").Scan(&name); err != nil || name != "kept" {
		t.Errorf("row 1 = %q, %v, want the one written before the update", name, err)
	}
}

func TestRestoreOrder(t *testing.T) {
	t.Parallel()
	const before, later = "20261128T114959Z", "20261128T115001Z"
	tests := []struct {
		name      string
		snapshots []string
		want      string // the one restored, or none
	}{
		{
			name:      "versions compare as numbers",
			snapshots: []string{snapshot("10", "11", started), snapshot("9", "11", later)},
			want:      snapshot("9", "11", later),
		},
		{
			name:      "the earliest of one version",
			snapshots: []string{snapshot("2", "3", later), snapshot("2", "4", started), snapshot("2", "3", "20261128T115002Z")},
			want:      snapshot("2", "4", started),
		},
		{
			name:      "one second before the start is ignored",
			snapshots: []string{snapshot("1", "3", before), snapshot("2", "3", later)},
			want:      snapshot("2", "3", later),
		},
		{
			name:      "the second of the start counts",
			snapshots: []string{snapshot("1", "3", started)},
			want:      snapshot("1", "3", started),
		},
		{
			name:      "the second of the clock counts",
			snapshots: []string{snapshot("1", "3", startTime.Format(startedLayout))},
			want:      snapshot("1", "3", startTime.Format(startedLayout)),
		},
		{
			name:      "only older ones",
			snapshots: []string{snapshot("1", "3", before)},
		},
		{
			name: "none",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			plantDatabase(h, tt.snapshots...)
			unchanged := tree(t, h.data())

			got := restore(h, started)

			if tt.want != "" {
				checkRestored(t, got, tt.want)
				checkContent(t, dbPath(h), tt.want)
				return
			}
			if got != (result{}) {
				t.Errorf("restore = %+v, want exit 0 and no output", got)
			}
			if now := tree(t, h.data()); now != unchanged {
				t.Errorf("data/ changed from\n%s\nto\n%s", unchanged, now)
			}
		})
	}
	t.Run("no snapshots directory", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		writeFile(t, dbPath(h), "live")
		if got := restore(h, started); got != (result{}) {
			t.Errorf("restore = %+v, want exit 0 and no output", got)
		}
		checkContent(t, dbPath(h), "live")
	})
}

func TestRestoreReplacesFiles(t *testing.T) {
	t.Parallel()
	name := snapshot("1", "2", started)
	leftovers := func(t *testing.T, h *host) []string {
		t.Helper()
		found, err := filepath.Glob(dbPath(h) + ".restore.*")
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	check := func(t *testing.T, h *host) {
		t.Helper()
		checkContent(t, dbPath(h), name)
		checkContent(t, inSnapshots(h, name), name)
		if fi, err := os.Lstat(dbPath(h)); err != nil {
			t.Error(err)
		} else if fi.Mode() != 0o600 {
			t.Errorf("the database has mode %v, want a regular file with 0600", fi.Mode())
		}
		for _, suffix := range []string{"-wal", "-shm"} {
			if exists(t, dbPath(h)+suffix) {
				t.Errorf("%s is still there", suffix)
			}
		}
		if found := leftovers(t, h); len(found) != 0 {
			t.Errorf("temporary copies left: %q", found)
		}
	}

	t.Run("after a killed run", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		plantDatabase(h, name)
		writeFile(t, dbPath(h)+".restore.aaaaaa", "half")
		writeFile(t, dbPath(h)+".restore.bbbbbb", "half")
		// The mode of the snapshot does not carry over.
		if err := os.Chmod(inSnapshots(h, name), 0o400); err != nil {
			t.Fatal(err)
		}
		checkRestored(t, restore(h, started), name)
		check(t, h)
	})
	t.Run("no database", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		plantDatabase(h, name)
		if err := os.Remove(dbPath(h)); err != nil {
			t.Fatal(err)
		}
		checkRestored(t, restore(h, started), name)
		check(t, h)
	})
	// Each step from the first change on can fail; the next run finishes.
	for _, command := range []string{"rm", "mktemp", "cp", "chmod", "sync", "mv"} {
		t.Run("after "+command+" failed", func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			plantDatabase(h, name)
			stub := filepath.Join(h.bin, command)
			writeExecutable(t, stub, "#!/bin/sh\nexit 7\n")

			got := restore(h, started)
			if got.code != 1 || got.stdout != "" || got.stderr == "" {
				t.Errorf("restore = %+v, want exit 1 and a reason", got)
			}
			checkContent(t, dbPath(h), "live")
			checkContent(t, inSnapshots(h, name), name)
			if found := leftovers(t, h); len(found) != 0 {
				t.Errorf("temporary copies left: %q", found)
			}

			if err := os.Remove(stub); err != nil {
				t.Fatal(err)
			}
			checkRestored(t, restore(h, started), name)
			check(t, h)
		})
	}
}

func TestRestoreRefuses(t *testing.T) {
	t.Parallel()
	name := snapshot("1", "2", started)
	const future = "20261128T120001Z" // a second after the clock

	tests := []struct {
		name string
		// arrange changes a host that would restore the snapshot name. It
		// returns the data directory and <started> to pass, or "" for the
		// usual ones.
		arrange func(t *testing.T, h *host) (data, since string)
	}{
		{"a snapshot from the future", func(t *testing.T, h *host) (string, string) {
			writeFile(t, inSnapshots(h, snapshot("0", "2", future)), "future")
			return "", ""
		}},
		{"a snapshot from the future that would not be chosen", func(t *testing.T, h *host) (string, string) {
			writeFile(t, inSnapshots(h, snapshot("2", "3", future)), "future")
			return "", ""
		}},
		{"no room", func(_ *testing.T, h *host) (string, string) {
			h.setState(func(s *fakeState) { s.DiskFree = int64(len(name)) - 1 })
			return "", ""
		}},
		{"no room, a symlink as a leftover", func(t *testing.T, h *host) (string, string) {
			h.setState(func(s *fakeState) { s.DiskFree = 0 })
			big := filepath.Join(h.dir, "big")
			writeFile(t, big, strings.Repeat("x", 64<<10))
			symlink(t, big, dbPath(h)+".restore.aaaaaa")
			return "", ""
		}},
		{"no room, a leftover with no blocks", func(t *testing.T, h *host) (string, string) {
			h.setState(func(s *fakeState) { s.DiskFree = 0 })
			writeFile(t, dbPath(h)+".restore.aaaaaa", "")
			if err := os.Truncate(dbPath(h)+".restore.aaaaaa", 64<<10); err != nil {
				t.Fatal(err)
			}
			return "", ""
		}},
		{"the snapshot cannot be read", func(t *testing.T, h *host) (string, string) {
			if err := os.Chmod(inSnapshots(h, name), 0); err != nil {
				t.Fatal(err)
			}
			return "", ""
		}},
		{"snapshots cannot be read", func(t *testing.T, h *host) (string, string) {
			if err := os.Chmod(snapshotDir(h), 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(snapshotDir(h), 0o700) }) //nolint:gosec // G302: a directory
			return "", ""
		}},
		{"data is a symlink", func(t *testing.T, h *host) (string, string) {
			symlink(t, h.data(), filepath.Join(h.dir, "link"))
			return filepath.Join(h.dir, "link"), ""
		}},
		{"data is a symlink, with a slash after it", func(t *testing.T, h *host) (string, string) {
			symlink(t, h.data(), filepath.Join(h.dir, "link"))
			return filepath.Join(h.dir, "link") + "//", ""
		}},
		{"data is missing", func(_ *testing.T, h *host) (string, string) {
			return filepath.Join(h.dir, "missing"), ""
		}},
		{"snapshots is a symlink", func(t *testing.T, h *host) (string, string) {
			moved := filepath.Join(h.dir, "moved")
			if err := os.Rename(snapshotDir(h), moved); err != nil {
				t.Fatal(err)
			}
			symlink(t, moved, snapshotDir(h))
			return "", ""
		}},
		{"snapshots is a dangling symlink", func(t *testing.T, h *host) (string, string) {
			if err := os.RemoveAll(snapshotDir(h)); err != nil {
				t.Fatal(err)
			}
			symlink(t, "nowhere", snapshotDir(h))
			return "", ""
		}},
		{"the database is a symlink", func(t *testing.T, h *host) (string, string) {
			moved := filepath.Join(h.dir, "moved")
			if err := os.Rename(dbPath(h), moved); err != nil {
				t.Fatal(err)
			}
			symlink(t, moved, dbPath(h))
			return "", ""
		}},
		{"the database is a directory", func(t *testing.T, h *host) (string, string) {
			if err := os.Remove(dbPath(h)); err != nil {
				t.Fatal(err)
			}
			mkdir(t, dbPath(h), 0o700)
			return "", ""
		}},
		{"started is not a time", func(*testing.T, *host) (string, string) { return "", "yesterday" }},
		{"started is an impossible time", func(*testing.T, *host) (string, string) { return "", "20260229T000000Z" }},
		{"started has more after it", func(*testing.T, *host) (string, string) { return "", started + "\n" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			plantDatabase(h, name)
			data, since := tt.arrange(t, h)
			if data == "" {
				data = h.data()
			}
			if since == "" {
				since = started
			}
			unchanged := tree(t, h.dir)

			got := h.run("snapshots.sh", "restore", data, since)

			if got.code != 1 || got.stdout != "" || !strings.HasPrefix(got.stderr, "ops-copilot-snapshots: ") {
				t.Errorf("restore = %+v, want exit 1 and a reason", got)
			}
			if now := tree(t, h.dir); now != unchanged {
				t.Errorf("the host changed from\n%s\nto\n%s", unchanged, now)
			}
		})
	}

	t.Run("a leftover with a second name makes no room", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		plantDatabase(h, name)
		h.setState(func(s *fakeState) { s.DiskFree = 0 })
		writeFile(t, dbPath(h)+".restore.aaaaaa", strings.Repeat("x", 64<<10))
		if err := os.Link(dbPath(h)+".restore.aaaaaa", filepath.Join(h.data(), "other")); err != nil {
			t.Fatal(err)
		}
		unchanged := tree(t, h.dir)
		if got := restore(h, started); got.code != 1 || got.stderr == "" {
			t.Errorf("restore = %+v, want exit 1 and a reason", got)
		}
		if now := tree(t, h.dir); now != unchanged {
			t.Errorf("the host changed from\n%s\nto\n%s", unchanged, now)
		}
	})
	t.Run("EUID in the environment", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		plantDatabase(h, name)
		h.env = []string{"EUID=65532"}
		unchanged := tree(t, h.dir)
		if got := restore(h, started); got.code != 1 || !strings.Contains(got.stderr, "EUID") {
			t.Errorf("restore = %+v, want exit 1 and a reason", got)
		}
		if now := tree(t, h.dir); now != unchanged {
			t.Errorf("the host changed from\n%s\nto\n%s", unchanged, now)
		}
	})
	t.Run("not when a leftover makes the room", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		plantDatabase(h, name)
		h.setState(func(s *fakeState) { s.DiskFree = 0 })
		writeFile(t, dbPath(h)+".restore.aaaaaa", strings.Repeat("x", 64<<10))
		checkRestored(t, restore(h, started), name)
		checkContent(t, dbPath(h), name)
	})

	for _, args := range [][]string{
		{},
		{"restore"},
		{"restore", "data"},
		{"restore", "data", started, "more"},
		{"remove", "data", started},
	} {
		t.Run(fmt.Sprintf("usage %q", args), func(t *testing.T) {
			t.Parallel()
			got := newHost(t).run("snapshots.sh", args...)
			if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, "usage: ") {
				t.Errorf("snapshots.sh %q = %+v, want exit 2 and the usage", args, got)
			}
		})
	}
}

func TestRestoreIgnoresOtherFiles(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	plantDatabase(h)
	paths, outside := plantOtherFiles(h)
	// A planted link under the name of a temporary copy is not written to.
	link := dbPath(h) + ".restore.aaaaaa"
	symlink(t, outside, link)
	unchanged := tree(t, h.dir)

	if got := restore(h, started); got != (result{}) {
		t.Errorf("restore = %+v, want exit 0 and no output", got)
	}
	if now := tree(t, h.dir); now != unchanged {
		t.Errorf("the host changed from\n%s\nto\n%s", unchanged, now)
	}

	name := snapshot("7", "8", started)
	writeFile(t, inSnapshots(h, name), name)
	checkRestored(t, restore(h, started), name)
	checkContent(t, dbPath(h), name)
	checkContent(t, outside, "outside")
	for _, path := range append(paths, link) {
		if !exists(t, path) {
			t.Errorf("%q is gone", path)
		}
	}
}

func TestClear(t *testing.T) {
	t.Parallel()
	clearSnapshots := func(h *host) result {
		h.t.Helper()
		return h.run("snapshots.sh", "clear", h.data(), started)
	}

	t.Run("deletes the snapshots of the update", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		// The clock may have stepped back since: clear does not ask it.
		gone := []string{
			snapshot("1", "3", started),
			snapshot("2", "3", "20261128T115001Z"),
			snapshot("10", "12", "20261128T130000Z"),
		}
		kept := []string{snapshot("1", "3", "20261128T114959Z"), snapshot("0", "1", "20251231T235959Z")}
		plantDatabase(h, append(kept, gone...)...)
		others, outside := plantOtherFiles(h)

		if got := clearSnapshots(h); got != (result{}) {
			t.Errorf("clear = %+v, want exit 0 and no output", got)
		}
		for _, name := range gone {
			if exists(t, inSnapshots(h, name)) {
				t.Errorf("%s is still there", name)
			}
		}
		for _, name := range kept {
			checkContent(t, inSnapshots(h, name), name)
		}
		for _, path := range others {
			if !exists(t, path) {
				t.Errorf("%q is gone", path)
			}
		}
		checkContent(t, outside, "outside")
		checkContent(t, dbPath(h), "live")
		checkContent(t, dbPath(h)+"-wal", "wal")
	})
	t.Run("deletes the copy of a killed restore", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		plantDatabase(h)
		writeFile(t, dbPath(h)+".restore.aaaaaa", "half")
		if got := clearSnapshots(h); got != (result{}) {
			t.Errorf("clear = %+v, want exit 0 and no output", got)
		}
		if exists(t, dbPath(h)+".restore.aaaaaa") {
			t.Error("the copy is still there")
		}
		checkContent(t, dbPath(h), "live")
	})
	t.Run("an odd directory name", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		name := snapshot("1", "2", started)
		plantDatabase(h, name)
		odd := filepath.Join(h.dir, "a & b")
		if err := os.Rename(h.data(), odd); err != nil {
			t.Fatal(err)
		}
		if got := h.run("snapshots.sh", "clear", odd, started); got != (result{}) {
			t.Errorf("clear = %+v, want exit 0 and no output", got)
		}
		if exists(t, filepath.Join(odd, "snapshots", name)) {
			t.Errorf("%s is still there", name)
		}
	})
	t.Run("refuses a wrong time", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		plantDatabase(h, snapshot("1", "2", started))
		unchanged := tree(t, h.dir)
		if got := h.run("snapshots.sh", "clear", h.data(), "yesterday"); got.code != 1 || got.stderr == "" {
			t.Errorf("clear = %+v, want exit 1 and a reason", got)
		}
		if now := tree(t, h.dir); now != unchanged {
			t.Errorf("the host changed from\n%s\nto\n%s", unchanged, now)
		}
	})
	t.Run("no snapshots directory", func(t *testing.T) {
		t.Parallel()
		if got := clearSnapshots(newHost(t)); got != (result{}) {
			t.Errorf("clear = %+v, want exit 0 and no output", got)
		}
	})
	t.Run("nothing to delete", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		plantDatabase(h)
		if got := clearSnapshots(h); got != (result{}) {
			t.Errorf("clear = %+v, want exit 0 and no output", got)
		}
	})
	t.Run("refuses a symlink to snapshots", func(t *testing.T) {
		t.Parallel()
		h := newHost(t)
		plantDatabase(h, snapshot("1", "2", started))
		moved := filepath.Join(h.dir, "moved")
		if err := os.Rename(snapshotDir(h), moved); err != nil {
			t.Fatal(err)
		}
		symlink(t, moved, snapshotDir(h))
		unchanged := tree(t, h.dir)
		if got := clearSnapshots(h); got.code != 1 || got.stderr == "" {
			t.Errorf("clear = %+v, want exit 1 and a reason", got)
		}
		if now := tree(t, h.dir); now != unchanged {
			t.Errorf("the host changed from\n%s\nto\n%s", unchanged, now)
		}
	})
}
