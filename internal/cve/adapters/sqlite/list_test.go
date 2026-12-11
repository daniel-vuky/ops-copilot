package sqlite

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// listFixture holds two projects and findings in every state:
//
//	alpha: a critical New, b critical old, c high New, d low ignored
//	beta:  e medium old, f high resolved
//
// The latest ok scan is s2 (a failed scan follows it); b is first seen
// after a, so New sorts before first_seen_at.
type listFixture struct {
	db          *platformsqlite.DB
	st          *Store
	alpha, beta int64
	s1, s2      int64
}

func newListFixture(t *testing.T) listFixture {
	t.Helper()
	db, st := openStore(t)
	f := listFixture{db: db, st: st, alpha: addProject(t, db, "alpha"), beta: addProject(t, db, "beta")}
	f.s1 = insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, f.s1, t1, cve.Changes{Insert: []cve.NewFinding{
		newFinding(f.alpha, "b", "GHSA-0000-0000-000b", cve.Critical),
		newFinding(f.alpha, "d", "GHSA-0000-0000-000d", cve.Low),
		newFinding(f.beta, "e", "GHSA-0000-0000-000e", cve.Medium),
		newFinding(f.beta, "f", "GHSA-0000-0000-000f", cve.High),
	}})
	mustWrite(t, db, func(ctx context.Context) error {
		return st.SetIgnored(ctx, findingID(t, db, "d"), t1, "dev@example.com", "Not used.")
	})
	f.s2 = insertScan(t, db, st, okRow(2, t2))
	apply(t, db, st, f.s2, t2, cve.Changes{
		Insert: []cve.NewFinding{
			newFinding(f.alpha, "a", "GHSA-0000-0000-000a", cve.Critical),
			newFinding(f.alpha, "c", "GHSA-0000-0000-000c", cve.High),
		},
		Touch:   []int64{findingID(t, db, "b"), findingID(t, db, "e")},
		Resolve: []int64{findingID(t, db, "f")},
	})
	insertScan(t, db, st, failedRow(3, t3))
	mustExec(t, db, "UPDATE cve_findings SET first_seen_at = ? WHERE package = 'b'", t3)
	return f
}

// list runs List on the reader pool and fails the test on error.
func list(t *testing.T, st *Store, f cve.ListFilter, zeroWire bool) cve.ListPage {
	t.Helper()
	page, err := st.List(t.Context(), f, zeroWire)
	if err != nil {
		t.Fatalf("List(%+v, %v): %v", f, zeroWire, err)
	}
	return page
}

// packages returns the package names of a page's findings, in order.
func packages(page cve.ListPage) []string {
	out := []string{}
	for _, v := range page.Findings {
		out = append(out, v.Package)
	}
	return out
}

func TestListStatesAndProjects(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)

	allCounts := cve.StateCounts{Open: 4, New: 2, Ignored: 1}
	for _, tc := range []struct {
		filter cve.ListFilter
		want   []string
		counts cve.StateCounts
	}{
		{cve.ListFilter{State: cve.FilterOpen}, []string{"a", "b", "c", "e"}, allCounts},
		{cve.ListFilter{State: cve.FilterNew}, []string{"a", "c"}, allCounts},
		{cve.ListFilter{State: cve.FilterIgnored}, []string{"d"}, allCounts},
		{cve.ListFilter{State: cve.FilterOpen, ProjectID: f.alpha}, []string{"a", "b", "c"}, cve.StateCounts{Open: 3, New: 2, Ignored: 1}},
		{cve.ListFilter{State: cve.FilterOpen, ProjectID: f.beta}, []string{"e"}, cve.StateCounts{Open: 1}},
		{cve.ListFilter{State: cve.FilterNew, ProjectID: f.beta}, []string{}, cve.StateCounts{Open: 1}},
	} {
		page := list(t, f.st, tc.filter, false)
		if got := packages(page); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: findings %v, want %v", tc.filter, got, tc.want)
		}
		if page.Total != len(tc.want) {
			t.Errorf("%+v: Total %d, want %d", tc.filter, page.Total, len(tc.want))
		}
		if page.Counts != tc.counts {
			t.Errorf("%+v: Counts %+v, want %+v", tc.filter, page.Counts, tc.counts)
		}
		if page.Stack == nil || page.Tiles == nil {
			t.Errorf("%+v: Stack or Tiles missing at offset 0", tc.filter)
		}
		if page.Findings == nil {
			t.Errorf("%+v: Findings is nil", tc.filter)
		}
	}

	page := list(t, f.st, cve.ListFilter{State: cve.FilterOpen}, false)
	wantTiles := map[cve.Severity]cve.StateCounts{
		cve.Critical: {Open: 2, New: 1}, cve.High: {Open: 1, New: 1}, cve.Medium: {Open: 1}, cve.Low: {Ignored: 1},
	}
	if fmt.Sprint(page.Tiles) != fmt.Sprint(wantTiles) {
		t.Errorf("Tiles = %v, want %v", page.Tiles, wantTiles)
	}
	page = list(t, f.st, cve.ListFilter{State: cve.FilterOpen, ProjectID: f.beta}, false)
	wantTiles = map[cve.Severity]cve.StateCounts{cve.Critical: {}, cve.High: {}, cve.Medium: {Open: 1}, cve.Low: {}}
	if fmt.Sprint(page.Tiles) != fmt.Sprint(wantTiles) {
		t.Errorf("Tiles of beta = %v, want %v", page.Tiles, wantTiles)
	}

	// The views carry the project name, New and the dates.
	page = list(t, f.st, cve.ListFilter{State: cve.FilterOpen}, false)
	a, b := page.Findings[0], page.Findings[1]
	if a.Project != "alpha" || !a.New || !a.FirstSeenAt.Equal(t2) || a.NewScanID != f.s2 || a.ZeroWire != nil {
		t.Errorf("finding a = %+v", a)
	}
	if b.New || !b.FirstSeenAt.Equal(t3) || b.LastSeenScanID != f.s2 {
		t.Errorf("finding b = %+v", b)
	}
	d := list(t, f.st, cve.ListFilter{State: cve.FilterIgnored}, false).Findings[0]
	if !equalTime(d.IgnoredAt, t1) || d.IgnoredBy != "dev@example.com" || d.IgnoreReason != "Not used." || d.New {
		t.Errorf("ignored finding d = %+v", d)
	}
}

func TestListLaterPagesOmitStackAndTiles(t *testing.T) {
	t.Parallel()
	f := newListFixture(t)
	page := list(t, f.st, cve.ListFilter{State: cve.FilterOpen, Offset: 1}, true)
	if got := packages(page); !slices.Equal(got, []string{"b", "c", "e"}) {
		t.Errorf("offset 1: %v", got)
	}
	if page.Stack != nil || page.Tiles != nil {
		t.Errorf("offset 1: Stack %v, Tiles %v; want nil", page.Stack, page.Tiles)
	}
	if page.Total != 4 || page.Counts != (cve.StateCounts{Open: 4, New: 2, Ignored: 1}) {
		t.Errorf("offset 1: Total %d, Counts %+v", page.Total, page.Counts)
	}
}

func TestListOrder(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, s1, t1, cve.Changes{Insert: []cve.NewFinding{
		newFinding(p, "h1", "GHSA-0000-0000-0001", cve.High),
		newFinding(p, "h2", "GHSA-0000-0000-0002", cve.High),
		newFinding(p, "h3", "GHSA-0000-0000-0003", cve.High),
		newFinding(p, "h4", "GHSA-0000-0000-0004", cve.High),
		newFinding(p, "l1", "GHSA-0000-0000-0005", cve.Low),
		newFinding(p, "m1", "GHSA-0000-0000-0006", cve.Medium),
		newFinding(p, "c1", "GHSA-0000-0000-0007", cve.Critical),
	}})
	// A second scan leaves every row old but n1, inserted New.
	s2 := insertScan(t, db, st, okRow(2, t2))
	var touch []int64
	for _, name := range []string{"h1", "h2", "h3", "h4", "l1", "m1", "c1"} {
		touch = append(touch, findingID(t, db, name))
	}
	apply(t, db, st, s2, t2, cve.Changes{
		Insert: []cve.NewFinding{newFinding(p, "n1", "GHSA-0000-0000-0008", cve.Low)}, Touch: touch,
	})
	for name, at := range map[string]time.Time{"h1": t1, "h2": t3, "h3": t2, "h4": t3, "l1": t3, "c1": t1, "n1": t1} {
		mustExec(t, db, "UPDATE cve_findings SET first_seen_at = ? WHERE package = ?", at, name)
	}
	got := packages(list(t, st, cve.ListFilter{State: cve.FilterOpen}, false))
	want := []string{"c1", "h2", "h4", "h3", "h1", "m1", "n1", "l1"}
	if !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestListPages(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	ins := make([]cve.NewFinding, 250)
	for i := range ins {
		ins[i] = newFinding(p, fmt.Sprintf("pkg-%03d", i), fmt.Sprintf("GHSA-0000-0000-%04d", i), cve.High)
	}
	apply(t, db, st, s1, t1, cve.Changes{Insert: ins})

	var all []string
	for _, tc := range []struct{ offset, want int }{{0, 200}, {200, 50}, {250, 0}, {1000, 0}} {
		page := list(t, st, cve.ListFilter{State: cve.FilterOpen, Offset: tc.offset}, false)
		if len(page.Findings) != tc.want || page.Total != 250 {
			t.Errorf("offset %d: %d findings of %d, want %d of 250", tc.offset, len(page.Findings), page.Total, tc.want)
		}
		all = append(all, packages(page)...)
	}
	if len(all) != 250 || !slices.IsSorted(all) {
		t.Errorf("the pages hold %d findings, sorted %v; want all 250 in id order", len(all), slices.IsSorted(all))
	}

	for _, bad := range []cve.ListFilter{{State: "resolved"}, {State: ""}, {State: cve.FilterOpen, Offset: -1}} {
		if _, err := st.List(t.Context(), bad, false); err == nil {
			t.Errorf("List(%+v) succeeded", bad)
		}
	}
}

// addStackFile inserts a stack file of project and returns its id.
func addStackFile(t *testing.T, db *platformsqlite.DB, project int64, name stacks.FileName) int64 {
	t.Helper()
	mustExec(t, db, `INSERT INTO stack_files (project_id, name, ecosystem, package_count, guessed, uploaded_at)
		VALUES (?, ?, ?, 0, 1, ?)`, project, string(name), string(name.Ecosystem()), t1)
	return queryInt(t, db, "SELECT id FROM stack_files WHERE project_id = ? AND name = ?", project, string(name))
}

// addStackPackage inserts a package of file (0 for a hand entry).
func addStackPackage(t *testing.T, db *platformsqlite.DB, project, file int64, eco stacks.Ecosystem, name, version string) {
	t.Helper()
	var fileID any
	if file != 0 {
		fileID = file
	}
	mustExec(t, db, `INSERT INTO stack_packages (project_id, file_id, ecosystem, name, version, guessed, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, project, fileID, string(eco), name, version, version == "", t1)
}

func TestListStack(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	alpha := addProject(t, db, "alpha")
	beta := addProject(t, db, "Beta")
	gamma := addProject(t, db, "gamma")
	addProject(t, db, "empty")

	lock := addStackFile(t, db, alpha, stacks.FileName("package-lock.json"))
	manifest := addStackFile(t, db, alpha, stacks.FileName("package.json"))
	addStackPackage(t, db, alpha, lock, stacks.Npm, "left-pad", "1.0.0")
	addStackPackage(t, db, alpha, manifest, stacks.Npm, "left-pad", "1.0.0") // same query, counted once
	addStackPackage(t, db, alpha, manifest, stacks.Npm, "lodash", "")        // unknown version
	addStackPackage(t, db, alpha, lock, stacks.Npm, "lodash", "")            // same entry, listed once
	addStackPackage(t, db, alpha, 0, stacks.Other, "nginx", "1.24")
	addStackPackage(t, db, alpha, 0, stacks.Other, "nginx", "1.25") // same name, listed once
	addStackPackage(t, db, alpha, 0, stacks.Npm, "zod", "3.0.0")
	addStackPackage(t, db, beta, 0, stacks.Npm, "zod", "3.0.0")
	addStackPackage(t, db, beta, 0, stacks.Go, "example.com/net", "v0.1.0")
	addStackPackage(t, db, beta, 0, stacks.Other, "aaa", "1")
	addStackPackage(t, db, gamma, 0, stacks.Other, "redis", "7")

	page := list(t, st, cve.ListFilter{State: cve.FilterOpen}, false)
	s := page.Stack
	if s == nil {
		t.Fatal("Stack is nil at offset 0")
	}
	if s.Projects != 2 || s.Packages != 4 || s.NotScannedTotal != 4 {
		t.Errorf("Stack counts = %d projects, %d packages, %d not scanned; want 2, 4, 4",
			s.Projects, s.Packages, s.NotScannedTotal)
	}
	want := []cve.NotScanned{
		{ProjectID: alpha, Project: "alpha", Ecosystem: stacks.Npm, Name: "lodash", Reason: cve.ReasonUnknownVersion},
		{ProjectID: alpha, Project: "alpha", Ecosystem: stacks.Other, Name: "nginx", Reason: cve.ReasonOther},
		{ProjectID: beta, Project: "Beta", Ecosystem: stacks.Other, Name: "aaa", Reason: cve.ReasonOther},
		{ProjectID: gamma, Project: "gamma", Ecosystem: stacks.Other, Name: "redis", Reason: cve.ReasonOther},
	}
	if fmt.Sprint(s.NotScanned) != fmt.Sprint(want) {
		t.Errorf("NotScanned = %v\nwant %v", s.NotScanned, want)
	}

	// The note holds at most 50 entries; the total counts them all.
	delta := addProject(t, db, "delta")
	for i := range 60 {
		addStackPackage(t, db, delta, 0, stacks.Other, fmt.Sprintf("tool-%02d", i), "1")
	}
	s = list(t, st, cve.ListFilter{State: cve.FilterOpen}, false).Stack
	if len(s.NotScanned) != 50 || s.NotScannedTotal != 64 {
		t.Errorf("NotScanned holds %d of %d, want 50 of 64", len(s.NotScanned), s.NotScannedTotal)
	}
	if last := s.NotScanned[49]; last.Project != "delta" || last.Name != "tool-46" {
		t.Errorf("the 50th entry = %+v, want delta's tool-46", last)
	}

	// No stack at all gives zero counts and an empty list.
	_, empty := openStore(t)
	s = list(t, empty, cve.ListFilter{State: cve.FilterOpen}, false).Stack
	if s.Projects != 0 || s.Packages != 0 || s.NotScannedTotal != 0 || s.NotScanned == nil || len(s.NotScanned) != 0 {
		t.Errorf("an empty stack = %+v", s)
	}
}

// zeroWireFixture holds findings and briefings for the matching rules of
// ADR 0018 decision 9:
//
//	x (alpha): GHSA id, alias CVE-2026-1000, named by "older" and "newer"
//	y (beta):  CVE-2026-2000 as its advisory id, named by "tie-b" and "tie-a"
//	z (alpha): no CVE id
//	w (alpha): ignored, alias CVE-2026-1000
type zeroWireFixture struct {
	listFixture
	x, y, z, w int64
	fetched    time.Time
}

func newZeroWireFixture(t *testing.T) zeroWireFixture {
	t.Helper()
	db, st := openStore(t)
	f := zeroWireFixture{listFixture: listFixture{db: db, st: st, alpha: addProject(t, db, "alpha"), beta: addProject(t, db, "beta")}}
	f.s1 = insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, f.s1, t1, cve.Changes{Insert: []cve.NewFinding{
		newFinding(f.alpha, "x", "GHSA-0000-0000-000x", cve.High, "CVE-2026-1000", "PYSEC-2026-1"),
		newFinding(f.beta, "y", "CVE-2026-2000", cve.Medium),
		newFinding(f.alpha, "z", "GHSA-0000-0000-000z", cve.Low, "PYSEC-2026-2"),
		newFinding(f.alpha, "w", "GHSA-0000-0000-000w", cve.Low, "CVE-2026-1000"),
	}})
	f.x, f.y, f.z, f.w = findingID(t, db, "x"), findingID(t, db, "y"), findingID(t, db, "z"), findingID(t, db, "w")
	mustWrite(t, db, func(ctx context.Context) error {
		return st.SetIgnored(ctx, f.w, t1, "dev@example.com", "x")
	})
	f.fetched = t3
	mustWrite(t, db, func(ctx context.Context) error {
		return st.ReplaceBriefings(ctx, []cve.Briefing{
			{Slug: "older", Title: "Older briefing", ReviewedAt: t1, CVEs: []string{"CVE-2026-1000"}},
			{Slug: "newer", Title: "Newer briefing", ReviewedAt: t2, CVEs: []string{"CVE-2026-1000", "CVE-2026-9999"}},
			{Slug: "tie-b", Title: "Tie B", ReviewedAt: t2, CVEs: []string{"CVE-2026-2000"}},
			{Slug: "tie-a", Title: "Tie A", ReviewedAt: t2, CVEs: []string{"CVE-2026-2000"}},
			{Slug: "unmatched", Title: "Unmatched", ReviewedAt: t3, CVEs: []string{"CVE-2026-3000"}},
		}, f.fetched)
	})
	return f
}

// marks returns each finding's chip slug, or "-" for none.
func marks(page cve.ListPage) map[string]string {
	out := map[string]string{}
	for _, v := range page.Findings {
		out[v.Package] = "-"
		if v.ZeroWire != nil {
			out[v.Package] = v.ZeroWire.Slug
		}
	}
	return out
}

func TestListZeroWire(t *testing.T) {
	t.Parallel()
	f := newZeroWireFixture(t)

	page := list(t, f.st, cve.ListFilter{State: cve.FilterOpen}, true)
	if got, want := marks(page), map[string]string{"x": "newer", "y": "tie-a", "z": "-"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("chips = %v, want %v", got, want)
	}
	if page.Total != 3 || page.ZeroWireMatch != 2 || !equalTime(page.ZeroWireFetchedAt, f.fetched) {
		t.Errorf("Total %d, ZeroWireMatch %d, fetched %v; want 3, 2, %v",
			page.Total, page.ZeroWireMatch, page.ZeroWireFetchedAt, f.fetched)
	}
	x := page.Findings[0]
	if x.Package != "x" || x.ZeroWire.Title != "Newer briefing" || !x.ZeroWire.ReviewedAt.Equal(t2) ||
		x.ZeroWire.ReviewedAt.Location() != time.UTC {
		t.Errorf("the chip of x = %+v", x.ZeroWire)
	}

	// The filter keeps matching findings, once each.
	page = list(t, f.st, cve.ListFilter{State: cve.FilterOpen, ZeroWire: true}, true)
	if got := packages(page); !slices.Equal(got, []string{"x", "y"}) || page.Total != 2 || page.ZeroWireMatch != 2 {
		t.Errorf("in Zero Wire: %v, Total %d, match %d; want [x y], 2, 2", got, page.Total, page.ZeroWireMatch)
	}
	// The match count follows the state and project filters.
	for _, tc := range []struct {
		filter cve.ListFilter
		match  int
	}{
		{cve.ListFilter{State: cve.FilterIgnored}, 1},
		{cve.ListFilter{State: cve.FilterNew}, 2}, // s1 is the latest ok scan
		{cve.ListFilter{State: cve.FilterOpen, ProjectID: f.alpha}, 1},
		{cve.ListFilter{State: cve.FilterOpen, ProjectID: f.beta, ZeroWire: true}, 1},
	} {
		if got := list(t, f.st, tc.filter, true).ZeroWireMatch; got != tc.match {
			t.Errorf("%+v: ZeroWireMatch %d, want %d", tc.filter, got, tc.match)
		}
	}

	// Off: no chip, no match, no fetch time, and the filter is ignored.
	page = list(t, f.st, cve.ListFilter{State: cve.FilterOpen, ZeroWire: true}, false)
	if got := marks(page); fmt.Sprint(got) != fmt.Sprint(map[string]string{"x": "-", "y": "-", "z": "-"}) {
		t.Errorf("chips when off = %v", got)
	}
	if page.Total != 3 || page.ZeroWireMatch != 0 || page.ZeroWireFetchedAt != nil {
		t.Errorf("off: Total %d, match %d, fetched %v; want 3, 0, nil", page.Total, page.ZeroWireMatch, page.ZeroWireFetchedAt)
	}

	// No briefings: no fetch time.
	mustExec(t, f.db, "DELETE FROM zero_wire_briefings")
	page = list(t, f.st, cve.ListFilter{State: cve.FilterOpen}, true)
	if page.ZeroWireFetchedAt != nil || page.ZeroWireMatch != 0 || marks(page)["x"] != "-" {
		t.Errorf("no briefings: fetched %v, match %d", page.ZeroWireFetchedAt, page.ZeroWireMatch)
	}
}

func TestFindingByID(t *testing.T) {
	t.Parallel()
	f := newZeroWireFixture(t)

	v, found, err := f.st.FindingByID(t.Context(), f.x, true)
	if err != nil || !found {
		t.Fatalf("FindingByID(x) = %v, %v", found, err)
	}
	if v.ZeroWire == nil || v.ZeroWire.Slug != "newer" || v.Project != "alpha" || !v.New || !v.FirstSeenAt.Equal(t1) {
		t.Errorf("FindingByID(x) = %+v", v)
	}
	if v, _, _ := f.st.FindingByID(t.Context(), f.x, false); v.ZeroWire != nil {
		t.Errorf("FindingByID(x) off: chip %+v", v.ZeroWire)
	}
	if v, _, _ := f.st.FindingByID(t.Context(), f.w, true); v.New || v.State != cve.Ignored || v.ZeroWire == nil {
		t.Errorf("FindingByID(w) = %+v", v)
	}
	if _, found, err := f.st.FindingByID(t.Context(), f.w+100, true); err != nil || found {
		t.Errorf("FindingByID(unknown) = %v, %v; want not found", found, err)
	}

	// A later ok scan clears the New mark.
	s2 := insertScan(t, f.db, f.st, okRow(2, t2))
	apply(t, f.db, f.st, s2, t2, cve.Changes{Touch: []int64{f.x, f.y, f.z}})
	if v := mustFinding(t, f.st, f.x); v.New {
		t.Error("x is still New after a later scan")
	}

	// Inside a Write, reads see the Write's own changes.
	mustWrite(t, f.db, func(ctx context.Context) error {
		if err := f.st.SetIgnored(ctx, f.z, t3, "dev@example.com", "x"); err != nil {
			return err
		}
		v, _, err := f.st.FindingByID(ctx, f.z, true)
		if err != nil {
			return err
		}
		if v.State != cve.Ignored {
			return fmt.Errorf("FindingByID in the Write: state %s, want ignored", v.State)
		}
		page, err := f.st.List(ctx, cve.ListFilter{State: cve.FilterIgnored}, true)
		if err != nil {
			return err
		}
		if page.Total != 2 {
			return fmt.Errorf("List in the Write: Total %d, want 2", page.Total)
		}
		return nil
	})
}
