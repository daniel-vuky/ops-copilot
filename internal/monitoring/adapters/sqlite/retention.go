package sqlite

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// deleteReplaced is the delete of the retention job (ADR 0032 §5 and §7).
// ?1 is before and ?2 the limit. The current token of a source has a NULL
// replaced_at, which no comparison matches.
const deleteReplaced = `DELETE FROM webhook_tokens WHERE id IN (
	SELECT id FROM webhook_tokens WHERE replaced_at < ?1 ORDER BY replaced_at LIMIT ?2)`

// DeleteReplaced deletes at most limit webhook tokens that a rotation
// replaced before before, the oldest first, and returns how many. The
// current token of each source stays whatever its age (ADR 0004 §7, ADR
// 0032 §5). It runs in the caller's Write.
func (s *Store) DeleteReplaced(ctx context.Context, before time.Time, limit int) (int, error) {
	if before.IsZero() {
		return 0, errors.New("monitoring store: delete replaced tokens: before must be set")
	}
	if limit < 1 { // SQLite reads a negative LIMIT as no limit
		return 0, errors.New("monitoring store: delete replaced tokens: limit must be at least 1")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("monitoring store: delete replaced tokens: %w", err)
	}
	res, err := q.ExecContext(ctx, deleteReplaced, before, limit)
	if err != nil {
		return 0, fmt.Errorf("monitoring store: delete replaced tokens: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("monitoring store: delete replaced tokens: %w", err)
	}
	return int(n), nil
}
