package serverconfig_test

import (
	"slices"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/serverconfig"
)

func TestFromConfigCopiesTheRows(t *testing.T) {
	cfg := config.Config{
		AllowedEmails:  []string{"a@example.com", "b@example.com", "c@example.org"},
		AllowedDomains: []string{"example.com", "example.org"},
		AdminEmails:    []string{"a@example.com"},
		// ZeroWireEnabled is copied as it is (ADR 0020 decision 21).
		ZeroWireEnabled: true,
	}
	v := serverconfig.FromConfig(cfg)
	if !v.ZeroWireEnabled {
		t.Errorf("ZeroWireEnabled = false, want true")
	}
	if v.AllowedPeople != 3 {
		t.Errorf("AllowedPeople = %d, want 3", v.AllowedPeople)
	}
	if !slices.Equal(v.AllowedDomains, []string{"example.com", "example.org"}) {
		t.Errorf("AllowedDomains = %q", v.AllowedDomains)
	}
	if !slices.Equal(v.Admins, []string{"a@example.com"}) {
		t.Errorf("Admins = %q", v.Admins)
	}

	// The view holds copies: changing it leaves the configuration alone.
	v.AllowedDomains[0] = "changed.example"
	v.Admins[0] = "changed@example.com"
	if cfg.AllowedDomains[0] != "example.com" || cfg.AdminEmails[0] != "a@example.com" {
		t.Errorf("FromConfig shares its slices with the configuration")
	}
}

func TestFromConfigEmptyListsAreNotNil(t *testing.T) {
	v := serverconfig.FromConfig(config.Config{})
	if v.ZeroWireEnabled {
		t.Errorf("ZeroWireEnabled = true, want false")
	}
	if v.AllowedPeople != 0 {
		t.Errorf("AllowedPeople = %d, want 0", v.AllowedPeople)
	}
	if v.AllowedDomains == nil || len(v.AllowedDomains) != 0 {
		t.Errorf("AllowedDomains = %#v, want an empty non-nil slice", v.AllowedDomains)
	}
	if v.Admins == nil || len(v.Admins) != 0 {
		t.Errorf("Admins = %#v, want an empty non-nil slice", v.Admins)
	}
}
