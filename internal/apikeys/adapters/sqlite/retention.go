package sqlite

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// deleteEnded is the delete of the retention job (ADR 0032 §5 and §7). ?1
// is before and ?2 the limit. It has no ORDER BY: with one, SQLite scans
// the table instead of using both indexes.
const deleteEnded = `DELETE FROM api_keys WHERE id IN (
	SELECT id FROM api_keys WHERE expires_at < ?1 OR revoked_at < ?1 LIMIT ?2)`

// DeleteEnded deletes at most limit keys that expired or were revoked
// before before, in no stated order, and returns how many (ADR 0004 §7,
// ADR 0032 §5). It runs in the caller's Write.
func (s *Store) DeleteEnded(ctx context.Context, before time.Time, limit int) (int, error) {
	if before.IsZero() {
		return 0, errors.New("apikeys store: delete ended keys: before must be set")
	}
	if limit < 1 { // SQLite reads a negative LIMIT as no limit
		return 0, errors.New("apikeys store: delete ended keys: limit must be at least 1")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("apikeys store: delete ended keys: %w", err)
	}
	res, err := q.ExecContext(ctx, deleteEnded, before, limit)
	if err != nil {
		return 0, fmt.Errorf("apikeys store: delete ended keys: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("apikeys store: delete ended keys: %w", err)
	}
	return int(n), nil
}
