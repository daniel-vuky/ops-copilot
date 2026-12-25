package sqlite

import (
	"context"
	"fmt"
	"time"
)

// The deletes of the retention job (ADR 0032 §5 and §7). ?1 is before and
// ?2 the limit.
const (
	// deleteEndedConnections has no ORDER BY: with one, SQLite scans the
	// table instead of using both indexes.
	deleteEndedConnections = `DELETE FROM oauth_connections WHERE id IN (
		SELECT id FROM oauth_connections WHERE expires_at < ?1 OR revoked_at < ?1 LIMIT ?2)`

	//nolint:gosec // G101: a query, not a credential
	deleteExpiredTokens = `DELETE FROM oauth_tokens WHERE token_hash IN (
		SELECT token_hash FROM oauth_tokens WHERE expires_at < ?1 ORDER BY expires_at LIMIT ?2)`
)

// DeleteEndedConnections deletes at most limit connections that expired or
// were revoked before before, in no stated order, and returns how many.
// Their tokens go by cascade and are not counted; their clients stay (ADR
// 0032 §5). It runs in the caller's Write.
func (s *Store) DeleteEndedConnections(ctx context.Context, before time.Time, limit int) (int, error) {
	return s.deleteBatch(ctx, "delete ended connections", before, limit, deleteEndedConnections)
}

// DeleteExpiredTokens deletes at most limit access and refresh tokens that
// expired before before, the oldest first, and returns how many. The state
// of their connection does not matter, and a rotated refresh token stays
// until its own expiry, so its reuse still revokes the connection (ADR
// 0011 §12, ADR 0032 §5). It runs in the caller's Write.
func (s *Store) DeleteExpiredTokens(ctx context.Context, before time.Time, limit int) (int, error) {
	return s.deleteBatch(ctx, "delete expired tokens", before, limit, deleteExpiredTokens)
}

// deleteBatch runs a DELETE bound to before and limit in the caller's
// Write and returns how many rows it deleted, without those of a cascade.
// before must be set, and limit at least 1: SQLite reads a negative LIMIT
// as no limit.
func (s *Store) deleteBatch(ctx context.Context, op string, before time.Time, limit int, query string) (int, error) {
	if before.IsZero() {
		return 0, fmt.Errorf("oauth store: %s: before must be set", op)
	}
	if limit < 1 {
		return 0, fmt.Errorf("oauth store: %s: limit must be at least 1", op)
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("oauth store: %s: %w", op, err)
	}
	res, err := q.ExecContext(ctx, query, before, limit)
	if err != nil {
		return 0, fmt.Errorf("oauth store: %s: %w", op, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("oauth store: %s: %w", op, err)
	}
	return int(n), nil
}
