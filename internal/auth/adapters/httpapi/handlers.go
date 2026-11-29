// Package httpapi is the HTTP adapter of web sign-in (ADR 0002 §4–6, ADR
// 0007): the /oauth/google/* routes, the single guard in front of all of
// /api, GET /api/me and POST /api/auth/signout.
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// Route patterns of this package. The /oauth/google/* patterns carry no
// method, so a wrong method reaches oauthRoute and gets a 405 rather than
// the router's /oauth/ 404.
const (
	startPattern    = "/oauth/google/start"
	callbackPattern = "/oauth/google/callback"
	resultPattern   = "/oauth/google/result"
	mePattern       = "GET /api/me"
	signOutPattern  = "POST /api/auth/signout"

	// signInMessage is the message of the one log line per callback.
	signInMessage = "sign-in"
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
}

// Handlers serves web sign-in and the guarded /api routes over an
// auth.Service.
type Handlers struct {
	svc           *auth.Service
	logger        *slog.Logger
	trustedHeader string
	limiter       *limiter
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
		limiter:       newLimiter(callbackLimit, callbackWindow, maxTrackedAddrs, opts.Clock),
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

// HandleAPI registers handler for pattern (http.ServeMux syntax, a path
// under /api/) on the inner mux behind the guard. Give the method in the
// pattern so a wrong method answers JSON 405. Call it before the server
// starts.
func (h *Handlers) HandleAPI(pattern string, handler http.Handler) {
	h.mux.Handle(pattern, handler)
}

// API returns the handler of all of /api: the guard in front of the inner
// mux. NewRouter mounts it on /api/.
func (h *Handlers) API() http.Handler {
	return h.guard(h.mux)
}

// oauthRoute sets Cache-Control: no-store and lets only GET and HEAD
// through to next; any other method gets a JSON 405.
func oauthRoute(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", cacheNoStore)
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpserver.WriteJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		next(w, r)
	})
}

// start answers GET /oauth/google/start?return_to=: it seals a pending
// login in the login cookie and sends the browser to the provider. When the
// provider is unavailable it stores a failed outcome instead and sends the
// browser back to the target.
func (h *Handlers) start(w http.ResponseWriter, r *http.Request) {
	target := auth.SPAReturnTarget(r.URL.Query().Get("return_to"))
	login, redirectURL, err := h.svc.StartLogin(r.Context(), target)
	if err != nil {
		// The error names the provider's fault (such as failed discovery),
		// never a person, state or code.
		h.requestLogger(r.Context()).LogAttrs(r.Context(), slog.LevelWarn, "sign-in start failed",
			slog.Bool("provider_unavailable", errors.Is(err, auth.ErrProviderUnavailable)),
			slog.String("error", err.Error()))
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
	if !h.limiter.allow(httpserver.ClientIP(r, h.trustedHeader)) {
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
	attrs := []slog.Attr{slog.String("outcome", outcome), slog.String("reason", fin.Reason)}
	if fin.Reason == auth.ReasonStoreError && err != nil {
		// Only a store error carries its cause; it holds no identity.
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	h.requestLogger(ctx).LogAttrs(ctx, slog.LevelInfo, signInMessage, attrs...)
	redirect(w, returnTo)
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
	res := h.svc.SignInResult(cookieValue(r, loginCookieName))
	writeJSON(w, http.StatusOK, resultBody{State: res.State, Email: res.Email})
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
