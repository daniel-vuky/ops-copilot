package mcpsdk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/mcphttp"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// resourceMetadataPath is the protected resource metadata of /mcp (RFC
// 9728), named in WWW-Authenticate on every 401 (ADR 0014 decision 4).
const resourceMetadataPath = "/.well-known/oauth-protected-resource/mcp"

// retryAfter is the Retry-After of a 429, in seconds: the limiter's window
// (ADR 0014 decision 4).
const retryAfter = "60"

// The fixed answers of the middleware. None names the check that failed or
// echoes the request (ADR 0014 decisions 3 and 4).
const (
	msgOrigin       = "origin not allowed"
	msgUnauthorized = "a valid access token or API key is required"
	msgTooMany      = "too many requests, try again later"
	msgInternal     = "internal error"
)

// MiddlewareOptions configures Middleware.
type MiddlewareOptions struct {
	// PublicURL is PUBLIC_URL, the external origin: scheme and host with
	// no path, as config.Load normalises it. An Origin header must equal it.
	PublicURL string
	// Checker checks credentials and stamps their last use.
	Checker Checker
	// Limiter counts refused credentials per client address. /mcp has its
	// own instance (60 per minute, 10,000 addresses), never the
	// /oauth/token one (ADR 0014 decision 4).
	Limiter *httpserver.RateLimiter
	// TrustedIPHeader is TRUSTED_IP_HEADER, read by httpserver.ClientIP
	// (ADR 0002 §7); empty means the peer address.
	TrustedIPHeader string
	// Logger receives the checker's faults, never a credential.
	Logger *slog.Logger
	// BodyBase is the read deadline's base (ADR 0009 §2); 0 means
	// httpserver.DefaultBodyBase. Tests shorten it.
	BodyBase time.Duration
	// BodyMinRate is the read deadline's rate in bytes per second (ADR
	// 0009 §2); 0 means httpserver.DefaultBodyMinRate.
	BodyMinRate int64
}

// middleware is the handler Middleware returns, inside the body limits.
type middleware struct {
	next      http.Handler
	origin    string
	challenge string
	checker   Checker
	limiter   *httpserver.RateLimiter
	ipHeader  string
	log       *slog.Logger
}

// Middleware returns next behind the checks of a request on /mcp (ADR 0014
// decisions 2–5), in this order:
//
//  1. The read deadline of ADR 0009 §2 with n = mcphttp.MaxBody, from
//     httpserver.BodyLimits with no drain (0009 §3 does not apply).
//  2. Origin: absent passes; exactly one value equal to PublicURL passes;
//     anything else (empty, "null", unparsable, another origin, repeated)
//     answers 403 forbidden, before any credential is read.
//  3. The credential (ParseCredential, then Checker). A missing credential
//     or one of the wrong shape answers 401 without a database read and is
//     not counted. ErrRefused is counted against httpserver.ClientIP and
//     answers 401, or 429 too_many_requests with Retry-After: 60 and no
//     WWW-Authenticate past the limit. A valid credential is always served.
//     Any other checker error answers 500 internal, is not counted and is
//     logged without the credential: at error level for a fault, at debug
//     level when the request's context ended during the check. Every 401 carries the same
//     WWW-Authenticate and body, whatever failed.
//  4. next gets a clone of the request without Authorization, X-Api-Key and
//     Cookie, with the Caller in its context (CallerFrom).
//  5. The batch peek (mcphttp.PeekBody) reads up to the first non-blank
//     byte through the MaxBody bound: "[" answers 400 bad_request; more than
//     MaxBody blank bytes answer 413 too_large; a body that stops arriving
//     first answers 400 bad_request. next reads the peeked bytes, then the
//     rest of the body through the same bound; a read error other than
//     io.EOF and *http.MaxBytesError reaches it as "body stopped arriving".
//
// Every answer carries Cache-Control: no-store and no Access-Control-*
// header (ADR 0014 decision 2), next's included.
//
// After next returns, the answer is flushed, then the credential's last use
// is stamped (ADR 0014 decision 5: TouchConnection for a token, TouchKey
// for a key). The stamp runs after the flush; the SDK writes JSON without
// Content-Length, so the final chunk leaves only when the handler returns,
// after the stamp's Write (up to the 2 s busy timeout), at most once a
// minute per credential. This delay was accepted in ADR 0014 decision 5.
// The stamp gets context.WithoutCancel of the request's context, which may
// be done by then.
//
// Middleware calls httpserver.BodyLimits.Wrap once; share the handler it
// returns. It panics when PublicURL is not an http or https origin, Checker,
// Limiter or Logger is nil, or BodyBase or BodyMinRate is negative.
func Middleware(next http.Handler, o MiddlewareOptions) http.Handler {
	if !isOrigin(o.PublicURL) || o.Checker == nil || o.Limiter == nil || o.Logger == nil ||
		o.BodyBase < 0 || o.BodyMinRate < 0 {
		panic(fmt.Sprintf("mcpsdk: invalid MiddlewareOptions: origin %v, checker %v, limiter %v, logger %v, "+
			"body base %v, body rate %d", isOrigin(o.PublicURL), o.Checker != nil, o.Limiter != nil,
			o.Logger != nil, o.BodyBase, o.BodyMinRate))
	}
	base, rate := o.BodyBase, o.BodyMinRate
	if base == 0 {
		base = httpserver.DefaultBodyBase
	}
	if rate == 0 {
		rate = httpserver.DefaultBodyMinRate
	}
	m := &middleware{
		next:      next,
		origin:    o.PublicURL,
		challenge: `Bearer resource_metadata="` + o.PublicURL + resourceMetadataPath + `"`,
		checker:   o.Checker,
		limiter:   o.Limiter,
		ipHeader:  o.TrustedIPHeader,
		log:       o.Logger,
	}
	limits := httpserver.BodyLimits{DrainLimit: mcphttp.MaxBody, Base: base, MinRate: rate, MaxDrains: 0}
	return limits.Wrap(m)
}

// isOrigin reports whether s is an http or https origin in the form
// config.Load gives PUBLIC_URL: scheme "://" host, with no user info, path,
// query or fragment.
func isOrigin(s string) bool {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return false
	}
	return u.Scheme+"://"+u.Host == s
}

// ServeHTTP runs the checks after the read deadline, then next, then the
// flush and the stamp.
func (m *middleware) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	nw := mcphttp.NoStore(w)
	if !m.originAllowed(r) {
		httpserver.WriteJSONError(nw, http.StatusForbidden, "forbidden", msgOrigin)
		return
	}
	caller, ok := m.authenticate(nw, r)
	if !ok {
		return
	}

	ctx := withCaller(r.Context(), caller)
	inner := r.Clone(ctx)
	inner.Header.Del("Authorization")
	inner.Header.Del("X-Api-Key")
	inner.Header.Del("Cookie")
	body, ok := mcphttp.PeekBody(nw, r.Body)
	if !ok {
		return
	}
	inner.Body = body

	m.next.ServeHTTP(nw, inner)
	_ = http.NewResponseController(nw).Flush()
	// The request's context may be done by now (a body timeout of ADR 0009
	// §2, a client gone); the stamp must not depend on it.
	touchCtx := context.WithoutCancel(ctx)
	switch caller.Kind {
	case CredToken:
		m.checker.TouchConnection(touchCtx, caller.ID)
	case CredKey:
		m.checker.TouchKey(touchCtx, caller.ID)
	}
}

// originAllowed reports whether the request's Origin passes (ADR 0014
// decision 3): none, or exactly one value equal to PUBLIC_URL.
func (m *middleware) originAllowed(r *http.Request) bool {
	vals := r.Header.Values("Origin")
	return len(vals) == 0 || (len(vals) == 1 && vals[0] == m.origin)
}

// authenticate reads and checks the credential (ADR 0014 decision 4). It
// returns the Caller, or answers the refusal and returns false.
func (m *middleware) authenticate(w http.ResponseWriter, r *http.Request) (Caller, bool) {
	cred, present, err := ParseCredential(r.Header)
	if !present || err != nil {
		m.unauthorized(w)
		return Caller{}, false
	}
	check := m.checker.CheckKey
	if cred.Kind == CredToken {
		check = m.checker.CheckAccessToken
	}
	p, id, err := check(r.Context(), cred.Value)
	switch {
	case err == nil:
		return Caller{Principal: p, Kind: cred.Kind, ID: id}, true
	case errors.Is(err, ErrRefused):
		if !m.limiter.Allow(httpserver.ClientIP(r, m.ipHeader)) {
			w.Header().Set("Retry-After", retryAfter)
			httpserver.WriteJSONError(w, http.StatusTooManyRequests, "too_many_requests", msgTooMany)
			return Caller{}, false
		}
		m.unauthorized(w)
		return Caller{}, false
	default:
		// A fault, or the request's context ended (the client went away,
		// or the server is shutting down) while the store was read. Neither
		// is counted; only a fault is logged at error level. The answer
		// is the same 500, which a client that went away never reads.
		attrs := []any{slog.String("kind", cred.Kind.String()), slog.Any("err", err)}
		if id := logging.RequestID(r.Context()); id != "" {
			attrs = append(attrs, slog.String("request_id", id))
		}
		if r.Context().Err() != nil {
			m.log.DebugContext(r.Context(), "mcp: credential check ended with the request", attrs...)
		} else {
			m.log.ErrorContext(r.Context(), "mcp: credential check failed", attrs...)
		}
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return Caller{}, false
	}
}

// unauthorized answers the one 401 of /mcp: the same header and body
// whatever failed (ADR 0014 decision 4).
func (m *middleware) unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", m.challenge)
	httpserver.WriteJSONError(w, http.StatusUnauthorized, "unauthenticated", msgUnauthorized)
}
