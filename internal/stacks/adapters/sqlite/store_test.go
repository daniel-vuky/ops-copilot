package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// testNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var testNow = time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

// projectUpdatedAt is the updated_at every test project is created with.
var projectUpdatedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// openStore opens a database with the embedded migrations in a temp dir
// and returns it with a store on it.
func openStore(t *testing.T) (*platformsqlite.DB, *Store) {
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
	return db, NewStore(db)
}

// write runs fn in its own Write and returns the Write's error.
func write(t *testing.T, db *platformsqlite.DB, fn func(ctx context.Context) error) error {
	t.Helper()
	return db.Write(t.Context(), fn)
}

// mustWrite runs fn in its own Write and fails the test on error.
func mustWrite(t *testing.T, db *platformsqlite.DB, fn func(ctx context.Context) error) {
	t.Helper()
	if err := write(t, db, fn); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// exec runs one statement in its own Write.
func exec(ctx context.Context, db *platformsqlite.DB, query string, args ...any) error {
	return db.Write(ctx, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
}

// addProject inserts a project named name and returns its id.
func addProject(t *testing.T, db *platformsqlite.DB, name string) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		res, err := q.ExecContext(ctx,
			"INSERT INTO projects (name, builtin, created_at, updated_at) VALUES (?, 0, ?, ?)",
			name, projectUpdatedAt, projectUpdatedAt)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id
}

func replace(t *testing.T, db *platformsqlite.DB, st *Store, project int64, name stacks.FileName,
	pkgs []stacks.Package, at time.Time,
) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		return st.ReplaceFile(ctx, project, name, pkgs, at)
	})
}

func addHand(t *testing.T, db *platformsqlite.DB, st *Store, project int64, p stacks.Package) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		return st.AddHandEntry(ctx, project, p, testNow)
	})
}

func read(t *testing.T, st *Store, project int64) stacks.Stack {
	t.Helper()
	s, err := st.Read(t.Context(), project)
	if err != nil {
		t.Fatalf("Read(%d): %v", project, err)
	}
	return s
}

// filePackages returns the packages stored for file id, as
// "ecosystem name@version" with a "~" suffix when guessed, by id.
func filePackages(t *testing.T, db *platformsqlite.DB, fileID int64) []string {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(),
		"SELECT ecosystem, name, version, guessed FROM stack_packages WHERE file_id = ? ORDER BY id", fileID)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for rows.Next() {
		var eco, name, version string
		var guessed bool
		if err := rows.Scan(&eco, &name, &version, &guessed); err != nil {
			t.Fatal(err)
		}
		s := eco + " " + name + "@" + version
		if guessed {
			s += "~"
		}
		out = append(out, s)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return out
}

// countRows returns count(*) of query.
func countRows(t *testing.T, db *platformsqlite.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func npm(name, version string) stacks.Package {
	return stacks.Package{Ecosystem: stacks.Npm, Name: name, Version: version}
}

func TestReplaceFileKeepsOneFilePerName(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	other := addProject(t, db, "beta")

	replace(t, db, st, p, stacks.PackageLock, []stacks.Package{npm("ms", "2.1.3"), npm("react", "18.2.0")}, testNow)
	replace(t, db, st, other, stacks.PackageLock, []stacks.Package{npm("ms", "2.1.3")}, testNow)
	replace(t, db, st, p, stacks.GoMod, []stacks.Package{{Ecosystem: stacks.Go, Name: "example.org/m", Version: "1.0.0"}},
		testNow)
	later := testNow.Add(time.Hour)
	replace(t, db, st, p, stacks.PackageLock, []stacks.Package{npm("is-odd", "3.0.1")}, later)

	s := read(t, st, p)
	if len(s.Files) != 2 {
		t.Fatalf("files = %+v, want 2", s.Files)
	}
	lock := s.Files[1]
	if lock.Name != stacks.PackageLock || lock.Ecosystem != stacks.Npm || lock.PackageCount != 1 ||
		!lock.UploadedAt.Equal(later) {
		t.Errorf("package-lock.json = %+v, want 1 npm package uploaded at %v", lock, later)
	}
	if got := filePackages(t, db, lock.ID); !slices.Equal(got, []string{"npm is-odd@3.0.1"}) {
		t.Errorf("packages = %q, want only the new upload's", got)
	}
	if n := countRows(t, db,
		"SELECT count(*) FROM stack_files WHERE project_id = ? AND name = 'package-lock.json'", p); n != 1 {
		t.Errorf("package-lock.json rows = %d, want 1", n)
	}
	if n := countRows(t, db, "SELECT count(*) FROM stack_packages WHERE project_id = ?", p); n != 2 {
		t.Errorf("project packages = %d, want 2 (go.mod's and the new lockfile's)", n)
	}
	if o := read(t, st, other); o.PackageCount != 1 || len(o.Files) != 1 {
		t.Errorf("other project = %+v, want its file untouched", o)
	}
}

func TestReplaceFileDerivesCountAndGuessed(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")

	guessed := stacks.Package{Ecosystem: stacks.Npm, Name: "react", Version: "", Guessed: true}
	replace(t, db, st, p, stacks.PackageJSON, []stacks.Package{npm("ms", "2.1.3"), guessed}, testNow)
	replace(t, db, st, p, stacks.PackageLock, []stacks.Package{npm("ms", "2.1.3")}, testNow)
	replace(t, db, st, p, stacks.Requirements, nil, testNow)

	s := read(t, st, p)
	want := []struct {
		name    stacks.FileName
		count   int
		guessed bool
	}{
		{stacks.PackageLock, 1, false}, // '-' sorts before '.'
		{stacks.PackageJSON, 2, true},
		{stacks.Requirements, 0, false},
	}
	if len(s.Files) != len(want) {
		t.Fatalf("files = %+v, want %d", s.Files, len(want))
	}
	for i, w := range want {
		f := s.Files[i]
		if f.Name != w.name || f.PackageCount != w.count || f.Guessed != w.guessed {
			t.Errorf("file %d = %+v, want %s with %d packages, guessed %v", i, f, w.name, w.count, w.guessed)
		}
	}
	if got := filePackages(t, db, s.Files[1].ID); !slices.Equal(got, []string{"npm ms@2.1.3", "npm react@~"}) {
		t.Errorf("package.json packages = %q", got)
	}
	if s.Files[2].Ecosystem != stacks.PyPI {
		t.Errorf("requirements.txt ecosystem = %q, want PyPI", s.Files[2].Ecosystem)
	}
}

// TestReplaceFileFailureKeepsOldFile is Review Focus 4: a replace that
// fails part-way, on a row that breaks a CHECK after the delete and the
// first inserts, rolls back and leaves the previous file and its packages.
func TestReplaceFileFailureKeepsOldFile(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	old := []stacks.Package{npm("ms", "2.1.3"), npm("react", "18.2.0")}
	replace(t, db, st, p, stacks.PackageLock, old, testNow)
	before := read(t, st, p)

	bad := make([]stacks.Package, 0, 251)
	for i := range 250 {
		bad = append(bad, npm(fmt.Sprintf("pkg-%d", i), "1.0.0"))
	}
	bad = append(bad, npm(strings.Repeat("x", stacks.MaxNameBytes+1), "1.0.0"))
	err := write(t, db, func(ctx context.Context) error {
		return st.ReplaceFile(ctx, p, stacks.PackageLock, bad, testNow.Add(time.Hour))
	})
	if err == nil {
		t.Fatal("ReplaceFile with a 513-byte name succeeded, want an error")
	}
	if strings.Contains(err.Error(), "xxxxxxxx") || strings.Contains(err.Error(), "pkg-") {
		t.Errorf("error %q quotes a package name", err)
	}

	after := read(t, st, p)
	if len(after.Files) != 1 || after.Files[0] != before.Files[0] {
		t.Errorf("files after the failed replace = %+v, want %+v", after.Files, before.Files)
	}
	if got := filePackages(t, db, before.Files[0].ID); !slices.Equal(got, []string{"npm ms@2.1.3", "npm react@18.2.0"}) {
		t.Errorf("packages after the failed replace = %q, want the old ones", got)
	}
	if n := countRows(t, db, "SELECT count(*) FROM stack_packages"); n != 2 {
		t.Errorf("stack_packages rows = %d, want 2", n)
	}
}

// recordingQuerier records the INSERT INTO stack_packages statements it
// runs and how many rows each inserts.
type recordingQuerier struct {
	platformsqlite.Querier
	rows []int
}

func (r *recordingQuerier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.HasPrefix(query, "INSERT INTO stack_packages") {
		r.rows = append(r.rows, strings.Count(query, "("+strings.Repeat("?, ", packageColumns-1)+"?)"))
		if len(args) != r.rows[len(r.rows)-1]*packageColumns {
			return nil, fmt.Errorf("statement binds %d args for %d rows", len(args), r.rows[len(r.rows)-1])
		}
	}
	return r.Querier.ExecContext(ctx, query, args...)
}

func TestReplaceFileInsertsInStatementsOfAtMost100Rows(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")

	for _, n := range []int{1, 99, 100, 101, stacks.MaxFilePackages} {
		pkgs := make([]stacks.Package, n)
		for i := range pkgs {
			pkgs[i] = npm(fmt.Sprintf("pkg-%05d", i), "1.0.0")
		}
		rec := &recordingQuerier{}
		mustWrite(t, db, func(ctx context.Context) error {
			q, err := db.WriteTx(ctx)
			if err != nil {
				return err
			}
			rec.Querier = q
			return replaceFile(ctx, rec, p, stacks.PackageLock, pkgs, testNow)
		})
		total := 0
		for _, r := range rec.rows {
			if r < 1 || r > 100 {
				t.Errorf("n=%d: a statement inserts %d rows, want 1 to 100", n, r)
			}
			total += r
		}
		if wantStmts := (n + 99) / 100; len(rec.rows) != wantStmts || total != n {
			t.Errorf("n=%d: %d statements inserting %d rows, want %d statements inserting %d",
				n, len(rec.rows), total, wantStmts, n)
		}
		if got := countRows(t, db, "SELECT count(*) FROM stack_packages WHERE project_id = ?", p); got != n {
			t.Errorf("n=%d: stored %d rows", n, got)
		}
	}

	// The public method stores 20,000 packages too.
	pkgs := make([]stacks.Package, stacks.MaxFilePackages)
	for i := range pkgs {
		pkgs[i] = npm(fmt.Sprintf("other-%05d", i), "2.0.0")
	}
	replace(t, db, st, p, stacks.PackageLock, pkgs, testNow)
	if s := read(t, st, p); s.PackageCount != stacks.MaxFilePackages {
		t.Errorf("PackageCount = %d, want %d", s.PackageCount, stacks.MaxFilePackages)
	}
	if got := countRows(t, db, "SELECT count(*) FROM stack_packages WHERE project_id = ?", p); got != stacks.MaxFilePackages {
		t.Errorf("stored %d rows, want %d", got, stacks.MaxFilePackages)
	}
}

func TestReadSumsAndOrders(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")

	empty := read(t, st, p)
	if empty.PackageCount != 0 || empty.Files == nil || empty.Packages == nil ||
		len(empty.Files) != 0 || len(empty.Packages) != 0 {
		t.Errorf("empty stack = %#v, want zero count and empty non-nil lists", empty)
	}

	replace(t, db, st, p, stacks.YarnLock, []stacks.Package{npm("a", "1.0.0"), npm("b", "1.0.0")}, testNow)
	replace(t, db, st, p, stacks.ComposerLock,
		[]stacks.Package{{Ecosystem: stacks.Packagist, Name: "v/p", Version: "1.0.0"}}, testNow)
	replace(t, db, st, p, stacks.GoMod, []stacks.Package{
		{Ecosystem: stacks.Go, Name: "example.org/a", Version: "1.0.0"},
		{Ecosystem: stacks.Go, Name: "example.org/b", Version: "1.0.0"},
		{Ecosystem: stacks.Go, Name: "example.org/c", Version: "1.0.0"},
	}, testNow)
	for _, h := range []stacks.Package{
		npm("zeta", "1.0.0"),
		{Ecosystem: stacks.Other, Name: "nginx", Version: "1.25"},
		npm("alpha", "2.0.0"),
		npm("alpha", "10.0.0"),
		{Ecosystem: stacks.PyPI, Name: "django", Version: "5.0"},
	} {
		addHand(t, db, st, p, h)
	}

	s := read(t, st, p)
	var names []stacks.FileName
	for _, f := range s.Files {
		names = append(names, f.Name)
	}
	if want := []stacks.FileName{stacks.ComposerLock, stacks.GoMod, stacks.YarnLock}; !slices.Equal(names, want) {
		t.Errorf("files = %q, want %q", names, want)
	}
	var hand []string
	for _, h := range s.Packages {
		hand = append(hand, string(h.Ecosystem)+" "+h.Name+"@"+h.Version)
		if !h.CreatedAt.Equal(testNow) || h.ID == 0 {
			t.Errorf("hand entry %+v, want an id and CreatedAt %v", h, testNow)
		}
	}
	want := []string{"Other nginx@1.25", "PyPI django@5.0", "npm alpha@10.0.0", "npm alpha@2.0.0", "npm zeta@1.0.0"}
	if !slices.Equal(hand, want) {
		t.Errorf("hand entries = %q, want %q", hand, want)
	}
	if s.PackageCount != 2+1+3+5 {
		t.Errorf("PackageCount = %d, want 11", s.PackageCount)
	}
	if n, err := st.CountHandEntries(t.Context(), p); err != nil || n != 5 {
		t.Errorf("CountHandEntries = %d, %v, want 5", n, err)
	}
}

func TestReadInsideWriteSeesUncommittedRows(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	mustWrite(t, db, func(ctx context.Context) error {
		if err := st.ReplaceFile(ctx, p, stacks.PackageLock, []stacks.Package{npm("ms", "2.1.3")}, testNow); err != nil {
			return err
		}
		if err := st.AddHandEntry(ctx, p, npm("react", "18.2.0"), testNow); err != nil {
			return err
		}
		s, err := st.Read(ctx, p)
		if err != nil {
			return err
		}
		if s.PackageCount != 2 || len(s.Files) != 1 || len(s.Packages) != 1 {
			t.Errorf("Read inside the Write = %+v, want the uncommitted file and entry", s)
		}
		n, err := st.CountHandEntries(ctx, p)
		if err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("CountHandEntries inside the Write = %d, want 1", n)
		}
		return nil
	})
}

func TestRemoveFile(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	other := addProject(t, db, "beta")
	replace(t, db, st, p, stacks.PackageLock, []stacks.Package{npm("ms", "2.1.3"), npm("react", "18.2.0")}, testNow)
	addHand(t, db, st, p, npm("ms", "2.1.3"))
	fileID := read(t, st, p).Files[0].ID

	remove := func(project, id int64) bool {
		t.Helper()
		var ok bool
		mustWrite(t, db, func(ctx context.Context) error {
			var err error
			ok, err = st.RemoveFile(ctx, project, id)
			return err
		})
		return ok
	}
	if remove(other, fileID) {
		t.Error("RemoveFile of another project's file = true, want false")
	}
	if len(read(t, st, p).Files) != 1 {
		t.Fatal("RemoveFile of another project's file removed it")
	}
	if !remove(p, fileID) {
		t.Error("RemoveFile = false, want true")
	}
	if remove(p, fileID) {
		t.Error("second RemoveFile = true, want false")
	}
	if got := filePackages(t, db, fileID); len(got) != 0 {
		t.Errorf("packages after RemoveFile = %q, want none", got)
	}
	if s := read(t, st, p); s.PackageCount != 1 || len(s.Files) != 0 || len(s.Packages) != 1 {
		t.Errorf("stack after RemoveFile = %+v, want only the hand entry", s)
	}
}

func TestHandEntries(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	other := addProject(t, db, "beta")
	replace(t, db, st, p, stacks.PackageLock, []stacks.Package{npm("ms", "2.1.3")}, testNow)

	addHand(t, db, st, p, npm("ms", "2.1.3")) // same as a file package: allowed
	addHand(t, db, st, p, npm("ms", "2.1.4"))
	addHand(t, db, st, p, stacks.Package{Ecosystem: stacks.PyPI, Name: "ms", Version: "2.1.3"})
	addHand(t, db, st, other, npm("ms", "2.1.3"))

	err := write(t, db, func(ctx context.Context) error {
		return st.AddHandEntry(ctx, p, npm("ms", "2.1.3"), testNow)
	})
	if !errors.Is(err, stacks.ErrDuplicate) {
		t.Fatalf("duplicate AddHandEntry = %v, want ErrDuplicate", err)
	}
	if strings.Contains(err.Error(), "2.1.3") {
		t.Errorf("error %q quotes the version", err)
	}
	if n, err := st.CountHandEntries(t.Context(), p); err != nil || n != 3 {
		t.Errorf("CountHandEntries = %d, %v, want 3", n, err)
	}

	entry := read(t, st, p).Packages[0]
	fileRow := read(t, st, p).Files[0]
	var filePkgID int64
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT id FROM stack_packages WHERE file_id = ?", fileRow.ID).Scan(&filePkgID); err != nil {
		t.Fatal(err)
	}
	removeEntry := func(project, id int64) bool {
		t.Helper()
		var ok bool
		mustWrite(t, db, func(ctx context.Context) error {
			var err error
			ok, err = st.RemoveHandEntry(ctx, project, id)
			return err
		})
		return ok
	}
	if removeEntry(other, entry.ID) {
		t.Error("RemoveHandEntry of another project's entry = true, want false")
	}
	if removeEntry(p, filePkgID) {
		t.Error("RemoveHandEntry of a file's package = true, want false")
	}
	if got := filePackages(t, db, fileRow.ID); len(got) != 1 {
		t.Errorf("file packages = %q, want the file's package kept", got)
	}
	if !removeEntry(p, entry.ID) {
		t.Error("RemoveHandEntry = false, want true")
	}
	if removeEntry(p, entry.ID) {
		t.Error("second RemoveHandEntry = true, want false")
	}
	if n, err := st.CountHandEntries(t.Context(), p); err != nil || n != 2 {
		t.Errorf("CountHandEntries after removal = %d, %v, want 2", n, err)
	}
	if n, err := st.CountHandEntries(t.Context(), other); err != nil || n != 1 {
		t.Errorf("other project's CountHandEntries = %d, %v, want 1", n, err)
	}
}

func TestStackWritesKeepProjectUpdatedAt(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	later := testNow.Add(24 * time.Hour)

	replace(t, db, st, p, stacks.PackageLock, []stacks.Package{npm("ms", "2.1.3")}, later)
	addHand(t, db, st, p, npm("react", "18.2.0"))
	s := read(t, st, p)
	mustWrite(t, db, func(ctx context.Context) error {
		if _, err := st.RemoveFile(ctx, p, s.Files[0].ID); err != nil {
			return err
		}
		_, err := st.RemoveHandEntry(ctx, p, s.Packages[0].ID)
		return err
	})

	var updated int64
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT updated_at FROM projects WHERE id = ?", p).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if updated != projectUpdatedAt.UnixMilli() {
		t.Errorf("projects.updated_at = %d, want %d unchanged", updated, projectUpdatedAt.UnixMilli())
	}
}

func TestWritesNeedAWrite(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	ctx := t.Context()
	errs := map[string]error{
		"ReplaceFile":  st.ReplaceFile(ctx, p, stacks.PackageLock, nil, testNow),
		"AddHandEntry": st.AddHandEntry(ctx, p, npm("ms", "2.1.3"), testNow),
	}
	_, errs["RemoveFile"] = st.RemoveFile(ctx, p, 1)
	_, errs["RemoveHandEntry"] = st.RemoveHandEntry(ctx, p, 1)
	for name, err := range errs {
		if !errors.Is(err, store.ErrNoWriteTx) {
			t.Errorf("%s outside a Write = %v, want ErrNoWriteTx", name, err)
		}
	}
}

func TestWritesRefuseBadArguments(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	for name, fn := range map[string]func(ctx context.Context) error{
		"zero upload time": func(ctx context.Context) error {
			return st.ReplaceFile(ctx, p, stacks.PackageLock, nil, time.Time{})
		},
		"unknown file name": func(ctx context.Context) error {
			return st.ReplaceFile(ctx, p, stacks.FileName("go.sum"), nil, testNow)
		},
		"zero creation time": func(ctx context.Context) error {
			return st.AddHandEntry(ctx, p, npm("ms", "2.1.3"), time.Time{})
		},
		"Unassigned file": func(ctx context.Context) error {
			return st.ReplaceFile(ctx, 1, stacks.PackageLock, nil, testNow)
		},
		"Unassigned hand entry": func(ctx context.Context) error {
			return st.AddHandEntry(ctx, 1, npm("ms", "2.1.3"), testNow)
		},
	} {
		if err := write(t, db, fn); err == nil {
			t.Errorf("%s: succeeded, want an error", name)
		}
	}
	if s := read(t, st, p); s.PackageCount != 0 || len(s.Files) != 0 {
		t.Errorf("stack = %+v, want nothing written", s)
	}
}

// TestSchemaBackstops checks the CHECKs of migration 0010 (ADR 0016
// decision 2) with raw statements.
func TestSchemaBackstops(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	ctx := t.Context()
	p := addProject(t, db, "alpha")
	other := addProject(t, db, "beta")
	at := testNow.UnixMilli()
	if err := exec(ctx, db, "INSERT INTO stack_files (id, project_id, name, ecosystem, package_count, guessed, uploaded_at) "+
		"VALUES (100, ?, 'package-lock.json', 'npm', 0, 0, ?)", p, at); err != nil {
		t.Fatalf("valid file row: %v", err)
	}

	file := func(name, eco string, count, guessed int64, project int64) error {
		return exec(ctx, db, "INSERT INTO stack_files (project_id, name, ecosystem, package_count, guessed, uploaded_at) "+
			"VALUES (?, ?, ?, ?, ?, ?)", project, name, eco, count, guessed, at)
	}
	pkg := func(fileID any, eco, name, version string, guessed int64, project int64) error {
		return exec(ctx, db, "INSERT INTO stack_packages (project_id, file_id, ecosystem, name, version, guessed, created_at) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?)", project, fileID, eco, name, version, guessed, at)
	}
	long512 := strings.Repeat("a", 510) + "é" // 512 bytes
	long513 := strings.Repeat("a", 511) + "é" // 513 bytes, 512 characters

	for _, n := range stacks.FileNames {
		if n == stacks.PackageLock {
			continue
		}
		if err := file(string(n), string(n.Ecosystem()), 0, 0, p); err != nil {
			t.Errorf("file %s: %v", n, err)
		}
	}

	// Every statement below runs while the literal is built, in order.
	for _, tc := range []struct {
		name string
		err  error
		ok   bool
	}{
		{"file name not accepted", file("go.sum", "Go", 0, 0, other), false},
		{"file ecosystem Other", file("go.mod", "Other", 0, 0, other), false},
		{"negative package_count", file("go.mod", "Go", -1, 0, other), false},
		{"file guessed 2", file("go.mod", "Go", 0, 2, other), false},
		{"file of Unassigned", file("go.mod", "Go", 0, 0, 1), false},
		{"second file of the same name", file("package-lock.json", "npm", 0, 0, p), false},
		{"512-byte name", pkg(100, "npm", long512, "1.0.0", 0, p), true},
		{"513-byte name", pkg(100, "npm", long513, "1.0.0", 0, p), false},
		{"empty name", pkg(100, "npm", "", "1.0.0", 0, p), false},
		{"NUL in name", pkg(100, "npm", "a\x00b", "1.0.0", 0, p), false},
		{"128-byte version", pkg(100, "npm", "v128", strings.Repeat("1", 128), 0, p), true},
		{"129-byte version", pkg(100, "npm", "v129", strings.Repeat("1", 129), 0, p), false},
		{"NUL in version", pkg(100, "npm", "nulv", "1\x00", 0, p), false},
		{"unknown ecosystem", pkg(100, "maven", "m", "1.0.0", 0, p), false},
		{"Other in a file", pkg(100, "Other", "o", "1.0.0", 0, p), false},
		{"Other by hand", pkg(nil, "Other", "o", "1.0.0", 0, p), true},
		{"guessed hand entry", pkg(nil, "npm", "g", "1.0.0", 1, p), false},
		{"guessed 2", pkg(100, "npm", "g2", "1.0.0", 2, p), false},
		{"empty version, not guessed", pkg(100, "npm", "e", "", 0, p), false},
		{"empty version, guessed", pkg(100, "npm", "e", "", 1, p), true},
		{"empty hand version", pkg(nil, "npm", "eh", "", 0, p), false},
		{"package of Unassigned", pkg(nil, "npm", "u", "1.0.0", 0, 1), false},
		{"duplicate hand entry", errors.Join(pkg(nil, "npm", "d", "1.0.0", 0, p), pkg(nil, "npm", "d", "1.0.0", 0, p)), false},
		{"duplicate file package", errors.Join(pkg(100, "npm", "f", "1.0.0", 0, p), pkg(100, "npm", "f", "1.0.0", 0, p)), true},
	} {
		if tc.ok && tc.err != nil {
			t.Errorf("%s: %v, want success", tc.name, tc.err)
		}
		if !tc.ok && tc.err == nil {
			t.Errorf("%s: succeeded, want a CHECK or UNIQUE failure", tc.name)
		}
	}
}

// queryPlan returns the detail column of EXPLAIN QUERY PLAN for query.
func queryPlan(t *testing.T, db *platformsqlite.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "\n")
}

func TestQueriesUseTheIndexes(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	for _, tc := range []struct {
		name, query string
		args        []any
		want        string
	}{
		{"cascade delete by file", "DELETE FROM stack_packages WHERE file_id = ?", []any{1},
			"SEARCH stack_packages USING COVERING INDEX stack_packages_file (file_id=?)"},
		{"hand-entry read", readHandEntriesQuery, []any{2},
			"SEARCH stack_packages USING INDEX stack_packages_hand (project_id=?)"},
		{"hand-entry count", countHandEntriesQuery, []any{2},
			"SEARCH stack_packages USING INDEX stack_packages_hand (project_id=?)"},
		{"file read", readFilesQuery, []any{2},
			"SEARCH stack_files USING INDEX sqlite_autoindex_stack_files_1 (project_id=?)"},
	} {
		plan := queryPlan(t, db, tc.query, tc.args...)
		if plan != tc.want {
			t.Errorf("%s: plan = %q, want %q", tc.name, plan, tc.want)
		}
	}
}

// scanAll collects every row ScanPackages yields, as "project ecosystem
// name@version source", with "~" after the version when guessed.
func scanAll(ctx context.Context, t *testing.T, st *Store) []string {
	t.Helper()
	var out []string
	err := st.ScanPackages(ctx, func(p stacks.ScanPackage) error {
		g := ""
		if p.Guessed {
			g = "~"
		}
		out = append(out, fmt.Sprintf("%d %s %s@%s%s %s", p.ProjectID, p.Ecosystem, p.Name, p.Version, g, p.Source))
		return nil
	})
	if err != nil {
		t.Fatalf("ScanPackages: %v", err)
	}
	return out
}

// TestScanPackages checks ADR 0020 decision 1: every package of every
// project, file and hand rows alike, with its source, ordered by project
// id, ecosystem, name, version and source.
func TestScanPackages(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	if got := scanAll(t.Context(), t, st); len(got) != 0 {
		t.Errorf("ScanPackages with no stack = %q, want nothing", got)
	}

	a := addProject(t, db, "alpha")
	b := addProject(t, db, "beta")
	replace(t, db, st, b, stacks.PackageLock, []stacks.Package{npm("ms", "2.1.3"), npm("left-pad", "1.3.0")}, testNow)
	replace(t, db, st, b, stacks.PackageJSON, []stacks.Package{
		{Ecosystem: stacks.Npm, Name: "ms", Version: "2.1.3", Guessed: true},
		{Ecosystem: stacks.Npm, Name: "zod", Version: "", Guessed: true},
	}, testNow)
	addHand(t, db, st, b, npm("ms", "2.1.3"))
	replace(t, db, st, a, stacks.Requirements, []stacks.Package{{Ecosystem: stacks.PyPI, Name: "django", Version: "5.0"}}, testNow)
	addHand(t, db, st, a, stacks.Package{Ecosystem: stacks.Other, Name: "nginx", Version: "1.25"})
	addHand(t, db, st, a, npm("alpha", "10.0.0"))
	addHand(t, db, st, a, npm("alpha", "2.0.0"))

	got := scanAll(t.Context(), t, st)
	want := []string{
		fmt.Sprintf("%d Other nginx@1.25 by_hand", a),
		fmt.Sprintf("%d PyPI django@5.0 requirements.txt", a),
		fmt.Sprintf("%d npm alpha@10.0.0 by_hand", a),
		fmt.Sprintf("%d npm alpha@2.0.0 by_hand", a),
		fmt.Sprintf("%d npm left-pad@1.3.0 package-lock.json", b),
		fmt.Sprintf("%d npm ms@2.1.3 by_hand", b),
		fmt.Sprintf("%d npm ms@2.1.3 package-lock.json", b),
		fmt.Sprintf("%d npm ms@2.1.3~ package.json", b),
		fmt.Sprintf("%d npm zod@~ package.json", b),
	}
	if !slices.Equal(got, want) {
		t.Errorf("ScanPackages =\n%q\nwant\n%q", got, want)
	}
	if stacks.SourceByHand != "by_hand" {
		t.Errorf("SourceByHand = %q, want by_hand", stacks.SourceByHand)
	}
}

// TestScanPackagesStopsAtFnError checks the first error of fn stops the
// scan and is returned.
func TestScanPackagesStopsAtFnError(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	replace(t, db, st, p, stacks.PackageLock, []stacks.Package{npm("a", "1.0.0"), npm("b", "1.0.0"), npm("c", "1.0.0")}, testNow)

	stop := errors.New("stop here")
	calls := 0
	err := st.ScanPackages(t.Context(), func(stacks.ScanPackage) error {
		calls++
		if calls == 2 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Errorf("ScanPackages = %v, want the error of fn", err)
	}
	if calls != 2 {
		t.Errorf("fn called %d times, want 2", calls)
	}
}

// TestScanPackagesInsideWrite checks a Write's ctx reads its uncommitted
// rows, like Read.
func TestScanPackagesInsideWrite(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	mustWrite(t, db, func(ctx context.Context) error {
		if err := st.AddHandEntry(ctx, p, npm("react", "18.2.0"), testNow); err != nil {
			return err
		}
		if got := scanAll(ctx, t, st); len(got) != 1 {
			t.Errorf("ScanPackages inside the Write = %q, want the uncommitted entry", got)
		}
		return nil
	})
}
