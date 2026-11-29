package auth_test

import (
	"errors"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

func TestRoleString(t *testing.T) {
	t.Parallel()

	if got := auth.RoleMember.String(); got != "member" {
		t.Errorf("RoleMember.String() = %q, want member", got)
	}
	if got := auth.RoleAdmin.String(); got != "admin" {
		t.Errorf("RoleAdmin.String() = %q, want admin", got)
	}
	var zero auth.Role
	if got := zero.String(); got == "member" || got == "admin" {
		t.Errorf("zero Role.String() = %q, want neither member nor admin", got)
	}
}

func TestAllowlistCheck(t *testing.T) {
	t.Parallel()

	al := auth.NewAllowlist(
		[]string{"owner@example.test", "boss@example.test", "guest@example.org"},
		[]string{"example.com"},
		[]string{"boss@example.test"},
	)

	allowed := []struct {
		name, email, hd string
		want            auth.Role
	}{
		{"exact email, no hd", "owner@example.test", "", auth.RoleMember},
		{"exact email, any hd", "guest@example.org", "other.example", auth.RoleMember},
		{"exact admin", "boss@example.test", "", auth.RoleAdmin},
		{"upper-case email", "Owner@EXAMPLE.test", "", auth.RoleMember},
		{"upper-case admin", "BOSS@example.test", "", auth.RoleAdmin},
		{"domain and matching hd", "alice@example.com", "example.com", auth.RoleMember},
		{"domain and upper-case email", "Alice@Example.COM", "example.com", auth.RoleMember},
	}
	for _, tt := range allowed {
		got, err := al.Check(tt.email, tt.hd)
		if err != nil || got != tt.want {
			t.Errorf("%s: Check(%q, %q) = %v, %v; want %v, nil", tt.name, tt.email, tt.hd, got, err, tt.want)
		}
	}

	refused := []struct{ name, email, hd string }{
		{"domain without hd", "alice@example.com", ""},
		{"domain with another hd", "alice@example.com", "example.org"},
		{"hd of a subdomain", "alice@example.com", "sub.example.com"},
		{"look-alike domain", "mallory@evil-example.com", "evil-example.com"},
		{"look-alike suffix", "mallory@evilexample.com", "example.com"},
		{"subdomain of an allowed domain", "alice@sub.example.com", "sub.example.com"},
		{"subdomain with parent hd", "alice@sub.example.com", "example.com"},
		{"unknown email", "stranger@example.test", ""},
		{"Kelvin sign", "\u212aelvin@example.com", "example.com"},
		{"non-ASCII local part", "\u00e4lice@example.com", "example.com"},
		{"non-ASCII look-alike of a listed email", "owner@\u212aexample.test", ""},
		{"empty email", "", ""},
		{"no at", "example.com", "example.com"},
		{"two ats", "alice@x@example.com", "example.com"},
		{"hd with non-ASCII", "alice@example.com", "example.\u212aom"},
	}
	for _, tt := range refused {
		got, err := al.Check(tt.email, tt.hd)
		if !errors.Is(err, auth.ErrNotAllowed) {
			t.Errorf("%s: Check(%q, %q) = %v, %v; want ErrNotAllowed", tt.name, tt.email, tt.hd, got, err)
		}
	}
}

func TestAllowlistCheckHostedDomainCase(t *testing.T) {
	t.Parallel()

	al := auth.NewAllowlist(nil, []string{"example.com"}, nil)
	if _, err := al.Check("alice@example.com", "Example.COM"); err != nil {
		t.Errorf("Check with an upper-case hd: %v, want allowed (host names are case-insensitive)", err)
	}
}

func TestNewAllowlistNormalisesAndDropsBadEntries(t *testing.T) {
	t.Parallel()

	al := auth.NewAllowlist(
		[]string{" Owner@Example.test", "not-an-email", "\u212aelvin@example.test"},
		[]string{"Example.COM", "localhost", "a..b.com"},
		[]string{"OWNER@example.test"},
	)
	if role, err := al.Check("owner@example.test", ""); err == nil || role != 0 {
		// A list entry is normalised the way config does, without trimming.
		t.Errorf("Check(owner) = %v, %v; want refused, since \" Owner@Example.test\" is not an email", role, err)
	}
	if _, err := al.Check("alice@example.com", "example.com"); err != nil {
		t.Errorf("Check(alice@example.com): %v, want allowed through the upper-case domain entry", err)
	}
	for _, email := range []string{"kelvin@example.test", "x@localhost", "x@a..b.com"} {
		if _, err := al.Check(email, ""); !errors.Is(err, auth.ErrNotAllowed) {
			t.Errorf("Check(%q) = %v, want ErrNotAllowed", email, err)
		}
	}

	al = auth.NewAllowlist([]string{"Owner@Example.test"}, nil, []string{"OWNER@example.test"})
	if role, err := al.Check("owner@example.test", ""); err != nil || role != auth.RoleAdmin {
		t.Errorf("Check(owner) = %v, %v; want admin", role, err)
	}
}

func TestAllowlistZeroValueRefusesEveryone(t *testing.T) {
	t.Parallel()

	var al auth.Allowlist
	if _, err := al.Check("owner@example.com", "example.com"); !errors.Is(err, auth.ErrNotAllowed) {
		t.Errorf("zero Allowlist Check = %v, want ErrNotAllowed", err)
	}
}

func TestErrNotAllowedText(t *testing.T) {
	t.Parallel()

	if got := auth.ErrNotAllowed.Error(); got != "auth: not allowed" {
		t.Errorf("ErrNotAllowed = %q, want %q", got, "auth: not allowed")
	}
}
