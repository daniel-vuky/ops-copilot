// Package httpapi is the HTTP adapter of web sign-in (ADR 0002 §4–6, ADR
// 0007): the /oauth/google/* routes, the single guard in front of all of
// /api, GET /api/me and POST /api/auth/signout, and the browser helpers the
// OAuth consent pages reuse (ADR 0011 §6–7).
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// GoogleCallbackPath is where Google returns the browser (ADR 0007 §2). The
// redirect URI the provider is configured with is PUBLIC_URL + this path.
const GoogleCallbackPath = "/oauth/google/callback"

// Route patterns of this package. The /oauth/google/* patterns carry no
// method, so any method other than GET (HEAD included) reaches oauthRoute
// and gets a 405 rather than the router's /oauth/ 404.
const (
	startPattern    = "/oauth/google/start"
	callbackPattern = GoogleCallbackPath
	resultPattern   = "/oauth/google/result"
	mePattern       = "GET /api/me"
	signOutPattern  = "POST /api/auth/signout"

	// signInMessage is the message of the one log line per sign-in outcome.
	signInMessage = "sign-in"

	// maxLoggedError is the most bytes of an error text a sign-in line keeps.
	maxLoggedError = 256

	// apiPrefix is the path prefix every HandleAPI pattern must have.
	apiPrefix = "/api/"
)

// Options configure Handlers.
type Options struct {
	// TrustedIPHeader is TRUSTED_IP_HEADER: the header the proxy in front
	// sets to the client address. Empty means the peer address is used.
	TrustedIPHeader string
	// Logger receives the sign-in lines; nil means slog.Default().
	Logger *slog.Logger
	// Clock drives the callback limiter; nil means clock.System.
	Clock clock.Clock
	// PublicURL is PUBLIC_URL, the external origin. GET /api/me returns it
	// so the Knowledge page can show the claude mcp add command (ADR 0014
	// decision 11).
	PublicURL string
}

// Handlers serves web sign-in and the guarded /api routes over an
// auth.Service.
type Handlers struct {
	svc           *auth.Service
	logger        *slog.Logger
	trustedHeader string
	publicURL     string
	limiter       *httpserver.RateLimiter
	// mux is the inner /api mux, reached only through the guard.
	mux *http.ServeMux
}

// New returns the Handlers of svc with GET /api/me, POST /api/auth/signout
// and the /api JSON 404 and 405 fallback registered.
func New(svc *auth.Service, opts Options) *Handlers {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Clock == nil {
		opts.Clock = clock.System{}
	}
	h := &Handlers{
		svc:           svc,
		logger:        opts.Logger,
		trustedHeader: opts.TrustedIPHeader,
		publicURL:     opts.PublicURL,
		limiter:       httpserver.NewRateLimiter(callbackLimit, callbackWindow, maxTrackedAddrs, opts.Clock),
		mux:           http.NewServeMux(),
	}
	h.mux.HandleFunc(mePattern, h.me)
	h.mux.HandleFunc(signOutPattern, h.signOut)
	h.mux.HandleFunc(apiFallback, h.fallback)
	return h
}

// RegisterOAuth registers GET /oauth/google/start, /callback and /result on
// r (ADR 0007 §2). Call it before the server starts.
func (h *Handlers) RegisterOAuth(r *httpserver.Router) {
	r.Handle(startPattern, oauthRoute(h.start))
	r.Handle(callbackPattern, oauthRoute(h.callback))
	r.Handle(resultPattern, oauthRoute(h.result))
}

// HandleAPI registers handler for pattern (http.ServeMux syntax) on the
// inner mux behind the guard. Give the method in the pattern so a wrong
// method answers JSON 405. Call it before the server starts.
//
// The pattern's path, after the optional method and host, must lie under
// /api/ and must not be the /api/ subtree itself, which the JSON 404 and
// 405 fallback owns; HandleAPI panics otherwise, since such a route would
// never be reached or would replace the fallback. Like
// http.ServeMux.Handle, it also panics on a conflicting pattern.
func (h *Handlers) HandleAPI(pattern string, handler http.Handler) {
	if p := patternPath(pattern); !strings.HasPrefix(p, apiPrefix) || p == apiPrefix {
		panic(fmt.Sprintf("httpapi: pattern %q is not a route under %s", pattern, apiPrefix))
	}
	h.mux.Handle(pattern, handler)
}

// patternPath returns the path of the http.ServeMux pattern
// "[METHOD ][HOST]/PATH", or "" when it has none.
func patternPath(pattern string) string {
	rest := pattern
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		rest = strings.TrimLeft(rest[i:], " \t")
	}
	i := strings.IndexByte(rest, '/')
	if i < 0 {
		return ""
	}
	return rest[i:]
}

// API returns the handler of all of /api: the guard in front of the inner
// mux. NewRouter mounts it on /api/.
func (h *Handlers) API() http.Handler {
	return h.guard(h.mux)
}

// oauthRoute sets Cache-Control: no-store and lets only GET through to
// next. Any other method, HEAD included, gets a JSON 405 with Allow: GET and
// no cookie, so a HEAD (such as a link prefetcher's) never starts or
// finishes a sign-in.
func oauthRoute(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", cacheNoStore)
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			httpserver.WriteJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		next(w, r)
	})
}

// start answers GET /oauth/google/start?return_to=: it starts a sign-in
// for the browser's target, checked by auth.SPAReturnTarget (ADR 0007 §7).
func (h *Handlers) start(w http.ResponseWriter, r *http.Request) {
	h.StartSignIn(w, r, auth.SPAReturnTarget(r.URL.Query().Get("return_to")))
}

// StartSignIn starts a Google sign-in that returns to target, for the start
// route and for routes outside this package that build their own target,
// such as the OAuth consent detour (ADR 0011 §6). It seals a pending login
// in the login cookie and answers 302 to the provider. When the provider is
// unavailable it stores a failed outcome for target instead, or clears the
// login cookie when even that cannot be sealed, and answers 302 to target.
// It sets Cache-Control: no-store and logs a failure as the start route
// does.
func (h *Handlers) StartSignIn(w http.ResponseWriter, r *http.Request, target auth.ReturnTarget) {
	w.Header().Set("Cache-Control", cacheNoStore)
	login, redirectURL, err := h.svc.StartLogin(r.Context(), target)
	if err != nil {
		h.logStartFailure(r.Context(), err)
		if login != "" {
			setCookie(w, loginCookieName, login, loginMaxAge)
		} else {
			clearCookie(w, loginCookieName)
		}
		redirect(w, target.String())
		return
	}
	setCookie(w, loginCookieName, login, loginMaxAge)
	redirect(w, redirectURL)
}

// callback answers GET /oauth/google/callback. A callback over the client
// address's limit fails without reaching the service's exchange. Success
// sets the session cookie and clears the login cookie; any other outcome
// replaces the login cookie with the sealed outcome. Either way the browser
// goes to the return target. One log line records the outcome and reason,
// never the email, the raw error parameter, state, code or a cookie.
func (h *Handlers) callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	login := cookieValue(r, loginCookieName)

	var (
		fin auth.Finish
		err error
	)
	if !h.limiter.Allow(httpserver.ClientIP(r, h.trustedHeader)) {
		fin = h.svc.RejectLogin(login, auth.ReasonRateLimited)
		err = auth.ErrLoginFailed
	} else {
		q := r.URL.Query()
		fin, err = h.svc.FinishLogin(ctx, login, q.Get("state"), q.Get("code"), q.Get("error"),
			cookieValue(r, sessionCookieName))
	}

	returnTo := fin.ReturnTo
	if returnTo == "" {
		returnTo = auth.RootTarget().String()
	}
	if err == nil && fin.SessionID != "" {
		setCookie(w, sessionCookieName, fin.SessionID, sessionMaxAge)
		clearCookie(w, loginCookieName)
		h.requestLogger(ctx).LogAttrs(ctx, slog.LevelInfo, signInMessage, slog.String("outcome", "ok"))
		redirect(w, returnTo)
		return
	}

	if fin.OutcomeCookie != "" {
		setCookie(w, loginCookieName, fin.OutcomeCookie, loginMaxAge)
	} else {
		clearCookie(w, loginCookieName)
	}
	outcome := "failed"
	if errors.Is(err, auth.ErrNotAllowed) {
		outcome = "refused"
	}
	level := slog.LevelInfo
	attrs := []slog.Attr{slog.String("outcome", outcome), slog.String("reason", fin.Reason)}
	if fin.Reason == auth.ReasonStoreError && err != nil {
		// Only a store error carries its cause; it holds no identity.
		level = slog.LevelError
		attrs = append(attrs, slog.String("error", loggedError(err)))
	}
	h.requestLogger(ctx).LogAttrs(ctx, level, signInMessage, attrs...)
	redirect(w, returnTo)
}

// logStartFailure writes the sign-in line of a start that failed: outcome
// failed, reason provider_unavailable (info) or start_failed (error), and
// the error text cut to maxLoggedError bytes. The error names the
// provider's or the process's fault (such as failed discovery), never a
// person, state or code. Nothing is logged once the request is cancelled:
// the client left, and a discovery cut short says nothing about Google.
func (h *Handlers) logStartFailure(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	level, reason := slog.LevelError, auth.ReasonStartFailed
	if errors.Is(err, auth.ErrProviderUnavailable) {
		level, reason = slog.LevelInfo, auth.ReasonProviderUnavailable
	}
	h.requestLogger(ctx).LogAttrs(ctx, level, signInMessage,
		slog.String("outcome", "failed"),
		slog.String("reason", reason),
		slog.String("error", loggedError(err)))
}

// loggedError returns err's text as valid UTF-8 cut to maxLoggedError
// bytes on a rune boundary.
func loggedError(err error) string {
	s := strings.ToValidUTF8(err.Error(), "")
	if len(s) <= maxLoggedError {
		return s
	}
	n := maxLoggedError
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// resultBody is the JSON of GET /oauth/google/result.
type resultBody struct {
	State auth.SignInState `json:"state"`
	Email string           `json:"email,omitempty"`
}

// result answers GET /oauth/google/result with the outcome of the last
// sign-in in this browser (ADR 0007 §2). It is public: the sign-in screen
// reads it before anyone is signed in.
func (h *Handlers) result(w http.ResponseWriter, r *http.Request) {
	res := h.SignInResult(r)
	writeJSON(w, http.StatusOK, resultBody{State: res.State, Email: res.Email})
}

// SignInResult returns the outcome of the last sign-in in the browser of r,
// read from its login cookie: refused with the email, failed, or none. A
// refused or failed outcome carries its return target, so a page outside
// this package shows only an outcome whose target is its own (ADR 0011 §6).
// GET /oauth/google/result reads the same outcome but never sends the
// target.
func (h *Handlers) SignInResult(r *http.Request) auth.Result {
	return h.svc.SignInResult(cookieValue(r, loginCookieName))
}

// redirect answers 302 to location with no body.
func redirect(w http.ResponseWriter, location string) {
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusFound)
}

// requestLogger returns the handlers' logger with the request id of ctx.
func (h *Handlers) requestLogger(ctx context.Context) *slog.Logger {
	if id := logging.RequestID(ctx); id != "" {
		return h.logger.With(slog.String("request_id", id))
	}
	return h.logger
}
