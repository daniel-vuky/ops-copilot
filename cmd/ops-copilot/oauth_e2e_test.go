package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// The values of the OAuth end-to-end tests. Only example domains appear
// here.
const (
	// oauthIssuer is e2eConfig's PUBLIC_URL, the issuer (ADR 0011 §18).
	oauthIssuer   = "https://ops.example.test"
	oauthResource = oauthIssuer + "/mcp"

	// loopbackRegistered is the public client's registered redirect;
	// loopbackSent is the one it sends, on another port (ADR 0011 §5.3).
	loopbackRegistered = "http://127.0.0.1:8080/callback"
	loopbackSent       = "http://127.0.0.1:53172/callback"
	remoteRedirect     = "https://agent.example.test/oauth/callback"

	// e2eDomain is allowlisted through ALLOWED_DOMAINS; e2eDomainPerson is
	// not listed in ALLOWED_EMAILS.
	e2eDomain       = "corp.example.com"
	e2eDomainPerson = "person@corp.example.com"

	formContentType = "application/x-www-form-urlencoded"
)

// oauthE2E is the binary's handler with the OAuth server mounted, on a TLS
// test server, with the fake Google provider. secrets collects every value
// the run sends or receives that must never reach the log.
type oauthE2E struct {
	t    *testing.T
	b    *browser
	idp  *fakeIDP
	svc  *oauth.Service
	logs *lockedBuffer

	mu      sync.Mutex
	secrets map[string]string
}

// startOAuthE2E serves newHTTPHandler with an OAuth service built as run
// builds it, on cfg, logging into the same buffer as the handler.
func startOAuthE2E(t *testing.T, cfg config.Config) *oauthE2E {
	t.Helper()
	db := openE2EDB(t)
	idp := newFakeIDP()
	logs := &lockedBuffer{}
	svc := newOAuthService(cfg, db, clock.System{}, logging.New(logs, slog.LevelDebug))
	b := startE2ELogged(t, httpDeps{Config: cfg, DB: db, Provider: idp, OAuth: svc}, logs)
	return &oauthE2E{t: t, b: b, idp: idp, svc: svc, logs: logs, secrets: map[string]string{}}
}

// secret records v under label as a value the log must not hold.
func (e *oauthE2E) secret(label, v string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.secrets[fmt.Sprintf("%s #%d", label, len(e.secrets))] = v
}

// newBrowser returns another browser, with no cookie, on the same server.
func (e *oauthE2E) newBrowser() *browser {
	return &browser{t: e.t, srv: e.b.srv, client: e.b.client, cookies: map[string]string{}}
}

// call sends method path as an OAuth client, without cookies, with body
// of contentType and Basic credentials when user is set. It is safe for
// concurrent use and reports failures as errors.
func (e *oauthE2E) call(method, path, contentType, body, user, pass string) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(e.t.Context(), method, e.b.srv.URL+path, strings.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	res, err := e.b.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	return res, b, err
}

// postForm posts form to path as an OAuth client, failing the test on a
// transport error.
func (e *oauthE2E) postForm(path string, form url.Values, user, pass string) (*http.Response, []byte) {
	e.t.Helper()
	res, body, err := e.call(http.MethodPost, path, formContentType, form.Encode(), user, pass)
	if err != nil {
		e.t.Fatalf("POST %s: %v", path, err)
	}
	return res, body
}

// getJSON fetches path and decodes its 200 JSON answer into v.
func (e *oauthE2E) getJSON(path string, v any) {
	e.t.Helper()
	res, body, err := e.call(http.MethodGet, path, "", "", "", "")
	if err != nil {
		e.t.Fatalf("GET %s: %v", path, err)
	}
	if res.StatusCode != http.StatusOK {
		e.t.Fatalf("GET %s: status %d, body %s; want 200", path, res.StatusCode, body)
	}
	if err := json.Unmarshal(body, v); err != nil {
		e.t.Fatalf("GET %s: body %s: %v", path, body, err)
	}
}

// registration is the JSON answer of POST /oauth/register.
type registration struct {
	ClientID              string `json:"client_id"`
	ClientSecret          string `json:"client_secret"`
	ClientSecretExpiresAt *int64 `json:"client_secret_expires_at"`
	TokenEndpointAuth     string `json:"token_endpoint_auth_method"`
}

// register registers a client through POST /oauth/register with the JSON
// metadata doc and checks the 201.
func (e *oauthE2E) register(doc string) registration {
	e.t.Helper()
	res, body, err := e.call(http.MethodPost, "/oauth/register", "application/json", doc, "", "")
	if err != nil {
		e.t.Fatalf("POST /oauth/register: %v", err)
	}
	if res.StatusCode != http.StatusCreated {
		e.t.Fatalf("POST /oauth/register: status %d, body %s; want 201", res.StatusCode, body)
	}
	var reg registration
	if err := json.Unmarshal(body, &reg); err != nil {
		e.t.Fatalf("POST /oauth/register: body %s: %v", body, err)
	}
	if reg.ClientID == "" {
		e.t.Fatalf("POST /oauth/register: no client_id in %s", body)
	}
	if reg.ClientSecret != "" {
		e.secret("client secret", reg.ClientSecret)
	}
	return reg
}

// grant is one authorization of the run: what the client sent and the
// code it got back.
type grant struct {
	clientID, redirect, verifier, state, code string
}

// newVerifier returns a fresh PKCE code verifier: 43 base64url characters.
func newVerifier(t *testing.T) string {
	t.Helper()
	v, err := auth.NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	return v
}

// challengeOf is the S256 code_challenge of verifier (RFC 7636 §4.2).
func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// consentTokens finds the hidden form tokens of the consent page: the
// sign-out form's, then the Allow/Deny form's.
var consentTokens = regexp.MustCompile(`action="(/oauth/signout|/oauth/consent)"[^>]*>\s*` +
	`<input type="hidden" name="request" value="([A-Za-z0-9_-]{43})">\s*` +
	`<input type="hidden" name="token" value="([A-Za-z0-9_-]{43})">`)

// authorize runs an authorization of clientID in b, from GET
// /oauth/authorize to the Allow answer, and returns the grant. Without a
// session in b, it follows the sign-in detour with whoever the fake
// provider signs in as (ADR 0011 §6). The request sends redirect, the
// resource and the scope.
func (e *oauthE2E) authorize(b *browser, clientID, redirect, wantName string) grant {
	e.t.Helper()
	t := e.t
	g := grant{clientID: clientID, redirect: redirect, verifier: newVerifier(t), state: "st-" + newVerifier(t)}
	e.secret("code verifier", g.verifier)
	e.secret("state", g.state)
	q := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {redirect},
		"response_type":         {"code"},
		"code_challenge":        {challengeOf(g.verifier)},
		"code_challenge_method": {"S256"},
		"state":                 {g.state},
		"resource":              {oauthResource},
		"scope":                 {oauth.ScopeDocsRead},
	}
	_, signedIn := b.cookies[sessionCookie]
	res, body := b.do(http.MethodGet, "/oauth/authorize?"+q.Encode(), nil)
	if res.StatusCode != http.StatusFound {
		t.Fatalf("authorize: status %d, body %s; want 302", res.StatusCode, body)
	}
	loc := res.Header.Get("Location")

	if !signedIn {
		id := requestOf(t, loc, "/oauth/consent/signin")
		e.secret("request id", id)
		// The detour starts a Google sign-in whose return target is the
		// consent page of the request.
		res, _ = b.do(http.MethodGet, loc, nil)
		if res.StatusCode != http.StatusFound {
			t.Fatalf("signin detour: status %d, want 302", res.StatusCode)
		}
		idpURL, err := url.Parse(res.Header.Get("Location"))
		if err != nil || !strings.HasPrefix(idpURL.String(), e2eIDPOrigin+"/authorize?") {
			t.Fatalf("signin detour: Location %q, want the provider", res.Header.Get("Location"))
		}
		idpState := idpURL.Query().Get("state")
		e.secret("provider state", idpState)
		e.secret("login cookie", b.cookies[loginCookie])
		res, _ = b.do(http.MethodGet, httpapi.GoogleCallbackPath+"?"+url.Values{
			"state": {idpState},
			"code":  {"code-" + idpState},
		}.Encode(), nil)
		if res.StatusCode != http.StatusFound {
			t.Fatalf("callback: status %d, want 302", res.StatusCode)
		}
		if b.cookies[sessionCookie] == "" {
			t.Fatal("callback: no session cookie: the sign-in was refused")
		}
		e.secret("session", b.cookies[sessionCookie])
		loc = res.Header.Get("Location")
		if got := requestOf(t, loc, "/oauth/consent"); got != id {
			t.Fatalf("callback: Location %q, want the consent page of the request", loc)
		}
	}
	id := requestOf(t, loc, "/oauth/consent")
	e.secret("request id", id)

	res, body = b.do(http.MethodGet, loc, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("consent page: status %d, body %s; want 200", res.StatusCode, body)
	}
	page := string(body)
	if !strings.Contains(page, wantName) {
		t.Errorf("consent page does not name the app %q", wantName)
	}
	u, _ := url.Parse(redirect)
	if !strings.Contains(page, u.Host) {
		t.Errorf("consent page does not show the redirect host %q", u.Host)
	}
	forms := map[string]string{}
	for _, m := range consentTokens.FindAllStringSubmatch(page, -1) {
		if m[2] != id {
			t.Fatalf("consent page: form %s holds another request id", m[1])
		}
		forms[m[1]] = m[3]
		e.secret("form token", m[3])
	}
	token, ok := forms["/oauth/consent"]
	if !ok || forms["/oauth/signout"] == "" {
		t.Fatalf("consent page: forms %v, want the consent and sign-out forms", forms)
	}

	res, body = b.doBody(http.MethodPost, "/oauth/consent", http.Header{"Content-Type": {formContentType}},
		strings.NewReader(url.Values{"request": {id}, "token": {token}, "decision": {"allow"}}.Encode()))
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("Allow: status %d, body %s; want 303", res.StatusCode, body)
	}
	back, err := url.Parse(res.Header.Get("Location"))
	if err != nil {
		t.Fatalf("Allow: Location: %v", err)
	}
	got := back.Query()
	if back.Scheme+"://"+back.Host+back.Path != redirect || got.Get("state") != g.state ||
		got.Get("iss") != oauthIssuer || len(got.Get("code")) != 43 {
		t.Fatalf("Allow: Location %q, want %s with a code, the state and iss %s", back.Redacted(), redirect, oauthIssuer)
	}
	g.code = got.Get("code")
	e.secret("code", g.code)
	return g
}

// requestOf returns the request id of location, which must be path with
// one well-formed request parameter.
func requestOf(t *testing.T, location, path string) string {
	t.Helper()
	u, err := url.Parse(location)
	if err != nil || u.Path != path || u.Host != "" {
		t.Fatalf("Location %q, want %s?request=<id>", location, path)
	}
	q := u.Query()
	if len(q) != 1 || !auth.ValidToken(q.Get("request")) {
		t.Fatalf("Location %q, want only a well-formed request id", location)
	}
	return q.Get("request")
}

// tokenAnswer is the JSON of a token response or error (RFC 6749 §5.1,
// §5.2).
type tokenAnswer struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
}

// decodeToken checks the headers of a token endpoint answer (ADR 0011 §15)
// and decodes it.
func decodeToken(res *http.Response, body []byte) (tokenAnswer, error) {
	var a tokenAnswer
	if cc, p := res.Header.Get("Cache-Control"), res.Header.Get("Pragma"); cc != "no-store" || p != "no-cache" {
		return a, fmt.Errorf("Cache-Control %q and Pragma %q, want no-store and no-cache", cc, p)
	}
	if err := json.Unmarshal(body, &a); err != nil {
		return a, fmt.Errorf("body %s: %w", body, err)
	}
	return a, nil
}

// wantTokens checks a 200 token response and returns it.
func (e *oauthE2E) wantTokens(what string, res *http.Response, body []byte) tokenAnswer {
	e.t.Helper()
	a, err := decodeToken(res, body)
	if err != nil {
		e.t.Fatalf("%s: %v", what, err)
	}
	if res.StatusCode != http.StatusOK {
		e.t.Fatalf("%s: status %d, error %q; want 200", what, res.StatusCode, a.Error)
	}
	if len(a.AccessToken) != 43 || len(a.RefreshToken) != 43 || a.AccessToken == a.RefreshToken ||
		a.TokenType != "Bearer" || a.Scope != oauth.ScopeDocsRead || a.ExpiresIn <= 0 || a.ExpiresIn > 3600 {
		e.t.Fatalf("%s: answer type %q, scope %q, expires_in %d, token lengths %d and %d; "+
			"want two distinct 43-character Bearer tokens for docs:read within an hour",
			what, a.TokenType, a.Scope, a.ExpiresIn, len(a.AccessToken), len(a.RefreshToken))
	}
	e.secret("access token", a.AccessToken)
	e.secret("refresh token", a.RefreshToken)
	return a
}

// wantTokenError checks a token endpoint refusal with status and code.
func (e *oauthE2E) wantTokenError(what string, res *http.Response, body []byte, status int, code string) {
	e.t.Helper()
	a, err := decodeToken(res, body)
	if err != nil {
		e.t.Fatalf("%s: %v", what, err)
	}
	if res.StatusCode != status || a.Error != code {
		e.t.Errorf("%s: status %d, error %q; want %d %s", what, res.StatusCode, a.Error, status, code)
	}
}

// exchangeForm is the code exchange of g (RFC 6749 §4.1.3, RFC 7636 §4.5).
func exchangeForm(g grant) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {g.code},
		"redirect_uri":  {g.redirect},
		"code_verifier": {g.verifier},
		"resource":      {oauthResource},
	}
}

// refreshForm is a refresh of token (RFC 6749 §6).
func refreshForm(token string) url.Values {
	return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}}
}

// with returns v with key set to value, for a public client's client_id or
// a client_secret_post secret.
func with(v url.Values, kv ...string) url.Values {
	out := url.Values{}
	for k, vs := range v {
		out[k] = vs
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out.Set(kv[i], kv[i+1])
	}
	return out
}

// TestOAuthEndToEnd runs the OAuth server of ADR 0011 through the binary's
// handler: discovery, registration, authorization with the sign-in detour,
// consent, code exchange, racing refreshes, revocation, a confidential
// client and a person admitted by domain. No code, token, secret, state,
// verifier, request id, cookie or email reaches the log.
func TestOAuthEndToEnd(t *testing.T) {
	cfg := e2eConfig()
	cfg.AllowedDomains = []string{e2eDomain}
	e := startOAuthE2E(t, cfg)
	e.idp.signInAs(auth.Identity{Email: e2eMember, EmailVerified: true, Name: "Member Example"})

	// Discovery (ADR 0011 §18).
	var server struct {
		Issuer                string   `json:"issuer"`
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		TokenEndpoint         string   `json:"token_endpoint"`
		RegistrationEndpoint  string   `json:"registration_endpoint"`
		RevocationEndpoint    string   `json:"revocation_endpoint"`
		ISSSupported          bool     `json:"authorization_response_iss_parameter_supported"`
		Challenges            []string `json:"code_challenge_methods_supported"`
	}
	e.getJSON("/.well-known/oauth-authorization-server", &server)
	if server.Issuer != oauthIssuer || server.AuthorizationEndpoint != oauthIssuer+"/oauth/authorize" ||
		server.TokenEndpoint != oauthIssuer+"/oauth/token" || server.RegistrationEndpoint != oauthIssuer+"/oauth/register" ||
		server.RevocationEndpoint != oauthIssuer+"/oauth/revoke" || !server.ISSSupported ||
		len(server.Challenges) != 1 || server.Challenges[0] != "S256" {
		t.Errorf("authorization server metadata = %+v, want the endpoints under %s, iss and S256", server, oauthIssuer)
	}
	var resource struct {
		Resource string   `json:"resource"`
		Servers  []string `json:"authorization_servers"`
	}
	e.getJSON("/.well-known/oauth-protected-resource/mcp", &resource)
	if resource.Resource != oauthResource || len(resource.Servers) != 1 || resource.Servers[0] != oauthIssuer {
		t.Errorf("protected resource metadata = %+v, want %s served by %s", resource, oauthResource, oauthIssuer)
	}

	// A public client with a loopback redirect, authorized from a browser
	// with no session: the authorization goes through the sign-in detour.
	pub := e.register(`{"redirect_uris":["` + loopbackRegistered + `"],"client_name":"Example CLI",` +
		`"token_endpoint_auth_method":"none"}`)
	if pub.ClientSecret != "" || pub.TokenEndpointAuth != "none" {
		t.Errorf("public registration: method %q, secret set %v; want none and no secret",
			pub.TokenEndpointAuth, pub.ClientSecret != "")
	}
	// Until its first code exchange, a wrong request of this client shows a
	// page; after it, the error goes back to the client (ADR 0034 §1).
	badScope := "/oauth/authorize?" + url.Values{
		"client_id": {pub.ClientID}, "redirect_uri": {loopbackSent}, "response_type": {"code"},
		"code_challenge": {challengeOf(newVerifier(t))}, "code_challenge_method": {"S256"}, "scope": {"admin"},
	}.Encode()
	res, _ := e.b.do(http.MethodGet, badScope, nil)
	if loc := res.Header.Get("Location"); res.StatusCode != http.StatusBadRequest || loc != "" {
		t.Errorf("wrong request before the first exchange: status %d, Location %q; want 400 and none", res.StatusCode, loc)
	}
	g := e.authorize(e.b, pub.ClientID, loopbackSent, "Example CLI")
	res, body := e.postForm("/oauth/token", with(exchangeForm(g), "client_id", pub.ClientID), "", "")
	first := e.wantTokens("exchange", res, body)
	res, _ = e.b.do(http.MethodGet, badScope, nil)
	wantBack := loopbackSent + "?" + url.Values{"error": {"invalid_scope"}, "iss": {oauthIssuer}}.Encode()
	if loc := res.Header.Get("Location"); res.StatusCode != http.StatusFound || loc != wantBack {
		t.Errorf("wrong request after the first exchange: status %d, Location %q; want 302 to %q", res.StatusCode, loc, wantBack)
	}

	// Two refreshes of the same token at once both succeed with the same
	// new pair (ADR 0011 §12).
	var wg sync.WaitGroup
	start := make(chan struct{})
	var answers [2]tokenAnswer
	var errs [2]error
	for i := range answers {
		wg.Go(func() {
			<-start
			res, body, err := e.call(http.MethodPost, "/oauth/token", formContentType,
				with(refreshForm(first.RefreshToken), "client_id", pub.ClientID).Encode(), "", "")
			if err != nil {
				errs[i] = err
				return
			}
			answers[i], errs[i] = decodeToken(res, body)
			if errs[i] == nil && res.StatusCode != http.StatusOK {
				errs[i] = fmt.Errorf("status %d, error %q", res.StatusCode, answers[i].Error)
			}
		})
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent refresh %d: %v", i, err)
		}
		e.secret("access token", answers[i].AccessToken)
		e.secret("refresh token", answers[i].RefreshToken)
	}
	if answers[0].AccessToken != answers[1].AccessToken || answers[0].RefreshToken != answers[1].RefreshToken {
		t.Error("the two concurrent refreshes got different pairs, want the same grace pair")
	}
	if answers[0].RefreshToken == first.RefreshToken || answers[0].AccessToken == first.AccessToken {
		t.Error("refresh returned the old pair")
	}
	second := answers[0]

	// Revocation ends the connection: neither refresh token works again.
	res, body = e.postForm("/oauth/revoke", url.Values{"token": {second.RefreshToken}, "client_id": {pub.ClientID}}, "", "")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("revoke: status %d, body %s; want 200", res.StatusCode, body)
	}
	res, body = e.postForm("/oauth/token", with(refreshForm(second.RefreshToken), "client_id", pub.ClientID), "", "")
	e.wantTokenError("refresh after revocation", res, body, http.StatusBadRequest, "invalid_grant")
	res, body = e.postForm("/oauth/token", with(refreshForm(first.RefreshToken), "client_id", pub.ClientID), "", "")
	e.wantTokenError("rotated refresh after revocation", res, body, http.StatusBadRequest, "invalid_grant")

	// A confidential client registered with client_secret_basic may
	// authenticate with client_secret_post (ADR 0011 §13), never with no
	// secret or a wrong one. The browser is signed in by now, so the
	// authorization goes straight to the consent page.
	conf := e.register(`{"redirect_uris":["` + remoteRedirect + `"],"client_name":"Example Agent",` +
		`"token_endpoint_auth_method":"client_secret_basic"}`)
	if len(conf.ClientSecret) != 43 || conf.ClientSecretExpiresAt == nil || *conf.ClientSecretExpiresAt != 0 ||
		conf.TokenEndpointAuth != "client_secret_basic" {
		t.Fatalf("confidential registration: method %q, secret length %d, expires %v; "+
			"want client_secret_basic, a 43-character secret and client_secret_expires_at 0",
			conf.TokenEndpointAuth, len(conf.ClientSecret), conf.ClientSecretExpiresAt)
	}
	cg := e.authorize(e.b, conf.ClientID, remoteRedirect, "Example Agent")
	res, body = e.postForm("/oauth/token", with(exchangeForm(cg), "client_id", conf.ClientID), "", "")
	e.wantTokenError("confidential exchange without a secret", res, body, http.StatusUnauthorized, "invalid_client")
	wrong := newVerifier(t)
	e.secret("wrong client secret", wrong)
	res, body = e.postForm("/oauth/token",
		with(exchangeForm(cg), "client_id", conf.ClientID, "client_secret", wrong), "", "")
	e.wantTokenError("confidential exchange with a wrong secret", res, body, http.StatusUnauthorized, "invalid_client")
	res, body = e.postForm("/oauth/token",
		with(exchangeForm(cg), "client_id", conf.ClientID, "client_secret", conf.ClientSecret), "", "")
	confTokens := e.wantTokens("confidential exchange with client_secret_post", res, body)
	// The Authorization header SetBasicAuth sends (RFC 7617 §2).
	e.secret("basic authorization",
		base64.StdEncoding.EncodeToString([]byte(conf.ClientID+":"+conf.ClientSecret)))
	res, body = e.postForm("/oauth/token", refreshForm(confTokens.RefreshToken), conf.ClientID, conf.ClientSecret)
	e.wantTokens("confidential refresh with client_secret_basic", res, body)

	// A person admitted only through ALLOWED_DOMAINS, with the matching
	// hd, can authorize, exchange and refresh (ADR 0002 §1, §4).
	e.idp.signInAs(auth.Identity{
		Email: e2eDomainPerson, EmailVerified: true, HostedDomain: e2eDomain, Name: "Domain Person",
	})
	other := e.newBrowser()
	dom := e.register(`{"redirect_uris":["` + loopbackRegistered + `"],"token_endpoint_auth_method":"none"}`)
	dg := e.authorize(other, dom.ClientID, loopbackRegistered, "The app gave no name")
	res, body = e.postForm("/oauth/token", with(exchangeForm(dg), "client_id", dom.ClientID), "", "")
	domTokens := e.wantTokens("domain person's exchange", res, body)
	res, body = e.postForm("/oauth/token", with(refreshForm(domTokens.RefreshToken), "client_id", dom.ClientID), "", "")
	e.wantTokens("domain person's refresh", res, body)

	e.b.srv.Close() // waits for every handler, so the log is complete
	out := e.logs.String()
	e.secret("email", e2eMember)
	e.secret("email", e2eDomainPerson)
	e.secret("display name", "Member Example")
	e.secret("display name", "Domain Person")
	assertLogOmits(t, out, e.secrets)
	if !strings.Contains(out, `"path":"/oauth/token"`) {
		t.Errorf("the log has no request line for /oauth/token; the check above may have read an empty log: %s", out)
	}
}

// TestOAuthRoutesNoStore sends a request to each of the 12 routes of ADR
// 0011 §2 through the binary's handler, with an Origin header, including
// the 413 and 429 refusals and a method the route does not serve: every
// answer carries Cache-Control: no-store and no Access-Control-* header
// (ADR 0011 §2, §18).
func TestOAuthRoutesNoStore(t *testing.T) {
	e := startOAuthE2E(t, e2eConfig())
	unknownID := strings.Repeat("A", 43)

	// A pending request, for the consent page and the sign-in detour.
	name, method := "Example CLI", string(oauth.AuthNone)
	reg, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{
		RedirectURIs: []string{loopbackRegistered}, ClientName: &name, TokenEndpointAuthMethod: &method,
	})
	if rerr != nil {
		t.Fatalf("Register: %+v", rerr)
	}
	authorizeQuery := url.Values{
		"client_id": {reg.ClientID}, "redirect_uri": {loopbackRegistered}, "response_type": {"code"},
		"code_challenge": {challengeOf(newVerifier(t))}, "code_challenge_method": {"S256"}, "state": {"s"},
	}.Encode()
	res, _ := e.b.do(http.MethodGet, "/oauth/authorize?"+authorizeQuery, nil)
	pending := requestOf(t, res.Header.Get("Location"), "/oauth/consent/signin")

	registerDoc := `{"redirect_uris":["` + loopbackRegistered + `"],"token_endpoint_auth_method":"none"}`
	unknownClient := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {unknownID},
		"client_id": {"unknown"}}.Encode()
	// The rows run in order on one server, and each limited route has one
	// per-IP limiter shared by all its rows (ADR 0011 §16): a route's 429
	// row must stay its last row, or the rows after it would be refused.
	cases := []struct {
		name, method, target, contentType, body string
		// until429 repeats the request, at most this many times, until it
		// answers 429; 0 sends it once.
		until429 int
		want     int
	}{
		{"server metadata", http.MethodGet, "/.well-known/oauth-authorization-server", "", "", 0, http.StatusOK},
		{"resource metadata", http.MethodGet, "/.well-known/oauth-protected-resource", "", "", 0, http.StatusOK},
		{"mcp resource metadata", http.MethodGet, "/.well-known/oauth-protected-resource/mcp", "", "", 0, http.StatusOK},
		{"server metadata POST", http.MethodPost, "/.well-known/oauth-authorization-server", "", "", 0,
			http.StatusMethodNotAllowed},
		{"register", http.MethodPost, "/oauth/register", "application/json", registerDoc, 0, http.StatusCreated},
		{"register 429", http.MethodPost, "/oauth/register", "application/json", registerDoc, 11,
			http.StatusTooManyRequests},
		{"authorize unknown app", http.MethodGet, "/oauth/authorize?client_id=unknown", "", "", 0, http.StatusBadRequest},
		{"authorize pending", http.MethodGet, "/oauth/authorize?" + authorizeQuery, "", "", 0, http.StatusFound},
		{"authorize 429", http.MethodGet, "/oauth/authorize?client_id=unknown", "", "", 31, http.StatusTooManyRequests},
		{"consent page", http.MethodGet, "/oauth/consent?request=" + pending, "", "", 0, http.StatusOK},
		{"consent page expired", http.MethodGet, "/oauth/consent?request=" + unknownID, "", "", 0, http.StatusBadRequest},
		{"signin detour", http.MethodGet, "/oauth/consent/signin?request=" + pending, "", "", 0, http.StatusFound},
		{"signin detour expired", http.MethodGet, "/oauth/consent/signin?request=" + unknownID, "", "", 0,
			http.StatusBadRequest},
		{"consent form", http.MethodPost, "/oauth/consent", formContentType, "request=" + pending, 0,
			http.StatusBadRequest},
		{"consent form too large", http.MethodPost, "/oauth/consent", formContentType,
			"request=" + strings.Repeat("A", 17<<10), 0, http.StatusRequestEntityTooLarge},
		{"signout form", http.MethodPost, "/oauth/signout", formContentType, "request=" + pending, 0,
			http.StatusBadRequest},
		{"token", http.MethodPost, "/oauth/token", formContentType, unknownClient, 0, http.StatusUnauthorized},
		{"token too large", http.MethodPost, "/oauth/token", formContentType, strings.Repeat("A", 17<<10), 0,
			http.StatusRequestEntityTooLarge},
		{"token preflight", http.MethodOptions, "/oauth/token", "", "", 0, http.StatusMethodNotAllowed},
		{"token 429", http.MethodPost, "/oauth/token", formContentType, unknownClient, 61, http.StatusTooManyRequests},
		{"revoke", http.MethodPost, "/oauth/revoke", formContentType, "token=x&client_id=unknown", 0,
			http.StatusUnauthorized},
		{"revoke 429", http.MethodPost, "/oauth/revoke", formContentType, "token=x&client_id=unknown", 61,
			http.StatusTooManyRequests},
		{"consent stylesheet", http.MethodGet, "/oauth/assets/consent.css", "", "", 0, http.StatusOK},
		{"consent stylesheet HEAD", http.MethodHead, "/oauth/assets/consent.css", "", "", 0, http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tries := max(tc.until429, 1)
			status := 0
			for i := range tries {
				req, err := http.NewRequestWithContext(t.Context(), tc.method, e.b.srv.URL+tc.target,
					strings.NewReader(tc.body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Origin", "https://elsewhere.example.test")
				req.Header.Set("Access-Control-Request-Method", http.MethodPost)
				if tc.contentType != "" {
					req.Header.Set("Content-Type", tc.contentType)
				}
				res, err := e.b.client.Do(req)
				if err != nil {
					t.Fatalf("request %d: %v", i, err)
				}
				_, _ = io.Copy(io.Discard, res.Body)
				_ = res.Body.Close()
				status = res.StatusCode
				if got := res.Header.Get("Cache-Control"); got != "no-store" {
					t.Errorf("request %d (status %d): Cache-Control %q, want no-store", i, status, got)
				}
				for k := range res.Header {
					if strings.HasPrefix(k, "Access-Control-") {
						t.Errorf("request %d (status %d): CORS header %s", i, status, k)
					}
				}
				if tc.until429 > 0 && status == http.StatusTooManyRequests {
					break
				}
			}
			if status != tc.want {
				t.Errorf("status %d after up to %d requests, want %d", status, tries, tc.want)
			}
		})
	}
}

// TestRunServesOAuth checks the wiring in run: the oauth.cleanup kind is
// registered before the scheduler's Recover (ADR 0006 §5, ADR 0011 §10),
// so a cleanup job a previous run left running is requeued without the
// "unregistered kinds" warning, and the binary serves the OAuth metadata
// with PUBLIC_URL as the issuer (ADR 0011 §18).
func TestRunServesOAuth(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()

	ctx := context.Background()
	db, err := sqlite.Open(ctx, sqlite.Options{Dir: dataDir})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	st := sqlite.NewJobStore(db)
	now := time.Now()
	period := now.Truncate(time.Hour)
	err = db.Write(ctx, func(ctx context.Context) error {
		id, inserted, err := st.Insert(ctx, jobs.NewJob{Kind: oauth.KindCleanup, RunAfter: now, PeriodAt: &period, Now: now})
		if err != nil {
			return err
		}
		if !inserted {
			return errors.New("job not inserted")
		}
		changed, err := st.MarkRunning(ctx, id, now)
		if err != nil {
			return err
		}
		if !changed {
			return errors.New("job not marked running")
		}
		return nil
	})
	if cerr := db.Close(); cerr != nil && err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatalf("seed running cleanup job: %v", err)
	}

	addr := freeAddr(t)
	env := envOf(map[string]string{
		"PUBLIC_URL":           oauthIssuer,
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       e2eAdmin,
		"LISTEN_ADDR":          addr,
		"DATA_DIR":             dataDir,
	})
	var issuer string
	var status int
	code, stdout, stderr := serveUntilHealthyThen(t, env, func(c *http.Client) {
		res, err := c.Get("http://" + addr + "/.well-known/oauth-authorization-server")
		if err != nil {
			t.Errorf("GET metadata: %v", err)
			return
		}
		defer func() { _ = res.Body.Close() }()
		status = res.StatusCode
		var doc struct {
			Issuer string `json:"issuer"`
		}
		if err := json.NewDecoder(res.Body).Decode(&doc); err != nil {
			t.Errorf("GET metadata: %v", err)
		}
		issuer = doc.Issuer
	})
	if code != 0 {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if status != http.StatusOK || issuer != oauthIssuer {
		t.Errorf("GET /.well-known/oauth-authorization-server: status %d, issuer %q; want 200 and %s",
			status, issuer, oauthIssuer)
	}
	lines := jsonLines(t, stdout)
	if l, ok := findLine(lines, "jobs requeued"); !ok || l["count"] != float64(1) {
		t.Errorf("jobs requeued line = %v, want count 1; stdout %q", l, stdout.String())
	}
	if w, ok := findLine(lines, "queued jobs of unregistered kinds"); ok {
		t.Errorf("run warned about unregistered kinds %v: oauth.cleanup must be registered before Recover", w["kinds"])
	}
}

// TestOAuthRoutesNotMountedWithoutService checks that newHTTPHandler with
// no OAuth service, as in the /api body tests, mounts no OAuth route: the
// metadata and /oauth/* paths answer the router's JSON 404.
func TestOAuthRoutesNotMountedWithoutService(t *testing.T) {
	b, _ := startE2E(t, e2eConfig(), openE2EDB(t), newFakeIDP())
	for _, path := range []string{"/.well-known/oauth-authorization-server", "/oauth/authorize"} {
		t.Run(path, func(t *testing.T) {
			sub := *b // fails through the sub-test's t
			sub.t = t
			res, body := sub.do(http.MethodGet, path, nil)
			if res.StatusCode != http.StatusNotFound {
				t.Errorf("GET %s without OAuth: status %d, body %s; want 404", path, res.StatusCode, body)
			}
		})
	}
}
