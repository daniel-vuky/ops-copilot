package manifest

import (
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// readLines returns every line of s and the number of the last, or the
// error that stopped the reader.
func readLines(s string) ([]string, int, error) {
	l := newLineReader(strings.NewReader(s))
	var out []string
	for {
		line, ok, err := l.next()
		if err != nil {
			return out, l.number(), err
		}
		if !ok {
			return out, l.number(), nil
		}
		out = append(out, line)
	}
}

func TestLineReader(t *testing.T) {
	t.Parallel()

	maxLine := strings.Repeat("a", stacks.MaxLineBytes)
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{name: "empty", in: "", want: nil},
		{name: "one line with a newline", in: "a\n", want: []string{"a"}},
		{name: "last line without a newline", in: "a\nb", want: []string{"a", "b"}},
		{name: "blank lines", in: "\n\n", want: []string{"", ""}},
		{name: "CRLF", in: "a\r\nb\r\n", want: []string{"a", "b"}},
		{name: "one CR stripped", in: "a\r\r\nb\r", want: []string{"a\r", "b"}},
		{name: "inner CR kept", in: "a\rb\n", want: []string{"a\rb"}},
		{name: "a line of the limit", in: "x\n" + maxLine + "\r\n" + maxLine, want: []string{"x", maxLine, maxLine}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, n, err := readLines(tt.in)
			if err != nil {
				t.Fatalf("next: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("lines = %q, want %q", got, tt.want)
			}
			if n != len(tt.want) {
				t.Fatalf("number = %d, want %d", n, len(tt.want))
			}
		})
	}
}

func TestLineReaderRefusesLongLines(t *testing.T) {
	t.Parallel()

	over := strings.Repeat("a", stacks.MaxLineBytes+1)
	for name, in := range map[string]string{
		"one byte over with a newline":     "x\n" + over + "\n",
		"one byte over with CRLF":          "x\n" + over + "\r\n",
		"one byte over at the end":         "x\n" + over,
		"70 KiB without a newline":         "x\n" + strings.Repeat("b", 70<<10),
		"70 KiB of CRs":                    "x\n" + strings.Repeat("\r", 70<<10) + "\n",
		"limit plus CR CR, then a newline": "x\n" + strings.Repeat("a", stacks.MaxLineBytes) + "\r\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, err := readLines(in)
			wantReason(t, err, stacks.ReasonLineTooLong)
			var pe *stacks.ParseError
			if errors.As(err, &pe) && pe.Line != 2 {
				t.Fatalf("line = %d, want 2", pe.Line)
			}
		})
	}
}

func TestLineReaderPassesReadErrorsThrough(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("connection reset")
	l := newLineReader(&failingReader{s: "a\nb", err: sentinel})
	line, ok, err := l.next()
	if err != nil || !ok || line != "a" {
		t.Fatalf("next = %q, %v, %v; want a", line, ok, err)
	}
	if _, _, err := l.next(); !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the sentinel", err)
	}
}

// TestLineFormatsAcceptCRLF checks a CRLF copy of a fixture of each line
// format gives the same packages (ADR 0016 decision 4).
func TestLineFormatsAcceptCRLF(t *testing.T) {
	t.Parallel()

	for name, f := range map[stacks.FileName]string{
		stacks.PnpmLock:     "pnpm8-pnpm-lock.yaml",
		stacks.YarnLock:     "yarn1-yarn.lock",
		stacks.GoMod:        "basic-go.mod",
		stacks.Requirements: "basic-requirements.txt",
	} {
		t.Run(f, func(t *testing.T) {
			t.Parallel()
			lf := string(readFixture(t, f))
			want, err := parse(name, lf)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if len(want) == 0 {
				t.Fatal("the fixture gives no packages")
			}
			got, err := parse(name, strings.ReplaceAll(lf, "\n", "\r\n"))
			if err != nil {
				t.Fatalf("Parse of the CRLF copy: %v", err)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("CRLF packages =\n%v\nwant\n%v", got, want)
			}
		})
	}
	// Yarn Berry too: its marker is a key line.
	lf := string(readFixture(t, "yarn4-yarn.lock"))
	got, err := parse(stacks.YarnLock, strings.ReplaceAll(lf, "\n", "\r\n"))
	if err != nil {
		t.Fatalf("Parse of the CRLF Berry copy: %v", err)
	}
	wantPackages(t, got, fixturePackages)
}

// TestLineBoundsToEOF reads 10 MB line-based files to their end (ADR 0016
// decision 8). Not parallel: it measures the heap.
func TestLineBoundsToEOF(t *testing.T) {
	const size = 10 << 20
	const maxPeak = 64 << 20
	const pnpmHead = "lockfileVersion: '9.0'\n\npackages:\n\n"
	const yarnHead = "# yarn lockfile v1\n\n"
	const goHead = "module example.test/app\n\n"

	n := func(head, item string) int { return (size - len(head)) / (len(item) + 1) }
	pnpmDup := "  a@1.0.0(b@2.0.0):\n    resolution: {integrity: sha512-x}\n    engines: {node: '>=10'}\n"
	yarnDup := "\"a@^1.0.0\", a@1.0.0:\n  version \"1.0.0\"\n  resolved \"https://registry.npmjs.org/a/-/a-1.0.0.tgz\"\n"
	reqDup := "a==1.0.0 --hash=sha256:0123456789abcdef"
	goDup := "require example.test/a v1.0.0 // indirect"
	long := strings.Repeat("x", 70<<10)

	tests := []struct {
		name   string
		file   stacks.FileName
		r      io.Reader
		want   int
		reason string
		line   int
	}{
		{
			name: "pnpm duplicates", file: stacks.PnpmLock, want: 1,
			r: &genReader{head: pnpmHead, sep: "\n", n: n(pnpmHead, pnpmDup),
				item: func(int) string { return pnpmDup }},
		},
		{
			name: "Yarn 1 duplicates", file: stacks.YarnLock, want: 1,
			r: &genReader{head: yarnHead, sep: "\n", n: n(yarnHead, yarnDup),
				item: func(int) string { return yarnDup }},
		},
		{
			name: "requirements.txt duplicates", file: stacks.Requirements, want: 1,
			r: &genReader{sep: "\n", n: n("", reqDup), item: func(int) string { return reqDup }},
		},
		{
			name: "go.mod duplicates", file: stacks.GoMod, want: 1,
			r: &genReader{head: goHead, sep: "\n", n: n(goHead, goDup), item: func(int) string { return goDup }},
		},
		{
			name: "20,001 distinct pnpm keys", file: stacks.PnpmLock, reason: stacks.ReasonTooMany,
			r: &genReader{head: pnpmHead, sep: "\n", n: stacks.MaxFilePackages + 1,
				item: func(i int) string { return "  p" + strconv.Itoa(i) + "@1.0.0:" }},
			line: 4 + stacks.MaxFilePackages + 1,
		},
		{name: "a 70 KiB pnpm line", file: stacks.PnpmLock, r: strings.NewReader(long), reason: stacks.ReasonLineTooLong, line: 1},
		{name: "a 70 KiB Yarn line", file: stacks.YarnLock, r: strings.NewReader(long), reason: stacks.ReasonLineTooLong, line: 1},
		{name: "a 70 KiB go.mod line", file: stacks.GoMod, r: strings.NewReader(long), reason: stacks.ReasonLineTooLong, line: 1},
		{
			name: "a 70 KiB requirements.txt line", file: stacks.Requirements,
			r: strings.NewReader(long), reason: stacks.ReasonLineTooLong, line: 1,
		},
	}
	for _, tt := range tests {
		cr := &countingReader{r: tt.r}
		peak := startHeapPeak()
		got, err := New().Parse(tt.file, cr)
		p := peak()
		if tt.reason != "" {
			wantReason(t, err, tt.reason)
			wantLine(t, err, tt.line)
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
			if cr.n < size-256 || cr.n > size {
				t.Errorf("%s: read %d bytes, want about %d", tt.name, cr.n, size)
			}
		}
		if p > maxPeak {
			t.Errorf("%s: peak heap %d MiB, want under %d MiB", tt.name, p>>20, maxPeak>>20)
		}
		t.Logf("%s: read %d bytes, peak heap %d MiB", tt.name, cr.n, p>>20)
	}
}
