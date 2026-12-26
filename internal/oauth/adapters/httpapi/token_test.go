package httpapi_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	oauthhttp "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/httpapi"
)

// wantChallenge is the WWW-Authenticate of a 401 to a client that used
// the Basic header (RFC 7617 §2, ADR 0011 §13).
const wantChallenge = `Basic realm="ops-copilot"`

// percentEncoded writes every byte of s as %XX, which form-decoding turns
// back into s.
func percentEncoded(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		fmt.Fprintf(&b, "%%%02X", s[i])
	}
	return b.String()
}

// rawBasic is the Authorization value of the base64 of raw.
func rawBasic(raw string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(raw))
}

// The token endpoint reads the client's credentials from the Basic header,
// form-decoded, or the body (RFC 6749 §2.3.1, ADR 0011 §13), and answers
// the exchange with the token response or an RFC 6749 §5.2 error. A
// refused request leaves the code unused: the right exchange still works.
func TestTokenClientAuthentication(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		method string // the client's registered auth method
		// build returns the body and Authorization header of the request.
		build     func(c registered, code string) (url.Values, string)
		status    int
		code      string
		challenge bool
	}{
		{name: "public client", method: "none",
			build:  func(c registered, code string) (url.Values, string) { return exchangeForm(c.id, code), "" },
			status: http.StatusOK},
		{name: "Basic, form-encoded", method: "client_secret_basic",
			build: func(c registered, code string) (url.Values, string) {
				return exchangeForm("", code), rawBasic(percentEncoded(c.id) + ":" + percentEncoded(c.secret))
			},
			status: http.StatusOK},
		{name: "Basic, lowercase scheme", method: "client_secret_basic",
			build: func(c registered, code string) (url.Values, string) {
				return exchangeForm("", code), "basic " + strings.TrimPrefix(basicHeader(c.id, c.secret), "Basic ")
			},
			status: http.StatusOK},
		// An empty body client_secret is absent (RFC 6749 §3.1): with Basic
		// it is not a second method.
		{name: "Basic with an empty body client_secret", method: "client_secret_basic",
			build: func(c registered, code string) (url.Values, string) {
				f := exchangeForm(c.id, code)
				f.Set("client_secret", "")
				return f, basicHeader(c.id, c.secret)
			},
			status: http.StatusOK},
		{name: "basic client via post", method: "client_secret_basic",
			build: func(c registered, code string) (url.Values, string) {
				f := exchangeForm(c.id, code)
				f.Set("client_secret", c.secret)
				return f, ""
			},
			status: http.StatusOK},
		{name: "post client via Basic", method: "client_secret_post",
			build: func(c registered, code string) (url.Values, string) {
				return exchangeForm("", code), basicHeader(c.id, c.secret)
			},
			status: http.StatusOK},
		{name: "another Authorization scheme is ignored", method: "none",
			build: func(c registered, code string) (url.Values, string) {
				return exchangeForm(c.id, code), "Bearer some-access-token"
			},
			status: http.StatusOK},
		{name: "Basic, wrong secret", method: "client_secret_basic",
			build: func(c registered, code string) (url.Values, string) {
				return exchangeForm("", code), basicHeader(c.id, c.secret+"x")
			},
			status: http.StatusUnauthorized, code: "invalid_client", challenge: true},
		{name: "Basic, not base64", method: "client_secret_basic",
			build:  func(_ registered, code string) (url.Values, string) { return exchangeForm("", code), "Basic %%%" },
			status: http.StatusUnauthorized, code: "invalid_client", challenge: true},
		{name: "Basic, no colon", method: "client_secret_basic",
			build: func(c registered, code string) (url.Values, string) {
				return exchangeForm("", code), rawBasic(c.id + c.secret)
			},
			status: http.StatusUnauthorized, code: "invalid_client", challenge: true},
		{name: "Basic, bad escape", method: "client_secret_basic",
			build: func(c registered, code string) (url.Values, string) {
				return exchangeForm("", code), rawBasic(c.id + ":%zz" + c.secret)
			},
			status: http.StatusUnauthorized, code: "invalid_client", challenge: true},
		{name: "Basic, empty", method: "client_secret_basic",
			build:  func(_ registered, code string) (url.Values, string) { return exchangeForm("", code), "Basic" },
			status: http.StatusUnauthorized, code: "invalid_client", challenge: true},
		{name: "public client via Basic", method: "none",
			build: func(c registered, code string) (url.Values, string) {
				return exchangeForm("", code), basicHeader(c.id, "")
			},
			status: http.StatusUnauthorized, code: "invalid_client", challenge: true},
		{name: "post, wrong secret", method: "client_secret_post",
			build: func(c registered, code string) (url.Values, string) {
				f := exchangeForm(c.id, code)
				f.Set("client_secret", c.secret+"x")
				return f, ""
			},
			status: http.StatusUnauthorized, code: "invalid_client"},
		{name: "confidential, no secret", method: "client_secret_post",
			build:  func(c registered, code string) (url.Values, string) { return exchangeForm(c.id, code), "" },
			status: http.StatusUnauthorized, code: "invalid_client"},
		{name: "Basic and a body secret", method: "client_secret_basic",
			build: func(c registered, code string) (url.Values, string) {
				f := exchangeForm("", code)
				f.Set("client_secret", c.secret)
				return f, basicHeader(c.id, c.secret)
			},
			status: http.StatusBadRequest, code: "invalid_request"},
		{name: "Basic and another body client_id", method: "client_secret_basic",
			build: func(c registered, code string) (url.Values, string) {
				return exchangeForm(strings.Repeat("A", 43), code), basicHeader(c.id, c.secret)
			},
			status: http.StatusBadRequest, code: "invalid_request"},
		{name: "client_id twice", method: "none",
			build: func(c registered, code string) (url.Values, string) {
				f := exchangeForm(c.id, code)
				f.Add("client_id", c.id)
				return f, ""
			},
			status: http.StatusBadRequest, code: "invalid_request"},
		{name: "client_secret twice", method: "client_secret_post",
			build: func(c registered, code string) (url.Values, string) {
				f := exchangeForm(c.id, code)
				f["client_secret"] = []string{c.secret, c.secret}
				return f, ""
			},
			status: http.StatusBadRequest, code: "invalid_request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			c := e.registerHTTP(tt.method)
			code := e.codeFor(c.id)
			form, authz := tt.build(c, code)
			resp := e.do(postForm(tokenPath, form.Encode(), authz))
			if tt.status == http.StatusOK {
				assertTokens(t, resp)
				return
			}
			assertNoCache(t, resp)
			gotChallenge := resp.Header.Get("WWW-Authenticate")
			assertOAuthError(t, resp, tt.status, tt.code)
			if want := tt.challenge; want != (gotChallenge != "") {
				t.Errorf("WWW-Authenticate = %q, want a Basic challenge: %v", gotChallenge, want)
			}
			if tt.challenge && gotChallenge != wantChallenge {
				t.Errorf("WWW-Authenticate = %q, want %q", gotChallenge, wantChallenge)
			}
			// The refusal came before the code was used.
			right := exchangeForm(c.id, code)
			authz = ""
			if tt.method != "none" {
				authz = basicHeader(c.id, c.secret)
				right.Del("client_id")
			}
			assertTokens(t, e.do(postForm(tokenPath, right.Encode(), authz)))
		})
	}
}

// The domain's own errors pass through with their status and code (RFC
// 6749 §5.2).
func TestTokenDomainErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.registerHTTP("none")
	tests := []struct {
		name string
		form url.Values
		code string
	}{
		{"no grant_type", url.Values{"client_id": {c.id}}, "invalid_request"},
		{"password grant", url.Values{"client_id": {c.id}, "grant_type": {"password"}}, "unsupported_grant_type"},
		{"unknown code", exchangeForm(c.id, strings.Repeat("A", 43)), "invalid_grant"},
	}
	for _, tt := range tests {
		resp := e.do(postForm(tokenPath, tt.form.Encode(), ""))
		assertNoCache(t, resp)
		assertOAuthError(t, resp, http.StatusBadRequest, tt.code)
	}
	resp := e.do(postForm(tokenPath, url.Values{"client_id": {strings.Repeat("A", 43)}}.Encode(), ""))
	assertOAuthError(t, resp, http.StatusUnauthorized, "invalid_client")
}

// Credentials, codes and tokens in the URL query, a malformed query or a
// malformed body answer 400 invalid_request before the body is used, on
// both the token and the revocation endpoint (RFC 6749 §2.3.1, §3.2).
func TestTokenRequestRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.registerHTTP("none")
	// live is a pair from a real exchange; the revocation bodies carry its
	// refresh token, so only the query and form checks can refuse them.
	live := assertTokens(t, e.do(postForm(tokenPath, exchangeForm(c.id, e.codeFor(c.id)).Encode(), "")))
	code := e.codeFor(c.id)
	goodBody := map[string]string{
		tokenPath:  exchangeForm(c.id, code).Encode(),
		revokePath: url.Values{"client_id": {c.id}, "token": {live.refresh}}.Encode(),
	}

	tests := []struct {
		name, query, suffix string
	}{
		{"client_id in query", "client_id=" + c.id, ""},
		{"client_secret in query", "client_secret=x", ""},
		{"code in query", "code=" + code, ""},
		{"refresh_token in query", "refresh_token=" + live.refresh, ""},
		{"code_verifier in query", "code_verifier=" + testVerifier, ""},
		{"token in query", "token=" + live.refresh, ""},
		{"empty client_id in query", "client_id=", ""},
		{"malformed query", "a=%zz", ""},
		{"malformed body", "", "&x=%zz"},
		{"semicolon body", "", ";x=y"},
	}
	for _, path := range []string{tokenPath, revokePath} {
		for _, tt := range tests {
			target := path
			if tt.query != "" {
				target += "?" + tt.query
			}
			resp := e.do(postForm(target, goodBody[path]+tt.suffix, ""))
			assertNoCache(t, resp)
			assertOAuthError(t, resp, http.StatusBadRequest, "invalid_request")
			if t.Failed() {
				t.Fatalf("%s %s", path, tt.name)
			}
		}
	}
	// Two Authorization headers are refused.
	for _, path := range []string{tokenPath, revokePath} {
		req := postForm(path, goodBody[path], basicHeader(c.id, ""))
		req.Header.Add("Authorization", basicHeader(c.id, ""))
		assertOAuthError(t, e.do(req), http.StatusBadRequest, "invalid_request")
	}
	// Nothing was revoked: the live refresh token still works. Another
	// query parameter is no credential, and the code was never used.
	assertTokens(t, e.do(postForm(tokenPath, refreshForm(c.id, live.refresh).Encode(), "")))
	assertTokens(t, e.do(postForm(tokenPath+"?trace=1", goodBody[tokenPath], "")))
}

// The token and revocation endpoints each allow 60 requests a minute per
// client address, then answer 429 as JSON (ADR 0011 §16) with the minute as
// Retry-After (ADR 0037 decision 6).
func TestTokenRateLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *oauthhttp.Options) { o.TrustedIPHeader = "X-Client-IP" })
	from := func(path, ip string) *http.Request {
		req := postForm(path, "", "")
		req.Header.Set("X-Client-IP", ip)
		return req
	}
	for _, path := range []string{tokenPath, revokePath} {
		for i := range 60 {
			resp := e.do(from(path, "192.0.2.1"))
			if resp.StatusCode == http.StatusTooManyRequests {
				t.Fatalf("%s request %d: status = 429", path, i+1)
			}
			assertRetryAfter(t, resp, "")
		}
		resp := e.do(from(path, "192.0.2.1"))
		assertRetryAfter(t, resp, "60")
		assertNoCache(t, resp)
		assertOAuthError(t, resp, http.StatusTooManyRequests, "too_many_requests")
		if resp := e.do(from(path, "192.0.2.2")); resp.StatusCode == http.StatusTooManyRequests {
			t.Errorf("%s: another address: status = 429", path)
		}
	}
	e.clock.Advance(time.Minute)
	for _, path := range []string{tokenPath, revokePath} {
		if resp := e.do(from(path, "192.0.2.1")); resp.StatusCode == http.StatusTooManyRequests {
			t.Errorf("%s next minute: status = 429", path)
		}
	}
}

// A store fault answers 500 server_error with the fixed JSON body at each
// JSON endpoint: here the store refuses the request's ended context.
func TestJSONServerError(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.registerHTTP("none")
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tt := range []struct {
		req     *http.Request
		noCache bool
	}{
		{postJSON(registerPath, `{"redirect_uris":["`+loopbackCB+`"]}`), false},
		{postForm(tokenPath, refreshForm(c.id, "x").Encode(), ""), true},
		{postForm(revokePath, url.Values{"client_id": {c.id}, "token": {"x"}}.Encode(), ""), true},
	} {
		resp := e.do(tt.req.WithContext(ended))
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", tt.req.URL.Path, got)
		}
		if tt.noCache {
			assertNoCache(t, resp)
		}
		assertRetryAfter(t, resp, "")
		assertOAuthError(t, resp, http.StatusInternalServerError, "server_error")
	}
}

// A body over 16 KiB answers 413 and a stalled or unreadable one 400, each
// in the route's own JSON (ADR 0011 §2).
func TestJSONBodyLimits(t *testing.T) {
	t.Parallel()
	over := strings.Repeat("a", 17<<10)
	bodies := []struct {
		name   string
		body   func() io.Reader
		status int
	}{
		{"17 KiB declared", func() io.Reader { return strings.NewReader(over) }, http.StatusRequestEntityTooLarge},
		{"17 KiB unknown length", func() io.Reader { return io.MultiReader(strings.NewReader(over)) },
			http.StatusRequestEntityTooLarge},
		{"stalled", func() io.Reader { return errReader{fmt.Errorf("read: %w", os.ErrDeadlineExceeded)} },
			http.StatusBadRequest},
		{"unreadable", func() io.Reader { return errReader{errors.New("broken chunk")} }, http.StatusBadRequest},
	}
	routes := []struct{ path, contentType, code string }{
		{registerPath, "application/json", "invalid_client_metadata"},
		{tokenPath, "application/x-www-form-urlencoded", "invalid_request"},
		{revokePath, "application/x-www-form-urlencoded", "invalid_request"},
	}
	for _, rt := range routes {
		for _, b := range bodies {
			t.Run(rt.path+" "+b.name, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				req := newRequest(http.MethodPost, rt.path, b.body())
				req.Header.Set("Content-Type", rt.contentType)
				resp := e.do(req)
				if rt.path != registerPath {
					assertNoCache(t, resp)
				}
				assertOAuthError(t, resp, b.status, rt.code)
			})
		}
	}
}

// On a real connection, a JSON route's body that stops arriving fails at
// its read deadline and answers 400 in the route's JSON (ADR 0011 §2, ADR
// 0009 §2).
func TestJSONBodyDeadline(t *testing.T) {
	t.Parallel()
	const base = 100 * time.Millisecond
	e := newEnv(t, func(o *oauthhttp.Options) { o.BodyBase, o.BodyMinRate = base, 1<<20 })
	srv := httptest.NewUnstartedServer(e.router)
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Start()
	t.Cleanup(srv.Close)

	for _, rt := range []struct{ path, code string }{
		{registerPath, "invalid_client_metadata"},
		{tokenPath, "invalid_request"},
		{revokePath, "invalid_request"},
	} {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		start := time.Now()
		head := "POST " + rt.path + " HTTP/1.1\r\nHost: test\r\nContent-Length: 8192\r\n\r\n{"
		if _, err := io.WriteString(c, head); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatalf("%s: read response: %v", rt.path, err)
		}
		elapsed := time.Since(start)
		assertOAuthError(t, resp, http.StatusBadRequest, rt.code)
		if elapsed < base/2 || elapsed > 3*time.Second {
			t.Errorf("%s: answered after %v, want about %v", rt.path, elapsed, base)
		}
	}
}

// Each JSON route answers with Cache-Control: no-store and no CORS
// header, whatever the outcome (ADR 0011 §2, §18).
func TestJSONRoutesHeaders(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.registerHTTP("none")
	tests := []struct {
		name   string
		req    *http.Request
		status int
	}{
		{"server metadata", get(asMetadataPath), http.StatusOK},
		{"resource metadata", get(prMetadataPath), http.StatusOK},
		{"resource metadata mcp", get(prMetadataMCPPath), http.StatusOK},
		{"register", postJSON(registerPath, `{"redirect_uris":["`+loopbackCB+`"]}`), http.StatusCreated},
		{"register error", postJSON(registerPath, `{}`), http.StatusBadRequest},
		{"token", postForm(tokenPath, exchangeForm(c.id, e.codeFor(c.id)).Encode(), ""), http.StatusOK},
		{"token error", postForm(tokenPath, "", ""), http.StatusUnauthorized},
		{"revoke", postForm(revokePath, url.Values{"client_id": {c.id}, "token": {"x"}}.Encode(), ""), http.StatusOK},
		{"revoke error", postForm(revokePath, "", ""), http.StatusUnauthorized},
		{"method", newRequest(http.MethodDelete, tokenPath, nil), http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		tt.req.Header.Set("Origin", "https://evil.example.test")
		resp := e.do(tt.req)
		if resp.StatusCode != tt.status {
			t.Errorf("%s: status = %d, want %d", tt.name, resp.StatusCode, tt.status)
		}
		assertNoStore(t, resp)
		for k := range resp.Header {
			if strings.HasPrefix(http.CanonicalHeaderKey(k), "Access-Control-") {
				t.Errorf("%s: CORS header %s", tt.name, k)
			}
		}
		if got := resp.Header.Get("Content-Security-Policy"); !strings.HasPrefix(got, "default-src 'self'") {
			t.Errorf("%s: Content-Security-Policy = %q, want the router's", tt.name, got)
		}
	}
}
