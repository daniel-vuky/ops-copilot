package cve

import "strings"

// maxIDBytes is the longest advisory id or alias (ADR 0020 decision 6).
const maxIDBytes = 128

// ValidID reports whether id matches ^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$,
// the pattern every kept advisory id and alias matches (ADR 0020 decision
// 6).
func ValidID(id string) bool {
	if id == "" || len(id) > maxIDBytes || !isAlnum(id[0]) {
		return false
	}
	for i := 1; i < len(id); i++ {
		c := id[i]
		if !isAlnum(c) && c != '.' && c != '_' && c != ':' && c != '-' {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return isDigit(c) || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// cveShaped reports whether the whole of id matches
// CVE-[0-9]{4}-[0-9]{4,7}, case-insensitive (ADR 0018 decisions 6 and 7).
func cveShaped(id string) bool {
	if len(id) < 13 || len(id) > 16 || !strings.EqualFold(id[:4], "CVE-") || id[8] != '-' {
		return false
	}
	for i := 4; i < len(id); i++ {
		if i != 8 && !isDigit(id[i]) {
			return false
		}
	}
	return true
}

// CVEIDs returns a finding's finding_cves ids (ADR 0018 decision 7): the
// advisory id when CVE-shaped, then the CVE-shaped ids among aliases in
// their order, upper case, distinct, the first MaxFindingCVEs. It never
// returns nil.
//
//nolint:revive // the name is fixed by the UC-16 plan's interface table.
func CVEIDs(advisoryID string, aliases []string) []string {
	out := []string{}
	add := func(id string) {
		if len(out) == MaxFindingCVEs || !cveShaped(id) {
			return
		}
		id = strings.ToUpper(id)
		for _, have := range out {
			if have == id {
				return
			}
		}
		out = append(out, id)
	}
	add(advisoryID)
	for _, a := range aliases {
		add(a)
	}
	return out
}
