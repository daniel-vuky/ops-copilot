package httpapi_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// Paths of the JSON routes (ADR 0011 §2).
const (
	asMetadataPath    = "/.well-known/oauth-authorization-server"
	prMetadataPath    = "/.well-known/oauth-protected-resource"
	prMetadataMCPPath = "/.well-known/oauth-protected-resource/mcp"
	registerPath      = "/oauth/register"
	tokenPath         = "/oauth/token" //nolint:gosec // G101: a route path, not a credential
	revokePath        = "/oauth/revoke"
)

// testVerifier is a code_verifier of 43 to 128 unreserved characters (RFC
// 7636 §4.1); testVerifierChallenge is its S256 challenge.
const testVerifier = "verifier-0123456789-abcdefghijklmnopqrstuvwxyz~._"

var testVerifierChallenge = func() string {
	sum := sha256.Sum256([]byte(testVerifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}()

// postJSON builds a JSON POST of body to target.
func postJSON(target, body string) *http.Request {
	req := newRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

// jsonOf fails unless resp is JSON with status, and returns its body as an
// object.
func jsonOf(t *testing.T, resp *http.Response, status int) map[string]any {
	t.Helper()
	if resp.StatusCode != status {
		t.Errorf("status = %d, want %d", resp.StatusCode, status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	assertNoStore(t, resp)
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatalf("decode JSON body: %v", err)
	}
	return m
}

// assertOAuthError fails unless resp is the JSON error body of RFC 6749
// §5.2 or RFC 7591 §3.2.2, with exactly error and a non-empty
// error_description, and status and code.
func assertOAuthError(t *testing.T, resp *http.Response, status int, code string) {
	t.Helper()
	m := jsonOf(t, resp, status)
	if m["error"] != code {
		t.Errorf("error = %v, want %q", m["error"], code)
	}
	if d, _ := m["error_description"].(string); d == "" {
		t.Errorf("error_description = %v, want a fixed text", m["error_description"])
	}
	if keys := sortedKeys(m); !slices.Equal(keys, []string{"error", "error_description"}) {
		t.Errorf("body members = %v, want error and error_description only", keys)
	}
}

// assertRetryAfter fails unless resp carries Retry-After: want, or no
// Retry-After when want is "" (ADR 0037 decision 6).
func assertRetryAfter(t *testing.T, resp *http.Response, want string) {
	t.Helper()
	if got := resp.Header.Get("Retry-After"); got != want {
		t.Errorf("status %d: Retry-After = %q, want %q", resp.StatusCode, got, want)
	}
}

// assertNoCache fails unless resp carries Pragma: no-cache (RFC 6749 §5.1,
// ADR 0011 §15).
func assertNoCache(t *testing.T, resp *http.Response) {
	t.Helper()
	if got := resp.Header.Get("Pragma"); got != "no-cache" {
		t.Errorf("Pragma = %q, want no-cache", got)
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// registered is a client registered through POST /oauth/register.
type registered struct {
	id, secret string
}

// registerHTTP registers a client with redirect loopbackCB and the auth
// method method ("" leaves token_endpoint_auth_method out) through POST
// /oauth/register, and returns its id and secret.
func (e *env) registerHTTP(method string) registered {
	e.t.Helper()
	meta := map[string]any{"redirect_uris": []string{loopbackCB}, "client_name": clientName}
	if method != "" {
		meta["token_endpoint_auth_method"] = method
	}
	body, err := json.Marshal(meta)
	if err != nil {
		e.t.Fatal(err)
	}
	m := jsonOf(e.t, e.do(postJSON(registerPath, string(body))), http.StatusCreated)
	id, _ := m["client_id"].(string)
	secret, _ := m["client_secret"].(string)
	if !auth.ValidToken(id) {
		e.t.Fatalf("client_id = %q, want a 43-character id", id)
	}
	return registered{id: id, secret: secret}
}

// codeFor runs an authorization for clientID through GET /oauth/authorize
// and Allow on the consent page, in a browser signed in as memberEmail,
// and returns the code sent to loopbackCB. The challenge is
// testVerifierChallenge.
func (e *env) codeFor(clientID string) string {
	e.t.Helper()
	session := e.session(memberEmail)
	q := authorizeQuery(clientID, loopbackCB)
	q.Set("code_challenge", testVerifierChallenge)
	resp := e.do(get(authorizePath+"?"+q.Encode(), sessionC(session)))
	if resp.StatusCode != http.StatusFound {
		e.t.Fatalf("authorize status = %d, want 302", resp.StatusCode)
	}
	id := requestIDOf(e.t, resp.Header.Get("Location"), consentPath)
	resp = e.do(post(consentPath, consentForm(session, id, "allow"), sessionC(session)))
	if resp.StatusCode != http.StatusSeeOther {
		e.t.Fatalf("allow status = %d, want 303", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		e.t.Fatal(err)
	}
	code := loc.Query().Get("code")
	if !auth.ValidToken(code) {
		e.t.Fatalf("allow Location = %q, want a code", loc)
	}
	return code
}

// exchangeForm is the authorization_code exchange of code by clientID
// ("" leaves client_id out).
func exchangeForm(clientID, code string) url.Values {
	f := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {loopbackCB},
		"code_verifier": {testVerifier},
	}
	if clientID != "" {
		f.Set("client_id", clientID)
	}
	return f
}

// basicHeader is the Authorization value of client_secret_basic: id and
// secret form-encoded, joined by a colon, in base64 (RFC 6749 §2.3.1).
func basicHeader(id, secret string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id)+":"+url.QueryEscape(secret)))
}

// postForm builds a form POST of the raw body to target, with an
// Authorization header when authz is not "".
func postForm(target, body, authz string) *http.Request {
	req := newRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	return req
}

// tokens is a successful token answer.
type tokens struct {
	access, refresh string
}

// assertTokens fails unless resp is a successful token answer (RFC 6749
// §5.1, ADR 0011 §15), and returns its tokens.
func assertTokens(t *testing.T, resp *http.Response) tokens {
	t.Helper()
	assertNoCache(t, resp)
	m := jsonOf(t, resp, http.StatusOK)
	got := tokens{}
	got.access, _ = m["access_token"].(string)
	got.refresh, _ = m["refresh_token"].(string)
	if !auth.ValidToken(got.access) || !auth.ValidToken(got.refresh) {
		t.Errorf("access_token, refresh_token = %v, %v; want 43-character tokens", m["access_token"], m["refresh_token"])
	}
	if m["token_type"] != "Bearer" || m["scope"] != "docs:read" || m["expires_in"] != float64(3600) {
		t.Errorf("token_type, scope, expires_in = %v, %v, %v; want Bearer, docs:read, 3600",
			m["token_type"], m["scope"], m["expires_in"])
	}
	return got
}
