package google

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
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
	testCode     = "auth-code"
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
	tokenStatus int
	noIDToken   bool
	signer      *rsa.PrivateKey // signs the ID token; key when nil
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
	mux.Handle("/keys", inner)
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
	f.tokenForm = r.PostForm
	status, noID := f.tokenStatus, f.noIDToken
	signer := f.signer
	claims, err := json.Marshal(f.claims)
	f.mu.Unlock()
	if err != nil {
		http.Error(w, "claims", http.StatusInternalServerError)
		return
	}
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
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
		ClientSecret: config.NewSecret("client-secret-for-tests"),
		RedirectURL:  testRedirect,
		HTTPClient:   f.srv.Client(),
		Clock:        clk,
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
	form := f.tokenForm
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
}

func TestExchangeRefusesBadTokens(t *testing.T) {
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tests := []struct {
		name   string
		change func(f *fakeOIDC)
		nonce  string
	}{
		{"wrong audience", func(f *fakeOIDC) { f.claims["aud"] = "someone-else.apps.example.test" }, testNonce},
		{"wrong nonce", func(*fakeOIDC) {}, "another-nonce"},
		{"missing nonce", func(f *fakeOIDC) { delete(f.claims, "nonce") }, testNonce},
		{"empty expected nonce", func(f *fakeOIDC) { f.claims["nonce"] = "" }, ""},
		{"expired", func(f *fakeOIDC) { f.claims["exp"] = testNow.Add(-time.Minute).Unix() }, testNonce},
		{"wrong issuer", func(f *fakeOIDC) { f.claims["iss"] = "https://issuer.example.test" }, testNonce},
		{"bad signature", func(f *fakeOIDC) { f.signer = other }, testNonce},
		{"no id_token", func(f *fakeOIDC) { f.noIDToken = true }, testNonce},
		{"no email", func(f *fakeOIDC) { delete(f.claims, "email") }, testNonce},
		{"token endpoint error", func(f *fakeOIDC) { f.tokenStatus = http.StatusBadRequest }, testNonce},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, _, p := setup(t)
			f.set(tc.change)
			if id, err := p.Exchange(t.Context(), testCode, testVerifier, tc.nonce); err == nil {
				t.Fatalf("Exchange succeeded with %+v, want an error", id)
			}
		})
	}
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
	if p.clock == nil {
		t.Error("default clock is nil")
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
