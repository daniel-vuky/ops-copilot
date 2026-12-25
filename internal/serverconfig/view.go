// Package serverconfig is the read-only server configuration view of
// Settings (ADR 0019): the values a person needs to know how the server
// behaves, never a credential.
//
// View is built once at start from the validated config.Config by naming
// each field it copies, never by reflection or a deny-list (ADR 0019
// decisions 1 and 3). It is the one domain package that imports
// internal/platform/config; neither config nor internal/auth imports it.
// This package and its adapter never call config.Secret.Reveal and hold no
// config.Secret field.
package serverconfig

import (
	"context"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// View is the server configuration shown in Settings, one or more fields per
// row, in the order of design/ui/Settings.dc.html (ADR 0019 decision 1). A
// ticket that adds a row adds its field here, to the answer, to the panel
// and to the adapter test's row list (decision 3).
type View struct {
	// AllowedPeople is the number of ALLOWED_EMAILS entries after
	// normalisation and deduplication. The entries are never shown.
	AllowedPeople int
	// AllowedDomains is ALLOWED_DOMAINS, normalised and sorted; never nil.
	AllowedDomains []string
	// Admins is ADMIN_EMAILS, normalised and sorted; never nil.
	Admins []string
	// Investigator is the Investigator row, between Admins and Model (ADR
	// 0029 decision 13).
	Investigator Investigator
	// Model is MODEL, the model every investigation run asks (ADR 0024
	// decision 15).
	Model string
	// BudgetTokens, BudgetTurns and BudgetMinutes are the Budget per run
	// row: INVESTIGATION_MAX_TOKENS, INVESTIGATION_MAX_TURNS and
	// INVESTIGATION_MAX_MINUTES.
	BudgetTokens  int64
	BudgetTurns   int
	BudgetMinutes int
	// ConcurrencyRunning is INVESTIGATION_CONCURRENCY; ConcurrencyWaiting is
	// the waiting bound of the investigation.run kind, a build constant
	// passed to FromConfig beside the configuration (ADR 0019 decision 1).
	ConcurrencyRunning int
	ConcurrencyWaiting int
	// CompanyMCPTokenSet reports whether COMPANY_MCP_TOKEN is set, the
	// first part of the Company MCP row (ADR 0023 decision 10). The token
	// itself is never read here (ADR 0019 decision 3).
	CompanyMCPTokenSet bool
	// CompanyMCPAllowedTools is the number of names in COMPANY_MCP_TOOLS. The
	// names are never shown.
	CompanyMCPAllowedTools int
	// ZeroWireEnabled is ZERO_WIRE_ENABLED, the first part of the Zero
	// Wire row, last in the panel (ADR 0020 decision 21). The row's last
	// fetch changes at run time and is read through ZeroWireStatus.
	ZeroWireEnabled bool
}

// Investigator is the Investigator row (ADR 0029 decision 13). It is passed
// to FromConfig beside the configuration: INVESTIGATOR alone does not say
// whether this binary has an adapter for the mode (ADR 0027 decision 11).
type Investigator struct {
	// Mode is the mode the runs have: cli, api or off.
	Mode string
	// CLIVersion is the pinned version of the Claude CLI, a build constant;
	// "" in every mode but cli.
	CLIVersion string
}

// ZeroWireStatus is the run-time part of the Zero Wire row (ADR 0019
// decision 1, ADR 0020 decision 21), implemented by internal/cve and
// wired in cmd/ops-copilot. It is called only when Zero Wire is on.
type ZeroWireStatus interface {
	// LastFetched returns the last successful fetch of the feed
	// (MAX(fetched_at) of the stored briefings), or false when there is
	// none.
	LastFetched(ctx context.Context) (time.Time, bool, error)
}

// FromConfig returns the View of cfg. maxWaitingRuns is the waiting bound
// of the investigation.run kind (investigations.MaxWaitingRuns), a build
// constant passed beside the configuration (ADR 0019 decision 1). inv is
// the investigator in use, never read from cfg: an empty Mode becomes off,
// and CLIVersion is kept only when Mode is cli (ADR 0029 decision 13). The
// view's slices are copies, empty rather than nil when the list is empty,
// so the answer has [] and never null.
func FromConfig(cfg config.Config, maxWaitingRuns int, inv Investigator) View {
	if inv.Mode == "" {
		inv.Mode = "off"
	}
	if inv.Mode != "cli" {
		inv.CLIVersion = ""
	}
	return View{
		AllowedPeople:          len(cfg.AllowedEmails),
		AllowedDomains:         copyList(cfg.AllowedDomains),
		Admins:                 copyList(cfg.AdminEmails),
		Investigator:           inv,
		Model:                  cfg.Model,
		BudgetTokens:           cfg.InvestigationMaxTokens,
		BudgetTurns:            cfg.InvestigationMaxTurns,
		BudgetMinutes:          cfg.InvestigationMaxMinutes,
		ConcurrencyRunning:     cfg.InvestigationConcurrency,
		ConcurrencyWaiting:     maxWaitingRuns,
		CompanyMCPTokenSet:     cfg.CompanyMCPTokenSet(),
		CompanyMCPAllowedTools: len(cfg.CompanyMCPTools),
		// A bool carries no credential (ADR 0020 decision 22).
		ZeroWireEnabled: cfg.ZeroWireEnabled,
	}
}

// copyList returns a copy of list, empty and non-nil when list is empty.
func copyList(list []string) []string {
	return append(make([]string, 0, len(list)), list...)
}
