// Package httpserver is the HTTP adapter: the route table of the single public
// port (ADR 0001 §2), its middleware, the health endpoint and the server.
package httpserver

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// Route patterns owned by the router.
const (
	healthzPattern = "GET /healthz"
	apiPattern     = "/api/"
	uiPattern      = "/"
)

// machinePrefixes are the fallback patterns of the machine-facing routes. Any
// path they match and no more specific handler serves gets a JSON 404.
// "/mcp" is exact, so "/mcp/x" belongs to the UI.
var machinePrefixes = []string{apiPattern, "/mcp", "/oauth/", "/.well-known/", "/hooks/"}

// Router is the http.Handler of the public port. It wraps an http.ServeMux in
// the middleware chain: request id, security headers, access log, recover,
// then the mux.
type Router struct {
	mux     *http.ServeMux
	handler http.Handler
}

// NewRouter builds the route table. logger is the base logger (nil means
// slog.Default()); ready drives /healthz (nil means never ready); ui serves
// every path no other route claims (nil means SPAHandler(nil), the built-in
// placeholder page); api serves every path under /api/ (nil means the JSON 404
// of the other machine-facing routes). The caller wraps api in the single
// /api guard (ADR 0007 §6); the router adds only the common middleware.
// The UI handler only answers GET and HEAD.
func NewRouter(logger *slog.Logger, ready *Readiness, ui, api http.Handler) *Router {
	if logger == nil {
		logger = slog.Default()
	}
	if ready == nil {
		ready = &Readiness{}
	}
	if ui == nil {
		ui = SPAHandler(nil)
	}

	mux := http.NewServeMux()
	mux.Handle(healthzPattern, healthHandler(ready))
	for _, p := range machinePrefixes {
		if p == apiPattern && api != nil {
			mux.Handle(p, api)
			continue
		}
		mux.Handle(p, http.HandlerFunc(notFound))
	}
	// "/" stays method-less: "GET /" would conflict with "/api/" and the other
	// method-less fallbacks, so the method check lives in uiOnlyGet.
	mux.Handle(uiPattern, uiOnlyGet(ui))

	return &Router{
		mux:     mux,
		handler: requestID(logger, securityHeaders(apiNoStore(accessLog(recoverPanic(mux))))),
	}
}

// Handle registers h for pattern (http.ServeMux syntax). A more specific
// pattern wins over the fallbacks, so "GET /oauth/google/start" overrides the
// /oauth/ 404.
//
// Every /api route sits behind the single guard passed to NewRouter as api
// (ADR 0007 §6), so Handle panics for a pattern whose path, after the
// optional method and host, is /api or under /api/ (escapes decoded, the path
// cleaned), and for one whose first path segment is a wildcard, which could
// match "api". Like http.ServeMux.Handle, it also panics when pattern
// conflicts with one already registered; call it before the server starts.
func (r *Router) Handle(pattern string, h http.Handler) {
	if mayMatchAPI(pattern) {
		panic(fmt.Sprintf("httpserver: pattern %q could serve /api outside its guard (ADR 0007 §6); mount /api routes through the api handler", pattern))
	}
	r.mux.Handle(pattern, h)
}

// ServeHTTP runs the middleware chain and the route table.
func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.handler.ServeHTTP(w, req)
}

// mayMatchAPI reports whether the http.ServeMux pattern "[METHOD ][HOST]/PATH"
// could match a path at or under /api: its path, unescaped and cleaned, is
// /api or under /api/, or its first segment is a wildcard other than {$}.
// A pattern with no path is left to http.ServeMux, which rejects it.
func mayMatchAPI(pattern string) bool {
	rest := pattern
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		rest = strings.TrimLeft(rest[i:], " \t")
	}
	i := strings.IndexByte(rest, '/')
	if i < 0 {
		return false
	}
	p := rest[i:]
	if u, err := url.PathUnescape(p); err == nil {
		p = u
	}
	p = path.Clean(p)
	if isAPIPath(p) {
		return true
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
	return strings.HasPrefix(first, "{") && first != "{$}"
}

// isAPIPath reports whether the cleaned path p is /api or under /api/.
func isAPIPath(p string) bool {
	return p == "/api" || strings.HasPrefix(p, "/api/")
}

// notFound answers a machine-facing path that has no handler.
func notFound(w http.ResponseWriter, _ *http.Request) {
	WriteJSONError(w, http.StatusNotFound, "not_found", "not found")
}

// isMachinePath reports whether the cleaned path p belongs to a machine-facing
// route, which answers errors in JSON rather than text.
func isMachinePath(p string) bool {
	for _, prefix := range machinePrefixes {
		if p == strings.TrimSuffix(prefix, "/") || (strings.HasSuffix(prefix, "/") && strings.HasPrefix(p, prefix)) {
			return true
		}
	}
	return false
}

// errorBody is the JSON error envelope: {"error":{"code":..,"message":..}}.
type errorBody struct {
	Error errorDetail `json:"error"`
}

// errorDetail is the inside of errorBody.
type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WriteJSONError writes status with the JSON error envelope
// {"error":{"code":..,"message":..}} and drops any Content-Length set before.
func WriteJSONError(w http.ResponseWriter, status int, code, message string) {
	body, err := json.Marshal(errorBody{Error: errorDetail{Code: code, Message: message}})
	if err != nil {
		// Marshalling two strings cannot fail; keep a valid body regardless.
		body = []byte(`{"error":{"code":"internal","message":"internal error"}}`)
	}
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// uiOnlyGet lets GET and HEAD through to h and answers any other method with
// 405 and an Allow header.
func uiOnlyGet(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// placeholderHTML is served when the binary carries no SPA build. It is a fixed
// string with no inline script or style, so it works under
// CSP default-src 'self'.
const placeholderHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Ops Copilot</title>
</head>
<body>
<h1>Ops Copilot</h1>
<p>The web interface is not built into this binary yet.</p>
</body>
</html>
`

// placeholderUI serves placeholderHTML for every UI path. The security
// headers come from securityHeaders.
func placeholderUI() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(placeholderHTML))
	})
}

// cleanPath returns the cleaned, rooted form of a request path.
func cleanPath(p string) string {
	return path.Clean("/" + p)
}
