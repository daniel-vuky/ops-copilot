package oauth

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// ClientCredentials are what a client sent to authenticate at the token
// or revocation endpoint (RFC 6749 §2.3.1, ADR 0011 §13), as the HTTP
// adapter read them.
type ClientCredentials struct {
	// ID is the client_id: from the Authorization: Basic header when
	// ViaBasic, else the body's client_id; "" when none was sent.
	ID string
	// Secret is the client secret: from the Basic header when ViaBasic,
	// else the body's client_secret; "" when none was sent.
	Secret string
	// ViaBasic is true when the request carried an Authorization: Basic
	// header (client_secret_basic).
	ViaBasic bool
	// ViaPost is true when the body carried a non-empty client_secret
	// (client_secret_post). An empty client_secret counts as absent (RFC
	// 6749 §3.1), so it sets neither ViaPost nor Secret; the domain also
	// treats ViaPost with an empty Secret, and no Basic header, as absent.
	ViaPost bool
}

// The error codes of the token and revocation endpoints (RFC 6749 §5.2,
// RFC 7009 §2.2.1). errInvalidRequest is shared with Authorize.
const (
	errInvalidClient        = "invalid_client"
	errInvalidGrant         = "invalid_grant"
	errUnsupportedGrantType = "unsupported_grant_type"
	// errServerError is not an RFC 6749 §5.2 code; the adapter answers it
	// with 500, as RFC 6749 §4.1.2.1 names it.
	errServerError = "server_error"
)

// TokenError is a refused or failed token or revocation request (RFC 6749
// §5.2). Description is a fixed string that never echoes the request (ADR
// 0011 §17).
type TokenError struct {
	// Status is the HTTP status: 401 for invalid_client, 500 for
	// server_error, else 400.
	Status      int    `json:"-"`
	Code        string `json:"error"`
	Description string `json:"error_description"`
	// BasicChallenge asks the adapter to send WWW-Authenticate: Basic with
	// a 401: the client authenticated with the Basic header (RFC 6749
	// §5.2, ADR 0011 §13).
	BasicChallenge bool `json:"-"`
}

// The fixed descriptions of the token and revocation errors. They name
// OAuth parameters, not credentials.
//
//nolint:gosec // G101: fixed error descriptions, not credentials
const (
	descTwoAuthMethods   = "the client must authenticate with one method only"
	descClientAuth       = "client authentication failed"
	descGrantTypeMissing = "grant_type is required"
	descGrantType        = "grant_type must be authorization_code or refresh_token"
	descRepeatedParam    = "a parameter was sent more than once"
	descCodeMissing      = "code is required"
	descGrant            = "the code is invalid, expired, already used or was issued to another client, " +
		"or redirect_uri, code_verifier or resource does not match"
	descTokenServerError = "the request could not be completed"
)

func tokenError(status int, code, desc string) *TokenError {
	return &TokenError{Status: status, Code: code, Description: desc}
}

// authenticateClient authenticates the client of a token or revocation
// request (ADR 0011 §13, amending ADR 0002 §9), and returns it:
//
//   - An empty client_secret in the body counts as absent (RFC 6749
//     §3.1), so a Basic header with an empty body secret is Basic only.
//   - A secret sent both in the Basic header and, non-empty, in the body
//     answers 400 invalid_request (RFC 6749 §2.3: one method per request).
//   - A missing, malformed or unknown client_id answers 401
//     invalid_client.
//   - A public client (auth method none) sends its client_id only: a
//     Basic header or a non-empty client_secret answers 401
//     invalid_client.
//   - A confidential client sends its secret by either method, whichever
//     it registered, because MCP client libraries differ; no secret, an
//     empty one or a wrong one answers 401 invalid_client. Secrets are
//     compared as SHA-256 hashes in constant time.
//
// Every invalid_client of a request that used the Basic header sets
// BasicChallenge. A store failure is logged without the credentials and
// answers 500 server_error.
func (s *Service) authenticateClient(ctx context.Context, creds ClientCredentials) (Client, *TokenError) {
	creds = normaliseCredentials(creds)
	if creds.ViaBasic && creds.ViaPost {
		return Client{}, tokenError(http.StatusBadRequest, errInvalidRequest, descTwoAuthMethods)
	}
	refuse := func() (Client, *TokenError) {
		terr := tokenError(http.StatusUnauthorized, errInvalidClient, descClientAuth)
		terr.BasicChallenge = creds.ViaBasic
		return Client{}, terr
	}
	if !auth.ValidToken(creds.ID) {
		return refuse()
	}
	client, found, err := s.repo.ClientByID(ctx, creds.ID)
	if err != nil {
		s.log.ErrorContext(ctx, "oauth: client auth: read client", slog.Any("err", err))
		return Client{}, tokenError(http.StatusInternalServerError, errServerError, descTokenServerError)
	}
	if !found {
		return refuse()
	}
	if client.AuthMethod == AuthNone {
		// After normaliseCredentials, ViaPost means a non-empty secret; a
		// Secret without either flag is an adapter error, refused too.
		if creds.ViaBasic || creds.ViaPost || creds.Secret != "" {
			return refuse()
		}
		return client, nil
	}
	if (!creds.ViaBasic && !creds.ViaPost) || creds.Secret == "" ||
		subtle.ConstantTimeCompare(auth.HashToken(creds.Secret), client.SecretHash) != 1 {
		return refuse()
	}
	return client, nil
}

// normaliseCredentials applies the ruling that an empty client_secret in
// the body is absent (RFC 6749 §3.1), whatever the adapter set: ViaPost
// with an empty Secret and no Basic header becomes no secret at all. With
// a Basic header, ViaPost alone cannot tell whether the body's secret was
// empty, so it stays, and the adapter must leave ViaPost false for an
// empty body secret, as ClientCredentials says.
func normaliseCredentials(c ClientCredentials) ClientCredentials {
	if c.ViaPost && !c.ViaBasic && c.Secret == "" {
		c.ViaPost = false
	}
	return c
}
