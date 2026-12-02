package oauth

import (
	"context"
	"time"
)

// Repository keeps the clients, codes, connections and tokens of ADR 0011
// §3. InsertClient, InsertCode, UseCode, CreateConnection,
// RevokeConnection, SetConnectionLastUsed, InsertToken, RotateRefresh,
// DeleteAccessTokens, MarkCompleted, DeleteStaleClients and
// DeleteExpiredCodes must run inside a store.Transactor Write, with that
// Write's ctx (ADR 0005 §2). The reads run inside a Write too when given
// its ctx, and then see its uncommitted rows. A read that finds nothing
// returns false and no error.
type Repository interface {
	// InsertClient stores c as a new client, inside the cap of ADR 0011 §9
	// (500 in production): when maxIncomplete or more clients without
	// CompletedAt exist, it first deletes the oldest of them (by CreatedAt,
	// then RowID), with their codes, connections and tokens, so that with
	// the new client at most maxIncomplete remain; evicted reports whether
	// it deleted any. Clients with CompletedAt are never deleted. c must be
	// incomplete (CompletedAt nil): a client completes only through
	// MarkCompleted. c.RowID is ignored. It refuses a maxIncomplete below
	// 1, a zero CreatedAt, a set CompletedAt, and a redirect URI longer
	// than 2,048 bytes.
	InsertClient(ctx context.Context, c Client, maxIncomplete int) (evicted bool, err error)
	// ClientByID returns the client whose client_id is clientID.
	ClientByID(ctx context.Context, clientID string) (Client, bool, error)
	// ClientByRowID returns the client whose row id is id.
	ClientByRowID(ctx context.Context, id int64) (Client, bool, error)

	// InsertCode stores c. It refuses zero times and a hash already used.
	InsertCode(ctx context.Context, c Code) error
	// CodeByHash returns the code whose hash is hash, used or not.
	CodeByHash(ctx context.Context, hash []byte) (Code, bool, error)
	// UseCode marks the code of hash used at at, only if it was unused
	// (ADR 0011 §11). It returns false, and changes nothing, when the code
	// is unknown or already used.
	UseCode(ctx context.Context, hash []byte, at time.Time) (bool, error)

	// CreateConnection stores c as a new connection and returns its id,
	// which is never reused. c.ID is ignored. It refuses zero times and a
	// second connection from one code.
	CreateConnection(ctx context.Context, c Connection) (int64, error)
	// ConnectionByCode returns the connection made from the code of hash,
	// revoked or not.
	ConnectionByCode(ctx context.Context, hash []byte) (Connection, bool, error)
	// ConnectionByID returns connection id, revoked or not.
	ConnectionByID(ctx context.Context, id int64) (Connection, bool, error)
	// RevokeConnection revokes connection id at at (ADR 0011 §3, "Revoking
	// a connection"): it sets RevokedAt if it was unset, keeping an earlier
	// time, and deletes every token of the connection. The caller drops its
	// grace entries. An unknown id changes nothing and is not an error.
	RevokeConnection(ctx context.Context, id int64, at time.Time) error
	// ListConnections returns the live connections at now (not revoked,
	// ExpiresAt after now) of the person email, or of everyone when email
	// is "", newest first (CreatedAt, then id, descending), as Settings
	// lists them (ADR 0014 decision 9). App is the client's name, and
	// RedirectHost and Loopback are RedirectDisplay of the connection's
	// redirect URI.
	ListConnections(ctx context.Context, email string, now time.Time) ([]ConnectionView, error)
	// SetConnectionLastUsed sets the LastUsedAt of connection id to at,
	// only if the connection is not revoked and its LastUsedAt is unset or
	// not after notAfter: the guard of store.LastUsed that keeps the
	// once-a-minute bound across restarts (ADR 0014 decision 5). An unknown
	// id changes nothing and is not an error.
	SetConnectionLastUsed(ctx context.Context, id int64, at, notAfter time.Time) error

	// InsertToken stores t. It refuses zero times.
	InsertToken(ctx context.Context, t Token) error
	// TokenByHash returns the token whose hash is hash, of either kind,
	// expired or rotated.
	TokenByHash(ctx context.Context, hash []byte) (Token, bool, error)
	// RotateRefresh marks the refresh token of hash rotated at at, only if
	// it was not (ADR 0011 §12). It returns false, and changes nothing, when
	// the token is unknown, an access token, or already rotated.
	RotateRefresh(ctx context.Context, hash []byte, at time.Time) (bool, error)
	// DeleteAccessTokens deletes the access tokens of connection
	// connectionID, keeping its refresh tokens (ADR 0011 §12).
	DeleteAccessTokens(ctx context.Context, connectionID int64) error

	// MarkCompleted sets the CompletedAt of client clientRowID to at, only
	// if it was unset (ADR 0011 §11).
	MarkCompleted(ctx context.Context, clientRowID int64, at time.Time) error
	// DeleteStaleClients deletes the clients without CompletedAt created
	// before before, with their codes, connections and tokens, and returns
	// how many clients it deleted (ADR 0011 §10).
	DeleteStaleClients(ctx context.Context, before time.Time) (int, error)
	// DeleteExpiredCodes deletes the codes that expired before before and
	// returns how many it deleted (ADR 0011 §10). Connections made from
	// them stay.
	DeleteExpiredCodes(ctx context.Context, before time.Time) (int, error)
}
