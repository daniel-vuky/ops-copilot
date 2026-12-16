package cve

import (
	"cmp"
	"slices"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// findingKey is a finding's identity (ADR 0020 decision 9).
type findingKey struct {
	project    int64
	ecosystem  stacks.Ecosystem
	pkg        string
	advisoryID string
}

// Reconcile matches the candidates a scan found against the stored
// findings and returns what scan scanID writes (ADR 0020 decisions 9, 10
// and 12). It is pure: it reads no clock, and the Repository applies the
// scan's time.
//
// Each candidate continues the stored rows of its project, ecosystem and
// package whose advisory_id is in its id set: an ignored row first, then
// the lowest id, keeping its advisory_id; the other matched rows count as
// not found. A candidate with no match is inserted, open and New, under a
// member's own id (GHSA- first, then byte order). Found rows are refreshed:
// resolved ones reopen and are New, open and ignored ones keep their state;
// a row whose values and state are unchanged is only touched. Open rows
// not found are resolved; others are left alone.
//
// The candidates of one project's package must have disjoint id sets, as
// BuildCandidates gives them. A candidate with no member or no entry is
// skipped. Matching is map-indexed, O(stored + found). Touch, Update and
// Resolve are ordered by row id.
func Reconcile(stored []StoredFinding, found []Candidate, scanID int64) Changes {
	byKey := make(map[findingKey]int, len(stored))
	for i, s := range stored {
		byKey[findingKey{s.ProjectID, s.Ecosystem, s.Package, s.AdvisoryID}] = i
	}
	continued := make([]bool, len(stored))
	ch := Changes{New: map[int64]map[Severity]int{}}
	markNew := func(project int64, sev Severity) {
		counts := ch.New[project]
		if counts == nil {
			counts = map[Severity]int{}
			ch.New[project] = counts
		}
		counts[sev]++
	}

	for _, c := range found {
		if len(c.Members) == 0 || len(c.Entries) == 0 {
			continue
		}
		best := -1
		visitIDs(c.Members, func(id string) {
			i, ok := byKey[findingKey{c.ProjectID, c.Ecosystem, c.Package, id}]
			if !ok || continued[i] {
				return
			}
			if best < 0 || continuesBefore(stored[i], stored[best]) {
				best = i
			}
		})

		if best < 0 {
			v := findingValues(c, pickOrder(c.Members)[0].ID)
			ch.Insert = append(ch.Insert, NewFinding{
				ProjectID: c.ProjectID, Ecosystem: c.Ecosystem, Package: c.Package, FindingValues: v,
			})
			markNew(c.ProjectID, v.Severity)
			continue
		}

		continued[best] = true
		s := stored[best]
		v := findingValues(c, s.AdvisoryID)
		u := FindingUpdate{ID: s.ID, FindingValues: v, State: s.State, NewScanID: s.NewScanID}
		if s.State == Resolved {
			u.State = Open
			u.NewScanID = scanID
			u.ClearResolved = true
			markNew(c.ProjectID, v.Severity)
		}
		// A continued row keeps its advisory_id, so only its aliases can
		// change what finding_cves holds.
		aliasesChanged := !slices.Equal(s.Aliases, v.Aliases)
		if u.State == s.State && !aliasesChanged && sameValues(s, v) {
			ch.Touch = append(ch.Touch, s.ID)
			continue
		}
		u.ReplaceCVEs = aliasesChanged
		ch.Update = append(ch.Update, u)
	}

	for i, s := range stored {
		if !continued[i] && s.State == Open {
			ch.Resolve = append(ch.Resolve, s.ID)
		}
	}
	slices.Sort(ch.Touch)
	slices.Sort(ch.Resolve)
	slices.SortFunc(ch.Update, func(a, b FindingUpdate) int { return cmp.Compare(a.ID, b.ID) })
	return ch
}

// visitIDs calls fn with every id of members' id sets: each own id, then
// its aliases.
func visitIDs(members []Member, fn func(string)) {
	for _, m := range members {
		fn(m.ID)
		for _, a := range m.Aliases {
			fn(a)
		}
	}
}

// continuesBefore reports whether stored row a is continued before b:
// an ignored row first, then the lowest id (ADR 0020 decision 9).
func continuesBefore(a, b StoredFinding) bool {
	if (a.State == Ignored) != (b.State == Ignored) {
		return a.State == Ignored
	}
	return a.ID < b.ID
}

// sameValues reports whether stored row s already holds v's severity,
// summary, installed, guessed, source and fixed. Aliases are compared by
// the caller; the advisory id never changes on a continued row.
func sameValues(s StoredFinding, v FindingValues) bool {
	return s.Summary == v.Summary && s.Severity == v.Severity && s.Installed == v.Installed &&
		s.Guessed == v.Guessed && s.Source == v.Source && equalFixed(s.Fixed, v.Fixed)
}

func equalFixed(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// pickOrder returns members in the order a new row's id and a missing
// representative are picked (ADR 0020 decision 9): ids starting "GHSA-"
// first, then byte order.
func pickOrder(members []Member) []Member {
	out := slices.Clone(members)
	slices.SortStableFunc(out, func(a, b Member) int {
		ga, gb := strings.HasPrefix(a.ID, "GHSA-"), strings.HasPrefix(b.ID, "GHSA-")
		if ga != gb {
			if ga {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// findingValues returns the values candidate c gives a finding keyed by
// advisoryID (ADR 0020 decisions 7, 9 and 10). c has at least one member
// and one entry.
func findingValues(c Candidate, advisoryID string) FindingValues {
	byID := slices.Clone(c.Members)
	slices.SortStableFunc(byID, func(a, b Member) int { return strings.Compare(a.ID, b.ID) })

	rep := -1
	for i, m := range byID {
		if m.ID == advisoryID {
			rep = i
			break
		}
	}
	if rep < 0 {
		first := pickOrder(c.Members)[0].ID
		rep = slices.IndexFunc(byID, func(m Member) bool { return m.ID == first })
	}

	v := FindingValues{
		AdvisoryID: advisoryID,
		Aliases:    findingAliases(byID, rep, advisoryID),
		Summary:    findingSummary(byID, rep),
		Severity:   findingSeverity(byID),
	}
	e := pickEntry(c.Entries)
	v.Installed, v.Guessed, v.Source = e.Version, e.Guessed, e.Source
	v.Fixed = pickFixed(byID, v.Installed)
	return v
}

// findingAliases returns the representative's aliases in their order,
// then every other member's id in byte order followed by its aliases,
// without duplicates or advisoryID, the first MaxFindingAliases (ADR 0020
// decision 9). byID is ordered by id; rep indexes the representative.
func findingAliases(byID []Member, rep int, advisoryID string) []string {
	out := []string{}
	seen := map[string]bool{advisoryID: true}
	add := func(id string) {
		if len(out) < MaxFindingAliases && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, a := range byID[rep].Aliases {
		add(a)
	}
	for i, m := range byID {
		if i == rep {
			continue
		}
		add(m.ID)
		for _, a := range m.Aliases {
			add(a)
		}
	}
	return out
}

// findingSummary returns the representative's summary when it has one,
// else the first non-empty summary among the members in id order (ADR
// 0020 decision 9).
func findingSummary(byID []Member, rep int) string {
	if s := byID[rep].Summary; s != "" {
		return s
	}
	for _, m := range byID {
		if m.Summary != "" {
			return m.Summary
		}
	}
	return ""
}

// findingSeverity returns the highest band among the scored members, or
// Medium when none is scored (ADR 0020 decision 7).
func findingSeverity(members []Member) Severity {
	var best Severity
	for _, m := range members {
		if b := Band(m.Score); m.Scored && b.Rank() > best.Rank() {
			best = b
		}
	}
	if best == "" {
		return Medium
	}
	return best
}

// pickEntry returns the entry a finding shows (ADR 0020 decision 10): not
// guessed first, then the lowest version by CompareVersions, then the
// version bytewise, then the source bytewise. entries is not empty.
func pickEntry(entries []stacks.ScanPackage) stacks.ScanPackage {
	return slices.MinFunc(entries, func(a, b stacks.ScanPackage) int {
		if a.Guessed != b.Guessed {
			if b.Guessed {
				return -1
			}
			return 1
		}
		if c := CompareVersions(a.Version, b.Version); c != 0 {
			return c
		}
		if c := strings.Compare(a.Version, b.Version); c != 0 {
			return c
		}
		return strings.Compare(a.Source, b.Source)
	})
}

// pickFixed returns the lowest fixed event of members that compares
// greater than installed, or nil (ADR 0020 decision 10).
func pickFixed(members []Member, installed string) *string {
	var best *string
	for _, m := range members {
		for _, f := range m.Fixed {
			if CompareVersions(f, installed) <= 0 {
				continue
			}
			if best == nil || CompareVersions(f, *best) < 0 {
				best = &f
			}
		}
	}
	return best
}
