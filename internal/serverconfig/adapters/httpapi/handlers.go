package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// msgInternal is the message of a 500 answer. It quotes nothing.
const msgInternal = "internal error"

// serverBody is the answer of GET /api/settings/server: one member per row
// of serverconfig.View, in the panel's order, then display_tz, and no other
// member (ADR 0019 decision 2, ADR 0020 decision 21). A ticket that adds a
// row adds its member here and to the adapter test's row list.
type serverBody struct {
	AllowedPeople  int           `json:"allowed_people"`
	AllowedDomains []string      `json:"allowed_domains"`
	Admins         []string      `json:"admins"`
	CompanyMCP     companyMCPRow `json:"company_mcp"`
	ZeroWire       zeroWireRow   `json:"zero_wire"`
	DisplayTZ      string        `json:"display_tz"`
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
