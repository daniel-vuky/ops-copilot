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

var _ investigations.OverviewReader = (*Store)(nil)

// The statements of Overview and InvestigatingCount. They are polled, so
// each reads through the index it names (ADR 0031 decision 13); a partial
// index needs its own condition in the WHERE clause.
const (
	// overviewAlertCountsSQL counts the firing events since a time by
	// source, reading no event row. It binds the time. Grouping by
	// investigation first would make SQLite scan
	// alert_events_investigation and read every event row.
	overviewAlertCountsSQL = `SELECT i.source, count(*)
FROM alert_events e INDEXED BY alert_events_firing JOIN investigations i ON i.id = e.investigation_id
WHERE e.state = 'firing' AND e.received_at >= ?
GROUP BY i.source`

	// overviewRunCountsSQL counts the investigating and the queued runs.
	overviewRunCountsSQL = `SELECT count(*) FILTER (WHERE state = 'investigating'), count(*) FILTER (WHERE state = 'queued')
FROM investigation_runs INDEXED BY investigation_runs_open
WHERE state IN ('queued', 'investigating')`

	investigatingCountSQL = `SELECT count(*) FROM investigation_runs INDEXED BY investigation_runs_open
WHERE state IN ('queued', 'investigating') AND state = 'investigating'`

	// overviewCurrentSQL binds the most runs to return.
	overviewCurrentSQL = `SELECT r.investigation_id, i.title, i.source, r.number, r.started_at, r.tokens, r.turns, r.running_ms
FROM investigation_runs r INDEXED BY investigation_runs_open
JOIN investigations i ON i.id = r.investigation_id
WHERE r.state IN ('queued', 'investigating') AND r.state = 'investigating'
ORDER BY r.started_at DESC, r.id DESC LIMIT ?`

	// newestFiringSQL picks the ids of the newest firing events in the
	// order of alert_events_firing read backwards, so it neither sorts nor
	// reads an event row. It binds the most ids to return.
	newestFiringSQL = `SELECT id FROM alert_events INDEXED BY alert_events_firing WHERE state = 'firing'
ORDER BY received_at DESC, investigation_id DESC, id DESC LIMIT ?`

	// overviewAlertsSQL joins the events newestFiringSQL picks, in the same
	// order. The event that opened an investigation has its lowest event
	// id. Whether the latest run has a fix is read, never the fix.
	overviewAlertsSQL = `SELECT e.id, e.received_at, e.severity, i.id, i.title, i.source, i.project_id, p.name,
	e.id = (SELECT min(f.id) FROM alert_events f WHERE f.investigation_id = i.id),
	r.state, r.end_reason, r.turns, r.fix IS NOT NULL
FROM (` + newestFiringSQL + `) n JOIN alert_events e ON e.id = n.id
JOIN investigations i ON i.id = e.investigation_id JOIN projects p ON p.id = i.project_id
` + latestJoin + `
ORDER BY e.received_at DESC, e.investigation_id DESC, e.id DESC`
)

// Overview implements investigations.OverviewReader with four statements
// on one state of the database.
func (s *Store) Overview(ctx context.Context, since time.Time) (investigations.Overview, error) {
	var o investigations.Overview
	err := s.read(ctx, func(q platformsqlite.Querier) error {
		var err error
		if o.NewRelic, o.Azure, err = alertCounts(ctx, q, since); err != nil {
			return fmt.Errorf("alert counts: %w", err)
		}
		if err := q.QueryRowContext(ctx, overviewRunCountsSQL).Scan(&o.Investigating, &o.Queued); err != nil {
			return fmt.Errorf("run counts: %w", err)
		}
		if o.Current, err = queryAll(ctx, q, scanCurrentRun, overviewCurrentSQL, investigations.OverviewCurrent); err != nil {
			return fmt.Errorf("current runs: %w", err)
		}
		if o.Alerts, err = queryAll(ctx, q, scanAlertItem, overviewAlertsSQL, investigations.OverviewAlerts); err != nil {
			return fmt.Errorf("alerts: %w", err)
		}
		return nil
	})
	if err != nil {
		return investigations.Overview{}, fmt.Errorf("investigations store: overview: %w", err)
	}
	return o, nil
}

// InvestigatingCount implements investigations.OverviewReader with one
// statement.
func (s *Store) InvestigatingCount(ctx context.Context) (int64, error) {
	var n int64
	err := s.read(ctx, func(q platformsqlite.Querier) error {
		return q.QueryRowContext(ctx, investigatingCountSQL).Scan(&n)
	})
	if err != nil {
		return 0, fmt.Errorf("investigations store: investigating count: %w", err)
	}
	return n, nil
}

// sourceCount is one row of overviewAlertCountsSQL.
type sourceCount struct {
	source string
	n      int64
}

// alertCounts returns how many firing events each source sent since since.
// A source the dashboard has no figure for fails, so an alert is never
// left out in silence; the schema allows only the two.
func alertCounts(ctx context.Context, q platformsqlite.Querier, since time.Time) (newRelic, azure int64, err error) {
	counts, err := queryAll(ctx, q, scanSourceCount, overviewAlertCountsSQL, since)
	if err != nil {
		return 0, 0, err
	}
	for _, c := range counts {
		switch c.source {
		case "newrelic":
			newRelic = c.n
		case "azure":
			azure = c.n
		default:
			return 0, 0, errors.New("unknown source")
		}
	}
	return newRelic, azure, nil
}

// scanSourceCount reads one row of overviewAlertCountsSQL.
func scanSourceCount(row scanner) (sourceCount, error) {
	var c sourceCount
	err := row.Scan(&c.source, &c.n)
	return c, err
}

// scanCurrentRun reads one row of overviewCurrentSQL.
func scanCurrentRun(row scanner) (investigations.CurrentRun, error) {
	var (
		r         investigations.CurrentRun
		started   sql.NullInt64
		runningMs int64
	)
	if err := row.Scan(&r.InvestigationID, &r.Title, &r.Source, &r.Number, &started,
		&r.Spend.Tokens, &r.Spend.Turns, &runningMs); err != nil {
		return investigations.CurrentRun{}, err
	}
	r.StartedAt = optionalTime(started)
	r.Spend.Running = time.Duration(runningMs) * time.Millisecond
	return r, nil
}

// scanAlertItem reads one row of overviewAlertsSQL. The run's fields stay
// zero when the row has no run.
func scanAlertItem(row scanner) (investigations.AlertItem, error) {
	var (
		it               investigations.AlertItem
		received         int64
		severity         string
		state, endReason sql.NullString
		turns            sql.NullInt64
	)
	if err := row.Scan(&it.EventID, &received, &severity, &it.InvestigationID, &it.Title, &it.Source,
		&it.ProjectID, &it.Project, &it.First, &state, &endReason, &turns, &it.HasFix); err != nil {
		return investigations.AlertItem{}, err
	}
	it.At = fromMilli(received)
	it.Severity = investigations.Severity(severity)
	it.State = investigations.RunState(state.String)
	it.EndReason = investigations.EndReason(endReason.String)
	it.Turns = turns.Int64
	return it, nil
}
