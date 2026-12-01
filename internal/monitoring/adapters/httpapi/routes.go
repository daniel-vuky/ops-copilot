package httpapi

import (
	"net/http"

	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
)

// MaxAPIBodyBytes is the most bytes of a request body of the webhooks admin
// API, the JSON body bound of ADR 0012 §4. It is not the bound of the hook
// routes, whose bodies UC-13 reads.
const MaxAPIBodyBytes = 64 << 10

// Route patterns of the webhooks admin API (ADR 0012 §8).
const (
	webhooksPattern = "GET /api/webhooks"
	rotatePattern   = "POST /api/webhooks/{source}"
)

// APIMux is where the admin routes are mounted: the inner mux behind the
// /api guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Register mounts the webhooks admin API on h, behind its guard and
// authhttp.RequireAdmin: a member gets 403 forbidden on every route,
// whatever the source (ADR 0002 §3, ADR 0012 §8). displayTZ is DISPLAY_TZ,
// returned by GET /api/webhooks so Settings shows the last accepted time in
// that zone (ADR 0001 §2). Call it before the server starts.
//
// The guard (ADR 0007 §6) has already checked the session, the allowlist
// and the CSRF token and put the Principal in the request context; the
// /api body policy (ADR 0009) around it gives each body its read deadline.
// Every answer carries Cache-Control: no-store.
//
// # GET /api/webhooks
//
// 200 with every source, New Relic first, and DISPLAY_TZ. path_hint and
// last_accepted_at are always present, null when they do not apply.
// last_accepted_at is RFC 3339 in UTC, the last authenticated request to
// the current URL, at most a minute stale (ADR 0012 §7). The full URL is
// never returned here.
//
//	{"webhooks": [
//	  {"source": "newrelic", "state": "not_set", "path_hint": null, "last_accepted_at": null},
//	  {"source": "azure", "state": "set", "path_hint": "/hooks/azure/•••••02fe",
//	   "last_accepted_at": "2026-12-01T09:30:00Z"}],
//	 "display_tz": "Asia/Ho_Chi_Minh"}
//
// # POST /api/webhooks/{source}
//
// Creates or rotates the URL of source ("newrelic" or "azure", exactly).
// The body is one JSON object of at most MaxAPIBodyBytes with one member,
// last4: the last 4 characters of the path_hint the admin saw, or "" when
// the source was not set.
//
//	{"last4": "02fe"}
//
// 200 with the new URL, PUBLIC_URL + "/hooks/" + source + "/" + token, the
// only time any API returns it (ADR 0012 §6); the old URL stops working at
// once:
//
//	{"url": "https://ops.example.com/hooks/azure/<43-character token>"}
//
// # Errors
//
// The envelope of ADR 0007 §6 and the codes of ADR 0007 §6 and ADR 0008,
// with no new code:
//
//   - 400 bad_request: a body that is not one JSON object, has a member
//     other than last4, data after the object, or last4 missing, null, not
//     a string, or neither "" nor 4 base64url characters; a stalled or
//     unreadable body.
//   - 403 forbidden: a member, on every route.
//   - 404 not_found: a source other than "newrelic" or "azure", refused
//     before the body is read.
//   - 409 duplicate: last4 is not the current token's ("" when none is
//     set): another create or rotation came first, so nothing changed and
//     the URL it showed keeps working (ADR 0012 §8).
//   - 413 too_large: a body over MaxAPIBodyBytes.
//   - 500 internal: anything else, logged without the request's values or
//     any URL.
//
// Register panics when svc is nil.
func Register(h APIMux, svc *monitoring.Service, displayTZ string) {
	if svc == nil {
		panic("monitoring httpapi: Register needs the monitoring service")
	}
	hs := &webhookHandlers{svc: svc, displayTZ: displayTZ}
	h.HandleAPI(webhooksPattern, authhttp.RequireAdmin(http.HandlerFunc(hs.list)))
	h.HandleAPI(rotatePattern, authhttp.RequireAdmin(http.HandlerFunc(hs.rotate)))
}
