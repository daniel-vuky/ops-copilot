// Package httpapi is the HTTP adapter of the investigations domain (ADR
// 0024 §9, §10, §14; ADR 0030 §6): POST /api/investigations/{id}/runs,
// which runs an investigation again, POST
// /api/investigations/{id}/runs/{number}/stop, which stops one of its runs,
// and POST /api/investigations/{id}/runs/{number}/resend, which sends its
// latest report again. RegisterScreen adds the reads of the
// Investigations screen (ADR 0027 decisions 2 to 5): GET
// /api/investigations, GET /api/investigations/{id} and GET
// /api/investigations/{id}/runs/{number}/steps/{seq}. All serve any member.
//
// The routes are mounted behind the single /api guard (ADR 0007 §6), which
// has already checked the session, the allowlist and the CSRF token, set
// Cache-Control: no-store and put the Principal in the request context;
// the /api body policy (ADR 0009) around the guard gives each body its
// read deadline. No route has a body, and one that is sent is never read
// (ADR 0024 §9, §10; ADR 0027 decision 2; ADR 0030 §6).
//
// The service writes the one info line per run again, stop or resend (ADR
// 0024 §16, ADR 0030 §6); a read that succeeds writes none. The only line
// this package writes is a fault, with the operation, the parsed ids of the
// path, the request id, a fixed class and the type of the error's root
// cause (as ADR 0021 decision 5 logs a fault): never the request path or
// query (ADR 0013 §9), the member's email, or the error's text, which may
// hold an adapter's text (ADR 0024 §16).
package httpapi
