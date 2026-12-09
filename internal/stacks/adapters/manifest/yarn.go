package manifest

import (
	"io"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// The markers of the two yarn.lock formats (ADR 0016 decision 4).
const (
	yarnV1Marker    = "# yarn lockfile v1"
	yarnBerryMarker = "__metadata:"
)

// yarnFormat is the format of a yarn.lock, known from its marker.
type yarnFormat int

const (
	yarnUnknown yarnFormat = iota
	yarnV1
	yarnBerry
)

// parseYarnLock reads a yarn.lock with a line scanner (ADR 0016 decision
// 4). The file must have the comment line "# yarn lockfile v1" before its
// first entry (Yarn 1) or a "__metadata:" key as its first entry (Berry).
//
// Yarn 1: an entry is a column-0 header of specs ending at ':', then a
// 2-space "version" line. The first spec decides the name and the source:
// an alias@npm:real[@range] spec names real, and a range that still holds a
// protocol (':') or a '/' (git, file:, link:, URLs, user/repo) is skipped.
//
// Berry: name and version come from an entry's 2-space "resolution" line,
// "name@npm:version", cut at a "::" locator binding; any other protocol
// (workspace:, patch:, portal:, file:, git) is skipped.
//
// A version that does not start with a digit after an optional 'v' is
// skipped; every deeper line is ignored. Exact.
func parseYarnLock(r io.Reader, c *stacks.Collector) error {
	lr := newLineReader(r)
	format := yarnUnknown
	var (
		name  string // the current Yarn 1 entry's name, "" when skipped
		inEnt bool   // the lines are in an entry (not __metadata)
	)
	for {
		line, ok, err := lr.next()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		n := lr.number()
		if format == yarnUnknown {
			switch {
			case strings.TrimRight(line, " \t") == yarnV1Marker:
				format = yarnV1
				continue
			case strings.TrimRight(line, " \t") == yarnBerryMarker:
				format = yarnBerry
				continue
			case commentOrBlank(line):
				continue
			}
			// An entry, or any other line, before a marker.
			return lineError(stacks.ReasonUnknownFormat, n)
		}
		if commentOrBlank(line) {
			continue
		}

		if line[0] != ' ' && line[0] != '\t' {
			// A header: a new entry.
			name, inEnt = "", true
			if format == yarnBerry {
				inEnt = strings.TrimRight(line, " \t") != yarnBerryMarker
			} else {
				name = yarnV1Name(strings.TrimRight(line, " \t"))
			}
			continue
		}
		if !inEnt || indent(line) != 2 {
			continue
		}
		field := line[2:]

		var pkgName, version string
		if format == yarnV1 {
			v, ok := strings.CutPrefix(field, "version ")
			if !ok || name == "" {
				continue
			}
			pkgName, version = name, unquote(strings.TrimSpace(v))
			// Only the first version line of an entry counts.
			name = ""
		} else {
			v, ok := strings.CutPrefix(field, "resolution:")
			if !ok {
				continue
			}
			res := unquote(strings.TrimSpace(v))
			i := strings.IndexByte(res[min(1, len(res)):], '@') + 1
			if i <= 0 {
				continue
			}
			version, ok = strings.CutPrefix(res[i+1:], "npm:")
			if !ok {
				continue
			}
			// A locator binding ("::__archiveUrl=…") follows the version
			// when the tarball URL is not the registry's usual one.
			version, _, _ = strings.Cut(version, "::")
			pkgName = res[:i]
		}
		if !registryVersion(version) {
			continue
		}
		if err := c.Add(stacks.Package{Ecosystem: stacks.Npm, Name: pkgName, Version: version}, n); err != nil {
			return err
		}
	}
	if format == yarnUnknown {
		return unknownFormat()
	}
	return nil
}

// yarnV1Name returns the package name of a Yarn 1 entry header (without
// trailing blanks), from its first spec, or "" when the entry is skipped:
// a header without ':' at its end or without a name, or a range that is
// not the registry's.
func yarnV1Name(header string) string {
	h, ok := strings.CutSuffix(header, ":")
	if !ok || h == "" {
		return ""
	}
	var spec string
	if h[0] == '"' {
		i := strings.IndexByte(h[1:], '"')
		if i < 0 {
			return ""
		}
		spec = h[1 : 1+i]
	} else {
		spec, _, _ = strings.Cut(h, ",")
		spec = strings.TrimSpace(spec)
	}
	if spec == "" {
		return ""
	}
	// The name's '@' is not its first byte (a scoped name starts with '@').
	i := strings.IndexByte(spec[1:], '@') + 1
	if i <= 0 {
		return ""
	}
	name, rng := spec[:i], spec[i+1:]
	if r, ok := strings.CutPrefix(rng, "npm:"); ok {
		// alias@npm:real@range names real; alias@npm:real, without a
		// range, names real too (Yarn 1 reads it as real@latest).
		if aliased, after, ok := cutLastAt(r); ok {
			name, rng = aliased, after
		} else {
			name, rng = r, ""
		}
	}
	// No npm name holds ':', so an alias naming one points at a URL or a
	// file, in either alias form.
	if strings.IndexByte(name, ':') >= 0 {
		return ""
	}
	if strings.ContainsAny(rng, ":/") {
		return ""
	}
	return name
}

// unquote returns s without the double quotes around it, if it has them.
func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}
