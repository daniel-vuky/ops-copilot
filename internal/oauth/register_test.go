package oauth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
)

const goodURI = "https://app.example.test/callback"

func strp(s string) *string { return &s }

// uris returns n distinct https redirect URIs.
func uris(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = goodURI + "/" + strings.Repeat("x", i+1)
	}
	return out
}

// uriOfLen returns an https redirect URI of exactly n bytes.
func uriOfLen(n int) string {
	const prefix = "https://app.example.test/"
	return prefix + strings.Repeat("a", n-len(prefix))
}

func TestRegisterRedirectURIs(t *testing.T) {
	tests := []struct {
		name string
		uris []string
		ok   bool
	}{
		{"https", []string{goodURI}, true},
		{"https with port and query", []string{"https://app.example.test:8443/cb?x=1&y=2"}, true},
		{"https on an IP", []string{"https://192.0.2.1/cb"}, true},
		{"http 127.0.0.1 no port", []string{"http://127.0.0.1/cb"}, true},
		{"http 127.0.0.1 any port", []string{"http://127.0.0.1:33418/callback"}, true},
		{"http [::1] any port", []string{"http://[::1]:8080/cb"}, true},
		{"http [::1] no port", []string{"http://[::1]/cb"}, true},
		{"http localhost any port", []string{"http://localhost:1234/cb"}, true},
		{"http localhost no path", []string{"http://localhost:1234"}, true},
		{"ten URIs", uris(10), true},
		{"2048 bytes", []string{uriOfLen(2048)}, true},
		{"https on IPv6", []string{"https://[2001:db8::1]:8443/cb"}, true},
		{"https uppercase host", []string{"https://APP.Example.test/cb"}, true},
		{"https hyphenated label", []string{"https://a-b.example.test/cb"}, true},
		{"https single label", []string{"https://intranet/cb"}, true},
		{"label of 63 bytes", []string{"https://" + strings.Repeat("a", 63) + ".example.test/cb"}, true},
		{"port 1", []string{"https://app.example.test:1/cb"}, true},
		{"port 65535", []string{"http://127.0.0.1:65535/cb"}, true},
		{"Claude Code callback", []string{"http://localhost:53172/callback"}, true},
		{"127.0.0.1 with a port, no path", []string{"http://127.0.0.1:53172"}, true},
		{"claude.ai callback", []string{"https://claude.ai/api/mcp/auth_callback"}, true},
		{"https uppercase localhost", []string{"https://LOCALHOST/cb"}, true},
		{"https other loopback address", []string{"https://127.0.0.2/cb"}, true},
		{"https IPv4-mapped loopback", []string{"https://[::ffff:127.0.0.1]/cb"}, true},
		{"highest IPv4 address", []string{"https://255.255.255.255/cb"}, true},
		{"number as first label", []string{"https://1.example.test/cb"}, true},
		{"hex number as first label", []string{"https://0x7f.example.test/cb"}, true},
		{"name that starts like an address", []string{"https://127.0.0.1.example.test/cb"}, true},
		{"last label 0xg", []string{"https://a.0xg/cb"}, true},
		{"last label x1", []string{"https://a.x1/cb"}, true},
		{"punycode name", []string{"https://xn--bcher-kva.example.test/cb"}, true},
		{"percent-encoded path and query", []string{"https://app.example.test/a%2Fb?x=%20y"}, true},
		{"escape at the end", []string{"https://app.example.test/cb%20"}, true},
		{"every other RFC 3986 character", []string{"https://app.example.test/-._~:/@!$&'()*+,;=?[]"}, true},

		{"none", nil, false},
		{"uppercase https scheme", []string{"HTTPS://app.example.test/cb"}, false},
		{"mixed-case http scheme", []string{"Http://127.0.0.1/cb"}, false},
		{"uppercase localhost", []string{"http://LOCALHOST/cb"}, false},
		{"underscore in host", []string{"https://app_x.example.test/cb"}, false},
		{"label starts with hyphen", []string{"https://-app.example.test/cb"}, false},
		{"label ends with hyphen", []string{"https://app-.example.test/cb"}, false},
		{"empty label", []string{"https://app..example.test/cb"}, false},
		{"trailing dot", []string{"https://app.example.test./cb"}, false},
		{"label of 64 bytes", []string{"https://" + strings.Repeat("a", 64) + ".example.test/cb"}, false},
		{"host of 254 bytes", []string{"https://" + strings.Repeat(strings.Repeat("a", 62)+".", 4) + "ab/cb"}, false},
		{"IPv6 with zone", []string{"https://[fe80::1%25en0]/cb"}, false},
		{"IPv4 in brackets", []string{"https://[192.0.2.1]/cb"}, false},
		{"bad IPv6", []string{"https://[::g]/cb"}, false},
		{"port 0", []string{"https://app.example.test:0/cb"}, false},
		{"port 65536", []string{"http://127.0.0.1:65536/cb"}, false},
		{"port with leading zero", []string{"http://127.0.0.1:080/cb"}, false},
		{"empty port", []string{"https://app.example.test:/cb"}, false},
		{"empty list", []string{}, false},
		{"eleven URIs", uris(11), false},
		{"2049 bytes", []string{uriOfLen(2049)}, false},
		{"http non-loopback", []string{"http://app.example.test/cb"}, false},
		{"http other loopback address", []string{"http://127.0.0.2/cb"}, false},
		{"http other IPv6", []string{"http://[::2]/cb"}, false},
		{"http long-form ::1", []string{"http://[0:0:0:0:0:0:0:1]/cb"}, false},
		{"http localhost subdomain", []string{"http://evil.localhost/cb"}, false},
		{"fragment", []string{"https://app.example.test/cb#frag"}, false},
		{"empty fragment", []string{"https://app.example.test/cb#"}, false},
		{"user info", []string{"https://user@app.example.test/cb"}, false},
		{"user and password", []string{"https://user:pw@app.example.test/cb"}, false},
		{"empty user info", []string{"https://@app.example.test/cb"}, false},
		{"loopback user info", []string{"http://user@127.0.0.1/cb"}, false},
		{"non-ASCII host", []string{"https://bücher.example.test/cb"}, false},
		{"percent-encoded non-ASCII host", []string{"https://b%C3%BCcher.example.test/cb"}, false},
		{"relative", []string{"/cb"}, false},
		{"no scheme", []string{"app.example.test/cb"}, false},
		{"private-use scheme", []string{"com.example.app:/cb"}, false},
		{"other scheme", []string{"ftp://app.example.test/cb"}, false},
		{"javascript", []string{"javascript:alert(1)"}, false},
		{"empty host", []string{"https:///cb"}, false},
		{"opaque https", []string{"https:app.example.test"}, false},
		{"empty string", []string{""}, false},
		{"unparsable", []string{"https://app.example.test/%zz"}, false},
		{"host 2130706433", []string{"https://2130706433/cb"}, false},
		{"decimal host with port", []string{"https://2130706433:8443/cb"}, false},
		{"host 0x7f.1", []string{"https://0x7f.1/cb"}, false},
		{"host 0X7F000001", []string{"https://0X7F000001/cb"}, false},
		{"host 0x", []string{"https://0x/cb"}, false},
		{"host 127.1", []string{"https://127.1/cb"}, false},
		{"IPv4 with leading zero", []string{"https://127.0.0.01/cb"}, false},
		{"octal IPv4", []string{"https://0177.0.0.1/cb"}, false},
		{"five numbers", []string{"https://1.2.3.4.5/cb"}, false},
		{"number over 255", []string{"https://256.0.0.1/cb"}, false},
		{"numeric last label", []string{"https://app.example.1/cb"}, false},
		{"hex last label", []string{"https://app.example.0x1/cb"}, false},
		{"unspecified IPv4", []string{"https://0.0.0.0/cb"}, false},
		{"unspecified IPv4 with port", []string{"https://0.0.0.0:8443/cb"}, false},
		{"unspecified IPv6", []string{"https://[::]/cb"}, false},
		{"unspecified long-form IPv6", []string{"https://[0:0:0:0:0:0:0:0]/cb"}, false},
		{"unspecified IPv4-mapped", []string{"https://[::ffff:0.0.0.0]/cb"}, false},
		{"unspecified IPv4-mapped hex with port", []string{"https://[::ffff:0:0]:8443/cb"}, false},
		{"one good one bad", []string{goodURI, "http://app.example.test/cb"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			resp, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{RedirectURIs: tt.uris})
			if tt.ok {
				if rerr != nil {
					t.Fatalf("Register refused: %+v", rerr)
				}
				if got := e.client(t, resp.ClientID).RedirectURIs; !slices.Equal(got, tt.uris) {
					t.Errorf("stored RedirectURIs = %q, want %q", got, tt.uris)
				}
				return
			}
			if rerr == nil {
				t.Fatalf("Register accepted %q", tt.uris)
			}
			if rerr.Code != oauth.CodeInvalidRedirectURI {
				t.Errorf("Code = %q, want %q", rerr.Code, oauth.CodeInvalidRedirectURI)
			}
			checkRefusal(t, e, rerr, tt.uris...)
		})
	}
}

// A byte outside the characters of RFC 3986, or a % without two hex digits
// after it, is refused wherever it stands in the path or the query (ADR
// 0036 §2).
func TestRegisterRedirectURICharacters(t *testing.T) {
	bad := []string{" ", `"`, "<", ">", `\`, "^", "`", "{", "|", "}", "é", "\xff"}
	var tests []string
	for _, base := range []string{"https://app.example.test/cb", "http://127.0.0.1:1/cb"} {
		for _, c := range bad {
			tests = append(tests, base+"/a"+c+"b", base+"?x="+c)
		}
		for _, esc := range []string{"%zz", "%", "%2", "%2g"} {
			tests = append(tests, base+"?x="+esc)
		}
	}
	for _, uri := range tests {
		t.Run(uri, func(t *testing.T) {
			e := newEnv(t)
			_, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{RedirectURIs: []string{uri}})
			if rerr == nil {
				t.Fatalf("Register accepted %q", uri)
			}
			if rerr.Code != oauth.CodeInvalidRedirectURI {
				t.Errorf("Code = %q, want %q", rerr.Code, oauth.CodeInvalidRedirectURI)
			}
			checkRefusal(t, e, rerr, uri)
		})
	}
}

func TestRegisterMetadataRefused(t *testing.T) {
	tests := []struct {
		name string
		req  oauth.RegistrationRequest
	}{
		{"name of 101 characters", oauth.RegistrationRequest{ClientName: strp(strings.Repeat("a", 101))}},
		{"name of 101 multibyte characters", oauth.RegistrationRequest{ClientName: strp(strings.Repeat("é", 101))}},
		{"name with BEL", oauth.RegistrationRequest{ClientName: strp("App\x07")}},
		{"name with newline", oauth.RegistrationRequest{ClientName: strp("App\nName")}},
		{"name with DEL", oauth.RegistrationRequest{ClientName: strp("App\x7f")}},
		{"name with C1 control", oauth.RegistrationRequest{ClientName: strp("App\u0085")}},
		{"name with U+202E", oauth.RegistrationRequest{ClientName: strp("App\u202egnp.exe")}},
		{"name with zero-width space", oauth.RegistrationRequest{ClientName: strp("Ap\u200bp")}},
		{"name with line separator", oauth.RegistrationRequest{ClientName: strp("App\u2028Name")}},
		{"name with paragraph separator", oauth.RegistrationRequest{ClientName: strp("App\u2029")}},
		{"name of a line separator", oauth.RegistrationRequest{ClientName: strp("\u2028")}},
		{"name of 101 spaces", oauth.RegistrationRequest{ClientName: strp(strings.Repeat(" ", 101))}},
		{"name not UTF-8", oauth.RegistrationRequest{ClientName: strp("App\xff")}},
		{"unknown auth method", oauth.RegistrationRequest{TokenEndpointAuthMethod: strp("private_key_jwt")}},
		{"empty auth method", oauth.RegistrationRequest{TokenEndpointAuthMethod: strp("")}},
		{"auth method in other case", oauth.RegistrationRequest{TokenEndpointAuthMethod: strp("None")}},
		{"grant type client_credentials", oauth.RegistrationRequest{GrantTypes: []string{"client_credentials"}}},
		{"grant type implicit beside code", oauth.RegistrationRequest{GrantTypes: []string{"authorization_code", "implicit"}}},
		{"grant type code", oauth.RegistrationRequest{GrantTypes: []string{"code"}}},
		{"refresh_token without authorization_code", oauth.RegistrationRequest{GrantTypes: []string{"refresh_token"}}},
		{"empty grant types", oauth.RegistrationRequest{GrantTypes: []string{}}},
		{"response type token", oauth.RegistrationRequest{ResponseTypes: []string{"token"}}},
		{"response type authorization_code", oauth.RegistrationRequest{ResponseTypes: []string{"authorization_code"}}},
		{"empty response types", oauth.RegistrationRequest{ResponseTypes: []string{}}},
		{"scope docs:write", oauth.RegistrationRequest{Scope: strp("docs:write")}},
		{"scope with another", oauth.RegistrationRequest{Scope: strp("docs:read openid")}},
		{"empty scope", oauth.RegistrationRequest{Scope: strp("")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			req := tt.req
			req.RedirectURIs = []string{goodURI}
			_, rerr := e.svc.Register(t.Context(), req)
			if rerr == nil {
				t.Fatal("Register accepted")
			}
			if rerr.Code != oauth.CodeInvalidClientMetadata {
				t.Errorf("Code = %q, want %q", rerr.Code, oauth.CodeInvalidClientMetadata)
			}
			var echoed []string
			if req.ClientName != nil {
				echoed = append(echoed, *req.ClientName)
			}
			checkRefusal(t, e, rerr, echoed...)
		})
	}
}

// checkRefusal checks what every refusal shares: a 400, a fixed
// description that echoes none of the input, and nothing stored.
func checkRefusal(t *testing.T, e *env, rerr *oauth.RegistrationError, input ...string) {
	t.Helper()
	if rerr.Status() != http.StatusBadRequest {
		t.Errorf("Status() = %d, want 400", rerr.Status())
	}
	if rerr.Description == "" {
		t.Error("Description is empty")
	}
	for _, in := range input {
		if len(in) > 3 && strings.Contains(rerr.Description, in) {
			t.Errorf("Description %q echoes the input %q", rerr.Description, in)
		}
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_clients"); n != 0 {
		t.Errorf("%d clients stored after a refusal, want 0", n)
	}
}

func TestRegisterClientName(t *testing.T) {
	tests := []struct {
		name string
		in   *string
		want string
	}{
		{"absent", nil, ""},
		{"empty", strp(""), ""},
		{"plain", strp("Claude Code"), "Claude Code"},
		{"100 characters", strp(strings.Repeat("a", 100)), strings.Repeat("a", 100)},
		{"100 multibyte characters", strp(strings.Repeat("é", 100)), strings.Repeat("é", 100)},
		{"spaces only", strp("   "), ""},
		{"other space characters only", strp("\u00a0\u3000 "), ""},
		{"spaces around a name", strp(" Claude Code "), " Claude Code "},
		{"non-Latin", strp("Ứng dụng 日本"), "Ứng dụng 日本"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			resp, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{
				RedirectURIs: []string{goodURI}, ClientName: tt.in,
			})
			if rerr != nil {
				t.Fatalf("Register refused: %+v", rerr)
			}
			if resp.ClientName != tt.want {
				t.Errorf("response ClientName = %q, want %q", resp.ClientName, tt.want)
			}
			if got := e.client(t, resp.ClientID).Name; got != tt.want {
				t.Errorf("stored Name = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRegisterAuthMethod(t *testing.T) {
	tests := []struct {
		name       string
		in         *string
		want       oauth.AuthMethod
		wantSecret bool
	}{
		{"default", nil, oauth.AuthSecretBasic, true},
		{"client_secret_basic", strp("client_secret_basic"), oauth.AuthSecretBasic, true},
		{"client_secret_post", strp("client_secret_post"), oauth.AuthSecretPost, true},
		{"none", strp("none"), oauth.AuthNone, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			resp, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{
				RedirectURIs: []string{goodURI}, TokenEndpointAuthMethod: tt.in,
			})
			if rerr != nil {
				t.Fatalf("Register refused: %+v", rerr)
			}
			if resp.TokenEndpointAuthMethod != string(tt.want) {
				t.Errorf("response method = %q, want %q", resp.TokenEndpointAuthMethod, tt.want)
			}
			stored := e.client(t, resp.ClientID)
			if stored.AuthMethod != tt.want {
				t.Errorf("stored AuthMethod = %q, want %q", stored.AuthMethod, tt.want)
			}
			if !tt.wantSecret {
				if resp.ClientSecret != "" || resp.ClientSecretExpiresAt != nil {
					t.Errorf("public client got secret %v, expiry %v", resp.ClientSecret != "", resp.ClientSecretExpiresAt)
				}
				if stored.SecretHash != nil {
					t.Error("public client has a stored SecretHash")
				}
				return
			}
			if !auth.ValidToken(resp.ClientSecret) {
				t.Errorf("client_secret is not a 43-character token (len %d)", len(resp.ClientSecret))
			}
			if resp.ClientSecretExpiresAt == nil || *resp.ClientSecretExpiresAt != 0 {
				t.Errorf("client_secret_expires_at = %v, want 0", resp.ClientSecretExpiresAt)
			}
			if !bytes.Equal(stored.SecretHash, auth.HashToken(resp.ClientSecret)) {
				t.Error("stored SecretHash is not the SHA-256 of the returned secret")
			}
			// Only the hash is stored: the secret is in no column.
			n := e.count(t, `SELECT count(*) FROM oauth_clients WHERE instr(client_id, ?) > 0
				OR instr(name, ?) > 0 OR instr(redirect_uris, ?) > 0 OR instr(CAST(secret_hash AS TEXT), ?) > 0`,
				resp.ClientSecret, resp.ClientSecret, resp.ClientSecret, resp.ClientSecret)
			if n != 0 {
				t.Error("the client secret is stored in clear")
			}
		})
	}
}

func TestRegisterSecretsDiffer(t *testing.T) {
	e := newEnv(t)
	seen := map[string]bool{}
	for range 3 {
		resp, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{RedirectURIs: []string{goodURI}})
		if rerr != nil {
			t.Fatalf("Register refused: %+v", rerr)
		}
		for _, v := range []string{resp.ClientID, resp.ClientSecret} {
			if seen[v] {
				t.Fatal("a client_id or secret repeats")
			}
			seen[v] = true
		}
	}
}

// TestRegisterGrantAndResponseTypes checks that the answer names the
// effective grant and response types, whatever accepted values were sent
// (RFC 7591 §3.2.1 lets the server replace them).
func TestRegisterGrantAndResponseTypes(t *testing.T) {
	tests := []struct {
		name      string
		grants    []string
		responses []string
		scope     *string
	}{
		{"absent", nil, nil, nil},
		{"authorization_code only", []string{"authorization_code"}, []string{"code"}, strp("docs:read")},
		{"both grants", []string{"refresh_token", "authorization_code"}, nil, nil},
	}
	wantGrants := []string{"authorization_code", "refresh_token"}
	wantResponses := []string{"code"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			resp, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{
				RedirectURIs: []string{goodURI}, GrantTypes: tt.grants, ResponseTypes: tt.responses, Scope: tt.scope,
			})
			if rerr != nil {
				t.Fatalf("Register refused: %+v", rerr)
			}
			if !slices.Equal(resp.GrantTypes, wantGrants) {
				t.Errorf("grant_types = %q, want %q", resp.GrantTypes, wantGrants)
			}
			if !slices.Equal(resp.ResponseTypes, wantResponses) {
				t.Errorf("response_types = %q, want %q", resp.ResponseTypes, wantResponses)
			}
			if resp.Scope != "docs:read" {
				t.Errorf("scope = %q, want docs:read", resp.Scope)
			}
		})
	}
}

// TestRegisterResponseShape decodes a request as the HTTP adapter will,
// unknown metadata included, and checks the answer against RFC 7591
// §3.2.1.
func TestRegisterResponseShape(t *testing.T) {
	e := newEnv(t)
	body := `{
		"redirect_uris": ["http://127.0.0.1:33418/callback", "https://app.example.test/cb"],
		"client_name": "Claude Code",
		"token_endpoint_auth_method": "client_secret_post",
		"grant_types": ["authorization_code", "refresh_token"],
		"response_types": ["code"],
		"scope": "docs:read",
		"logo_uri": "https://evil.example.test/logo.png",
		"jwks_uri": "https://evil.example.test/jwks",
		"software_id": "x",
		"contacts": ["a@example.test"]
	}`
	var req oauth.RegistrationRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	resp, rerr := e.svc.Register(t.Context(), req)
	if rerr != nil {
		t.Fatalf("Register refused: %+v", rerr)
	}
	raw, err := json.Marshal(resp) //nolint:gosec // G117: the test checks the answer's JSON shape
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("Unmarshal response: %v", err)
	}
	keys := make([]string, 0, len(got))
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	wantKeys := []string{
		"client_id", "client_id_issued_at", "client_name", "client_secret", "client_secret_expires_at",
		"grant_types", "redirect_uris", "response_types", "scope", "token_endpoint_auth_method",
	}
	if !slices.Equal(keys, wantKeys) {
		t.Errorf("response keys = %q, want %q", keys, wantKeys)
	}
	stored := e.client(t, resp.ClientID)
	checks := []struct {
		key  string
		want any
	}{
		{"client_id", stored.ClientID},
		{"client_id_issued_at", float64(testNow.Unix())},
		{"client_name", "Claude Code"},
		{"client_secret_expires_at", float64(0)},
		{"token_endpoint_auth_method", "client_secret_post"},
		{"scope", "docs:read"},
	}
	for _, c := range checks {
		if got[c.key] != c.want {
			t.Errorf("%s = %v, want %v", c.key, got[c.key], c.want)
		}
	}
	if !auth.ValidToken(resp.ClientID) {
		t.Errorf("client_id is not a 43-character token: %q", resp.ClientID)
	}
	if !slices.Equal(resp.RedirectURIs, req.RedirectURIs) {
		t.Errorf("redirect_uris = %q, want %q", resp.RedirectURIs, req.RedirectURIs)
	}
	if !stored.CreatedAt.Equal(testNow) || stored.CompletedAt != nil {
		t.Errorf("stored CreatedAt %v, CompletedAt %v; want %v and nil", stored.CreatedAt, stored.CompletedAt, testNow)
	}

	// A public client's answer has no secret and no secret expiry.
	pub, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{
		RedirectURIs: []string{goodURI}, TokenEndpointAuthMethod: strp("none"),
	})
	if rerr != nil {
		t.Fatalf("Register refused: %+v", rerr)
	}
	raw, err = json.Marshal(pub) //nolint:gosec // G117: the test checks the answer's JSON shape
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	for _, k := range []string{`"client_secret"`, `"client_secret_expires_at"`, `"client_name"`} {
		if bytes.Contains(raw, []byte(k)) {
			t.Errorf("public client answer has %s: %s", k, raw)
		}
	}
}

func TestRegisterServerError(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, rerr := e.svc.Register(ctx, oauth.RegistrationRequest{RedirectURIs: []string{goodURI}})
	if rerr == nil {
		t.Fatal("Register succeeded with a cancelled context")
	}
	if rerr.Code != oauth.CodeServerError || rerr.Status() != http.StatusInternalServerError {
		t.Errorf("got %q, %d; want %q, 500", rerr.Code, rerr.Status(), oauth.CodeServerError)
	}
}

// TestRegisterCap checks the cap of ADR 0011 §9: with 500 clients without
// completed_at, one more registration deletes the oldest of them, and
// never a completed client, however old.
func TestRegisterCap(t *testing.T) {
	e := newEnv(t)
	register := func() string {
		t.Helper()
		e.clock.Advance(time.Second)
		resp, rerr := e.svc.Register(t.Context(), oauth.RegistrationRequest{
			RedirectURIs: []string{goodURI}, TokenEndpointAuthMethod: strp("none"),
		})
		if rerr != nil {
			t.Fatalf("Register refused: %+v", rerr)
		}
		return resp.ClientID
	}

	completed := register()
	row := e.client(t, completed).RowID
	e.write(t, func(ctx context.Context) error {
		return e.store.MarkCompleted(ctx, row, e.clock.Now())
	})

	incomplete := make([]string, 500)
	for i := range incomplete {
		incomplete[i] = register()
	}
	const countIncomplete = "SELECT count(*) FROM oauth_clients WHERE completed_at IS NULL"
	if n := e.count(t, countIncomplete); n != 500 {
		t.Fatalf("%d incomplete clients before the cap, want 500", n)
	}

	newest := register()
	if e.exists(t, incomplete[0]) {
		t.Error("the oldest incomplete client was kept")
	}
	for _, id := range []string{completed, incomplete[1], incomplete[499], newest} {
		if !e.exists(t, id) {
			t.Errorf("client %q was deleted", id)
		}
	}
	if n := e.count(t, countIncomplete); n != 500 {
		t.Errorf("%d incomplete clients after the cap, want 500", n)
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_clients"); n != 501 {
		t.Errorf("%d clients after the cap, want 501", n)
	}
}
