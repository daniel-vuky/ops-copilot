package sqlite

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// deleteExpired is the delete of the retention job (ADR 0032 §5 and §7).
// ?1 is before and ?2 the limit.
const deleteExpired = `DELETE FROM sessions WHERE id_hash IN (
	SELECT id_hash FROM sessions WHERE expires_at < ?1 ORDER BY expires_at LIMIT ?2)`

// DeleteExpired deletes at most limit sessions that expired before before,
// the oldest first, and returns how many (ADR 0007 §4, ADR 0032 §5). It
// runs in the caller's Write.
func (s *SessionStore) DeleteExpired(ctx context.Context, before time.Time, limit int) (int, error) {
	if before.IsZero() {
		return 0, errors.New("sessions store: delete expired: before must be set")
	}
	if limit < 1 { // SQLite reads a negative LIMIT as no limit
		return 0, errors.New("sessions store: delete expired: limit must be at least 1")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("sessions store: delete expired: %w", err)
	}
	res, err := q.ExecContext(ctx, deleteExpired, before, limit)
	if err != nil {
		return 0, fmt.Errorf("sessions store: delete expired: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("sessions store: delete expired: %w", err)
	}
	return int(n), nil
}
