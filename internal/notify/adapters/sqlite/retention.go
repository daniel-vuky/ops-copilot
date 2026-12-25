package sqlite

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// idsPerStatement is the most ids one DeleteReports statement binds (ADR
// 0032 §6).
const idsPerStatement = 100

// The deletes of the retention job (ADR 0032 §5–§7).
const (
	// deleteReportsQuery binds the kind and takes an inList of ids.
	deleteReportsQuery = `DELETE FROM notifications WHERE kind = ? AND id IN `

	// deleteOldQuery binds before and the limit. The kind is a literal,
	// notify.KindReport, because SQLite uses the partial index
	// notifications_created only when the text of the WHERE clause implies
	// its condition. A notification still being sent is left out here, not
	// afterwards, so it takes no place in the batch.
	deleteOldQuery = `DELETE FROM notifications WHERE id IN (
		SELECT n.id FROM notifications n WHERE n.kind <> 'report' AND n.created_at < ?1
		AND NOT EXISTS (SELECT 1 FROM notification_sends s
			WHERE s.notification_id = n.id AND s.state IN ('queued', 'retrying'))
		ORDER BY n.created_at, n.id LIMIT ?2)`
)

// DeleteReports implements notify.Repository, with at most idsPerStatement
// ids per statement.
func (s *Store) DeleteReports(ctx context.Context, ids []int64) error {
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("notify store: delete reports: %w", err)
	}
	for chunk := range slices.Chunk(ids, idsPerStatement) {
		args := make([]any, 0, len(chunk)+1)
		args = append(args, notify.KindReport)
		for _, id := range chunk {
			args = append(args, id)
		}
		if _, err := q.ExecContext(ctx, deleteReportsQuery+inList(len(chunk)), args...); err != nil {
			return fmt.Errorf("notify store: delete reports: %w", err)
		}
	}
	return nil
}

// DeleteOld deletes at most limit notifications created before before, the
// oldest first, and returns how many. Their sends go by cascade and are not
// counted. A report stays whatever its age, since it goes with its
// investigation, and so does a notification with a send queued or retrying
// (ADR 0032 §5–§6). It runs in the caller's Write.
func (s *Store) DeleteOld(ctx context.Context, before time.Time, limit int) (int, error) {
	if before.IsZero() {
		return 0, errors.New("notify store: delete old: before must be set")
	}
	if limit < 1 { // SQLite reads a negative LIMIT as no limit
		return 0, errors.New("notify store: delete old: limit must be at least 1")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("notify store: delete old: %w", err)
	}
	res, err := q.ExecContext(ctx, deleteOldQuery, before, limit)
	if err != nil {
		return 0, fmt.Errorf("notify store: delete old: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("notify store: delete old: %w", err)
	}
	return int(n), nil
}

// inList returns a parenthesised list of n placeholders; n is at least 1.
func inList(n int) string {
	return "(?" + strings.Repeat(", ?", n-1) + ")"
}
