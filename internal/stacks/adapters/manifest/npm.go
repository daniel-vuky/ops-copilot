package manifest

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// nodeModules marks an installed package in a package-lock v2/v3 key.
const nodeModules = "node_modules/"

// parsePackageLock reads a package-lock.json (ADR 0016 decision 4).
// lockfileVersion must be 1, 2 or 3, given once, before packages and
// dependencies; it decides which of them is read. Versions 2 and 3 read
// packages, version 1 reads dependencies recursively. Exact.
func parsePackageLock(r io.Reader, c *stacks.Collector) error {
	w := newWalker(r)
	version := 0
	err := w.document(func(key string) error {
		switch key {
		case "lockfileVersion":
			if version != 0 {
				return unknownFormat()
			}
			v, err := lockfileVersion(w)
			version = v
			return err
		case "packages":
			switch version {
			case 0:
				return unknownFormat()
			case 2, 3:
				return w.object(func(key string) error { return lockPackage(w, c, key) })
			}
		case "dependencies":
			switch version {
			case 0:
				return unknownFormat()
			case 1:
				return lockDependencies(w, c)
			}
		}
		return w.skip()
	})
	if err != nil {
		return err
	}
	if version == 0 {
		return unknownFormat()
	}
	return nil
}

// lockfileVersion reads the lockfileVersion value: 1, 2 or 3. Another
// number refuses the file with ReasonUnsupportedVersion, anything else
// with ReasonUnknownFormat.
func lockfileVersion(w *walker) (int, error) {
	t, err := w.scalar()
	if err != nil {
		return 0, err
	}
	n, ok := t.(json.Number)
	if !ok {
		return 0, unknownFormat()
	}
	switch n {
	case "1":
		return 1, nil
	case "2":
		return 2, nil
	case "3":
		return 3, nil
	}
	return 0, &stacks.ParseError{Reason: stacks.ReasonUnsupportedVersion}
}

// lockPackage reads the packages entry of key in a v2/v3 lockfile. Keys
// without node_modules/ (the root and workspace members) are skipped, as
// are entries with link: true or a resolved starting with git or file:.
// The name is the entry's name member when present (an alias), else the
// key's last node_modules/ segment.
func lockPackage(w *walker, c *stacks.Collector, key string) error {
	i := lastNodeModules(key)
	if i < 0 {
		return w.skip()
	}
	name := key[i+len(nodeModules):]
	var version, resolved string
	link := false
	err := w.object(func(member string) error {
		var err error
		switch member {
		case "name":
			name, err = w.str()
		case "version":
			version, err = w.str()
		case "resolved":
			resolved, err = w.str()
		case "link":
			var t json.Token
			if t, err = w.scalar(); err == nil {
				b, ok := t.(bool)
				if !ok {
					return unknownFormat()
				}
				link = b
			}
		default:
			err = w.skip()
		}
		return err
	})
	if err != nil {
		return err
	}
	if link || strings.HasPrefix(resolved, "git") || strings.HasPrefix(resolved, "file:") ||
		!registryVersion(version) {
		return nil
	}
	return c.Add(stacks.Package{Ecosystem: stacks.Npm, Name: name, Version: version}, 0)
}

// lastNodeModules returns the index of the last node_modules/ segment of
// key: one at its start or right after a '/', so a folder such as
// my_node_modules/ does not count. It returns -1 when there is none. It is
// linear in len(key).
func lastNodeModules(key string) int {
	last := -1
	for off := 0; off < len(key); {
		j := strings.Index(key[off:], nodeModules)
		if j < 0 {
			break
		}
		i := off + j
		if i == 0 || key[i-1] == '/' {
			last = i
		}
		off = i + 1
	}
	return last
}

// lockDependencies reads a v1 dependencies object, recursively: each
// member is a package whose version, after an npm: alias is resolved,
// must start with a digit, else it is skipped (git, file: and the like).
// Its depth is bounded by the walker's.
func lockDependencies(w *walker, c *stacks.Collector) error {
	return w.object(func(name string) error {
		var version string
		err := w.object(func(member string) error {
			var err error
			switch member {
			case "version":
				version, err = w.str()
			case "dependencies":
				err = lockDependencies(w, c)
			default:
				err = w.skip()
			}
			return err
		})
		if err != nil {
			return err
		}
		if target, v, ok := npmAlias(version); ok {
			name, version = target, v
		}
		if !registryVersion(version) {
			return nil
		}
		return c.Add(stacks.Package{Ecosystem: stacks.Npm, Name: name, Version: version}, 0)
	})
}

// npmAlias splits an npm:real@rest spec into real and rest; rest is ""
// when the spec names no version. It reports false for a spec without the
// npm: prefix.
func npmAlias(spec string) (name, rest string, ok bool) {
	s, ok := strings.CutPrefix(spec, "npm:")
	if !ok {
		return "", "", false
	}
	// A scoped name starts with '@', so the version's '@' is a later one.
	if i := strings.LastIndexByte(s, '@'); i > 0 {
		return s[:i], s[i+1:], true
	}
	return s, "", true
}

// parsePackageJSON reads a package.json (ADR 0016 decision 4): the
// dependencies, devDependencies and optionalDependencies objects. An
// npm:real@range spec names real; a spec that still holds ':' or '/' (a
// workspace, catalog, file, git, user/repo or URL spec) is skipped;
// versions follow guess, so a dist-tag gives "".
func parsePackageJSON(r io.Reader, c *stacks.Collector) error {
	w := newWalker(r)
	return w.document(func(key string) error {
		switch key {
		case "dependencies", "devDependencies", "optionalDependencies":
		default:
			return w.skip()
		}
		return w.object(func(name string) error {
			spec, err := w.str()
			if err != nil {
				return err
			}
			if target, rest, ok := npmAlias(spec); ok {
				name, spec = target, rest
			}
			if strings.ContainsAny(spec, ":/") {
				return nil
			}
			v, exact := guess(stacks.Npm, stacks.PackageJSON, spec)
			return c.Add(stacks.Package{Ecosystem: stacks.Npm, Name: name, Version: v, Guessed: !exact}, 0)
		})
	})
}
