package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// summaryColumns are the columns scanSummary reads, in its order: i is the
// investigation, p its project and r its latest run.
const summaryColumns = `i.id, i.severity, i.title, i.source, i.project_id, p.name, i.opened_at, r.state, r.number`

// latestMatch joins the latest run r of investigation i, the one with the
// highest number (ADR 0024 §6), found through investigation_runs_number.
// latestJoin also keeps an investigation that has no run.
const (
	latestMatch = `JOIN investigation_runs r ON r.investigation_id = i.id
	AND r.number = (SELECT max(m.number) FROM investigation_runs m WHERE m.investigation_id = i.id)`
	latestJoin = `LEFT ` + latestMatch
)

// listPage orders a list statement and cuts its page (ADR 0027 decision
// 3). It binds the page size and the offset.
const listPage = `
ORDER BY i.opened_at DESC, i.id DESC LIMIT ? OFFSET ?`

// The statements of List. Only the latest run of an investigation can be
// open (ADR 0024 §9), so the open ones are read through the partial index
// investigation_runs_open, which needs its own condition in the WHERE
// clause.
const (
	// countsSQL counts the investigations of FilterAll, FilterOpen and
	// FilterFailed.
	countsSQL = `SELECT (SELECT count(*) FROM investigations),
	(SELECT count(*) FROM investigation_runs INDEXED BY investigation_runs_open
		WHERE state IN ('queued', 'investigating')),
	(SELECT count(*) FROM investigation_runs f WHERE f.state = 'failed'
		AND f.number = (SELECT max(m.number) FROM investigation_runs m WHERE m.investigation_id = f.investigation_id))`

	listAllSQL = `SELECT ` + summaryColumns + `
FROM investigations i JOIN projects p ON p.id = i.project_id
` + latestJoin + listPage

	listFailedSQL = `SELECT ` + summaryColumns + `
FROM investigations i JOIN projects p ON p.id = i.project_id
` + latestMatch + `
WHERE r.state = 'failed'` + listPage

	listOpenSQL = `SELECT ` + summaryColumns + `
FROM investigation_runs r INDEXED BY investigation_runs_open
JOIN investigations i ON i.id = r.investigation_id JOIN projects p ON p.id = i.project_id
WHERE r.state IN ('queued', 'investigating')` + listPage
)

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

// List returns one page of the investigations q selects, with the counts
// of every filter (ADR 0027 decision 3): two statements on one state of
// the database. An unknown filter or a negative offset fails before any
// statement.
func (s *Store) List(ctx context.Context, q investigations.ListQuery) (investigations.ListPage, error) {
	if q.Offset < 0 {
		return investigations.ListPage{}, errors.New("investigations store: list: the offset must not be negative")
	}
	var (
		page  investigations.ListPage
		query string
		total *int64
	)
	switch q.Filter {
	case investigations.FilterAll:
		query, total = listAllSQL, &page.Counts.All
	case investigations.FilterOpen:
		query, total = listOpenSQL, &page.Counts.Open
	case investigations.FilterFailed:
		query, total = listFailedSQL, &page.Counts.Failed
	default:
		return investigations.ListPage{}, errors.New("investigations store: list: unknown filter")
	}
	err := s.read(ctx, func(db platformsqlite.Querier) error {
		c := &page.Counts
		if err := db.QueryRowContext(ctx, countsSQL).Scan(&c.All, &c.Open, &c.Failed); err != nil {
			return fmt.Errorf("counts: %w", err)
		}
		var err error
		page.Items, err = listItems(ctx, db, query, q.Offset)
		return err
	})
	if err != nil {
		return investigations.ListPage{}, fmt.Errorf("investigations store: list: %w", err)
	}
	page.Total = *total
	return page, nil
}

// listItems runs query, one of the list statements, and returns its page
// after the first offset rows; an empty page is not nil.
func listItems(ctx context.Context, q platformsqlite.Querier, query string, offset int64) ([]investigations.Summary, error) {
	rows, err := q.QueryContext(ctx, query, investigations.ListPageSize, offset)
	if err != nil {
		return nil, fmt.Errorf("page: %w", err)
	}
	defer func() { _ = rows.Close() }()
	items := []investigations.Summary{}
	for rows.Next() {
		sum, err := scanSummary(rows)
		if err != nil {
			return nil, fmt.Errorf("page: %w", err)
		}
		items = append(items, sum)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("page: %w", err)
	}
	return items, nil
}

// scanSummary reads one row of summaryColumns, then the columns after them
// into extra. State and LatestRun stay "" and 0 when the row has no run.
func scanSummary(row scanner, extra ...any) (investigations.Summary, error) {
	var (
		sum      investigations.Summary
		severity string
		opened   int64
		state    sql.NullString
		number   sql.NullInt64
	)
	dest := append([]any{
		&sum.ID, &severity, &sum.Title, &sum.Source, &sum.ProjectID, &sum.Project, &opened, &state, &number,
	}, extra...)
	if err := row.Scan(dest...); err != nil {
		return investigations.Summary{}, err
	}
	sum.Severity = investigations.Severity(severity)
	sum.OpenedAt = fromMilli(opened)
	sum.State = investigations.RunState(state.String)
	sum.LatestRun = int(number.Int64)
	return sum, nil
}
