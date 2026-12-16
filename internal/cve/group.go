package cve

import (
	"slices"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// BuildCandidates groups the advisories found for one project's package
// into candidates (ADR 0020 decision 8): two members are in one group when
// their id sets (own id plus aliases) share an id, transitively, so group
// id sets are disjoint. Each candidate's members are ordered by id, its
// entries are those of entries whose Version is among its members'
// Versions (in the order of entries), and candidates are ordered by their
// first member's id.
func BuildCandidates(projectID int64, key PackageKey, entries []stacks.ScanPackage, members []Member) []Candidate {
	parent := make([]int, len(members))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	owner := make(map[string]int, len(members))
	join := func(i int, id string) {
		j, ok := owner[id]
		if !ok {
			owner[id] = i
			return
		}
		if ri, rj := find(i), find(j); ri != rj {
			parent[ri] = rj
		}
	}
	for i, m := range members {
		join(i, m.ID)
		for _, a := range m.Aliases {
			join(i, a)
		}
	}

	groups := make(map[int][]Member)
	var roots []int
	for i, m := range members {
		r := find(i)
		if _, ok := groups[r]; !ok {
			roots = append(roots, r)
		}
		groups[r] = append(groups[r], m)
	}

	out := make([]Candidate, 0, len(roots))
	for _, r := range roots {
		ms := groups[r]
		slices.SortStableFunc(ms, func(a, b Member) int { return strings.Compare(a.ID, b.ID) })
		versions := make(map[string]bool)
		for _, m := range ms {
			for _, v := range m.Versions {
				versions[v] = true
			}
		}
		var es []stacks.ScanPackage
		for _, e := range entries {
			if versions[e.Version] {
				es = append(es, e)
			}
		}
		out = append(out, Candidate{
			ProjectID: projectID,
			Ecosystem: key.Ecosystem,
			Package:   key.Name,
			Members:   ms,
			Entries:   es,
		})
	}
	slices.SortStableFunc(out, func(a, b Candidate) int { return strings.Compare(a.Members[0].ID, b.Members[0].ID) })
	return out
}
