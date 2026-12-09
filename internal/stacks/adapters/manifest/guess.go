package manifest

import (
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// guess returns the version a manifest's constraint stands for (ADR 0016
// decision 5) and whether it is exact. One exact version, bare or with
// '=' or '==' (PyPI: '==' or '==='), is exact; in package.json only a
// full three-part version is, and a partial one is an X-range with the
// missing parts as 0. Anything else is guessed: the lowest lower bound of
// its alternatives, or "" when an alternative has none or the constraint
// is not a version or range (a dist-tag, a dev branch, '*', empty).
//
// It is linear in len(constraint); a constraint longer than
// stacks.MaxLineBytes gives "".
func guess(e stacks.Ecosystem, name stacks.FileName, constraint string) (version string, exact bool) {
	if len(constraint) > stacks.MaxLineBytes {
		return "", false
	}
	npm := e == stacks.Npm && name == stacks.PackageJSON

	var lowest term
	found := false
	alts := alternatives(e, strings.TrimSpace(constraint))
	var only []term // the constraints of a single alternative
	for _, alt := range alts {
		cs, ok := constraints(e, alt)
		if !ok {
			return "", false
		}
		only = cs
		bounded := false
		for _, c := range cs {
			if !c.bound {
				continue
			}
			bounded = true
			if !found || compareVersions(c.version, lowest.version) < 0 {
				lowest, found = c, true
			}
		}
		if !bounded {
			return "", false
		}
	}
	if !found {
		return "", false
	}

	if len(alts) == 1 && len(only) == 1 && !lowest.hyphen && !lowest.wildcard {
		switch {
		case npm:
			exact = (lowest.op == "" || lowest.op == "=") && lowest.parts == 3
		case e == stacks.PyPI:
			exact = lowest.op == "==" || lowest.op == "==="
		default:
			exact = lowest.op == "" || lowest.op == "=" || lowest.op == "=="
		}
	}
	version = lowest.version
	if npm && !exact && (lowest.op == "" || lowest.op == "=") && !lowest.hyphen {
		// A bare partial version is an X-range: the missing parts are 0.
		version = padVersion(version, lowest.parts)
	}
	return version, exact
}

// padVersion appends ".0" to v's core (before any '-' or '+') until it has
// three parts.
func padVersion(v string, parts int) string {
	if parts >= 3 {
		return v
	}
	core, suffix := v, ""
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		core, suffix = v[:i], v[i:]
	}
	return core + strings.Repeat(".0", 3-parts) + suffix
}

// alternatives splits s on "||", and for Composer on a single '|' too.
// Empty alternatives are kept, so "^1 ||" has one without a bound.
func alternatives(e stacks.Ecosystem, s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '|' {
			continue
		}
		switch {
		case i+1 < len(s) && s[i+1] == '|':
			out = append(out, s[start:i])
			i++
			start = i + 1
		case e == stacks.Packagist:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// term is one constraint of an alternative.
type term struct {
	op       string // the operator, "" for a bare version
	version  string // the lower bound, normalised; "" when !bound
	bound    bool   // whether it gives a lower bound
	hyphen   bool   // the lower side of a hyphen range "a - b"
	wildcard bool   // whether a part was x, X or *
	parts    int    // the number of core parts of the version as written
}

// constraints parses one alternative: an operator is joined to the
// version after it even across spaces, then constraints split on blanks
// and ','; "a - b" is a hyphen range. It reports false for anything that
// is not a constraint, such as an npm dist-tag.
func constraints(e stacks.Ecosystem, alt string) ([]term, bool) {
	fields := strings.FieldsFunc(alt, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ','
	})
	var out []term
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if e == stacks.Packagist {
			if f == "as" {
				// "x as y": the alias y is dropped.
				i++
				continue
			}
			if j := strings.IndexAny(f, "@#"); j >= 0 {
				f = f[:j]
			}
			if f == "" {
				continue
			}
		}
		if f == "-" {
			// Hyphen range: the constraint before it is the lower bound;
			// the version after it, an upper bound, adds none.
			if len(out) == 0 || out[len(out)-1].op != "" || i+1 >= len(fields) {
				return nil, false
			}
			if _, ok := parseConstraint(e, "", fields[i+1]); !ok {
				return nil, false
			}
			out[len(out)-1].hyphen = true
			i++
			continue
		}
		op := operatorPrefix(f)
		ver := f[len(op):]
		if ver == "" {
			if i+1 >= len(fields) {
				return nil, false
			}
			i++
			ver = fields[i]
		}
		c, ok := parseConstraint(e, op, ver)
		if !ok {
			return nil, false
		}
		out = append(out, c)
	}
	return out, true
}

// operatorPrefix returns the operator characters at the start of f.
func operatorPrefix(f string) string {
	i := 0
	for i < len(f) && strings.IndexByte("<>=!~^", f[i]) >= 0 {
		i++
	}
	return f[:i]
}

// parseConstraint reads operator op and version ver.
func parseConstraint(e stacks.Ecosystem, op, ver string) (term, bool) {
	c := term{op: op}
	switch op {
	case "", "=", "==", "===", "^", "~", "~=", ">=", ">":
		c.bound = true
	case "<", "<=", "!=":
	default:
		return term{}, false
	}
	if len(ver) >= 2 && (ver[0] == 'v' || ver[0] == 'V') && isDigit(ver[1]) {
		ver = ver[1:]
	}
	if e == stacks.Packagist && (strings.HasPrefix(ver, "dev-") || strings.HasSuffix(ver, "-dev")) {
		// A dev branch has no lower bound.
		c.bound = false
		return c, true
	}
	if ver == "" {
		return term{}, false
	}
	if isWildcard(firstPart(ver)) {
		// '*', 'x', "x.x": any version, no lower bound.
		c.bound, c.wildcard = false, true
		return c, true
	}
	if !isDigit(ver[0]) {
		return term{}, false
	}
	norm, parts, wildcard, ok := normaliseVersion(ver)
	if !ok {
		return term{}, false
	}
	c.parts, c.wildcard = parts, wildcard
	if c.bound {
		c.version = norm
	}
	return c, true
}

// normaliseVersion returns ver with its x, X and * core parts as 0, the
// number of its core parts (before any '-' or '+'), and whether a part was
// a wildcard. It reports false for a character outside a version's and
// for an empty core part.
func normaliseVersion(ver string) (string, int, bool, bool) {
	coreEnd := len(ver)
	if i := strings.IndexAny(ver, "-+"); i >= 0 {
		coreEnd = i
	}
	for i := range len(ver) {
		c := ver[i]
		if !isAlnum(c) && strings.IndexByte(".-+_!*", c) < 0 {
			return "", 0, false, false
		}
		if c == '*' && i >= coreEnd {
			return "", 0, false, false
		}
	}
	core := ver[:coreEnd]
	if strings.Contains(core, "..") || strings.HasSuffix(core, ".") {
		// An empty core part, as in 1..2 or 1.2.: not a version.
		return "", 0, false, false
	}
	parts := strings.Count(core, ".") + 1
	if !strings.ContainsAny(core, "xX*") {
		return ver, parts, false, true
	}
	var b strings.Builder
	b.Grow(len(ver))
	wildcard := false
	for i, p := range strings.Split(core, ".") {
		if i > 0 {
			b.WriteByte('.')
		}
		switch {
		case isWildcard(p):
			b.WriteByte('0')
			wildcard = true
		case strings.IndexByte(p, '*') >= 0:
			return "", 0, false, false
		default:
			b.WriteString(p)
		}
	}
	b.WriteString(ver[coreEnd:])
	return b.String(), parts, wildcard, true
}

// firstPart returns ver up to its first '.'.
func firstPart(ver string) string {
	if i := strings.IndexByte(ver, '.'); i >= 0 {
		return ver[:i]
	}
	return ver
}

func isWildcard(p string) bool {
	return p == "x" || p == "X" || p == "*"
}

// compareVersions orders two lower bounds by their dot-separated parts,
// each by its leading digits as a number, then the rest of the part as
// bytes; a version whose parts run out first is the lower. It costs
// O(min(len(a), len(b))), so taking the lowest of many is linear.
func compareVersions(a, b string) int {
	for a != "" && b != "" {
		pa, ra := cutPart(a)
		pb, rb := cutPart(b)
		if c := comparePart(pa, pb); c != 0 {
			return c
		}
		a, b = ra, rb
	}
	switch {
	case a == "" && b == "":
		return 0
	case a == "":
		return -1
	}
	return 1
}

// cutPart returns the first dot-separated part of v and the rest after
// the dot.
func cutPart(v string) (string, string) {
	if i := strings.IndexByte(v, '.'); i >= 0 {
		return v[:i], v[i+1:]
	}
	return v, ""
}

// comparePart compares the leading digits of a and b as numbers (leading
// zeros ignored), then the rest as bytes.
func comparePart(a, b string) int {
	da, db := leadingDigits(a), leadingDigits(b)
	na, nb := strings.TrimLeft(da, "0"), strings.TrimLeft(db, "0")
	if len(na) != len(nb) {
		if len(na) < len(nb) {
			return -1
		}
		return 1
	}
	if c := strings.Compare(na, nb); c != 0 {
		return c
	}
	return strings.Compare(a[len(da):], b[len(db):])
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return s[:i]
}

func isDigit(c byte) bool {
	return '0' <= c && c <= '9'
}

func isAlnum(c byte) bool {
	return isDigit(c) || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}
