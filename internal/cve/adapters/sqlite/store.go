package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

var _ cve.Repository = (*Store)(nil)

// batchSize is the most rows or ids one multi-row statement writes (ADR
// 0020 decision 11, ADR 0018 decision 8).
const batchSize = 100

// latestOKExpr is the id of the latest ok scan, or 0 when there is none;
// no finding has new_scan_id 0, so New is then false everywhere (ADR 0020
// decision 12). The scan with the highest id is the latest: ids grow with
// every insert (AUTOINCREMENT).
const latestOKExpr = `coalesce((SELECT id FROM cve_scans WHERE outcome = 'ok' ORDER BY id DESC LIMIT 1), 0)`

// newExpr says whether the finding aliased f is New (ADR 0020 decision
// 12).
const newExpr = `f.state = 'open' AND f.new_scan_id = ` + latestOKExpr

// The cve_scans statements (ADR 0020 decisions 3.2, 11.1, 14 and 16).
const (
	scanRowQuery = `SELECT id, job_id, started_at, finished_at, outcome,
	projects, packages, advisories, new_count, resolved_count
FROM cve_scans WHERE job_id = ?`
	insertScanSQL = `INSERT INTO cve_scans (job_id, started_at, finished_at, outcome,
	projects, packages, advisories, new_count, resolved_count) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	latestOKQuery = `SELECT id FROM cve_scans WHERE outcome = 'ok' ORDER BY id DESC LIMIT 1`
	// scanStatusQuery reads the latest ok scan's finished_at and, when the
	// newest row failed, its finished_at, in one statement.
	scanStatusQuery = `SELECT
	(SELECT finished_at FROM cve_scans WHERE outcome = 'ok' ORDER BY id DESC LIMIT 1),
	(SELECT CASE WHEN outcome = 'failed' THEN finished_at END FROM cve_scans ORDER BY id DESC LIMIT 1)`
)

// The ignore and reopen statements (ADR 0020 decision 12). Each sets the
// state and every column its CHECKs tie to it in one statement.
const (
	setIgnoredSQL = `UPDATE cve_findings SET state = 'ignored', ignored_at = ?, ignored_by = ?, ignore_reason = ?,
	updated_at = ? WHERE id = ?`
	setReopenedSQL = `UPDATE cve_findings SET state = ?, resolved_at = ?,
	ignored_at = NULL, ignored_by = NULL, ignore_reason = NULL, updated_at = ? WHERE id = ?`
)

// projectCountsQuery counts each project's open and New findings on the
// cve_findings_state index (ADR 0020 decision 16).
const projectCountsQuery = `SELECT project_id, count(*), sum(new_scan_id = ` + latestOKExpr + `)
FROM cve_findings WHERE state = 'open' GROUP BY project_id ORDER BY project_id`

// Store implements cve.Repository on the tables of migration 0012. Writes
// use the write transaction of the caller's Write (ADR 0005 §2); reads
// run in the caller's Write if ctx carries one, else on the reader pool.
type Store struct {
	db *platformsqlite.DB
	// observe, when set by a test, sees every statement run on the write
	// transaction or through read, and its number of bound values.
	observe func(query string, args int)
}

// NewStore returns a CVE repository on db.
func NewStore(db *platformsqlite.DB) *Store {
	return &Store{db: db}
}

// writeTx returns the write transaction ctx carries, or an error matching
// store.ErrNoWriteTx.
func (s *Store) writeTx(ctx context.Context) (platformsqlite.Querier, error) {
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return nil, err
	}
	if s.observe != nil {
		return observed{q: q, fn: s.observe}, nil
	}
	return q, nil
}

// read runs fn on one state of the database: the caller's Write when ctx
// carries one, else one read transaction on the reader pool, whose WAL
// snapshot no concurrent Write changes.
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

// observed reports each statement to fn before running it on q.
type observed struct {
	q  platformsqlite.Querier
	fn func(query string, args int)
}

func (o observed) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	o.fn(query, len(args))
	return o.q.ExecContext(ctx, query, args...)
}

func (o observed) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	o.fn(query, len(args))
	return o.q.QueryContext(ctx, query, args...)
}

func (o observed) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	o.fn(query, len(args))
	return o.q.QueryRowContext(ctx, query, args...)
}

// ScanRow implements cve.Repository: the row of job jobID, on the unique
// job_id index, in or out of a Write.
func (s *Store) ScanRow(ctx context.Context, jobID int64) (cve.ScanRow, bool, error) {
	var (
		r                                    cve.ScanRow
		started, finished                    int64
		projects, packages, advisories, n, d sql.NullInt64
	)
	err := s.db.Querier(ctx).QueryRowContext(ctx, scanRowQuery, jobID).Scan(&r.ID, &r.JobID, &started, &finished,
		&r.Outcome, &projects, &packages, &advisories, &n, &d)
	if errors.Is(err, sql.ErrNoRows) {
		return cve.ScanRow{}, false, nil
	}
	if err != nil {
		return cve.ScanRow{}, false, fmt.Errorf("cve store: scan row: %w", err)
	}
	if r.Outcome != cve.OutcomeOK && r.Outcome != cve.OutcomeFailed {
		return cve.ScanRow{}, false, fmt.Errorf("cve store: scan row: scan %d has an unknown outcome", r.ID)
	}
	r.StartedAt, r.FinishedAt = fromMilli(started), fromMilli(finished)
	r.Projects, r.Packages, r.Advisories = intOf(projects), intOf(packages), intOf(advisories)
	r.NewCount, r.ResolvedCount = intOf(n), intOf(d)
	return r, true, nil
}

// InsertScan implements cve.Repository. An ok row must carry all five
// counts and a failed one none (ADR 0020 decision 15).
func (s *Store) InsertScan(ctx context.Context, r cve.ScanRow) (int64, error) {
	if err := checkScanRow(r); err != nil {
		return 0, fmt.Errorf("cve store: insert scan: %w", err)
	}
	q, err := s.writeTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("cve store: insert scan: %w", err)
	}
	res, err := q.ExecContext(ctx, insertScanSQL, r.JobID, r.StartedAt, r.FinishedAt, r.Outcome,
		nullInt(r.Projects), nullInt(r.Packages), nullInt(r.Advisories), nullInt(r.NewCount), nullInt(r.ResolvedCount))
	if err != nil {
		return 0, fmt.Errorf("cve store: insert scan: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("cve store: insert scan: %w", err)
	}
	return id, nil
}

// checkScanRow checks r's outcome, times and counts.
func checkScanRow(r cve.ScanRow) error {
	if r.StartedAt.IsZero() || r.FinishedAt.IsZero() {
		return errors.New("the scan's times must be set")
	}
	counts := []*int{r.Projects, r.Packages, r.Advisories, r.NewCount, r.ResolvedCount}
	switch r.Outcome {
	case cve.OutcomeOK:
		for _, c := range counts {
			if c == nil || *c < 0 {
				return errors.New("an ok scan needs five counts of at least 0")
			}
		}
	case cve.OutcomeFailed:
		for _, c := range counts {
			if c != nil {
				return errors.New("a failed scan has no counts")
			}
		}
	default:
		return errors.New("unknown scan outcome")
	}
	return nil
}

// LatestOK implements cve.Repository, in the caller's Write.
func (s *Store) LatestOK(ctx context.Context) (int64, bool, error) {
	q, err := s.writeTx(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("cve store: latest ok scan: %w", err)
	}
	var id int64
	err = q.QueryRowContext(ctx, latestOKQuery).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("cve store: latest ok scan: %w", err)
	}
	return id, true, nil
}

// ScanStatus implements cve.Repository with one statement.
func (s *Store) ScanStatus(ctx context.Context) (cve.ScanStatus, error) {
	var last, failed sql.NullInt64
	if err := s.db.Querier(ctx).QueryRowContext(ctx, scanStatusQuery).Scan(&last, &failed); err != nil {
		return cve.ScanStatus{}, fmt.Errorf("cve store: scan status: %w", err)
	}
	return cve.ScanStatus{LastAt: timeOf(last), FailedAt: timeOf(failed)}, nil
}

// SetIgnored implements cve.Repository: the state and the three ignore
// columns in one statement (ADR 0020 decision 12); resolved_at is kept. A
// missing finding gives an error matching cve.ErrNotFound.
func (s *Store) SetIgnored(ctx context.Context, id int64, at time.Time, by, reason string) error {
	if at.IsZero() || by == "" || reason == "" {
		return errors.New("cve store: set ignored: the time, member and reason must be set")
	}
	q, err := s.writeTx(ctx)
	if err != nil {
		return fmt.Errorf("cve store: set ignored: %w", err)
	}
	res, err := q.ExecContext(ctx, setIgnoredSQL, at, by, reason, at, id)
	if err != nil {
		return fmt.Errorf("cve store: set ignored: %w", err)
	}
	return changedOne(res, id, "set ignored")
}

// SetReopened implements cve.Repository: the state, resolved_at and the
// cleared ignore columns in one statement (ADR 0020 decision 12). state
// is cve.Open with a nil resolvedAt, or cve.Resolved with one set; at,
// the caller's clock (ADR 0005 §1), is its updated_at. A missing finding
// gives an error matching cve.ErrNotFound.
func (s *Store) SetReopened(ctx context.Context, id int64, state cve.State, resolvedAt *time.Time,
	at time.Time,
) error {
	if at.IsZero() {
		return errors.New("cve store: set reopened: at must be set")
	}
	switch {
	case state == cve.Open && resolvedAt == nil:
	case state == cve.Resolved && resolvedAt != nil && !resolvedAt.IsZero():
	default:
		return errors.New("cve store: set reopened: want open without resolved_at or resolved with it")
	}
	q, err := s.writeTx(ctx)
	if err != nil {
		return fmt.Errorf("cve store: set reopened: %w", err)
	}
	res, err := q.ExecContext(ctx, setReopenedSQL, string(state), nullTime(resolvedAt), at, id)
	if err != nil {
		return fmt.Errorf("cve store: set reopened: %w", err)
	}
	return changedOne(res, id, "set reopened")
}

// changedOne fails with cve.ErrNotFound unless res changed a row.
func changedOne(res sql.Result, id int64, op string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("cve store: %s: %w", op, err)
	}
	if n == 0 {
		return fmt.Errorf("cve store: %s: finding %d: %w", op, id, cve.ErrNotFound)
	}
	return nil
}

// ProjectCounts implements cve.Repository with one grouped statement.
func (s *Store) ProjectCounts(ctx context.Context) ([]cve.ProjectCount, error) {
	rows, err := s.db.Querier(ctx).QueryContext(ctx, projectCountsQuery)
	if err != nil {
		return nil, fmt.Errorf("cve store: project counts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []cve.ProjectCount{}
	for rows.Next() {
		var c cve.ProjectCount
		if err := rows.Scan(&c.ProjectID, &c.Open, &c.New); err != nil {
			return nil, fmt.Errorf("cve store: project counts: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cve store: project counts: %w", err)
	}
	return out, nil
}

// placeholders returns n comma-separated copies of group, such as
// "(?, ?), (?, ?)" for group "(?, ?)" and n 2.
func placeholders(n int, group string) string {
	var b strings.Builder
	b.Grow(n * (len(group) + 2))
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(group)
	}
	return b.String()
}

// fromMilli converts a stored time (ADR 0005 §1).
func fromMilli(v int64) time.Time {
	return time.UnixMilli(v).UTC()
}

// timeOf converts a nullable stored time.
func timeOf(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMilli(v.Int64)
	return &t
}

// nullTime binds t, or NULL when nil.
func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// intOf converts a nullable count.
func intOf(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int64)
	return &n
}

// nullInt binds n, or NULL when nil.
func nullInt(n *int) any {
	if n == nil {
		return nil
	}
	return *n
}
