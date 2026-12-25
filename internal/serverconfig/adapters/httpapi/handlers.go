package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/serverconfig"
)

// msgInternal is the message of a 500 answer. It quotes nothing.
const msgInternal = "internal error"

// serverBody is the answer of GET /api/settings/server: one member per row
// of serverconfig.View, in the panel's order, then display_tz, and no other
// member (ADR 0019 decision 2, ADR 0020 decision 21). A ticket that adds a
// row adds its member here and to the adapter test's row list.
type serverBody struct {
	AllowedPeople  int             `json:"allowed_people"`
	AllowedDomains []string        `json:"allowed_domains"`
	Admins         []string        `json:"admins"`
	Investigator   investigatorRow `json:"investigator"`
	Model          string          `json:"model"`
	Budget         budgetRow       `json:"budget"`
	Concurrency    concurrencyRow  `json:"concurrency"`
	CompanyMCP     companyMCPRow   `json:"company_mcp"`
	ZeroWire       zeroWireRow     `json:"zero_wire"`
	DisplayTZ      string          `json:"display_tz"`
}

// investigatorRow is the Investigator row (ADR 0029 decision 13): the mode
// the runs have (cli, api or off) and the pinned version of the Claude CLI,
// null in every mode but cli.
type investigatorRow struct {
	Mode       string  `json:"mode"`
	CLIVersion *string `json:"cli_version"`
}

// newInvestigatorRow returns the row of inv. Like nonNil for the lists, it
// holds for a View that FromConfig did not build: no mode is off, and a
// version is shown in cli mode only.
func newInvestigatorRow(inv serverconfig.Investigator) investigatorRow {
	row := investigatorRow{Mode: inv.Mode}
	if row.Mode == "" {
		row.Mode = "off"
	}
	if row.Mode == "cli" && inv.CLIVersion != "" {
		row.CLIVersion = &inv.CLIVersion
	}
	return row
}

// budgetRow is the Budget per run row (ADR 0024 decision 15): the token,
// turn and minute budgets of one investigation run.
type budgetRow struct {
	Tokens  int64 `json:"tokens"`
	Turns   int   `json:"turns"`
	Minutes int   `json:"minutes"`
}

// concurrencyRow is the Concurrency row (ADR 0024 decision 15): how many
// runs run at once and how many may wait.
type concurrencyRow struct {
	Running int `json:"running"`
	Waiting int `json:"waiting"`
}

// companyMCPRow is the Company MCP row (ADR 0023 decision 10): whether its
// token is set and how many tools are allowed, never the token or a name.
type companyMCPRow struct {
	TokenSet     bool `json:"token_set"`
	AllowedTools int  `json:"allowed_tools"`
}

// zeroWireRow is the Zero Wire row (ADR 0020 decision 21): whether it is
// on and its last successful fetch, RFC 3339 in UTC or null.
type zeroWireRow struct {
	Enabled       bool    `json:"enabled"`
	LastFetchedAt *string `json:"last_fetched_at"`
}

// writeJSON writes v as JSON with status and Cache-Control: no-store. The
// /api guard sets no-store too (ADR 0007 §6); it is set here as well so the
// answer never depends on the guard for it.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
