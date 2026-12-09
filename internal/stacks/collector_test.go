package stacks_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// wantParseError fails t unless err is a *ParseError with reason and line.
func wantParseError(t *testing.T, err error, reason string, line int) {
	t.Helper()
	var pe *stacks.ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v, want *ParseError %q", err, reason)
	}
	if pe.Reason != reason || pe.Line != line {
		t.Fatalf("ParseError = {%q, %d}, want {%q, %d}", pe.Reason, pe.Line, reason, line)
	}
}

func TestCollectorCollapsesDuplicatesAfterNormalising(t *testing.T) {
	t.Parallel()

	c := stacks.NewCollector()
	adds := []stacks.Package{
		{Ecosystem: stacks.PyPI, Name: "Django", Version: "4.2.0"},
		{Ecosystem: stacks.PyPI, Name: "requests", Version: "2.31.0", Guessed: true},
		{Ecosystem: stacks.PyPI, Name: "django", Version: "4.2.0"},
		{Ecosystem: stacks.PyPI, Name: "Django", Version: "5.0.0"},
		{Ecosystem: stacks.PyPI, Name: "Requests", Version: "2.31.0"},
	}
	for i, p := range adds {
		if err := c.Add(p, i+1); err != nil {
			t.Fatalf("Add(%v): %v", p, err)
		}
	}
	want := []stacks.Package{
		{Ecosystem: stacks.PyPI, Name: "django", Version: "4.2.0"},
		// An exact occurrence of a guessed package makes it exact.
		{Ecosystem: stacks.PyPI, Name: "requests", Version: "2.31.0"},
		{Ecosystem: stacks.PyPI, Name: "django", Version: "5.0.0"},
	}
	if got := c.Packages(); !slices.Equal(got, want) {
		t.Errorf("Packages() = %v, want %v", got, want)
	}
}

func TestCollectorNormalisesVersions(t *testing.T) {
	t.Parallel()

	c := stacks.NewCollector()
	for _, p := range []stacks.Package{
		{Ecosystem: stacks.Go, Name: "golang.org/x/text", Version: "v0.14.0"},
		{Ecosystem: stacks.Go, Name: "golang.org/x/text", Version: "0.14.0"},
	} {
		if err := c.Add(p, 0); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}
	want := []stacks.Package{{Ecosystem: stacks.Go, Name: "golang.org/x/text", Version: "0.14.0"}}
	if got := c.Packages(); !slices.Equal(got, want) {
		t.Errorf("Packages() = %v, want %v", got, want)
	}
}

func TestCollectorCount(t *testing.T) {
	t.Parallel()

	c := stacks.NewCollector()
	for i := range stacks.MaxFilePackages {
		p := stacks.Package{Ecosystem: stacks.Npm, Name: "pkg-" + strconv.Itoa(i), Version: "1.0.0"}
		if err := c.Add(p, i+1); err != nil {
			t.Fatalf("Add #%d: %v", i+1, err)
		}
		// Duplicates never count.
		if err := c.Add(p, i+1); err != nil {
			t.Fatalf("Add duplicate #%d: %v", i+1, err)
		}
	}
	if n := len(c.Packages()); n != stacks.MaxFilePackages {
		t.Fatalf("len(Packages()) = %d, want %d", n, stacks.MaxFilePackages)
	}
	// A duplicate at the bound still passes.
	if err := c.Add(stacks.Package{Ecosystem: stacks.Npm, Name: "pkg-0", Version: "1.0.0"}, 7); err != nil {
		t.Fatalf("Add duplicate at the bound: %v", err)
	}
	err := c.Add(stacks.Package{Ecosystem: stacks.Npm, Name: "one-more", Version: "1.0.0"}, 20001)
	wantParseError(t, err, stacks.ReasonTooMany, 20001)
}

func TestCollectorRefusesBadEntries(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", stacks.MaxNameBytes+1)
	cases := []struct {
		label string
		p     stacks.Package
	}{
		{"513-byte name", stacks.Package{Ecosystem: stacks.Npm, Name: long, Version: "1.0.0"}},
		{"name with a space", stacks.Package{Ecosystem: stacks.Npm, Name: "left pad", Version: "1.0.0"}},
		{"name with é", stacks.Package{Ecosystem: stacks.Npm, Name: "café", Version: "1.0.0"}},
		{"empty name", stacks.Package{Ecosystem: stacks.Npm, Name: "", Version: "1.0.0"}},
		{"name with a tab", stacks.Package{Ecosystem: stacks.Npm, Name: "a\tb", Version: "1.0.0"}},
		{"name with DEL", stacks.Package{Ecosystem: stacks.Npm, Name: "a\x7f", Version: "1.0.0"}},
		{"name with NUL", stacks.Package{Ecosystem: stacks.Npm, Name: "a\x00", Version: "1.0.0"}},
		{"129-byte version", stacks.Package{
			Ecosystem: stacks.Npm, Name: "x", Version: strings.Repeat("1", stacks.MaxVersionBytes+1),
		}},
		{"version with a space", stacks.Package{Ecosystem: stacks.Npm, Name: "x", Version: "1.0 beta"}},
		{"empty version, not guessed", stacks.Package{Ecosystem: stacks.Npm, Name: "x", Version: ""}},
	}
	for _, tc := range cases {
		c := stacks.NewCollector()
		wantParseErrorLabel(t, tc.label, c.Add(tc.p, 3), stacks.ReasonBadEntry, 3)
		if n := len(c.Packages()); n != 0 {
			t.Errorf("%s: %d packages kept, want 0", tc.label, n)
		}
	}
}

// wantParseErrorLabel is wantParseError for one case of a table.
func wantParseErrorLabel(t *testing.T, label string, err error, reason string, line int) {
	t.Helper()
	var pe *stacks.ParseError
	if !errors.As(err, &pe) || pe.Reason != reason || pe.Line != line {
		t.Errorf("%s: err = %v, want *ParseError {%q, %d}", label, err, reason, line)
	}
}

func TestCollectorAcceptsBoundaryEntries(t *testing.T) {
	t.Parallel()

	c := stacks.NewCollector()
	ok := []stacks.Package{
		{Ecosystem: stacks.Npm, Name: strings.Repeat("a", stacks.MaxNameBytes), Version: "1.0.0"},
		{Ecosystem: stacks.Npm, Name: "b", Version: strings.Repeat("1", stacks.MaxVersionBytes)},
		{Ecosystem: stacks.Npm, Name: "c", Version: "", Guessed: true},
		{Ecosystem: stacks.Npm, Name: "!~", Version: "1.0.0"},
	}
	for _, p := range ok {
		if err := c.Add(p, 1); err != nil {
			t.Errorf("Add(%q, %q): %v", p.Name, p.Version, err)
		}
	}
	if n := len(c.Packages()); n != len(ok) {
		t.Errorf("len(Packages()) = %d, want %d", n, len(ok))
	}
}

func TestCollectorRefusesOtherEcosystem(t *testing.T) {
	t.Parallel()

	c := stacks.NewCollector()
	for _, e := range []stacks.Ecosystem{stacks.Other, "Maven", ""} {
		err := c.Add(stacks.Package{Ecosystem: e, Name: "x", Version: "1.0.0"}, 2)
		wantParseErrorLabel(t, string(e), err, stacks.ReasonInternal, 2)
	}
}

func TestCollectorReset(t *testing.T) {
	t.Parallel()

	c := stacks.NewCollector()
	if got := c.Packages(); got == nil || len(got) != 0 {
		t.Fatalf("Packages() of a new Collector = %#v, want empty and not nil", got)
	}
	first := stacks.Package{Ecosystem: stacks.Npm, Name: "pnpm", Version: "9.0.0"}
	if err := c.Add(first, 1); err != nil {
		t.Fatalf("Add: %v", err)
	}
	before := c.Packages()
	c.Reset()
	if got := c.Packages(); len(got) != 0 {
		t.Fatalf("Packages() after Reset = %v, want empty", got)
	}
	// The same entry counts as new after Reset, and the slice returned
	// before Reset is not overwritten.
	second := stacks.Package{Ecosystem: stacks.Npm, Name: "react", Version: "18.2.0"}
	for _, p := range []stacks.Package{second, first} {
		if err := c.Add(p, 1); err != nil {
			t.Fatalf("Add after Reset: %v", err)
		}
	}
	if got, want := c.Packages(), []stacks.Package{second, first}; !slices.Equal(got, want) {
		t.Errorf("Packages() = %v, want %v", got, want)
	}
	if want := []stacks.Package{first}; !slices.Equal(before, want) {
		t.Errorf("slice from before Reset = %v, want %v", before, want)
	}
	// Reset also resets the count.
	for i := range stacks.MaxFilePackages - 2 {
		p := stacks.Package{Ecosystem: stacks.Npm, Name: "p" + strconv.Itoa(i), Version: "1.0.0"}
		if err := c.Add(p, 1); err != nil {
			t.Fatalf("Add #%d after Reset: %v", i, err)
		}
	}
}

func TestCollectorZeroValue(t *testing.T) {
	t.Parallel()

	var c stacks.Collector
	if got := c.Packages(); got == nil || len(got) != 0 {
		t.Fatalf("Packages() of a zero Collector = %#v, want empty and not nil", got)
	}
	p := stacks.Package{Ecosystem: stacks.Npm, Name: "react", Version: "18.2.0"}
	for range 2 {
		if err := c.Add(p, 1); err != nil {
			t.Fatalf("Add on a zero Collector: %v", err)
		}
	}
	if got, want := c.Packages(), []stacks.Package{p}; !slices.Equal(got, want) {
		t.Errorf("Packages() = %v, want %v", got, want)
	}
}

func TestCollectorDoesNotKeepTheCallersBytes(t *testing.T) {
	t.Parallel()

	// A parser may hand Add strings that alias its line buffer; the
	// Collector keeps its own copies.
	buf := []byte("left-pad 1.3.0")
	line := unsafeString(buf)
	c := stacks.NewCollector()
	if err := c.Add(stacks.Package{Ecosystem: stacks.Npm, Name: line[:8], Version: line[9:]}, 1); err != nil {
		t.Fatalf("Add: %v", err)
	}
	copy(buf, "XXXXXXXXXXXXXX")
	want := []stacks.Package{{Ecosystem: stacks.Npm, Name: "left-pad", Version: "1.3.0"}}
	if got := c.Packages(); !slices.Equal(got, want) {
		t.Errorf("Packages() after the buffer changed = %v, want %v", got, want)
	}
}

func TestParseErrorMessage(t *testing.T) {
	t.Parallel()

	e := &stacks.ParseError{Reason: stacks.ReasonInvalidJSON}
	if got, want := e.Message(), "the file is not valid JSON"; got != want {
		t.Errorf("Message() = %q, want %q", got, want)
	}
	if got, want := e.Error(), "stacks: the file is not valid JSON"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	e = &stacks.ParseError{Reason: stacks.ReasonLineTooLong, Line: 42}
	if got, want := e.Message(), "a line is longer than 64 KiB (line 42)"; got != want {
		t.Errorf("Message() = %q, want %q", got, want)
	}
	if got, want := e.Error(), "stacks: a line is longer than 64 KiB (line 42)"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestReasons(t *testing.T) {
	t.Parallel()

	want := map[string]string{
		stacks.ReasonInvalidJSON:        "the file is not valid JSON",
		stacks.ReasonTooDeep:            "the file nests deeper than 64 levels",
		stacks.ReasonLineTooLong:        "a line is longer than 64 KiB",
		stacks.ReasonTooMany:            "the file lists more than 20,000 packages",
		stacks.ReasonBadEntry:           "an entry has a name or version that is not printable ASCII or is too long",
		stacks.ReasonNotUTF8:            "the file is not UTF-8 text",
		stacks.ReasonUnsupportedVersion: "this lockfile version is not supported",
		stacks.ReasonUnknownFormat:      "the file is not in the format its name calls for",
		stacks.ReasonYAMLFeature: "the file uses YAML features pnpm does not write " +
			"(anchors, aliases, tags or inline values)",
		stacks.ReasonInternal: "the file could not be read",
	}
	if len(want) != 10 {
		t.Fatalf("two Reason constants are equal")
	}
	for got, w := range want {
		if got != w {
			t.Errorf("reason = %q, want %q", got, w)
		}
	}
}

func TestBounds(t *testing.T) {
	t.Parallel()

	got := []int64{
		stacks.MaxFilePackages, stacks.MaxNameBytes, stacks.MaxVersionBytes, stacks.MaxHandEntries,
		stacks.MaxLineBytes, stacks.MaxDepth, stacks.ParseSlots, int64(stacks.SlotWait),
		stacks.BodySlack, stacks.MaxHandBody,
	}
	want := []int64{20000, 512, 128, 500, 65536, 64, 2, 5e9, 1 << 20, 4096}
	if !slices.Equal(got, want) {
		t.Errorf("bounds = %v, want %v", got, want)
	}
}

// unsafeString returns a string that shares b's bytes, as a parser that
// avoids a copy per line would make.
func unsafeString(b []byte) string {
	return unsafe.String(&b[0], len(b)) //nolint:gosec // the test needs a string aliasing a buffer
}
