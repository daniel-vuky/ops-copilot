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
	"strconv"
	"strings"
	"time"
)

// Route patterns owned by the router.
const (
	healthzPattern = "GET /healthz"
	apiPattern     = "/api/"
	mcpPattern     = "/mcp"
	uiPattern      = "/"
)

// The two webhook routes (ADR 0012 §7), registered by the monitoring adapter.
// The access log keeps the source of a request only when it matched one of
// them (ADR 0012 §9).
const (
	// HookPatternNewRelic is the route of the New Relic webhook.
	HookPatternNewRelic = "POST /hooks/newrelic/{token}"
	// HookPatternAzure is the route of the Azure webhook.
	HookPatternAzure = "POST /hooks/azure/{token}"
)

// hookSources are the sources of the two hook routes, in the order of the
// HookPattern constants: the only names the hooks gate lets through.
var hookSources = [...]string{"newrelic", "azure"}

// isHookRoute reports whether pattern is one of the two hook routes.
func isHookRoute(pattern string) bool {
	return pattern == HookPatternNewRelic || pattern == HookPatternAzure
}

// machinePrefixes are the fallback patterns of the machine-facing routes. Any
// path they match and no more specific handler serves gets a JSON 404.
// "/mcp" is exact, so "/mcp/x" belongs to the UI.
var machinePrefixes = []string{apiPattern, mcpPattern, "/oauth/", "/.well-known/", hooksPrefix}

// hooksPrefix is the fallback pattern of the webhook routes. Every path under
// it that no hook route serves gets WriteHookNotFound (ADR 0012 §7, §9).
const hooksPrefix = "/hooks/"

// Router is the http.Handler of the public port. It wraps an http.ServeMux in
// the middleware chain: request id, security headers, access log, recover,
// the hooks gate, then the mux.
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
// mcp serves the exact path /mcp for every method, in place of its JSON 404
// (ADR 0014 decision 2); nil keeps the 404. It never serves a path under
// /mcp/. The caller wraps mcp in the /mcp middleware.
// The UI handler only answers GET and HEAD.
func NewRouter(logger *slog.Logger, ready *Readiness, ui, api, mcp http.Handler) *Router {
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
		switch {
		case p == apiPattern && api != nil:
			mux.Handle(p, api)
		case p == mcpPattern && mcp != nil:
			mux.Handle(p, mcp)
		case p == hooksPrefix:
			mux.Handle(p, http.HandlerFunc(hookNotFound))
		default:
			mux.Handle(p, http.HandlerFunc(notFound))
		}
	}
	// "/" stays method-less: "GET /" would conflict with "/api/" and the other
	// method-less fallbacks, so the method check lives in uiOnlyGet.
	mux.Handle(uiPattern, uiOnlyGet(ui))

	return &Router{
		mux:     mux,
		handler: requestID(logger, securityHeaders(noStorePaths(accessLog(recoverPanic(hooksGate(mux)))))),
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
// match "api". It also panics for a pattern whose path, cleaned the same
// way, is /mcp, whatever its method or host: only the mcp handler passed to
// NewRouter serves /mcp, behind its credential middleware (ADR 0014
// decision 2). Like http.ServeMux.Handle, it also panics when pattern
// conflicts with one already registered; call it before the server starts.
func (r *Router) Handle(pattern string, h http.Handler) {
	if mayMatchAPI(pattern) {
		panic(fmt.Sprintf("httpserver: pattern %q could serve /api outside its guard (ADR 0007 §6); mount /api routes through the api handler", pattern))
	}
	if p, ok := cleanPatternPath(pattern); ok && p == mcpPattern {
		panic(fmt.Sprintf("httpserver: pattern %q would serve /mcp outside its handler (ADR 0014 decision 2); pass the /mcp handler to NewRouter", pattern))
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
	p, ok := cleanPatternPath(pattern)
	if !ok {
		return false
	}
	if isAPIPath(p) {
		return true
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
	return strings.HasPrefix(first, "{") && first != "{$}"
}

// cleanPatternPath returns the path of the http.ServeMux pattern
// "[METHOD ][HOST]/PATH", unescaped and cleaned, and false when the pattern
// has no path.
func cleanPatternPath(pattern string) (string, bool) {
	rest := pattern
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		rest = strings.TrimLeft(rest[i:], " \t")
	}
	i := strings.IndexByte(rest, '/')
	if i < 0 {
		return "", false
	}
	p := rest[i:]
	if u, err := url.PathUnescape(p); err == nil {
		p = u
	}
	return path.Clean(p), true
}

// isAPIPath reports whether the cleaned path p is /api or under /api/.
func isAPIPath(p string) bool {
	return p == "/api" || strings.HasPrefix(p, "/api/")
}

// isNoStorePath reports whether the mux takes the escaped path of a request
// with method to be /api, /oauth or /.well-known, or under one of them. Like
// the mux it cleans the path while it is still escaped, unless the method is
// CONNECT, then unescapes the segment. So /oauth/..%2fx is under /oauth and
// /oauth/../x is not.
func isNoStorePath(method, escaped string) bool {
	if method != http.MethodConnect {
		escaped = cleanPath(escaped)
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(escaped, "/"), "/")
	if u, err := url.PathUnescape(first); err == nil {
		first = u
	}
	return first == "api" || first == "oauth" || first == ".well-known"
}

// notFound answers a machine-facing path that has no handler.
func notFound(w http.ResponseWriter, _ *http.Request) {
	WriteJSONError(w, http.StatusNotFound, "not_found", "not found")
}

// hooksGate answers WriteHookNotFound, before the mux and without reading the
// body, for every request that reaches /hooks in the decoded path, in its
// cleaned form or in the mux's own view (the mux cleans the escaped path, so
// "/a%2Fb/../hooks" is /hooks to it), unless it is a POST that the mux routes
// to one of the two hook routes and whose decoded and escaped paths are both
// exactly "/hooks/<source>/<segment>" (ADR 0012 §7). So the mux's redirects
// (bare /hooks, "//", "." and ".." segments, a trailing slash) never answer a
// hook path: every refusal is the same 404.
func hooksGate(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The mux unescapes each segment once, as r.URL.Path is, so a request
		// it routes to /hooks always has "hooks" in r.URL.Path.
		if !mayHoldHooks(r.URL.Path) {
			mux.ServeHTTP(w, r)
			return
		}
		_, pattern := mux.Handler(r)
		hooks := isHooksPath(r.URL.Path) || isHooksPath(cleanPath(r.URL.Path)) || isHooksPath(patternPath(pattern))
		if hooks && (r.Method != http.MethodPost || !isHookRoute(pattern) ||
			!isCleanHookPath(r.URL.Path) || !isCleanHookPath(r.URL.EscapedPath())) {
			WriteHookNotFound(w)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// mayHoldHooks reports whether p contains "hooks" in any ASCII case.
func mayHoldHooks(p string) bool {
	const word = "hooks"
	for i := 0; i+len(word) <= len(p); i++ {
		if strings.EqualFold(p[i:i+len(word)], word) {
			return true
		}
	}
	return false
}

// patternPath returns the path of the http.ServeMux pattern
// "[METHOD ][HOST]/PATH", or "" when it has none. For a redirect the mux
// reports the redirect target's path instead, which this returns unchanged.
func patternPath(pattern string) string {
	if _, rest, ok := strings.Cut(pattern, " "); ok {
		pattern = rest
	}
	if i := strings.IndexByte(pattern, '/'); i >= 0 {
		return pattern[i:]
	}
	return ""
}

// isHooksPath reports whether p is /hooks or under /hooks/.
func isHooksPath(p string) bool {
	return p == "/hooks" || strings.HasPrefix(p, hooksPrefix)
}

// isCleanHookPath reports whether p is "/hooks/newrelic/<segment>" or
// "/hooks/azure/<segment>" with one non-empty segment that is not "." or
// "..". It is checked on both the decoded and the escaped path, so an escaped
// slash or dot segment never reaches the mux.
func isCleanHookPath(p string) bool {
	for _, source := range hookSources {
		seg, ok := strings.CutPrefix(p, hooksPrefix+source+"/")
		if ok {
			return seg != "" && seg != "." && seg != ".." && !strings.Contains(seg, "/")
		}
	}
	return false
}

// hookNotFound answers every /hooks/ path that no hook route serves, whatever
// the method, without reading the body (ADR 0012 §7).
func hookNotFound(w http.ResponseWriter, _ *http.Request) {
	WriteHookNotFound(w)
}

// WriteHookNotFound writes the single 404 of the webhook routes (ADR 0012 §7):
// the JSON not_found envelope with Connection: close and Cache-Control:
// no-store. A hook handler answers every refused request (a source without a
// token, an unknown, replaced or malformed token) with it, and the router's
// /hooks/ fallback answers other methods and paths with it, so the responses
// cannot be told apart. It never reads the request body.
//
// Connection: close alone does not stop net/http from reading the unread
// body after the handler returns (up to 256 KiB of a declared length), and
// with no read timeout a client that declares a body and never sends it
// would hold the connection. So, once the answer is written, the read
// deadline is set to now: that post-handler read fails at once and the
// connection closes. A writer that cannot set it (ErrNotSupported, such as
// httptest.ResponseRecorder) is left as it is.
func WriteHookNotFound(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Connection", "close")
	h.Set("Cache-Control", cacheNoStore)
	WriteJSONError(w, http.StatusNotFound, "not_found", "not found")
	_ = http.NewResponseController(w).SetReadDeadline(time.Now())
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

// WriteBusy writes 503 with the JSON error envelope, code "busy" and message,
// and Retry-After set to retryAfter in whole seconds, rounded up and at
// least 1.
func WriteBusy(w http.ResponseWriter, retryAfter time.Duration, message string) {
	secs := int64((retryAfter + time.Second - 1) / time.Second)
	w.Header().Set("Retry-After", strconv.FormatInt(max(secs, 1), 10))
	WriteJSONError(w, http.StatusServiceUnavailable, "busy", message)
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
