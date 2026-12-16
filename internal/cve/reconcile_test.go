package cve_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// scanID is the scan every Reconcile test runs as.
const scanID int64 = 42

// The package every Reconcile test finds advisories for, unless named.
const (
	testProject int64 = 7
	testPackage       = "left-pad-x"
)

func strPtr(s string) *string { return &s }

func entry(v string, guessed bool, source string) stacks.ScanPackage {
	return stacks.ScanPackage{ProjectID: testProject, Ecosystem: stacks.Npm, Name: testPackage, Version: v, Guessed: guessed, Source: source}
}

// baseMember is the one advisory of the default candidate.
func baseMember() cve.Member {
	return cve.Member{
		ID: "GHSA-a", Summary: "Flaw.", Aliases: []string{"CVE-2026-1111"},
		Score: 7.5, Scored: true, Fixed: []string{"1.2.0"}, Versions: []string{"1.0.0"},
	}
}

// candidate returns a candidate of the test package with members and
// entries, or the default entry when none is given.
func candidate(members []cve.Member, entries ...stacks.ScanPackage) cve.Candidate {
	if len(entries) == 0 {
		entries = []stacks.ScanPackage{entry("1.0.0", false, "package-lock.json")}
	}
	return cve.Candidate{ProjectID: testProject, Ecosystem: stacks.Npm, Package: testPackage, Members: members, Entries: entries}
}

// baseValues are the values the default candidate gives.
func baseValues() cve.FindingValues {
	return cve.FindingValues{
		AdvisoryID: "GHSA-a", Aliases: []string{"CVE-2026-1111"}, Summary: "Flaw.", Severity: cve.High,
		Installed: "1.0.0", Guessed: false, Source: "package-lock.json", Fixed: strPtr("1.2.0"),
	}
}

// storedRow returns a stored finding of the test package holding v.
func storedRow(id int64, state cve.State, v cve.FindingValues) cve.StoredFinding {
	s := cve.StoredFinding{
		ID: id, ProjectID: testProject, Ecosystem: stacks.Npm, Package: testPackage,
		AdvisoryID: v.AdvisoryID, Aliases: v.Aliases, Summary: v.Summary, Severity: v.Severity,
		Installed: v.Installed, Guessed: v.Guessed, Source: v.Source, Fixed: v.Fixed,
		State: state, NewScanID: 3, LastSeenScanID: 41,
	}
	return s
}

func fixedText(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// diffValues describes how got differs from want, or "" when equal.
func diffValues(got, want cve.FindingValues) string {
	var d []string
	if got.AdvisoryID != want.AdvisoryID {
		d = append(d, fmt.Sprintf("advisory %q, want %q", got.AdvisoryID, want.AdvisoryID))
	}
	if !slices.Equal(got.Aliases, want.Aliases) {
		d = append(d, fmt.Sprintf("aliases %q, want %q", got.Aliases, want.Aliases))
	}
	if got.Aliases == nil {
		d = append(d, "aliases nil, want a non-nil slice")
	}
	if got.Summary != want.Summary {
		d = append(d, fmt.Sprintf("summary %q, want %q", got.Summary, want.Summary))
	}
	if got.Severity != want.Severity {
		d = append(d, fmt.Sprintf("severity %q, want %q", got.Severity, want.Severity))
	}
	if got.Installed != want.Installed || got.Guessed != want.Guessed || got.Source != want.Source {
		d = append(d, fmt.Sprintf("installed %q %v %q, want %q %v %q",
			got.Installed, got.Guessed, got.Source, want.Installed, want.Guessed, want.Source))
	}
	if fixedText(got.Fixed) != fixedText(want.Fixed) {
		d = append(d, fmt.Sprintf("fixed %s, want %s", fixedText(got.Fixed), fixedText(want.Fixed)))
	}
	return strings.Join(d, "; ")
}

// newCounts is the New of a Changes with one project's counts.
func newCounts(project int64, counts map[cve.Severity]int) map[int64]map[cve.Severity]int {
	return map[int64]map[cve.Severity]int{project: counts}
}

func equalNew(a, b map[int64]map[cve.Severity]int) bool {
	return maps.EqualFunc(a, b, func(x, y map[cve.Severity]int) bool { return maps.Equal(x, y) })
}

func TestReconcileNewRow(t *testing.T) {
	c := cve.Reconcile(nil, []cve.Candidate{candidate([]cve.Member{baseMember()})}, scanID)
	if len(c.Insert) != 1 || len(c.Update) != 0 || len(c.Touch) != 0 || len(c.Resolve) != 0 {
		t.Fatalf("changes = %+v, want one insert", c)
	}
	in := c.Insert[0]
	if in.ProjectID != testProject || in.Ecosystem != stacks.Npm || in.Package != testPackage {
		t.Errorf("insert key = %d %s %s", in.ProjectID, in.Ecosystem, in.Package)
	}
	if d := diffValues(in.FindingValues, baseValues()); d != "" {
		t.Error(d)
	}
	if want := newCounts(testProject, map[cve.Severity]int{cve.High: 1}); !equalNew(c.New, want) {
		t.Errorf("New = %v, want %v", c.New, want)
	}
}

func TestReconcileStates(t *testing.T) {
	changed := baseValues()
	changed.Summary = "Old."
	oldAliases := baseValues()
	oldAliases.Aliases = []string{"CVE-2026-0000"}
	with := func(f func(*cve.FindingValues)) cve.FindingValues {
		v := baseValues()
		f(&v)
		return v
	}
	noFix := baseValues()
	noFix.Fixed = nil
	noFixMember := baseMember()
	noFixMember.Fixed = nil
	type want struct {
		touch     []int64
		update    *cve.FindingUpdate
		resolve   []int64
		insert    int
		newCounts map[int64]map[cve.Severity]int
	}
	type stateCase struct {
		name   string
		stored []cve.StoredFinding
		found  []cve.Candidate
		want   want
	}
	// refreshed is a case where an open row holding old is found with
	// member m: one field changes, so the row is updated, and its CVEs are
	// not replaced.
	refreshed := func(name string, old cve.FindingValues, m cve.Member, values cve.FindingValues) stateCase {
		return stateCase{name, []cve.StoredFinding{storedRow(5, cve.Open, old)}, []cve.Candidate{candidate([]cve.Member{m})},
			want{update: &cve.FindingUpdate{ID: 5, FindingValues: values, State: cve.Open, NewScanID: 3}}}
	}
	cases := []stateCase{
		{"found while open, values equal: touch only",
			[]cve.StoredFinding{storedRow(5, cve.Open, baseValues())},
			[]cve.Candidate{candidate([]cve.Member{baseMember()})},
			want{touch: []int64{5}}},
		{"found while open, a value changed: update",
			[]cve.StoredFinding{storedRow(5, cve.Open, changed)},
			[]cve.Candidate{candidate([]cve.Member{baseMember()})},
			want{update: &cve.FindingUpdate{ID: 5, FindingValues: baseValues(), State: cve.Open, NewScanID: 3}}},
		{"found while open, aliases changed: update and replace CVEs",
			[]cve.StoredFinding{storedRow(5, cve.Open, oldAliases)},
			[]cve.Candidate{candidate([]cve.Member{baseMember()})},
			want{update: &cve.FindingUpdate{ID: 5, FindingValues: baseValues(), State: cve.Open, NewScanID: 3, ReplaceCVEs: true}}},
		{"found while resolved: reopened and New",
			[]cve.StoredFinding{storedRow(5, cve.Resolved, baseValues())},
			[]cve.Candidate{candidate([]cve.Member{baseMember()})},
			want{
				update:    &cve.FindingUpdate{ID: 5, FindingValues: baseValues(), State: cve.Open, NewScanID: scanID, ClearResolved: true},
				newCounts: newCounts(testProject, map[cve.Severity]int{cve.High: 1}),
			}},
		{"found while ignored, values equal: stays ignored, touched",
			[]cve.StoredFinding{storedRow(5, cve.Ignored, baseValues())},
			[]cve.Candidate{candidate([]cve.Member{baseMember()})},
			want{touch: []int64{5}}},
		{"found while ignored, a value changed: stays ignored, not New",
			[]cve.StoredFinding{storedRow(5, cve.Ignored, changed)},
			[]cve.Candidate{candidate([]cve.Member{baseMember()})},
			want{update: &cve.FindingUpdate{ID: 5, FindingValues: baseValues(), State: cve.Ignored, NewScanID: 3}}},
		refreshed("severity changed: update", with(func(v *cve.FindingValues) { v.Severity = cve.Low }), baseMember(), baseValues()),
		refreshed("installed changed: update", with(func(v *cve.FindingValues) { v.Installed = "0.9.0" }), baseMember(), baseValues()),
		refreshed("guessed changed: update", with(func(v *cve.FindingValues) { v.Guessed = true }), baseMember(), baseValues()),
		refreshed("source changed: update", with(func(v *cve.FindingValues) { v.Source = "yarn.lock" }), baseMember(), baseValues()),
		refreshed("fixed nil to set: update", noFix, baseMember(), baseValues()),
		refreshed("fixed set to nil: update", baseValues(), noFixMember, noFix),
		{"open not found: resolved",
			[]cve.StoredFinding{storedRow(5, cve.Open, baseValues())}, nil,
			want{resolve: []int64{5}}},
		{"ignored not found: nothing",
			[]cve.StoredFinding{storedRow(5, cve.Ignored, baseValues())}, nil,
			want{}},
		{"resolved not found: nothing",
			[]cve.StoredFinding{storedRow(5, cve.Resolved, baseValues())}, nil,
			want{}},
		{"another package's row is not matched",
			[]cve.StoredFinding{func() cve.StoredFinding { s := storedRow(5, cve.Open, baseValues()); s.Package = "other-pkg"; return s }()},
			[]cve.Candidate{candidate([]cve.Member{baseMember()})},
			want{resolve: []int64{5}, insert: 1, newCounts: newCounts(testProject, map[cve.Severity]int{cve.High: 1})}},
		{"another project's row is not matched",
			[]cve.StoredFinding{func() cve.StoredFinding { s := storedRow(5, cve.Open, baseValues()); s.ProjectID = 8; return s }()},
			[]cve.Candidate{candidate([]cve.Member{baseMember()})},
			want{resolve: []int64{5}, insert: 1, newCounts: newCounts(testProject, map[cve.Severity]int{cve.High: 1})}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := cve.Reconcile(tc.stored, tc.found, scanID)
			if !slices.Equal(c.Touch, tc.want.touch) {
				t.Errorf("Touch = %v, want %v", c.Touch, tc.want.touch)
			}
			if !slices.Equal(c.Resolve, tc.want.resolve) {
				t.Errorf("Resolve = %v, want %v", c.Resolve, tc.want.resolve)
			}
			if len(c.Insert) != tc.want.insert {
				t.Errorf("Insert = %d rows, want %d", len(c.Insert), tc.want.insert)
			}
			wantNew := tc.want.newCounts
			if wantNew == nil {
				wantNew = map[int64]map[cve.Severity]int{}
			}
			if c.New == nil || !equalNew(c.New, wantNew) {
				t.Errorf("New = %v, want %v", c.New, wantNew)
			}
			if tc.want.update == nil {
				if len(c.Update) != 0 {
					t.Errorf("Update = %+v, want none", c.Update)
				}
				return
			}
			if len(c.Update) != 1 {
				t.Fatalf("Update = %+v, want one", c.Update)
			}
			got, w := c.Update[0], *tc.want.update
			if got.ID != w.ID || got.State != w.State || got.NewScanID != w.NewScanID ||
				got.ClearResolved != w.ClearResolved || got.ReplaceCVEs != w.ReplaceCVEs {
				t.Errorf("update = id %d %s new %d clear %v cves %v; want id %d %s new %d clear %v cves %v",
					got.ID, got.State, got.NewScanID, got.ClearResolved, got.ReplaceCVEs,
					w.ID, w.State, w.NewScanID, w.ClearResolved, w.ReplaceCVEs)
			}
			if d := diffValues(got.FindingValues, w.FindingValues); d != "" {
				t.Error(d)
			}
		})
	}
}

func TestReconcileKeepsIdentityAcrossNewRecord(t *testing.T) {
	goC := cve.Member{ID: "GO-c", Summary: "Go flaw.", Score: 5, Scored: true, Versions: []string{"1.0.0"}}
	ghsaX := cve.Member{ID: "GHSA-x", Summary: "GHSA flaw.", Aliases: []string{"GO-c", "CVE-2026-1111"}, Score: 5, Scored: true, Versions: []string{"1.0.0"}}
	goCValues := cve.FindingValues{
		AdvisoryID: "GO-c", Aliases: []string{}, Summary: "Go flaw.", Severity: cve.Medium,
		Installed: "1.0.0", Source: "package-lock.json",
	}

	t.Run("a new record listing the stored id continues the row", func(t *testing.T) {
		stored := []cve.StoredFinding{storedRow(5, cve.Open, goCValues)}
		c := cve.Reconcile(stored, []cve.Candidate{candidate([]cve.Member{ghsaX, goC})}, scanID)
		if len(c.Insert) != 0 || len(c.Resolve) != 0 || len(c.New) != 0 {
			t.Fatalf("changes = %+v, want the row continued and not New", c)
		}
		if len(c.Update) != 1 || c.Update[0].ID != 5 {
			t.Fatalf("Update = %+v, want row 5", c.Update)
		}
		u := c.Update[0]
		want := goCValues
		want.Aliases = []string{"GHSA-x", "CVE-2026-1111"}
		if d := diffValues(u.FindingValues, want); d != "" {
			t.Error(d)
		}
		if u.State != cve.Open || u.NewScanID != 3 || u.ClearResolved || !u.ReplaceCVEs {
			t.Errorf("update = %+v, want open, new scan 3, CVEs replaced", u)
		}
	})

	t.Run("two rows matched: the ignored one continues, the other resolves", func(t *testing.T) {
		ghsaValues := goCValues
		ghsaValues.AdvisoryID = "GHSA-x"
		stored := []cve.StoredFinding{storedRow(5, cve.Open, ghsaValues), storedRow(9, cve.Ignored, goCValues)}
		c := cve.Reconcile(stored, []cve.Candidate{candidate([]cve.Member{ghsaX, goC})}, scanID)
		if len(c.Insert) != 0 || len(c.New) != 0 {
			t.Fatalf("changes = %+v, want no insert and nothing New", c)
		}
		if !slices.Equal(c.Resolve, []int64{5}) {
			t.Errorf("Resolve = %v, want [5]", c.Resolve)
		}
		if len(c.Update) != 1 || c.Update[0].ID != 9 || c.Update[0].State != cve.Ignored || c.Update[0].AdvisoryID != "GO-c" {
			t.Errorf("Update = %+v, want row 9 continued, ignored, GO-c", c.Update)
		}
	})

	t.Run("two open rows matched: the lowest id continues", func(t *testing.T) {
		ghsaValues := goCValues
		ghsaValues.AdvisoryID = "GHSA-x"
		stored := []cve.StoredFinding{storedRow(9, cve.Open, ghsaValues), storedRow(5, cve.Open, goCValues)}
		c := cve.Reconcile(stored, []cve.Candidate{candidate([]cve.Member{ghsaX, goC})}, scanID)
		if !slices.Equal(c.Resolve, []int64{9}) {
			t.Errorf("Resolve = %v, want [9]", c.Resolve)
		}
		if len(c.Update) != 1 || c.Update[0].ID != 5 {
			t.Errorf("Update = %+v, want row 5 continued", c.Update)
		}
	})

	t.Run("a matched row not continued and not open is left alone", func(t *testing.T) {
		ghsaValues := goCValues
		ghsaValues.AdvisoryID = "GHSA-x"
		for _, state := range []cve.State{cve.Resolved, cve.Ignored} {
			t.Run(string(state), func(t *testing.T) {
				// Row 3 is ignored, so it continues before row 9 in
				// either state.
				stored := []cve.StoredFinding{storedRow(9, state, ghsaValues), storedRow(3, cve.Ignored, goCValues)}
				c := cve.Reconcile(stored, []cve.Candidate{candidate([]cve.Member{ghsaX, goC})}, scanID)
				if len(c.Update) != 1 || c.Update[0].ID != 3 {
					t.Errorf("Update = %+v, want row 3 only", c.Update)
				}
				if slices.Contains(c.Touch, 9) || slices.Contains(c.Resolve, 9) || len(c.Insert) != 0 || len(c.New) != 0 {
					t.Errorf("changes = %+v, want nothing for row 9", c)
				}
			})
		}
	})

	t.Run("a resolved and an open row matched: the lowest id reopens, the other resolves", func(t *testing.T) {
		ghsaValues := goCValues
		ghsaValues.AdvisoryID = "GHSA-x"
		stored := []cve.StoredFinding{storedRow(9, cve.Open, ghsaValues), storedRow(5, cve.Resolved, goCValues)}
		c := cve.Reconcile(stored, []cve.Candidate{candidate([]cve.Member{ghsaX, goC})}, scanID)
		if !slices.Equal(c.Resolve, []int64{9}) {
			t.Errorf("Resolve = %v, want [9]", c.Resolve)
		}
		if len(c.Update) != 1 || c.Update[0].ID != 5 || c.Update[0].State != cve.Open ||
			c.Update[0].NewScanID != scanID || !c.Update[0].ClearResolved {
			t.Errorf("Update = %+v, want row 5 reopened in this scan", c.Update)
		}
		if want := newCounts(testProject, map[cve.Severity]int{cve.Medium: 1}); !equalNew(c.New, want) {
			t.Errorf("New = %v, want %v", c.New, want)
		}
	})

	t.Run("a withdrawn representative still listed as an alias continues", func(t *testing.T) {
		stored := []cve.StoredFinding{storedRow(5, cve.Open, goCValues)}
		c := cve.Reconcile(stored, []cve.Candidate{candidate([]cve.Member{ghsaX})}, scanID)
		if len(c.Insert) != 0 || len(c.Resolve) != 0 || len(c.New) != 0 {
			t.Fatalf("changes = %+v, want the row continued", c)
		}
		if len(c.Update) != 1 || c.Update[0].ID != 5 {
			t.Fatalf("Update = %+v, want row 5", c.Update)
		}
		// GHSA-x is the representative: its summary and its aliases
		// without the finding's own id (ADR 0020 decision 9).
		want := goCValues
		want.Aliases = []string{"CVE-2026-1111"}
		want.Summary = "GHSA flaw."
		if d := diffValues(c.Update[0].FindingValues, want); d != "" {
			t.Error(d)
		}
	})

	t.Run("a withdrawn representative not listed: old resolves, new is New", func(t *testing.T) {
		stored := []cve.StoredFinding{storedRow(5, cve.Open, goCValues)}
		lone := cve.Member{ID: "GHSA-y", Summary: "Other.", Score: 9.8, Scored: true, Versions: []string{"1.0.0"}}
		c := cve.Reconcile(stored, []cve.Candidate{candidate([]cve.Member{lone})}, scanID)
		if !slices.Equal(c.Resolve, []int64{5}) {
			t.Errorf("Resolve = %v, want [5]", c.Resolve)
		}
		if len(c.Insert) != 1 || c.Insert[0].AdvisoryID != "GHSA-y" {
			t.Errorf("Insert = %+v, want GHSA-y", c.Insert)
		}
		if want := newCounts(testProject, map[cve.Severity]int{cve.Critical: 1}); !equalNew(c.New, want) {
			t.Errorf("New = %v, want %v", c.New, want)
		}
	})
}

// insertOne reconciles one candidate of members and entries against no
// stored rows and returns the one inserted finding's values.
func insertOne(t *testing.T, members []cve.Member, entries ...stacks.ScanPackage) cve.FindingValues {
	t.Helper()
	c := cve.Reconcile(nil, []cve.Candidate{candidate(members, entries...)}, scanID)
	if len(c.Insert) != 1 {
		t.Fatalf("Insert = %+v, want one row", c.Insert)
	}
	return c.Insert[0].FindingValues
}

func TestReconcileNewRowID(t *testing.T) {
	m := func(id string, aliases ...string) cve.Member {
		return cve.Member{ID: id, Aliases: aliases, Versions: []string{"1.0.0"}}
	}
	cases := []struct {
		name    string
		members []cve.Member
		want    string
	}{
		{"GHSA- first", []cve.Member{m("PYSEC-1", "CVE-1"), m("GHSA-z", "CVE-1"), m("GO-1", "CVE-1")}, "GHSA-z"},
		{"lowest GHSA- by bytes", []cve.Member{m("GHSA-z", "CVE-1"), m("GHSA-b", "CVE-1")}, "GHSA-b"},
		{"else byte order", []cve.Member{m("PYSEC-1", "CVE-1"), m("GO-2", "CVE-1")}, "GO-2"},
		{"never an alias-only id", []cve.Member{m("PYSEC-1", "AAA-0", "GHSA-q")}, "PYSEC-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := insertOne(t, tc.members).AdvisoryID; got != tc.want {
				t.Errorf("advisory id = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReconcileInstalledPick(t *testing.T) {
	member := func(versions ...string) []cve.Member {
		return []cve.Member{{ID: "GHSA-a", Versions: versions}}
	}
	cases := []struct {
		name    string
		entries []stacks.ScanPackage
		want    stacks.ScanPackage
	}{
		{"not guessed first, then lowest version",
			[]stacks.ScanPackage{entry("1.0", true, "a.lock"), entry("3.0", false, "z.lock"), entry("1.10", false, "b.lock"), entry("1.9", false, "c.lock")},
			entry("1.9", false, "c.lock")},
		{"all guessed: lowest version",
			[]stacks.ScanPackage{entry("2.0", true, "a.lock"), entry("1.5", true, "b.lock")},
			entry("1.5", true, "b.lock")},
		{"equal versions: bytes",
			[]stacks.ScanPackage{entry("v1.0", false, "a.lock"), entry("1.0", false, "b.lock")},
			entry("1.0", false, "b.lock")},
		{"same version: source",
			[]stacks.ScanPackage{entry("1.0", false, "x.lock"), entry("1.0", false, stacks.SourceByHand)},
			entry("1.0", false, stacks.SourceByHand)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var versions []string
			for _, e := range tc.entries {
				versions = append(versions, e.Version)
			}
			v := insertOne(t, member(versions...), tc.entries...)
			if v.Installed != tc.want.Version || v.Guessed != tc.want.Guessed || v.Source != tc.want.Source {
				t.Errorf("picked %q %v %q, want %q %v %q", v.Installed, v.Guessed, v.Source, tc.want.Version, tc.want.Guessed, tc.want.Source)
			}
		})
	}
}

func TestReconcileFixed(t *testing.T) {
	cases := []struct {
		name  string
		fixed [][]string
		want  *string
	}{
		{"lowest greater than installed", [][]string{{"0.9", "2.0", "1.5"}}, strPtr("1.5")},
		{"across members", [][]string{{"3.0"}, {"1.1"}}, strPtr("1.1")},
		{"equal to installed is not a fix", [][]string{{"1.0.0", "1.0"}}, nil},
		{"none greater", [][]string{{"0.5"}}, nil},
		{"no events", [][]string{nil}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var members []cve.Member
			for i, f := range tc.fixed {
				members = append(members, cve.Member{ID: fmt.Sprintf("GHSA-%d", i), Aliases: []string{"CVE-1"}, Fixed: f, Versions: []string{"1.0.0"}})
			}
			if got := insertOne(t, members).Fixed; fixedText(got) != fixedText(tc.want) {
				t.Errorf("fixed = %s, want %s", fixedText(got), fixedText(tc.want))
			}
		})
	}
}

func TestReconcileSeverity(t *testing.T) {
	scored := func(id string, s float64) cve.Member {
		return cve.Member{ID: id, Aliases: []string{"CVE-1"}, Score: s, Scored: true, Versions: []string{"1.0.0"}}
	}
	unscored := cve.Member{ID: "GO-u", Aliases: []string{"CVE-1"}, Versions: []string{"1.0.0"}}
	cases := []struct {
		name    string
		members []cve.Member
		want    cve.Severity
	}{
		{"highest band", []cve.Member{scored("GHSA-a", 5.0), scored("GHSA-b", 9.5)}, cve.Critical},
		{"an unscored member is not medium", []cve.Member{scored("GHSA-a", 3.0), unscored}, cve.Low},
		{"none scored is medium", []cve.Member{unscored}, cve.Medium},
		{"a zero score counts", []cve.Member{scored("GHSA-a", 0)}, cve.Low},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := insertOne(t, tc.members).Severity; got != tc.want {
				t.Errorf("severity = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReconcileAliases(t *testing.T) {
	t.Run("order", func(t *testing.T) {
		members := []cve.Member{
			{ID: "PYSEC-b", Aliases: []string{"CVE-1", "PYSEC-x"}, Versions: []string{"1.0.0"}},
			{ID: "GO-c", Aliases: []string{"GHSA-a"}, Versions: []string{"1.0.0"}},
			{ID: "GHSA-a", Aliases: []string{"CVE-2", "CVE-1"}, Versions: []string{"1.0.0"}},
		}
		v := insertOne(t, members)
		want := []string{"CVE-2", "CVE-1", "GO-c", "PYSEC-b", "PYSEC-x"}
		if v.AdvisoryID != "GHSA-a" || !slices.Equal(v.Aliases, want) {
			t.Errorf("advisory %q aliases %q, want GHSA-a %q", v.AdvisoryID, v.Aliases, want)
		}
	})
	t.Run("first 100", func(t *testing.T) {
		var a, b []string
		for i := range 60 {
			a = append(a, fmt.Sprintf("A-%02d", i))
			b = append(b, fmt.Sprintf("B-%02d", i))
		}
		a = append(a, "SHARED")
		b = append(b, "SHARED")
		members := []cve.Member{
			{ID: "GHSA-a", Aliases: a, Versions: []string{"1.0.0"}},
			{ID: "PYSEC-b", Aliases: b, Versions: []string{"1.0.0"}},
		}
		v := insertOne(t, members)
		want := append(append(append([]string{}, a...), "PYSEC-b"), b[:38]...)
		if len(v.Aliases) != 100 || !slices.Equal(v.Aliases, want) {
			t.Errorf("aliases (%d) = %q, want %q", len(v.Aliases), v.Aliases, want)
		}
	})
	t.Run("no aliases is an empty slice", func(t *testing.T) {
		v := insertOne(t, []cve.Member{{ID: "GHSA-a", Versions: []string{"1.0.0"}}})
		if v.Aliases == nil || len(v.Aliases) != 0 {
			t.Errorf("aliases = %#v, want []string{}", v.Aliases)
		}
	})
}

func TestReconcileSummary(t *testing.T) {
	m := func(id, summary string) cve.Member {
		return cve.Member{ID: id, Summary: summary, Aliases: []string{"CVE-1"}, Versions: []string{"1.0.0"}}
	}
	cases := []struct {
		name    string
		members []cve.Member
		want    string
	}{
		{"the representative's", []cve.Member{m("PYSEC-a", "from a"), m("GHSA-r", "from r")}, "from r"},
		{"else the first non-empty by id", []cve.Member{m("PYSEC-a", "from a"), m("GHSA-r", ""), m("GO-b", "from b")}, "from b"},
		{"none", []cve.Member{m("GHSA-r", "")}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := insertOne(t, tc.members).Summary; got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReconcileNewCountsPerProject(t *testing.T) {
	c8 := candidate([]cve.Member{{ID: "GHSA-z", Score: 9.9, Scored: true, Versions: []string{"1.0.0"}}})
	c8.ProjectID = 8
	low := candidate([]cve.Member{{ID: "GHSA-l", Score: 1, Scored: true, Versions: []string{"1.0.0"}}})
	low.Package = "other-pkg"
	stored := []cve.StoredFinding{storedRow(5, cve.Resolved, baseValues())}
	c := cve.Reconcile(stored, []cve.Candidate{candidate([]cve.Member{baseMember()}), low, c8}, scanID)
	want := map[int64]map[cve.Severity]int{
		testProject: {cve.High: 1, cve.Low: 1},
		8:           {cve.Critical: 1},
	}
	if !equalNew(c.New, want) {
		t.Errorf("New = %v, want %v", c.New, want)
	}
}

// BenchmarkReconcile reconciles 50,000 stored findings against 50,000
// found ones, half of them the same: 25,000 continued, 25,000 inserted and
// 25,000 resolved.
func BenchmarkReconcile(b *testing.B) {
	const n = 50_000
	stored := make([]cve.StoredFinding, 0, n)
	for i := range n {
		v := baseValues()
		v.AdvisoryID = fmt.Sprintf("GHSA-%06d", i)
		s := storedRow(int64(i+1), cve.Open, v)
		s.Package = fmt.Sprintf("pkg-%d", i%1000)
		stored = append(stored, s)
	}
	found := make([]cve.Candidate, 0, n)
	for i := n / 2; i < n+n/2; i++ {
		m := baseMember()
		m.ID = fmt.Sprintf("GHSA-%06d", i)
		c := candidate([]cve.Member{m})
		c.Package = fmt.Sprintf("pkg-%d", i%1000)
		found = append(found, c)
	}
	b.ResetTimer()
	for b.Loop() {
		c := cve.Reconcile(stored, found, scanID)
		if len(c.Touch) != n/2 || len(c.Insert) != n/2 || len(c.Resolve) != n/2 {
			b.Fatalf("touch %d insert %d resolve %d", len(c.Touch), len(c.Insert), len(c.Resolve))
		}
	}
}
