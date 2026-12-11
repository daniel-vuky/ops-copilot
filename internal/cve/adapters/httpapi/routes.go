package httpapi

import (
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// Route patterns of this package (ADR 0020 decision 16).
const (
	listPattern     = "GET /api/cve/findings"
	findingPattern  = "GET /api/cve/findings/{id}"
	ignorePattern   = "POST /api/cve/findings/{id}/ignore"
	reopenPattern   = "POST /api/cve/findings/{id}/reopen"
	scanPattern     = "POST /api/cve/scan"
	projectsPattern = "GET /api/cve/projects"
)

// APIMux is where the routes are mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Register mounts the CVE routes on h, behind its guard. Any member may
// use every route (ADR 0020 decision 16). displayTZ is DISPLAY_TZ,
// returned with every finding answer. A request without a Principal, on a
// route mounted outside the guard, answers 500 internal.
func Register(h APIMux, svc *cve.Service, displayTZ string) {
	hs := &handlers{svc: svc, displayTZ: displayTZ}
	h.HandleAPI(listPattern, signedIn(hs.list))
	h.HandleAPI(findingPattern, signedIn(hs.finding))
	h.HandleAPI(ignorePattern, signedIn(hs.ignore))
	h.HandleAPI(reopenPattern, signedIn(hs.reopen))
	h.HandleAPI(scanPattern, signedIn(hs.scan))
	h.HandleAPI(projectsPattern, signedIn(hs.projects))
}
