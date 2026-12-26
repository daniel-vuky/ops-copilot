package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// register answers POST /oauth/register, dynamic client registration (RFC
// 7591, ADR 0011 §9).
//
// Over 10 requests an hour from the client's address it answers 429 with
// Retry-After (ADR 0011 §16, ADR 0037 decision 6). The body is read whole
// within 16 KiB (ADR 0011 §2): a body over the limit answers 413
// invalid_client_metadata, and a stalled or unreadable one 400
// invalid_client_metadata. A body that is not a JSON object, or whose members
// have the wrong JSON types, answers 400 invalid_client_metadata. Otherwise
// the domain registers the client: 201 with the client's metadata (RFC 7591
// §3.2.1), or its RFC 7591 §3.2.2 error with 400, or 500 server_error.
//
// Every answer is JSON with Cache-Control: no-store; the error
// descriptions are fixed strings (ADR 0011 §17).
func (a *jsonAPI) register(w http.ResponseWriter, r *http.Request) {
	if !a.allowed(a.registerLimiter, r) {
		retryAfter(w, registerWindow)
		a.writeJSON(w, r, http.StatusTooManyRequests, oauthError{errTooManyRequests, descTooMany}, false)
		return
	}
	body, berr := httpserver.ReadSmallBody(w, r, httpserver.OAuthMaxBody)
	switch berr {
	case httpserver.BodyOK:
	case httpserver.BodyTooLarge:
		a.writeJSON(w, r, http.StatusRequestEntityTooLarge,
			oauthError{oauth.CodeInvalidClientMetadata, descBodyTooLarge}, false)
		return
	default:
		a.writeJSON(w, r, http.StatusBadRequest, oauthError{oauth.CodeInvalidClientMetadata, descBodyUnreadable}, false)
		return
	}
	var req oauth.RegistrationRequest
	if !jsonObject(body) || json.Unmarshal(body, &req) != nil {
		a.writeJSON(w, r, http.StatusBadRequest, oauthError{oauth.CodeInvalidClientMetadata, descRegistrationDoc}, false)
		return
	}
	resp, rerr := a.svc.Register(r.Context(), req)
	if rerr != nil {
		a.writeJSON(w, r, statusOf(rerr.Code), rerr, false)
		return
	}
	// The answer carries the client_secret, shown this once (ADR 0011 §9).
	a.writeJSON(w, r, http.StatusCreated, resp, false)
}

// jsonObject reports whether body, without surrounding white space, starts
// as a JSON object: RFC 7591 §3.1 sends the metadata as one, and a null or
// another value is not client metadata.
func jsonObject(body []byte) bool {
	b := bytes.TrimSpace(body)
	return len(b) > 0 && b[0] == '{'
}
