package sqlite

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// cveMigration is the migration under test (ADR 0020 decision 15, ADR 0018
// decision 7).
const cveMigration = "0012_cve.sql"

// migrationsBefore returns the embedded migrations whose names sort before
// name, so a database can be brought to the version just before it.
func migrationsBefore(t *testing.T, name string) fs.FS {
	t.Helper()
	all := EmbeddedMigrations()
	entries, err := fs.ReadDir(all, ".")
	if err != nil {
		t.Fatal(err)
	}
	out := fstest.MapFS{}
	for _, e := range entries {
		if e.Name() >= name {
			continue
		}
		data, err := fs.ReadFile(all, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = &fstest.MapFile{Data: data}
	}
	return out
}

// latestVersion returns the version of the last embedded migration, which
// a database opened with all of them reaches.
func latestVersion(t *testing.T) int {
	t.Helper()
	entries, err := fs.ReadDir(EmbeddedMigrations(), ".")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			n++
		}
	}
	return n
}

// openEmbedded opens dir with every embedded migration.
func openEmbedded(t *testing.T, dir string) *DB {
	t.Helper()
	db, err := Open(t.Context(), Options{Dir: dir, Migrations: EmbeddedMigrations(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return db
}

// execOne runs one statement in its own Write.
func execOne(ctx context.Context, db *DB, query string, args ...any) error {
	return db.Write(ctx, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
}

// mustExec is execOne that fails the test on error.
func mustExec(t *testing.T, db *DB, query string, args ...any) {
	t.Helper()
	if err := execOne(t.Context(), db, query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// countRows returns the result of a count query on the reader pool.
func countRows(t *testing.T, db *DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// foreignKeyProblems returns the rows of PRAGMA foreign_key_check.
func foreignKeyProblems(t *testing.T, db *DB) int {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		n++
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return n
}

// cveTables are the tables migration 0012 adds.
var cveTables = []string{"cve_scans", "cve_findings", "finding_cves", "zero_wire_briefings", "zero_wire_cves"}

func TestCVEMigrationOnAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	db := openEmbedded(t, t.TempDir())
	if got, want := userVersion(t, db), latestVersion(t); got != want {
		t.Errorf("user_version = %d, want %d", got, want)
	}
	for _, name := range cveTables {
		if !hasTable(t, db, name) {
			t.Errorf("table %s missing", name)
		}
	}
	if n := foreignKeyProblems(t, db); n != 0 {
		t.Errorf("foreign_key_check has %d rows, want 0", n)
	}
}

func TestCVEMigrationOnAVersion11Database(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old, err := Open(t.Context(), Options{Dir: dir, Migrations: migrationsBefore(t, cveMigration),
		Clock: fixedClock{testNow}, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("Open at version 11: %v", err)
	}
	if got := userVersion(t, old); got != 11 {
		t.Fatalf("user_version = %d, want 11", got)
	}
	// A stack to carry across the migration.
	mustExec(t, old, "INSERT INTO projects (id, name, builtin, created_at, updated_at) VALUES (2, 'alpha', 0, 1, 1)")
	mustExec(t, old, "INSERT INTO stack_packages (project_id, file_id, ecosystem, name, version, guessed, created_at) "+
		"VALUES (2, NULL, 'Other', 'tool', '1.0', 0, 1)")
	mustClose(t, old)

	db, err := Open(t.Context(), Options{Dir: dir, Migrations: EmbeddedMigrations(),
		Clock: fixedClock{testNow}, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("Open with 0012: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	if got, want := userVersion(t, db), latestVersion(t); got != want {
		t.Errorf("user_version = %d, want %d", got, want)
	}
	for _, name := range cveTables {
		if !hasTable(t, db, name) {
			t.Errorf("table %s missing", name)
		}
	}
	if n := countRows(t, db, "SELECT count(*) FROM stack_packages"); n != 1 {
		t.Errorf("stack_packages has %d rows after the migration, want 1", n)
	}
	if n := foreignKeyProblems(t, db); n != 0 {
		t.Errorf("foreign_key_check has %d rows, want 0", n)
	}
}

// cveFixture is a database with project 2, scan 1 (ok) and finding 1 of
// project 2 with one finding_cves row, and briefing "brief-one" with one
// CVE.
func cveFixture(t *testing.T) *DB {
	t.Helper()
	db := openEmbedded(t, t.TempDir())
	mustExec(t, db, "INSERT INTO projects (id, name, builtin, created_at, updated_at) VALUES (2, 'alpha', 0, 1, 1)")
	mustExec(t, db, "INSERT INTO projects (id, name, builtin, created_at, updated_at) VALUES (3, 'beta', 0, 1, 1)")
	mustExec(t, db, `INSERT INTO cve_scans (id, job_id, started_at, finished_at, outcome, projects, packages, advisories,
		new_count, resolved_count) VALUES (1, 10, 1, 2, 'ok', 1, 1, 1, 0, 0)`)
	mustExec(t, db, insertFinding, findingArgs(map[string]any{})...)
	mustExec(t, db, "INSERT INTO finding_cves (finding_id, cve_id) VALUES (1, 'CVE-2026-1234')")
	mustExec(t, db, "INSERT INTO zero_wire_briefings (slug, title, reviewed_at, fetched_at) VALUES ('brief-one', 'A title', 1, 2)")
	mustExec(t, db, "INSERT INTO zero_wire_cves (cve_id, slug) VALUES ('CVE-2026-1234', 'brief-one')")
	return db
}

// insertFinding inserts one cve_findings row; findingArgs gives its
// arguments in column order.
const insertFinding = `INSERT INTO cve_findings (id, project_id, ecosystem, package, advisory_id, aliases, summary,
	severity, installed, guessed, source, fixed, state, first_seen_at, new_scan_id, last_seen_scan_id, resolved_at,
	ignored_at, ignored_by, ignore_reason, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// findingColumns are the columns of insertFinding, in order.
var findingColumns = []string{"id", "project_id", "ecosystem", "package", "advisory_id", "aliases", "summary",
	"severity", "installed", "guessed", "source", "fixed", "state", "first_seen_at", "new_scan_id",
	"last_seen_scan_id", "resolved_at", "ignored_at", "ignored_by", "ignore_reason", "updated_at"}

// findingArgs returns the arguments of a valid open finding with id 1 of
// project 2, with the columns in set replaced.
func findingArgs(set map[string]any) []any {
	row := map[string]any{
		"id": 1, "project_id": 2, "ecosystem": "npm", "package": "left-pad", "advisory_id": "GHSA-aaaa-bbbb-cccc",
		"aliases": `["CVE-2026-1234"]`, "summary": "A summary", "severity": "high", "installed": "1.0.0",
		"guessed": 0, "source": "package-lock.json", "fixed": "1.0.1", "state": "open", "first_seen_at": 1,
		"new_scan_id": 1, "last_seen_scan_id": 1, "resolved_at": nil, "ignored_at": nil, "ignored_by": nil,
		"ignore_reason": nil, "updated_at": 1,
	}
	for k, v := range set {
		if _, ok := row[k]; !ok {
			panic("findingArgs: unknown column " + k)
		}
		row[k] = v
	}
	args := make([]any, len(findingColumns))
	for i, c := range findingColumns {
		args[i] = row[c]
	}
	return args
}

// TestCVEMigrationChecks checks the CHECKs of migration 0012 with raw
// statements; each finding gets its own id, so only its CHECK decides.
func TestCVEMigrationChecks(t *testing.T) {
	t.Parallel()
	db := cveFixture(t)
	ctx := t.Context()
	nextID := 100
	finding := func(set map[string]any) error {
		nextID++
		set["id"] = nextID
		if _, ok := set["advisory_id"]; !ok {
			set["advisory_id"] = "GHSA-row-" + strconv.Itoa(nextID)
		}
		return execOne(ctx, db, insertFinding, findingArgs(set)...)
	}
	scan := func(job int, outcome string, n any) error {
		return execOne(ctx, db, `INSERT INTO cve_scans (job_id, started_at, finished_at, outcome, projects, packages,
			advisories, new_count, resolved_count) VALUES (?, 1, 2, ?, ?, ?, ?, ?, ?)`, job, outcome, n, n, n, n, n)
	}
	findingCVE := func(id string) error {
		return execOne(ctx, db, "INSERT INTO finding_cves (finding_id, cve_id) VALUES (1, ?)", id)
	}
	briefing := func(slug, title string) error {
		return execOne(ctx, db, "INSERT INTO zero_wire_briefings (slug, title, reviewed_at, fetched_at) VALUES (?, ?, 1, 2)",
			slug, title)
	}
	zwCVE := func(id, slug string) error {
		return execOne(ctx, db, "INSERT INTO zero_wire_cves (cve_id, slug) VALUES (?, ?)", id, slug)
	}
	long := func(n int) string { return strings.Repeat("x", n) }
	ignored := map[string]any{"state": "ignored", "ignored_at": 5, "ignored_by": "member@example.com",
		"ignore_reason": "not used"}
	with := func(base map[string]any, k string, v any) map[string]any {
		out := map[string]any{k: v}
		for bk, bv := range base {
			if bk != k {
				out[bk] = bv
			}
		}
		return out
	}

	for _, tc := range []struct {
		name string
		err  error
		want string // "" for success, else a substring of the error
	}{
		{"ok scan", scan(20, "ok", 3), ""},
		{"failed scan with NULL counts", scan(21, "failed", nil), ""},
		{"failed scan with counts", scan(22, "failed", 3), "CHECK constraint failed"},
		{"ok scan with NULL counts", scan(23, "ok", nil), "CHECK constraint failed"},
		{"unknown outcome", scan(24, "running", nil), "CHECK constraint failed"},
		{"negative count", scan(25, "ok", -1), "CHECK constraint failed"},
		{"second row of a job", scan(20, "failed", nil), "UNIQUE constraint failed"},

		{"valid finding", finding(map[string]any{}), ""},
		{"severity critical", finding(map[string]any{"severity": "critical"}), ""},
		{"severity low", finding(map[string]any{"severity": "low"}), ""},
		{"bad severity", finding(map[string]any{"severity": "bad"}), "CHECK constraint failed"},
		{"bad state", finding(map[string]any{"state": "bad"}), "CHECK constraint failed"},
		{"ecosystem Other", finding(map[string]any{"ecosystem": "Other"}), "CHECK constraint failed"},
		{"unknown ecosystem", finding(map[string]any{"ecosystem": "maven"}), "CHECK constraint failed"},
		{"guessed 1", finding(map[string]any{"guessed": 1}), ""},
		{"guessed 2", finding(map[string]any{"guessed": 2}), "CHECK constraint failed"},
		{"NULL fixed", finding(map[string]any{"fixed": nil}), ""},
		{"128-byte fixed", finding(map[string]any{"fixed": long(128)}), ""},
		{"129-byte fixed", finding(map[string]any{"fixed": long(129)}), "CHECK constraint failed"},
		{"empty fixed", finding(map[string]any{"fixed": ""}), "CHECK constraint failed"},
		{"NUL in fixed", finding(map[string]any{"fixed": "1.0\x00.1"}), "CHECK constraint failed"},
		{"128-byte advisory id", finding(map[string]any{"advisory_id": long(128)}), ""},
		{"129-byte advisory id", finding(map[string]any{"advisory_id": long(129)}), "CHECK constraint failed"},
		{"empty advisory id", finding(map[string]any{"advisory_id": ""}), "CHECK constraint failed"},
		{"NUL in advisory id", finding(map[string]any{"advisory_id": "GHSA\x00x"}), "CHECK constraint failed"},
		{"400-byte summary", finding(map[string]any{"summary": strings.Repeat("é", 200)}), ""},
		{"401-byte summary", finding(map[string]any{"summary": strings.Repeat("é", 200) + "x"}), "CHECK constraint failed"},
		{"empty summary", finding(map[string]any{"summary": ""}), ""},
		{"128-byte installed", finding(map[string]any{"installed": long(128)}), ""},
		{"129-byte installed", finding(map[string]any{"installed": long(129)}), "CHECK constraint failed"},
		{"64-byte source", finding(map[string]any{"source": long(64)}), ""},
		{"65-byte source", finding(map[string]any{"source": long(65)}), "CHECK constraint failed"},
		{"empty source", finding(map[string]any{"source": ""}), "CHECK constraint failed"},
		{"512-byte package", finding(map[string]any{"package": long(512)}), ""},
		{"513-byte package", finding(map[string]any{"package": long(513)}), "CHECK constraint failed"},
		{"empty package", finding(map[string]any{"package": ""}), "CHECK constraint failed"},
		{"aliases empty array", finding(map[string]any{"aliases": "[]"}), ""},
		{"aliases object", finding(map[string]any{"aliases": "{}"}), "CHECK constraint failed"},
		{"aliases not JSON", finding(map[string]any{"aliases": "nope"}), "CHECK constraint failed"},
		{"unknown project", finding(map[string]any{"project_id": 99}), "FOREIGN KEY constraint failed"},
		{"unknown new scan", finding(map[string]any{"new_scan_id": 99}), "FOREIGN KEY constraint failed"},
		{"unknown last-seen scan", finding(map[string]any{"last_seen_scan_id": 99}), "FOREIGN KEY constraint failed"},
		{"NULL new scan", finding(map[string]any{"new_scan_id": nil}), "NOT NULL constraint failed"},
		{"duplicate project, ecosystem, package and advisory",
			finding(map[string]any{"advisory_id": "GHSA-aaaa-bbbb-cccc"}), "UNIQUE constraint failed"},
		{"same advisory in another project",
			finding(map[string]any{"advisory_id": "GHSA-aaaa-bbbb-cccc", "project_id": 3}), ""},

		// The state columns of ADR 0020 decision 12.
		{"open with resolved_at", finding(map[string]any{"resolved_at": 5}), "CHECK constraint failed"},
		{"resolved", finding(map[string]any{"state": "resolved", "resolved_at": 5}), ""},
		{"resolved without resolved_at", finding(map[string]any{"state": "resolved"}), "CHECK constraint failed"},
		{"ignored", finding(with(ignored, "state", "ignored")), ""},
		{"ignored keeps resolved_at", finding(with(ignored, "resolved_at", 5)), ""},
		{"ignored without ignored_at", finding(with(ignored, "ignored_at", nil)), "CHECK constraint failed"},
		{"ignored without ignored_by", finding(with(ignored, "ignored_by", nil)), "CHECK constraint failed"},
		{"ignored without a reason", finding(with(ignored, "ignore_reason", nil)), "CHECK constraint failed"},
		{"open with an ignore column", finding(map[string]any{"ignored_by": "member@example.com"}), "CHECK constraint failed"},
		{"500-byte reason", finding(with(ignored, "ignore_reason", long(500))), ""},
		{"501-byte reason", finding(with(ignored, "ignore_reason", long(501))), "CHECK constraint failed"},
		{"empty reason", finding(with(ignored, "ignore_reason", "")), "CHECK constraint failed"},
		{"NUL in reason", finding(with(ignored, "ignore_reason", "a\x00b")), "CHECK constraint failed"},
		{"254-byte ignored_by", finding(with(ignored, "ignored_by", long(242)+"@example.com")), ""},
		{"255-byte ignored_by", finding(with(ignored, "ignored_by", long(243)+"@example.com")), "CHECK constraint failed"},
		{"empty ignored_by", finding(with(ignored, "ignored_by", "")), "CHECK constraint failed"},
		{"NUL in ignored_by", finding(with(ignored, "ignored_by", "a\x00@example.com")), "CHECK constraint failed"},

		{"finding CVE", findingCVE("CVE-2026-1234567"), ""},
		{"lower-case finding CVE", findingCVE("cve-2026-12345"), "CHECK constraint failed"},
		{"GHSA in finding_cves", findingCVE("GHSA-aaaa-bbbb-cccc"), "CHECK constraint failed"},
		{"three-digit CVE number", findingCVE("CVE-2026-123"), "CHECK constraint failed"},
		{"eight-digit CVE number", findingCVE("CVE-2026-12345678"), "CHECK constraint failed"},
		{"CVE with a suffix", findingCVE("CVE-2026-1234x"), "CHECK constraint failed"},
		{"NUL in a finding CVE", findingCVE("CVE-2026-1234\x00junk"), "CHECK constraint failed"},
		{"duplicate finding CVE", findingCVE("CVE-2026-1234"), "UNIQUE constraint failed"},
		{"CVE of an unknown finding", execOne(ctx, db,
			"INSERT INTO finding_cves (finding_id, cve_id) VALUES (999, 'CVE-2026-1111')"), "FOREIGN KEY constraint failed"},

		{"briefing", briefing("a1-b2", "t"), ""},
		{"128-character slug", briefing("a"+long(127), "t"), ""},
		{"129-character slug", briefing("b"+long(128), "t"), "CHECK constraint failed"},
		{"slug starting with a hyphen", briefing("-a", "t"), "CHECK constraint failed"},
		{"upper-case slug", briefing("Abc", "t"), "CHECK constraint failed"},
		{"slug with a slash", briefing("a/b", "t"), "CHECK constraint failed"},
		{"NUL in a slug", briefing("abc\x00/x", "t"), "CHECK constraint failed"},
		{"empty title", briefing("c", ""), "CHECK constraint failed"},
		{"400-byte title", briefing("d", strings.Repeat("é", 200)), ""},
		{"401-byte title", briefing("e", strings.Repeat("é", 200)+"x"), "CHECK constraint failed"},
		{"duplicate slug", briefing("brief-one", "t"), "UNIQUE constraint failed"},
		{"Zero Wire CVE", zwCVE("CVE-2026-9999", "brief-one"), ""},
		{"Zero Wire CVE of an unknown briefing", zwCVE("CVE-2026-9998", "nope"), "FOREIGN KEY constraint failed"},
		{"lower-case Zero Wire CVE", zwCVE("cve-2026-9997", "brief-one"), "CHECK constraint failed"},
		{"NUL in a Zero Wire CVE", zwCVE("CVE-2026-1234\x00junk", "brief-one"), "CHECK constraint failed"},
	} {
		switch {
		case tc.want == "" && tc.err != nil:
			t.Errorf("%s: %v, want success", tc.name, tc.err)
		case tc.want != "" && tc.err == nil:
			t.Errorf("%s: succeeded, want %s", tc.name, tc.want)
		case tc.want != "" && !strings.Contains(tc.err.Error(), tc.want):
			t.Errorf("%s: %v, want %s", tc.name, tc.err, tc.want)
		}
	}
}

func TestCVEMigrationTablesAreStrict(t *testing.T) {
	t.Parallel()
	db := cveFixture(t)
	for _, name := range cveTables {
		var strict int
		if err := db.Reader().QueryRowContext(t.Context(),
			"SELECT strict FROM pragma_table_list WHERE name = ?", name).Scan(&strict); err != nil {
			t.Fatalf("table_list %s: %v", name, err)
		}
		if strict != 1 {
			t.Errorf("%s is not STRICT", name)
		}
	}
}

func TestDeletingAProjectCascadesToFindings(t *testing.T) {
	t.Parallel()
	db := cveFixture(t)
	mustExec(t, db, "DELETE FROM projects WHERE id = 2")
	if n := countRows(t, db, "SELECT count(*) FROM cve_findings"); n != 0 {
		t.Errorf("cve_findings has %d rows after the project's delete, want 0", n)
	}
	if n := countRows(t, db, "SELECT count(*) FROM finding_cves"); n != 0 {
		t.Errorf("finding_cves has %d rows after the project's delete, want 0", n)
	}
	if n := countRows(t, db, "SELECT count(*) FROM cve_scans"); n != 1 {
		t.Errorf("cve_scans has %d rows after the project's delete, want 1 (scans are kept)", n)
	}
	if n := foreignKeyProblems(t, db); n != 0 {
		t.Errorf("foreign_key_check has %d rows, want 0", n)
	}
}

func TestDeletingABriefingCascadesToItsCVEs(t *testing.T) {
	t.Parallel()
	db := cveFixture(t)
	mustExec(t, db, "DELETE FROM zero_wire_briefings WHERE slug = 'brief-one'")
	if n := countRows(t, db, "SELECT count(*) FROM zero_wire_cves"); n != 0 {
		t.Errorf("zero_wire_cves has %d rows after the briefing's delete, want 0", n)
	}
	if n := countRows(t, db, "SELECT count(*) FROM finding_cves"); n != 1 {
		t.Errorf("finding_cves has %d rows after the briefing's delete, want 1", n)
	}
}

// cvePlan returns the detail column of EXPLAIN QUERY PLAN for query.
func cvePlan(t *testing.T, db *DB, query string, args ...any) string {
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

func TestCVEMigrationIndexes(t *testing.T) {
	t.Parallel()
	db := cveFixture(t)
	for _, tc := range []struct {
		name, query string
		args        []any
		want        string
	}{
		{"not-scanned note", "SELECT project_id, ecosystem, name FROM stack_packages WHERE ecosystem = 'Other' OR version = ''",
			nil, "stack_packages USING INDEX stack_packages_not_scanned"},
		{"findings by state and project", "SELECT id FROM cve_findings WHERE state = ? AND project_id = ?",
			[]any{"open", 2}, "cve_findings USING COVERING INDEX cve_findings_state (state=? AND project_id=?)"},
		{"findings of a project, ecosystem and package",
			"SELECT id FROM cve_findings WHERE project_id = ? AND ecosystem = ? AND package = ?",
			[]any{2, "npm", "left-pad"}, "INDEX sqlite_autoindex_cve_findings_1 (project_id=? AND ecosystem=? AND package=?)"},
		{"finding CVEs", "SELECT cve_id FROM finding_cves WHERE finding_id = ?",
			[]any{1}, "finding_cves USING PRIMARY KEY (finding_id=?)"},
		{"briefings of a CVE", "SELECT slug FROM zero_wire_cves WHERE cve_id = ?",
			[]any{"CVE-2026-1234"}, "zero_wire_cves USING PRIMARY KEY (cve_id=?)"},
		{"cascade from a briefing", "DELETE FROM zero_wire_cves WHERE slug = ?",
			[]any{"brief-one"}, "zero_wire_cves USING COVERING INDEX zero_wire_cves_slug (slug=?)"},
		{"scan of a job", "SELECT id FROM cve_scans WHERE job_id = ?",
			[]any{10}, "cve_scans USING COVERING INDEX sqlite_autoindex_cve_scans_1 (job_id=?)"},
	} {
		if plan := cvePlan(t, db, tc.query, tc.args...); !strings.Contains(plan, tc.want) {
			t.Errorf("%s: plan = %q, want it to contain %q", tc.name, plan, tc.want)
		}
	}
}
