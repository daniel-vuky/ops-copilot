package manifest

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
	"runtime/metrics"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// fixturePackages are the eleven packages of the generated npm, pnpm and
// Yarn fixtures, all exact.
var fixturePackages = []stacks.Package{
	{Ecosystem: stacks.Npm, Name: "@sindresorhus/is", Version: "4.6.0"},
	{Ecosystem: stacks.Npm, Name: "is-number", Version: "4.0.0"},
	{Ecosystem: stacks.Npm, Name: "is-number", Version: "6.0.0"},
	{Ecosystem: stacks.Npm, Name: "is-number", Version: "7.0.0"},
	{Ecosystem: stacks.Npm, Name: "is-odd", Version: "2.0.0"},
	{Ecosystem: stacks.Npm, Name: "is-odd", Version: "3.0.1"},
	{Ecosystem: stacks.Npm, Name: "js-tokens", Version: "4.0.0"},
	{Ecosystem: stacks.Npm, Name: "loose-envify", Version: "1.4.0"},
	{Ecosystem: stacks.Npm, Name: "ms", Version: "2.1.3"},
	{Ecosystem: stacks.Npm, Name: "react", Version: "18.2.0"},
	{Ecosystem: stacks.Npm, Name: "use-sync-external-store", Version: "1.2.0"},
}

// readFixture returns the content of testdata/name.
func readFixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := fs.ReadFile(os.DirFS("testdata"), name)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return b
}

// parse runs New().Parse on s.
func parse(name stacks.FileName, s string) ([]stacks.Package, error) {
	return New().Parse(name, strings.NewReader(s))
}

// wantPackages fails t unless got holds exactly want, in any order.
func wantPackages(t *testing.T, got, want []stacks.Package) {
	t.Helper()
	sortPkgs := func(p []stacks.Package) []stacks.Package {
		p = slices.Clone(p)
		slices.SortFunc(p, func(a, b stacks.Package) int {
			return strings.Compare(a.Name+"@"+a.Version, b.Name+"@"+b.Version)
		})
		return p
	}
	g, w := sortPkgs(got), sortPkgs(want)
	if !slices.Equal(g, w) {
		t.Fatalf("packages =\n%v\nwant\n%v", g, w)
	}
}

// wantReason fails t unless err is a *stacks.ParseError with reason.
func wantReason(t *testing.T, err error, reason string) {
	t.Helper()
	var pe *stacks.ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v, want *ParseError %q", err, reason)
	}
	if pe.Reason != reason {
		t.Fatalf("reason = %q, want %q", pe.Reason, reason)
	}
}

// genReader yields head, then item(0) .. item(n-1) joined by sep, then
// tail, without holding the whole text in memory.
type genReader struct {
	head, sep, tail string
	item            func(i int) string
	n               int

	i    int    // next item
	buf  []byte // pending bytes
	done bool   // tail queued
}

func (g *genReader) Read(p []byte) (int, error) {
	for len(g.buf) == 0 {
		switch {
		case g.head != "":
			g.buf = append(g.buf, g.head...)
			g.head = ""
		case g.i < g.n:
			for g.i < g.n && len(g.buf) < 32<<10 {
				if g.i > 0 {
					g.buf = append(g.buf, g.sep...)
				}
				g.buf = append(g.buf, g.item(g.i)...)
				g.i++
			}
		case !g.done:
			g.buf = append(g.buf, g.tail...)
			g.done = true
		default:
			return 0, io.EOF
		}
	}
	n := copy(p, g.buf)
	g.buf = g.buf[:copy(g.buf, g.buf[n:])]
	return n, nil
}

// failingReader returns the bytes of s, then err.
type failingReader struct {
	s   string
	err error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.s == "" {
		return 0, f.err
	}
	n := copy(p, f.s)
	f.s = f.s[n:]
	return n, nil
}

// startHeapPeak runs a garbage collection, then samples the bytes of heap
// objects every millisecond until the returned function is called, which
// stops the sampling and returns the highest sample above the starting
// heap. (The same as internal/secretfilter's.)
func startHeapPeak() func() uint64 {
	runtime.GC()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	read := func() uint64 {
		metrics.Read(sample)
		return sample[0].Value.Uint64()
	}
	base := read()
	stop, done := make(chan struct{}), make(chan uint64)
	go func() {
		highest := base
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			if v := read(); v > highest {
				highest = v
			}
			select {
			case <-stop:
				done <- highest - base
				return
			case <-tick.C:
			}
		}
	}()
	return func() uint64 {
		close(stop)
		return <-done
	}
}

// nest returns k nested empty JSON arrays.
func nest(k int) string {
	return strings.Repeat("[", k) + strings.Repeat("]", k)
}
