// Package httpapi is the HTTP adapter of the overview (ADR 0031 decisions 2
// to 4): GET /api/status, which the shell polls on every page, and GET
// /api/dashboard. Both serve any member.
//
// The routes are mounted behind the single /api guard (ADR 0007 §6), which
// has already checked the session and the allowlist, set Cache-Control:
// no-store and put the Principal in the request context. They take no query
// parameter, never read a body and write nothing.
//
// Each answer is built from structs that name every member, so nothing
// reaches it unless a member is added here. The only line this package
// writes is a fault, with the name of the part that failed, the request id,
// a fixed class and the type of the error's root cause: never the request
// path or query (ADR 0013 §9) or the error's text (ADR 0031 decision 2).
package httpapi
