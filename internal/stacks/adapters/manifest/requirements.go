package manifest

import (
	"io"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// parseRequirements reads a requirements.txt (ADR 0016 decision 4): one
// requirement per logical line, a line ending in '\' joined with the next
// as pip joins them, the joined line bounded like a physical one.
// Comments ('#' at the start or after a blank), blank lines, option lines
// (-r, -c, -e, --index-url, …) and URL, path or "name @ url" requirements
// are skipped; per-requirement options (--hash=…), extras and environment
// markers are dropped. Any other line that is not a requirement refuses
// the file with its (first) line number. Versions follow guess.
func parseRequirements(r io.Reader, c *stacks.Collector) error {
	lr := newLineReader(r)
	var joined []byte
	start := 0 // the first line of an open continued line, else 0
	for {
		line, ok, err := lr.next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		n := lr.number()
		if commentOrBlank(line) && strings.TrimLeft(line, " \t") != "" {
			// pip ends a continued line at a comment line, and never
			// continues one.
			if start != 0 {
				if err := requirement(string(joined), start, c); err != nil {
					return err
				}
				joined, start = joined[:0], 0
			}
			continue
		}
		body, cont := strings.CutSuffix(line, `\`)
		if start == 0 && !cont {
			if err := requirement(line, n, c); err != nil {
				return err
			}
			continue
		}
		if start == 0 {
			start = n
		}
		if len(joined)+len(body) > stacks.MaxLineBytes {
			return lineError(stacks.ReasonLineTooLong, start)
		}
		joined = append(joined, body...)
		if cont {
			continue
		}
		if err := requirement(string(joined), start, c); err != nil {
			return err
		}
		joined, start = joined[:0], 0
	}
	if start != 0 {
		return requirement(string(joined), start, c)
	}
	return nil
}

// requirement reads one logical line, first found on line n.
func requirement(s string, n int, c *stacks.Collector) error {
	s = strings.TrimSpace(cutComment(s))
	if s == "" || s[0] == '-' {
		// Blank, or an option line.
		return nil
	}
	s = cutOptions(s)
	if strings.Contains(s, "://") {
		return nil
	}
	spec := s
	if i := strings.IndexByte(spec, ';'); i >= 0 {
		// An environment marker.
		spec = strings.TrimSpace(spec[:i])
	}
	if pathRequirement(spec) {
		return nil
	}

	name, rest := pep508Name(spec)
	if name == "" {
		return lineError(stacks.ReasonUnknownFormat, n)
	}
	rest = strings.TrimLeft(rest, " \t")
	if strings.HasPrefix(rest, "[") {
		end := strings.IndexByte(rest, ']')
		if end < 0 || !extras(rest[1:end]) {
			return lineError(stacks.ReasonUnknownFormat, n)
		}
		rest = strings.TrimLeft(rest[end+1:], " \t")
	}
	if strings.HasPrefix(rest, "@") {
		// A direct reference: name @ url.
		return nil
	}
	if strings.HasPrefix(rest, "(") {
		inner, ok := strings.CutSuffix(rest[1:], ")")
		if !ok {
			return lineError(stacks.ReasonUnknownFormat, n)
		}
		rest = inner
	}
	if !specifierSet(rest) {
		return lineError(stacks.ReasonUnknownFormat, n)
	}
	version, exact := guess(stacks.PyPI, stacks.Requirements, rest)
	return c.Add(stacks.Package{Ecosystem: stacks.PyPI, Name: name, Version: version, Guessed: !exact}, n)
}

// cutComment returns s up to a '#' at its start or after a blank, as pip
// strips comments; a '#' inside a word (a URL fragment) is kept.
func cutComment(s string) string {
	for i := range len(s) {
		if s[i] == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t') {
			return s[:i]
		}
	}
	return s
}

// cutOptions returns s up to its first blank-separated field that starts
// with '-': the per-requirement options, such as --hash=….
func cutOptions(s string) string {
	for i := 1; i < len(s); i++ {
		if s[i] == '-' && (s[i-1] == ' ' || s[i-1] == '\t') {
			return strings.TrimRight(s[:i], " \t")
		}
	}
	return s
}

// archiveSuffixes are the endings of a requirement pip reads as a path.
var archiveSuffixes = []string{".whl", ".zip", ".tar", ".tar.gz", ".tgz", ".tar.bz2", ".tbz", ".tar.xz", ".txz"}

// pathRequirement reports whether spec, without its marker, is a local
// path or archive: it starts with '.', '/', '\', '~' or a drive letter,
// holds a '/' or '\', or ends as an archive does.
func pathRequirement(spec string) bool {
	if spec == "" {
		return false
	}
	switch {
	case strings.IndexByte("./\\~", spec[0]) >= 0,
		len(spec) >= 3 && isAlnum(spec[0]) && spec[1] == ':' && (spec[2] == '/' || spec[2] == '\\'),
		strings.ContainsAny(spec, `/\`):
		return true
	}
	for _, suf := range archiveSuffixes {
		if strings.HasSuffix(spec, suf) {
			return true
		}
	}
	return false
}

// pep508Name splits the PEP 508 name off the start of s: letters and
// digits, with '.', '_' and '-' inside. It returns "" when s does not
// start with one.
func pep508Name(s string) (name, rest string) {
	i := 0
	for i < len(s) && (isAlnum(s[i]) || s[i] == '.' || s[i] == '_' || s[i] == '-') {
		i++
	}
	for i > 0 && !isAlnum(s[i-1]) {
		i--
	}
	if i == 0 || !isAlnum(s[0]) {
		return "", s
	}
	return s[:i], s[i:]
}

// extras reports whether s, between '[' and ']', is a list of extra names.
func extras(s string) bool {
	for i := range len(s) {
		ch := s[i]
		if !isAlnum(ch) && strings.IndexByte("._-, \t", ch) < 0 {
			return false
		}
	}
	return true
}

// pep440Operators are the PEP 440 comparison operators, longest first.
var pep440Operators = []string{"===", "==", "~=", "!=", "<=", ">=", "<", ">"}

// specifierSet reports whether s is a PEP 440 specifier set: empty, or
// clauses separated by ',', each an operator and a version without blanks
// (blanks may separate the two). guess is lenient on operators, so only
// such a set is passed to it.
func specifierSet(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	for clause := range strings.SplitSeq(s, ",") {
		clause = strings.TrimSpace(clause)
		op := ""
		for _, o := range pep440Operators {
			if strings.HasPrefix(clause, o) {
				op = o
				break
			}
		}
		if op == "" {
			return false
		}
		v := strings.TrimLeft(clause[len(op):], " \t")
		if v == "" {
			return false
		}
		for i := range len(v) {
			if ch := v[i]; !isAlnum(ch) && strings.IndexByte("._+!*-", ch) < 0 {
				return false
			}
		}
	}
	return true
}
