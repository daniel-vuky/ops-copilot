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

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// The times of these tests, on whole milliseconds so they survive the
// round trip through Unix ms.
var (
	t1 = time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)
	t2 = time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	t3 = time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	// reopenAt is the time the tests reopen findings at.
	reopenAt = time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
)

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

// mustWrite runs fn in its own Write and fails the test on error.
func mustWrite(t *testing.T, db *platformsqlite.DB, fn func(ctx context.Context) error) {
	t.Helper()
	if err := db.Write(t.Context(), fn); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// mustExec runs one statement in its own Write.
func mustExec(t *testing.T, db *platformsqlite.DB, query string, args ...any) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
}

// queryInt runs a one-value integer query on the reader pool.
func queryInt(t *testing.T, db *platformsqlite.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.Reader().QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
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
			"INSERT INTO projects (name, builtin, created_at, updated_at) VALUES (?, 0, ?, ?)", name, t1, t1)
		if err != nil {
			return err
		}
		id, err = res.LastInsertId()
		return err
	})
	return id
}

func intp(n int) *int { return &n }

// okRow is an ok scan row of job jobID finished at at.
func okRow(jobID int64, at time.Time) cve.ScanRow {
	return cve.ScanRow{
		JobID: jobID, StartedAt: at.Add(-time.Minute), FinishedAt: at, Outcome: cve.OutcomeOK,
		Projects: intp(1), Packages: intp(2), Advisories: intp(3), NewCount: intp(0), ResolvedCount: intp(0),
	}
}

// failedRow is a failed scan row of job jobID finished at at.
func failedRow(jobID int64, at time.Time) cve.ScanRow {
	return cve.ScanRow{JobID: jobID, StartedAt: at, FinishedAt: at, Outcome: cve.OutcomeFailed}
}

// insertScan inserts r in its own Write and returns its id.
func insertScan(t *testing.T, db *platformsqlite.DB, st *Store, r cve.ScanRow) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = st.InsertScan(ctx, r)
		return err
	})
	return id
}

// statement is one write statement the store ran, as observe saw it.
type statement struct {
	query string
	args  int
}

// record makes st report its write statements and returns where they go.
func record(st *Store) *[]statement {
	got := &[]statement{}
	st.observe = func(query string, args int) { *got = append(*got, statement{query, args}) }
	return got
}

// withPrefix returns the recorded statements whose text starts with
// prefix.
func withPrefix(got []statement, prefix string) []statement {
	var out []statement
	for _, s := range got {
		if strings.HasPrefix(s.query, prefix) {
			out = append(out, s)
		}
	}
	return out
}

// assertRows checks that each statement of stmts binds fixed values plus
// at most 100 rows of perRow values, and that there are want statements.
func assertRows(t *testing.T, name string, stmts []statement, fixed, perRow, want int) {
	t.Helper()
	if len(stmts) != want {
		t.Errorf("%s: %d statements, want %d", name, len(stmts), want)
	}
	for _, s := range stmts {
		rows := (s.args - fixed) / perRow
		if (s.args-fixed)%perRow != 0 || rows < 1 || rows > 100 {
			t.Errorf("%s: a statement binds %d values: %d rows, want 1 to 100", name, s.args, rows)
		}
	}
}

func TestScanRowRoundTrip(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)

	ok := okRow(11, t1)
	ok.NewCount, ok.ResolvedCount = intp(4), intp(5)
	okID := insertScan(t, db, st, ok)
	failedID := insertScan(t, db, st, failedRow(12, t2))

	got, found, err := st.ScanRow(t.Context(), 11)
	if err != nil || !found {
		t.Fatalf("ScanRow(11) = %v, %v", found, err)
	}
	ok.ID = okID
	if want := fmt.Sprint(rowString(ok)); rowString(got) != want {
		t.Errorf("ScanRow(11) = %s, want %s", rowString(got), want)
	}

	got, found, err = st.ScanRow(t.Context(), 12)
	if err != nil || !found {
		t.Fatalf("ScanRow(12) = %v, %v", found, err)
	}
	want := failedRow(12, t2)
	want.ID = failedID
	if rowString(got) != rowString(want) {
		t.Errorf("ScanRow(12) = %s, want %s", rowString(got), rowString(want))
	}
	if n := queryInt(t, db, `SELECT count(*) FROM cve_scans WHERE id = ? AND projects IS NULL AND packages IS NULL
		AND advisories IS NULL AND new_count IS NULL AND resolved_count IS NULL`, failedID); n != 1 {
		t.Errorf("the failed row's counts are not all NULL")
	}

	if _, found, err := st.ScanRow(t.Context(), 13); err != nil || found {
		t.Errorf("ScanRow(13) = %v, %v; want not found", found, err)
	}

	// Inside a Write, ScanRow sees the Write's own row.
	mustWrite(t, db, func(ctx context.Context) error {
		if _, err := st.InsertScan(ctx, okRow(14, t3)); err != nil {
			return err
		}
		_, found, err := st.ScanRow(ctx, 14)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("ScanRow(14) in the Write: not found")
		}
		return nil
	})
}

// rowString prints a scan row with its counts dereferenced.
func rowString(r cve.ScanRow) string {
	p := func(v *int) string {
		if v == nil {
			return "nil"
		}
		return fmt.Sprint(*v)
	}
	return fmt.Sprintf("{%d %d %s %s %s %s %s %s %s %s}", r.ID, r.JobID, r.StartedAt.Format(time.RFC3339Nano),
		r.FinishedAt.Format(time.RFC3339Nano), r.Outcome,
		p(r.Projects), p(r.Packages), p(r.Advisories), p(r.NewCount), p(r.ResolvedCount))
}

func TestInsertScanRefusesMismatchedCounts(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	okMissing := okRow(1, t1)
	okMissing.Advisories = nil
	failedWithCount := failedRow(2, t1)
	failedWithCount.NewCount = intp(0)
	unknown := failedRow(3, t1)
	unknown.Outcome = "done"
	for name, r := range map[string]cve.ScanRow{
		"ok without a count": okMissing, "failed with a count": failedWithCount, "unknown outcome": unknown,
	} {
		err := db.Write(t.Context(), func(ctx context.Context) error {
			_, err := st.InsertScan(ctx, r)
			return err
		})
		if err == nil {
			t.Errorf("%s: InsertScan succeeded", name)
		}
	}
	insertScan(t, db, st, okRow(4, t1))
	err := db.Write(t.Context(), func(ctx context.Context) error {
		_, err := st.InsertScan(ctx, okRow(4, t2))
		return err
	})
	if err == nil {
		t.Error("a second row for job 4 was inserted")
	}
}

func TestWritesNeedAWrite(t *testing.T) {
	t.Parallel()
	_, st := openStore(t)
	ctx := t.Context()
	calls := map[string]func() error{
		"InsertScan": func() error { _, err := st.InsertScan(ctx, okRow(1, t1)); return err },
		"StoredFindings": func() error {
			_, err := st.StoredFindings(ctx)
			return err
		},
		"Apply": func() error {
			return st.Apply(ctx, 1, t1, cve.Changes{New: map[int64]map[cve.Severity]int{}})
		},
		"ReplaceBriefings": func() error {
			return st.ReplaceBriefings(ctx, []cve.Briefing{{Slug: "x", Title: "x", ReviewedAt: t1}}, t1)
		},
		"LatestOK":    func() error { _, _, err := st.LatestOK(ctx); return err },
		"SetIgnored":  func() error { return st.SetIgnored(ctx, 1, t1, "dev@example.com", "unused") },
		"SetReopened": func() error { return st.SetReopened(ctx, 1, cve.Open, nil, reopenAt) },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, store.ErrNoWriteTx) {
			t.Errorf("%s outside a Write: %v, want ErrNoWriteTx", name, err)
		}
	}
}

func TestLatestOKAndScanStatus(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)

	latest := func() (int64, bool) {
		t.Helper()
		var (
			id    int64
			found bool
		)
		mustWrite(t, db, func(ctx context.Context) error {
			var err error
			id, found, err = st.LatestOK(ctx)
			return err
		})
		return id, found
	}
	status := func() cve.ScanStatus {
		t.Helper()
		s, err := st.ScanStatus(t.Context())
		if err != nil {
			t.Fatalf("ScanStatus: %v", err)
		}
		return s
	}

	if _, found := latest(); found {
		t.Error("LatestOK found a scan in an empty table")
	}
	if s := status(); s.LastAt != nil || s.FailedAt != nil {
		t.Errorf("ScanStatus on no scans = %v, %v; want nil, nil", s.LastAt, s.FailedAt)
	}

	ok1 := insertScan(t, db, st, okRow(1, t1))
	if id, found := latest(); !found || id != ok1 {
		t.Errorf("LatestOK = %d, %v; want %d", id, found, ok1)
	}
	if s := status(); !equalTime(s.LastAt, t1) || s.FailedAt != nil {
		t.Errorf("ScanStatus = %v, %v; want %v, nil", s.LastAt, s.FailedAt, t1)
	}

	insertScan(t, db, st, failedRow(2, t2))
	if id, found := latest(); !found || id != ok1 {
		t.Errorf("LatestOK after a failed scan = %d, %v; want %d", id, found, ok1)
	}
	if s := status(); !equalTime(s.LastAt, t1) || !equalTime(s.FailedAt, t2) {
		t.Errorf("ScanStatus = %v, %v; want %v, %v", s.LastAt, s.FailedAt, t1, t2)
	}

	ok3 := insertScan(t, db, st, okRow(3, t3))
	if id, found := latest(); !found || id != ok3 {
		t.Errorf("LatestOK = %d, %v; want %d", id, found, ok3)
	}
	if s := status(); !equalTime(s.LastAt, t3) || s.FailedAt != nil {
		t.Errorf("ScanStatus once an ok scan follows = %v, %v; want %v, nil", s.LastAt, s.FailedAt, t3)
	}
}

// equalTime reports whether p is set and equals want.
func equalTime(p *time.Time, want time.Time) bool {
	return p != nil && p.Equal(want) && p.Location() == time.UTC
}

func TestSetIgnoredAndSetReopened(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, s1, t1, cve.Changes{Insert: []cve.NewFinding{newFinding(p, "left-pad", "GHSA-aaaa-bbbb-cccc", cve.High)}})
	id := findingID(t, db, "left-pad")

	setIgnored := func(at time.Time, by, reason string) {
		t.Helper()
		mustWrite(t, db, func(ctx context.Context) error { return st.SetIgnored(ctx, id, at, by, reason) })
	}
	setReopened := func(state cve.State, resolvedAt *time.Time) {
		t.Helper()
		mustWrite(t, db, func(ctx context.Context) error { return st.SetReopened(ctx, id, state, resolvedAt, reopenAt) })
	}

	setIgnored(t2, "dev@example.com", "Not reachable from the web.")
	v := mustFinding(t, st, id)
	if v.State != cve.Ignored || !equalTime(v.IgnoredAt, t2) || v.IgnoredBy != "dev@example.com" ||
		v.IgnoreReason != "Not reachable from the web." || v.ResolvedAt != nil {
		t.Errorf("after SetIgnored: %+v", v)
	}
	if n := queryInt(t, db, "SELECT updated_at FROM cve_findings WHERE id = ?", id); n != t2.UnixMilli() {
		t.Errorf("updated_at = %d, want %d", n, t2.UnixMilli())
	}

	resolved := t3
	setReopened(cve.Resolved, &resolved)
	v = mustFinding(t, st, id)
	if v.State != cve.Resolved || !equalTime(v.ResolvedAt, t3) || v.IgnoredAt != nil || v.IgnoredBy != "" ||
		v.IgnoreReason != "" {
		t.Errorf("after SetReopened(resolved): %+v", v)
	}
	if n := queryInt(t, db, "SELECT updated_at FROM cve_findings WHERE id = ?", id); n != reopenAt.UnixMilli() {
		t.Errorf("updated_at = %d, want the reopen time %d", n, reopenAt.UnixMilli())
	}

	// Ignore keeps resolved_at; reopen to open clears it.
	setIgnored(t3, "dev@example.com", "Again.")
	if v = mustFinding(t, st, id); v.State != cve.Ignored || !equalTime(v.ResolvedAt, t3) {
		t.Errorf("SetIgnored on a resolved row: state %s, resolved_at %v; want ignored, %v", v.State, v.ResolvedAt, t3)
	}
	setReopened(cve.Open, nil)
	v = mustFinding(t, st, id)
	if v.State != cve.Open || v.ResolvedAt != nil || v.IgnoredAt != nil || v.IgnoredBy != "" || v.IgnoreReason != "" {
		t.Errorf("after SetReopened(open): %+v", v)
	}
	if v.NewScanID != s1 {
		t.Errorf("SetReopened changed new_scan_id to %d", v.NewScanID)
	}

	bad := map[string]func(ctx context.Context) error{
		"ignore with no reason":    func(ctx context.Context) error { return st.SetIgnored(ctx, id, t3, "dev@example.com", "") },
		"ignore with no member":    func(ctx context.Context) error { return st.SetIgnored(ctx, id, t3, "", "x") },
		"ignore at the zero time":  func(ctx context.Context) error { return st.SetIgnored(ctx, id, time.Time{}, "a@example.com", "x") },
		"reopen open with a time":  func(ctx context.Context) error { return st.SetReopened(ctx, id, cve.Open, &resolved, reopenAt) },
		"reopen resolved, no time": func(ctx context.Context) error { return st.SetReopened(ctx, id, cve.Resolved, nil, reopenAt) },
		"reopen to ignored":        func(ctx context.Context) error { return st.SetReopened(ctx, id, cve.Ignored, nil, reopenAt) },
		"reopen at the zero time": func(ctx context.Context) error {
			z := time.Time{}
			return st.SetReopened(ctx, id, cve.Resolved, &z, reopenAt)
		},
		"reopen with no time": func(ctx context.Context) error {
			return st.SetReopened(ctx, id, cve.Open, nil, time.Time{})
		},
		"ignore an unknown finding": func(ctx context.Context) error { return st.SetIgnored(ctx, id+1, t3, "a@example.com", "x") },
	}
	for name, fn := range bad {
		if err := db.Write(t.Context(), fn); err == nil {
			t.Errorf("%s: succeeded", name)
		}
	}
	for name, fn := range map[string]func(ctx context.Context) error{
		"SetIgnored":  func(ctx context.Context) error { return st.SetIgnored(ctx, id+1, t3, "a@example.com", "x") },
		"SetReopened": func(ctx context.Context) error { return st.SetReopened(ctx, id+1, cve.Open, nil, reopenAt) },
	} {
		if err := db.Write(t.Context(), fn); !errors.Is(err, cve.ErrNotFound) {
			t.Errorf("%s on an unknown finding: %v, want ErrNotFound", name, err)
		}
	}
}

func TestProjectCounts(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	alpha := addProject(t, db, "alpha")
	beta := addProject(t, db, "beta")
	addProject(t, db, "gamma")

	counts := func() []cve.ProjectCount {
		t.Helper()
		got, err := st.ProjectCounts(t.Context())
		if err != nil {
			t.Fatalf("ProjectCounts: %v", err)
		}
		return got
	}
	if got := counts(); len(got) != 0 {
		t.Errorf("ProjectCounts on no findings = %v", got)
	}

	s1 := insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, s1, t1, cve.Changes{Insert: []cve.NewFinding{
		newFinding(alpha, "old", "GHSA-0000-0000-0001", cve.High),
		newFinding(alpha, "ignored", "GHSA-0000-0000-0002", cve.High),
		newFinding(beta, "gone", "GHSA-0000-0000-0003", cve.High),
	}})
	mustWrite(t, db, func(ctx context.Context) error {
		return st.SetIgnored(ctx, findingID(t, db, "ignored"), t1, "dev@example.com", "x")
	})
	s2 := insertScan(t, db, st, okRow(2, t2))
	apply(t, db, st, s2, t2, cve.Changes{
		Insert:  []cve.NewFinding{newFinding(alpha, "new", "GHSA-0000-0000-0004", cve.Low)},
		Touch:   []int64{findingID(t, db, "old")},
		Resolve: []int64{findingID(t, db, "gone")},
	})
	// A failed scan does not change which scan is the latest ok one.
	insertScan(t, db, st, failedRow(3, t3))

	got := counts()
	if want := []cve.ProjectCount{{ProjectID: alpha, Open: 2, New: 1}}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("ProjectCounts = %v, want %v", got, want)
	}
}

func TestReplaceBriefingsAndLastFetched(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)

	if _, found, err := st.LastFetched(t.Context()); err != nil || found {
		t.Fatalf("LastFetched with no briefings = %v, %v; want not found", found, err)
	}

	bs := make([]cve.Briefing, 250)
	for i := range bs {
		bs[i] = cve.Briefing{
			Slug: fmt.Sprintf("briefing-%03d", i), Title: fmt.Sprintf("Invented briefing %d", i),
			ReviewedAt: t1.Add(time.Duration(i) * time.Minute), CVEs: []string{fmt.Sprintf("CVE-2026-%05d", i)},
		}
	}
	bs[0].CVEs = append(bs[0].CVEs, "CVE-2026-99999")
	got := record(st)
	mustWrite(t, db, func(ctx context.Context) error { return st.ReplaceBriefings(ctx, bs, t2) })
	assertRows(t, "briefing inserts", withPrefix(*got, "INSERT INTO zero_wire_briefings"), 0, 4, 3)
	assertRows(t, "briefing CVE inserts", withPrefix(*got, "INSERT INTO zero_wire_cves"), 0, 2, 3)
	if n := queryInt(t, db, "SELECT count(*) FROM zero_wire_briefings"); n != 250 {
		t.Errorf("%d briefings stored, want 250", n)
	}
	if n := queryInt(t, db, "SELECT count(*) FROM zero_wire_cves"); n != 251 {
		t.Errorf("%d briefing CVEs stored, want 251", n)
	}
	if n := queryInt(t, db, "SELECT reviewed_at FROM zero_wire_briefings WHERE slug = 'briefing-002'"); n != t1.Add(2*time.Minute).UnixMilli() {
		t.Errorf("reviewed_at = %d", n)
	}
	at, found, err := st.LastFetched(t.Context())
	if err != nil || !found || !at.Equal(t2) || at.Location() != time.UTC {
		t.Errorf("LastFetched = %v, %v, %v; want %v", at, found, err, t2)
	}

	// The next fetch replaces every row.
	mustWrite(t, db, func(ctx context.Context) error {
		return st.ReplaceBriefings(ctx, []cve.Briefing{
			{Slug: "only", Title: "Only one", ReviewedAt: t2, CVEs: []string{"CVE-2026-00001"}},
		}, t3)
	})
	if n := queryInt(t, db, "SELECT count(*) FROM zero_wire_briefings"); n != 1 {
		t.Errorf("%d briefings after the replace, want 1", n)
	}
	if n := queryInt(t, db, "SELECT count(*) FROM zero_wire_cves WHERE slug = 'only'"); n != 1 ||
		queryInt(t, db, "SELECT count(*) FROM zero_wire_cves") != 1 {
		t.Errorf("zero_wire_cves not replaced")
	}
	if at, _, _ := st.LastFetched(t.Context()); !at.Equal(t3) {
		t.Errorf("LastFetched = %v, want %v", at, t3)
	}

	// Refused inputs fail before any statement and keep the old rows: a
	// feed that kept no item never empties the stored set (ADR 0018
	// decision 6).
	for name, tc := range map[string]struct {
		bs []cve.Briefing
		at time.Time
	}{
		"no briefing":    {nil, t3},
		"an empty list":  {[]cve.Briefing{}, t3},
		"the zero time":  {[]cve.Briefing{{Slug: "x", Title: "x", ReviewedAt: t3}}, time.Time{}},
		"no reviewed_at": {[]cve.Briefing{{Slug: "x", Title: "x", ReviewedAt: t3}, {Slug: "y", Title: "y"}}, t3},
	} {
		got := record(st)
		if err := db.Write(t.Context(), func(ctx context.Context) error {
			return st.ReplaceBriefings(ctx, tc.bs, tc.at)
		}); err == nil {
			t.Errorf("ReplaceBriefings with %s succeeded", name)
		}
		if len(*got) != 0 {
			t.Errorf("ReplaceBriefings with %s ran %d statements, want 0", name, len(*got))
		}
		if n := queryInt(t, db, "SELECT count(*) FROM zero_wire_briefings WHERE slug = 'only'"); n != 1 ||
			queryInt(t, db, "SELECT count(*) FROM zero_wire_cves") != 1 {
			t.Errorf("ReplaceBriefings with %s lost the old rows", name)
		}
	}
	// A bad row fails the Write and keeps the old rows.
	if err := db.Write(t.Context(), func(ctx context.Context) error {
		return st.ReplaceBriefings(ctx, []cve.Briefing{{Slug: "x", Title: "x", ReviewedAt: t3, CVEs: []string{"cve-2026-0001"}}}, t3)
	}); err == nil {
		t.Error("a lower-case CVE id was stored")
	}
	if n := queryInt(t, db, "SELECT count(*) FROM zero_wire_briefings WHERE slug = 'only'"); n != 1 {
		t.Error("a failed replace lost the old rows")
	}
}

// newFinding is an npm finding of project for pkg under advisoryID.
func newFinding(project int64, pkg, advisoryID string, sev cve.Severity, aliases ...string) cve.NewFinding {
	if aliases == nil {
		aliases = []string{}
	}
	return cve.NewFinding{
		ProjectID: project, Ecosystem: stacks.Npm, Package: pkg,
		FindingValues: cve.FindingValues{
			AdvisoryID: advisoryID, Aliases: aliases, Summary: "Invented flaw in " + pkg, Severity: sev,
			Installed: "1.0.0", Source: "package-lock.json",
		},
	}
}

// apply runs Apply in its own Write and fails the test on error.
func apply(t *testing.T, db *platformsqlite.DB, st *Store, scanID int64, at time.Time, c cve.Changes) {
	t.Helper()
	if c.New == nil {
		c.New = map[int64]map[cve.Severity]int{}
	}
	mustWrite(t, db, func(ctx context.Context) error { return st.Apply(ctx, scanID, at, c) })
}

// findingID returns the id of the finding of package pkg.
func findingID(t *testing.T, db *platformsqlite.DB, pkg string) int64 {
	t.Helper()
	return queryInt(t, db, "SELECT id FROM cve_findings WHERE package = ?", pkg)
}

// mustFinding reads finding id on the reader pool, without Zero Wire.
func mustFinding(t *testing.T, st *Store, id int64) cve.FindingView {
	t.Helper()
	v, found, err := st.FindingByID(t.Context(), id, false)
	if err != nil || !found {
		t.Fatalf("FindingByID(%d) = %v, %v", id, found, err)
	}
	return v
}

// findingCVEs returns the finding_cves ids of finding id, sorted.
func findingCVEs(t *testing.T, db *platformsqlite.DB, id int64) []string {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(),
		"SELECT cve_id FROM finding_cves WHERE finding_id = ? ORDER BY cve_id", id)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	return out
}

// findingColumn reads one nullable integer column of finding id.
func findingColumn(t *testing.T, db *platformsqlite.DB, column string, id int64) sql.NullInt64 {
	t.Helper()
	var v sql.NullInt64
	// column is a constant of the calling test.
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT "+column+" FROM cve_findings WHERE id = ?", id).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}
