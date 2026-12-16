// Package httpapi is the HTTP adapter of the server configuration view
// (ADR 0019 decision 2): GET /api/settings/server, which shows every member
// and admin the rows of serverconfig.View.
//
// The route is mounted behind the single /api guard (ADR 0007 §6), which
// has already checked the session and the allowlist, set Cache-Control:
// no-store and put the Principal in the request context. There is no route
// that changes the configuration. The answer is built from one struct with
// one JSON member per row and no other member, so nothing reaches it unless
// a ticket names it (ADR 0019 decision 3). The adapter writes one log
// line only, when the Zero Wire port fails: its error, which never holds a
// configuration value (ADR 0019 decision 2, ADR 0020 decision 21).
package httpapi
