package secretfilter_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// viewTokens is the alphabet of the view tests: propertyTokens and text of
// more than one byte a character, so cuts fall beside and inside secrets
// that hold it.
var viewTokens = slices.Concat(propertyTokens, []string{"ư", "Mật khẩu", "密碼", "🔑"})

// viewText returns a random sequence of viewTokens, followed half the time
// by a planted value on a line of its own and more of them.
func viewText(r *rand.Rand) string {
	var b strings.Builder
	tokens := func() {
		for k := 1 + r.Intn(10); k > 0; k-- {
			b.WriteString(viewTokens[r.Intn(len(viewTokens))])
		}
	}
	tokens()
	if r.Intn(2) == 0 {
		form := propertyForms[r.Intn(len(propertyForms))]
		b.WriteString("\n" + strings.Replace(form, "%s", plantedValue, 1) + "\n")
		tokens()
	}
	return b.String()
}

// boundary returns the last character boundary of s at or before n, taken
// modulo the positions of s, so any n gives one.
func boundary(s string, n int) int {
	n %= len(s) + 1
	if n < 0 {
		n += len(s) + 1
	}
	for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// mustFilter returns Filter(s, o), failing the test on an error.
func mustFilter(t *testing.T, s string, o secretfilter.Options) *secretfilter.View {
	t.Helper()
	v, err := secretfilter.Filter(s, o)
	if err != nil {
		t.Fatalf("Filter(%q): %v", s, err)
	}
	return v
}

// mustSlice returns v.Slice(start, end), failing the test on an error.
func mustSlice(t *testing.T, v *secretfilter.View, start, end int) string {
	t.Helper()
	out, err := v.Slice(start, end)
	if err != nil {
		t.Fatalf("Slice(%d, %d): %v", start, end, err)
	}
	return out
}

// The marker that ends a slice, the one that starts the next, and a slice
// that is one marker.
var (
	markerOnlyRE  = regexp.MustCompile(`^\[REDACTED:[a-z_]+\]$`)
	lastMarkerRE  = regexp.MustCompile(`\[REDACTED:[a-z_]+\]$`)
	firstMarkerRE = regexp.MustCompile(`^\[REDACTED:[a-z_]+\]`)
)

// checkCut checks the slices [lo, c) and [c, hi) of v, the view of s whose
// full output is full. Each is a part of full, so neither holds a byte
// sequence of a replaced match that full does not hold. Joined they are the
// slice [lo, hi), once the marker of a match that c lies inside, which both
// then show, is counted once.
func checkCut(t *testing.T, v *secretfilter.View, s, full string, lo, c, hi int) {
	t.Helper()
	left, right, want := mustSlice(t, v, lo, c), mustSlice(t, v, c, hi), mustSlice(t, v, lo, hi)
	for _, part := range []string{left, right, want} {
		if !strings.Contains(full, part) {
			t.Fatalf("a slice of %q cut at %d, %d, %d is %q, which is no part of %q", s, lo, c, hi, part, full)
		}
	}
	if left+right == want {
		return
	}
	marker := lastMarkerRE.FindString(left)
	insideMatch := v.Masked(c-1) && v.Masked(c)
	if !insideMatch || marker == "" || marker != firstMarkerRE.FindString(right) || left+right[len(marker):] != want {
		t.Fatalf("slices of %q cut at %d, %d, %d are %q and %q, want %q", s, lo, c, hi, left, right, want)
	}
}

// checkCharacters checks the slice of each character of s alone: the
// character itself where v says it is free, one whole marker where v says it
// is masked. So Slice and Masked agree on every position.
func checkCharacters(t *testing.T, v *secretfilter.View, s string) {
	t.Helper()
	for p := 0; p < len(s); {
		_, w := utf8.DecodeRuneInString(s[p:])
		got := mustSlice(t, v, p, p+w)
		switch masked := v.Masked(p); {
		case masked && !markerOnlyRE.MatchString(got):
			t.Fatalf("the slice of the masked character at %d of %q is %q, want one marker", p, s, got)
		case !masked && got != s[p:p+w]:
			t.Fatalf("the slice of the free character at %d of %q is %q, want %q", p, s, got, s[p:p+w])
		}
		p += w
	}
}

func TestViewSliceWholeEqualsText(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewSource(20261215)) //nolint:gosec // G404: a fixed seed, not a secret
	inputs := []string{"", "plain text", "password=" + plantedValue, jwtSample}
	for range 20000 {
		inputs = append(inputs, viewText(r))
	}
	for i, s := range inputs {
		o := secretfilter.Options{ToolOutput: i%2 == 0}
		if got, want := mustSlice(t, mustFilter(t, s, o), 0, len(s)), mustTextOpts(t, s, o); got != want {
			t.Fatalf("Slice of the whole of %q = %q, want %q", s, got, want)
		}
	}
}

func TestViewSliceMarksMatchAtEdge(t *testing.T) {
	t.Parallel()
	const s, value = "a password=hunter2 b", "hunter2"
	v := mustFilter(t, s, secretfilter.Options{})
	for cut := range len(s) + 1 {
		both := mustSlice(t, v, 0, cut) + mustSlice(t, v, cut, len(s))
		for i := range len(value) - 1 {
			if pair := value[i : i+2]; strings.Contains(both, pair) {
				t.Errorf("cut at %d gives %q, which holds %q of the value", cut, both, pair)
			}
		}
	}
	if got, want := mustSlice(t, v, 0, 14), "a password=[REDACTED:secret]"; got != want {
		t.Errorf("Slice(0, 14) = %q, want %q", got, want)
	}
	if got, want := mustSlice(t, v, 14, len(s)), "[REDACTED:secret] b"; got != want {
		t.Errorf("Slice(14, %d) = %q, want %q", len(s), got, want)
	}
}

func TestViewSliceProperty(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewSource(20261216)) //nolint:gosec // G404: a fixed seed, not a secret
	for i := range 20000 {
		s := viewText(r)
		o := secretfilter.Options{ToolOutput: i%2 == 0}
		v := mustFilter(t, s, o)
		full := mustTextOpts(t, s, o)
		checkCharacters(t, v, s)
		for range 4 {
			a, b := boundary(s, r.Int()), boundary(s, r.Int())
			a, b = min(a, b), max(a, b)
			checkCut(t, v, s, full, 0, a, len(s))
			checkCut(t, v, s, full, 0, a, b)
			checkCut(t, v, s, full, a, b, len(s))
		}
	}
}

func TestViewSliceBounds(t *testing.T) {
	t.Parallel()
	const free, masked = "mưa", "password=mưa x" // ư is free[1:3] and masked[10:12]
	const invalid = "a\x80b"                     // a stray continuation byte
	tests := []struct {
		name       string
		s          string
		start, end int
		want       string
		wantErr    bool
	}{
		{"negative start", free, -1, 1, "", true},
		{"negative range", free, -2, -1, "", true},
		{"end past the text", free, 0, len(free) + 1, "", true},
		{"range past the text", free, len(free) + 1, len(free) + 1, "", true},
		{"start after end", free, 3, 1, "", true},
		{"end inside a character", free, 0, 2, "", true},
		{"start inside a character", free, 2, len(free), "", true},
		{"empty inside a character", free, 2, 2, "", true},
		{"end inside a character of a match", masked, 0, 11, "", true},
		{"start inside a character of a match", masked, 11, len(masked), "", true},
		{"empty at the start", free, 0, 0, "", false},
		{"empty at the end", free, len(free), len(free), "", false},
		{"empty inside a match", masked, 10, 10, "", false},
		{"empty text", "", 0, 0, "", false},
		{"end at a stray continuation byte", invalid, 0, 1, "", true},
		{"start at a stray continuation byte", invalid, 1, 3, "", true},
		{"end after a stray continuation byte", invalid, 0, 2, "a\x80", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := mustFilter(t, tt.s, secretfilter.Options{}).Slice(tt.start, tt.end)
			if tt.wantErr != errors.Is(err, secretfilter.ErrInput) || !tt.wantErr && err != nil {
				t.Errorf("Slice(%d, %d) error = %v, want ErrInput: %v", tt.start, tt.end, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("Slice(%d, %d) = %q, want %q", tt.start, tt.end, got, tt.want)
			}
		})
	}
}

func TestViewMasked(t *testing.T) {
	t.Parallel()
	const s = "a password=hunter2 b" // the value is s[11:18]
	v := mustFilter(t, s, secretfilter.Options{})
	for pos, want := range map[int]bool{
		-1: false, 0: false, 10: false, 11: true, 14: true, 17: true, 18: false, len(s) - 1: false, len(s): false,
	} {
		if got := v.Masked(pos); got != want {
			t.Errorf("Masked(%d) = %v, want %v", pos, got, want)
		}
	}
	if mustFilter(t, "", secretfilter.Options{}).Masked(0) {
		t.Error("Masked(0) of an empty text = true, want false")
	}
}

// TestViewFormat checks that formatting a View, or a copy of one, shows
// nothing of the input it holds.
func TestViewFormat(t *testing.T) {
	t.Parallel()
	const s, want = "a password=hunter2 b", "secretfilter.View"
	v := mustFilter(t, s, secretfilter.Options{})
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, arg := range []any{v, *v} {
			if got := fmt.Sprintf(format, arg); got != want {
				t.Errorf("Sprintf(%q, %T) = %q, want %q", format, arg, got, want)
			}
		}
	}
	var b bytes.Buffer
	slog.New(slog.NewTextHandler(&b, nil)).Info("view", "pointer", v, "value", *v)
	got := b.String()
	if strings.Contains(got, "hunter2") || strings.Count(got, want) != 2 {
		t.Errorf("the text handler wrote %q, want %q twice and no input", got, want)
	}
}

func TestCut(t *testing.T) {
	t.Parallel()
	const marked = "ab[REDACTED:secret]cd"
	unclosed := "[REDACTED:" + strings.Repeat("a", 60)
	tests := []struct {
		name string
		s    string
		max  int
		want string
		cut  bool
	}{
		{"empty", "", 0, "", false},
		{"short", "abc", 4, "abc", false},
		{"exactly the limit", "abc", 3, "abc", false},
		{"a marker at the limit", marked, len(marked), marked, false},
		{"long", "abcd", 3, "abc", true},
		{"nothing allowed", "abc", 0, "", true},
		{"negative limit", "abc", -1, "", true},
		{"before the marker", marked, 1, "a", true},
		{"at the marker", marked, 2, "ab", true},
		{"after the marker", marked, 19, "ab[REDACTED:secret]", true},
		{"past the marker", marked, 20, "ab[REDACTED:secret]c", true},
		{"inside the second of two markers", "[REDACTED:jwt][REDACTED:secret]", 20, "[REDACTED:jwt]", true},
		{"inside the longest marker", "a[REDACTED:azure_client_secret]b", 30, "a", true},
		{"characters of more than one byte", "ưư密碼🔑x", 5, "ưư密碼🔑", true},
		{"characters of more than one byte within the limit", "ưư密碼", 4, "ưư密碼", false},
		{"a marker after characters of more than one byte", "ưư[REDACTED:secret]", 5, "ưư", true},
		{"other brackets", "a[bcd]e", 4, "a[bc", true},
		{"an unclosed marker", unclosed, 50, unclosed[:50], true},
		{"longer than any marker", unclosed + "]", 50, unclosed[:50], true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, cut := secretfilter.Cut(tt.s, tt.max); got != tt.want || cut != tt.cut {
				t.Errorf("Cut(%q, %d) = %q, %v; want %q, %v", tt.s, tt.max, got, cut, tt.want, tt.cut)
			}
		})
	}
	for n := 3; n <= 18; n++ { // every cut inside the marker
		if got, cut := secretfilter.Cut(marked, n); got != "ab" || !cut {
			t.Errorf("Cut(%q, %d) = %q, %v; want %q, true", marked, n, got, cut, "ab")
		}
	}
}

// TestAppendJSONStringMatchesJSON checks that the exported form writes a string as
// JSON writes it in a document.
func TestAppendJSONStringMatchesJSON(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "plain", "a\"b\\c\n\r\t\x01", "<&> ", "ưư密碼", redacted("secret")} {
		quoted := secretfilter.AppendJSONString([]byte("x"), s)
		if quoted[0] != 'x' {
			t.Fatalf("AppendJSONString(%q) lost what dst held: %q", s, quoted)
		}
		got, err := secretfilter.JSON(quoted[1:], secretfilter.Options{})
		if err != nil {
			t.Fatalf("JSON(%q): %v", quoted[1:], err)
		}
		if string(got) != string(quoted[1:]) {
			t.Errorf("AppendJSONString(%q) = %q, but JSON writes %q", s, quoted[1:], got)
		}
	}
}
