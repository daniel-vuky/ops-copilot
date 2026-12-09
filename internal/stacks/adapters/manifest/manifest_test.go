package manifest

import (
	"bytes"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// TestDepthCountedInSkippedMembers checks ADR 0016 decision 8: depth is
// counted on every token, including members the parser skips; 64 levels
// pass and 65 refuse the file.
func TestDepthCountedInSkippedMembers(t *testing.T) {
	t.Parallel()

	// v1Deps returns a v1 package-lock whose dependency a nests n entries
	// deep through dependencies; with empty, the innermost entry also has
	// an empty dependencies object. Its depth is 2n+1, or 2n+2 with empty.
	v1Deps := func(n int, empty bool) string {
		inner := `{"version":"1.0.0"}`
		if empty {
			inner = `{"version":"1.0.0","dependencies":{}}`
		}
		for range n - 1 {
			inner = `{"version":"1.0.0","dependencies":{"a":` + inner + `}}`
		}
		return `{"lockfileVersion":1,"dependencies":{"a":` + inner + `}}`
	}
	tests := []struct {
		name string
		file stacks.FileName
		ok   string // reaches depth 64
		deep string // reaches depth 65
		want int    // packages of ok
	}{
		{
			name: "composer.lock packages entry",
			file: stacks.ComposerLock,
			ok:   `{"packages":[{"name":"a/b","version":"1.0.0","extra":` + nest(61) + `}]}`,
			deep: `{"packages":[{"name":"a/b","version":"1.0.0","extra":` + nest(62) + `}]}`,
			want: 1,
		},
		{
			name: "composer.lock skipped top member",
			file: stacks.ComposerLock,
			ok:   `{"packages":[],"aliases":` + nest(63) + `}`,
			deep: `{"packages":[],"aliases":` + nest(64) + `}`,
		},
		{
			name: "composer.json",
			file: stacks.ComposerJSON,
			ok:   `{"require":{"a/b":"1.0.0"},"autoload":` + nest(63) + `}`,
			deep: `{"require":{"a/b":"1.0.0"},"autoload":` + nest(64) + `}`,
			want: 1,
		},
		{
			name: "package-lock v3 packages entry",
			file: stacks.PackageLock,
			ok:   `{"lockfileVersion":3,"packages":{"node_modules/a":{"version":"1.0.0","engines":` + nest(61) + `}}}`,
			deep: `{"lockfileVersion":3,"packages":{"node_modules/a":{"version":"1.0.0","engines":` + nest(62) + `}}}`,
			want: 1,
		},
		{
			name: "package-lock v3 skipped workspace entry",
			file: stacks.PackageLock,
			ok:   `{"lockfileVersion":3,"packages":{"packages/app":` + nest(62) + `}}`,
			deep: `{"lockfileVersion":3,"packages":{"packages/app":` + nest(63) + `}}`,
		},
		{
			name: "package-lock v1 dependencies",
			file: stacks.PackageLock,
			ok:   v1Deps(31, true),
			deep: v1Deps(32, false),
			want: 1,
		},
		{
			name: "package.json",
			file: stacks.PackageJSON,
			ok:   `{"dependencies":{"a":"1.0.0"},"scripts":` + nest(63) + `}`,
			deep: `{"dependencies":{"a":"1.0.0"},"scripts":` + nest(64) + `}`,
			want: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parse(tt.file, tt.ok)
			if err != nil {
				t.Fatalf("depth 64: %v", err)
			}
			if len(got) != tt.want {
				t.Fatalf("depth 64: %d packages, want %d", len(got), tt.want)
			}
			_, err = parse(tt.file, tt.deep)
			wantReason(t, err, stacks.ReasonTooDeep)
		})
	}
}

// TestDeepTopLevelArrayRefusedAtFirstToken checks the shape is checked at
// the first token, before depth builds.
func TestDeepTopLevelArrayRefusedAtFirstToken(t *testing.T) {
	t.Parallel()

	for _, name := range []stacks.FileName{stacks.ComposerLock, stacks.ComposerJSON, stacks.PackageLock, stacks.PackageJSON} {
		_, err := parse(name, nest(1000))
		wantReason(t, err, stacks.ReasonUnknownFormat)
	}
}

func TestReadFailurePassesThrough(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("connection reset")
	files := map[stacks.FileName]string{
		stacks.ComposerLock: string(readFixture(t, "basic-composer.lock")),
		stacks.ComposerJSON: string(readFixture(t, "basic-composer.json")),
		stacks.PackageLock:  string(readFixture(t, "npm10-package-lock.json")),
		stacks.PackageJSON:  string(readFixture(t, "fixture-package.json")),
		stacks.PnpmLock:     string(readFixture(t, "pnpm9-pnpm-lock.yaml")),
		stacks.YarnLock:     string(readFixture(t, "yarn1-yarn.lock")),
		stacks.GoMod:        string(readFixture(t, "basic-go.mod")),
		stacks.Requirements: string(readFixture(t, "basic-requirements.txt")),
	}
	for name, content := range files {
		for _, cut := range []int{0, 1, len(content) / 2, len(content) - 1, len(content)} {
			t.Run(string(name)+"/"+strconv.Itoa(cut), func(t *testing.T) {
				t.Parallel()
				_, err := New().Parse(name, &failingReader{s: content[:cut], err: sentinel})
				if !errors.Is(err, sentinel) {
					t.Fatalf("err = %v, want the sentinel", err)
				}
				var pe *stacks.ParseError
				if errors.As(err, &pe) {
					t.Fatalf("err = %v is a *ParseError", err)
				}
			})
		}
		t.Run(string(name)+"/unexpected EOF", func(t *testing.T) {
			t.Parallel()
			_, err := New().Parse(name, &failingReader{s: content[:len(content)/2], err: io.ErrUnexpectedEOF})
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
			}
		})
	}
}

func TestPanicIsInternal(t *testing.T) {
	t.Parallel()

	d := &dispatcher{parsers: map[stacks.FileName]parseFunc{
		stacks.PackageJSON: func(io.Reader, *stacks.Collector) error { panic("boom") },
	}}
	got, err := d.Parse(stacks.PackageJSON, strings.NewReader("{}"))
	wantReason(t, err, stacks.ReasonInternal)
	if got != nil {
		t.Fatalf("packages = %v, want nil", got)
	}
}

func TestNonParseErrorWithoutReadFailureIsInternal(t *testing.T) {
	t.Parallel()

	d := &dispatcher{parsers: map[stacks.FileName]parseFunc{
		stacks.PackageJSON: func(io.Reader, *stacks.Collector) error { return errors.New("parser bug") },
	}}
	_, err := d.Parse(stacks.PackageJSON, strings.NewReader("{}"))
	wantReason(t, err, stacks.ReasonInternal)
}

func TestEveryFileNameHasParser(t *testing.T) {
	t.Parallel()

	for _, name := range stacks.FileNames {
		if parsers[name] == nil {
			t.Errorf("no parser for %s", name)
		}
	}
	if len(parsers) != len(stacks.FileNames) {
		t.Errorf("%d parsers, want %d", len(parsers), len(stacks.FileNames))
	}
}

func TestUnknownFileNameIsInternal(t *testing.T) {
	t.Parallel()

	_, err := New().Parse("go.sum", strings.NewReader(""))
	wantReason(t, err, stacks.ReasonInternal)
}

func TestNotUTF8(t *testing.T) {
	t.Parallel()

	for _, name := range stacks.FileNames {
		_, err := parse(name, "{\"a\":\"\xff\"}")
		wantReason(t, err, stacks.ReasonNotUTF8)
		_, err = parse(name, "\xff\xfe{\x00}\x00")
		wantReason(t, err, stacks.ReasonNotUTF8)
	}
	got, err := parse(stacks.PackageJSON, "\uFEFF{\"dependencies\":{\"a\":\"1.0.0\"}}")
	if err != nil {
		t.Fatalf("Parse with a BOM: %v", err)
	}
	wantPackages(t, got, []stacks.Package{{Ecosystem: stacks.Npm, Name: "a", Version: "1.0.0"}})
}

// TestBoundsToEOF reads 10 MB package-lock files to their end (ADR 0016
// decision 8). Not parallel: it measures the heap.
func TestBoundsToEOF(t *testing.T) {
	const size = 10 << 20
	const maxPeak = 64 << 20
	const head = `{"lockfileVersion":3,"packages":{`
	const tail = `}}`

	sized := func(item string) int { return (size - len(head) - len(tail)) / (len(item) + 1) }
	skipped := `"x":{}`
	dup := `"node_modules/a":{"version":"1.0.0"}`
	distinct := func(i int) string { return `"node_modules/p` + strconv.Itoa(i) + `":{"version":"1.0.0"}` }
	distinctBytes := 0
	for i := range stacks.MaxFilePackages {
		distinctBytes += len(distinct(i)) + 1
	}

	tests := []struct {
		name   string
		r      io.Reader
		want   int
		reason string
		size   int // bytes the input holds, when not size
	}{
		{
			name: "skipped keys",
			r: &genReader{head: head, sep: ",", tail: tail, n: sized(skipped),
				item: func(int) string { return skipped }},
		},
		{
			name: "duplicates of one package",
			r: &genReader{head: head, sep: ",", tail: tail, n: sized(dup),
				item: func(int) string { return dup }},
			want: 1,
		},
		{
			name: "20,000 distinct then skipped keys",
			r: &genReader{head: head, sep: ",", tail: tail,
				n: stacks.MaxFilePackages + (size-len(head)-len(tail)-distinctBytes)/(len(skipped)+1),
				item: func(i int) string {
					if i < stacks.MaxFilePackages {
						return distinct(i)
					}
					return skipped
				}},
			want: stacks.MaxFilePackages,
		},
		{
			name: "one 10 MB string in a skipped member",
			r: &genReader{head: `{"lockfileVersion":3,"x":"`, tail: `","packages":{}}`, n: size / 1024,
				item: func(int) string { return strings.Repeat("a", 1024) }},
			size: len(`{"lockfileVersion":3,"x":"`) + size + len(`","packages":{}}`),
		},
		{
			name: "10 MB of blanks between members",
			r: &genReader{head: `{"lockfileVersion":3,`, tail: `"packages":{}}`, n: size / 1024,
				item: func(int) string { return strings.Repeat(" \r\n\t", 256) }},
			size: len(`{"lockfileVersion":3,`) + size + len(`"packages":{}}`),
		},
		{
			name: "20,001 distinct",
			r: &genReader{head: head, sep: ",", tail: tail, n: stacks.MaxFilePackages + 1,
				item: distinct},
			reason: stacks.ReasonTooMany,
		},
	}
	for _, tt := range tests {
		cr := &countingReader{r: tt.r}
		peak := startHeapPeak()
		got, err := New().Parse(stacks.PackageLock, cr)
		p := peak()
		if tt.reason != "" {
			wantReason(t, err, tt.reason)
		} else {
			if err != nil {
				t.Fatalf("%s: Parse: %v", tt.name, err)
			}
			if len(got) != tt.want {
				t.Errorf("%s: %d packages, want %d", tt.name, len(got), tt.want)
			}
			if g, ok := tt.r.(*genReader); ok && (!g.done || len(g.buf) > 0) {
				t.Errorf("%s: not read to the end", tt.name)
			}
			want := size
			if tt.size != 0 {
				want = tt.size
			}
			if cr.n < want-64 || cr.n > want {
				t.Errorf("%s: read %d bytes, want about %d", tt.name, cr.n, want)
			}
		}
		if p > maxPeak {
			t.Errorf("%s: peak heap %d MiB, want under %d MiB", tt.name, p>>20, maxPeak>>20)
		}
		t.Logf("%s: read %d bytes, peak heap %d MiB", tt.name, cr.n, p>>20)
	}
}

// countingReader counts the bytes read from r.
type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// TestImportsOnlyStdlibAndStacks checks the package imports only the
// standard library and internal/stacks (ADR 0016 decision 1).
func TestImportsOnlyStdlibAndStacks(t *testing.T) {
	t.Parallel()

	const stacksPath = "github.com/daniel-vuky/ops-copilot/internal/stacks"
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			first, _, _ := strings.Cut(p, "/")
			if p != stacksPath && strings.Contains(first, ".") {
				t.Errorf("%s imports %s; only the standard library and internal/stacks are allowed", n, p)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no Go files checked")
	}
}

// fuzzParse checks the invariants of every parse: no panic (a panic would
// come back as ReasonInternal), every package passes CheckEntry, at most
// MaxFilePackages packages.
func fuzzParse(t *testing.T, name stacks.FileName, data []byte) {
	got, err := New().Parse(name, bytes.NewReader(data))
	var pe *stacks.ParseError
	if errors.As(err, &pe) && pe.Reason == stacks.ReasonInternal {
		t.Fatalf("internal error (panic?) on %q", data)
	}
	if err != nil && !errors.As(err, &pe) {
		t.Fatalf("err = %v, want a *ParseError", err)
	}
	if len(got) > stacks.MaxFilePackages {
		t.Fatalf("%d packages", len(got))
	}
	for _, p := range got {
		if !stacks.CheckEntry(p) || p.Ecosystem != name.Ecosystem() {
			t.Fatalf("bad package %+v", p)
		}
	}
}

func FuzzComposerLock(f *testing.F) {
	f.Add(readFixture(f, "basic-composer.lock"))
	f.Add([]byte(`{"packages":[{"name":"A/B","version":"v1.0.0"}],"packages-dev":[]}`))
	f.Add([]byte(`{"packages":[{"name":"a/b","version":"1.0.0"}],"packages-dev":null}`))
	f.Fuzz(func(t *testing.T, data []byte) { fuzzParse(t, stacks.ComposerLock, data) })
}

func FuzzComposerJSON(f *testing.F) {
	f.Add(readFixture(f, "basic-composer.json"))
	f.Add([]byte(`{"require":{"a/b":"^1 || dev-main as 1.0.x-dev"}}`))
	f.Fuzz(func(t *testing.T, data []byte) { fuzzParse(t, stacks.ComposerJSON, data) })
}

func FuzzPackageLock(f *testing.F) {
	for _, n := range []string{"npm6-package-lock.json", "npm7-package-lock.json", "npm10-package-lock.json"} {
		f.Add(readFixture(f, n))
	}
	f.Fuzz(func(t *testing.T, data []byte) { fuzzParse(t, stacks.PackageLock, data) })
}

func FuzzPackageJSON(f *testing.F) {
	f.Add(readFixture(f, "fixture-package.json"))
	f.Add([]byte(`{"dependencies":{"a":"npm:@s/b@>= 1.0 || 2.x","c":"latest"}}`))
	f.Fuzz(func(t *testing.T, data []byte) { fuzzParse(t, stacks.PackageJSON, data) })
}
