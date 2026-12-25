package oauth

import "time"

// AuthMethod is how a registered client authenticates at the token and
// revocation endpoints (ADR 0011 §3, §9 and §13). Its value is stored in
// oauth_clients.auth_method.
type AuthMethod string

// The client authentication methods of ADR 0011 §13. AuthNone is a public
// client, which has no secret; the other two are confidential clients.
const (
	AuthNone        AuthMethod = "none"
	AuthSecretPost  AuthMethod = "client_secret_post"
	AuthSecretBasic AuthMethod = "client_secret_basic"
)

// TokenKind is the kind of a stored token (ADR 0011 §3). Its value is
// stored in oauth_tokens.kind.
type TokenKind string

// The two token kinds of ADR 0011 §3.
const (
	KindAccess  TokenKind = "access"
	KindRefresh TokenKind = "refresh"
)

// Client is a registered client (ADR 0011 §3 and §9).
type Client struct {
	// RowID is the client's row id, which the codes and connections of the
	// client reference. It is never reused.
	RowID int64
	// ClientID is the public client_id: 32 random bytes as base64url.
	ClientID string
	// SecretHash is the SHA-256 of a confidential client's secret, and nil
	// for a public client (AuthNone).
	SecretHash []byte
	AuthMethod AuthMethod
	// Name is the client_name, at most 100 characters, or "".
	Name string
	// RedirectURIs are the 1 to 10 registered redirect URIs, each at most
	// 2,048 bytes.
	RedirectURIs []string
	CreatedAt    time.Time
	// CompletedAt is set by the client's first successful code exchange
	// (ADR 0011 §11). A client without it counts towards the cap and is
	// deleted by cleanup after 24 hours (ADR 0011 §9 and §10). It is never
	// cleared, and it is what lets Authorize redirect errors to the client:
	// it must keep meaning that a person on the allowlist connected this
	// client (ADR 0034 §1).
	CompletedAt *time.Time
}

// Code is an authorization code, stored by its hash (ADR 0011 §3). It
// lives 10 minutes and is used once (ADR 0011 §11).
type Code struct {
	// Hash is the SHA-256 of the code; the code itself is never stored.
	Hash        []byte
	ClientRowID int64
	// RedirectURI is the redirect_uri sent with the authorization request.
	RedirectURI string
	// Challenge is the S256 code_challenge: 43 base64url characters.
	Challenge string
	Resource  string
	Scope     string
	// Email and HostedDomain are the person's, from the web session that
	// allowed the request (ADR 0011 §7). HostedDomain is "" when the person
	// has no hd.
	Email        string
	HostedDomain string
	CreatedAt    time.Time
	ExpiresAt    time.Time
	// UsedAt is set when the code is first presented (ADR 0011 §11).
	UsedAt *time.Time
}

// Connection is one authorization: the grant a code exchange creates
// (ADR 0011 §3). Its tokens hang off it, and revoking it ends them all.
type Connection struct {
	ID          int64
	ClientRowID int64
	// CodeHash is the hash of the code the connection came from. It is not
	// a reference: deleting an expired code leaves the connection.
	CodeHash     []byte
	RedirectURI  string
	Email        string
	HostedDomain string
	Resource     string
	Scope        string
	// CreatedAt is the code's creation time, and ExpiresAt 30 days later
	// (ADR 0002 §11).
	CreatedAt time.Time
	ExpiresAt time.Time
	// RevokedAt is set once the connection is revoked; it is never used
	// again (ADR 0011 §3).
	RevokedAt *time.Time
	// LastUsedAt is written by the token check on /mcp (UC-07).
	LastUsedAt *time.Time
}

// Token is an access or refresh token of a connection, stored by its hash
// (ADR 0011 §3).
type Token struct {
	// Hash is the SHA-256 of the token; the token itself is never stored.
	Hash         []byte
	ConnectionID int64
	Kind         TokenKind
	// CreatedAt and ExpiresAt bound the token: an access token ends 1 hour
	// after creation or at its connection's expiry, whichever comes first;
	// a refresh token ends at its connection's expiry.
	CreatedAt time.Time
	ExpiresAt time.Time
	// RotatedAt is set on a refresh token that was replaced (ADR 0011 §12).
	RotatedAt *time.Time
}
