package httpapi

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/serverconfig"
)

// serverPattern is the one route of the server configuration view (ADR
// 0019 decision 2).
const serverPattern = "GET /api/settings/server"

// APIMux is where the route is mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Register mounts GET /api/settings/server on h, behind its guard, for
// members and admins alike. v is built once at start by
// serverconfig.FromConfig; zw is the Zero Wire row's run-time part, or nil
// when nothing reports it; displayTZ is DISPLAY_TZ. Call it before the
// server starts.
//
// # GET /api/settings/server
//
// 200 with one JSON object whose members are exactly the rows, then
// display_tz:
//
//	{"allowed_people": 18, "allowed_domains": [], "admins": ["admin@example.com"],
//	 "investigator": {"mode": "cli", "cli_version": "2.1.326"},
//	 "model": "claude-opus-5-5", "budget": {"tokens": 200000, "turns": 30, "minutes": 10},
//	 "concurrency": {"running": 2, "waiting": 20},
//	 "company_mcp": {"token_set": true, "allowed_tools": 4},
//	 "zero_wire": {"enabled": true, "last_fetched_at": "2026-12-10T23:00:07Z"},
//	 "display_tz": "Asia/Ho_Chi_Minh"}
//
// allowed_people is the number of ALLOWED_EMAILS entries; the entries are
// never returned. allowed_domains and admins are sorted, and [] when empty,
// never null. investigator is the mode the runs have (cli, api or off), and
// cli_version the pinned Claude CLI, null in every mode but cli (ADR 0029
// decision 13). model is MODEL; budget holds INVESTIGATION_MAX_TOKENS,
// INVESTIGATION_MAX_TURNS and INVESTIGATION_MAX_MINUTES; concurrency holds
// INVESTIGATION_CONCURRENCY and the waiting bound passed to FromConfig (ADR
// 0024 decision 15). company_mcp says whether COMPANY_MCP_TOKEN is set
// and counts the names in COMPANY_MCP_TOOLS; neither value is returned (ADR
// 0023 decision 10). zero_wire.last_fetched_at is RFC 3339 in UTC, or null when
// Zero Wire is off (zw is then not called), never fetched, or zw is nil
// (ADR 0020 decision 21). When zw fails the answer is 500 internal, with
// no partial answer, and zw's error is logged at error (ADR 0019 decision
// 1). HEAD answers as GET without a body; any other method answers the
// guarded mux's JSON 405 with Allow: GET, HEAD. Every answer carries
// Cache-Control: no-store.
func Register(h APIMux, v serverconfig.View, zw serverconfig.ZeroWireStatus, displayTZ string) {
	fixed := serverBody{
		AllowedPeople:  v.AllowedPeople,
		AllowedDomains: nonNil(v.AllowedDomains),
		Admins:         nonNil(v.Admins),
		Investigator:   newInvestigatorRow(v.Investigator),
		Model:          v.Model,
		Budget:         budgetRow{Tokens: v.BudgetTokens, Turns: v.BudgetTurns, Minutes: v.BudgetMinutes},
		Concurrency:    concurrencyRow{Running: v.ConcurrencyRunning, Waiting: v.ConcurrencyWaiting},
		CompanyMCP:     companyMCPRow{TokenSet: v.CompanyMCPTokenSet, AllowedTools: v.CompanyMCPAllowedTools},
		ZeroWire:       zeroWireRow{Enabled: v.ZeroWireEnabled},
		DisplayTZ:      displayTZ,
	}
	h.HandleAPI(serverPattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := fixed
		if fixed.ZeroWire.Enabled && zw != nil {
			ctx := r.Context()
			at, ok, err := zw.LastFetched(ctx)
			if err != nil {
				// A client that went away is not a fault of the server.
				level := slog.LevelError
				if ctx.Err() != nil {
					level = slog.LevelDebug
				}
				logging.FromContext(ctx).LogAttrs(ctx, level, "server configuration request failed",
					slog.String("op", "zero wire last fetched"), slog.String("error", err.Error()))
				httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
				return
			}
			if ok {
				s := at.UTC().Format(time.RFC3339)
				body.ZeroWire.LastFetchedAt = &s
			}
		}
		writeJSON(w, http.StatusOK, body)
	}))
}

// nonNil returns a copy of list, empty and non-nil when list is empty, so
// the answer never holds null and a caller's later change to v cannot reach
// it.
func nonNil(list []string) []string {
	return append(make([]string, 0, len(list)), list...)
}
