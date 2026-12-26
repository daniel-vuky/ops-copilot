package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// Options configure the routes Register mounts.
type Options struct {
	// PublicURL is PUBLIC_URL, the issuer (ADR 0011 §18).
	PublicURL string
	// TrustedIPHeader is TRUSTED_IP_HEADER: the header the proxy in front
	// sets to the client address. Empty means the peer address is used
	// (ADR 0002 §7).
	TrustedIPHeader string
	// Clock drives the per-IP limiters (ADR 0011 §16); nil means
	// clock.System.
	Clock clock.Clock
	// Logger receives the lines of a request served without the router's
	// request logger; nil means slog.Default(). Under the router, lines go
	// to the request's logger, which carries the request id.
	Logger *slog.Logger
	// BodyBase and BodyMinRate are the base and minimum rate of the read
	// deadline of every POST /oauth/* body (ADR 0011 §2, ADR 0009 §2);
	// 0 means httpserver.DefaultBodyBase and httpserver.DefaultBodyMinRate.
	// Register always builds the policy with httpserver.OAuthBodyLimits:
	// a 16 KiB limit and no drain.
	BodyBase    time.Duration
	BodyMinRate int64
	// DisplayTZ is DISPLAY_TZ, returned beside the items of GET
	// /api/connections so Settings shows their times in that zone (ADR
	// 0001 §2, ADR 0014 decision 9).
	DisplayTZ string
}

// Register mounts the OAuth server's routes on r (ADR 0011 §2): the three
// metadata documents under /.well-known/, POST /oauth/register, POST
// /oauth/token and POST /oauth/revoke, and the browser routes GET
// /oauth/authorize, GET /oauth/consent/signin, GET and POST /oauth/consent,
// POST /oauth/signout and GET /oauth/assets/consent.css. It also mounts the
// connections API of ADR 0014 decision 9 behind the /api guard of signIn
// (registerConnectionRoutes). svc is the server's domain; sessions and
// signIn are web sign-in (ADR 0007), whose session the consent pages read
// and whose sign-in the detour starts (ADR 0011 §6). A nil svc mounts
// nothing. Call it before the server starts.
//
// Register panics when sessions or signIn is nil, or when opts.PublicURL
// is not the issuer of svc (opts.PublicURL + "/mcp" must be
// svc.Resource()), so the metadata never names another origin than the
// iss the domain sends (ADR 0011 §18).
//
// Every /oauth/* and /.well-known/* route sets Cache-Control: no-store and
// answers a method it does not serve, HEAD included, with a JSON 405 and
// an Allow header. Their POST routes run behind
// httpserver.OAuthBodyLimits(opts.BodyBase, opts.BodyMinRate). The /api
// routes follow the guard and the /api body policy (ADR 0007 §6, ADR 0009).
func Register(r *httpserver.Router, svc *oauth.Service, sessions *auth.Service, signIn *authhttp.Handlers, opts Options) {
	if svc == nil {
		return
	}
	if sessions == nil || signIn == nil {
		panic("oauth httpapi: Register needs the web sign-in service and handlers")
	}
	if opts.PublicURL == "" || opts.PublicURL+"/mcp" != svc.Resource() {
		panic("oauth httpapi: Options.PublicURL must be the issuer the Service was built with")
	}
	if opts.Clock == nil {
		opts.Clock = clock.System{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.BodyBase == 0 {
		opts.BodyBase = httpserver.DefaultBodyBase
	}
	if opts.BodyMinRate == 0 {
		opts.BodyMinRate = httpserver.DefaultBodyMinRate
	}
	limits := httpserver.OAuthBodyLimits(opts.BodyBase, opts.BodyMinRate)
	registerBrowserRoutes(r, newBrowser(svc, sessions, signIn, opts), limits)
	registerJSONRoutes(r, newJSONAPI(svc, opts), limits)
	registerConnectionRoutes(signIn, svc, opts.DisplayTZ)
}

// registerBrowserRoutes mounts the routes a browser visits: the
// authorization endpoint, the sign-in detour, the consent and sign-out
// forms and the consent stylesheet (ADR 0011 §2, §6–8). Each POST route is
// wrapped in its own limits.Wrap.
func registerBrowserRoutes(r *httpserver.Router, b *browser, limits httpserver.BodyLimits) {
	r.Handle(authorizePath, route{http.MethodGet: http.HandlerFunc(b.authorize)})
	r.Handle(signInPath, route{http.MethodGet: http.HandlerFunc(b.signInDetour)})
	r.Handle(consentFormPath, route{
		http.MethodGet:  http.HandlerFunc(b.consentPage),
		http.MethodPost: limits.Wrap(http.HandlerFunc(b.decide)),
	})
	r.Handle(signOutFormPath, route{http.MethodPost: limits.Wrap(http.HandlerFunc(b.signOut))})
	r.Handle(consentCSSPath, route{http.MethodGet: http.HandlerFunc(serveConsentCSS)})
}

// route serves each method it holds with that method's handler, after
// setting Cache-Control: no-store (ADR 0011 §2). Any other method, HEAD
// included, gets a JSON 405 with an Allow header naming the methods it
// holds, so a HEAD (such as a link prefetcher's) never stores a request or
// starts a sign-in.
type route map[string]http.Handler

func (rt route) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", cacheNoStore)
	if h, ok := rt[r.Method]; ok {
		h.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Allow", strings.Join(slices.Sorted(maps.Keys(rt)), ", "))
	httpserver.WriteJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

// statusOf returns the HTTP status of the domain error code (RFC 6749 §5.2,
// RFC 7591 §3.2.2): 401 for invalid_client, 500 for server_error, else 400.
func statusOf(code string) int {
	switch code {
	case oauth.CodeInvalidClient:
		return http.StatusUnauthorized
	case oauth.CodeServerError:
		return http.StatusInternalServerError
	default:
		return http.StatusBadRequest
	}
}

// retryAfter sets the Retry-After of a 429 to window, the length of the
// limit's window in seconds: the longest wait that can be needed, not the
// time left (ADR 0037 decision 6).
func retryAfter(w http.ResponseWriter, window time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(window/time.Second)))
}

// signInFlow is what the browser routes use of web sign-in (ADR 0011
// §6–8): starting it, reading how it ended and signing out.
type signInFlow interface {
	StartSignIn(w http.ResponseWriter, r *http.Request, target auth.ReturnTarget)
	SignInResult(r *http.Request) auth.Result
	SignOutBrowser(w http.ResponseWriter, r *http.Request) error
}

// browser serves the browser routes over the OAuth domain and web sign-in.
type browser struct {
	svc           *oauth.Service
	sessions      *auth.Service
	signIn        signInFlow
	trustedHeader string
	// authorizeLimiter is the 30-per-minute limit of GET /oauth/authorize
	// (ADR 0011 §16).
	authorizeLimiter *httpserver.RateLimiter
	logger           *slog.Logger
}

// newBrowser returns the browser routes' handlers. opts.Clock and
// opts.Logger are set.
func newBrowser(svc *oauth.Service, sessions *auth.Service, signIn signInFlow, opts Options) *browser {
	return &browser{
		svc:              svc,
		sessions:         sessions,
		signIn:           signIn,
		trustedHeader:    opts.TrustedIPHeader,
		authorizeLimiter: httpserver.NewRateLimiter(authorizeLimit, authorizeWindow, maxTrackedAddrs, opts.Clock),
		logger:           opts.Logger,
	}
}

// log returns the logger of r: the router's request logger, which carries
// the request id, or the base logger outside the router.
func (b *browser) log(r *http.Request) *slog.Logger {
	return requestLogger(r, b.logger)
}

// requestLogger returns the logger of r: the router's request logger,
// which carries the request id, or base outside the router.
func requestLogger(r *http.Request, base *slog.Logger) *slog.Logger {
	if logging.RequestID(r.Context()) != "" {
		return logging.FromContext(r.Context())
	}
	return base
}

// logFault logs a store fault met while serving r, under the fixed message
// msg. The error is the session store's and holds no session, code, token
// or state (ADR 0011 §17). Once r's context has ended the line is debug:
// a client that went away is not a store problem.
func (b *browser) logFault(r *http.Request, msg string, err error) {
	ctx := r.Context()
	b.log(r).LogAttrs(context.WithoutCancel(ctx), faultLevel(ctx), msg, slog.String("error", err.Error()))
}

// faultLevel is the level of a store fault met while serving a request
// with ctx: error, or debug once ctx has ended.
func faultLevel(ctx context.Context) slog.Level {
	if ctx.Err() != nil {
		return slog.LevelDebug
	}
	return slog.LevelError
}

// Limits of the JSON endpoints (ADR 0011 §16): how many requests one
// client address may make in each window.
const (
	registerLimit  = 10
	registerWindow = time.Hour
	tokenLimit     = 60
	tokenWindow    = time.Minute
)

// registerJSONRoutes mounts the routes an OAuth client calls: the metadata
// documents (ADR 0011 §18), registration (§9), the token endpoint (§11–13,
// §15) and revocation (§14). Each POST route is wrapped in its own
// limits.Wrap.
func registerJSONRoutes(r *httpserver.Router, a *jsonAPI, limits httpserver.BodyLimits) {
	r.Handle(authServerMetadataPath, route{http.MethodGet: http.HandlerFunc(a.serveServerMetadata)})
	r.Handle(resourceMetadataPath, route{http.MethodGet: http.HandlerFunc(a.serveResourceMetadata)})
	r.Handle(resourceMetadataMCPPath, route{http.MethodGet: http.HandlerFunc(a.serveResourceMetadata)})
	r.Handle(registerPath, route{http.MethodPost: limits.Wrap(http.HandlerFunc(a.register))})
	r.Handle(tokenPath, route{http.MethodPost: limits.Wrap(http.HandlerFunc(a.token))})
	r.Handle(revokePath, route{http.MethodPost: limits.Wrap(http.HandlerFunc(a.revoke))})
}

// jsonAPI serves the JSON routes over the OAuth domain.
type jsonAPI struct {
	svc           *oauth.Service
	trustedHeader string
	// registerLimiter, tokenLimiter and revokeLimiter are the per-IP limits
	// of ADR 0011 §16: 10 registrations an hour, and 60 requests a minute
	// on each of the token and revocation endpoints.
	registerLimiter *httpserver.RateLimiter
	tokenLimiter    *httpserver.RateLimiter
	revokeLimiter   *httpserver.RateLimiter
	// serverDoc and resourceDoc are the metadata documents, marshalled
	// once (ADR 0011 §18).
	serverDoc   []byte
	resourceDoc []byte
	logger      *slog.Logger
}

// newJSONAPI returns the JSON routes' handlers. opts.Clock and opts.Logger
// are set, and opts.PublicURL is the issuer of svc.
func newJSONAPI(svc *oauth.Service, opts Options) *jsonAPI {
	return &jsonAPI{
		svc:             svc,
		trustedHeader:   opts.TrustedIPHeader,
		registerLimiter: httpserver.NewRateLimiter(registerLimit, registerWindow, maxTrackedAddrs, opts.Clock),
		tokenLimiter:    httpserver.NewRateLimiter(tokenLimit, tokenWindow, maxTrackedAddrs, opts.Clock),
		revokeLimiter:   httpserver.NewRateLimiter(tokenLimit, tokenWindow, maxTrackedAddrs, opts.Clock),
		serverDoc:       mustMarshal(buildServerMetadata(opts.PublicURL)),
		resourceDoc:     mustMarshal(buildResourceMetadata(opts.PublicURL, svc.Resource())),
		logger:          opts.Logger,
	}
}

// allowed counts r against limiter and reports whether r's client address
// is within its limit (ADR 0011 §16).
func (a *jsonAPI) allowed(limiter *httpserver.RateLimiter, r *http.Request) bool {
	return limiter.Allow(httpserver.ClientIP(r, a.trustedHeader))
}

// writeJSON answers status with v as JSON and Content-Type
// application/json; with noCache it also sends Pragma: no-cache, as the
// token and revocation endpoints must (RFC 6749 §5.1, ADR 0011 §15).
// Cache-Control: no-store comes from route. v must marshal; should it
// not, the answer is a 500 server_error and one fixed log line that
// holds no part of v (ADR 0011 §17).
func (a *jsonAPI) writeJSON(w http.ResponseWriter, r *http.Request, status int, v any, noCache bool) {
	body, err := json.Marshal(v)
	if err != nil {
		requestLogger(r, a.logger).ErrorContext(r.Context(), "oauth: encode JSON answer failed")
		status, body = http.StatusInternalServerError, []byte(serverErrorBody)
	}
	h := w.Header()
	h.Set("Content-Type", contentTypeJSON)
	if noCache {
		h.Set("Pragma", "no-cache")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// contentTypeJSON is the Content-Type of every JSON answer of the OAuth
// routes, and serverErrorBody the body of a 500 whose answer could not be
// encoded.
const (
	contentTypeJSON = "application/json; charset=utf-8"
	serverErrorBody = `{"error":"server_error","error_description":"the request could not be completed"}`
)

// oauthError is the JSON error body of the OAuth endpoints (RFC 6749 §5.2,
// RFC 7591 §3.2.2) for the refusals the adapter makes itself. Description
// is a fixed string that never echoes the request (ADR 0011 §17).
type oauthError struct {
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

// errTooManyRequests is the error code of a refused request (ADR 0011
// §16). RFC 6749 and RFC 7591 define none for it; the status says 429.
const errTooManyRequests = "too_many_requests"

// The fixed descriptions of the refusals the adapter makes itself.
const (
	descTooMany         = "too many requests, try again later"
	descBodyTooLarge    = "the request body is over 16 KiB"
	descBodyUnreadable  = "the request body could not be read"
	descRegistrationDoc = "the request body must be a JSON object of client metadata"
)

// mustMarshal returns v as JSON; it panics when v does not marshal, which
// for the metadata documents is a programming error found at start.
func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic("oauth httpapi: marshal metadata: " + err.Error())
	}
	return b
}
