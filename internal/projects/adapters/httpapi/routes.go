// Package httpapi is the HTTP adapter of projects (ADR 0012 §4): GET and
// POST /api/projects, GET and PUT /api/projects/{id}, and the admin-only
// PUT /api/projects/{id}/repositories and PUT /api/projects/{id}/recipients.
// The routes are mounted behind the single /api guard (ADR 0007 §6), which
// has already checked the session, the allowlist and the CSRF token, set
// Cache-Control: no-store and put the Principal in the request context; the
// /api body policy (ADR 0009) around the guard gives each body its read
// deadline.
//
// # Requests
//
// Every body is one JSON object of at most MaxBodyBytes (64 KiB); a larger
// one answers 413 too_large. A member it does not list, data after the
// object, a value of the wrong JSON type, and a missing or null member
// answer 400 bad_request. Member names must be spelled exactly as below
// (no case folding) and appear at most once; a name in another case or a
// repeated name answers 400 bad_request. Lists replace the whole section; the
// service trims values and collapses duplicates.
//
//	POST /api/projects, PUT /api/projects/{id}
//	  {"name": "Payments", "newrelic_apps": ["pay-api"], "resource_groups": ["rg-pay"]}
//	PUT /api/projects/{id}/repositories
//	  {"repositories": ["acme/pay"]}
//	PUT /api/projects/{id}/recipients
//	  {"recipients": ["ops@example.com"]}
//
// The create and core bodies take no repositories or recipients, so a
// member can change those through no route.
//
// # Answers
//
// GET /api/projects answers 200 with every project, "Unassigned" first
// then by name, and the length of each list:
//
//	{"projects": [{"id": 1, "name": "Unassigned", "builtin": true,
//	  "newrelic_app_count": 0, "resource_group_count": 0,
//	  "repository_count": 0, "recipient_count": 2}, ...]}
//
// GET /api/projects/{id} answers 200, POST /api/projects 201, and each PUT
// 200, with the project and all its lists (a member reads repositories and
// recipients too). Lists are never null. Times are RFC 3339 in UTC;
// "Unassigned" has 1970-01-01T00:00:00Z until its first write.
//
//	{"id": 2, "name": "Payments", "builtin": false,
//	 "newrelic_apps": ["pay-api"], "resource_groups": ["rg-pay"],
//	 "repositories": ["acme/pay"], "recipients": ["ops@example.com"],
//	 "created_at": "2026-12-01T09:00:00Z", "updated_at": "2026-12-01T09:00:00Z"}
//
// # Errors
//
// Errors use the envelope of ADR 0007 §6 and the codes of ADR 0007 §6 and
// ADR 0008, with no new code. This adapter adds two optional members inside
// "error", for the SPA to show the message next to its field:
//
//	{"error": {"code": "duplicate",
//	  "message": "New Relic app \"PAY-API\" already belongs to project \"Payments\"",
//	  "field": "newrelic_apps", "entry": "PAY-API"}}
//
// The added members are:
//
//   - "field" is the request member the error is about: "name",
//     "newrelic_apps", "resource_groups", "repositories" or "recipients".
//     It is set on every 409 duplicate and every 400 bad_request about an
//     entry, and on a 400 for a missing or null member.
//   - "entry" is the refused value, trimmed and cut to
//     projects.MaxEntryBytes. It is absent when the value is empty or the
//     error is about the whole list (more than projects.MaxEntries
//     entries).
//
// The answers are:
//
//   - 400 bad_request: a malformed body; an invalid entry or a recipient
//     the mail-recipient check refuses (ADR 0012 §2, §3), naming the
//     entry; any change of "Unassigned" through PUT /api/projects/{id}, and
//     any repositories on it.
//   - 403 forbidden: a member on the repositories or recipients route,
//     whatever the id.
//   - 404 not_found: an id that is not a positive decimal number written
//     without sign or leading zero, or that no project has, on every route.
//     A malformed id is refused before the body is read; an unknown one
//     after the body is parsed.
//   - 409 duplicate: a project name, New Relic app or resource group that
//     another project owns, ignoring ASCII case, naming the entry and that
//     project.
//   - 413 too_large: a body over MaxBodyBytes.
//   - 500 internal: anything else, logged without the request's values.
package httpapi

import (
	"net/http"

	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// MaxBodyBytes is the most bytes of a request body of these routes (ADR
// 0012 §4).
const MaxBodyBytes = 64 << 10

// Route patterns of this package (ADR 0012 §4).
const (
	listPattern         = "GET /api/projects"
	createPattern       = "POST /api/projects"
	getPattern          = "GET /api/projects/{id}"
	corePattern         = "PUT /api/projects/{id}"
	repositoriesPattern = "PUT /api/projects/{id}/repositories"
	recipientsPattern   = "PUT /api/projects/{id}/recipients"
)

// APIMux is where the routes are mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Register mounts the project routes on h, behind its guard. Any member
// may list, read, create and edit the core section (name, New Relic apps,
// resource groups); only an admin may replace repositories and recipients
// (ADR 0002 §3, ADR 0012 §4). A request without a Principal, on a route
// mounted outside the guard, answers 500 internal.
func Register(h APIMux, svc *projects.Service) {
	hs := &handlers{svc: svc}
	h.HandleAPI(listPattern, signedIn(hs.list))
	h.HandleAPI(createPattern, signedIn(hs.create))
	h.HandleAPI(getPattern, signedIn(hs.get))
	h.HandleAPI(corePattern, signedIn(hs.updateCore))
	h.HandleAPI(repositoriesPattern, authhttp.RequireAdmin(http.HandlerFunc(hs.setRepositories)))
	h.HandleAPI(recipientsPattern, authhttp.RequireAdmin(http.HandlerFunc(hs.setRecipients)))
}
