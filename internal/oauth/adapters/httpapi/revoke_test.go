package httpapi_test

import (
	"io"
	"net/http"
	"net/url"
	"testing"
)

// refreshForm is the refresh_token grant of refresh by clientID.
func refreshForm(clientID, refresh string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {refresh}}
}

// POST /oauth/revoke revokes the client's token's connection and answers
// 200 with an empty body; an unknown token answers 200 too (RFC 7009
// §2.2, ADR 0011 §14). token_type_hint is ignored.
func TestRevokeEndpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.registerHTTP("none")
	tok := assertTokens(t, e.do(postForm(tokenPath, exchangeForm(c.id, e.codeFor(c.id)).Encode(), "")))

	for _, token := range []string{"not-a-token", tok.access} {
		form := url.Values{"client_id": {c.id}, "token": {token}, "token_type_hint": {"refresh_token"}}
		resp := e.do(postForm(revokePath, form.Encode(), ""))
		if resp.StatusCode != http.StatusOK {
			t.Errorf("revoke: status = %d, want 200", resp.StatusCode)
		}
		assertNoStore(t, resp)
		assertNoCache(t, resp)
		if b, _ := io.ReadAll(resp.Body); len(b) != 0 {
			t.Errorf("revoke body = %q, want empty", b)
		}
	}
	// The connection is revoked: its refresh token no longer works.
	resp := e.do(postForm(tokenPath, refreshForm(c.id, tok.refresh).Encode(), ""))
	assertOAuthError(t, resp, http.StatusBadRequest, "invalid_grant")
}

// A revocation without a token, with a token sent twice or with a failed
// client authentication answers its JSON error and revokes nothing.
func TestRevokeEndpointErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.registerHTTP("client_secret_basic")
	tok := assertTokens(t, e.do(postForm(tokenPath, exchangeForm("", e.codeFor(c.id)).Encode(),
		basicHeader(c.id, c.secret))))
	tests := []struct {
		name, body, authz string
		status            int
		code              string
		challenge         bool
	}{
		{"no token", "", basicHeader(c.id, c.secret), http.StatusBadRequest, "invalid_request", false},
		{"token twice", url.Values{"token": {tok.access, tok.refresh}}.Encode(), basicHeader(c.id, c.secret),
			http.StatusBadRequest, "invalid_request", false},
		{"client_id twice", url.Values{"token": {tok.access}, "client_id": {c.id, c.id}}.Encode(), "",
			http.StatusBadRequest, "invalid_request", false},
		{"wrong secret", url.Values{"token": {tok.access}}.Encode(), basicHeader(c.id, "x"),
			http.StatusUnauthorized, "invalid_client", true},
		{"no secret", url.Values{"token": {tok.access}, "client_id": {c.id}}.Encode(), "",
			http.StatusUnauthorized, "invalid_client", false},
	}
	for _, tt := range tests {
		resp := e.do(postForm(revokePath, tt.body, tt.authz))
		assertNoCache(t, resp)
		want := ""
		if tt.challenge {
			want = wantChallenge
		}
		if got := resp.Header.Get("WWW-Authenticate"); got != want {
			t.Errorf("%s: WWW-Authenticate = %q, want %q", tt.name, got, want)
		}
		assertOAuthError(t, resp, tt.status, tt.code)
	}
	// Nothing was revoked: the refresh token still works.
	f := refreshForm("", tok.refresh)
	f.Del("client_id")
	assertTokens(t, e.do(postForm(tokenPath, f.Encode(), basicHeader(c.id, c.secret))))
}

// A client_secret_basic client revokes its token with the Basic header:
// 200 with an empty body, and the connection ends (RFC 7009, ADR 0011
// §13–14).
func TestRevokeBasicClient(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.registerHTTP("client_secret_basic")
	authz := basicHeader(c.id, c.secret)
	tok := assertTokens(t, e.do(postForm(tokenPath, exchangeForm("", e.codeFor(c.id)).Encode(), authz)))

	resp := e.do(postForm(revokePath, url.Values{"token": {tok.refresh}}.Encode(), authz))
	if resp.StatusCode != http.StatusOK {
		t.Errorf("revoke: status = %d, want 200", resp.StatusCode)
	}
	assertNoStore(t, resp)
	assertNoCache(t, resp)
	if b, _ := io.ReadAll(resp.Body); len(b) != 0 {
		t.Errorf("revoke body = %q, want empty", b)
	}
	f := refreshForm("", tok.refresh)
	f.Del("client_id")
	assertOAuthError(t, e.do(postForm(tokenPath, f.Encode(), authz)), http.StatusBadRequest, "invalid_grant")
}

// The logs of a whole run, register → authorize → token → refresh →
// revoke, and of refused requests on the way, hold no code, token,
// secret, state or verifier (ADR 0011 §17).
func TestJSONRoutesLogNoSecrets(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.registerHTTP("client_secret_post")
	code := e.codeFor(c.id)
	ex := exchangeForm(c.id, code)
	ex.Set("client_secret", c.secret)

	// Refusals first: a wrong secret, the code in the query, Basic too.
	wrong := exchangeForm(c.id, code)
	wrong.Set("client_secret", c.secret+"x")
	e.do(postForm(tokenPath, wrong.Encode(), ""))
	e.do(postForm(tokenPath+"?code="+code, ex.Encode(), ""))
	e.do(postForm(tokenPath, ex.Encode(), basicHeader(c.id, c.secret)))

	first := assertTokens(t, e.do(postForm(tokenPath, ex.Encode(), "")))
	rf := refreshForm(c.id, first.refresh)
	rf.Set("client_secret", c.secret)
	second := assertTokens(t, e.do(postForm(tokenPath, rf.Encode(), "")))
	rv := url.Values{"client_id": {c.id}, "client_secret": {c.secret}, "token": {second.refresh}}
	if resp := e.do(postForm(revokePath, rv.Encode(), "")); resp.StatusCode != http.StatusOK {
		t.Errorf("revoke: status = %d, want 200", resp.StatusCode)
	}
	rf.Set("refresh_token", second.refresh)
	assertOAuthError(t, e.do(postForm(tokenPath, rf.Encode(), "")), http.StatusBadRequest, "invalid_grant")

	logs := e.logs.String()
	if logs == "" {
		t.Fatal("no log lines captured")
	}
	assertLogsClean(t, logs, code, c.secret, first.access, first.refresh, second.access, second.refresh,
		testState, testVerifier, testVerifierChallenge)
}
