package manifest

import (
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

func TestPackageLockFixtures(t *testing.T) {
	t.Parallel()

	for _, f := range []string{"npm6-package-lock.json", "npm7-package-lock.json", "npm10-package-lock.json"} {
		t.Run(f, func(t *testing.T) {
			t.Parallel()
			got, err := parse(stacks.PackageLock, string(readFixture(t, f)))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			wantPackages(t, got, fixturePackages)
		})
	}
}

func TestPackageLock(t *testing.T) {
	t.Parallel()

	a := stacks.Package{Ecosystem: stacks.Npm, Name: "a", Version: "1.0.0"}
	tests := []struct {
		name   string
		in     string
		want   []stacks.Package
		reason string
	}{
		{
			name: "v3 skips the root, workspaces, links, git and file entries",
			in: `{"name":"app","lockfileVersion":3,"packages":{
				"":{"name":"app","version":"1.0.0"},
				"packages/app":{"name":"ws","version":"2.0.0"},
				"node_modules/ws":{"resolved":"packages/app","link":true},
				"node_modules/linked":{"version":"1.0.0","link":true},
				"node_modules/g":{"version":"1.0.0","resolved":"git+ssh://git@example.test/g.git#0123"},
				"node_modules/h":{"version":"1.0.0","resolved":"github:user/h#0123"},
				"node_modules/f":{"version":"1.0.0","resolved":"file:../f"},
				"node_modules/nover":{"resolved":"https://registry.npmjs.org/x"},
				"node_modules/a":{"version":"1.0.0","resolved":"https://registry.npmjs.org/a/-/a-1.0.0.tgz"},
				"packages/app/node_modules/b":{"version":"2.0.0"},
				"node_modules/@scope/c":{"version":"3.0.0","link":false},
				"my_node_modules/d":{"version":"4.0.0"},
				"vendor/xnode_modules/g":{"version":"6.0.0"}
			}}`,
			want: []stacks.Package{
				a,
				{Ecosystem: stacks.Npm, Name: "b", Version: "2.0.0"},
				{Ecosystem: stacks.Npm, Name: "@scope/c", Version: "3.0.0"},
			},
		},
		{
			name: "v2 reads packages, not dependencies",
			in: `{"lockfileVersion":2,"packages":{"node_modules/a":{"version":"1.0.0"}},
				"dependencies":{"z":{"version":"9.9.9"}}}`,
			want: []stacks.Package{a},
		},
		{
			name: "v1 reads dependencies recursively, not packages",
			in: `{"lockfileVersion":1,"packages":{"node_modules/z":{"version":"9.9.9"}},
				"dependencies":{
					"a":{"dependencies":{"b":{"version":"2.0.0"}},"version":"1.0.0"},
					"al":{"version":"npm:@scope/real@3.0.0"},
					"g":{"version":"git+https://example.test/g.git#0123"},
					"f":{"version":"file:../f"},
					"t":{"version":"github:user/t#0123"}
				}}`,
			want: []stacks.Package{
				a,
				{Ecosystem: stacks.Npm, Name: "b", Version: "2.0.0"},
				{Ecosystem: stacks.Npm, Name: "@scope/real", Version: "3.0.0"},
			},
		},
		{name: "empty v3", in: `{"lockfileVersion":3}`, want: []stacks.Package{}},
		{name: "no lockfileVersion", in: `{"name":"app"}`, reason: stacks.ReasonUnknownFormat},
		{name: "lockfileVersion 4", in: `{"lockfileVersion":4,"packages":{}}`, reason: stacks.ReasonUnsupportedVersion},
		{name: "lockfileVersion 0", in: `{"lockfileVersion":0}`, reason: stacks.ReasonUnsupportedVersion},
		{name: "lockfileVersion 2.0", in: `{"lockfileVersion":2.0}`, reason: stacks.ReasonUnsupportedVersion},
		{name: "lockfileVersion a string", in: `{"lockfileVersion":"3"}`, reason: stacks.ReasonUnknownFormat},
		{name: "lockfileVersion an object", in: `{"lockfileVersion":{}}`, reason: stacks.ReasonUnknownFormat},
		{
			name:   "lockfileVersion after packages",
			in:     `{"packages":{"node_modules/a":{"version":"1.0.0"}},"lockfileVersion":3}`,
			reason: stacks.ReasonUnknownFormat,
		},
		{
			name:   "lockfileVersion after dependencies",
			in:     `{"dependencies":{},"lockfileVersion":1}`,
			reason: stacks.ReasonUnknownFormat,
		},
		{
			name:   "repeated lockfileVersion",
			in:     `{"lockfileVersion":1,"lockfileVersion":3,"packages":{}}`,
			reason: stacks.ReasonUnknownFormat,
		},
		{name: "packages an array", in: `{"lockfileVersion":3,"packages":[]}`, reason: stacks.ReasonUnknownFormat},
		{
			name:   "entry not an object",
			in:     `{"lockfileVersion":3,"packages":{"node_modules/a":"1.0.0"}}`,
			reason: stacks.ReasonUnknownFormat,
		},
		{
			name:   "version not a string",
			in:     `{"lockfileVersion":3,"packages":{"node_modules/a":{"version":1}}}`,
			reason: stacks.ReasonUnknownFormat,
		},
		{
			name:   "name with a space",
			in:     `{"lockfileVersion":3,"packages":{"node_modules/a b":{"version":"1.0.0"}}}`,
			reason: stacks.ReasonBadEntry,
		},
		{name: "top-level array", in: `[{"lockfileVersion":3}]`, reason: stacks.ReasonUnknownFormat},
		{name: "top-level scalar", in: `3`, reason: stacks.ReasonUnknownFormat},
		{name: "empty file", in: ``, reason: stacks.ReasonInvalidJSON},
		{name: "truncated", in: `{"lockfileVersion":3,"packages":{`, reason: stacks.ReasonInvalidJSON},
		{name: "trailing object", in: `{"lockfileVersion":3} {}`, reason: stacks.ReasonInvalidJSON},
		{name: "trailing garbage", in: `{"lockfileVersion":3} x`, reason: stacks.ReasonInvalidJSON},
		{name: "trailing blanks", in: "{\"lockfileVersion\":3} \r\n\t", want: []stacks.Package{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(stacks.PackageLock, tt.in)
			if tt.reason != "" {
				wantReason(t, err, tt.reason)
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			wantPackages(t, got, tt.want)
		})
	}
}

func TestPackageJSONFixture(t *testing.T) {
	t.Parallel()

	got, err := parse(stacks.PackageJSON, string(readFixture(t, "fixture-package.json")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	wantPackages(t, got, []stacks.Package{
		{Ecosystem: stacks.Npm, Name: "is-odd", Version: "3.0.1"},
		{Ecosystem: stacks.Npm, Name: "is-number", Version: "7.0.0", Guessed: true},
		{Ecosystem: stacks.Npm, Name: "@sindresorhus/is", Version: "4.6.0", Guessed: true},
		{Ecosystem: stacks.Npm, Name: "is-odd", Version: "2.0.0"},
		{Ecosystem: stacks.Npm, Name: "react", Version: "18.2.0"},
		{Ecosystem: stacks.Npm, Name: "use-sync-external-store", Version: "1.2.0"},
		{Ecosystem: stacks.Npm, Name: "ms", Version: "2.1.0", Guessed: true},
	})
}

func TestPackageJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		in     string
		want   []stacks.Package
		reason string
	}{
		{
			name: "non-registry specs skipped, dist-tags unknown",
			in: `{"dependencies":{
					"w":"workspace:*","c":"catalog:","f":"file:../f","g":"git+https://example.test/g.git",
					"gh":"github:user/repo","r":"user/repo","u":"https://example.test/u.tgz",
					"l":"latest","a":"npm:real@^1.2.0","s":"npm:@scope/real@1.0.0","al":"npm:other"
				},
				"optionalDependencies":{"o":"~1"},
				"peerDependencies":{"p":"1.0.0"},
				"name":"app","scripts":{"x":"y"}}`,
			want: []stacks.Package{
				{Ecosystem: stacks.Npm, Name: "l", Version: "", Guessed: true},
				{Ecosystem: stacks.Npm, Name: "real", Version: "1.2.0", Guessed: true},
				{Ecosystem: stacks.Npm, Name: "@scope/real", Version: "1.0.0"},
				{Ecosystem: stacks.Npm, Name: "other", Version: "", Guessed: true},
				{Ecosystem: stacks.Npm, Name: "o", Version: "1", Guessed: true},
			},
		},
		{
			name: "an exact duplicate makes the entry exact",
			in:   `{"dependencies":{"a":"1.0.0"},"devDependencies":{"a":"^1.0.0"}}`,
			want: []stacks.Package{{Ecosystem: stacks.Npm, Name: "a", Version: "1.0.0"}},
		},
		{name: "empty", in: `{}`, want: []stacks.Package{}},
		{name: "dependencies an array", in: `{"dependencies":[]}`, reason: stacks.ReasonUnknownFormat},
		{name: "spec a number", in: `{"dependencies":{"a":1}}`, reason: stacks.ReasonUnknownFormat},
		{name: "top-level array", in: `[]`, reason: stacks.ReasonUnknownFormat},
		{name: "top-level string", in: `"x"`, reason: stacks.ReasonUnknownFormat},
		{name: "trailing content", in: `{}]`, reason: stacks.ReasonInvalidJSON},
		{name: "name with a space", in: `{"dependencies":{"a b":"1.0.0"}}`, reason: stacks.ReasonBadEntry},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(stacks.PackageJSON, tt.in)
			if tt.reason != "" {
				wantReason(t, err, tt.reason)
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			wantPackages(t, got, tt.want)
		})
	}
}
