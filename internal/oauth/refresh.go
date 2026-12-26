package oauth

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// The fixed descriptions of the refresh errors. They name OAuth
// parameters, not credentials.
//
//nolint:gosec // G101: fixed error descriptions, not credentials
const (
	descRefreshMissing = "refresh_token is required"
	descRefreshScope   = "scope must be docs:read"
	descRefreshGrant   = "the refresh token is invalid, expired, revoked or was issued to another client, " +
		"or resource does not match"
)

// errRotateLost is a rotation that found its token already rotated,
// although the shard lock and the transaction held it unrotated: the
// store changed under the lock, so the refresh fails rather than issue a
// second pair.
var errRotateLost = errors.New("oauth: refresh token rotated under the lock")

// refreshGrant is the refresh_token grant (RFC 6749 §6) by the rules of
// ADR 0011 §12 (clarifying ADR 0002 §11), for client, already
// authenticated:
//
//   - refresh_token, scope or resource sent more than once, or a missing
//     refresh_token, answers invalid_request; a scope other than
//     docs:read answers invalid_scope (RFC 6749 §6). Nothing is read.
//   - A token that is unknown, not a refresh token, or of a connection of
//     another client answers invalid_grant and changes nothing. It is found
//     out on the readers first (knownToken), without a lock or a write
//     transaction (ADR 0037 §4).
//   - Refreshes of one token are serialised by one of 256 locks chosen by
//     the token's hash, held over the read, the write transaction and the
//     grace entry. When ctx ends during the wait for it, nothing changes
//     and the answer is server_error (ADR 0037 §5).
//   - The times stored and checked come from one clock reading inside the
//     write transaction. Only whether a rotated token came within its 30
//     seconds is judged by a reading taken when the request arrived, so
//     that a wait inside the server is never read as a reuse (ADR 0037 §2).
//   - An unrotated token must be unexpired, its connection live and
//     unexpired, resource (when sent) the connection's, and the allowlist
//     must admit the person; else invalid_grant, and nothing changes. Then,
//     in one write transaction, the token is marked rotated only if it was
//     not, the connection's access tokens are deleted, and a new pair is
//     issued: the access token ends an hour later or at the connection's
//     expiry, whichever is first, and the refresh token at the
//     connection's expiry. The pair is held in memory for 30 seconds under
//     the old token's hash and the client's row id (graceStore.put).
//   - A rotated token presented within 30 seconds of its rotation gets the
//     held pair (gracePairFor), or invalid_grant without revoking when no
//     pair is held any more, as after a restart or a long wait. One
//     presented 30 seconds after its rotation or later revokes the
//     connection (revokeConnection) and answers invalid_grant.
//
// An empty parameter counts as absent (RFC 6749 §3.1). A store failure
// rolls the transaction back, holds no pair, is logged without the
// request's values and answers server_error. No token enters a log line
// or an error (ADR 0011 §17).
func (s *Service) refreshGrant(ctx context.Context, form url.Values, client Client) (TokenResponse, *TokenError) {
	arrived := s.clock.Now()
	for _, key := range []string{"refresh_token", "scope", "resource"} {
		if len(form[key]) > 1 {
			return TokenResponse{}, tokenError(http.StatusBadRequest, errInvalidRequest, descRepeatedParam)
		}
	}
	presented := form.Get("refresh_token")
	if presented == "" {
		return TokenResponse{}, tokenError(http.StatusBadRequest, errInvalidRequest, descRefreshMissing)
	}
	if scope := form.Get("scope"); scope != "" && scope != ScopeDocsRead {
		return TokenResponse{}, tokenError(http.StatusBadRequest, errInvalidScope, descRefreshScope)
	}
	invalidGrant := tokenError(http.StatusBadRequest, errInvalidGrant, descRefreshGrant)
	if !auth.ValidToken(presented) {
		// No refresh token has this form, so it is unknown.
		return TokenResponse{}, invalidGrant
	}
	key := graceKey{hash: [sha256.Size]byte(auth.HashToken(presented)), clientRowID: client.RowID}
	known, err := s.knownToken(ctx, key.hash[:], client, KindRefresh)
	if err != nil {
		return s.tokenFailed(ctx, "look up refresh token", err)
	}
	if !known {
		return TokenResponse{}, invalidGrant
	}
	access, err := auth.NewToken()
	if err != nil {
		return s.tokenFailed(ctx, "new access token", err)
	}
	refresh, err := auth.NewToken()
	if err != nil {
		return s.tokenFailed(ctx, "new refresh token", err)
	}

	unlock, err := s.grace.lockRefresh(ctx, key.hash)
	if err != nil {
		return s.tokenFailed(ctx, "wait for the refresh lock", err)
	}
	defer unlock()

	var (
		now     time.Time
		resp    TokenResponse
		terr    *TokenError
		entry   graceEntry
		rotated bool
	)
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		now = s.clock.Now()
		resp, terr, entry, rotated = TokenResponse{}, nil, graceEntry{}, false
		tok, found, err := s.repo.TokenByHash(ctx, key.hash[:])
		if err != nil {
			return err
		}
		if !found || tok.Kind != KindRefresh {
			terr = invalidGrant
			return nil
		}
		conn, found, err := s.repo.ConnectionByID(ctx, tok.ConnectionID)
		if err != nil {
			return err
		}
		if !found || conn.ClientRowID != client.RowID {
			terr = invalidGrant
			return nil
		}
		if tok.RotatedAt != nil {
			if !arrived.Before(tok.RotatedAt.Add(graceTTL)) {
				// A replay after the grace: the token may be stolen.
				terr = invalidGrant
				return s.revokeConnection(ctx, conn.ID, now)
			}
			var ok bool
			resp, ok, err = s.gracePairFor(ctx, key, conn, now, form)
			if err != nil {
				return err
			}
			if !ok {
				terr = invalidGrant
			}
			return nil
		}
		if !now.Before(tok.ExpiresAt) || !s.refreshHolds(conn, now, form) {
			terr = invalidGrant
			return nil
		}

		ok, err := s.repo.RotateRefresh(ctx, key.hash[:], now)
		if err != nil {
			return err
		}
		if !ok {
			return errRotateLost
		}
		if err := s.repo.DeleteAccessTokens(ctx, conn.ID); err != nil {
			return err
		}
		accessExpiry := now.Add(accessTTL)
		if conn.ExpiresAt.Before(accessExpiry) {
			accessExpiry = conn.ExpiresAt
		}
		refreshHash := auth.HashToken(refresh)
		for _, t := range []Token{
			{Hash: auth.HashToken(access), ConnectionID: conn.ID, Kind: KindAccess, CreatedAt: now, ExpiresAt: accessExpiry},
			{Hash: refreshHash, ConnectionID: conn.ID, Kind: KindRefresh, CreatedAt: now, ExpiresAt: conn.ExpiresAt},
		} {
			if err := s.repo.InsertToken(ctx, t); err != nil {
				return err
			}
		}
		pair := gracePair{
			access:       access,
			refresh:      refresh,
			refreshHash:  [sha256.Size]byte(refreshHash),
			accessExpiry: accessExpiry,
		}
		resp = pair.response(now)
		entry = graceEntry{key: key, connectionID: conn.ID, pair: pair}
		rotated = true
		return nil
	})
	if err != nil {
		return s.tokenFailed(ctx, "refresh", err)
	}
	if rotated {
		// After the commit, still under the lock: a retry of this token
		// waits for the entry.
		s.grace.put(entry, now)
	}
	return resp, terr
}

// knownToken reports whether hash names a token that client may present: a
// token of kind (either kind when kind is "") whose connection is client's,
// expired, rotated, revoked or not. It reads on the reader connections, so
// that a made-up or foreign token takes neither a refresh lock nor the
// writer (ADR 0037 §4). Neither a token's kind nor its connection's client
// ever changes, and a token is presented only after the commit that stored
// it, so false is final; true decides nothing, since the write transaction
// reads the token again.
func (s *Service) knownToken(ctx context.Context, hash []byte, client Client, kind TokenKind) (bool, error) {
	tok, found, err := s.repo.TokenByHash(ctx, hash)
	if err != nil || !found || (kind != "" && tok.Kind != kind) {
		return false, err
	}
	conn, found, err := s.repo.ConnectionByID(ctx, tok.ConnectionID)
	if err != nil || !found {
		return false, err
	}
	return conn.ClientRowID == client.RowID, nil
}

// gracePairFor returns the pair held for key, the rotated token's, at now
// (ADR 0011 §12). It runs in the refresh's Write, so it sees the store as
// every committed refresh and revocation left it. It returns false when
// no unexpired entry is held, when the entry is of another connection,
// when the pair's refresh token has since rotated or is gone (its
// connection revoked), or when refreshHolds refuses conn at now: the
// connection and the allowlist are checked again on every hit, since a
// revocation drops the entries before its transaction commits and a
// refresh may put one back meanwhile.
func (s *Service) gracePairFor(ctx context.Context, key graceKey, conn Connection, now time.Time, form url.Values) (TokenResponse, bool, error) {
	e, ok := s.grace.get(key, now)
	if !ok || e.connectionID != conn.ID {
		return TokenResponse{}, false, nil
	}
	next, found, err := s.repo.TokenByHash(ctx, e.pair.refreshHash[:])
	if err != nil {
		return TokenResponse{}, false, err
	}
	if !found || next.RotatedAt != nil || next.ConnectionID != conn.ID || !s.refreshHolds(conn, now, form) {
		return TokenResponse{}, false, nil
	}
	return e.pair.response(now), true, nil
}

// refreshHolds reports whether conn may be refreshed at now with form
// (ADR 0011 §12): it is live and unexpired, resource is absent or conn's,
// and the allowlist admits conn's person.
func (s *Service) refreshHolds(conn Connection, now time.Time, form url.Values) bool {
	if conn.RevokedAt != nil || !now.Before(conn.ExpiresAt) {
		return false
	}
	if resource := form.Get("resource"); resource != "" && resource != conn.Resource {
		return false
	}
	_, err := s.allowlist.Check(conn.Email, conn.HostedDomain)
	return err == nil
}

// response is the token answer of p at now (ADR 0011 §15): expires_in
// counts the whole seconds left of its access token.
func (p gracePair) response(now time.Time) TokenResponse {
	return TokenResponse{
		AccessToken:  p.access,
		TokenType:    tokenTypeBearer,
		ExpiresIn:    int64(p.accessExpiry.Sub(now) / time.Second),
		RefreshToken: p.refresh,
		Scope:        ScopeDocsRead,
	}
}
