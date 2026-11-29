package google

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/coreos/go-oidc/v3/oidc/oidctest"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// testNow is the fake clock's start, on a whole second like JWT times.
var testNow = time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC)

const (
	testClientID = "client-123.apps.example.test"
	testKeyID    = "test-key"
	testRedirect = "https://ops.example.com/oauth/google/callback"
	testVerifier = "verifier-0123456789abcdefghijklmnopqrstuvwxyzABC"
	testNonce    = "nonce-value"
	testCode     = "auth-code-4f9a7c"
	testSecret   = "client-secret-for-tests"
	// bodyDetail is in the token endpoint's error body and must never be
	// logged or returned.
	bodyDetail = "body-detail-text"
)

// fakeClock is a clock.Clock that tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeOIDC is an OpenID provider on a TLS test server: discovery and JWKS
// from oidctest, plus a token endpoint that returns an RS256 ID token built
// from claims.
type fakeOIDC struct {
	srv *httptest.Server
	key *rsa.PrivateKey

	mu          sync.Mutex
	discoveries int
	failDisc    bool
	gate        chan struct{} // when set, discovery waits for it to close
	claims      map[string]any
	tokenForm   url.Values
	tokenAuthz  string
	tokenCalls  int
	tokenStatus int
	tokenGate   chan struct{} // when set, the token endpoint waits for it
	keysGate    chan struct{} // when set, the JWKS endpoint waits for it
	noIDToken   bool
	signer      *rsa.PrivateKey // signs the ID token; key when nil

	logs bytes.Buffer // the provider's log output
}

func newFakeOIDC(t *testing.T) *fakeOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	f := &fakeOIDC{key: key}
	inner := &oidctest.Server{PublicKeys: []oidctest.PublicKey{{
		PublicKey: key.Public(),
		KeyID:     testKeyID,
		Algorithm: oidc.RS256,
	}}}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.discoveries++
		fail, gate := f.failDisc, f.gate
		f.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		if fail {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		inner.ServeHTTP(w, r)
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		gate := f.keysGate
		f.mu.Unlock()
		if gate != nil {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
		}
		inner.ServeHTTP(w, r)
	})
	mux.HandleFunc("/token", f.serveToken)
	f.srv = httptest.NewTLSServer(mux)
	t.Cleanup(f.srv.Close)
	inner.SetIssuer(f.srv.URL)
	f.claims = map[string]any{
		"iss":            f.srv.URL,
		"aud":            testClientID,
		"sub":            "1234567890",
		"iat":            testNow.Unix(),
		"exp":            testNow.Add(time.Hour).Unix(),
		"nonce":          testNonce,
		"email":          "Ada@Example.com",
		"email_verified": true,
		"hd":             "example.com",
		"name":           "Ada Lovelace",
	}
	return f
}

func (f *fakeOIDC) serveToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.tokenCalls++
	f.tokenForm = r.PostForm
	f.tokenAuthz = r.Header.Get("Authorization")
	status, noID, gate := f.tokenStatus, f.noIDToken, f.tokenGate
	signer := f.signer
	claims, err := json.Marshal(f.claims)
	f.mu.Unlock()
	if err != nil {
		http.Error(w, "claims", http.StatusInternalServerError)
		return
	}
	if gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
	}
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"` + bodyDetail + `"}`))
		return
	}
	if signer == nil {
		signer = f.key
	}
	body := map[string]any{
		"access_token": "access",
		"token_type":   "Bearer",
		"expires_in":   3600,
	}
	if !noID {
		body["id_token"] = oidctest.SignIDToken(signer, testKeyID, oidc.RS256, string(claims))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeOIDC) set(fn func(f *fakeOIDC)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeOIDC) discoveryCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.discoveries
}

func newTestProvider(f *fakeOIDC, clk *fakeClock) *Provider {
	return New(Config{
		Issuer:       f.srv.URL,
		ClientID:     testClientID,
		ClientSecret: config.NewSecret(testSecret),
		RedirectURL:  testRedirect,
		HTTPClient:   f.srv.Client(),
		Clock:        clk,
		Logger:       slog.New(slog.NewTextHandler(&f.logs, nil)),
	})
}

func setup(t *testing.T) (*fakeOIDC, *fakeClock, *Provider) {
	t.Helper()
	f := newFakeOIDC(t)
	clk := &fakeClock{now: testNow}
	return f, clk, newTestProvider(f, clk)
}

func TestExchangeGoodToken(t *testing.T) {
	f, _, p := setup(t)
	id, err := p.Exchange(t.Context(), testCode, testVerifier, testNonce)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if id.Email != "Ada@Example.com" || !id.EmailVerified || id.HostedDomain != "example.com" || id.Name != "Ada Lovelace" {
		t.Errorf("Identity = %+v", id)
	}
	f.mu.Lock()
	form, authz := f.tokenForm, f.tokenAuthz
	f.mu.Unlock()
	if got := form.Get("code_verifier"); got != testVerifier {
		t.Errorf("code_verifier = %q, want %q", got, testVerifier)
	}
	if got := form.Get("code"); got != testCode {
		t.Errorf("code = %q, want %q", got, testCode)
	}
	if got := form.Get("redirect_uri"); got != testRedirect {
		t.Errorf("redirect_uri = %q, want %q", got, testRedirect)
	}
	if got := form.Get("grant_type"); got != "authorization_code" {
		t.Errorf("grant_type = %q", got)
	}
	if form.Get("client_id") != testClientID || form.Get("client_secret") != testSecret {
		t.Errorf("client credentials not in the form body: %v", form)
	}
	if authz != "" {
		t.Error("token request carries an Authorization header, want credentials in params")
	}
	if logs := f.logs.String(); logs != "" {
		t.Errorf("successful exchange logged %q", logs)
	}
}

// assertClean fails if text carries a secret the adapter must never log
// or return.
func assertClean(t *testing.T, what, text string) {
	t.Helper()
	for _, bad := range []string{testCode, testVerifier, testSecret, bodyDetail, "eyJ", "access"} {
		if strings.Contains(text, bad) {
			t.Errorf("%s contains %q: %s", what, bad, text)
		}
	}
}

func TestExchangeRefusesBadTokens(t *testing.T) {
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tests := []struct {
		name     string
		change   func(f *fakeOIDC)
		nonce    string
		category string
	}{
		{"wrong audience", func(f *fakeOIDC) { f.claims["aud"] = "someone-else.apps.example.test" }, testNonce, "id_token_invalid"},
		{"wrong nonce", func(*fakeOIDC) {}, "another-nonce", "nonce_mismatch"},
		{"missing nonce", func(f *fakeOIDC) { delete(f.claims, "nonce") }, testNonce, "nonce_mismatch"},
		{"empty expected nonce", func(f *fakeOIDC) { f.claims["nonce"] = "" }, "", "nonce_mismatch"},
		{"expired", func(f *fakeOIDC) { f.claims["exp"] = testNow.Add(-time.Minute).Unix() }, testNonce, "id_token_invalid"},
		{"wrong issuer", func(f *fakeOIDC) { f.claims["iss"] = "https://issuer.example.test" }, testNonce, "id_token_invalid"},
		{"bad signature", func(f *fakeOIDC) { f.signer = other }, testNonce, "id_token_invalid"},
		{"no id_token", func(f *fakeOIDC) { f.noIDToken = true }, testNonce, "id_token_invalid"},
		{"no email", func(f *fakeOIDC) { delete(f.claims, "email") }, testNonce, "missing_email"},
		{"token endpoint error", func(f *fakeOIDC) { f.tokenStatus = http.StatusBadRequest }, testNonce, "token_endpoint"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, _, p := setup(t)
			f.set(tc.change)
			id, err := p.Exchange(t.Context(), testCode, testVerifier, tc.nonce)
			if err == nil {
				t.Fatalf("Exchange succeeded with %+v, want an error", id)
			}
			assertClean(t, "error", err.Error())
			logs := f.logs.String()
			if strings.Count(logs, "\n") != 1 || !strings.Contains(logs, `msg="google sign-in exchange failed"`) {
				t.Errorf("logs = %q, want one exchange-failed line", logs)
			}
			if !strings.Contains(logs, "category="+tc.category) {
				t.Errorf("logs = %q, want category=%s", logs, tc.category)
			}
			if !strings.Contains(logs, "level=WARN") {
				t.Errorf("logs = %q, want level=WARN", logs)
			}
			assertClean(t, "log", logs)
		})
	}
}

func TestExchangeTokenEndpointErrorLogsStatusAndCode(t *testing.T) {
	f, _, p := setup(t)
	f.set(func(f *fakeOIDC) { f.tokenStatus = http.StatusBadRequest })
	if _, err := p.Exchange(t.Context(), testCode, testVerifier, testNonce); err == nil {
		t.Fatal("Exchange succeeded, want an error")
	}
	f.mu.Lock()
	calls := f.tokenCalls
	f.mu.Unlock()
	if calls != 1 {
		t.Errorf("token requests = %d, want 1", calls)
	}
	logs := f.logs.String()
	for _, want := range []string{"category=token_endpoint", "status=400", "oauth_error=invalid_grant"} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs = %q, want %q", logs, want)
		}
	}
	assertClean(t, "log", logs)
}

func TestExchangeTimeout(t *testing.T) {
	f, _, p := setup(t)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	// Discover first, so the deadline below hits the token request.
	if _, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier); err != nil {
		t.Fatalf("AuthCodeURL: %v", err)
	}
	f.set(func(f *fakeOIDC) { f.tokenGate = gate })
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := p.Exchange(ctx, testCode, testVerifier, testNonce)
	if err == nil {
		t.Fatal("Exchange succeeded while the token endpoint hangs")
	}
	assertClean(t, "error", err.Error())
	logs := f.logs.String()
	if !strings.Contains(logs, "category=timeout") {
		t.Errorf("logs = %q, want category=timeout", logs)
	}
	assertClean(t, "log", logs)
}

func TestExchangeEmailNotVerifiedIsNotAnError(t *testing.T) {
	f, _, p := setup(t)
	f.set(func(f *fakeOIDC) { f.claims["email_verified"] = false })
	id, err := p.Exchange(t.Context(), testCode, testVerifier, testNonce)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if id.EmailVerified {
		t.Error("EmailVerified = true, want false")
	}
}

func TestExchangeMissingHostedDomain(t *testing.T) {
	f, _, p := setup(t)
	f.set(func(f *fakeOIDC) { delete(f.claims, "hd") })
	id, err := p.Exchange(t.Context(), testCode, testVerifier, testNonce)
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if id.HostedDomain != "" {
		t.Errorf("HostedDomain = %q, want empty", id.HostedDomain)
	}
}

func TestAuthCodeURL(t *testing.T) {
	f, _, p := setup(t)
	raw, err := p.AuthCodeURL(t.Context(), "state-value", testNonce, testVerifier)
	if err != nil {
		t.Fatalf("AuthCodeURL: %v", err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse %q: %v", raw, err)
	}
	if got, want := u.Scheme+"://"+u.Host+u.Path, f.srv.URL+"/auth"; got != want {
		t.Errorf("endpoint = %q, want %q", got, want)
	}
	sum := sha256.Sum256([]byte(testVerifier))
	q := u.Query()
	want := map[string]string{
		"response_type":         "code",
		"client_id":             testClientID,
		"redirect_uri":          testRedirect,
		"state":                 "state-value",
		"nonce":                 testNonce,
		"code_challenge":        base64.RawURLEncoding.EncodeToString(sum[:]),
		"code_challenge_method": "S256",
		"prompt":                "select_account",
	}
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	scopes := strings.Fields(q.Get("scope"))
	for _, s := range []string{"openid", "email", "profile"} {
		if !contains(scopes, s) {
			t.Errorf("scope %q missing from %q", s, q.Get("scope"))
		}
	}
	if len(scopes) != 3 {
		t.Errorf("scopes = %q, want exactly openid email profile", scopes)
	}
	if q.Has("code_verifier") {
		t.Error("auth URL leaks the code_verifier")
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestConcurrentFirstCallsDiscoverOnce(t *testing.T) {
	f, _, p := setup(t)
	gate := make(chan struct{})
	f.set(func(f *fakeOIDC) { f.gate = gate })

	const n = 8
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			_, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier)
			errs <- err
		})
	}
	waitFor(t, func() bool { return f.discoveryCount() >= 1 })
	time.Sleep(50 * time.Millisecond) // let the other callers queue up
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("AuthCodeURL: %v", err)
		}
	}
	if got := f.discoveryCount(); got != 1 {
		t.Errorf("discovery requests = %d, want 1", got)
	}
	if _, err := p.Exchange(t.Context(), testCode, testVerifier, testNonce); err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if got := f.discoveryCount(); got != 1 {
		t.Errorf("discovery requests after Exchange = %d, want 1 (cached)", got)
	}
}

func TestExchangeJWKSDeadlineIsATimeout(t *testing.T) {
	f, _, p := setup(t)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	// Discover first; the keys are fetched only by Verify.
	if _, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier); err != nil {
		t.Fatalf("AuthCodeURL: %v", err)
	}
	f.set(func(f *fakeOIDC) { f.keysGate = gate })
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := p.Exchange(ctx, testCode, testVerifier, testNonce)
	if err == nil {
		t.Fatal("Exchange succeeded while the JWKS endpoint hangs")
	}
	assertClean(t, "error", err.Error())
	f.mu.Lock()
	calls := f.tokenCalls
	f.mu.Unlock()
	if calls != 1 {
		t.Fatalf("token requests = %d, want 1 (the deadline must hit the JWKS fetch)", calls)
	}
	logs := f.logs.String()
	if !strings.Contains(logs, "category=timeout") || !strings.Contains(logs, "level=WARN") {
		t.Errorf("logs = %q, want a warning with category=timeout", logs)
	}
	assertClean(t, "log", logs)
}

func TestOnlyNetworkFailuresConsultContext(t *testing.T) {
	f, _, p := setup(t)
	ctx := expiredContext(t)
	// A check that makes no request keeps its category whatever ctx says.
	_ = p.reject(ctx, failNonceMismatch, errors.New("nonce"))
	_ = p.reject(ctx, failMissingEmail, errors.New("email"))
	// A network step under a passed deadline is a timeout.
	_ = p.fail(ctx, failIDTokenInvalid, errors.New("verify"))
	logs := f.logs.String()
	for _, want := range []string{"category=nonce_mismatch", "category=missing_email", "category=timeout"} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs = %q, want %q", logs, want)
		}
	}
	if strings.Contains(logs, "category=id_token_invalid") {
		t.Errorf("logs = %q: a passed deadline on a network step must log timeout", logs)
	}
}

// expiredContext returns a context whose deadline has passed.
func expiredContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	t.Cleanup(cancel)
	return ctx
}

func TestExchangeCallerCancelIsNotAWarning(t *testing.T) {
	f, _, p := setup(t)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	if _, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier); err != nil {
		t.Fatalf("AuthCodeURL: %v", err)
	}
	f.set(func(f *fakeOIDC) { f.tokenGate = gate })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := p.Exchange(ctx, testCode, testVerifier, testNonce)
		done <- err
	}()
	waitFor(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.tokenCalls >= 1
	})
	cancel()
	err := <-done
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Exchange: err = %v, want context.Canceled", err)
	}
	assertClean(t, "error", err.Error())
	if logs := f.logs.String(); strings.Contains(logs, "level=WARN") {
		t.Errorf("a cancelled caller logged a warning: %q", logs)
	}
}

func TestExchangeCallerCancelLogsAtDebug(t *testing.T) {
	f, _, _ := setup(t)
	var buf bytes.Buffer
	p := New(Config{
		Issuer:       f.srv.URL,
		ClientID:     testClientID,
		ClientSecret: config.NewSecret(testSecret),
		RedirectURL:  testRedirect,
		HTTPClient:   f.srv.Client(),
		Clock:        &fakeClock{now: testNow},
		Logger:       slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.fail(ctx, failTokenEndpoint, context.Canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("fail: err = %v, want context.Canceled", err)
	}
	logs := buf.String()
	if !strings.Contains(logs, "level=DEBUG") || !strings.Contains(logs, "category=cancelled") {
		t.Errorf("logs = %q, want one debug line with category=cancelled", logs)
	}
}

func TestDiscoveryFailureBacksOff(t *testing.T) {
	f, clk, p := setup(t)
	f.set(func(f *fakeOIDC) { f.failDisc = true })

	if _, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier); err == nil {
		t.Fatal("AuthCodeURL succeeded while discovery fails")
	}
	if got := f.discoveryCount(); got != 1 {
		t.Fatalf("discovery requests = %d, want 1", got)
	}

	f.set(func(f *fakeOIDC) { f.failDisc = false })
	clk.Advance(29 * time.Second)
	_, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier)
	if !errors.Is(err, errBackoff) {
		t.Fatalf("AuthCodeURL within 30 s: err = %v, want errBackoff", err)
	}
	if _, err := p.Exchange(t.Context(), testCode, testVerifier, testNonce); !errors.Is(err, errBackoff) {
		t.Fatalf("Exchange within 30 s: err = %v, want errBackoff", err)
	}
	if got := f.discoveryCount(); got != 1 {
		t.Fatalf("discovery requests within 30 s = %d, want 1", got)
	}

	clk.Advance(time.Second)
	if _, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier); err != nil {
		t.Fatalf("AuthCodeURL after 30 s: %v", err)
	}
	if got := f.discoveryCount(); got != 2 {
		t.Fatalf("discovery requests after 30 s = %d, want 2", got)
	}
}

func TestDiscoveryBackoffIgnoresClockSteppedBack(t *testing.T) {
	f, clk, p := setup(t)
	f.set(func(f *fakeOIDC) { f.failDisc = true })
	if _, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier); err == nil {
		t.Fatal("AuthCodeURL succeeded while discovery fails")
	}
	f.set(func(f *fakeOIDC) { f.failDisc = false })
	clk.Set(testNow.Add(-time.Hour))
	if _, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier); err != nil {
		t.Fatalf("AuthCodeURL after the clock stepped back: %v", err)
	}
	if got := f.discoveryCount(); got != 2 {
		t.Fatalf("discovery requests = %d, want 2", got)
	}
}

func TestDiscoverySurvivesCallerCancel(t *testing.T) {
	f, _, p := setup(t)
	gate := make(chan struct{})
	f.set(func(f *fakeOIDC) { f.gate = gate })

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := p.AuthCodeURL(ctx, "s", testNonce, testVerifier)
		done <- err
	}()
	waitFor(t, func() bool { return f.discoveryCount() >= 1 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller: err = %v, want context.Canceled", err)
	}
	close(gate)

	if _, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier); err != nil {
		t.Fatalf("AuthCodeURL after a caller cancelled: %v", err)
	}
	if got := f.discoveryCount(); got != 1 {
		t.Errorf("discovery requests = %d, want 1", got)
	}
}

func TestDiscoveryTimeout(t *testing.T) {
	f, _, p := setup(t)
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	f.set(func(f *fakeOIDC) { f.gate = gate })
	p.discoveryTimeout = 100 * time.Millisecond

	start := time.Now()
	if _, err := p.AuthCodeURL(t.Context(), "s", testNonce, testVerifier); err == nil {
		t.Fatal("AuthCodeURL succeeded while discovery hangs")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("discovery took %v, want the timeout", elapsed)
	}
}

func TestNewDefaults(t *testing.T) {
	p := New(Config{Issuer: GoogleIssuer, ClientID: testClientID})
	if p.client == nil || p.client.Timeout != 10*time.Second {
		t.Errorf("default client = %+v, want a 10 s timeout", p.client)
	}
	if p.client.CheckRedirect == nil {
		t.Fatal("default client follows redirects")
	}
	req := httptest.NewRequest(http.MethodPost, "https://example.test/token", nil)
	if err := p.client.CheckRedirect(req, []*http.Request{req}); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}
	if p.clock == nil {
		t.Error("default clock is nil")
	}
	if p.logger == nil {
		t.Error("default logger is nil")
	}
	if p.discoveryTimeout != 5*time.Second {
		t.Errorf("discoveryTimeout = %v, want 5 s", p.discoveryTimeout)
	}
	if GoogleIssuer != "https://accounts.google.com" {
		t.Errorf("GoogleIssuer = %q", GoogleIssuer)
	}
}

func TestNewKeepsGivenClient(t *testing.T) {
	c := &http.Client{Timeout: 3 * time.Second}
	if p := New(Config{Issuer: GoogleIssuer, HTTPClient: c}); p.client != c {
		t.Error("New replaced the given HTTP client")
	}
}

func TestDiscoveryNeverAtConstruction(t *testing.T) {
	f := newFakeOIDC(t)
	_ = newTestProvider(f, &fakeClock{now: testNow})
	if got := f.discoveryCount(); got != 0 {
		t.Errorf("discovery requests after New = %d, want 0", got)
	}
}

// waitFor polls cond for up to 5 s.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 5 s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
