package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

var _ investigations.RunRepository = (*Store)(nil)

// runColumns are the columns scanRun reads, in its order.
const runColumns = `id, investigation_id, number, alert_event_id, origin, requested_by, state, end_reason,
	job_id, stopped_by, stop_requested_at, tokens, turns, running_ms, created_at, started_at, finished_at,
	summary, finding, fix, fix_kind, steps_omitted`

// errNoRun is returned by the writes that need an existing run when the
// id matches no row.
var errNoRun = errors.New("no such run")

// InsertRun implements investigations.RunRepository with one statement on
// the caller's transaction: the number is one more than the
// investigation's highest, read through investigation_runs_number in the
// same INSERT. The schema refuses an unknown investigation, origin or
// event, and requested_by set other than exactly for a rerun.
func (s *Store) InsertRun(ctx context.Context, r investigations.NewRun) (investigations.Run, error) {
	if r.At.IsZero() {
		return investigations.Run{}, errors.New("investigations store: insert run: At must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return investigations.Run{}, fmt.Errorf("investigations store: insert run: %w", err)
	}
	row := q.QueryRowContext(ctx, `INSERT INTO investigation_runs
		(investigation_id, number, alert_event_id, origin, requested_by, state, created_at)
		SELECT ?, coalesce(max(number), 0) + 1, ?, ?, ?, 'queued', ?
		FROM investigation_runs WHERE investigation_id = ?
		RETURNING `+runColumns,
		r.InvestigationID, r.AlertEventID, string(r.Origin), nullText(r.RequestedBy), r.At, r.InvestigationID)
	run, err := scanRun(row)
	if err != nil {
		return investigations.Run{}, fmt.Errorf("investigations store: insert run: %w", err)
	}
	return run, nil
}

// SetJob implements investigations.RunRepository.
func (s *Store) SetJob(ctx context.Context, runID, jobID int64) error {
	if jobID <= 0 {
		return errors.New("investigations store: set job: job id must be positive")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("investigations store: set job: %w", err)
	}
	res, err := q.ExecContext(ctx, "UPDATE investigation_runs SET job_id = ? WHERE id = ?", jobID, runID)
	if err := oneRow(res, err); err != nil {
		return fmt.Errorf("investigations store: set job: %w", err)
	}
	return nil
}

// GetRun implements investigations.RunRepository.
func (s *Store) GetRun(ctx context.Context, id int64) (investigations.Run, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+runColumns+" FROM investigation_runs WHERE id = ?", id)
	return runResult(row, "get run")
}

// RunByNumber implements investigations.RunRepository through
// investigation_runs_number.
func (s *Store) RunByNumber(ctx context.Context, investigationID int64, number int) (investigations.Run, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+runColumns+" FROM investigation_runs WHERE investigation_id = ? AND number = ?",
		investigationID, number)
	return runResult(row, "run by number")
}

// LatestRun implements investigations.RunRepository through
// investigation_runs_number.
func (s *Store) LatestRun(ctx context.Context, investigationID int64) (investigations.Run, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+runColumns+` FROM investigation_runs WHERE investigation_id = ?
		ORDER BY number DESC LIMIT 1`, investigationID)
	return runResult(row, "latest run")
}

// RequestStop implements investigations.RunRepository with one statement:
// both columns keep their values when stop_requested_at is already set,
// so the row still matches and an unknown run is told apart.
func (s *Store) RequestStop(ctx context.Context, runID int64, email string, at time.Time) error {
	if email == "" || at.IsZero() {
		return errors.New("investigations store: request stop: email and time must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("investigations store: request stop: %w", err)
	}
	res, err := q.ExecContext(ctx, `UPDATE investigation_runs SET
		stopped_by = CASE WHEN stop_requested_at IS NULL THEN ? ELSE stopped_by END,
		stop_requested_at = coalesce(stop_requested_at, ?)
		WHERE id = ?`, email, at, runID)
	if err := oneRow(res, err); err != nil {
		return fmt.Errorf("investigations store: request stop: %w", err)
	}
	return nil
}

// Start implements investigations.RunRepository with two statements: the
// run's UPDATE, then, only when it matched, the delete of its steps.
func (s *Store) Start(ctx context.Context, runID int64, at time.Time) (bool, error) {
	if at.IsZero() {
		return false, errors.New("investigations store: start: time must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("investigations store: start: %w", err)
	}
	res, err := q.ExecContext(ctx, `UPDATE investigation_runs SET state = 'investigating',
		started_at = coalesce(started_at, ?), steps_omitted = 0,
		summary = NULL, finding = NULL, fix = NULL, fix_kind = NULL
		WHERE id = ? AND state IN ('queued', 'investigating')`, at, runID)
	ok, err := matched(res, err)
	if err != nil || !ok {
		return false, wrapErr("start", err)
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM investigation_steps WHERE run_id = ?", runID); err != nil {
		return false, fmt.Errorf("investigations store: start: delete steps: %w", err)
	}
	return true, nil
}

// Record implements investigations.RunRepository: one UPDATE adds the
// spend and the omitted count and sets the finding when asked and the run
// is not final (a final run's finding is no longer provisional), then each
// step is inserted with the next seq, read through investigation_steps_seq
// in the same INSERT.
func (s *Store) Record(ctx context.Context, runID int64, u investigations.RunUpdate) error {
	if u.AddSpend.Tokens < 0 || u.AddSpend.Turns < 0 || u.AddSpend.Running < 0 || u.AddOmitted < 0 {
		return errors.New("investigations store: record: additions must not be negative")
	}
	for _, st := range u.Steps {
		if st.At.IsZero() {
			return errors.New("investigations store: record: step time must be set")
		}
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("investigations store: record: %w", err)
	}
	res, err := q.ExecContext(ctx, `UPDATE investigation_runs SET
		tokens = tokens + ?, turns = turns + ?, running_ms = running_ms + ?,
		steps_omitted = steps_omitted + ?,
		finding = CASE WHEN ? AND state IN ('queued', 'investigating') THEN ? ELSE finding END
		WHERE id = ?`,
		u.AddSpend.Tokens, u.AddSpend.Turns, u.AddSpend.Running.Milliseconds(), u.AddOmitted,
		u.SetFinding, nullText(u.Finding), runID)
	if err := oneRow(res, err); err != nil {
		return fmt.Errorf("investigations store: record: %w", err)
	}
	for _, st := range u.Steps {
		_, err := q.ExecContext(ctx, `INSERT INTO investigation_steps
			(run_id, seq, tool, arguments, outcome, answer, duration_ms, called_at)
			SELECT ?, coalesce(max(seq), 0) + 1, ?, ?, ?, ?, ?, ?
			FROM investigation_steps WHERE run_id = ?`,
			runID, st.Tool, st.Arguments, st.Outcome, st.Answer, st.Duration.Milliseconds(), st.At, runID)
		if err != nil {
			return fmt.Errorf("investigations store: record: insert step: %w", err)
		}
	}
	return nil
}

// Requeue implements investigations.RunRepository.
func (s *Store) Requeue(ctx context.Context, runID int64) (bool, error) {
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("investigations store: requeue: %w", err)
	}
	res, err := q.ExecContext(ctx,
		"UPDATE investigation_runs SET state = 'queued' WHERE id = ? AND state = 'investigating'", runID)
	ok, err := matched(res, err)
	return ok, wrapErr("requeue", err)
}

// Finish implements investigations.RunRepository with one statement. Every
// SET expression reads the row as it was, so the budget summary is set
// only over a finding the run already had.
func (s *Store) Finish(ctx context.Context, runID int64, f investigations.Finish) (bool, error) {
	if !f.State.Final() || f.At.IsZero() {
		return false, errors.New("investigations store: finish: state must be final and time set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("investigations store: finish: %w", err)
	}
	hasReport := f.Report != nil
	var r investigations.Report
	if hasReport {
		r = *f.Report
	}
	budget := nullText(f.BudgetSummary)
	res, err := q.ExecContext(ctx, `UPDATE investigation_runs SET
		state = ?, end_reason = ?, finished_at = ?,
		summary = CASE WHEN ? THEN ? WHEN ? IS NOT NULL AND finding IS NOT NULL THEN ? ELSE summary END,
		finding = CASE WHEN ? THEN ? ELSE finding END,
		fix = CASE WHEN ? THEN ? ELSE fix END,
		fix_kind = CASE WHEN ? THEN ? ELSE fix_kind END
		WHERE id = ? AND state IN ('queued', 'investigating')`,
		string(f.State), nullText(string(f.Reason)), f.At,
		hasReport, nullText(r.Summary), budget, budget,
		hasReport, nullText(r.Finding),
		hasReport, nullText(r.Fix),
		hasReport, nullText(string(r.FixKind)),
		runID)
	ok, err := matched(res, err)
	return ok, wrapErr("finish", err)
}

// resetInvestigatingSQL is ResetInvestigating's statement. SQLite uses a
// partial index only when the WHERE clause names the index's own
// condition, so it repeats state IN ('queued', 'investigating'), which
// lets it read investigation_runs_open instead of scanning the table.
const resetInvestigatingSQL = `UPDATE investigation_runs SET state = 'queued'
	WHERE state IN ('queued', 'investigating') AND state = 'investigating'`

// ResetInvestigating implements investigations.RunRepository through the
// partial index investigation_runs_open.
func (s *Store) ResetInvestigating(ctx context.Context) (int64, error) {
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("investigations store: reset investigating: %w", err)
	}
	res, err := q.ExecContext(ctx, resetInvestigatingSQL)
	if err != nil {
		return 0, fmt.Errorf("investigations store: reset investigating: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("investigations store: reset investigating: %w", err)
	}
	return n, nil
}

// RerunEvent implements investigations.RunRepository with one statement:
// both lookups walk alert_events_investigation from the newest row.
func (s *Store) RerunEvent(ctx context.Context, investigationID int64) (int64, error) {
	var id sql.NullInt64
	err := s.db.Querier(ctx).QueryRowContext(ctx, `SELECT coalesce(
		(SELECT id FROM alert_events
			WHERE investigation_id = ? AND state = 'firing' AND payload IS NOT NULL
			ORDER BY id DESC LIMIT 1),
		(SELECT max(id) FROM alert_events WHERE investigation_id = ?))`,
		investigationID, investigationID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("investigations store: rerun event: %w", err)
	}
	if !id.Valid {
		return 0, errors.New("investigations store: rerun event: the investigation has no event")
	}
	return id.Int64, nil
}

// EventPayload implements investigations.RunRepository.
func (s *Store) EventPayload(ctx context.Context, eventID int64) ([]byte, bool, error) {
	var p sql.NullString
	err := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT payload FROM alert_events WHERE id = ?", eventID).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("investigations store: event payload: %w", err)
	}
	if !p.Valid {
		return nil, false, nil
	}
	return []byte(p.String), true, nil
}

// Steps implements investigations.RunRepository through
// investigation_steps_seq.
func (s *Store) Steps(ctx context.Context, runID int64) ([]investigations.StoredStep, error) {
	rows, err := s.db.Querier(ctx).QueryContext(ctx, `SELECT tool, arguments, outcome, answer, duration_ms, called_at
		FROM investigation_steps WHERE run_id = ? ORDER BY seq`, runID)
	if err != nil {
		return nil, fmt.Errorf("investigations store: steps: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []investigations.StoredStep
	for rows.Next() {
		var (
			st             investigations.StoredStep
			durationMs, at int64
		)
		if err := rows.Scan(&st.Tool, &st.Arguments, &st.Outcome, &st.Answer, &durationMs, &at); err != nil {
			return nil, fmt.Errorf("investigations store: steps: %w", err)
		}
		st.Duration = time.Duration(durationMs) * time.Millisecond
		st.At = fromMilli(at)
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("investigations store: steps: %w", err)
	}
	return out, nil
}

// runResult turns the row of a run lookup into GetRun's answer.
func runResult(row *sql.Row, op string) (investigations.Run, bool, error) {
	r, err := scanRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return investigations.Run{}, false, nil
	}
	if err != nil {
		return investigations.Run{}, false, fmt.Errorf("investigations store: %s: %w", op, err)
	}
	return r, true, nil
}

// scanRun reads one row of runColumns.
func scanRun(s scanner) (investigations.Run, error) {
	var (
		r                                       investigations.Run
		number, runningMs, created, omitted     int64
		origin, state                           string
		requestedBy, endReason, stoppedBy       sql.NullString
		summary, finding, fix, fixKind          sql.NullString
		jobID, stopRequested, started, finished sql.NullInt64
	)
	err := s.Scan(&r.ID, &r.InvestigationID, &number, &r.AlertEventID, &origin, &requestedBy, &state, &endReason,
		&jobID, &stoppedBy, &stopRequested, &r.Spend.Tokens, &r.Spend.Turns, &runningMs, &created, &started, &finished,
		&summary, &finding, &fix, &fixKind, &omitted)
	if err != nil {
		return investigations.Run{}, err
	}
	r.Number = int(number)
	r.Origin = investigations.Origin(origin)
	r.RequestedBy = requestedBy.String
	r.State = investigations.RunState(state)
	r.EndReason = investigations.EndReason(endReason.String)
	r.JobID = jobID.Int64
	r.StoppedBy = stoppedBy.String
	r.StopRequestedAt = optionalTime(stopRequested)
	r.Spend.Running = time.Duration(runningMs) * time.Millisecond
	r.CreatedAt = fromMilli(created)
	r.StartedAt = optionalTime(started)
	r.FinishedAt = optionalTime(finished)
	r.Report = investigations.Report{
		Summary: summary.String,
		Finding: finding.String,
		Fix:     fix.String,
		FixKind: investigations.FixKind(fixKind.String),
	}
	r.StepsOmitted = int(omitted)
	return r, nil
}

// optionalTime converts a nullable stored time: nil for NULL.
func optionalTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMilli(v.Int64)
	return &t
}

// nullText returns s as a bind argument: nil (NULL) for "", else s.
func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// matched reports whether an UPDATE matched a row.
func matched(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// oneRow fails unless an UPDATE matched a row.
func oneRow(res sql.Result, err error) error {
	ok, err := matched(res, err)
	if err != nil {
		return err
	}
	if !ok {
		return errNoRun
	}
	return nil
}

// wrapErr names op in a non-nil err; nil stays nil.
func wrapErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("investigations store: %s: %w", op, err)
}
