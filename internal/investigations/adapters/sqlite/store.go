// Package sqlite stores the investigations of internal/investigations in
// SQLite, on the investigations and alert_events tables of migration 0009
// (ADR 0015 §2–§3), their runs and steps on the investigation_runs and
// investigation_steps tables of migration 0013 (ADR 0024 §5, amended by
// ADR 0026), and the deliveries of the runs' reports on the
// investigation_deliveries table of migration 0014 (ADR 0030 §5).
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

var _ investigations.Repository = (*Store)(nil)

// investigationColumns are the columns scanInvestigation reads, in its
// order.
const investigationColumns = `id, project_id, source, dedupe_key, severity, title, incident_ref,
	opened_at, last_event_at, alert_resolved_at`

// errNoInvestigation is returned by Attach for an id with no row. The
// event's foreign key normally refuses such an id first, at the insert;
// this is the backstop if the UPDATE still matches no row.
var errNoInvestigation = errors.New("no such investigation")

// Store implements investigations.Repository, investigations.RunRepository,
// investigations.DeliveryRepository, investigations.RetentionRepository,
// investigations.ScreenReader and investigations.OverviewReader. Writes use
// the write transaction of the caller's Write (ADR 0005 §2); reads run in
// the caller's Write if ctx carries one, else on the reader pool. The reads
// of RetentionRepository are the exception: they need a Write, since they
// decide what it deletes. Errors name the operation only, never a value
// they were given.
type Store struct {
	db *platformsqlite.DB
	// observe, when set by a test, sees every statement run through read
	// and its number of bound values.
	observe func(query string, args int)
	// afterHeader, when set by a test, runs in Detail right after the
	// header row is read, inside the read transaction.
	afterHeader func()
}

// NewStore returns an investigation repository on db.
func NewStore(db *platformsqlite.DB) *Store {
	return &Store{db: db}
}

// read runs fn on one state of the database: the caller's Write when ctx
// carries one, else one read transaction on the reader pool, whose WAL
// snapshot no concurrent Write changes (ADR 0005 §2).
func (s *Store) read(ctx context.Context, fn func(q platformsqlite.Querier) error) error {
	if s.observe != nil {
		run := fn
		fn = func(q platformsqlite.Querier) error { return run(observed{q: q, fn: s.observe}) }
	}
	if q, err := s.db.WriteTx(ctx); err == nil {
		return fn(q)
	}
	tx, err := s.db.Reader().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	return fn(tx)
}

// FindRecent implements investigations.Repository through the index
// investigations_dedupe.
func (s *Store) FindRecent(ctx context.Context, dedupeKey string, since time.Time) (investigations.Investigation, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+investigationColumns+` FROM investigations
		WHERE dedupe_key = ? AND opened_at >= ?
		ORDER BY opened_at DESC, id DESC LIMIT 1`,
		dedupeKey, since)
	inv, err := scanInvestigation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return investigations.Investigation{}, false, nil
	}
	if err != nil {
		return investigations.Investigation{}, false, fmt.Errorf("investigations store: find recent: %w", err)
	}
	return inv, true, nil
}

// Get implements investigations.Repository.
func (s *Store) Get(ctx context.Context, id int64) (investigations.Investigation, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+investigationColumns+" FROM investigations WHERE id = ?", id)
	inv, err := scanInvestigation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return investigations.Investigation{}, false, nil
	}
	if err != nil {
		return investigations.Investigation{}, false, fmt.Errorf("investigations store: get: %w", err)
	}
	return inv, true, nil
}

// Open implements investigations.Repository: the investigation row and its
// first event are inserted on the caller's transaction, and both ids are
// returned (ADR 0024 §7). The first event
// always keeps its payload, since the investigation has no event row yet
// (ADR 0015 §3). The schema refuses an unknown project, source or
// severity, a malformed dedupe key, a NUL and an over-long title or
// incident_ref.
func (s *Store) Open(ctx context.Context, inv investigations.Investigation, first investigations.Event) (id, firstEventID int64, err error) {
	if inv.OpenedAt.IsZero() || inv.LastEventAt.IsZero() || first.At.IsZero() {
		return 0, 0, errors.New("investigations store: open: times must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("investigations store: open: %w", err)
	}
	res, err := q.ExecContext(ctx, `INSERT INTO investigations
		(project_id, source, dedupe_key, severity, title, incident_ref, opened_at, last_event_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		inv.ProjectID, inv.Source, inv.DedupeKey, string(inv.Severity),
		inv.Title, inv.IncidentRef, inv.OpenedAt, inv.LastEventAt)
	if err != nil {
		return 0, 0, fmt.Errorf("investigations store: open: insert investigation: %w", err)
	}
	id, err = res.LastInsertId()
	if err != nil {
		return 0, 0, fmt.Errorf("investigations store: open: %w", err)
	}
	firstEventID, err = insertEvent(ctx, q, id, first, payloadArg(first.Payload))
	if err != nil {
		return 0, 0, fmt.Errorf("investigations store: open: %w", err)
	}
	return id, firstEventID, nil
}

// Attach implements investigations.Repository with three statements on the
// caller's transaction (ADR 0015 §9): one indexed count on
// alert_events_investigation that stops at the MaxStoredPayloads-th row
// decides whether the payload is stored; the event is inserted; the
// investigation's last_event_at, severity and alert_resolved_at are set
// from it.
func (s *Store) Attach(ctx context.Context, id int64, ev investigations.Event) error {
	if ev.At.IsZero() {
		return errors.New("investigations store: attach: At must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("investigations store: attach: %w", err)
	}
	var rows int
	err = q.QueryRowContext(ctx,
		"SELECT count(*) FROM (SELECT 1 FROM alert_events WHERE investigation_id = ? LIMIT ?)",
		id, investigations.MaxStoredPayloads,
	).Scan(&rows)
	if err != nil {
		return fmt.Errorf("investigations store: attach: count events: %w", err)
	}
	var payload any
	if rows < investigations.MaxStoredPayloads {
		payload = payloadArg(ev.Payload)
	}
	if _, err := insertEvent(ctx, q, id, ev, payload); err != nil {
		return fmt.Errorf("investigations store: attach: %w", err)
	}
	res, err := q.ExecContext(ctx, `UPDATE investigations SET last_event_at = ?, severity = ?,
		alert_resolved_at = CASE WHEN ? = 'resolved' THEN coalesce(alert_resolved_at, ?) ELSE NULL END
		WHERE id = ?`,
		ev.At, string(ev.Severity), string(ev.State), ev.At, id)
	if err != nil {
		return fmt.Errorf("investigations store: attach: update investigation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("investigations store: attach: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("investigations store: attach: %w", errNoInvestigation)
	}
	return nil
}

// insertEvent inserts ev as an event of investigation id with payload,
// which is a string or nil (NULL), and returns the event's id.
func insertEvent(ctx context.Context, q platformsqlite.Querier, id int64, ev investigations.Event, payload any) (int64, error) {
	res, err := q.ExecContext(ctx, `INSERT INTO alert_events
		(investigation_id, state, severity, received_at, payload)
		VALUES (?, ?, ?, ?, ?)`,
		id, string(ev.State), string(ev.Severity), ev.At, payload)
	if err != nil {
		return 0, fmt.Errorf("insert event: %w", err)
	}
	eventID, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("insert event: %w", err)
	}
	return eventID, nil
}

// payloadArg returns p as a bind argument: nil for a nil p (NULL), else a
// string, since a []byte binds as a BLOB, which a STRICT TEXT column
// refuses.
func payloadArg(p []byte) any {
	if p == nil {
		return nil
	}
	return string(p)
}

// scanner is a *sql.Row or *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// scanInvestigation reads one row of investigationColumns.
func scanInvestigation(s scanner) (investigations.Investigation, error) {
	var (
		inv              investigations.Investigation
		severity         string
		opened, lastSeen int64
		resolved         sql.NullInt64
	)
	err := s.Scan(&inv.ID, &inv.ProjectID, &inv.Source, &inv.DedupeKey, &severity,
		&inv.Title, &inv.IncidentRef, &opened, &lastSeen, &resolved)
	if err != nil {
		return investigations.Investigation{}, err
	}
	inv.Severity = investigations.Severity(severity)
	inv.OpenedAt = fromMilli(opened)
	inv.LastEventAt = fromMilli(lastSeen)
	if resolved.Valid {
		t := fromMilli(resolved.Int64)
		inv.AlertResolvedAt = &t
	}
	return inv, nil
}

// fromMilli converts a stored time (ADR 0005 §1).
func fromMilli(v int64) time.Time {
	return time.UnixMilli(v).UTC()
}
