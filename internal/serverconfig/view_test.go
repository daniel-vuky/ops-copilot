package serverconfig_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/serverconfig"
)

func TestFromConfigCopiesTheRows(t *testing.T) {
	cfg := config.Config{
		AllowedEmails:  []string{"a@example.com", "b@example.com", "c@example.org"},
		AllowedDomains: []string{"example.com", "example.org"},
		AdminEmails:    []string{"a@example.com"},
		// The Company MCP row says whether the token is set and counts the
		// tools (ADR 0023 decision 10).
		CompanyMCPToken: config.NewSecret(strings.Repeat("ab1", 8)),
		CompanyMCPTools: []string{"get_file", "list_commits"},
		// ZeroWireEnabled is copied as it is (ADR 0020 decision 21).
		ZeroWireEnabled: true,
	}
	v := serverconfig.FromConfig(cfg, 20, serverconfig.Investigator{})
	if !v.CompanyMCPTokenSet || v.CompanyMCPAllowedTools != 2 {
		t.Errorf("CompanyMCPTokenSet = %v, CompanyMCPAllowedTools = %d; want true, 2", v.CompanyMCPTokenSet, v.CompanyMCPAllowedTools)
	}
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
	v := serverconfig.FromConfig(config.Config{}, 20, serverconfig.Investigator{})
	if v.CompanyMCPTokenSet || v.CompanyMCPAllowedTools != 0 {
		t.Errorf("CompanyMCPTokenSet = %v, CompanyMCPAllowedTools = %d; want false, 0", v.CompanyMCPTokenSet, v.CompanyMCPAllowedTools)
	}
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

// TestFromConfigCopiesTheInvestigationRows: the Model, Budget per run and
// Concurrency rows copy the five values of config.Config and take the
// waiting bound from the argument, a build constant (ADR 0019 decision 1,
// ADR 0024 decision 15).
func TestFromConfigCopiesTheInvestigationRows(t *testing.T) {
	cfg := config.Config{
		Model:                    "claude-opus-5-5",
		InvestigationMaxTokens:   200000,
		InvestigationMaxTurns:    30,
		InvestigationMaxMinutes:  10,
		InvestigationConcurrency: 2,
	}
	v := serverconfig.FromConfig(cfg, 7, serverconfig.Investigator{})
	if v.Model != "claude-opus-5-5" {
		t.Errorf("Model = %q, want claude-opus-5-5", v.Model)
	}
	if v.BudgetTokens != 200000 || v.BudgetTurns != 30 || v.BudgetMinutes != 10 {
		t.Errorf("budget = %d tokens, %d turns, %d min; want 200000, 30, 10", v.BudgetTokens, v.BudgetTurns, v.BudgetMinutes)
	}
	if v.ConcurrencyRunning != 2 || v.ConcurrencyWaiting != 7 {
		t.Errorf("concurrency = %d running, %d waiting; want 2, 7", v.ConcurrencyRunning, v.ConcurrencyWaiting)
	}
}

// TestFromConfigInvestigator: the Investigator row is the argument, never
// INVESTIGATOR; no mode is off, and the CLI version is kept in cli mode only
// (ADR 0029 decision 13).
func TestFromConfigInvestigator(t *testing.T) {
	tests := []struct {
		name string
		inv  serverconfig.Investigator
		want serverconfig.Investigator
	}{
		{"cli", serverconfig.Investigator{Mode: "cli", CLIVersion: "2.1.326"}, serverconfig.Investigator{Mode: "cli", CLIVersion: "2.1.326"}},
		{"api", serverconfig.Investigator{Mode: "api", CLIVersion: "2.1.326"}, serverconfig.Investigator{Mode: "api"}},
		{"off", serverconfig.Investigator{Mode: "off", CLIVersion: "2.1.326"}, serverconfig.Investigator{Mode: "off"}},
		{"no mode", serverconfig.Investigator{CLIVersion: "2.1.326"}, serverconfig.Investigator{Mode: "off"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, configured := range []string{"", "cli", "api"} {
				v := serverconfig.FromConfig(config.Config{Investigator: configured}, 20, tt.inv)
				if v.Investigator != tt.want {
					t.Errorf("INVESTIGATOR=%q: Investigator = %+v, want %+v", configured, v.Investigator, tt.want)
				}
			}
		})
	}
}
