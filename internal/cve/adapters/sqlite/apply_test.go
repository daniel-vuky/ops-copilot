package sqlite

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// insertColumns is the number of values each inserted finding binds.
const insertColumns = 15

func TestApplyInsertsInStatementsOf100(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))

	ins := make([]cve.NewFinding, 250)
	for i := range ins {
		ins[i] = newFinding(p, fmt.Sprintf("pkg-%03d", i), fmt.Sprintf("GHSA-0000-0000-%04d", i), cve.High,
			fmt.Sprintf("CVE-2026-%05d", i))
	}
	got := record(st)
	apply(t, db, st, s1, t1, cve.Changes{
		Insert: ins,
		New:    map[int64]map[cve.Severity]int{p: {cve.High: 240, cve.Low: 10}},
	})

	assertRows(t, "finding inserts", withPrefix(*got, "INSERT INTO cve_findings"), 0, insertColumns, 3)
	assertRows(t, "finding_cves inserts", withPrefix(*got, "INSERT INTO finding_cves"), 0, 2, 3)
	if n := len(withPrefix(*got, "DELETE FROM finding_cves")); n != 0 {
		t.Errorf("%d finding_cves deletes for inserted rows, want 0", n)
	}
	if n := queryInt(t, db, `SELECT count(*) FROM cve_findings WHERE state = 'open' AND first_seen_at = ?
		AND updated_at = ? AND new_scan_id = ? AND last_seen_scan_id = ? AND resolved_at IS NULL`,
		t1, t1, s1, s1); n != 250 {
		t.Errorf("%d open rows first seen in scan 1, want 250", n)
	}
	if n := queryInt(t, db, "SELECT count(*) FROM finding_cves"); n != 250 {
		t.Errorf("%d finding_cves rows, want 250", n)
	}
	id := findingID(t, db, "pkg-123")
	if got := findingCVEs(t, db, id); !slices.Equal(got, []string{"CVE-2026-00123"}) {
		t.Errorf("finding_cves of pkg-123 = %v", got)
	}
	if n := queryInt(t, db, "SELECT new_count FROM cve_scans WHERE id = ?", s1); n != 250 {
		t.Errorf("new_count = %d, want 250", n)
	}
	if n := queryInt(t, db, "SELECT resolved_count FROM cve_scans WHERE id = ?", s1); n != 0 {
		t.Errorf("resolved_count = %d, want 0", n)
	}
}

func TestApplyTouchesInStatementsOf100(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	ins := make([]cve.NewFinding, 250)
	for i := range ins {
		ins[i] = newFinding(p, fmt.Sprintf("pkg-%03d", i), fmt.Sprintf("GHSA-0000-0000-%04d", i), cve.Medium)
	}
	apply(t, db, st, s1, t1, cve.Changes{Insert: ins})

	var ids []int64
	mustWrite(t, db, func(ctx context.Context) error {
		stored, err := st.StoredFindings(ctx)
		for _, s := range stored {
			ids = append(ids, s.ID)
		}
		return err
	})
	s2 := insertScan(t, db, st, okRow(2, t2))
	got := record(st)
	apply(t, db, st, s2, t2, cve.Changes{Touch: ids})

	assertRows(t, "touches", withPrefix(*got, "UPDATE cve_findings SET last_seen_scan_id"), 1, 1, 3)
	if n := len(withPrefix(*got, "UPDATE cve_findings SET aliases")); n != 0 {
		t.Errorf("%d single-row updates for touches, want 0", n)
	}
	if n := queryInt(t, db, `SELECT count(*) FROM cve_findings WHERE last_seen_scan_id = ? AND new_scan_id = ?
		AND first_seen_at = ? AND updated_at = ? AND state = 'open'`, s2, s1, t1, t1); n != 250 {
		t.Errorf("%d rows touched by scan 2 with their other columns kept, want 250", n)
	}
	if n := queryInt(t, db, "SELECT new_count + resolved_count FROM cve_scans WHERE id = ?", s2); n != 0 {
		t.Errorf("scan 2 counts sum to %d, want 0", n)
	}

	// A touch of a row that does not exist fails.
	s3 := insertScan(t, db, st, okRow(3, t3))
	err := db.Write(t.Context(), func(ctx context.Context) error {
		return st.Apply(ctx, s3, t3, cve.Changes{Touch: append(slices.Clone(ids), ids[len(ids)-1]+1000),
			New: map[int64]map[cve.Severity]int{}})
	})
	if err == nil {
		t.Error("Apply touching an unknown row succeeded")
	}
}

func TestApplyResolvesWithOneStatement(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	ins := make([]cve.NewFinding, 250)
	for i := range ins {
		ins[i] = newFinding(p, fmt.Sprintf("pkg-%03d", i), fmt.Sprintf("GHSA-0000-0000-%04d", i), cve.Medium)
	}
	ins = append(ins, newFinding(p, "kept", "GHSA-1111-1111-1111", cve.Low),
		newFinding(p, "ignored", "GHSA-2222-2222-2222", cve.Low))
	apply(t, db, st, s1, t1, cve.Changes{Insert: ins})
	ignored := findingID(t, db, "ignored")
	mustWrite(t, db, func(ctx context.Context) error {
		return st.SetIgnored(ctx, ignored, t1, "dev@example.com", "x")
	})

	var resolve []int64
	for i := range 250 {
		resolve = append(resolve, findingID(t, db, fmt.Sprintf("pkg-%03d", i)))
	}
	s2 := insertScan(t, db, st, okRow(2, t2))
	got := record(st)
	apply(t, db, st, s2, t2, cve.Changes{Touch: []int64{findingID(t, db, "kept")}, Resolve: resolve})

	if n := len(withPrefix(*got, resolveSQL)); n != 1 {
		t.Errorf("%d resolve statements, want 1", n)
	}
	if n := queryInt(t, db, `SELECT count(*) FROM cve_findings WHERE state = 'resolved' AND resolved_at = ?
		AND updated_at = ? AND last_seen_scan_id = ?`, t2, t2, s1); n != 250 {
		t.Errorf("%d rows resolved at scan 2's time, want 250", n)
	}
	if v := mustFinding(t, st, ignored); v.State != cve.Ignored || v.ResolvedAt != nil || v.LastSeenScanID != s1 {
		t.Errorf("an ignored row not found changed: %+v", v.StoredFinding)
	}
	if v := mustFinding(t, st, findingID(t, db, "kept")); v.State != cve.Open {
		t.Errorf("a touched row is %s, want open", v.State)
	}
	if n := queryInt(t, db, "SELECT resolved_count FROM cve_scans WHERE id = ?", s2); n != 250 {
		t.Errorf("resolved_count = %d, want 250", n)
	}
}

func TestApplyFailsWhenTheResolvedCountDiffers(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, s1, t1, cve.Changes{Insert: []cve.NewFinding{
		newFinding(p, "a", "GHSA-0000-0000-000a", cve.High),
		newFinding(p, "b", "GHSA-0000-0000-000b", cve.High),
	}})
	a, b := findingID(t, db, "a"), findingID(t, db, "b")
	s2 := insertScan(t, db, st, okRow(2, t2))

	for name, c := range map[string]cve.Changes{
		"one open row not listed": {Touch: []int64{a}},
		"one row listed too many": {Resolve: []int64{a, b, b + 1}},
		"a found row also listed": {Touch: []int64{a}, Resolve: []int64{a, b}},
	} {
		c.New = map[int64]map[cve.Severity]int{}
		err := db.Write(t.Context(), func(ctx context.Context) error { return st.Apply(ctx, s2, t2, c) })
		if err == nil {
			t.Errorf("%s: Apply succeeded", name)
		}
	}
	if n := queryInt(t, db, "SELECT count(*) FROM cve_findings WHERE state = 'open' AND last_seen_scan_id = ?", s1); n != 2 {
		t.Errorf("a failed Apply left %d of 2 rows as they were", n)
	}
	if n := queryInt(t, db, "SELECT new_count + resolved_count FROM cve_scans WHERE id = ?", s2); n != 0 {
		t.Error("a failed Apply set the scan's counts")
	}
}

func TestApplyUpdates(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, s1, t1, cve.Changes{Insert: []cve.NewFinding{
		newFinding(p, "a", "GHSA-0000-0000-000a", cve.High, "CVE-2026-0001"),
		newFinding(p, "b", "GHSA-0000-0000-000b", cve.High, "CVE-2026-0002"),
		newFinding(p, "c", "GHSA-0000-0000-000c", cve.High, "CVE-2026-0003"),
	}})
	a, b, c := findingID(t, db, "a"), findingID(t, db, "b"), findingID(t, db, "c")
	s2 := insertScan(t, db, st, okRow(2, t2))
	apply(t, db, st, s2, t2, cve.Changes{Touch: []int64{a, c}, Resolve: []int64{b}})

	fixed := "1.2.0"
	s3 := insertScan(t, db, st, okRow(3, t3))
	got := record(st)
	apply(t, db, st, s3, t3, cve.Changes{
		Update: []cve.FindingUpdate{
			{ // refreshed values and new aliases: finding_cves replaced
				ID: a, State: cve.Open, NewScanID: s1, ReplaceCVEs: true,
				FindingValues: cve.FindingValues{
					AdvisoryID: "GHSA-0000-0000-000a", Aliases: []string{"cve-2026-0009", "PYSEC-2026-1"},
					Summary: "New summary", Severity: cve.Critical, Installed: "1.1.0", Guessed: true,
					Source: "package.json", Fixed: &fixed,
				},
			},
			{ // reopened from resolved: finding_cves left alone
				ID: b, State: cve.Open, NewScanID: s3, ClearResolved: true,
				FindingValues: cve.FindingValues{
					AdvisoryID: "GHSA-0000-0000-000b", Aliases: []string{"CVE-2026-0002"},
					Summary: "Invented flaw in b", Severity: cve.Low, Installed: "1.0.0", Source: "package-lock.json",
				},
			},
		},
		Touch: []int64{c},
		New:   map[int64]map[cve.Severity]int{p: {cve.Low: 1}},
	})

	if n := len(withPrefix(*got, "UPDATE cve_findings SET aliases")); n != 2 {
		t.Errorf("%d single-row updates, want 2", n)
	}
	assertRows(t, "finding_cves deletes", withPrefix(*got, "DELETE FROM finding_cves"), 0, 1, 1)
	va := mustFinding(t, st, a)
	wantA := cve.StoredFinding{
		ID: a, ProjectID: p, Ecosystem: stacks.Npm, Package: "a", AdvisoryID: "GHSA-0000-0000-000a",
		Aliases: []string{"cve-2026-0009", "PYSEC-2026-1"}, Summary: "New summary", Severity: cve.Critical,
		Installed: "1.1.0", Guessed: true, Source: "package.json", Fixed: &fixed, State: cve.Open,
		NewScanID: s1, LastSeenScanID: s3,
	}
	if storedString(va.StoredFinding) != storedString(wantA) || !va.FirstSeenAt.Equal(t1) {
		t.Errorf("updated row a = %s, first seen %v\nwant %s", storedString(va.StoredFinding), va.FirstSeenAt,
			storedString(wantA))
	}
	if got := findingCVEs(t, db, a); !slices.Equal(got, []string{"CVE-2026-0009"}) {
		t.Errorf("finding_cves of a = %v, want [CVE-2026-0009]", got)
	}
	vb := mustFinding(t, st, b)
	if vb.State != cve.Open || vb.ResolvedAt != nil || vb.NewScanID != s3 || vb.LastSeenScanID != s3 ||
		vb.Severity != cve.Low || !vb.FirstSeenAt.Equal(t1) {
		t.Errorf("reopened row b = %+v", vb)
	}
	if got := findingCVEs(t, db, b); !slices.Equal(got, []string{"CVE-2026-0002"}) {
		t.Errorf("finding_cves of b = %v, want it left as [CVE-2026-0002]", got)
	}
	if got := findingCVEs(t, db, c); !slices.Equal(got, []string{"CVE-2026-0003"}) {
		t.Errorf("finding_cves of the touched row = %v", got)
	}
	for id, want := range map[int64]int64{a: t3.UnixMilli(), b: t3.UnixMilli(), c: t1.UnixMilli()} {
		if v := findingColumn(t, db, "updated_at", id); v.Int64 != want {
			t.Errorf("updated_at of %d = %d, want %d", id, v.Int64, want)
		}
	}
	if n := queryInt(t, db, "SELECT new_count FROM cve_scans WHERE id = ?", s3); n != 1 {
		t.Errorf("new_count = %d, want 1", n)
	}

	// An update whose advisory id is not the row's fails.
	s4 := insertScan(t, db, st, okRow(4, t3.Add(1)))
	err := db.Write(t.Context(), func(ctx context.Context) error {
		u := cve.FindingUpdate{ID: a, State: cve.Open, NewScanID: s1, FindingValues: valuesOf(va.StoredFinding)}
		u.AdvisoryID = "GHSA-9999-9999-9999"
		return st.Apply(ctx, s4, t3, cve.Changes{Update: []cve.FindingUpdate{u}, Touch: []int64{b, c},
			New: map[int64]map[cve.Severity]int{}})
	})
	if err == nil {
		t.Error("an update under another advisory id succeeded")
	}
}

func TestApplyFindingCVEsOfAnInsertedRow(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, s1, t1, cve.Changes{Insert: []cve.NewFinding{
		newFinding(p, "cve-keyed", "cve-2026-0100", cve.High, "GHSA-0000-0000-0100", "cve-2026-0101", "CVE-2026-0100"),
		newFinding(p, "no-cve", "GHSA-0000-0000-0200", cve.High, "PYSEC-2026-2"),
	}})
	if got := findingCVEs(t, db, findingID(t, db, "cve-keyed")); !slices.Equal(got, []string{"CVE-2026-0100", "CVE-2026-0101"}) {
		t.Errorf("finding_cves = %v, want the advisory id and the alias, upper case", got)
	}
	if got := findingCVEs(t, db, findingID(t, db, "no-cve")); len(got) != 0 {
		t.Errorf("finding_cves of a finding with no CVE id = %v", got)
	}
	if v := mustFinding(t, st, findingID(t, db, "cve-keyed")); v.AdvisoryID != "cve-2026-0100" {
		t.Errorf("advisory_id = %q, want it as OSV gave it", v.AdvisoryID)
	}
}

func TestApplyRefusesTheZeroTime(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	s1 := insertScan(t, db, st, okRow(1, t1))
	err := db.Write(t.Context(), func(ctx context.Context) error {
		return st.Apply(ctx, s1, time.Time{}, cve.Changes{New: map[int64]map[cve.Severity]int{}})
	})
	if err == nil {
		t.Error("Apply at the zero time succeeded")
	}
}

func TestStoredFindingsRoundTrip(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	fixed := "2.0.0"
	f := newFinding(p, "pkg", "GHSA-0000-0000-0001", cve.Critical, "CVE-2026-0001", "PYSEC-2026-1")
	f.Ecosystem, f.Guessed, f.Fixed, f.Source = stacks.PyPI, true, &fixed, "requirements.txt"
	g := newFinding(p, "other", "GHSA-0000-0000-0002", cve.Low)
	apply(t, db, st, s1, t1, cve.Changes{Insert: []cve.NewFinding{f, g}})
	s2 := insertScan(t, db, st, okRow(2, t2))
	apply(t, db, st, s2, t2, cve.Changes{Touch: []int64{findingID(t, db, "pkg")}, Resolve: []int64{findingID(t, db, "other")}})

	var stored []cve.StoredFinding
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		stored, err = st.StoredFindings(ctx)
		return err
	})
	resolved := t2
	want := []cve.StoredFinding{
		{
			ID: findingID(t, db, "pkg"), ProjectID: p, Ecosystem: stacks.PyPI, Package: "pkg",
			AdvisoryID: "GHSA-0000-0000-0001", Aliases: []string{"CVE-2026-0001", "PYSEC-2026-1"},
			Summary: "Invented flaw in pkg", Severity: cve.Critical, Installed: "1.0.0", Guessed: true,
			Source: "requirements.txt", Fixed: &fixed, State: cve.Open, NewScanID: s1, LastSeenScanID: s2,
		},
		{
			ID: findingID(t, db, "other"), ProjectID: p, Ecosystem: stacks.Npm, Package: "other",
			AdvisoryID: "GHSA-0000-0000-0002", Aliases: []string{}, Summary: "Invented flaw in other",
			Severity: cve.Low, Installed: "1.0.0", Source: "package-lock.json", State: cve.Resolved,
			NewScanID: s1, LastSeenScanID: s1, ResolvedAt: &resolved,
		},
	}
	if len(stored) != len(want) {
		t.Fatalf("StoredFindings returned %d rows, want %d", len(stored), len(want))
	}
	for i := range want {
		if storedString(stored[i]) != storedString(want[i]) {
			t.Errorf("row %d = %s\nwant %s", i, storedString(stored[i]), storedString(want[i]))
		}
	}
	if stored[1].Aliases == nil {
		t.Error("an empty aliases array reads back as nil")
	}
}

// storedString prints a stored finding with its pointers dereferenced.
func storedString(s cve.StoredFinding) string {
	fixed, resolved := "nil", "nil"
	if s.Fixed != nil {
		fixed = *s.Fixed
	}
	if s.ResolvedAt != nil {
		resolved = s.ResolvedAt.UTC().Format("2006-01-02T15:04:05.000Z07:00") + "/" + s.ResolvedAt.Location().String()
	}
	return fmt.Sprintf("{%d %d %s %q %q %q %q %s %q %v %q fixed=%s %s new=%d seen=%d resolved=%s}",
		s.ID, s.ProjectID, s.Ecosystem, s.Package, s.AdvisoryID, s.Aliases, s.Summary, s.Severity, s.Installed,
		s.Guessed, s.Source, fixed, s.State, s.NewScanID, s.LastSeenScanID, resolved)
}

// valuesOf returns the scan-set fields of s.
func valuesOf(s cve.StoredFinding) cve.FindingValues {
	return cve.FindingValues{
		AdvisoryID: s.AdvisoryID, Aliases: s.Aliases, Summary: s.Summary, Severity: s.Severity,
		Installed: s.Installed, Guessed: s.Guessed, Source: s.Source, Fixed: s.Fixed,
	}
}

func TestApplyRefusesBadChanges(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	p := addProject(t, db, "alpha")
	s1 := insertScan(t, db, st, okRow(1, t1))
	apply(t, db, st, s1, t1, cve.Changes{Insert: []cve.NewFinding{newFinding(p, "a", "GHSA-0000-0000-000a", cve.High)}})
	a := findingID(t, db, "a")
	s2 := insertScan(t, db, st, okRow(2, t2))
	failed := insertScan(t, db, st, failedRow(3, t2))

	other := newFinding(p, "b", "GHSA-0000-0000-000b", cve.High)
	other.Ecosystem = stacks.Other
	noBand := newFinding(p, "c", "GHSA-0000-0000-000c", "")
	twice := newFinding(p, "d", "GHSA-0000-0000-000d", cve.Low)
	toResolved := cve.FindingUpdate{ID: a, State: cve.Resolved, NewScanID: s1,
		FindingValues: valuesOf(mustFinding(t, st, a).StoredFinding)}
	for name, tc := range map[string]struct {
		scan int64
		c    cve.Changes
	}{
		"an Other finding":          {s2, cve.Changes{Insert: []cve.NewFinding{other}, Touch: []int64{a}}},
		"a finding with no band":    {s2, cve.Changes{Insert: []cve.NewFinding{noBand}, Touch: []int64{a}}},
		"one finding twice":         {s2, cve.Changes{Insert: []cve.NewFinding{twice, twice}, Touch: []int64{a}}},
		"an existing key inserted":  {s2, cve.Changes{Insert: []cve.NewFinding{newFinding(p, "a", "GHSA-0000-0000-000a", cve.High)}, Touch: []int64{a}}},
		"an update to resolved":     {s2, cve.Changes{Update: []cve.FindingUpdate{toResolved}}},
		"counts on a failed scan":   {failed, cve.Changes{Touch: []int64{a}}},
		"counts on an unknown scan": {failed + 10, cve.Changes{}},
	} {
		tc.c.New = map[int64]map[cve.Severity]int{}
		if err := db.Write(t.Context(), func(ctx context.Context) error { return st.Apply(ctx, tc.scan, t2, tc.c) }); err == nil {
			t.Errorf("%s: Apply succeeded", name)
		}
	}
	if n := queryInt(t, db, "SELECT count(*) FROM cve_findings"); n != 1 {
		t.Errorf("%d findings after failed Applies, want 1", n)
	}
}
