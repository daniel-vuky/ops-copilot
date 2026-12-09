// Package httpapi is the HTTP adapter of declared stacks (ADR 0016
// decision 14): the stack of a project under /api/projects/{id}/stack, its
// uploaded files and its hand entries. The routes are mounted behind the
// single /api guard (ADR 0007 §6), which has already checked the session,
// the allowlist and the CSRF token, set Cache-Control: no-store and put the
// Principal in the request context; the /api body policy (ADR 0009) around
// the guard gives each body its read deadline, and cmd/ops-copilot sets its
// drain limit to at least the upload bound of these routes.
//
// # Routes
//
// Any signed-in member may use every route; none is admin-only.
//
//	GET    /api/projects/{id}/stack                       200
//	POST   /api/projects/{id}/stack/files                 200 (multipart, part "file")
//	DELETE /api/projects/{id}/stack/files/{fileID}        200
//	POST   /api/projects/{id}/stack/packages              201 ({"ecosystem", "name", "version"})
//	DELETE /api/projects/{id}/stack/packages/{packageID}  200
//
// Every answer is the whole stack:
//
//	{"package_count": 12, "display_tz": "Asia/Ho_Chi_Minh",
//	 "files": [{"id": 3, "name": "go.mod", "ecosystem": "Go",
//	   "package_count": 11, "guessed": false, "uploaded_at": "2026-12-09T09:00:00Z"}],
//	 "packages": [{"id": 7, "ecosystem": "Other", "name": "nginx",
//	   "version": "1.25", "scanned": false}]}
//
// package_count is the files' counts plus the hand entries; packages are
// the hand entries only; scanned is false only for Other; times are RFC
// 3339 in UTC. Lists are never null. "Unassigned" has an empty stack.
//
// # Uploads
//
// An upload is judged in the order of ADR 0016 decision 9: the project id,
// the project (404 not_found, then 400 bad_request for "Unassigned"), the
// declared length (413 too_large over the file limit plus
// stacks.BodySlack, before the body is read), the multipart body up to its
// "file" part (400 bad_request; 413 too_large past the bound), the part's
// file name, compared byte for byte with the eight accepted names (415
// unsupported_type), then the parse slot (503 busy with Retry-After: 5)
// and the file itself, counted while read (413 too_large past the file
// limit) and parsed (400 bad_request with a fixed reason, at most a line
// number). A refused file changes nothing.
//
// # Hand entries
//
// The body is one JSON object of at most stacks.MaxHandBody (4 KiB; 413
// too_large above) whose members are exactly "ecosystem", "name" and
// "version", each a string, spelled exactly and each once; anything else
// answers 400 bad_request. An entry that breaks a rule of ADR 0016
// decision 12 answers 400 bad_request, the 501st 400 bad_request, and an
// entry the project already has 409 duplicate.
//
// # Errors and logs
//
// Errors use the envelope of ADR 0007 §6, with the codes of ADR 0007, ADR
// 0008 and ADR 0016 decision 10, and no other member. An id that is not a
// canonical positive decimal, an unknown project, and a file or entry of
// another project answer 404 not_found. Messages are fixed strings and
// never quote a package name, a version, the client's file name or file
// content (ADR 0016 decision 15).
//
// The service logs one line per change. This adapter logs one info line,
// with the project id and a fixed outcome, only for an upload refused
// before it reaches the service; and an error line for a fault (500
// internal), with the operation.
package httpapi

import (
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// Route patterns of this package (ADR 0016 decision 14).
const (
	stackPattern         = "GET /api/projects/{id}/stack"
	uploadPattern        = "POST /api/projects/{id}/stack/files"
	removeFilePattern    = "DELETE /api/projects/{id}/stack/files/{fileID}"
	addPackagePattern    = "POST /api/projects/{id}/stack/packages"
	removePackagePattern = "DELETE /api/projects/{id}/stack/packages/{packageID}"
)

// APIMux is where the routes are mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Register mounts the stack routes on h, behind its guard. Any member may
// use every route (ADR 0016 decision 14). displayTZ is DISPLAY_TZ, returned
// with every stack so the UI shows upload dates in that zone. A request
// without a Principal, on a route mounted outside the guard, answers 500
// internal.
func Register(h APIMux, svc *stacks.Service, displayTZ string) {
	hs := &handlers{svc: svc, displayTZ: displayTZ}
	h.HandleAPI(stackPattern, signedIn(hs.stack))
	h.HandleAPI(uploadPattern, signedIn(hs.upload))
	h.HandleAPI(removeFilePattern, signedIn(hs.removeFile))
	h.HandleAPI(addPackagePattern, signedIn(hs.addPackage))
	h.HandleAPI(removePackagePattern, signedIn(hs.removePackage))
}
