// Package httpapi is the HTTP adapter of apikeys (ADR 0014 decision 8):
// GET and POST /api/keys and POST /api/keys/{id}/revoke. The routes are
// mounted behind the single /api guard (ADR 0007 §6), which has already
// checked the session, the allowlist and the CSRF token, set Cache-Control:
// no-store and put the Principal in the request context; the /api body
// policy (ADR 0009) around the guard gives each body its read deadline.
//
// The guard reads only the session cookie, so no route here accepts an API
// key in Authorization or x-api-key (ADR 0014 decision 8).
//
// # GET /api/keys
//
// 200 with the live keys (neither revoked nor expired) the caller may see,
// newest first: their own, or everyone's for an admin; and DISPLAY_TZ so
// Settings shows the times in that zone (ADR 0001 §2). Each key has
// exactly these members; times are RFC 3339 in UTC and last_used_at is
// null until the key's first accepted /mcp request (ADR 0014 decision 5).
// The key itself and its hash are never listed.
//
//	{"keys": [{"id": 3, "name": "laptop", "owner": "mia@example.org",
//	  "prefix": "oc_AbCd", "scope": "docs:read",
//	  "created_at": "2026-12-01T09:30:00Z", "last_used_at": null,
//	  "expires_at": "2027-03-01T09:30:00Z"}],
//	 "display_tz": "Asia/Ho_Chi_Minh"}
//
// # POST /api/keys
//
// Creates a key for the caller (any member, for themselves). The body is
// one JSON object of at most MaxBodyBytes with exactly two members, each
// required, spelled exactly and given once: name (1 to 100 characters
// after trimming, ADR 0012 §2) and expires_in_days (an integer, 1 to 365).
//
//	{"name": "laptop", "expires_in_days": 90}
//
// 201 with Cache-Control: no-store, the members of a listed key and key,
// the full key: the only time any API returns it.
//
//	{"id": 3, "name": "laptop", ..., "key": "oc_<43 base64url characters>"}
//
// # POST /api/keys/{id}/revoke
//
// 204 with no body once the key is revoked; the next /mcp request with it
// is refused. A member revokes their own keys only, an admin anyone's. It is
// idempotent: a key the caller may revoke that is already revoked or
// expired answers 204 and changes nothing. The route never reads a body.
//
// # Errors
//
// The envelope of ADR 0007 §6 and the codes of ADR 0007 §6, 0008 and 0012
// §8, with no new code:
//
//   - 400 bad_request: a create body that is not one JSON object, has a
//     member other than name and expires_in_days (in any case, or twice),
//     data after the object, a member missing, null or of the wrong type;
//     a name or expiry outside the rules, with a fixed message naming the
//     rule; text that is not valid Unicode (invalid UTF-8, or a surrogate
//     escape without its pair); a stalled or unreadable body.
//   - 404 not_found: an id that is not a positive decimal number written
//     without sign or leading zero, an unknown id, or another person's key
//     for a member: the same bytes, so a member never learns that another
//     person's key exists.
//   - 409 duplicate: a create past apikeys.MaxLive live keys (ADR 0012 §8).
//   - 413 too_large: a body over MaxBodyBytes.
//   - 500 internal: anything else, logged without the request's values or
//     any key.
package httpapi

import (
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
)

// MaxBodyBytes is the most bytes of a create body (ADR 0014 decision 8).
const MaxBodyBytes = 4 << 10

// Route patterns of this package (ADR 0014 decision 8).
const (
	listPattern   = "GET /api/keys"
	createPattern = "POST /api/keys"
	revokePattern = "POST /api/keys/{id}/revoke"
)

// APIMux is where the routes are mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Register mounts the API key routes on h, behind its guard (ADR 0014
// decision 8). displayTZ is DISPLAY_TZ, returned by GET /api/keys (ADR 0001
// §2). Every member may list, create and revoke their own keys; an admin
// lists and revokes everyone's. A request without a Principal, on a route
// mounted outside the guard, answers 500 internal. Call it before the
// server starts. Register panics when svc is nil.
func Register(h APIMux, svc *apikeys.Service, displayTZ string) {
	if svc == nil {
		panic("apikeys httpapi: Register needs the API key service")
	}
	hs := &handlers{svc: svc, displayTZ: displayTZ}
	h.HandleAPI(listPattern, http.HandlerFunc(hs.list))
	h.HandleAPI(createPattern, http.HandlerFunc(hs.create))
	h.HandleAPI(revokePattern, http.HandlerFunc(hs.revoke))
}
