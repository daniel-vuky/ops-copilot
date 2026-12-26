package oauth

import (
	"context"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// descRevokeTokenMissing is the fixed description of a revocation without
// a token.
//
//nolint:gosec // G101: a fixed error description, not a credential
const descRevokeTokenMissing = "token is required"

// Revoke answers POST /oauth/revoke (RFC 7009, ADR 0011 §14, clarifying
// ADR 0002 §11). token is the request's token parameter, as the adapter
// read it once from the body, and creds the client's credentials; the
// token_type_hint is not needed, since one lookup finds either kind.
//
//   - The client authenticates first, as at the token endpoint
//     (authenticateClient, ADR 0011 §13).
//   - A missing or empty token answers 400 invalid_request (RFC 7009
//     §2.1).
//   - An access or refresh token of a connection of this client, rotated
//     or not, revokes that connection by the rule of ADR 0011 §3
//     (revokeConnection): revoked_at set, its tokens deleted, its grace
//     entries dropped. Revoking it again changes nothing.
//   - An unknown, malformed or foreign token changes nothing and answers
//     success (nil, 200), so a client learns nothing of other clients'
//     tokens (RFC 7009 §2.2). It is found out on the readers (knownToken),
//     without a write transaction (ADR 0037 §4).
//
// revoked_at is read from the clock inside the write transaction (ADR 0037
// §2). A store failure rolls back, is logged without the token or the client
// and answers 500 server_error. The token never enters a log line or an
// error (ADR 0011 §17).
func (s *Service) Revoke(ctx context.Context, token string, creds ClientCredentials) *TokenError {
	client, terr := s.authenticateClient(ctx, creds)
	if terr != nil {
		return terr
	}
	if token == "" {
		return tokenError(http.StatusBadRequest, errInvalidRequest, descRevokeTokenMissing)
	}
	if !auth.ValidToken(token) {
		// No token has this form, so it is unknown.
		return nil
	}
	hash := auth.HashToken(token)
	failed := func(err error) *TokenError {
		s.logFault(ctx, "oauth: revoke", err)
		return tokenError(http.StatusInternalServerError, errServerError, descTokenServerError)
	}
	known, err := s.knownToken(ctx, hash, client, "")
	if err != nil {
		return failed(err)
	}
	if !known {
		return nil
	}
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		now := s.clock.Now()
		tok, found, err := s.repo.TokenByHash(ctx, hash)
		if err != nil || !found {
			return err
		}
		conn, found, err := s.repo.ConnectionByID(ctx, tok.ConnectionID)
		if err != nil || !found || conn.ClientRowID != client.RowID {
			return err
		}
		return s.revokeConnection(ctx, conn.ID, now)
	})
	if err != nil {
		return failed(err)
	}
	return nil
}
