package manifest

import (
	"errors"
	"io"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// parseFunc reads one file from r, already UTF-8 checked, and adds its
// packages to c. It returns a *stacks.ParseError for a file it refuses,
// or the error of r.
type parseFunc func(r io.Reader, c *stacks.Collector) error

// parsers maps each accepted file name to its parser.
var parsers = map[stacks.FileName]parseFunc{
	stacks.ComposerLock: parseComposerLock,
	stacks.ComposerJSON: parseComposerJSON,
	stacks.PackageLock:  parsePackageLock,
	stacks.PackageJSON:  parsePackageJSON,
	stacks.PnpmLock:     parsePnpmLock,
	stacks.YarnLock:     parseYarnLock,
	stacks.GoMod:        parseGoMod,
	stacks.Requirements: parseRequirements,
}

// dispatcher is the stacks.Parser of New: it picks the parser of a file
// name from its table.
type dispatcher struct {
	parsers map[stacks.FileName]parseFunc
}

// New returns the stacks.Parser of the accepted file names.
func New() stacks.Parser {
	return &dispatcher{parsers: parsers}
}

// Parse implements stacks.Parser. A read failure of r is returned as r
// gave it; every other failure is a *stacks.ParseError, ReasonInternal for
// a name without a parser, a panic or an error a parser should not return.
func (d *dispatcher) Parse(name stacks.FileName, r io.Reader) (pkgs []stacks.Package, err error) {
	parse, ok := d.parsers[name]
	if !ok {
		return nil, &stacks.ParseError{Reason: stacks.ReasonInternal}
	}
	src := &sourceReader{r: r}
	defer func() {
		if v := recover(); v != nil {
			pkgs, err = nil, &stacks.ParseError{Reason: stacks.ReasonInternal}
		}
	}()

	c := stacks.NewCollector()
	err = parse(newTextReader(src), c)
	if src.err != nil {
		// The parser's own error, if any, follows from the failed read.
		return nil, src.err
	}
	if err != nil {
		var pe *stacks.ParseError
		if errors.As(err, &pe) {
			return nil, pe
		}
		return nil, &stacks.ParseError{Reason: stacks.ReasonInternal}
	}
	return c.Packages(), nil
}

// sourceReader records the first error other than io.EOF its reader
// returns, so the dispatcher can tell a read failure from a refused file
// whatever the parser made of it.
type sourceReader struct {
	r   io.Reader
	err error
}

func (s *sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && s.err == nil {
		s.err = err
	}
	return n, err
}
