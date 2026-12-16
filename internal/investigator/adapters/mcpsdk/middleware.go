package mcpsdk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/mcphttp"
)

// bearerScheme is the one Authorization scheme, matched without case.
const bearerScheme = "Bearer"

// The fixed answers of the HTTP layer. None echoes the request, and the 401
// does not say what is wrong with the credential.
const (
	msgNotFound     = "not found"
	msgForbidden    = "host or origin not allowed"
	msgUnauthorized = "a valid run token is required"
	msgInternal     = "internal error"
)

// callerKey is the context key of the caller.
type callerKey struct{}

// caller is what the HTTP layer hands to serveTools through the SDK, in one
// context value.
type caller struct {
	// run is the open run of the request's token.
	run *investigator.Run
	// request is the context of the HTTP request, which ends when the client
	// goes away.
	request context.Context
}

// protect returns next behind the checks of ADR 0021 decision 8, in this
// order:
//
//  1. The read deadline of ADR 0009 §2 with n = mcphttp.MaxBody and no drain.
//  2. The path is exactly /mcp as it was sent, else 404.
//  3. Host is exactly 127.0.0.1:<port>, and Origin is absent or exactly one
//     http://127.0.0.1:<port>, else 403. No browser is a client, so this
//     stops DNS rebinding and cross-site requests.
//  4. Exactly one Authorization: Bearer with the token of an open run, else
//     401 with the same header and body whatever is wrong. X-Api-Key and the
//     query string are never read.
//  5. The batch refusal and the body bound (mcphttp.PeekBody), then next. It
//     gets the request without Authorization, X-Api-Key and Cookie, and the
//     caller in its context.
//
// Every answer is Cache-Control: no-store. A refusal of steps 2 to 4 logs
// one warning with its status only. A panic is recovered (recoverPanic).
func protect(next http.Handler, o Options) http.Handler {
	limits := httpserver.BodyLimits{
		DrainLimit: mcphttp.MaxBody, Base: o.BodyBase, MinRate: o.BodyMinRate, MaxDrains: 0,
	}
	if limits.Base == 0 {
		limits.Base = httpserver.DefaultBodyBase
	}
	if limits.MinRate == 0 {
		limits.MinRate = httpserver.DefaultBodyMinRate
	}
	return recoverPanic(o.Logger, limits.Wrap(&checks{
		next: next, runs: o.Runs, host: o.Addr.String(), origin: origin(o.Addr), log: o.Logger,
	}))
}

// checks is steps 2 to 5 of protect.
type checks struct {
	next http.Handler
	runs *investigator.Runs
	// host and origin are the only ones a request may name.
	host, origin string
	log          *slog.Logger
}

// ServeHTTP runs the checks, then next.
func (c *checks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The escaped form, so no other spelling of the path is served.
	if r.URL.EscapedPath() != endpointPath {
		c.refuse(w, r, http.StatusNotFound, "not_found", msgNotFound)
		return
	}
	if r.Host != c.host || !c.originAllowed(r.Header) {
		c.refuse(w, r, http.StatusForbidden, "forbidden", msgForbidden)
		return
	}
	run, ok := c.authenticate(r.Header)
	if !ok {
		w.Header().Set("WWW-Authenticate", bearerScheme)
		c.refuse(w, r, http.StatusUnauthorized, "unauthenticated", msgUnauthorized)
		return
	}
	body, ok := mcphttp.PeekBody(w, r.Body)
	if !ok {
		return
	}

	inner := r.Clone(context.WithValue(r.Context(), callerKey{}, &caller{run: run, request: r.Context()}))
	inner.Header.Del("Authorization")
	inner.Header.Del("X-Api-Key")
	inner.Header.Del("Cookie")
	inner.Body = body
	c.next.ServeHTTP(w, inner)
}

// originAllowed reports whether h has no Origin, or the endpoint's own once.
func (c *checks) originAllowed(h http.Header) bool {
	vals := h.Values("Origin")
	return len(vals) == 0 || (len(vals) == 1 && vals[0] == c.origin)
}

// authenticate returns the open run whose token h carries in its one
// Authorization header.
func (c *checks) authenticate(h http.Header) (*investigator.Run, bool) {
	vals := h.Values("Authorization")
	if len(vals) != 1 {
		return nil, false
	}
	scheme, token, ok := strings.Cut(vals[0], " ")
	if !ok || !strings.EqualFold(scheme, bearerScheme) {
		return nil, false
	}
	return c.runs.Lookup(token)
}

// refuse logs the status, and nothing of the request, then answers it.
func (c *checks) refuse(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	c.log.LogAttrs(r.Context(), slog.LevelWarn, "investigator: request refused", slog.Int("status", status))
	httpserver.WriteJSONError(w, status, code, message)
}

// recoverPanic returns next with every answer no-store and every panic
// recovered (ADR 0021 decision 8). A panic is logged with its type and a
// stack without argument words, since its value may hold an argument. It
// answers a fixed 500. When the answer has started it panics with
// http.ErrAbortHandler instead, so net/http cuts the connection and the
// client does not take half an answer for a whole one. http.ErrAbortHandler
// from next passes through unlogged, as net/http expects.
func recoverPanic(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := &startWriter{ResponseWriter: w}
		w = mcphttp.NoStore(started)
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
			log.LogAttrs(r.Context(), slog.LevelError, "investigator: endpoint panicked",
				slog.String("panic", fmt.Sprintf("%T", v)), slog.String("stack", mcphttp.PanicStack()))
			if started.started {
				panic(http.ErrAbortHandler)
			}
			httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		}()
		next.ServeHTTP(w, r)
	})
}

// startWriter records whether the answer has started. It keeps Unwrap, so
// http.ResponseController reaches the connection.
type startWriter struct {
	http.ResponseWriter
	started bool
}

// WriteHeader records a final status; an informational one (1xx) leaves the
// answer still to come. The status is passed on first, so one that net/http
// refuses with a panic does not count.
func (w *startWriter) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	if code >= http.StatusOK {
		w.started = true
	}
}

// Write records that the answer has started.
func (w *startWriter) Write(b []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(b)
}

// FlushError records that the answer has started, then flushes, for
// http.ResponseController.
func (w *startWriter) FlushError() error {
	w.started = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap returns the wrapped writer, for http.ResponseController.
func (w *startWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
