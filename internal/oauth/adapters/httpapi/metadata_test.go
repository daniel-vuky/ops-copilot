package httpapi_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	oauthhttp "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/httpapi"
)

// The metadata documents hold exactly the members of ADR 0011 §18, with
// Cache-Control: no-store and no CORS header.
func TestMetadata(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	methods := []any{"none", "client_secret_post", "client_secret_basic"}
	server := map[string]any{
		"issuer":                                         testPublicURL,
		"authorization_endpoint":                         testPublicURL + "/oauth/authorize",
		"token_endpoint":                                 testPublicURL + "/oauth/token",
		"registration_endpoint":                          testPublicURL + "/oauth/register",
		"revocation_endpoint":                            testPublicURL + "/oauth/revoke",
		"response_types_supported":                       []any{"code"},
		"grant_types_supported":                          []any{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []any{"S256"},
		"scopes_supported":                               []any{"docs:read"},
		"token_endpoint_auth_methods_supported":          methods,
		"revocation_endpoint_auth_methods_supported":     methods,
		"authorization_response_iss_parameter_supported": true,
	}
	resource := map[string]any{
		"resource":                 testPublicURL + "/mcp",
		"authorization_servers":    []any{testPublicURL},
		"scopes_supported":         []any{"docs:read"},
		"bearer_methods_supported": []any{"header"},
	}

	for _, tt := range []struct {
		path string
		want map[string]any
	}{
		{asMetadataPath, server},
		{prMetadataPath, resource},
		{prMetadataMCPPath, resource},
	} {
		req := get(tt.path)
		req.Header.Set("Origin", "https://evil.example.test")
		resp := e.do(req)
		got := jsonOf(t, resp, http.StatusOK)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("GET %s = %v\nwant %v", tt.path, got, tt.want)
		}
		for k := range resp.Header {
			if strings.HasPrefix(k, "Access-Control-") {
				t.Errorf("GET %s: CORS header %s", tt.path, k)
			}
		}
	}
}

// Each JSON route answers only its method; any other, HEAD included, gets
// the JSON 405 with an Allow header and Cache-Control: no-store.
func TestJSONRouteMethods(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tests := []struct {
		method, path, allow string
	}{
		{http.MethodHead, asMetadataPath, "GET"},
		{http.MethodPost, asMetadataPath, "GET"},
		{http.MethodPost, prMetadataPath, "GET"},
		{http.MethodPut, prMetadataMCPPath, "GET"},
		{http.MethodGet, registerPath, "POST"},
		{http.MethodHead, registerPath, "POST"},
		{http.MethodGet, tokenPath, "POST"},
		{http.MethodGet, revokePath, "POST"},
	}
	for _, tt := range tests {
		resp := e.do(newRequest(tt.method, tt.path, nil))
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: status = %d, want 405", tt.method, tt.path, resp.StatusCode)
		}
		if got := resp.Header.Get("Allow"); got != tt.allow {
			t.Errorf("%s %s: Allow = %q, want %q", tt.method, tt.path, got, tt.allow)
		}
		assertNoStore(t, resp)
	}
}

// Register refuses a PUBLIC_URL that is not the Service's issuer, so the
// metadata never names another origin than the iss the domain sends.
func TestRegisterPublicURLMismatch(t *testing.T) {
	t.Parallel()
	for _, publicURL := range []string{"", "https://other.example.test", testPublicURL + "/"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("PublicURL %q: Register did not panic", publicURL)
				}
			}()
			newEnv(t, func(o *oauthhttp.Options) { o.PublicURL = publicURL })
		}()
	}
}
