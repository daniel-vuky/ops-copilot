package manifest

import (
	"io"
	"strconv"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// parseGoMod reads a go.mod with a line scanner (ADR 0016 decision 4). It
// must have a module line. require lines and blocks give the packages,
// "// indirect" included; quoted paths are accepted. "replace old [v] =>
// new v" replaces the module (only that version of it when the left side
// has one), and a replacement with a local path drops it. go, toolchain,
// godebug, tool, ignore, exclude and retract are ignored; any other
// directive refuses the file. Every directive may come in line or block
// form. Exact; the Collector strips the leading 'v'.
//
// Replacements may follow the requires they apply to, so both are kept
// until the end: each is checked as it arrives, its strings are copied out
// of the line, and at most stacks.MaxFilePackages distinct requires and
// as many replacements are kept, else the file is refused with
// ReasonTooMany.
func parseGoMod(r io.Reader, c *stacks.Collector) error {
	lr := newLineReader(r)
	m := goMod{
		seen:     make(map[goModKey]bool),
		replaces: make(map[goModKey]goReplacement),
	}
	var toks []goToken
	block, blockLine := "", 0 // the directive of the open block and its line
	for {
		line, ok, err := lr.next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		n := lr.number()
		toks, err = goTokens(toks[:0], line, n)
		if err != nil {
			return err
		}
		if len(toks) == 0 {
			continue
		}
		if block != "" {
			if len(toks) == 1 && toks[0].is(")") {
				block = ""
				continue
			}
			if hasParen(toks) {
				return lineError(stacks.ReasonUnknownFormat, n)
			}
			if err := m.directive(block, toks, n); err != nil {
				return err
			}
			continue
		}

		dir := toks[0]
		if dir.quoted || !goDirectives[dir.text] {
			return lineError(stacks.ReasonUnknownFormat, n)
		}
		args := toks[1:]
		if len(args) > 0 && args[0].is("(") {
			switch {
			case len(args) == 1:
				block, blockLine = dir.text, n
			case len(args) == 2 && args[1].is(")"):
				// An empty block on one line.
			default:
				return lineError(stacks.ReasonUnknownFormat, n)
			}
			continue
		}
		if hasParen(toks) {
			return lineError(stacks.ReasonUnknownFormat, n)
		}
		if err := m.directive(dir.text, args, n); err != nil {
			return err
		}
	}
	if block != "" {
		return lineError(stacks.ReasonUnknownFormat, blockLine)
	}
	if !m.module {
		return unknownFormat()
	}
	return m.collect(c)
}

// goDirectives are the go.mod directives: true for every one the parser
// knows, read or ignored.
var goDirectives = map[string]bool{
	"module": true, "require": true, "replace": true,
	"go": true, "toolchain": true, "godebug": true, "tool": true,
	"ignore": true, "exclude": true, "retract": true,
}

// goMod is the state of a go.mod being read.
type goMod struct {
	module   bool
	requires []goRequire
	seen     map[goModKey]bool // the requires' keys
	replaces map[goModKey]goReplacement
}

// goModKey is a module path and a version (normalised), or "" for any
// version on the left side of a replace.
type goModKey struct {
	path, version string
}

// goRequire is one distinct require, with the line it was first given on.
type goRequire struct {
	key  goModKey
	raw  string // the version as written
	line int
}

// goReplacement is the right side of a replace: a module and version, or
// drop for a local path (or a version without its shape).
type goReplacement struct {
	path, version string
	drop          bool
}

// directive reads the arguments of one directive on line n, in line or
// block form.
func (m *goMod) directive(dir string, args []goToken, n int) error {
	switch dir {
	case "module":
		if len(args) != 1 {
			return lineError(stacks.ReasonUnknownFormat, n)
		}
		m.module = true
	case "require":
		return m.require(args, n)
	case "replace":
		return m.replace(args, n)
	}
	// go, toolchain, godebug, tool, ignore, exclude, retract.
	return nil
}

// require reads "path version".
func (m *goMod) require(args []goToken, n int) error {
	if len(args) != 2 {
		return lineError(stacks.ReasonUnknownFormat, n)
	}
	path, version := args[0].text, args[1].text
	if !registryVersion(version) {
		return nil
	}
	if err := checkGoEntry(path, version, n); err != nil {
		return err
	}
	k := goModKey{path: path, version: stacks.NormalizeVersion(stacks.Go, version)}
	if m.seen[k] {
		return nil
	}
	if len(m.requires) == stacks.MaxFilePackages {
		return lineError(stacks.ReasonTooMany, n)
	}
	k.path, k.version = strings.Clone(k.path), strings.Clone(k.version)
	m.seen[k] = true
	m.requires = append(m.requires, goRequire{key: k, raw: strings.Clone(version), line: n})
	return nil
}

// replace reads "old [version] => new [version]".
func (m *goMod) replace(args []goToken, n int) error {
	arrow := -1
	for i, t := range args {
		if t.is("=>") {
			arrow = i
			break
		}
	}
	if arrow < 0 {
		return lineError(stacks.ReasonUnknownFormat, n)
	}
	left, right := args[:arrow], args[arrow+1:]
	if len(left) < 1 || len(left) > 2 || len(right) < 1 || len(right) > 2 {
		return lineError(stacks.ReasonUnknownFormat, n)
	}
	k := goModKey{path: left[0].text}
	if len(left) == 2 {
		k.version = stacks.NormalizeVersion(stacks.Go, left[1].text)
	}
	if !stacks.CheckEntry(stacks.Package{Ecosystem: stacks.Go, Name: k.path, Version: k.version, Guessed: true}) {
		// No require can match it: it changes nothing.
		return nil
	}

	var rep goReplacement
	switch {
	case len(right) == 1:
		// A local path: the module is not fetched from a registry.
		rep.drop = true
	case !registryVersion(right[1].text):
		rep.drop = true
	default:
		rep.path, rep.version = right[0].text, right[1].text
		if err := checkGoEntry(rep.path, rep.version, n); err != nil {
			return err
		}
		rep.path, rep.version = strings.Clone(rep.path), strings.Clone(rep.version)
	}
	if _, ok := m.replaces[k]; !ok && len(m.replaces) == stacks.MaxFilePackages {
		return lineError(stacks.ReasonTooMany, n)
	}
	// The key is copied even when present: a map assignment stores the
	// new key's string. A repeated replace is an error in Go; the last
	// one is kept.
	k.path, k.version = strings.Clone(k.path), strings.Clone(k.version)
	m.replaces[k] = rep
	return nil
}

// collect adds each require, replaced as the replaces say, to c in the
// order of the requires. A replace of the require's version beats one of
// any version.
func (m *goMod) collect(c *stacks.Collector) error {
	for _, req := range m.requires {
		path, version := req.key.path, req.raw
		rep, ok := m.replaces[req.key]
		if !ok {
			rep, ok = m.replaces[goModKey{path: req.key.path}]
		}
		if ok {
			if rep.drop {
				continue
			}
			path, version = rep.path, rep.version
		}
		if err := c.Add(stacks.Package{Ecosystem: stacks.Go, Name: path, Version: version}, req.line); err != nil {
			return err
		}
	}
	return nil
}

// checkGoEntry refuses an entry the Collector would refuse, as it
// arrives, so nothing over the bounds is kept.
func checkGoEntry(path, version string, n int) error {
	p := stacks.Package{Ecosystem: stacks.Go, Name: path, Version: stacks.NormalizeVersion(stacks.Go, version)}
	if !stacks.CheckEntry(p) {
		return lineError(stacks.ReasonBadEntry, n)
	}
	return nil
}

// goToken is one token of a go.mod line: a word, '(' or ')', or a quoted
// string, unquoted.
type goToken struct {
	text   string
	quoted bool
}

// is reports whether t is the unquoted word s.
func (t goToken) is(s string) bool {
	return !t.quoted && t.text == s
}

// hasParen reports whether toks hold an unquoted '(' or ')'.
func hasParen(toks []goToken) bool {
	for _, t := range toks {
		if t.is("(") || t.is(")") {
			return true
		}
	}
	return false
}

// goTokens appends the tokens of line n to toks, as Go's modfile lexer
// splits them: blanks separate words; '(' and ')' are tokens of their
// own; "//" starts a comment; "…" (with Go escapes) and `…` are quoted
// strings. An unclosed or invalid quoted string refuses the file. It is
// linear in len(line).
func goTokens(toks []goToken, line string, n int) ([]goToken, error) {
	i := 0
	for i < len(line) {
		ch := line[i]
		switch {
		case ch == ' ' || ch == '\t':
			i++
		case strings.HasPrefix(line[i:], "//"):
			return toks, nil
		case ch == '(' || ch == ')':
			toks = append(toks, goToken{text: line[i : i+1]})
			i++
		case ch == '"':
			end := i + 1
			for end < len(line) && line[end] != '"' {
				if line[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(line) {
				return nil, lineError(stacks.ReasonUnknownFormat, n)
			}
			s, err := strconv.Unquote(line[i : end+1])
			if err != nil {
				return nil, lineError(stacks.ReasonUnknownFormat, n)
			}
			toks = append(toks, goToken{text: s, quoted: true})
			i = end + 1
		case ch == '`':
			end := strings.IndexByte(line[i+1:], '`')
			if end < 0 {
				return nil, lineError(stacks.ReasonUnknownFormat, n)
			}
			toks = append(toks, goToken{text: line[i+1 : i+1+end], quoted: true})
			i += end + 2
		default:
			start := i
			for i < len(line) {
				ch := line[i]
				if ch == ' ' || ch == '\t' || ch == '(' || ch == ')' || strings.HasPrefix(line[i:], "//") {
					break
				}
				i++
			}
			toks = append(toks, goToken{text: line[start:i]})
		}
	}
	return toks, nil
}
