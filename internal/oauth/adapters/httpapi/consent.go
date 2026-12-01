package httpapi

import (
	"net/http"
	"net/url"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// The labels of the consent page's form tokens (ADR 0011 §7, ADR 0007 §5).
// auth.FormToken joins label, session cookie value and request id with
// NUL bytes, so the Allow/Deny token is base64url(SHA-256("ops-copilot
// consent v1\x00" + session + "\x00" + request id)).
const (
	// consentFormLabel labels the Allow/Deny form's token.
	consentFormLabel = "ops-copilot consent v1"
	// signOutFormLabel labels the Sign out form's token.
	signOutFormLabel = "ops-copilot oauth signout v1"
)

// signInDetour answers GET /oauth/consent/signin?request=<id> (ADR 0011 §6).
// For a pending request it starts a Google sign-in whose return target is
// the request's consent page, built by auth.ConsentTarget, never from
// browser input. Any other id, missing, sent twice, malformed, unknown or
// expired, shows "This request has expired" with 400 and starts nothing.
func (b *browser) signInDetour(w http.ResponseWriter, r *http.Request) {
	id, ok := requestParam(r.URL.Query())
	if ok {
		_, ok = b.svc.Request(id)
	}
	if !ok {
		render(w, b.log(r), http.StatusBadRequest, problemView{Kind: problemExpired})
		return
	}
	b.signIn.StartSignIn(w, r, auth.ConsentTarget(id))
}

// consentPage answers GET /oauth/consent?request=<id> (ADR 0011 §6–8).
//
// A request that is not pending shows "This request has expired" with
// 400. With a valid web session it shows the consent page, whose forms
// carry tokens bound to the session cookie and the request id (ADR 0011
// §7); showing it leaves the request pending. Without one it shows the
// sign-in page for this request (signInPage). A store fault while the
// session is checked is logged and shows "This request can't be completed"
// with 500.
func (b *browser) consentPage(w http.ResponseWriter, r *http.Request) {
	id, ok := requestParam(r.URL.Query())
	var req oauth.Request
	if ok {
		req, ok = b.svc.Request(id)
	}
	if !ok {
		render(w, b.log(r), http.StatusBadRequest, problemView{Kind: problemExpired})
		return
	}
	p, signedIn, err := authhttp.SessionPrincipal(r, b.sessions)
	if err != nil {
		b.logFault(r, "oauth: consent: session check failed", err)
		render(w, b.log(r), http.StatusInternalServerError, problemView{Kind: problemCantComplete})
		return
	}
	if !signedIn {
		b.signInPage(w, r, id)
		return
	}
	session := authhttp.SessionValue(r)
	host, loopback := oauth.RedirectDisplay(req.RedirectURI)
	render(w, b.log(r), http.StatusOK, consentView{
		ClientName:   req.ClientName,
		RedirectHost: host,
		Loopback:     loopback,
		Email:        p.Email,
		RequestID:    id,
		ConsentToken: auth.FormToken(consentFormLabel, session, id),
		SignOutToken: auth.FormToken(signOutFormLabel, session, id),
	})
}

// signInPage shows the page of a browser without a valid session at the
// consent page of request id (ADR 0011 §6). When the last sign-in in this
// browser was made for this very consent page, its outcome shows: "<email>
// is not allowed to use Ops Copilot" with 403, or "Sign-in did not
// complete". Otherwise, including the outcome of any other sign-in, it
// shows "Sign in to continue". Each button leads to the request's sign-in
// detour.
func (b *browser) signInPage(w http.ResponseWriter, r *http.Request, id string) {
	view := problemView{Kind: problemSignIn, SignInURL: signInURL(id)}
	status := http.StatusOK
	if res := b.signIn.SignInResult(r); res.ReturnTo == consentURL(id) {
		switch res.State {
		case auth.SignInRefused:
			view.Kind, view.Email, status = problemRefused, res.Email, http.StatusForbidden
		case auth.SignInFailed:
			view.Kind = problemFailed
		case auth.SignInNone:
		}
	}
	render(w, b.log(r), status, view)
}

// decide answers POST /oauth/consent, the Allow and Deny buttons (ADR 0011
// §7). The body is read whole within 16 KiB (readForm). A form without
// exactly one request, token and decision, with a malformed request id or
// a decision other than allow or deny, shows "This request can't be
// completed" with 400; a token that is not this session's consent token
// for this request shows it with 403. Neither consumes the request.
//
// Allow needs a valid web session: without one the browser goes back to
// the consent page (303), which asks to sign in, and the request stays
// pending. Deny needs only the token. The domain then answers the request
// once: 303 See Other to the client with code, state and iss (Allow) or
// error=access_denied, state and iss (Deny), or a page: "This request has
// expired" or "Unknown app" with 400, "This request can't be completed"
// with 500 on a store fault.
func (b *browser) decide(w http.ResponseWriter, r *http.Request) {
	form, ok := b.readForm(w, r)
	if !ok {
		return
	}
	id, okID := requestParam(form)
	token, okToken := single(form, formToken)
	decision, okDecision := single(form, formDecision)
	if !okID || !okToken || !okDecision || (decision != decisionAllow && decision != decisionDeny) {
		render(w, b.log(r), http.StatusBadRequest, problemView{Kind: problemCantComplete})
		return
	}
	if !auth.CheckFormToken(consentFormLabel, authhttp.SessionValue(r), id, token) {
		render(w, b.log(r), http.StatusForbidden, problemView{Kind: problemCantComplete})
		return
	}

	allow := decision == decisionAllow
	var p auth.Principal
	if allow {
		var signedIn bool
		var err error
		p, signedIn, err = authhttp.SessionPrincipal(r, b.sessions)
		if err != nil {
			b.logFault(r, "oauth: consent: session check failed", err)
			render(w, b.log(r), http.StatusInternalServerError, problemView{Kind: problemCantComplete})
			return
		}
		if !signedIn {
			redirect(w, http.StatusSeeOther, consentURL(id))
			return
		}
	}

	switch out := b.svc.Decide(r.Context(), id, p, allow).(type) {
	case oauth.RedirectTo:
		redirect(w, http.StatusSeeOther, out.URL)
	case oauth.ShowPage:
		status := http.StatusBadRequest
		if out.Page == oauth.PageCannotComplete {
			// The domain shows it after a store fault only.
			status = http.StatusInternalServerError
		}
		render(w, b.log(r), status, pageOf(out.Page))
	default:
		render(w, b.log(r), http.StatusInternalServerError, problemView{Kind: problemCantComplete})
	}
}

// signOut answers POST /oauth/signout, the consent page's Sign out (ADR
// 0011 §7, ADR 0007 §5). The body is read as decide reads it. A form
// without exactly one request and token, or whose request id is not a
// well-formed 43-character id, shows "This request can't be completed"
// with 400; a token that is not this session's sign-out token for this
// request shows it with 403. Otherwise it signs the browser out and
// answers 303 See Other to the request's consent page, built with
// url.Values; the request stays pending. A store fault is logged, shows
// "This request can't be completed" with 500 and keeps the cookies.
func (b *browser) signOut(w http.ResponseWriter, r *http.Request) {
	form, ok := b.readForm(w, r)
	if !ok {
		return
	}
	id, okID := requestParam(form)
	token, okToken := single(form, formToken)
	if !okID || !okToken {
		render(w, b.log(r), http.StatusBadRequest, problemView{Kind: problemCantComplete})
		return
	}
	if !auth.CheckFormToken(signOutFormLabel, authhttp.SessionValue(r), id, token) {
		render(w, b.log(r), http.StatusForbidden, problemView{Kind: problemCantComplete})
		return
	}
	if err := b.signIn.SignOutBrowser(w, r); err != nil {
		b.logFault(r, "oauth: sign-out failed", err)
		render(w, b.log(r), http.StatusInternalServerError, problemView{Kind: problemCantComplete})
		return
	}
	redirect(w, http.StatusSeeOther, consentURL(id))
}

// readForm reads the whole body of a consent or sign-out form, at most
// 16 KiB, and parses it as application/x-www-form-urlencoded; the query
// string is never read (ADR 0011 §2). A body over the limit shows "This
// request can't be completed" with 413; a stalled, unreadable or
// unparsable one shows it with 400. It reports whether the caller goes on.
func (b *browser) readForm(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	body, berr := httpserver.ReadSmallBody(w, r, httpserver.OAuthMaxBody)
	switch berr {
	case httpserver.BodyOK:
	case httpserver.BodyTooLarge:
		render(w, b.log(r), http.StatusRequestEntityTooLarge, problemView{Kind: problemCantComplete})
		return nil, false
	default:
		render(w, b.log(r), http.StatusBadRequest, problemView{Kind: problemCantComplete})
		return nil, false
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		render(w, b.log(r), http.StatusBadRequest, problemView{Kind: problemCantComplete})
		return nil, false
	}
	return form, true
}

// requestParam returns the request id of q when q holds exactly one and
// it is well formed: 43 base64url characters (auth.ValidToken, ADR 0011
// §4).
func requestParam(q url.Values) (string, bool) {
	id, ok := single(q, formRequest)
	if !ok || !auth.ValidToken(id) {
		return "", false
	}
	return id, true
}

// single returns the value of key when v holds it exactly once.
func single(v url.Values, key string) (string, bool) {
	vals := v[key]
	if len(vals) != 1 {
		return "", false
	}
	return vals[0], true
}
