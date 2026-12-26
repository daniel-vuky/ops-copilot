package httpapi

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// basicChallenge is the WWW-Authenticate of a 401 to a client that used
// the Basic header (RFC 6749 §5.2, RFC 7617 §2, ADR 0011 §13).
const basicChallenge = `Basic realm="ops-copilot"`

// queryRefused are the parameters a token or revocation request must
// never carry in the URL query, where proxies and logs keep them (RFC 6749
// §2.3.1 and §3.2, RFC 9700 §4.3): credentials, codes, tokens and the
// code verifier.
var queryRefused = []string{"client_id", "client_secret", "code", "refresh_token", "code_verifier", "token"}

// The fixed descriptions of the token and revocation refusals the adapter
// makes itself. They name OAuth parameters, not credentials.
//
//nolint:gosec // G101: fixed error descriptions, not credentials
const (
	descQueryCredentials = "client credentials, codes and tokens must be sent in the request body, not the URL query"
	descQueryMalformed   = "the URL query is malformed"
	descFormMalformed    = "the request body is not a valid application/x-www-form-urlencoded form"
	descRepeatedParam    = "a parameter was sent more than once"
	descAuthorization    = "the Authorization header was sent more than once"
	descBasicMalformed   = "client authentication failed"
	descClientIDMismatch = "client_id in the body differs from the one in the Authorization header"
)

// token answers POST /oauth/token (RFC 6749 §3.2, ADR 0011 §11–13, §15).
//
// Over 60 requests a minute from the client's address it answers 429 with
// Retry-After (ADR 0011 §16, ADR 0037 decision 6). The request is then read
// by readTokenRequest, and the domain answers it: 200 with the token response
// (RFC 6749 §5.1), or its error (RFC 6749 §5.2) with the error's status and,
// for a 401 to a client that used the Basic header, WWW-Authenticate: Basic.
//
// Every answer is JSON with Cache-Control: no-store and Pragma: no-cache
// (ADR 0011 §15); the error descriptions are fixed strings (ADR 0011 §17).
func (a *jsonAPI) token(w http.ResponseWriter, r *http.Request) {
	if !a.allowed(a.tokenLimiter, r) {
		retryAfter(w, tokenWindow)
		a.writeJSON(w, r, http.StatusTooManyRequests, oauthError{errTooManyRequests, descTooMany}, true)
		return
	}
	form, creds, ref := readTokenRequest(w, r)
	if ref != nil {
		a.writeRefusal(w, r, ref)
		return
	}
	resp, terr := a.svc.Token(r.Context(), form, creds)
	if terr != nil {
		a.writeTokenError(w, r, terr)
		return
	}
	a.writeJSON(w, r, http.StatusOK, resp, true)
}

// revoke answers POST /oauth/revoke (RFC 7009, ADR 0011 §14).
//
// Over 60 requests a minute from the client's address it answers 429 with
// Retry-After (ADR 0011 §16, ADR 0037 decision 6). The request is then read
// by readTokenRequest; a token sent more than once answers 400
// invalid_request. The domain then authenticates the client and revokes the
// token's connection if it is the client's: 200 with an empty body, also for
// an unknown or foreign token (RFC 7009 §2.2), or its error (RFC 6749 §5.2,
// RFC 7009 §2.2.1) as the token endpoint answers it, in JSON. token_type_hint
// is ignored: one lookup finds either kind.
//
// Every answer carries Cache-Control: no-store and Pragma: no-cache.
func (a *jsonAPI) revoke(w http.ResponseWriter, r *http.Request) {
	if !a.allowed(a.revokeLimiter, r) {
		retryAfter(w, tokenWindow)
		a.writeJSON(w, r, http.StatusTooManyRequests, oauthError{errTooManyRequests, descTooMany}, true)
		return
	}
	form, creds, ref := readTokenRequest(w, r)
	if ref != nil {
		a.writeRefusal(w, r, ref)
		return
	}
	if len(form["token"]) > 1 {
		a.writeRefusal(w, r, badRequest(descRepeatedParam))
		return
	}
	if terr := a.svc.Revoke(r.Context(), form.Get("token"), creds); terr != nil {
		a.writeTokenError(w, r, terr)
		return
	}
	// RFC 7009 §2.2: the client ignores the body, so there is none.
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(http.StatusOK)
}

// refusal is an error answer of the token and revocation endpoints (RFC
// 6749 §5.2): its HTTP status, code and fixed description, and whether a
// 401 carries the Basic challenge. The adapter builds one for each request
// it refuses itself.
type refusal struct {
	status     int
	code, desc string
	basic      bool
}

// writeTokenError answers the domain's error terr with the status of its
// code.
func (a *jsonAPI) writeTokenError(w http.ResponseWriter, r *http.Request, terr *oauth.TokenError) {
	a.writeRefusal(w, r, &refusal{
		status: statusOf(terr.Code), code: terr.Code, desc: terr.Description, basic: terr.BasicChallenge,
	})
}

// writeRefusal answers ref as JSON with Pragma: no-cache. A 401 whose
// request used the Basic header also carries WWW-Authenticate: Basic (ADR
// 0011 §13).
func (a *jsonAPI) writeRefusal(w http.ResponseWriter, r *http.Request, ref *refusal) {
	if ref.basic && ref.status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", basicChallenge)
	}
	a.writeJSON(w, r, ref.status, oauthError{ref.code, ref.desc}, true)
}

// readTokenRequest reads a token or revocation request (RFC 6749 §2.3.1,
// §3.2, RFC 7009 §2.1, ADR 0011 §2, §13) and returns its form and the
// client's credentials, or the 4xx to answer:
//
//   - A URL query that carries client_id, client_secret, code,
//     refresh_token, code_verifier or token, or does not parse, answers
//     400 invalid_request, before the body is read.
//   - The body is read whole within 16 KiB with httpserver.ReadSmallBody,
//     never through r.Form: over the limit answers 413 invalid_request, a
//     stalled or unreadable body 400 invalid_request. It is parsed as
//     application/x-www-form-urlencoded; a malformed form answers 400
//     invalid_request.
//   - client_id or client_secret sent more than once answers 400
//     invalid_request.
//   - The credentials are read by clientCredentials.
func readTokenRequest(w http.ResponseWriter, r *http.Request) (url.Values, oauth.ClientCredentials, *refusal) {
	none := oauth.ClientCredentials{}
	if r.URL.RawQuery != "" {
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return nil, none, badRequest(descQueryMalformed)
		}
		for _, k := range queryRefused {
			if _, ok := q[k]; ok {
				return nil, none, badRequest(descQueryCredentials)
			}
		}
	}
	body, berr := httpserver.ReadSmallBody(w, r, httpserver.OAuthMaxBody)
	switch berr {
	case httpserver.BodyOK:
	case httpserver.BodyTooLarge:
		return nil, none, &refusal{
			status: http.StatusRequestEntityTooLarge, code: oauth.CodeInvalidRequest, desc: descBodyTooLarge,
		}
	default:
		return nil, none, badRequest(descBodyUnreadable)
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, none, badRequest(descFormMalformed)
	}
	for _, k := range []string{"client_id", "client_secret"} {
		if len(form[k]) > 1 {
			return nil, none, badRequest(descRepeatedParam)
		}
	}
	creds, ref := clientCredentials(r.Header, form)
	if ref != nil {
		return nil, none, ref
	}
	return form, creds, nil
}

// clientCredentials returns the client credentials of a request with
// header h and body form (RFC 6749 §2.3.1, ADR 0011 §13), by the contract
// of oauth.ClientCredentials:
//
//   - An Authorization header sent more than once answers 400
//     invalid_request. One whose scheme is Basic (in any case) sets
//     ViaBasic; its client id and secret are the base64 user-id and
//     password, each form-decoded (RFC 6749 §2.3.1). A Basic header that
//     does not decode answers 401 invalid_client with the Basic challenge.
//     A header of another scheme is not client authentication and is
//     ignored.
//   - With Basic, a non-empty body client_id other than the Basic one
//     answers 400 invalid_request, and a non-empty body client_secret sets
//     ViaPost, which the domain refuses as two methods at once. An empty
//     body client_secret counts as absent (RFC 6749 §3.1), so it leaves
//     ViaPost false.
//   - Without Basic, ID is the body's client_id, and a non-empty body
//     client_secret is the Secret, with ViaPost.
func clientCredentials(h http.Header, form url.Values) (oauth.ClientCredentials, *refusal) {
	var c oauth.ClientCredentials
	switch values := h.Values("Authorization"); len(values) {
	case 0:
	case 1:
		scheme, param, _ := strings.Cut(values[0], " ")
		if strings.EqualFold(scheme, "Basic") {
			id, secret, ok := parseBasic(param)
			if !ok {
				return c, &refusal{
					status: http.StatusUnauthorized, code: oauth.CodeInvalidClient,
					desc: descBasicMalformed, basic: true,
				}
			}
			c.ID, c.Secret, c.ViaBasic = id, secret, true
		}
	default:
		return c, badRequest(descAuthorization)
	}
	bodyID, bodySecret := form.Get("client_id"), form.Get("client_secret")
	if c.ViaBasic {
		if bodyID != "" && bodyID != c.ID {
			return oauth.ClientCredentials{}, badRequest(descClientIDMismatch)
		}
		c.ViaPost = bodySecret != ""
		return c, nil
	}
	c.ID = bodyID
	if bodySecret != "" {
		c.Secret, c.ViaPost = bodySecret, true
	}
	return c, nil
}

// parseBasic decodes the credentials of a Basic header (RFC 7617 §2):
// standard base64 of user-id ":" password, split at the first colon, each
// part then form-decoded as RFC 6749 §2.3.1 requires. It reports false
// when any step fails.
func parseBasic(param string) (id, secret string, ok bool) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimLeft(param, " "))
	if err != nil {
		return "", "", false
	}
	encID, encSecret, found := strings.Cut(string(raw), ":")
	if !found {
		return "", "", false
	}
	if id, err = url.QueryUnescape(encID); err != nil {
		return "", "", false
	}
	if secret, err = url.QueryUnescape(encSecret); err != nil {
		return "", "", false
	}
	return id, secret, true
}

// badRequest returns a 400 invalid_request with the fixed description
// desc.
func badRequest(desc string) *refusal {
	return &refusal{status: http.StatusBadRequest, code: oauth.CodeInvalidRequest, desc: desc}
}
