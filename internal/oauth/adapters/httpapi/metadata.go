package httpapi

import (
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/oauth"
)

// Paths of the metadata documents and the JSON endpoints (ADR 0011 §2).
const (
	// authServerMetadataPath is the authorization server metadata (RFC
	// 8414 §3).
	authServerMetadataPath = "/.well-known/oauth-authorization-server"
	// resourceMetadataPath and resourceMetadataMCPPath both serve the
	// protected resource metadata of /mcp (RFC 9728 §3, ADR 0002 §8).
	resourceMetadataPath    = "/.well-known/oauth-protected-resource"
	resourceMetadataMCPPath = resourceMetadataPath + "/mcp"
	// registerPath is dynamic client registration (RFC 7591).
	registerPath = "/oauth/register"
	// tokenPath is the token endpoint (RFC 6749 §3.2).
	tokenPath = "/oauth/token" //nolint:gosec // G101: a route path, not a credential
	// revokePath is the revocation endpoint (RFC 7009).
	revokePath = "/oauth/revoke"
)

// clientAuthMethods are the client authentication methods of the token and
// revocation endpoints (ADR 0011 §13, §18).
var clientAuthMethods = []string{
	string(oauth.AuthNone), string(oauth.AuthSecretPost), string(oauth.AuthSecretBasic),
}

// serverMetadata is the authorization server metadata (RFC 8414 §2) with
// exactly the members of ADR 0011 §18.
type serverMetadata struct {
	Issuer                                 string   `json:"issuer"`
	AuthorizationEndpoint                  string   `json:"authorization_endpoint"`
	TokenEndpoint                          string   `json:"token_endpoint"`
	RegistrationEndpoint                   string   `json:"registration_endpoint"`
	RevocationEndpoint                     string   `json:"revocation_endpoint"`
	ResponseTypesSupported                 []string `json:"response_types_supported"`
	GrantTypesSupported                    []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported          []string `json:"code_challenge_methods_supported"`
	ScopesSupported                        []string `json:"scopes_supported"`
	TokenEndpointAuthMethodsSupported      []string `json:"token_endpoint_auth_methods_supported"`
	RevocationEndpointAuthMethodsSupported []string `json:"revocation_endpoint_auth_methods_supported"`
	AuthorizationResponseISSSupported      bool     `json:"authorization_response_iss_parameter_supported"`
}

// buildServerMetadata returns the authorization server metadata of issuer,
// PUBLIC_URL (ADR 0011 §18): the four endpoints of ADR 0011 §2, the code
// flow with S256, the docs:read scope and the three client authentication
// methods.
func buildServerMetadata(issuer string) serverMetadata {
	return serverMetadata{
		Issuer:                                 issuer,
		AuthorizationEndpoint:                  issuer + authorizePath,
		TokenEndpoint:                          issuer + tokenPath,
		RegistrationEndpoint:                   issuer + registerPath,
		RevocationEndpoint:                     issuer + revokePath,
		ResponseTypesSupported:                 []string{"code"},
		GrantTypesSupported:                    []string{"authorization_code", "refresh_token"},
		CodeChallengeMethodsSupported:          []string{"S256"},
		ScopesSupported:                        []string{oauth.ScopeDocsRead},
		TokenEndpointAuthMethodsSupported:      clientAuthMethods,
		RevocationEndpointAuthMethodsSupported: clientAuthMethods,
		AuthorizationResponseISSSupported:      true,
	}
}

// resourceMetadata is the protected resource metadata (RFC 9728 §2) with
// exactly the members of ADR 0011 §18.
type resourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

// buildResourceMetadata returns the protected resource metadata of resource,
// PUBLIC_URL + "/mcp", whose authorization server is issuer (ADR 0011
// §18). Both metadata paths serve it, as ADR 0002 §8 asks.
func buildResourceMetadata(issuer, resource string) resourceMetadata {
	return resourceMetadata{
		Resource:               resource,
		AuthorizationServers:   []string{issuer},
		ScopesSupported:        []string{oauth.ScopeDocsRead},
		BearerMethodsSupported: []string{"header"},
	}
}

// serveServerMetadata answers GET /.well-known/oauth-authorization-server
// with the authorization server metadata (RFC 8414 §3.2, ADR 0011 §18).
// It sends no CORS header.
func (a *jsonAPI) serveServerMetadata(w http.ResponseWriter, _ *http.Request) {
	writeDoc(w, a.serverDoc)
}

// serveResourceMetadata answers GET /.well-known/oauth-protected-resource and
// GET /.well-known/oauth-protected-resource/mcp with the protected resource
// metadata (RFC 9728 §3.2, ADR 0011 §18). It sends no CORS header.
func (a *jsonAPI) serveResourceMetadata(w http.ResponseWriter, _ *http.Request) {
	writeDoc(w, a.resourceDoc)
}

// writeDoc answers 200 with the marshalled document doc.
func writeDoc(w http.ResponseWriter, doc []byte) {
	w.Header().Set("Content-Type", contentTypeJSON)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(doc)
}
