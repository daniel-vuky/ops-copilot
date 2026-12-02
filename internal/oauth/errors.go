package oauth

import "errors"

// Errors of the token check and the connections API (ADR 0014 decisions 4
// and 9). Neither names the token, the connection or the person.
var (
	// ErrRefused is returned by CheckAccessToken for any access token that
	// is not valid on /mcp (ADR 0011 §15). It never says which check
	// failed; a store failure is another error, so /mcp answers 500, not
	// 401.
	ErrRefused = errors.New("oauth: access token refused")
	// ErrNotFound is returned by RevokeOwned for an id that is unknown or,
	// for a member, another person's connection: both answer the same 404
	// (ADR 0014 decision 9).
	ErrNotFound = errors.New("oauth: connection not found")
)
