package manifest

import (
	"strconv"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// goPkg returns an exact Go package.
func goPkg(name, version string) stacks.Package {
	return stacks.Package{Ecosystem: stacks.Go, Name: name, Version: version}
}

func TestGoModFixture(t *testing.T) {
	t.Parallel()

	got, err := parse(stacks.GoMod, string(readFixture(t, "basic-go.mod")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	wantPackages(t, got, []stacks.Package{
		goPkg("example.test/single", "1.0.0"),
		goPkg("example.test/direct", "1.2.3"),
		goPkg("example.test/indirect", "0.4.0"),
		goPkg("example.test/quoted", "2.0.0+incompatible"),
		goPkg("example.test/raw", "0.0.0-20240101000000-0123456789ab"),
		goPkg("example.test/fork", "1.2.0"),
		goPkg("example.test/fork-any", "2.0.0"),
		goPkg("example.test/other-version", "1.1.0"),
	})
}

func TestGoMod(t *testing.T) {
	t.Parallel()

	const mod = "module example.test/app\n\n"
	a := goPkg("example.test/a", "1.0.0")
	tests := []struct {
		name   string
		in     string
		want   []stacks.Package
		reason string
		line   int
	}{
		{name: "module only", in: "module example.test/app\n", want: []stacks.Package{}},
		{name: "quoted module", in: "module \"example.test/app\"\n", want: []stacks.Package{}},
		{
			name: "require with and without // indirect",
			in:   mod + "require example.test/a v1.0.0 // indirect\nrequire example.test/b v2.0.0\n",
			want: []stacks.Package{a, goPkg("example.test/b", "2.0.0")},
		},
		{
			name: "require block, comments and blank lines",
			in:   mod + "require (\n\t// a comment\n\n\texample.test/a v1.0.0\n)\n",
			want: []stacks.Package{a},
		},
		{name: "empty block on one line", in: mod + "require ()\n", want: []stacks.Package{}},
		{
			name: "replace before require",
			in:   mod + "replace example.test/a v1.0.0 => example.test/b v1.2.0\nrequire example.test/a v1.0.0\n",
			want: []stacks.Package{goPkg("example.test/b", "1.2.0")},
		},
		{
			name: "replace of another version leaves the module",
			in:   mod + "require example.test/a v1.0.0\nreplace example.test/a v0.9.0 => example.test/b v1.2.0\n",
			want: []stacks.Package{a},
		},
		{
			name: "a versioned replace beats an unversioned one",
			in: mod + "require example.test/a v1.0.0\n" +
				"replace example.test/a => example.test/any v3.0.0\n" +
				"replace example.test/a v1.0.0 => example.test/one v4.0.0\n",
			want: []stacks.Package{goPkg("example.test/one", "4.0.0")},
		},
		{
			name: "local path replacements drop the module",
			in: mod + "require (\n\texample.test/a v1.0.0\n\texample.test/b v1.0.0\n\texample.test/c v1.0.0\n)\n" +
				"replace example.test/a => ./a\nreplace example.test/b v1.0.0 => /abs/b\nreplace (\n\texample.test/c => ../c\n)\n",
			want: []stacks.Package{},
		},
		{
			name: "two requires replaced by one module collapse",
			in: mod + "require (\n\texample.test/a v1.0.0\n\texample.test/b v1.0.0\n)\n" +
				"replace (\n\texample.test/a => example.test/x v1.0.0\n\texample.test/b => example.test/x v1.0.0\n)\n",
			want: []stacks.Package{goPkg("example.test/x", "1.0.0")},
		},
		{
			name: "ignored directives in line and block form",
			in: mod + "go 1.24\ntoolchain go1.24.3\ngodebug default=go1.21\ngodebug (\n\tpanicnil=1\n)\n" +
				"tool example.test/t\ntool (\n\texample.test/u\n)\nexclude example.test/a v0.1.0\n" +
				"exclude (\n\texample.test/a v0.2.0\n)\nretract v1.0.1\nretract (\n\t[v1.0.0, v1.0.1] // bad\n)\n" +
				"ignore ./x\nignore (\n\t./y\n)\ngo (\n\t1.24\n)\ntoolchain (\n\tgo1.24.3\n)\n",
			want: []stacks.Package{},
		},
		{
			name: "duplicates collapsed",
			in:   mod + "require example.test/a v1.0.0\nrequire (\n\texample.test/a v1.0.0 // indirect\n)\n",
			want: []stacks.Package{a},
		},
		{
			name: "a version without its shape is skipped",
			in:   mod + "require example.test/a master\nrequire example.test/b v1.0.0\n",
			want: []stacks.Package{goPkg("example.test/b", "1.0.0")},
		},
		{
			name: "a replacement version without its shape drops the module",
			in:   mod + "require example.test/a v1.0.0\nreplace example.test/a => example.test/b master\n",
			want: []stacks.Package{},
		},
		{
			name: "module after require",
			in:   "require example.test/a v1.0.0\nmodule example.test/app\n",
			want: []stacks.Package{a},
		},
		{name: "empty file", in: "", reason: stacks.ReasonUnknownFormat},
		{name: "no module line", in: "go 1.24\nrequire example.test/a v1.0.0\n", reason: stacks.ReasonUnknownFormat},
		{name: "unknown directive", in: mod + "frobnicate x\n", reason: stacks.ReasonUnknownFormat, line: 3},
		{name: "require without a version", in: mod + "require example.test/a\n", reason: stacks.ReasonUnknownFormat, line: 3},
		{name: "require with three tokens", in: mod + "require example.test/a v1.0.0 x\n", reason: stacks.ReasonUnknownFormat, line: 3},
		{name: "block line without a version", in: mod + "require (\n\texample.test/a\n)\n", reason: stacks.ReasonUnknownFormat, line: 4},
		{name: "unclosed block", in: mod + "require (\n\texample.test/a v1.0.0\n", reason: stacks.ReasonUnknownFormat, line: 3},
		{name: "nested block", in: mod + "require (\nrequire (\n)\n)\n", reason: stacks.ReasonUnknownFormat, line: 4},
		{name: "stray close", in: mod + ")\n", reason: stacks.ReasonUnknownFormat, line: 3},
		{name: "replace without =>", in: mod + "replace example.test/a example.test/b v1.0.0\n", reason: stacks.ReasonUnknownFormat, line: 3},
		{name: "replace with nothing after =>", in: mod + "replace example.test/a =>\n", reason: stacks.ReasonUnknownFormat, line: 3},
		{name: "unclosed quote", in: mod + "require \"example.test/a v1.0.0\n", reason: stacks.ReasonUnknownFormat, line: 3},
		{name: "bad escape in a quote", in: mod + "require \"example.test/\\q\" v1.0.0\n", reason: stacks.ReasonUnknownFormat, line: 3},
		{name: "a path with a control byte", in: mod + "require example.test/\x01 v1.0.0\n", reason: stacks.ReasonBadEntry, line: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(stacks.GoMod, tt.in)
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

func FuzzGoMod(f *testing.F) {
	f.Add(readFixture(f, "basic-go.mod"))
	f.Add([]byte("module m\nrequire (\n\t\"a\" v1.0.0 // indirect\n)\nreplace a v1.0.0 => b v1.2.0\n"))
	f.Fuzz(func(t *testing.T, data []byte) { fuzzParse(t, stacks.GoMod, data) })
}

// TestGoModCaps checks the caps on the requires and replacements a go.mod
// keeps until its end (ADR 0016 decision 8).
func TestGoModCaps(t *testing.T) {
	t.Parallel()

	require := func(i int) string { return "require example.test/p" + strconv.Itoa(i) + " v1.0.0" }
	replace := func(i int) string { return "replace example.test/p" + strconv.Itoa(i) + " => example.test/x v1.0.0" }
	tests := []struct {
		name   string
		item   func(int) string
		n      int
		tail   string
		want   int
		reason string
	}{
		{name: "20,000 requires", item: require, n: stacks.MaxFilePackages, want: stacks.MaxFilePackages},
		{name: "20,001 requires", item: require, n: stacks.MaxFilePackages + 1, reason: stacks.ReasonTooMany},
		{
			// The cap counts before replacements: the local replace
			// below would drop p0, but the file is refused first.
			name: "20,001 requires and a local replace", item: require, n: stacks.MaxFilePackages + 1,
			tail: "\nreplace example.test/p0 => ../x\n", reason: stacks.ReasonTooMany,
		},
		{name: "20,000 replacements", item: replace, n: stacks.MaxFilePackages, want: 0},
		{name: "20,001 replacements", item: replace, n: stacks.MaxFilePackages + 1, reason: stacks.ReasonTooMany},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gen := &genReader{head: "module example.test/app\n", sep: "\n", tail: tt.tail, n: tt.n, item: tt.item}
			got, err := New().Parse(stacks.GoMod, gen)
			if tt.reason != "" {
				wantReason(t, err, tt.reason)
				// Line 1 is the module line.
				wantLine(t, err, 1+stacks.MaxFilePackages+1)
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if len(got) != tt.want {
				t.Fatalf("%d packages, want %d", len(got), tt.want)
			}
		})
	}
}
