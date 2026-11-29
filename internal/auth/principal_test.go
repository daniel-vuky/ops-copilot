package auth_test

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

func TestPrincipalContext(t *testing.T) {
	t.Parallel()

	if _, ok := auth.PrincipalFrom(context.Background()); ok {
		t.Error("PrincipalFrom(empty context) ok = true, want false")
	}
	want := auth.Principal{Email: "owner@example.com", Name: "Owner", Role: auth.RoleAdmin}
	ctx := auth.WithPrincipal(context.Background(), want)
	got, ok := auth.PrincipalFrom(ctx)
	if !ok || got != want {
		t.Errorf("PrincipalFrom = %+v, %v; want %+v, true", got, ok, want)
	}
}

func TestDisplayName(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, in, email, want string }{
		{"plain", "Ada Lovelace", "ada@example.com", "Ada Lovelace"},
		{"non-ASCII kept", "Nguy\u1ec5n V\u0103n A", "a@example.com", "Nguy\u1ec5n V\u0103n A"},
		{"control characters removed", "Ada\x00\n\r\tLove\x7flace\u0085", "ada@example.com", "AdaLovelace"},
		{"bidi override removed", "Ada\u202eecalevol", "ada@example.com", "Adaecalevol"},
		{"invalid UTF-8 removed", "Ada\xffLovelace", "ada@example.com", "AdaLovelace"},
		{"surrounding space trimmed", "  Ada  ", "ada@example.com", "Ada"},
		{"empty uses local part", "", "first.last@example.com", "first.last"},
		{"only controls uses local part", "\x00\n", "ada@example.com", "ada"},
		{"only spaces uses local part", "   ", "ada@example.com", "ada"},
		{"no at uses the whole email", "", "ada", "ada"},
	}
	for _, tt := range tests {
		if got := auth.DisplayName(tt.in, tt.email); got != tt.want {
			t.Errorf("%s: DisplayName(%q, %q) = %q, want %q", tt.name, tt.in, tt.email, got, tt.want)
		}
	}
}

func TestDisplayNameCut(t *testing.T) {
	t.Parallel()

	ascii := strings.Repeat("a", 250)
	if got := auth.DisplayName(ascii, "x@example.com"); got != ascii[:200] {
		t.Errorf("DisplayName(250 ASCII) has %d bytes, want the first 200", len(got))
	}

	// "\u1ec5" is three bytes: 66 of them make 198 bytes, a 67th would reach 201.
	wide := strings.Repeat("\u1ec5", 100)
	got := auth.DisplayName(wide, "x@example.com")
	if len(got) != 198 || !utf8.ValidString(got) {
		t.Errorf("DisplayName(100 three-byte runes) = %d bytes (valid %v), want 198 on a rune boundary",
			len(got), utf8.ValidString(got))
	}

	long := strings.Repeat("l", 240) + "@example.com"
	if got := auth.DisplayName("", long); len(got) != 200 {
		t.Errorf("DisplayName(\"\", 240-byte local part) has %d bytes, want 200", len(got))
	}
}
