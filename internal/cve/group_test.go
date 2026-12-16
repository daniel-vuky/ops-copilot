package cve_test

import (
	"slices"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

func memberIDs(ms []cve.Member) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

func entryVersions(es []stacks.ScanPackage) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.Version)
	}
	return out
}

func TestBuildCandidates(t *testing.T) {
	key := cve.PackageKey{Ecosystem: stacks.PyPI, Name: "widget-kit"}
	entry := func(v, src string) stacks.ScanPackage {
		return stacks.ScanPackage{ProjectID: 7, Ecosystem: stacks.PyPI, Name: "widget-kit", Version: v, Source: src}
	}

	t.Run("shared alias joins; a lone advisory is its own group", func(t *testing.T) {
		entries := []stacks.ScanPackage{entry("1.0", "requirements.txt"), entry("1.0", stacks.SourceByHand), entry("2.0", "poetry.lock")}
		members := []cve.Member{
			{ID: "PYSEC-b", Aliases: []string{"CVE-1"}, Versions: []string{"2.0"}},
			{ID: "GO-c", Versions: []string{"1.0"}},
			{ID: "GHSA-a", Aliases: []string{"CVE-1"}, Versions: []string{"1.0"}},
		}
		got := cve.BuildCandidates(7, key, entries, members)
		if len(got) != 2 {
			t.Fatalf("got %d candidates, want 2", len(got))
		}
		for _, c := range got {
			if c.ProjectID != 7 || c.Ecosystem != stacks.PyPI || c.Package != "widget-kit" {
				t.Errorf("candidate key = %d %s %s", c.ProjectID, c.Ecosystem, c.Package)
			}
		}
		if ids := memberIDs(got[0].Members); !slices.Equal(ids, []string{"GHSA-a", "PYSEC-b"}) {
			t.Errorf("group 1 = %q", ids)
		}
		if vs := entryVersions(got[0].Entries); !slices.Equal(vs, []string{"1.0", "1.0", "2.0"}) {
			t.Errorf("group 1 entries = %q", vs)
		}
		if ids := memberIDs(got[1].Members); !slices.Equal(ids, []string{"GO-c"}) {
			t.Errorf("group 2 = %q", ids)
		}
		if vs := entryVersions(got[1].Entries); !slices.Equal(vs, []string{"1.0", "1.0"}) {
			t.Errorf("group 2 entries = %q", vs)
		}
		// Group id sets are disjoint.
		seen := map[string]int{}
		for gi, c := range got {
			for _, m := range c.Members {
				for _, id := range append([]string{m.ID}, m.Aliases...) {
					if g, ok := seen[id]; ok && g != gi {
						t.Errorf("id %q in groups %d and %d", id, g, gi)
					}
					seen[id] = gi
				}
			}
		}
	})

	t.Run("a chain of aliases is one component", func(t *testing.T) {
		members := []cve.Member{
			{ID: "A", Aliases: []string{"X"}, Versions: []string{"1.0"}},
			{ID: "C", Aliases: []string{"Y"}, Versions: []string{"1.0"}},
			{ID: "B", Aliases: []string{"X", "Y"}, Versions: []string{"1.0"}},
		}
		got := cve.BuildCandidates(7, key, []stacks.ScanPackage{entry("1.0", "requirements.txt")}, members)
		if len(got) != 1 || !slices.Equal(memberIDs(got[0].Members), []string{"A", "B", "C"}) {
			t.Fatalf("got %+v, want one group A, B, C", got)
		}
	})

	t.Run("an id equal to another advisory's alias joins", func(t *testing.T) {
		members := []cve.Member{
			{ID: "GO-c", Versions: []string{"1.0"}},
			{ID: "GHSA-x", Aliases: []string{"GO-c"}, Versions: []string{"1.0"}},
		}
		got := cve.BuildCandidates(7, key, []stacks.ScanPackage{entry("1.0", "requirements.txt")}, members)
		if len(got) != 1 || !slices.Equal(memberIDs(got[0].Members), []string{"GHSA-x", "GO-c"}) {
			t.Fatalf("got %+v, want one group GHSA-x, GO-c", got)
		}
	})

	t.Run("unrelated advisories of two versions", func(t *testing.T) {
		entries := []stacks.ScanPackage{entry("1.0", "requirements.txt"), entry("2.0", "requirements.txt")}
		members := []cve.Member{
			{ID: "GHSA-b", Versions: []string{"2.0"}},
			{ID: "GHSA-a", Versions: []string{"1.0"}},
		}
		got := cve.BuildCandidates(7, key, entries, members)
		if len(got) != 2 {
			t.Fatalf("got %d candidates, want 2", len(got))
		}
		if ids, vs := memberIDs(got[0].Members), entryVersions(got[0].Entries); !slices.Equal(ids, []string{"GHSA-a"}) || !slices.Equal(vs, []string{"1.0"}) {
			t.Errorf("candidate 1 = %q %q, want GHSA-a [1.0]", ids, vs)
		}
		if ids, vs := memberIDs(got[1].Members), entryVersions(got[1].Entries); !slices.Equal(ids, []string{"GHSA-b"}) || !slices.Equal(vs, []string{"2.0"}) {
			t.Errorf("candidate 2 = %q %q, want GHSA-b [2.0]", ids, vs)
		}
	})

	t.Run("no members", func(t *testing.T) {
		if got := cve.BuildCandidates(7, key, []stacks.ScanPackage{entry("1.0", "requirements.txt")}, nil); len(got) != 0 {
			t.Errorf("got %d candidates, want 0", len(got))
		}
	})
}
