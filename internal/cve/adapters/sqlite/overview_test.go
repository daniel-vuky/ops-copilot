package sqlite

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// mustOverview returns the counts and the recent findings the dashboard
// asks for.
func mustOverview(t *testing.T, st *Store) (cve.NewCounts, []cve.RecentFinding) {
	t.Helper()
	counts, recent, err := st.Overview(t.Context(), cve.OverviewFindings)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	return counts, recent
}

// checkNew checks the New counts and the badge's count.
func checkNew(t *testing.T, st *Store, when string, want cve.NewCounts, wantUrgent int64) {
	t.Helper()
	if got, _ := mustOverview(t, st); got != want {
		t.Errorf("%s: New = %+v, want %+v", when, got, want)
	}
	got, err := st.NewUrgentCount(t.Context())
	if err != nil {
		t.Fatalf("%s: NewUrgentCount: %v", when, err)
	}
	if got != wantUrgent {
		t.Errorf("%s: NewUrgentCount = %d, want %d", when, got, wantUrgent)
	}
}

// ignore marks the finding of package pkg ignored.
func ignore(t *testing.T, db *platformsqlite.DB, st *Store, pkg string) {
	t.Helper()
	id := findingID(t, db, pkg)
	mustWrite(t, db, func(ctx context.Context) error {
		return st.SetIgnored(ctx, id, t3, "dev@example.com", "Not used.")
	})
}

// resolve gives the finding of package pkg the state resolved and leaves
// its new_scan_id, by ignoring and reopening it.
func resolve(t *testing.T, db *platformsqlite.DB, st *Store, pkg string) {
	t.Helper()
	ignore(t, db, st, pkg)
	id, at := findingID(t, db, pkg), t3
	mustWrite(t, db, func(ctx context.Context) error {
		return st.SetReopened(ctx, id, cve.Resolved, &at, reopenAt)
	})
}

// newFindings returns n findings of project in band sev, whose packages
// are named after prefix.
func newFindings(project int64, prefix string, sev cve.Severity, n int) []cve.NewFinding {
	out := make([]cve.NewFinding, n)
	for i := range out {
		name := fmt.Sprintf("%s-%02d", prefix, i)
		out[i] = newFinding(project, name, "GHSA-"+name, sev)
	}
	return out
}

func TestOverviewNewCounts(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	checkNew(t, st, "no scan", cve.NewCounts{}, 0)
	insertScan(t, db, st, failedRow(1, t1))
	checkNew(t, st, "no ok scan", cve.NewCounts{}, 0)

	p := addProject(t, db, "storefront")
	s2 := insertScan(t, db, st, okRow(2, t1))
	apply(t, db, st, s2, t1, cve.Changes{Insert: []cve.NewFinding{newFinding(p, "old", "GHSA-old", cve.Critical)}})
	checkNew(t, st, "first ok scan", cve.NewCounts{Critical: 1}, 1)

	s3 := insertScan(t, db, st, okRow(3, t2))
	apply(t, db, st, s3, t2, cve.Changes{
		Insert: slices.Concat(
			newFindings(p, "critical", cve.Critical, 1),
			newFindings(p, "high", cve.High, 2),
			newFindings(p, "medium", cve.Medium, 3),
			newFindings(p, "low", cve.Low, 4),
			[]cve.NewFinding{
				newFinding(p, "ignored", "GHSA-ignored", cve.Critical),
				newFinding(p, "resolved", "GHSA-resolved", cve.High),
			},
		),
		Touch: []int64{findingID(t, db, "old")},
	})
	ignore(t, db, st, "ignored")
	resolve(t, db, st, "resolved")
	want := cve.NewCounts{Critical: 1, High: 2, Medium: 3, Low: 4}
	checkNew(t, st, "second ok scan", want, 3)

	insertScan(t, db, st, failedRow(4, t3))
	checkNew(t, st, "a failed scan later", want, 3)

	// A finding ignored and reopened while its scan is the latest is New
	// again (ADR 0020 decision 12).
	id := findingID(t, db, "ignored")
	mustWrite(t, db, func(ctx context.Context) error { return st.SetReopened(ctx, id, cve.Open, nil, reopenAt) })
	want.Critical = 2
	checkNew(t, st, "reopened", want, 4)
}

func TestNewUrgentCount(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "storefront")
	s1 := insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, s1, t1, cve.Changes{Insert: slices.Concat(
		newFindings(p, "critical", cve.Critical, 1),
		newFindings(p, "high", cve.High, 2),
		newFindings(p, "medium", cve.Medium, 1),
	)})
	checkNew(t, st, "all New", cve.NewCounts{Critical: 1, High: 2, Medium: 1}, 3)
}

func TestOverviewRecentFindings(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	storefront, payments := addProject(t, db, "storefront"), addProject(t, db, "payments")

	// Scan 1 finds 16 findings that stay open, the least severe first and
	// the most severe last, and "back", which scan 2 does not find.
	s1 := insertScan(t, db, st, okRow(1, t1))
	back := newFinding(payments, "back", "GHSA-back", cve.High)
	apply(t, db, st, s1, t1, cve.Changes{Insert: slices.Concat(
		[]cve.NewFinding{back, newFinding(storefront, "old-low", "GHSA-old-low", cve.Low)},
		newFindings(storefront, "old-high", cve.High, 14),
		[]cve.NewFinding{newFinding(storefront, "old-critical", "GHSA-old-critical", cve.Critical)},
	)})
	touch := []int64{findingID(t, db, "old-low"), findingID(t, db, "old-critical")}
	for i := range 14 {
		touch = append(touch, findingID(t, db, fmt.Sprintf("old-high-%02d", i)))
	}
	backID := findingID(t, db, "back")
	s2 := insertScan(t, db, st, okRow(2, t2))
	apply(t, db, st, s2, t2, cve.Changes{Touch: touch, Resolve: []int64{backID}})

	// Scan 3 finds "back" again and five others. Its three high findings
	// are not in id order in cve_findings_new, which holds the state before
	// the id, and the cut at 20 falls among the high ones of scan 1.
	s3 := insertScan(t, db, st, okRow(3, t3))
	fixed := "2.0.0"
	critical := newFinding(payments, "critical", "GHSA-critical", cve.Critical)
	critical.Fixed, critical.Installed, critical.Source = &fixed, "1.2.3", "composer.lock"
	apply(t, db, st, s3, t3, cve.Changes{
		Insert: []cve.NewFinding{
			newFinding(storefront, "low", "GHSA-low", cve.Low),
			newFinding(storefront, "ignored", "GHSA-ignored", cve.Medium),
			newFinding(storefront, "resolved", "GHSA-resolved", cve.High),
			newFinding(storefront, "high", "GHSA-high", cve.High),
			critical,
		},
		Update: []cve.FindingUpdate{{
			ID: backID, FindingValues: back.FindingValues, State: cve.Open, NewScanID: s3, ClearResolved: true,
		}},
		Touch: touch,
	})
	ignore(t, db, st, "ignored")
	resolve(t, db, st, "resolved")
	insertScan(t, db, st, failedRow(4, t3.Add(time.Hour)))

	item := func(pkg string, at time.Time, sev cve.Severity, state cve.State, isNew bool) cve.RecentFinding {
		return cve.RecentFinding{
			ID: findingID(t, db, pkg), At: at, Severity: sev, AdvisoryID: "GHSA-" + pkg, Package: pkg,
			Installed: "1.0.0", Source: "package-lock.json", ProjectID: storefront, Project: "storefront",
			State: state, New: isNew,
		}
	}
	first := item("critical", t3, cve.Critical, cve.Open, true)
	first.Fixed, first.Installed, first.Source = &fixed, "1.2.3", "composer.lock"
	second := item("back", t3, cve.High, cve.Open, true)
	first.ProjectID, first.Project = payments, "payments"
	second.ProjectID, second.Project = payments, "payments"
	want := []cve.RecentFinding{
		first,
		second,
		item("resolved", t3, cve.High, cve.Resolved, false),
		item("high", t3, cve.High, cve.Open, true),
		item("ignored", t3, cve.Medium, cve.Ignored, false),
		item("low", t3, cve.Low, cve.Open, true),
		item("old-critical", t1, cve.Critical, cve.Open, false),
	}
	for i := range 13 {
		want = append(want, item(fmt.Sprintf("old-high-%02d", i), t1, cve.High, cve.Open, false))
	}

	if n := queryInt(t, db, "SELECT count(*) FROM cve_findings"); n != 22 {
		t.Fatalf("%d findings stored, want 22", n)
	}
	_, got := mustOverview(t, st)
	if len(got) != 20 || len(want) != 20 {
		t.Fatalf("%d findings, %d wanted, want 20 of each", len(got), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Errorf("finding %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestOverviewEmpty(t *testing.T) {
	t.Parallel()
	_, st := openStore(t)
	if _, recent := mustOverview(t, st); recent == nil || len(recent) != 0 {
		t.Errorf("findings = %#v, want an empty slice that is not nil", recent)
	}
}

// SQLite reads a negative LIMIT as no limit.
func TestOverviewRefusesBadLimit(t *testing.T) {
	t.Parallel()
	_, st := openStore(t)
	for _, limit := range []int{0, -1} {
		if _, _, err := st.Overview(t.Context(), limit); err == nil {
			t.Errorf("Overview with limit %d succeeded", limit)
		}
	}
}

// The counts and the findings are of one state: a scan committed after
// the first statement is in neither (ADR 0031 decision 1).
func TestOverviewReadsOneState(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "storefront")
	added := false
	st.observe = func(query string, _ int) {
		if query == recentFindingsSQL && !added {
			added = true
			s1 := insertScan(t, db, st, okRow(1, t1))
			apply(t, db, st, s1, t1, cve.Changes{Insert: []cve.NewFinding{newFinding(p, "between", "GHSA-between", cve.High)}})
		}
	}
	counts, recent := mustOverview(t, st)
	if !added {
		t.Fatal("the findings statement was not observed")
	}
	if counts != (cve.NewCounts{}) || len(recent) != 0 {
		t.Errorf("Overview = %+v, %+v, want nothing committed after it began", counts, recent)
	}
	if _, recent := mustOverview(t, st); len(recent) != 1 {
		t.Errorf("%d findings afterwards, want 1", len(recent))
	}
}

func TestOverviewPlans(t *testing.T) {
	t.Parallel()
	_, st := openStore(t)
	search := []string{"SEARCH ", "COVERING INDEX cve_findings_new", "new_scan_id=? AND state=?"}
	for _, tc := range []struct {
		name  string
		query string
		args  []any
		// want holds, for each line the plan must have, its parts.
		want [][]string
	}{
		{"new counts", newCountsSQL, nil, [][]string{search}},
		{"new urgent count", newUrgentCountSQL, nil, [][]string{search}},
		// The index gives the scan order, so only severity and id are
		// sorted, one scan's findings at a time.
		{"newest ids", newestFindingsSQL, []any{cve.OverviewFindings}, [][]string{
			{"COVERING INDEX cve_findings_new"},
			{"TEMP B-TREE FOR LAST 2 TERMS OF ORDER BY"},
		}},
		{"recent findings", recentFindingsSQL, []any{cve.OverviewFindings}, [][]string{
			{"COVERING INDEX cve_findings_new"},
			{"SEARCH f ", "INTEGER PRIMARY KEY"},
			{"SEARCH s ", "INTEGER PRIMARY KEY"},
			{"SEARCH p ", "INTEGER PRIMARY KEY"},
		}},
	} {
		plan := queryPlan(t, st, tc.query, tc.args...)
		t.Logf("%s:\n%s", tc.name, strings.Join(plan, "\n"))
		for _, parts := range tc.want {
			if !planHas(plan, parts...) {
				t.Errorf("%s: plan = %q, want a line with %q", tc.name, plan, parts)
			}
		}
	}
}

// queryPlan returns the EXPLAIN QUERY PLAN lines of query on the reader
// pool.
func queryPlan(t *testing.T, st *Store, query string, args ...any) []string {
	t.Helper()
	rows, err := st.db.Reader().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var (
			id, parent, unused int64
			detail             string
		)
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain: %v", err)
	}
	return plan
}

// planHas reports whether one line of plan holds every one of parts.
func planHas(plan []string, parts ...string) bool {
	return slices.ContainsFunc(plan, func(line string) bool {
		return !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(line, p) })
	})
}
