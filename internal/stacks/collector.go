package stacks

import "strings"

// Collector gathers the packages of one parse (ADR 0016 decisions 4, 6
// and 8). Each Add normalises the entry, checks it, and collapses it with
// an earlier entry of the same ecosystem, name and version; the
// MaxFilePackages+1st distinct entry refuses the file. A Collector is not
// safe for concurrent use. The zero value is an empty Collector.
type Collector struct {
	seen map[pkgKey]int // key -> index in pkgs
	pkgs []Package
}

// pkgKey identifies a distinct package of a file.
type pkgKey struct {
	ecosystem     Ecosystem
	name, version string
}

// NewCollector returns an empty Collector.
func NewCollector() *Collector {
	c := &Collector{}
	c.Reset()
	return c
}

// Add adds p, found on line (0 when no line applies), after normalising
// its name and version. It returns a *ParseError with that line:
// ReasonBadEntry for an entry CheckEntry refuses, ReasonInternal for an
// ecosystem other than npm, Packagist, Go or PyPI (a parser bug), and
// ReasonTooMany for a new distinct entry past MaxFilePackages. A refused
// entry is not added.
//
// An entry equal to an earlier one is collapsed into it; when either is
// exact the kept entry is exact, since one exact occurrence tells the
// version.
func (c *Collector) Add(p Package, line int) error {
	if c.seen == nil {
		c.Reset()
	}
	if !fileEcosystem(p.Ecosystem) {
		return &ParseError{Reason: ReasonInternal, Line: line}
	}
	p.Name = Normalize(p.Ecosystem, p.Name)
	p.Version = NormalizeVersion(p.Ecosystem, p.Version)
	if !CheckEntry(p) {
		return &ParseError{Reason: ReasonBadEntry, Line: line}
	}
	k := pkgKey{ecosystem: p.Ecosystem, name: p.Name, version: p.Version}
	if i, ok := c.seen[k]; ok {
		c.pkgs[i].Guessed = c.pkgs[i].Guessed && p.Guessed
		return nil
	}
	if len(c.pkgs) == MaxFilePackages {
		return &ParseError{Reason: ReasonTooMany, Line: line}
	}
	// Own copies, so a parser's line buffer is not kept alive (and not
	// read after the parser reuses it).
	p.Name = strings.Clone(p.Name)
	p.Version = strings.Clone(p.Version)
	k.name, k.version = p.Name, p.Version
	c.seen[k] = len(c.pkgs)
	c.pkgs = append(c.pkgs, p)
	return nil
}

// Packages returns the distinct packages added since the last Reset, in
// first-seen order; never nil. The slice is the Collector's own: a later
// Add may change it, a later Reset does not.
func (c *Collector) Packages() []Package {
	if c.pkgs == nil {
		return []Package{}
	}
	return c.pkgs
}

// Reset empties c, as when pnpm's next document starts. Slices returned by
// Packages before Reset are left as they were.
func (c *Collector) Reset() {
	c.seen = make(map[pkgKey]int)
	c.pkgs = []Package{}
}
