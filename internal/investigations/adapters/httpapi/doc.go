// Package httpapi is the HTTP adapter of the investigations domain (ADR
// 0024 §9, §10, §14): POST /api/investigations/{id}/runs, which runs an
// investigation again, and POST /api/investigations/{id}/runs/{number}/stop,
// which stops one of its runs. Both serve any member.
//
// The routes are mounted behind the single /api guard (ADR 0007 §6), which
// has already checked the session, the allowlist and the CSRF token, set
// Cache-Control: no-store and put the Principal in the request context;
// the /api body policy (ADR 0009) around the guard gives each body its
// read deadline. Neither route has a body, and one that is sent is never
// read (ADR 0024 §9, §10).
//
// The service writes the one info line per run again or stop (ADR 0024
// §16). The only line this package writes is a fault, with the operation,
// the parsed ids, the request id, a fixed class and the type of the
// error's root cause (as ADR 0021 decision 5 logs a fault): never the
// request path or query (ADR 0013 §9), the member's email, or the error's
// text, which may hold an adapter's text (ADR 0024 §16).
package httpapi
