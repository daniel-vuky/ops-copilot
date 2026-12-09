package stacks_test

import (
	"slices"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

func TestLookupFileName(t *testing.T) {
	t.Parallel()

	accepted := []struct {
		client    string
		want      stacks.FileName
		ecosystem stacks.Ecosystem
		manifest  bool
	}{
		{"composer.lock", stacks.ComposerLock, stacks.Packagist, false},
		{"composer.json", stacks.ComposerJSON, stacks.Packagist, true},
		{"package-lock.json", stacks.PackageLock, stacks.Npm, false},
		{"package.json", stacks.PackageJSON, stacks.Npm, true},
		{"pnpm-lock.yaml", stacks.PnpmLock, stacks.Npm, false},
		{"yarn.lock", stacks.YarnLock, stacks.Npm, false},
		{"go.mod", stacks.GoMod, stacks.Go, false},
		{"requirements.txt", stacks.Requirements, stacks.PyPI, true},
	}
	for _, tc := range accepted {
		got, ok := stacks.LookupFileName(tc.client)
		if !ok || got != tc.want {
			t.Errorf("LookupFileName(%q) = %q, %v; want %q, true", tc.client, got, ok, tc.want)
			continue
		}
		if e := got.Ecosystem(); e != tc.ecosystem {
			t.Errorf("%q.Ecosystem() = %q, want %q", got, e, tc.ecosystem)
		}
		if m := got.Manifest(); m != tc.manifest {
			t.Errorf("%q.Manifest() = %v, want %v", got, m, tc.manifest)
		}
	}

	for _, client := range []string{
		"go.sum", "Package.json", "package.json ", "../package.json", " package.json",
		"PACKAGE-LOCK.JSON", "requirements-dev.txt", "", "dir/go.mod",
	} {
		if got, ok := stacks.LookupFileName(client); ok {
			t.Errorf("LookupFileName(%q) = %q, true; want refused", client, got)
		}
	}
}

func TestFileNamesOrder(t *testing.T) {
	t.Parallel()

	want := []stacks.FileName{
		"composer.lock", "composer.json", "package-lock.json", "package.json",
		"pnpm-lock.yaml", "yarn.lock", "go.mod", "requirements.txt",
	}
	if !slices.Equal(stacks.FileNames, want) {
		t.Errorf("FileNames = %q, want %q", stacks.FileNames, want)
	}
}

func TestParseEcosystem(t *testing.T) {
	t.Parallel()

	for _, s := range []string{"npm", "Packagist", "Go", "PyPI", "Other"} {
		e, ok := stacks.ParseEcosystem(s)
		if !ok || string(e) != s {
			t.Errorf("ParseEcosystem(%q) = %q, %v; want %q, true", s, e, ok, s)
		}
		if got, want := e.Scanned(), s != "Other"; got != want {
			t.Errorf("%q.Scanned() = %v, want %v", e, got, want)
		}
	}
	for _, s := range []string{"NPM", "go", "pypi", "packagist", "other", "", " npm", "Maven"} {
		if e, ok := stacks.ParseEcosystem(s); ok {
			t.Errorf("ParseEcosystem(%q) = %q, true; want refused", s, e)
		}
	}
}
