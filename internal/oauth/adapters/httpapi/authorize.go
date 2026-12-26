package httpapi

import (
	"net/http"
	"net/url"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// Paths and limits of the authorization endpoint (ADR 0011 §2, §6, §16).
const (
	// authorizePath is the authorization endpoint (ADR 0002 §10).
	authorizePath = "/oauth/authorize"
	// signInPath is the sign-in detour of a pending request (ADR 0011 §6).
	signInPath = "/oauth/consent/signin"

	// authorizeLimit is how many authorization requests one client address
	// may make in authorizeWindow (ADR 0011 §16).
	authorizeLimit  = 30
	authorizeWindow = time.Minute
	// maxTrackedAddrs is how many addresses a limiter remembers (ADR 0007
	// §2, ADR 0011 §16).
	maxTrackedAddrs = 10_000
)

// authorize answers GET /oauth/authorize (ADR 0002 §10, ADR 0011 §5–6). Over
// 30 requests a minute from the client's address it shows the "Too many
// requests" page with 429 and Retry-After (ADR 0011 §16, ADR 0037 decision
// 6). Otherwise the domain checks the request:
//
//   - a request that cannot be trusted with a redirect shows its page with
//     400 (ADR 0011 §5.1–3), and so does any later error of a client that
//     has never completed an authorization (ADR 0034 §1). A store fault
//     while the domain reads the client shows the same 400 "This request
//     can't be completed" page: the domain logs it but reports only the
//     page, so the adapter cannot tell it apart;
//   - an error a client that has completed an authorization is told about
//     answers 302 to the client (ADR 0011 §5.4);
//   - a stored request answers 302 to its consent page with a valid web
//     session, or to its sign-in detour without one (ADR 0011 §6).
//
// A store fault while the session is checked is logged and the browser
// goes to the consent page, which checks the session again.
func (b *browser) authorize(w http.ResponseWriter, r *http.Request) {
	if !b.authorizeLimiter.Allow(httpserver.ClientIP(r, b.trustedHeader)) {
		retryAfter(w, authorizeWindow)
		render(w, b.log(r), http.StatusTooManyRequests, problemView{Kind: problemTooMany})
		return
	}
	switch out := b.svc.Authorize(r.Context(), r.URL.RawQuery).(type) {
	case oauth.RedirectTo:
		redirect(w, http.StatusFound, out.URL)
	case oauth.Pending:
		_, signedIn, err := authhttp.SessionPrincipal(r, b.sessions)
		if err != nil {
			b.logFault(r, "oauth: authorize: session check failed", err)
			signedIn = true
		}
		if signedIn {
			redirect(w, http.StatusFound, consentURL(out.RequestID))
			return
		}
		redirect(w, http.StatusFound, signInURL(out.RequestID))
	case oauth.ShowPage:
		render(w, b.log(r), http.StatusBadRequest, pageOf(out.Page))
	default:
		render(w, b.log(r), http.StatusInternalServerError, problemView{Kind: problemCantComplete})
	}
}

// pageOf returns the page that shows the domain's page kind; an unknown
// kind shows "This request can't be completed".
func pageOf(kind oauth.PageKind) problemView {
	switch kind {
	case oauth.PageUnknownApp:
		return problemView{Kind: problemUnknownApp}
	case oauth.PageExpired:
		return problemView{Kind: problemExpired}
	default:
		return problemView{Kind: problemCantComplete}
	}
}

// consentURL returns the consent page of pending request id,
// /oauth/consent?request=<id>, as auth.ConsentTarget builds it with
// url.Values (ADR 0011 §6–7). id must be well formed (auth.ValidToken).
func consentURL(id string) string {
	return auth.ConsentTarget(id).String()
}

// signInURL returns the sign-in detour of pending request id,
// /oauth/consent/signin?request=<id>, built with url.Values (ADR 0011 §6).
func signInURL(id string) string {
	return signInPath + "?" + url.Values{formRequest: {id}}.Encode()
}

// redirect answers status (302 or 303) to location with no body.
func redirect(w http.ResponseWriter, status int, location string) {
	w.Header().Set("Location", location)
	w.WriteHeader(status)
}
