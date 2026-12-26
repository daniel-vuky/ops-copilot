package httpapi_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	oauthhttp "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/httpapi"
)

// A registration answers 201 with the client's metadata (RFC 7591
// §3.2.1, ADR 0011 §9): a public client gets no secret, a confidential one
// its secret once, of which only the hash is stored.
func TestRegisterEndpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		name, body, method string
		secret             bool
	}{
		{"public", `{"redirect_uris":["` + loopbackCB + `"],"client_name":"Claude Code",` +
			`"token_endpoint_auth_method":"none","logo_uri":"https://x.example.test/l.png"}`, "none", false},
		{"default method", `{"redirect_uris":["` + remoteCB + `"]}`, "client_secret_basic", true},
		{"post", ` {"redirect_uris":["` + remoteCB + `"],"token_endpoint_auth_method":"client_secret_post",` +
			`"grant_types":["authorization_code"],"scope":"docs:read"} `, "client_secret_post", true},
	}
	for _, tt := range tests {
		resp := e.do(postJSON(registerPath, tt.body))
		if resp.Header.Get("Pragma") != "" {
			t.Errorf("%s: Pragma = %q, want none", tt.name, resp.Header.Get("Pragma"))
		}
		m := jsonOf(t, resp, http.StatusCreated)
		id, _ := m["client_id"].(string)
		secret, hasSecret := m["client_secret"].(string)
		if !auth.ValidToken(id) {
			t.Errorf("%s: client_id = %v", tt.name, m["client_id"])
		}
		if m["token_endpoint_auth_method"] != tt.method {
			t.Errorf("%s: token_endpoint_auth_method = %v, want %s", tt.name, m["token_endpoint_auth_method"], tt.method)
		}
		if m["client_id_issued_at"] != float64(testNow.Unix()) {
			t.Errorf("%s: client_id_issued_at = %v, want %d", tt.name, m["client_id_issued_at"], testNow.Unix())
		}
		if _, ok := m["logo_uri"]; ok {
			t.Errorf("%s: the answer echoes ignored metadata", tt.name)
		}
		c, found, err := e.store.ClientByID(t.Context(), id)
		if err != nil || !found {
			t.Fatalf("%s: ClientByID = %v, %v", tt.name, found, err)
		}
		if tt.secret {
			if !hasSecret || !auth.ValidToken(secret) || m["client_secret_expires_at"] != float64(0) {
				t.Errorf("%s: client_secret, expires_at = %v, %v; want a secret and 0",
					tt.name, m["client_secret"], m["client_secret_expires_at"])
			}
			if !bytes.Equal(c.SecretHash, auth.HashToken(secret)) {
				t.Errorf("%s: the stored hash is not the secret's", tt.name)
			}
		} else {
			if hasSecret || m["client_secret_expires_at"] != nil {
				t.Errorf("%s: a public client got %v, %v", tt.name, m["client_secret"], m["client_secret_expires_at"])
			}
			if c.SecretHash != nil || c.Name != clientName {
				t.Errorf("%s: stored hash, name = %x, %q", tt.name, c.SecretHash, c.Name)
			}
		}
	}
}

// A name of spaces only counts as no name: the answer leaves client_name
// out (ADR 0036 §4).
func TestRegisterEndpointBlankName(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	resp := e.do(postJSON(registerPath, `{"redirect_uris":["`+remoteCB+`"],"client_name":"  "}`))
	if name, ok := jsonOf(t, resp, http.StatusCreated)["client_name"]; ok {
		t.Errorf("client_name = %q, want none", name)
	}
}

// A refused registration answers its RFC 7591 §3.2.2 error with 400 and a
// fixed description, and stores nothing.
func TestRegisterEndpointErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const probe = "probe-value-7d1e"
	tests := []struct {
		name, body, code string
	}{
		{"empty body", ``, oauth.CodeInvalidClientMetadata},
		{"not JSON", `redirect_uris=` + probe, oauth.CodeInvalidClientMetadata},
		{"null", `null`, oauth.CodeInvalidClientMetadata},
		{"array", `[{"redirect_uris":["` + loopbackCB + `"]}]`, oauth.CodeInvalidClientMetadata},
		{"string", `"` + probe + `"`, oauth.CodeInvalidClientMetadata},
		{"truncated", `{"redirect_uris":["` + loopbackCB + `"]`, oauth.CodeInvalidClientMetadata},
		{"trailing data", `{"redirect_uris":["` + loopbackCB + `"]} {}`, oauth.CodeInvalidClientMetadata},
		{"wrong type", `{"redirect_uris":"` + loopbackCB + `"}`, oauth.CodeInvalidClientMetadata},
		{"name not a string", `{"redirect_uris":["` + loopbackCB + `"],"client_name":7}`, oauth.CodeInvalidClientMetadata},
		{"no redirect_uris", `{"client_name":"` + probe + `"}`, oauth.CodeInvalidRedirectURI},
		{"bad redirect", `{"redirect_uris":["http://` + probe + `.example.test/cb"]}`, oauth.CodeInvalidRedirectURI},
		{"bad scope", `{"redirect_uris":["` + loopbackCB + `"],"scope":"` + probe + `"}`, oauth.CodeInvalidClientMetadata},
		{"bad method", `{"redirect_uris":["` + loopbackCB + `"],"token_endpoint_auth_method":"private_key_jwt"}`,
			oauth.CodeInvalidClientMetadata},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Each case has its own address, within the limit of 10 an hour.
			req := postJSON(registerPath, tt.body)
			req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", i+1)
			resp := e.do(req)
			var body bytes.Buffer
			resp.Body = readBack(t, resp, &body)
			assertOAuthError(t, resp, http.StatusBadRequest, tt.code)
			if strings.Contains(body.String(), probe) {
				t.Errorf("the answer echoes the request: %s", body.String())
			}
		})
	}
	// Nothing was stored: the next registration is the first client.
	if n := countClients(t, e); n != 0 {
		t.Errorf("clients stored = %d, want 0", n)
	}
}

// POST /oauth/register allows 10 registrations an hour per client address,
// then answers 429 as JSON (ADR 0011 §16) with the hour as Retry-After (ADR
// 0037 decision 6).
func TestRegisterRateLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(o *oauthhttp.Options) { o.TrustedIPHeader = "X-Client-IP" })
	body := `{"redirect_uris":["` + loopbackCB + `"],"token_endpoint_auth_method":"none"}`
	from := func(ip string) *http.Request {
		req := postJSON(registerPath, body)
		req.Header.Set("X-Client-IP", ip)
		return req
	}
	for i := range 10 {
		resp := e.do(from("192.0.2.1"))
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("request %d: status = %d, want 201", i+1, resp.StatusCode)
		}
		assertRetryAfter(t, resp, "")
	}
	resp := e.do(from("192.0.2.1"))
	assertRetryAfter(t, resp, "3600")
	assertOAuthError(t, resp, http.StatusTooManyRequests, "too_many_requests")
	if n := countClients(t, e); n != 10 {
		t.Errorf("clients stored = %d, want 10", n)
	}
	// Another address has its own count.
	if resp := e.do(from("192.0.2.2")); resp.StatusCode != http.StatusCreated {
		t.Errorf("another address: status = %d, want 201", resp.StatusCode)
	}
	e.clock.Advance(59 * time.Minute)
	if resp := e.do(from("192.0.2.1")); resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("within the hour: status = %d, want 429", resp.StatusCode)
	}
	e.clock.Advance(time.Minute)
	if resp := e.do(from("192.0.2.1")); resp.StatusCode != http.StatusCreated {
		t.Errorf("next hour: status = %d, want 201", resp.StatusCode)
	}
}

// countClients returns how many clients are stored.
func countClients(t *testing.T, e *env) int {
	t.Helper()
	var n int
	if err := e.db.Reader().QueryRowContext(t.Context(), "SELECT count(*) FROM oauth_clients").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// readBack copies resp's body into buf and returns a reader of it, so a
// test can both decode and inspect the body.
func readBack(t *testing.T, resp *http.Response, buf *bytes.Buffer) io.ReadCloser {
	t.Helper()
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return io.NopCloser(bytes.NewReader(slices.Clone(buf.Bytes())))
}
