package oauth

import (
	"context"
	"fmt"
	"time"
)

// revokeConnection revokes connection id by the one rule of ADR 0011 §3
// ("Revoking a connection"), which every revocation follows: a reused
// code (ADR 0011 §11, ADR 0037 §3), a late rotated refresh token (ADR 0011
// §12), RFC 7009 revocation (§14) and Settings (UC-09). In one Write it
// sets the connection's revoked_at, keeping an earlier one, and deletes its
// tokens; then it drops the connection's grace entries.
//
// Called with the ctx of a caller's Write, the store revoke joins that
// transaction, and commits or rolls back with it. The grace entries are
// dropped when revokeConnection returns, before that commit, and even when
// the store fails: a pair is never served for a connection being revoked.
// Should the caller's transaction roll back, the connection stays live and
// only loses its grace entries, so a refresh retried within 30 seconds
// answers invalid_grant (ADR 0011 §12); and a grace hit re-reads the
// connection in the store, so an entry put back between the drop and the
// commit serves nothing once the revocation lands.
//
// at is the revocation time, taken by the caller from the same clock
// reading as the rest of its request, so that a reused code's used_at and
// its connection's revoked_at match. An unknown id changes nothing and is
// not an error.
func (s *Service) revokeConnection(ctx context.Context, id int64, at time.Time) error {
	defer s.grace.dropConnection(id)
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		return s.repo.RevokeConnection(ctx, id, at)
	})
	if err != nil {
		return fmt.Errorf("oauth: revoke connection: %w", err)
	}
	return nil
}
