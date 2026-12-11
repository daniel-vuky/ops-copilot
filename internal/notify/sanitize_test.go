package notify_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

const origin = "https://ops.example.com"

// removed is the replacement of a whole link token.
const removed = notify.LinkRemoved

// schemes are the schemes of ADR 0017 §14, matched anywhere in a token.
var schemes = []string{
	"http:", "https:", "mailto:", "tel:", "sms:", "callto:", "sip:", "sips:",
	"skype:", "facetime:", "ftp:", "file:", "data:", "blob:", "javascript:",
	"vbscript:", "xmpp:", "geo:", "magnet:", "news:", "webcal:", "intent:",
}

type sanitizeCase struct {
	name, in, want string
}

func runSanitize(t *testing.T, publicURL string, oneLine bool, maxBytes int, tests []sanitizeCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := notify.Sanitize(tt.in, publicURL, oneLine, maxBytes)
			if err != nil {
				t.Fatalf("Sanitize(%q): %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("Sanitize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestSanitizeKeepsOnOriginLinks(t *testing.T) {
	t.Parallel()
	runSanitize(t, origin, true, 0, []sanitizeCase{
		{"origin", "https://ops.example.com", "https://ops.example.com"},
		{"origin with slash", "https://ops.example.com/", "https://ops.example.com/"},
		{"path", "https://ops.example.com/investigations/12", "https://ops.example.com/investigations/12"},
		{"upper case scheme and host", "HTTPS://OPS.EXAMPLE.COM/x", "HTTPS://OPS.EXAMPLE.COM/x"},
		{"punctuation around", "(https://ops.example.com/x).", "(https://ops.example.com/x)."},
		{"in a sentence", "See https://ops.example.com/investigations/12, now.",
			"See https://ops.example.com/investigations/12, now."},
	})
}

func TestSanitizeRemovesLinks(t *testing.T) {
	t.Parallel()
	tests := []sanitizeCase{
		{"explicit default port", "https://ops.example.com:443/x", removed},
		{"query", "https://ops.example.com/x?y=1", removed},
		{"fragment", "https://ops.example.com/x#f", removed},
		{"percent", "https://ops.example.com/%2e", removed},
		{"look-alike host", "https://ops.example.com.evil.example/", removed},
		{"user info", "https://ops.example.com@evil.example/", removed},
		{"glued after a quote", `https://ops.example.com/"https://evil.example`, removed},
		{"glued in angle brackets", "https://ops.example.com/<https://evil.example>", removed + ">"},
		{"glued after an ideographic comma", "https://ops.example.com/、https://evil.example", removed},
		{"on-origin open redirect", "https://ops.example.com/oauth/authorize?redirect_uri=https://evil.example", removed},
		{"host without scheme", "ops.example.com/x", removed},
		{"http origin", "http://ops.example.com/", removed},
		{"bare domain", "evil.example", removed},
		{"bare domain with a dot after", "Evil.Example.", removed + "."},
		{"www", "www.evil", removed},
		{"upper case www", "WWW.evil", removed},
		{"email", "a@b.example", removed},
		{"ipv4", "10.0.0.1", removed},
		{"ipv6", "[::1]:80", "[" + removed},
		{"unc path", `\\host\share`, removed},
		{"backslash url", `https:\\evil.example`, removed},
		{"one slash", "https:/evil", removed},
		{"javascript", "javascript:alert(1)", removed + ")"},
		{"zero-width space", "exa\u200bmple.com", removed},
		{"soft hyphen", "exam\u00adple.com", removed},
		{"full-width", "ｅｖｉｌ．ｅｘａｍｐｌｅ", removed},
		{"enclosed letters", "ⓔⓥⓘⓛ.ⓒⓞⓜ", removed},
		{"one dot leader", "evil\u2024example", removed},
		{"small full stop", "evil\ufe52example", removed},
		{"ideographic full stop", "evil\u3002example", removed},
		{"halfwidth ideographic full stop", "evil\uff61example", removed},
		// U+0E17 THAI CHARACTER THO THAHAN, then the combining marks U+0E35 and U+0E48.
		{"label ending in a combining mark", "\u0e17\u0e35\u0e48.com", removed},
		{"file name", "main.go", removed},
		{"punycode", "xn--80ak6aa92e.example", removed},
		{"upper case data scheme", "Data:x", removed},
		{"scheme inside a word", "metadata:x", removed},
		{"file scheme inside a word", "profile:", removed + ":"},
		{"underscore before a domain", "a_b.example", removed},
		{"domain with a path", "evil.example/p", removed},
		{"domain with a port", "evil.example:8080", removed},
		{"five groups", "1.2.3.4.5", removed},
		{"double slash path", "https://ops.example.com//x", removed},
		{"dot-dot segment", "https://ops.example.com/a/../b", removed},
		// U+043E CYRILLIC SMALL LETTER O.
		{"cyrillic homograph url", "https://\u043eps.example.com/x", removed},
		{"cyrillic homograph host", "\u043eps.example.com", removed},
		{"punycode last label", "a.xn--zckzah", removed},
		{"in a sentence", "Open evil.example, or main.go.", "Open " + removed + ", or " + removed + "."},
		{"quoted", `"https://evil.example"`, `"` + removed + `"`},
	}
	for _, s := range schemes {
		up := strings.ToUpper(s) + "x"
		tests = append(tests, sanitizeCase{"scheme " + up, up, removed})
	}
	runSanitize(t, origin, true, 0, tests)
}

func TestSanitizeOriginWithPort(t *testing.T) {
	t.Parallel()
	runSanitize(t, "https://ops.example.com:8443", true, 0, []sanitizeCase{
		{"same port", "https://ops.example.com:8443/x", "https://ops.example.com:8443/x"},
		{"no port", "https://ops.example.com/x", removed},
		{"longer port", "https://ops.example.com:84430/x", removed},
		{"look-alike after port", "https://ops.example.com:8443.evil.example/", removed},
	})
}

func TestSanitizeLeavesPlainText(t *testing.T) {
	t.Parallel()
	runSanitize(t, origin, true, 0, []sanitizeCase{
		{"version", "v1.2.3", "v1.2.3"},
		{"abbreviation", "e.g.", "e.g."},
		{"initials", "U.S.", "U.S."},
		{"key and value", "severity:high", "severity:high"},
		{"three groups", "10.0.0", "10.0.0"},
		{"words", "Disk usage is high on the web tier", "Disk usage is high on the web tier"},
		{"two spaces stay two", "a  b", "a  b"},
		{"white space around a link kept", "x  main.go\u3000y", "x  " + removed + " y"},
	})
}

func TestSanitizeControls(t *testing.T) {
	t.Parallel()
	runSanitize(t, origin, true, 0, []sanitizeCase{
		{"carriage return", "a\rb", "a b"},
		{"line feed in a title", "a\nb", "a b"},
		{"line separator", "a\u2028b", "a b"},
		{"paragraph separator", "a\u2029b", "a b"},
		{"tab", "a\tb", "a b"},
		{"next line", "a\u0085b", "a b"},
		{"delete", "a\x7fb", "a b"},
		{"bidi override", "a\u202eb", "ab"},
		{"variation selector", "a\ufe0fb", "ab"},
		{"header injection", "x\r\nBcc: a@b.example", "x  Bcc: " + removed},
	})
	runSanitize(t, origin, false, 0, []sanitizeCase{
		{"line feed in a summary", "a\nb", "a\nb"},
		{"carriage return in a summary", "a\r\nb", "a \nb"},
		{"line separator in a summary", "a\u2028b", "a b"},
	})
}

func TestSanitizeCutsBeforeTokens(t *testing.T) {
	t.Parallel()

	// Replacement may make the field longer than the bound; it is not cut
	// again.
	in := "a.bc " + strings.Repeat("x", 162) + " https://ops.example.com/x"
	want := removed + " " + strings.Repeat("x", 162) + " https://ops.example.com/x"
	got, err := notify.Sanitize(in, origin, true, 200)
	if err != nil {
		t.Fatalf("Sanitize: %v", err)
	}
	if got != want || len(got) != 203 {
		t.Errorf("Sanitize(growth) = %q (%d bytes), want %q (203 bytes)", got, len(got), want)
	}

	// The cut runs before detection, so a cut link is still removed.
	in = strings.Repeat("x", 177) + " https://ops.example.com/x"
	if len(in) != 203 {
		t.Fatalf("input is %d bytes, want 203", len(in))
	}
	want = strings.Repeat("x", 177) + " " + removed + "..."
	if got, err = notify.Sanitize(in, origin, true, 200); err != nil {
		t.Fatalf("Sanitize: %v", err)
	}
	if got != want {
		t.Errorf("Sanitize(cut link) = %q, want %q", got, want)
	}

	// U+FDFA is 3 bytes and 33 after NFKC, so the cut runs after NFKC.
	in = strings.Repeat("x", 195) + "\ufdfa"
	if len(in) != 198 {
		t.Fatalf("input is %d bytes, want 198", len(in))
	}
	want = strings.Repeat("x", 195) + "\u0635..."
	if got, err = notify.Sanitize(in, origin, true, 200); err != nil {
		t.Fatalf("Sanitize: %v", err)
	}
	if got != want || len(got) > 200 {
		t.Errorf("Sanitize(NFKC growth) = %q (%d bytes), want %q", got, len(got), want)
	}

	// maxBytes 0 means no cut.
	long := strings.Repeat("y", 5000)
	if got, err = notify.Sanitize(long, origin, false, 0); err != nil || got != long {
		t.Errorf("Sanitize(5000 bytes, 0) = %d bytes, %v; want the input", len(got), err)
	}
}

func TestSanitizeFailsClosed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in, publicURL string
	}{
		{"invalid utf-8", "a\xffb", origin},
		{"over 16 KiB", strings.Repeat("a", notify.MaxSanitizeField+1), origin},
		{"trailing slash", "a", "https://ops.example.com/"},
		{"http", "a", "http://ops.example.com"},
		{"path", "a", "https://ops.example.com/x"},
		{"upper-case host", "a", "https://OPS.example.com"},
		{"upper-case scheme", "a", "HTTPS://ops.example.com"},
		{"user info", "a", "https://u@ops.example.com"},
		{"empty", "a", ""},
		{"no host", "a", "https://"},
		{"default port", "a", "https://ops.example.com:443"},
		{"leading zero port", "a", "https://ops.example.com:0443"},
		{"empty port", "a", "https://ops.example.com:"},
		{"port too large", "a", "https://ops.example.com:65536"},
		{"query", "a", "https://ops.example.com?x"},
		{"unclosed bracket", "a", "https://[::1"},
		{"upper-case ipv6", "a", "https://[FE80::1]"},
		{"ipv6 zone", "a", "https://[fe80::1%25eth0]"},
		{"ipv4 in brackets", "a", "https://[10.0.0.1]"},
		{"hyphen first", "a", "https://-ops.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := notify.Sanitize(tt.in, tt.publicURL, true, 0)
			if !errors.Is(err, notify.ErrSanitize) {
				t.Fatalf("Sanitize error = %v, want ErrSanitize", err)
			}
			if got != "" {
				t.Errorf("Sanitize returned %d bytes of output, want none", len(got))
			}
			if err.Error() != "notify: sanitiser failed" {
				t.Errorf("error text = %q, want the fixed text", err)
			}
		})
	}

	// Exactly 16 KiB is accepted.
	at := strings.Repeat("a", notify.MaxSanitizeField)
	if got, err := notify.Sanitize(at, origin, false, 0); err != nil || got != at {
		t.Errorf("Sanitize(16 KiB) = %d bytes, %v; want the input", len(got), err)
	}
}

func TestPublicHost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in, want string
	}{
		{"https://ops.example.com", "ops.example.com"},
		{"https://ops.example.com:8443", "ops.example.com"},
		{"https://[::1]", "::1"},
		{"https://[::1]:8443", "::1"},
		{"https://10.0.0.1", "10.0.0.1"},
	}
	for _, tt := range tests {
		got, err := notify.PublicHost(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("PublicHost(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
	for _, in := range []string{"", "https://ops.example.com/", "http://ops.example.com",
		"https://OPS.example.com", "https://ops.example.com:443", "https://u@ops.example.com"} {
		got, err := notify.PublicHost(in)
		if !errors.Is(err, notify.ErrSanitize) || got != "" {
			t.Errorf("PublicHost(%q) = %q, %v; want ErrSanitize", in, got, err)
		}
	}
}
