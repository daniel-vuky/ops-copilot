package auth_test

import (
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// email254 is a syntactically valid email of exactly 254 bytes.
var email254 = strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." +
	strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)

// Boundary values for the local-part and label limits.
var (
	local64 = strings.Repeat("l", 64)
	label63 = strings.Repeat("x", 63)
)

// TestNormalizeEmailAcceptsConfigForms runs every form that the config tests
// accept for ALLOWED_EMAILS and ADMIN_EMAILS through NormalizeEmail: the two
// must agree, since config calls NormalizeEmail.
func TestNormalizeEmailAcceptsConfigForms(t *testing.T) {
	t.Parallel()

	tests := []struct{ in, want string }{
		{"owner@example.com", "owner@example.com"},
		{"member@example.com", "member@example.com"},
		{"b@Example.COM", "b@example.com"},
		{"A@example.com", "a@example.com"},
		{"Owner@Example.com", "owner@example.com"},
		{"First.Last+tag@sub.example.test", "first.last+tag@sub.example.test"},
		{"o'brien_x-y!#$%&*/=?^`{|}~@example.com", "o'brien_x-y!#$%&*/=?^`{|}~@example.com"},
		{"a@xn--fiq228c.test", "a@xn--fiq228c.test"},
		{"a.b.c@example.com", "a.b.c@example.com"},
		{local64 + "@example.com", local64 + "@example.com"},
		{"a@" + label63 + ".example.com", "a@" + label63 + ".example.com"},
		{"a@x1.y2", "a@x1.y2"},
		{email254, email254},
	}
	for _, tt := range tests {
		got, ok := auth.NormalizeEmail(tt.in)
		if !ok || got != tt.want {
			t.Errorf("NormalizeEmail(%q) = %q, %v; want %q, true", tt.in, got, ok, tt.want)
		}
	}
}

func TestNormalizeEmailRejects(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, in string }{
		{"empty", ""},
		{"no at", "owner.example.com"},
		{"two ats", "a@b@example.com"},
		{"empty local part", "@example.com"},
		{"empty domain", "owner@"},
		{"domain without a dot", "owner@localhost"},
		{"underscore in domain", "owner@exa_mple.com"},
		{"leading hyphen in domain", "owner@-example.com"},
		{"trailing hyphen in domain", "owner@example.com-"},
		{"label ending in a hyphen", "a@foo-.example.com"},
		{"label starting with a hyphen", "a@x.-y.com"},
		{"IPv4 domain", "a@192.0.2.1"},
		{"numeric last label", "a@example.123"},
		{"64-byte label", "a@" + label63 + "x.example.com"},
		{"dot local part", ".@example.com"},
		{"leading dot in local part", ".a@example.com"},
		{"trailing dot in local part", "a.@example.com"},
		{"consecutive dots in local part", "a..b@example.com"},
		{"65-byte local part", local64 + "l@example.com"},
		{"leading dot in domain", "owner@.example.com"},
		{"trailing dot in domain", "owner@example.com."},
		{"consecutive dots in domain", "owner@a..b.com"},
		{"display-name form", "A <a@example.com>"},
		{"angle brackets", "<a@example.com>"},
		{"quoted local part", `"a b"@example.com`},
		{"space in local part", "a b@example.com"},
		{"surrounding space", " a@example.com"},
		{"semicolon list", "a@example.com;b@example.com"},
		{"comma list", "a@example.com,b@example.com"},
		{"address literal", "a@[192.0.2.1]"},
		{"non-ASCII local part", "\u00e4@example.com"},
		{"Kelvin sign", "\u212aelvin@example.com"},
		{"no-break space", "\u00a0a@example.com"},
		{"non-ASCII domain", "a@ex\u00e4mple.com"},
		{"invalid UTF-8", "a\xff@example.com"},
		{"control character", "a\x00@example.com"},
		{"DEL", "a\x7f@example.com"},
		{"255 bytes", "a" + email254},
	}
	for _, tt := range tests {
		if got, ok := auth.NormalizeEmail(tt.in); ok {
			t.Errorf("%s: NormalizeEmail(%q) = %q, true; want refused", tt.name, tt.in, got)
		}
	}
}

// domain253 is a valid host name of exactly 253 bytes: three labels of 63
// bytes, one of 59 and one of 1, joined by dots.
var domain253 = label63 + "." + label63 + "." + label63 + "." + label63[:59] + ".c"

func TestNormalizeDomain(t *testing.T) {
	t.Parallel()

	accepted := []struct{ in, want string }{
		{"example.com", "example.com"},
		{"Example.TEST", "example.test"},
		{"sub.example.com", "sub.example.com"},
		{"xn--fiq228c.test", "xn--fiq228c.test"},
		{"a-b.example.com", "a-b.example.com"},
		{"a--b.example.com", "a--b.example.com"},
		{"1.example.com", "1.example.com"},
		{"x1.y2", "x1.y2"},
		{label63 + ".example.com", label63 + ".example.com"},
		{domain253, domain253},
	}
	for _, tt := range accepted {
		got, ok := auth.NormalizeDomain(tt.in)
		if !ok || got != tt.want {
			t.Errorf("NormalizeDomain(%q) = %q, %v; want %q, true", tt.in, got, ok, tt.want)
		}
	}

	rejected := []string{
		"", "localhost", ".example.com", "example.com.", "a..b.com", "-example.com", "example.com-",
		"exa mple.com", "*.example.com", "@example.com", "a@example.com", "https://example.com",
		"ex\u00e4mple.com", "exa_mple.com", "example.com\x00", ".", "..",
	}
	for _, in := range rejected {
		if got, ok := auth.NormalizeDomain(in); ok {
			t.Errorf("NormalizeDomain(%q) = %q, true; want refused", in, got)
		}
	}
}
