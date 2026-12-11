package httpapi

import (
	"net/http"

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
// serverconfig.FromConfig. Call it before the server starts.
//
// # GET /api/settings/server
//
// 200 with one JSON object whose members are exactly the rows:
//
//	{"allowed_people": 18, "allowed_domains": [], "admins": ["admin@example.com"]}
//
// allowed_people is the number of ALLOWED_EMAILS entries; the entries are
// never returned. allowed_domains and admins are sorted, and [] when empty,
// never null. HEAD answers as GET without a body; any other method answers
// the guarded mux's JSON 405 with Allow: GET, HEAD. Every answer carries
// Cache-Control: no-store.
func Register(h APIMux, v serverconfig.View) {
	body := serverBody{
		AllowedPeople:  v.AllowedPeople,
		AllowedDomains: nonNil(v.AllowedDomains),
		Admins:         nonNil(v.Admins),
	}
	h.HandleAPI(serverPattern, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, body)
	}))
}

// nonNil returns a copy of list, empty and non-nil when list is empty, so
// the answer never holds null and a caller's later change to v cannot reach
// it.
func nonNil(list []string) []string {
	return append(make([]string, 0, len(list)), list...)
}
