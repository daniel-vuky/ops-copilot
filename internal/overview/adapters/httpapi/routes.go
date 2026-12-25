package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/overview"
)

// Route patterns of the overview (ADR 0031 decisions 3 and 4).
const (
	statusPattern    = "GET /api/status"
	dashboardPattern = "GET /api/dashboard"
)

// APIMux is where the routes are mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Register mounts both routes on h, behind its guard, for members and
// admins alike. logger receives the fault lines. A request without a
// Principal, on a route mounted outside the guard, answers 500 internal and
// reads nothing. Call it before the server starts.
//
// Every answer carries Cache-Control: no-store. Times are RFC 3339 in UTC;
// what is unset is null; a list is never null.
//
// # GET /api/status
//
//	{"display_tz": "Asia/Ho_Chi_Minh",
//	 "investigator": {"state": "ready", "mode": "cli"},
//	 "scheduler": {"state": "running", "last_run_at": "2026-12-25T02:38:00Z"},
//	 "company_mcp": {"state": "reachable"},
//	 "secret_filter": {"state": "on"},
//	 "badges": {"investigating": 1, "new_urgent_findings": 2}}
//
// investigator.state is off, checking, ready or disabled (ADR 0029 decision
// 7) and mode cli, api or off; scheduler.state is running or stalled (ADR
// 0031 decision 12); company_mcp.state is off, checking, reachable or
// unreachable (ADR 0023 decision 9). secret_filter.state is always on: the
// filter is compiled in and has no switch.
//
// # GET /api/dashboard
//
//	{"display_tz": "Asia/Ho_Chi_Minh", "now": "2026-12-25T02:38:00Z",
//	 "alerts": {"newrelic": 3, "azure": 1},
//	 "runs": {"investigating": 1, "queued": 1, "limit": 2,
//	          "current": [{"investigation_id": 42, "title": "…", "source": "newrelic", "number": 1,
//	                       "started_at": "…", "turns": 7, "tokens": 41200, "running_ms": 192000}]},
//	 "budget": {"tokens": 200000, "turns": 30, "minutes": 10},
//	 "cves": {"new": {"critical": 0, "high": 2, "medium": 1, "low": 0},
//	          "scan": {"last_at": "…", "failed_at": null, "active": false}},
//	 "documents": {"count": 128, "size_bytes": 77594624, "without_text": 3},
//	 "activity": {
//	   "alerts": [{"event_id": 88, "at": "…", "severity": "high", "investigation_id": 42, "title": "…",
//	               "source": "newrelic", "project_id": 3, "project": "…", "first": true,
//	               "state": "investigating", "end_reason": null, "turns": 7, "has_fix": false}],
//	   "findings": [{"finding_id": 12, "at": "…", "severity": "high", "advisory_id": "…", "package": "…",
//	                 "installed": "…", "fixed": "…", "source": "composer.lock", "project_id": 3, "project": "…",
//	                 "state": "open", "new": true}]},
//	 "webhooks": [{"source": "newrelic", "state": "set", "last_accepted_at": "…"}],
//	 "channels": [{"channel": "email", "state": "working", "failed_attempts": 0, "last_at": "…"}]}
//
// What each figure counts is set in ADR 0031 decisions 5 to 11. The state
// of an alert is that of its investigation's latest run, null when it has
// none. No answer holds a webhook's path hint, a channel's target or an
// error text.
//
// # Errors
//
// The envelope of ADR 0007 §6, no new code:
//
//   - 400 bad_request: any query parameter.
//   - 405 method_not_allowed: any method but GET and HEAD (from the mux).
//   - 500 internal: a part could not be read; there is no partial answer.
//
// Register panics when svc or logger is nil.
func Register(h APIMux, svc *overview.Service, logger *slog.Logger) {
	if svc == nil {
		panic("overview httpapi: Register needs the overview service")
	}
	if logger == nil {
		panic("overview httpapi: Register needs a logger")
	}
	hs := &handlers{svc: svc, log: logger}
	h.HandleAPI(statusPattern, checked(hs.status))
	h.HandleAPI(dashboardPattern, checked(hs.dashboard))
}
