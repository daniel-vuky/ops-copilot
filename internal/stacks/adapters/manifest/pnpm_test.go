package manifest

import (
	"errors"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

func TestPnpmLockFixtures(t *testing.T) {
	t.Parallel()

	for _, f := range []string{
		"pnpm7-pnpm-lock.yaml", "pnpm8-pnpm-lock.yaml", "pnpm9-pnpm-lock.yaml",
		"pnpm10-pnpm-lock.yaml", "pnpm11-pnpm-lock.yaml",
	} {
		t.Run(f, func(t *testing.T) {
			t.Parallel()
			got, err := parse(stacks.PnpmLock, string(readFixture(t, f)))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			wantPackages(t, got, fixturePackages)
		})
	}
}

// TestPnpmLockTwoDocuments reads a copy of web/pnpm-lock.yaml, whose first
// document holds pnpm's own environment (ADR 0016 decision 4).
func TestPnpmLockTwoDocuments(t *testing.T) {
	t.Parallel()

	got, err := parse(stacks.PnpmLock, string(readFixture(t, "pnpm-two-documents.yaml")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	// The second document's packages: section lists 265 keys.
	if len(got) != 265 {
		t.Errorf("%d packages, want 265", len(got))
	}
	sawReact := false
	for _, p := range got {
		if p.Name == "pnpm" || strings.HasPrefix(p.Name, "@pnpm/exe.") {
			t.Errorf("package %s@%s of the first document", p.Name, p.Version)
		}
		if p.Ecosystem != stacks.Npm || p.Guessed {
			t.Errorf("package %+v, want npm and exact", p)
		}
		sawReact = sawReact || p.Name == "react" && p.Version == "19.3.1"
	}
	if !sawReact {
		t.Error("react@19.3.1 of the second document is missing")
	}
}

func TestPnpmLock(t *testing.T) {
	t.Parallel()

	a := stacks.Package{Ecosystem: stacks.Npm, Name: "a", Version: "1.0.0"}
	b := stacks.Package{Ecosystem: stacks.Npm, Name: "b", Version: "2.0.0"}
	scoped := stacks.Package{Ecosystem: stacks.Npm, Name: "@s/c", Version: "3.0.0"}
	const v9 = "lockfileVersion: '9.0'\n\npackages:\n\n"
	tests := []struct {
		name   string
		in     string
		want   []stacks.Package
		reason string
		line   int
	}{
		{
			name: "v5 keys, peer suffix cut at _",
			in: "lockfileVersion: 5.4\n\npackages:\n\n  /a/1.0.0:\n    dev: false\n" +
				"  /@s/c/3.0.0_b@2.0.0:\n    dev: false\n  /b_x/2.0.0_@s+c@3.0.0:\n    dev: false\n",
			want: []stacks.Package{a, scoped, {Ecosystem: stacks.Npm, Name: "b_x", Version: "2.0.0"}},
		},
		{
			name: "v5 bare major",
			in:   "lockfileVersion: 5\npackages:\n  /a/1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "v6 keys, (…) suffix cut before the split at @",
			in: "lockfileVersion: '6.0'\npackages:\n  /a@1.0.0:\n" +
				"  /@s/c@3.0.0(b@2.0.0)(@s/d@1.0.0):\n  /b@2.0.0(@x/y@1.0.0):\n",
			want: []stacks.Package{a, scoped, b},
		},
		{
			name: "v9 keys, quoted or not",
			in:   v9 + "  a@1.0.0:\n  '@s/c@3.0.0':\n  \"b@2.0.0\":\n  'it''s@1.0.0':\n",
			want: []stacks.Package{a, scoped, b, {Ecosystem: stacks.Npm, Name: "it's", Version: "1.0.0"}},
		},
		{
			name: "double-quoted lockfileVersion",
			in:   "lockfileVersion: \"9.0\"\npackages:\n  a@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "snapshots and other column-0 blocks ignored",
			in: "lockfileVersion: '9.0'\nimporters:\n  .:\n    dependencies:\n      z:\n        version: 9.9.9\n" +
				"packages:\n  a@1.0.0:\n    resolution: {integrity: sha512-x}\n" +
				"snapshots:\n  z@9.9.9: {}\n  y@8.8.8:\n",
			want: []stacks.Package{a},
		},
		{
			name: "git and tarball keys skipped",
			in: "lockfileVersion: '6.0'\npackages:\n  github.com/user/repo/0123456789abcdef:\n" +
				"  /x@file:x.tgz:\n  /a@1.0.0:\n  registry.example.test/q@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "v9 git, tarball and dist-tag keys skipped",
			in: v9 + "  github.com/user/repo/0123456789abcdef:\n  x@file:x.tgz:\n" +
				"  y@https://example.test/y.tgz:\n  z@latest:\n  noversion:\n  a@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "tarball keys whose URL ends in @digits skipped",
			in:   v9 + "  vite@https://pkg.pr.new/vite@1234:\n  'x@https://example.test/x@2.0.0':\n  a@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "v6 keys with ':' in the name skipped",
			in:   "lockfileVersion: '6.0'\npackages:\n  /x@https://example.test/x@2.0.0:\n  /a@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "v5 keys with ':' in the name skipped",
			in:   "lockfileVersion: 5.4\npackages:\n  /http:x/1.0.0:\n  /a/1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "a deeper line with a flow collection or an alias is skipped",
			in: v9 + "  a@1.0.0:\n    resolution: {integrity: sha512-x}\n    engines: *e\n" +
				"    cpu: [x64]\n    x: &y z\n    ? q\n",
			want: []stacks.Package{a},
		},
		{
			name: "comments and blank lines",
			in:   "# c\nlockfileVersion: '9.0'\n\npackages:\n# c\n  # c\n\n  a@1.0.0:\n   \n",
			want: []stacks.Package{a},
		},
		{
			name: "packages line with a comment",
			in:   "lockfileVersion: '9.0'\npackages: # c\n  a@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "trailing blanks on key lines",
			in:   "lockfileVersion: '9.0'  \npackages:  \n  a@1.0.0:  \t\n",
			want: []stacks.Package{a},
		},
		{
			name: "duplicates collapsed",
			in:   v9 + "  a@1.0.0:\n  a@1.0.0(b@2.0.0):\n",
			want: []stacks.Package{a},
		},
		{name: "no packages", in: "lockfileVersion: '9.0'\nimporters:\n  .: {}\n", want: []stacks.Package{}},
		{name: "empty packages", in: "lockfileVersion: '9.0'\npackages:\n", want: []stacks.Package{}},
		{
			name: "leading --- opens the first document",
			in:   "---\nlockfileVersion: '9.0'\npackages:\n  a@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "the last document wins",
			in: "---\nlockfileVersion: '9.0'\npackages:\n  pnpm@9.0.0:\n" +
				"---\nlockfileVersion: '9.0'\npackages:\n  a@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "an earlier document's refusal is discarded",
			in: "lockfileVersion: '9.0'\npackages:\n  pnpm@9.0.0: &x\n  b@2.0.0:\n" +
				"---\nlockfileVersion: '9.0'\npackages:\n  a@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name: "an earlier document's unsupported version is discarded",
			in:   "lockfileVersion: '13.0'\n---\nlockfileVersion: '9.0'\npackages:\n  a@1.0.0:\n",
			want: []stacks.Package{a},
		},
		{
			name:   "the last document's refusal stands",
			in:     "lockfileVersion: '9.0'\npackages:\n  a@1.0.0:\n---\nlockfileVersion: '13.0'\n",
			reason: stacks.ReasonUnsupportedVersion, line: 5,
		},
		{
			name:   "an empty last document",
			in:     "lockfileVersion: '9.0'\npackages:\n  a@1.0.0:\n---\n",
			reason: stacks.ReasonUnknownFormat,
		},
		{name: "empty file", in: "", reason: stacks.ReasonUnknownFormat},
		{name: "no lockfileVersion", in: "packages:\n  a@1.0.0:\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "lockfileVersion 13.0", in: "lockfileVersion: '13.0'\n", reason: stacks.ReasonUnsupportedVersion, line: 1},
		{name: "lockfileVersion 7.0", in: "lockfileVersion: 7.0\n", reason: stacks.ReasonUnsupportedVersion, line: 1},
		{name: "lockfileVersion 4", in: "lockfileVersion: 4\n", reason: stacks.ReasonUnsupportedVersion, line: 1},
		{name: "lockfileVersion 9.", in: "lockfileVersion: '9.'\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "lockfileVersion empty", in: "lockfileVersion:\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "lockfileVersion a word", in: "lockfileVersion: nine\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{name: "lockfileVersion unclosed quote", in: "lockfileVersion: '9.0\n", reason: stacks.ReasonUnknownFormat, line: 1},
		{
			name:   "lockfileVersion twice",
			in:     "lockfileVersion: '9.0'\nlockfileVersion: '9.0'\n",
			reason: stacks.ReasonUnknownFormat, line: 2,
		},
		{
			name:   "packages twice",
			in:     "lockfileVersion: '9.0'\npackages:\n  a@1.0.0:\npackages:\n",
			reason: stacks.ReasonUnknownFormat, line: 4,
		},
		{name: "packages with an anchor", in: "lockfileVersion: '9.0'\npackages: &p\n", reason: stacks.ReasonYAMLFeature, line: 2},
		{name: "packages with a flow map", in: "lockfileVersion: '9.0'\npackages: {}\n", reason: stacks.ReasonYAMLFeature, line: 2},
		{name: "packages with an alias", in: "lockfileVersion: '9.0'\npackages: *p\n", reason: stacks.ReasonYAMLFeature, line: 2},
		{name: "packages with a tag", in: "lockfileVersion: '9.0'\npackages: !!map\n", reason: stacks.ReasonYAMLFeature, line: 2},
		{name: "? key", in: v9 + "  ? a@1.0.0\n  : {}\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "anchor on a key line", in: v9 + "  a@1.0.0: &x\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "alias on a key line", in: v9 + "  a@1.0.0: *x\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "tag on a key line", in: v9 + "  a@1.0.0: !t\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "flow value on a key line", in: v9 + "  a@1.0.0: {}\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "scalar value on a key line", in: v9 + "  a@1.0.0: x\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "value after a quoted key", in: v9 + "  'a@1.0.0': x\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "anchor before a key", in: v9 + "  &x a@1.0.0:\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "alias as a key", in: v9 + "  *x :\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "flow key", in: v9 + "  {a: b}:\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "sequence under packages", in: v9 + "  - a@1.0.0:\n", reason: stacks.ReasonYAMLFeature, line: 5},
		{name: "key line without a colon", in: v9 + "  a@1.0.0\n", reason: stacks.ReasonUnknownFormat, line: 5},
		{name: "one-space key line", in: v9 + " a@1.0.0:\n", reason: stacks.ReasonUnknownFormat, line: 5},
		{name: "tab-indented key line", in: v9 + "\ta@1.0.0:\n", reason: stacks.ReasonUnknownFormat, line: 5},
		{name: "unclosed quoted key", in: v9 + "  'a@1.0.0:\n", reason: stacks.ReasonUnknownFormat, line: 5},
		{name: "name with a control byte", in: v9 + "  a\x01b@1.0.0:\n", reason: stacks.ReasonBadEntry, line: 5},
		{
			name:   "packages before lockfileVersion",
			in:     "packages:\n  a@1.0.0:\nlockfileVersion: '9.0'\n",
			reason: stacks.ReasonUnknownFormat, line: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(stacks.PnpmLock, tt.in)
			if tt.reason != "" {
				wantReason(t, err, tt.reason)
				wantLine(t, err, tt.line)
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			wantPackages(t, got, tt.want)
		})
	}
}

func TestPnpmLockAliasFixture(t *testing.T) {
	t.Parallel()

	_, err := parse(stacks.PnpmLock, string(readFixture(t, "pnpm-alias.yaml")))
	wantReason(t, err, stacks.ReasonYAMLFeature)
}

func TestPnpmLockFirstDocument(t *testing.T) {
	t.Parallel()

	second := "---\nlockfileVersion: '9.0'\npackages:\n  a@1.0.0:\n"
	got, err := parse(stacks.PnpmLock, "---\nlockfileVersion: '9.0'\npackages:\n  pnpm@9.0.0: *x\n  b@2.0.0:\n"+second)
	if err != nil {
		t.Fatalf("Parse with an alias in the first document: %v", err)
	}
	wantPackages(t, got, []stacks.Package{{Ecosystem: stacks.Npm, Name: "a", Version: "1.0.0"}})

	long := "---\nlockfileVersion: '9.0'\nx: " + strings.Repeat("y", 70<<10) + "\n"
	_, err = parse(stacks.PnpmLock, long+second)
	wantReason(t, err, stacks.ReasonLineTooLong)
	wantLine(t, err, 3)

	_, err = parse(stacks.PnpmLock, "---\nx: \xff\n"+second)
	wantReason(t, err, stacks.ReasonNotUTF8)
}

// wantLine fails t unless err is a *stacks.ParseError on line (0: any).
func wantLine(t *testing.T, err error, line int) {
	t.Helper()
	var pe *stacks.ParseError
	if line != 0 && errors.As(err, &pe) && pe.Line != line {
		t.Fatalf("line = %d, want %d", pe.Line, line)
	}
}

func FuzzPnpmLock(f *testing.F) {
	for _, n := range []string{
		"pnpm7-pnpm-lock.yaml", "pnpm8-pnpm-lock.yaml", "pnpm9-pnpm-lock.yaml",
		"pnpm11-pnpm-lock.yaml", "pnpm-two-documents.yaml", "pnpm-alias.yaml",
	} {
		f.Add(readFixture(f, n))
	}
	f.Add([]byte("---\nlockfileVersion: 5.4\npackages:\n  /a/1.0.0_b@2.0.0:\n---\nlockfileVersion: '6.0'\npackages:\n  /@s/c@3.0.0(d@1.0.0):\n"))
	f.Fuzz(func(t *testing.T, data []byte) { fuzzParse(t, stacks.PnpmLock, data) })
}
