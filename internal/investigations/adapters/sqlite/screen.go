package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

var _ investigations.ScreenReader = (*Store)(nil)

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

// The statements of Detail and Step.
const (
	// detailHeaderSQL reads the investigation with its latest run.
	detailHeaderSQL = `SELECT ` + summaryColumns + `, i.incident_ref, i.last_event_at, i.alert_resolved_at
FROM investigations i JOIN projects p ON p.id = i.project_id
` + latestJoin + `
WHERE i.id = ?`

	// moreAlertsSQL counts the firing events after the first (ADR 0015 §9).
	moreAlertsSQL = `SELECT max(count(*) - 1, 0) FROM alert_events WHERE investigation_id = ? AND state = 'firing'`

	// historySQL reads the columns scanRunSummary takes, never the report
	// columns (ADR 0027 decision 4), so it does not use runColumns. It
	// binds the investigation and the most runs to return.
	historySQL = `SELECT number, origin, requested_by, state, end_reason, stopped_by, stop_requested_at,
	created_at, started_at, finished_at
FROM investigation_runs WHERE investigation_id = ? ORDER BY number DESC LIMIT ?`

	historyCountSQL = `SELECT count(*) FROM investigation_runs WHERE investigation_id = ?`

	selectedRunSQL = `SELECT ` + runColumns + ` FROM investigation_runs WHERE investigation_id = ? AND number = ?`

	// stepsPreviewSQL cuts each text to one character more than
	// investigations.PreviewChars, so CutPreview can tell that more
	// follows.
	stepsPreviewSQL = `SELECT id, seq, tool, substr(arguments, 1, 501), outcome, substr(answer, 1, 501), duration_ms, called_at
FROM investigation_steps WHERE run_id = ? ORDER BY seq`

	stepSQL = `SELECT s.id, s.seq, s.tool, s.arguments, s.outcome, s.answer, s.duration_ms, s.called_at
FROM investigation_steps s JOIN investigation_runs r ON r.id = s.run_id
WHERE r.investigation_id = ? AND r.number = ? AND s.seq = ?`

	// resendRunSQL is the number of the run LatestFinishedRun finds, so the
	// run the screen offers is the one a resend accepts (ADR 0030 §6, §7).
	resendRunSQL = `SELECT number FROM (` + latestFinishedRunSQL + `)`

	// latestDeliverySQL reads the run's latest delivery, as sendPendingSQL
	// finds it.
	latestDeliverySQL = `SELECT notification_id, requested_by, created_at FROM investigation_deliveries
WHERE run_id = ? ORDER BY id DESC LIMIT 1`

	// deliverySendsSQL leaves out last_error, which the screen does not
	// answer (ADR 0030 §7).
	deliverySendsSQL = `SELECT channel, recipients, skipped_recipients, state, attempts, updated_at
FROM notification_sends WHERE notification_id = ? ORDER BY id`

	// projectRecipientsSQL reads the recipients in their saved order, as
	// the projects store does.
	projectRecipientsSQL = `SELECT email FROM project_recipients WHERE project_id = ? ORDER BY rowid`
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

// Detail implements investigations.ScreenReader (ADR 0027 decision 4) on
// one state of the database. A negative run fails before any statement.
func (s *Store) Detail(ctx context.Context, id int64, run int) (investigations.Detail, bool, error) {
	if run < 0 {
		return investigations.Detail{}, false, errors.New("investigations store: detail: the run number must not be negative")
	}
	var (
		d  investigations.Detail
		ok bool
	)
	err := s.read(ctx, func(q platformsqlite.Querier) error {
		var err error
		d, ok, err = s.detail(ctx, q, id, run)
		return err
	})
	if err != nil {
		return investigations.Detail{}, false, fmt.Errorf("investigations store: detail: %w", err)
	}
	return d, ok, nil
}

// detail is Detail on q.
func (s *Store) detail(ctx context.Context, q platformsqlite.Querier, id int64, run int) (investigations.Detail, bool, error) {
	d, err := detailHeader(ctx, q, id)
	if errors.Is(err, sql.ErrNoRows) {
		return investigations.Detail{}, false, nil
	}
	if err != nil {
		return investigations.Detail{}, false, fmt.Errorf("header: %w", err)
	}
	if s.afterHeader != nil {
		s.afterHeader()
	}
	if err := q.QueryRowContext(ctx, moreAlertsSQL, id).Scan(&d.MoreAlerts); err != nil {
		return investigations.Detail{}, false, fmt.Errorf("more alerts: %w", err)
	}
	if d.Runs, err = queryAll(ctx, q, scanRunSummary, historySQL, id, investigations.MaxHistoryRuns); err != nil {
		return investigations.Detail{}, false, fmt.Errorf("history: %w", err)
	}
	if err := q.QueryRowContext(ctx, historyCountSQL, id).Scan(&d.RunsTotal); err != nil {
		return investigations.Detail{}, false, fmt.Errorf("history count: %w", err)
	}
	err = q.QueryRowContext(ctx, resendRunSQL, id).Scan(&d.ResendRun)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return investigations.Detail{}, false, fmt.Errorf("resend run: %w", err)
	}
	if run == 0 {
		run = d.Investigation.LatestRun
	}
	if run == 0 {
		return d, true, nil // the investigation has no run
	}
	if d.Run, err = selectedRun(ctx, q, id, d.Investigation.ProjectID, run); err != nil {
		return investigations.Detail{}, false, err
	}
	if d.Run == nil {
		return d, true, nil
	}
	if d.Documents, err = citedDocuments(ctx, q, d.Run.Report); err != nil {
		return investigations.Detail{}, false, fmt.Errorf("documents: %w", err)
	}
	return d, true, nil
}

// detailHeader reads the fields of a Detail that detailHeaderSQL selects.
// Its error is sql.ErrNoRows when investigation id does not exist.
func detailHeader(ctx context.Context, q platformsqlite.Querier, id int64) (investigations.Detail, error) {
	var (
		d         investigations.Detail
		lastEvent int64
		resolved  sql.NullInt64
		err       error
	)
	row := q.QueryRowContext(ctx, detailHeaderSQL, id)
	if d.Investigation, err = scanSummary(row, &d.IncidentRef, &lastEvent, &resolved); err != nil {
		return investigations.Detail{}, err
	}
	d.LastEventAt = fromMilli(lastEvent)
	d.AlertResolvedAt = optionalTime(resolved)
	return d, nil
}

// selectedRun returns run number of investigation id, whose project is
// projectID, with the previews of its steps and its delivery, or nil when
// there is no such run.
func selectedRun(ctx context.Context, q platformsqlite.Querier, id, projectID int64, number int) (*investigations.RunView, error) {
	r, err := scanRun(q.QueryRowContext(ctx, selectedRunSQL, id, number))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("selected run: %w", err)
	}
	steps, err := queryAll(ctx, q, scanStep, stepsPreviewSQL, r.ID)
	if err != nil {
		return nil, fmt.Errorf("steps: %w", err)
	}
	for i := range steps {
		st := &steps[i]
		st.Arguments, st.ArgumentsMore = investigations.CutPreview(st.Arguments)
		st.Answer, st.AnswerMore = investigations.CutPreview(st.Answer)
	}
	delivery, err := runDelivery(ctx, q, r, projectID)
	if err != nil {
		return nil, fmt.Errorf("delivery: %w", err)
	}
	return &investigations.RunView{
		RunSummary: investigations.RunSummary{
			Number:          r.Number,
			Origin:          r.Origin,
			RequestedBy:     r.RequestedBy,
			State:           r.State,
			EndReason:       r.EndReason,
			StoppedBy:       r.StoppedBy,
			StopRequestedAt: r.StopRequestedAt,
			CreatedAt:       r.CreatedAt,
			StartedAt:       r.StartedAt,
			FinishedAt:      r.FinishedAt,
		},
		Spend:        r.Spend,
		Report:       r.Report,
		StepsOmitted: r.StepsOmitted,
		Steps:        steps,
		Delivery:     delivery,
	}, nil
}

// runDelivery returns the latest delivery of r with its sends, and while r
// is open the current recipients of its project projectID (ADR 0030 §7).
func runDelivery(ctx context.Context, q platformsqlite.Querier, r investigations.Run, projectID int64) (investigations.DeliveryView, error) {
	var (
		d            investigations.DeliveryView
		notification sql.NullInt64
		requestedBy  sql.NullString
		created      int64
	)
	err := q.QueryRowContext(ctx, latestDeliverySQL, r.ID).Scan(&notification, &requestedBy, &created)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return investigations.DeliveryView{}, fmt.Errorf("latest: %w", err)
	}
	if requestedBy.Valid {
		at := fromMilli(created)
		d.RequestedBy, d.RequestedAt = requestedBy.String, &at
	}
	if notification.Valid {
		if d.Sends, err = queryAll(ctx, q, scanSendView, deliverySendsSQL, notification.Int64); err != nil {
			return investigations.DeliveryView{}, fmt.Errorf("sends: %w", err)
		}
	}
	if !r.State.Final() {
		if d.ProjectRecipients, err = queryAll(ctx, q, scanText, projectRecipientsSQL, projectID); err != nil {
			return investigations.DeliveryView{}, fmt.Errorf("project recipients: %w", err)
		}
	}
	return d, nil
}

// citedDocuments returns the documents rep cites in its summary, finding
// and text fix, in the order of investigations.DocRefs. A diff fix is not
// read, and a number with no row is left out. It runs no statement when
// rep cites none.
func citedDocuments(ctx context.Context, q platformsqlite.Querier, rep investigations.Report) ([]investigations.DocRef, error) {
	texts := []string{rep.Summary, rep.Finding}
	if rep.FixKind == investigations.FixText {
		texts = append(texts, rep.Fix)
	}
	refs := investigations.DocRefs(texts...)
	if len(refs) == 0 {
		return nil, nil
	}
	args := make([]any, len(refs))
	for i, ref := range refs {
		args[i] = ref
	}
	found, err := queryAll(ctx, q, scanDocRef,
		"SELECT id, name, deleted_at IS NOT NULL FROM documents WHERE id IN (?"+strings.Repeat(", ?", len(refs)-1)+")",
		args...)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]investigations.DocRef, len(found))
	for _, doc := range found {
		byID[doc.ID] = doc
	}
	docs := make([]investigations.DocRef, 0, len(found))
	for _, ref := range refs {
		if doc, ok := byID[ref]; ok {
			docs = append(docs, doc)
		}
	}
	return docs, nil
}

// Step implements investigations.ScreenReader (ADR 0027 decision 5) with
// one statement.
func (s *Store) Step(ctx context.Context, id int64, run, seq int) (investigations.StepView, bool, error) {
	var st investigations.StepView
	err := s.read(ctx, func(q platformsqlite.Querier) error {
		var err error
		st, err = scanStep(q.QueryRowContext(ctx, stepSQL, id, run, seq))
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return investigations.StepView{}, false, nil
	}
	if err != nil {
		return investigations.StepView{}, false, fmt.Errorf("investigations store: step: %w", err)
	}
	return st, true, nil
}

// queryAll runs query on q and returns what scan makes of each row; no
// row gives an empty slice, not nil.
func queryAll[T any](ctx context.Context, q platformsqlite.Querier, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []T{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// scanRunSummary reads one row of historySQL.
func scanRunSummary(row scanner) (investigations.RunSummary, error) {
	var (
		r                                investigations.RunSummary
		origin, state                    string
		requestedBy, endReason, stopper  sql.NullString
		created                          int64
		stopRequested, started, finished sql.NullInt64
	)
	err := row.Scan(&r.Number, &origin, &requestedBy, &state, &endReason, &stopper, &stopRequested,
		&created, &started, &finished)
	if err != nil {
		return investigations.RunSummary{}, err
	}
	r.Origin = investigations.Origin(origin)
	r.RequestedBy = requestedBy.String
	r.State = investigations.RunState(state)
	r.EndReason = investigations.EndReason(endReason.String)
	r.StoppedBy = stopper.String
	r.StopRequestedAt = optionalTime(stopRequested)
	r.CreatedAt = fromMilli(created)
	r.StartedAt = optionalTime(started)
	r.FinishedAt = optionalTime(finished)
	return r, nil
}

// scanStep reads one row of stepSQL or stepsPreviewSQL, with the texts as
// the statement gives them.
func scanStep(row scanner) (investigations.StepView, error) {
	var (
		st                 investigations.StepView
		durationMs, called int64
	)
	if err := row.Scan(&st.ID, &st.Seq, &st.Tool, &st.Arguments, &st.Outcome, &st.Answer, &durationMs, &called); err != nil {
		return investigations.StepView{}, err
	}
	st.Source = investigations.StepSource(st.Tool)
	st.Duration = time.Duration(durationMs) * time.Millisecond
	st.CalledAt = fromMilli(called)
	return st, nil
}

// scanDocRef reads the id and the name of a document, and whether it is
// deleted.
func scanDocRef(row scanner) (investigations.DocRef, error) {
	var doc investigations.DocRef
	err := row.Scan(&doc.ID, &doc.Name, &doc.Deleted)
	return doc, err
}

// scanSendView reads one row of deliverySendsSQL. A list that is not the
// JSON the notify store writes fails with a fixed text, since a decoding
// error may quote the stored value.
func scanSendView(row scanner) (investigations.SendView, error) {
	var (
		v                                   investigations.SendView
		channel, recipients, skipped, state string
		updated                             int64
	)
	if err := row.Scan(&channel, &recipients, &skipped, &state, &v.Attempts, &updated); err != nil {
		return investigations.SendView{}, err
	}
	if err := json.Unmarshal([]byte(recipients), &v.Recipients); err != nil || v.Recipients == nil {
		return investigations.SendView{}, errors.New("malformed recipients")
	}
	if err := json.Unmarshal([]byte(skipped), &v.Skipped); err != nil || v.Skipped == nil {
		return investigations.SendView{}, errors.New("malformed skipped recipients")
	}
	v.Channel = notify.Channel(channel)
	v.State = notify.State(state)
	v.UpdatedAt = fromMilli(updated)
	return v, nil
}

// scanText reads a row of one text column.
func scanText(row scanner) (string, error) {
	var s string
	err := row.Scan(&s)
	return s, err
}
