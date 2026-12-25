package sqlite

import (
	"context"
	"errors"
	"fmt"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

var _ investigations.DeliveryRepository = (*Store)(nil)

const (
	// latestFinishedRunSQL walks investigation_runs_number from the
	// investigation's highest number down to the first run that has a
	// report to send (ADR 0030 §6).
	latestFinishedRunSQL = `SELECT ` + runColumns + ` FROM investigation_runs
		WHERE investigation_id = ? AND state IN ('reported', 'failed', 'stopped') AND summary IS NOT NULL
		ORDER BY number DESC LIMIT 1`

	// sendPendingSQL finds the run's latest delivery through
	// investigation_deliveries_run, then its sends through
	// notification_sends_notification. With no delivery, or one whose
	// notification is gone, the subquery is NULL and matches no send.
	sendPendingSQL = `SELECT EXISTS (SELECT 1 FROM notification_sends
		WHERE notification_id = (SELECT notification_id FROM investigation_deliveries
			WHERE run_id = ? ORDER BY id DESC LIMIT 1)
		AND state IN ('queued', 'retrying'))`
)

// InsertDelivery implements investigations.DeliveryRepository with one
// statement on the caller's transaction. The schema refuses an unknown run
// or notification and a second automatic delivery of the run.
func (s *Store) InsertDelivery(ctx context.Context, d investigations.NewDelivery) error {
	if d.RunID <= 0 || d.NotificationID <= 0 || d.At.IsZero() {
		return errors.New("investigations store: insert delivery: ids must be positive and At set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("investigations store: insert delivery: %w", err)
	}
	_, err = q.ExecContext(ctx, `INSERT INTO investigation_deliveries
		(run_id, notification_id, requested_by, created_at) VALUES (?, ?, ?, ?)`,
		d.RunID, d.NotificationID, nullText(d.RequestedBy), d.At)
	return wrapErr("insert delivery", err)
}

// LatestFinishedRun implements investigations.DeliveryRepository through
// investigation_runs_number.
func (s *Store) LatestFinishedRun(ctx context.Context, investigationID int64) (investigations.Run, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx, latestFinishedRunSQL, investigationID)
	return runResult(row, "latest finished run")
}

// SendPending implements investigations.DeliveryRepository with one
// statement.
func (s *Store) SendPending(ctx context.Context, runID int64) (bool, error) {
	var pending bool
	if err := s.db.Querier(ctx).QueryRowContext(ctx, sendPendingSQL, runID).Scan(&pending); err != nil {
		return false, fmt.Errorf("investigations store: send pending: %w", err)
	}
	return pending, nil
}
