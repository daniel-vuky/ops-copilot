package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// The statements of Overview and NewUrgentCount. They are polled, so each
// reads through the index it names (ADR 0031 decision 13).
const (
	// newCountsSQL counts the New findings per band, reading no finding
	// row.
	newCountsSQL = `SELECT count(*) FILTER (WHERE f.severity = 'critical'), count(*) FILTER (WHERE f.severity = 'high'),
	count(*) FILTER (WHERE f.severity = 'medium'), count(*) FILTER (WHERE f.severity = 'low')
FROM cve_findings AS f INDEXED BY cve_findings_new WHERE ` + newExpr

	// newUrgentCountSQL counts the New findings the Sidebar's badge shows
	// (ADR 0031 decision 3), reading no finding row.
	newUrgentCountSQL = `SELECT count(*) FROM cve_findings AS f INDEXED BY cve_findings_new
WHERE ` + newExpr + ` AND f.severity IN ('critical', 'high')`

	// newestFindingsSQL picks the ids of the findings that became New last.
	// It reads cve_findings_new backwards, by scan, and no finding row. The
	// index does not hold the bands in their order, so it sorts the newest
	// scan's group, and the next one's when that holds fewer than 20 (ADR
	// 0031 decision 13). It binds the most ids to return.
	newestFindingsSQL = `SELECT f.id, ` + severityRankExpr + ` AS sev_rank
FROM cve_findings AS f INDEXED BY cve_findings_new
ORDER BY f.new_scan_id DESC, sev_rank, f.id LIMIT ?`

	// recentFindingsSQL joins the findings newestFindingsSQL picks, in the
	// same order.
	recentFindingsSQL = `SELECT f.id, s.finished_at, f.severity, f.advisory_id, f.package, f.installed, f.fixed, f.source,
	f.project_id, p.name, f.state, ` + newExpr + `
FROM (` + newestFindingsSQL + `) AS n JOIN cve_findings AS f ON f.id = n.id
JOIN cve_scans AS s ON s.id = f.new_scan_id JOIN projects AS p ON p.id = f.project_id
ORDER BY f.new_scan_id DESC, n.sev_rank, f.id`
)

// Overview implements cve.Repository with two statements on one state of
// the database.
func (s *Store) Overview(ctx context.Context, limit int) (cve.NewCounts, []cve.RecentFinding, error) {
	if limit < 1 {
		return cve.NewCounts{}, nil, errors.New("cve store: overview: the limit must be at least 1")
	}
	var (
		counts cve.NewCounts
		recent []cve.RecentFinding
	)
	err := s.read(ctx, func(q platformsqlite.Querier) error {
		if err := q.QueryRowContext(ctx, newCountsSQL).
			Scan(&counts.Critical, &counts.High, &counts.Medium, &counts.Low); err != nil {
			return fmt.Errorf("new counts: %w", err)
		}
		var err error
		if recent, err = readRecent(ctx, q, limit); err != nil {
			return fmt.Errorf("recent findings: %w", err)
		}
		return nil
	})
	if err != nil {
		return cve.NewCounts{}, nil, fmt.Errorf("cve store: overview: %w", err)
	}
	return counts, recent, nil
}

// NewUrgentCount implements cve.Repository with one statement.
func (s *Store) NewUrgentCount(ctx context.Context) (int64, error) {
	var n int64
	if err := s.db.Querier(ctx).QueryRowContext(ctx, newUrgentCountSQL).Scan(&n); err != nil {
		return 0, fmt.Errorf("cve store: new urgent count: %w", err)
	}
	return n, nil
}

// readRecent runs recentFindingsSQL.
func readRecent(ctx context.Context, q platformsqlite.Querier, limit int) ([]cve.RecentFinding, error) {
	rows, err := q.QueryContext(ctx, recentFindingsSQL, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []cve.RecentFinding{}
	for rows.Next() {
		var (
			f               cve.RecentFinding
			finished        int64
			severity, state string
			fixed           sql.NullString
		)
		if err := rows.Scan(&f.ID, &finished, &severity, &f.AdvisoryID, &f.Package, &f.Installed, &fixed, &f.Source,
			&f.ProjectID, &f.Project, &state, &f.New); err != nil {
			return nil, err
		}
		f.At = fromMilli(finished)
		f.Severity, f.State = cve.Severity(severity), cve.State(state)
		if fixed.Valid {
			f.Fixed = &fixed.String
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
