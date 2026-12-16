package cve

import "strings"

// CompareVersions orders two versions for display (ADR 0020 decision 10):
// it returns -1 when a sorts before b, 1 when after, 0 when they compare
// equal. Matching is OSV's; this only picks the version a finding shows
// and its "fixed in".
//
// A leading "v" and any "+…" suffix are dropped. The release is the
// leading dot-separated digit runs, missing parts counting as 0, each run
// compared by length after stripping leading zeros, then bytewise, so no
// run overflows. On equal releases a post-release suffix (after an
// optional ".", "-" or "_", one of "post", "pl", "patch" or "p" and a
// digit) sorts after no suffix and any other suffix before it; two
// suffixes of the same kind compare run by run, digit runs as above and
// other runs bytewise, a suffix with fewer runs first.
func CompareVersions(a, b string) int {
	relA, sufA := splitVersion(a)
	relB, sufB := splitVersion(b)
	for i := range max(len(relA), len(relB)) {
		if c := compareDigits(part(relA, i), part(relB, i)); c != 0 {
			return c
		}
	}
	if c := suffixRank(sufA) - suffixRank(sufB); c != 0 {
		return sign(c)
	}
	return compareRuns(sufA, sufB)
}

// splitVersion returns v's release runs and its suffix, after dropping a
// leading "v" and any "+…".
func splitVersion(v string) (release []string, suffix string) {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	i := 0
	for {
		j := i
		for j < len(v) && isDigit(v[j]) {
			j++
		}
		if j == i {
			break
		}
		release = append(release, v[i:j])
		i = j
		if i+1 < len(v) && v[i] == '.' && isDigit(v[i+1]) {
			i++
			continue
		}
		break
	}
	return release, v[i:]
}

// part returns run i of a release, or "0" past its end.
func part(release []string, i int) string {
	if i < len(release) {
		return release[i]
	}
	return "0"
}

// compareDigits compares two digit runs as numbers of any length: by
// length after stripping leading zeros, then bytewise.
func compareDigits(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		return sign(len(a) - len(b))
	}
	return strings.Compare(a, b)
}

// postPrefixes are the post-release markers of ADR 0020 decision 10,
// longest first among those sharing a start.
var postPrefixes = []string{"post", "patch", "pl", "p"}

// suffixRank is 0 for no suffix, 1 for a post-release suffix and -1 for
// any other.
func suffixRank(s string) int {
	if s == "" {
		return 0
	}
	t := s
	if t[0] == '.' || t[0] == '-' || t[0] == '_' {
		t = t[1:]
	}
	for _, p := range postPrefixes {
		if len(t) > len(p) && strings.HasPrefix(t, p) && isDigit(t[len(p)]) {
			return 1
		}
	}
	return -1
}

// compareRuns compares two suffixes, as splitVersion returns them, run by
// run: maximal runs of digits compare as numbers, other runs bytewise; a
// suffix that ends first sorts first.
func compareRuns(a, b string) int {
	for a != "" && b != "" {
		ra, rb := nextRun(a), nextRun(b)
		a, b = a[len(ra):], b[len(rb):]
		// A suffix never starts with a digit (splitVersion takes every
		// leading digit run into the release) and runs alternate, so runs
		// at the same index are always of the same kind.
		var c int
		if isDigit(ra[0]) {
			c = compareDigits(ra, rb)
		} else {
			c = strings.Compare(ra, rb)
		}
		if c != 0 {
			return c
		}
	}
	return sign(len(a) - len(b))
}

// nextRun returns the maximal run of digits or of non-digits that starts
// s, which is not empty.
func nextRun(s string) string {
	d := isDigit(s[0])
	i := 1
	for i < len(s) && isDigit(s[i]) == d {
		i++
	}
	return s[:i]
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
