package sqlite

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

var _ investigations.RetentionRepository = (*Store)(nil)

// idsPerStatement is the most ids one statement of the retention job
// binds.
const idsPerStatement = 100

// The statements of the retention job (ADR 0032 §5–§7). ?1 is before and
// ?2 the limit; the ones that end in IN take an inList.
const (
	// oldInvestigationsSQL reads investigations_opened in its own order. An
	// investigation still at work is left out here, not afterwards, so it
	// takes no place in the batch.
	oldInvestigationsSQL = `SELECT i.id FROM investigations i
		WHERE i.opened_at < ?1
		AND NOT EXISTS (SELECT 1 FROM investigation_runs r
			WHERE r.investigation_id = i.id AND r.state IN ('queued', 'investigating'))
		AND NOT EXISTS (SELECT 1 FROM investigation_runs r
			JOIN investigation_deliveries d ON d.run_id = r.id
			JOIN notification_sends s ON s.notification_id = d.notification_id
			WHERE r.investigation_id = i.id AND s.state IN ('queued', 'retrying'))
		ORDER BY i.opened_at, i.id LIMIT ?2`

	reportNotificationsSQL = `SELECT d.notification_id FROM investigation_runs r
		JOIN investigation_deliveries d ON d.run_id = r.id
		WHERE d.notification_id IS NOT NULL AND r.investigation_id IN `

	deleteInvestigationsSQL = `DELETE FROM investigations WHERE id IN `

	clearPayloadsSQL = `UPDATE alert_events SET payload = NULL WHERE id IN (
		SELECT id FROM alert_events WHERE payload IS NOT NULL AND received_at < ?1
		ORDER BY received_at, id LIMIT ?2)`
)

// OldInvestigations implements investigations.RetentionRepository.
func (s *Store) OldInvestigations(ctx context.Context, before time.Time, limit int) ([]int64, error) {
	const op = "old investigations"
	if err := checkBatch(before, limit); err != nil {
		return nil, wrapErr(op, err)
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return nil, wrapErr(op, err)
	}
	ids, err := queryAll(ctx, q, scanID, oldInvestigationsSQL, before, limit)
	return ids, wrapErr(op, err)
}

// ReportNotifications implements investigations.RetentionRepository. A
// resend is a delivery like the automatic one, so its notification is
// among them.
func (s *Store) ReportNotifications(ctx context.Context, investigationIDs []int64) ([]int64, error) {
	const op = "report notifications"
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return nil, wrapErr(op, err)
	}
	out := []int64{}
	for chunk := range slices.Chunk(investigationIDs, idsPerStatement) {
		ids, err := queryAll(ctx, q, scanID, reportNotificationsSQL+inList(len(chunk)), idArgs(chunk)...)
		if err != nil {
			return nil, wrapErr(op, err)
		}
		out = append(out, ids...)
	}
	return out, nil
}

// DeleteInvestigations implements investigations.RetentionRepository.
// Events, runs, steps and deliveries go by cascade and are not counted;
// the notifications of the deliveries stay.
func (s *Store) DeleteInvestigations(ctx context.Context, ids []int64) (int, error) {
	const op = "delete investigations"
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, wrapErr(op, err)
	}
	total := 0
	for chunk := range slices.Chunk(ids, idsPerStatement) {
		res, err := q.ExecContext(ctx, deleteInvestigationsSQL+inList(len(chunk)), idArgs(chunk)...)
		if err != nil {
			return 0, wrapErr(op, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, wrapErr(op, err)
		}
		total += int(n)
	}
	return total, nil
}

// ClearPayloads sets the payload of at most limit events received before
// before to NULL, the oldest first, and returns how many it cleared. The
// event row and its other columns stay, so a run still names its event and
// the bound of stored payloads, which counts rows, is not reopened (ADR
// 0015 §2–§3, ADR 0032 §5). It runs in the caller's Write.
func (s *Store) ClearPayloads(ctx context.Context, before time.Time, limit int) (int, error) {
	const op = "clear payloads"
	if err := checkBatch(before, limit); err != nil {
		return 0, wrapErr(op, err)
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, wrapErr(op, err)
	}
	res, err := q.ExecContext(ctx, clearPayloadsSQL, before, limit)
	if err != nil {
		return 0, wrapErr(op, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, wrapErr(op, err)
	}
	return int(n), nil
}

// checkBatch refuses a zero before and a limit below 1: SQLite reads a
// negative LIMIT as no limit.
func checkBatch(before time.Time, limit int) error {
	if before.IsZero() {
		return errors.New("before must be set")
	}
	if limit < 1 {
		return errors.New("limit must be at least 1")
	}
	return nil
}

// inList returns a parenthesised list of n placeholders; n is at least 1.
func inList(n int) string {
	return "(?" + strings.Repeat(", ?", n-1) + ")"
}

// idArgs returns ids as bind arguments.
func idArgs(ids []int64) []any {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return args
}

// scanID reads a row of one id.
func scanID(row scanner) (int64, error) {
	var id int64
	err := row.Scan(&id)
	return id, err
}
