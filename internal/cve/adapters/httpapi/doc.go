// Package httpapi is the HTTP adapter of CVE findings (ADR 0020 decision
// 16, ADR 0018 decision 10): the findings list, one finding, ignore,
// reopen, "Scan now" and the per-project counts under /api/cve. The routes
// are mounted behind the single /api guard (ADR 0007 §6), which has
// already checked the session, the allowlist and the CSRF token, set
// Cache-Control: no-store and put the Principal in the request context;
// the /api body policy (ADR 0009) around the guard gives each body its
// read deadline and drains a refused one. The ignore body bound, 4 KiB, is
// below the drain limit cmd/ops-copilot sets, which stays unchanged.
//
// # Routes
//
// Any signed-in member may use every route; none is admin-only.
//
//	GET  /api/cve/findings                200
//	GET  /api/cve/findings/{id}           200
//	POST /api/cve/findings/{id}/ignore    200 ({"reason"})
//	POST /api/cve/findings/{id}/reopen    200 (no body read)
//	POST /api/cve/scan                    202 {} (no body read)
//	GET  /api/cve/projects                200
//
// # The list
//
// GET /api/cve/findings takes state (open, the default, new or ignored),
// project (a canonical positive decimal; an unknown project answers 404
// not_found), zero_wire (only "1"; ignored when Zero Wire is off) and
// offset (a canonical decimal, default 0), each at most once; any other
// parameter or value answers 400 bad_request. The answer:
//
//	{"display_tz": "Asia/Ho_Chi_Minh",
//	 "scan": {"last_at": "2026-12-10T23:00:00Z", "failed_at": null,
//	   "next_at": "2026-12-11T23:00:00Z", "active": false},
//	 "stack": {"projects": 1, "packages": 1, "not_scanned_total": 1,
//	   "not_scanned": [{"project_id": 2, "project": "Payments",
//	     "ecosystem": "Other", "name": "nginx", "reason": "other"}]},
//	 "tiles": {"critical": {"open": 0, "new": 0, "ignored": 0},
//	   "high": {...}, "medium": {...}, "low": {...}},
//	 "counts": {"open": 2, "new": 2, "ignored": 0},
//	 "zero_wire": {"enabled": true, "fetched_at": "2026-12-10T23:00:00Z",
//	   "match_count": 1},
//	 "findings": [<finding>, ...],
//	 "total": 2}
//
// stack and tiles are present only when offset is 0. next_at is null only
// when the scan kind has no next run (it is not registered). tiles always
// has the four bands.
//
// # A finding
//
//	{"id": 1, "project_id": 2, "project": "Payments", "severity": "high",
//	 "advisory_id": "GHSA-aaaa-bbbb-cccc", "aliases": ["CVE-2026-1111"],
//	 "summary": "...", "ecosystem": "npm", "package": "left-pad",
//	 "installed": "1.3.0", "guessed": false, "fixed": "1.3.1",
//	 "source": "by_hand", "first_seen_at": "2026-12-10T23:00:00Z",
//	 "state": "open", "new": true, "resolved_at": null,
//	 "ignored": null | {"by": "<email>", "at": "<time>", "reason": "..."},
//	 "zero_wire": null | {"slug": "...", "title": "...", "reviewed_on": "2026-12-01"}}
//
// fixed and resolved_at are null when unset; aliases, findings and
// not_scanned are [] when empty, never null. reviewed_on is the UTC date
// of the briefing's reviewed time (ADR 0018 decision 10). Every time is RFC
// 3339 in UTC.
//
// GET /api/cve/findings/{id} answers {"display_tz", "finding",
// "zero_wire": {"enabled", "fetched_at"}}. Ignore and reopen answer
// {"display_tz", "finding"}: the finding as stored after the change.
// GET /api/cve/projects answers {"projects": [{"project_id", "open",
// "new"}]}, every project with at least one open finding.
//
// # Ignore
//
// The body is one JSON object of at most 4 KiB (413 too_large above)
// whose one member is "reason", a string, spelled exactly and once;
// anything else, and a reason ADR 0020 decision 12 refuses, answers 400
// bad_request. The service trims the reason.
//
// # Errors and logs
//
// Errors use the envelope of ADR 0007 §6 with existing codes only. An id
// that is not a canonical positive decimal, or unknown, answers 404
// not_found; "Scan now" while a scan is queued or running answers 409
// duplicate. Messages are fixed strings and never quote the request.
//
// The service logs one line per ignore, reopen and "Scan now". This
// adapter logs only a fault (500 internal), at error with the operation
// and the error's text, which never holds a package, advisory, project
// name, reason or email; no line holds a request path (ADR 0013 §9, ADR
// 0020 decision 17).
package httpapi
