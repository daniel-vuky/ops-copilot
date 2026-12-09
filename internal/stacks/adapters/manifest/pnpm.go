package manifest

import (
	"errors"
	"io"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// parsePnpmLock reads a pnpm-lock.yaml with a line scanner, never a YAML
// library (ADR 0016 decision 4 and Option D).
//
// A "---" line starts a document; each document is scanned on its own, and
// the answer is the last one's: a "---" discards the packages and the
// format refusal of the documents before it, which hold pnpm's own
// environment. A line too long or input that is not UTF-8 refuses the
// file wherever it is.
//
// In a document, lockfileVersion (an inline scalar, quoted or not; 5.x,
// 6.x or 9.x) must come before packages, whose line has no value. Each
// 2-space key line under packages must end at its ':'; anchors, aliases,
// tags, flow collections, scalars and "? " keys there refuse the file, so
// nothing is resolved and no alias can expand. Every other column-0 key
// and its block, and every line deeper than the package keys, are skipped
// unread. Exact.
func parsePnpmLock(r io.Reader, c *stacks.Collector) error {
	lr := newLineReader(r)
	var doc pnpmDoc
	for {
		line, ok, err := lr.next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		n := lr.number()
		if rest, ok := strings.CutPrefix(line, "---"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
			// A leading "---" opens the first document: resetting an
			// empty one changes nothing.
			c.Reset()
			doc = pnpmDoc{}
			if !commentOrBlank(rest) {
				doc.err = lineError(stacks.ReasonYAMLFeature, n)
			}
			continue
		}
		if doc.err != nil || commentOrBlank(line) {
			continue
		}
		if err := doc.line(line, n, c); err != nil {
			var pe *stacks.ParseError
			if !errors.As(err, &pe) {
				return err
			}
			// A refusal of this document stands unless a later one
			// starts.
			doc.err = err
		}
	}
	if doc.err != nil {
		return doc.err
	}
	if doc.version == 0 {
		return unknownFormat()
	}
	return nil
}

// pnpmDoc is the state of the pnpm document being scanned.
type pnpmDoc struct {
	version    int  // 5, 6 or 9 once lockfileVersion is read, else 0
	versionSet bool // lockfileVersion was given
	packages   bool // the packages key was given
	inPackages bool // the lines are in the packages block
	err        error
}

// line reads one line of the document that is neither blank nor a comment.
func (d *pnpmDoc) line(line string, n int, c *stacks.Collector) error {
	if line[0] != ' ' && line[0] != '\t' {
		d.inPackages = false
		if rest, ok := strings.CutPrefix(line, "lockfileVersion:"); ok {
			if d.versionSet {
				return lineError(stacks.ReasonUnknownFormat, n)
			}
			d.versionSet = true
			v, err := pnpmVersion(strings.TrimSpace(rest), n)
			d.version = v
			return err
		}
		if rest, ok := strings.CutPrefix(line, "packages:"); ok {
			if d.packages || d.version == 0 {
				return lineError(stacks.ReasonUnknownFormat, n)
			}
			d.packages = true
			if !noValue(rest) {
				return lineError(stacks.ReasonYAMLFeature, n)
			}
			d.inPackages = true
		}
		// Any other column-0 key and its block are skipped unread.
		return nil
	}
	if !d.inPackages {
		return nil
	}

	sp := indent(line)
	switch {
	case sp > 2:
		// Deeper than the package keys: skipped unread.
		return nil
	case sp < 2 || line[sp] == '\t':
		return lineError(stacks.ReasonUnknownFormat, n)
	}
	key, err := pnpmKeyLine(strings.TrimRight(line[2:], " \t"), n)
	if err != nil {
		return err
	}
	name, version, ok := pnpmKey(d.version, key)
	if !ok {
		// A git or tarball entry, or another key without its version's
		// shape.
		return nil
	}
	return c.Add(stacks.Package{Ecosystem: stacks.Npm, Name: name, Version: version}, n)
}

// noValue reports whether the rest of a key line after its ':' is blank,
// or blanks and a comment.
func noValue(rest string) bool {
	s := strings.TrimLeft(rest, " \t")
	return s == "" || (s[0] == '#' && len(s) < len(rest))
}

// pnpmVersion reads the value of lockfileVersion: 5.x, 6.x or 9.x (or the
// bare major), quoted or not. Another number refuses the file with
// ReasonUnsupportedVersion, anything else with ReasonUnknownFormat.
func pnpmVersion(v string, n int) (int, error) {
	if v != "" && (v[0] == '\'' || v[0] == '"') {
		if len(v) < 2 || v[len(v)-1] != v[0] {
			return 0, lineError(stacks.ReasonUnknownFormat, n)
		}
		v = v[1 : len(v)-1]
	}
	major, minor, dot := strings.Cut(v, ".")
	if !digits(major) || (dot && !digits(minor)) {
		return 0, lineError(stacks.ReasonUnknownFormat, n)
	}
	switch major {
	case "5":
		return 5, nil
	case "6":
		return 6, nil
	case "9":
		return 9, nil
	}
	return 0, lineError(stacks.ReasonUnsupportedVersion, n)
}

// digits reports whether s is one or more ASCII digits.
func digits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

// pnpmKeyLine returns the key of a package key line, given without its
// indent and trailing blanks. It must be a plain or quoted scalar ending
// at its ':'. A YAML indicator at its start ('?', anchor, alias, tag, flow
// collection, block scalar, sequence entry) or a value after the ':'
// refuses the file with ReasonYAMLFeature; a line without the ':', an
// unclosed quote or an escape in a double-quoted key with
// ReasonUnknownFormat.
func pnpmKeyLine(k string, n int) (string, error) {
	if strings.IndexByte("?&*!{[|>", k[0]) >= 0 || k == "-" || strings.HasPrefix(k, "- ") {
		return "", lineError(stacks.ReasonYAMLFeature, n)
	}
	var key, rest string
	switch k[0] {
	case '\'':
		end := 1
		var b strings.Builder
		for {
			i := strings.IndexByte(k[end:], '\'')
			if i < 0 {
				return "", lineError(stacks.ReasonUnknownFormat, n)
			}
			b.WriteString(k[end : end+i])
			end += i + 1
			if end < len(k) && k[end] == '\'' {
				// '' is an escaped quote.
				b.WriteByte('\'')
				end++
				continue
			}
			break
		}
		key, rest = b.String(), k[end:]
	case '"':
		i := strings.IndexByte(k[1:], '"')
		if i < 0 {
			return "", lineError(stacks.ReasonUnknownFormat, n)
		}
		key, rest = k[1:1+i], k[2+i:]
		if strings.IndexByte(key, '\\') >= 0 {
			// An escape sequence: pnpm writes none in a package key.
			return "", lineError(stacks.ReasonUnknownFormat, n)
		}
	default:
		for i := 0; i+1 < len(k); i++ {
			if k[i] == ':' && (k[i+1] == ' ' || k[i+1] == '\t') {
				return "", lineError(stacks.ReasonYAMLFeature, n)
			}
		}
		var ok bool
		if key, ok = strings.CutSuffix(k, ":"); !ok {
			return "", lineError(stacks.ReasonUnknownFormat, n)
		}
		return key, nil
	}
	switch {
	case rest == ":":
		return key, nil
	case strings.HasPrefix(rest, ":"):
		return "", lineError(stacks.ReasonYAMLFeature, n)
	}
	return "", lineError(stacks.ReasonUnknownFormat, n)
}

// pnpmKey splits a package key of lockfile major version v into name and
// version: v5 "/name/version" (the version cut at the first '_', which
// starts a peer suffix), v6 "/name@version", v9 "name@version". A "(…)"
// suffix is cut at the first '(' before the split, since suffixes hold
// '@' and '/'. It reports false for a key without its version's shape,
// such as a git or tarball entry, or whose name holds ':'.
func pnpmKey(v int, key string) (name, version string, ok bool) {
	if i := strings.IndexByte(key, '('); i >= 0 {
		key = key[:i]
	}
	switch v {
	case 5:
		rest, ok := strings.CutPrefix(key, "/")
		if !ok {
			return "", "", false
		}
		end := strings.IndexByte(rest, '/')
		if strings.HasPrefix(rest, "@") && end >= 0 {
			// A scoped name holds one '/'.
			next := strings.IndexByte(rest[end+1:], '/')
			if next < 0 {
				return "", "", false
			}
			end += 1 + next
		}
		if end < 0 {
			return "", "", false
		}
		name, version = rest[:end], rest[end+1:]
		if i := strings.IndexByte(version, '_'); i >= 0 {
			version = version[:i]
		}
	case 6:
		rest, ok := strings.CutPrefix(key, "/")
		if !ok {
			return "", "", false
		}
		name, version, ok = cutLastAt(rest)
		if !ok {
			return "", "", false
		}
	default:
		name, version, ok = cutLastAt(key)
		if !ok || strings.HasPrefix(name, "/") {
			return "", "", false
		}
	}
	// No npm name holds ':', so a name with one is a URL cut at an '@'
	// inside it (a tarball key).
	if name == "" || strings.IndexByte(name, ':') >= 0 ||
		!registryVersion(version) || strings.ContainsAny(version, "/:") {
		return "", "", false
	}
	return name, version, true
}

// cutLastAt splits s at its last '@' that is not its first byte (a scoped
// name starts with '@').
func cutLastAt(s string) (before, after string, ok bool) {
	i := strings.LastIndexByte(s, '@')
	if i <= 0 {
		return "", "", false
	}
	return s[:i], s[i+1:], true
}
