package notify

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

const testOrigin = "https://ops.example.com"

func TestCutBytes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		s    string
		n    int
		want string
	}{
		{"no bound", "hello world", 0, "hello world"},
		{"negative bound", "hello world", -1, "hello world"},
		{"fits", "hello", 5, "hello"},
		{"empty", "", 3, ""},
		{"cut with dots in the bound", "hello world", 8, "hello..."},
		// "é" is 2 bytes; the cut backs off to the rune boundary before it.
		{"rune boundary", "aébbbbb", 5, "a..."},
		{"bound of the dots", "abcdef", 3, "..."},
		{"bound under the dots", "abcdef", 2, ".."},
	}
	for _, tt := range tests {
		got := cutBytes(tt.s, tt.n)
		if got != tt.want {
			t.Errorf("%s: cutBytes(%q, %d) = %q, want %q", tt.name, tt.s, tt.n, got, tt.want)
		}
		if tt.n > 0 && len(got) > tt.n {
			t.Errorf("%s: cutBytes is %d bytes, over %d", tt.name, len(got), tt.n)
		}
		if !utf8.ValidString(got) {
			t.Errorf("%s: cutBytes(%q, %d) is not valid UTF-8", tt.name, tt.s, tt.n)
		}
	}
}

// TestReplaceLinksLinearOnAdversarialInput runs the token stage on 4 MiB
// inputs built to make a scan restart (dots, schemes, brackets and
// punctuation runs), following secretfilter's linear test. A quadratic scan
// of 4 MiB takes hours; the bound is far above a linear run.
func TestReplaceLinksLinearOnAdversarialInput(t *testing.T) {
	if testing.Short() {
		t.Skip("4 MiB inputs")
	}
	const (
		limit = 20 * time.Second
		size  = 4 << 20
	)
	units := []string{
		"a.", "https://", "@a.", "www.", "[a:", "((((", "....",
		// Many short tokens to replace, IPv4 chains and lone brackets.
		"a.bc ", "1.", "[", "[a", "w", `\`,
	}
	for _, unit := range units {
		in := strings.Repeat(unit, size/len(unit))
		start := time.Now()
		_ = replaceLinks(in, testOrigin)
		if d := time.Since(start); d > limit {
			t.Errorf("%q: replaceLinks took %v on 4 MiB, want under %v", unit, d, limit)
		} else {
			t.Logf("%q: %v", unit, d)
		}
	}
}

func FuzzSanitize(f *testing.F) {
	seeds := []string{
		"",
		"https://ops.example.com/investigations/12",
		"(https://ops.example.com/x).",
		"https://ops.example.com.evil.example/",
		"https://ops.example.com/<https://evil.example>",
		"a.bc main.go e.g. v1.2.3 10.0.0.1 [::1]:80",
		`\\host\share https:\\evil.example`,
		"ｅｖｉｌ．ｅｘａｍｐｌｅ ⓔⓥⓘⓛ.ⓒⓞⓜ exa\u200bmple.com",
		"x\r\nBcc: a@b.example\u2028\u202e",
		"[link removed] [[link removed]",
		strings.Repeat("x", 177) + " https://ops.example.com/x",
		strings.Repeat("x", 195) + "\ufdfa",
		"a\xffb",
	}
	for _, s := range seeds {
		f.Add(s, true)
		f.Add(s, false)
	}
	f.Fuzz(func(t *testing.T, s string, oneLine bool) {
		out, err := Sanitize(s, testOrigin, oneLine, MaxTitleBytes)
		if err != nil {
			if !errors.Is(err, ErrSanitize) || out != "" {
				t.Fatalf("Sanitize error = %v with %d bytes, want ErrSanitize and none", err, len(out))
			}
			if utf8.ValidString(s) && len(s) <= MaxSanitizeField {
				t.Fatalf("Sanitize refused valid input %q", s)
			}
			return
		}
		if !utf8.ValidString(out) {
			t.Fatalf("Sanitize(%q) = %q, not valid UTF-8", s, out)
		}
		for _, r := range out {
			if (unicode.IsControl(r) && r != '\n') || r == '\u2028' || r == '\u2029' ||
				(oneLine && r == '\n') {
				t.Fatalf("Sanitize(%q) = %q, keeps control %U", s, out, r)
			}
		}
		for _, tok := range strings.FieldsFunc(out, unicode.IsSpace) {
			_, core, _ := splitPunct(tok)
			if isLink(tok) && !keepLink(core, testOrigin) {
				t.Fatalf("Sanitize(%q) = %q, keeps link token %q", s, out, tok)
			}
		}
		if again := replaceLinks(out, testOrigin); again != out {
			t.Fatalf("replaceLinks is not a fixed point: %q became %q", out, again)
		}
	})
}
