package manifest

import (
	"io"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// parseComposerLock reads a composer.lock (ADR 0016 decision 4): the
// name and version of each entry of the packages and packages-dev arrays,
// exact. The file must have a packages array; packages-dev may be null. An entry whose version does
// not start with a digit after an optional 'v' (a dev branch) is skipped.
func parseComposerLock(r io.Reader, c *stacks.Collector) error {
	w := newWalker(r)
	sawPackages := false
	err := w.document(func(key string) error {
		entry := func() error { return composerLockEntry(w, c) }
		switch key {
		case "packages":
			sawPackages = true
			return w.array(entry)
		case "packages-dev":
			// Composer writes null here when dev packages are not locked
			// (composer update --no-dev).
			return w.arrayOrNull(entry)
		}
		return w.skip()
	})
	if err != nil {
		return err
	}
	if !sawPackages {
		return unknownFormat()
	}
	return nil
}

// composerLockEntry reads one entry of a composer.lock packages array.
func composerLockEntry(w *walker, c *stacks.Collector) error {
	var name, version string
	err := w.object(func(key string) error {
		var err error
		switch key {
		case "name":
			name, err = w.str()
		case "version":
			version, err = w.str()
		default:
			err = w.skip()
		}
		return err
	})
	if err != nil {
		return err
	}
	if !registryVersion(version) {
		return nil
	}
	return c.Add(stacks.Package{Ecosystem: stacks.Packagist, Name: name, Version: version}, 0)
}

// parseComposerJSON reads a composer.json (ADR 0016 decision 4): the
// require and require-dev objects. A name without '/' is a platform
// package (php, ext-*, hhvm) and is skipped; versions follow guess.
func parseComposerJSON(r io.Reader, c *stacks.Collector) error {
	w := newWalker(r)
	return w.document(func(key string) error {
		if key != "require" && key != "require-dev" {
			return w.skip()
		}
		return w.object(func(name string) error {
			spec, err := w.str()
			if err != nil {
				return err
			}
			if !strings.Contains(name, "/") {
				return nil
			}
			v, exact := guess(stacks.Packagist, stacks.ComposerJSON, spec)
			return c.Add(stacks.Package{Ecosystem: stacks.Packagist, Name: name, Version: v, Guessed: !exact}, 0)
		})
	})
}

// registryVersion reports whether a lockfile version starts with a digit
// after an optional 'v' (ADR 0016 decision 4); any other version, such as
// a dev branch, a git or a file source, is skipped.
func registryVersion(v string) bool {
	if v != "" && v[0] == 'v' {
		v = v[1:]
	}
	return v != "" && isDigit(v[0])
}
