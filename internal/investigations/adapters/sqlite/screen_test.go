package sqlite

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	notifysqlite "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/sqlite"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

// allFilters are the filters of the list.
var allFilters = []investigations.ListFilter{
	investigations.FilterAll, investigations.FilterOpen, investigations.FilterFailed,
}

// insertRow runs one INSERT in the Write ctx carries and returns the new
// row's id.
func insertRow(ctx context.Context, db *platformsqlite.DB, query string, args ...any) (int64, error) {
	q, err := db.WriteTx(ctx)
	if err != nil {
		return 0, err
	}
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// addProject inserts a project called name and returns its id.
func addProject(t *testing.T, db *platformsqlite.DB, name string) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = insertRow(ctx, db,
			"INSERT INTO projects (name, builtin, created_at, updated_at) VALUES (?, 0, ?, ?)",
			name, t0.UnixMilli(), t0.UnixMilli())
		return err
	})
	return id
}

// insertSummary inserts the investigation sum shows, without a run, in the
// Write ctx carries, and returns its id.
func insertSummary(ctx context.Context, db *platformsqlite.DB, sum investigations.Summary) (int64, error) {
	at := sum.OpenedAt.UnixMilli()
	return insertRow(ctx, db, `INSERT INTO investigations
		(project_id, source, dedupe_key, severity, title, incident_ref, opened_at, last_event_at)
		VALUES (?, ?, ?, ?, ?, '', ?, ?)`,
		sum.ProjectID, sum.Source, key(sum.Title), string(sum.Severity), sum.Title, at, at)
}

// addSummary runs insertSummary in its own Write.
func addSummary(t *testing.T, db *platformsqlite.DB, sum investigations.Summary) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = insertSummary(ctx, db, sum)
		return err
	})
	return id
}

// addRuns inserts one event of investigation invID and a run of that event
// for each of states, numbered from 1.
func addRuns(t *testing.T, db *platformsqlite.DB, invID int64, states ...investigations.RunState) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		at := t0.UnixMilli()
		eventID, err := insertRow(ctx, db, `INSERT INTO alert_events (investigation_id, state, severity, received_at)
			VALUES (?, 'firing', 'high', ?)`, invID, at)
		if err != nil {
			return err
		}
		for i, state := range states {
			var finished any
			if state.Final() {
				finished = at
			}
			if _, err := insertRow(ctx, db, `INSERT INTO investigation_runs
				(investigation_id, number, alert_event_id, origin, state, created_at, finished_at)
				VALUES (?, ?, ?, 'alert', ?, ?, ?)`, invID, i+1, eventID, string(state), at, finished); err != nil {
				return err
			}
		}
		return nil
	})
}

// mustList returns the page q asks for.
func mustList(t *testing.T, s *Store, q investigations.ListQuery) investigations.ListPage {
	t.Helper()
	page, err := s.List(t.Context(), q)
	if err != nil {
		t.Fatalf("List(%+v): %v", q, err)
	}
	return page
}

// titles returns the titles of items in order.
func titles(items []investigations.Summary) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.Title)
	}
	return out
}

// readStatement is one read statement the store ran, as observe saw it.
type readStatement struct {
	query string
	args  int
}

// observeReads makes s report its read statements and returns where they
// go.
func observeReads(s *Store) *[]readStatement {
	got := &[]readStatement{}
	s.observe = func(query string, args int) { *got = append(*got, readStatement{query, args}) }
	return got
}

// queryPlan returns the EXPLAIN QUERY PLAN lines of query on the reader
// pool.
func queryPlan(t *testing.T, s *Store, query string, args ...any) []string {
	t.Helper()
	rows, err := s.db.Reader().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var (
			id, parent, unused int64
			detail             string
		)
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain: %v", err)
	}
	return plan
}

// planHas reports whether one line of plan holds every one of parts.
func planHas(plan []string, parts ...string) bool {
	return slices.ContainsFunc(plan, func(line string) bool {
		return !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(line, p) })
	})
}

func TestListOrderAndPaging(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	projects := []struct {
		id   int64
		name string
	}{
		{unassigned, "Unassigned"},
		{addProject(t, db, "storefront"), "storefront"},
		{addProject(t, db, "payments"), "payments"},
	}
	const total = 205
	severities := []investigations.Severity{
		investigations.SeverityCritical, investigations.SeverityHigh,
		investigations.SeverityMedium, investigations.SeverityLow,
	}
	var want []investigations.Summary
	mustWrite(t, db, func(ctx context.Context) error {
		for i := range total {
			// 129 and 205 share no factor, so the minutes are 0 to 204 in
			// an order that is not that of the ids. Minute 101 becomes 100,
			// so two investigations share one opened_at.
			minute := i * 129 % total
			if minute == 101 {
				minute = 100
			}
			p := projects[i%len(projects)]
			sum := investigations.Summary{
				Severity:  severities[i%len(severities)],
				Title:     fmt.Sprintf("alert %d", i),
				Source:    []string{"newrelic", "azure"}[i%2],
				ProjectID: p.id,
				Project:   p.name,
				OpenedAt:  t0.Add(time.Duration(minute) * time.Minute),
			}
			id, err := insertSummary(ctx, db, sum)
			if err != nil {
				return err
			}
			sum.ID = id
			want = append(want, sum)
		}
		return nil
	})
	slices.SortFunc(want, func(a, b investigations.Summary) int {
		if c := b.OpenedAt.Compare(a.OpenedAt); c != 0 {
			return c
		}
		return int(b.ID - a.ID)
	})

	for _, tc := range []struct{ offset, items int }{{0, 100}, {100, 100}, {200, 5}, {205, 0}} {
		page := mustList(t, s, investigations.ListQuery{Filter: investigations.FilterAll, Offset: int64(tc.offset)})
		if page.Total != total || page.Counts != (investigations.Counts{All: total}) {
			t.Errorf("offset %d: total %d, counts %+v, want %d and only All", tc.offset, page.Total, page.Counts, total)
		}
		if len(page.Items) != tc.items {
			t.Errorf("offset %d: %d items, want %d", tc.offset, len(page.Items), tc.items)
			continue
		}
		for i, got := range page.Items {
			if w := want[tc.offset+i]; !reflect.DeepEqual(got, w) {
				t.Errorf("offset %d: item %d = %+v, want %+v", tc.offset, i, got, w)
				break
			}
		}
	}
}

func TestListFiltersByLatestRun(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	storefront := addProject(t, db, "storefront")
	// A is the latest opened, E the first.
	for i, inv := range []struct {
		title string
		runs  []investigations.RunState
	}{
		{"A", []investigations.RunState{investigations.RunFailed, investigations.RunQueued}},
		{"B", []investigations.RunState{investigations.RunFailed}},
		{"C", []investigations.RunState{investigations.RunReported, investigations.RunInvestigating}},
		{"D", nil},
		{"E", []investigations.RunState{investigations.RunStopped}},
	} {
		id := addSummary(t, db, investigations.Summary{
			Severity: investigations.SeverityHigh, Title: inv.title, Source: "newrelic",
			ProjectID: storefront, OpenedAt: t0.Add(-time.Duration(i) * time.Minute),
		})
		if len(inv.runs) > 0 {
			addRuns(t, db, id, inv.runs...)
		}
	}

	type latest struct {
		state  investigations.RunState
		number int
	}
	wantLatest := map[string]latest{
		"A": {investigations.RunQueued, 2},
		"B": {investigations.RunFailed, 1},
		"C": {investigations.RunInvestigating, 2},
		"D": {"", 0},
		"E": {investigations.RunStopped, 1},
	}
	for _, tc := range []struct {
		filter investigations.ListFilter
		want   []string
	}{
		{investigations.FilterAll, []string{"A", "B", "C", "D", "E"}},
		{investigations.FilterOpen, []string{"A", "C"}},
		{investigations.FilterFailed, []string{"B"}},
	} {
		page := mustList(t, s, investigations.ListQuery{Filter: tc.filter})
		if want := (investigations.Counts{All: 5, Open: 2, Failed: 1}); page.Counts != want {
			t.Errorf("%s: counts = %+v, want %+v", tc.filter, page.Counts, want)
		}
		if page.Total != int64(len(tc.want)) {
			t.Errorf("%s: total = %d, want %d", tc.filter, page.Total, len(tc.want))
		}
		if got := titles(page.Items); !slices.Equal(got, tc.want) {
			t.Errorf("%s: items = %v, want %v", tc.filter, got, tc.want)
		}
		for _, it := range page.Items {
			if got := (latest{it.State, it.LatestRun}); got != wantLatest[it.Title] {
				t.Errorf("%s: latest run of %s = %+v, want %+v", tc.filter, it.Title, got, wantLatest[it.Title])
			}
			if it.ProjectID != storefront || it.Project != "storefront" {
				t.Errorf("%s: project of %s = %d %q", tc.filter, it.Title, it.ProjectID, it.Project)
			}
		}
	}
}

func TestListRefusesBadQuery(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	got := observeReads(s)
	for _, q := range []investigations.ListQuery{
		{Filter: "OPEN"},
		{Filter: ""},
		{Filter: investigations.FilterAll, Offset: -1},
	} {
		page, err := s.List(t.Context(), q)
		if err == nil {
			t.Errorf("List(%+v) = %+v, want an error", q, page)
			continue
		}
		if msg := err.Error(); !strings.HasPrefix(msg, "investigations store: list: ") ||
			strings.Contains(msg, "OPEN") || strings.Contains(msg, "-1") {
			t.Errorf("List(%+v) error = %q, want the operation and no value", q, msg)
		}
	}
	if len(*got) != 0 {
		t.Errorf("statements run = %v, want none", *got)
	}
}

func TestListStatements(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	pages := map[investigations.ListFilter]string{
		investigations.FilterAll:    listAllSQL,
		investigations.FilterOpen:   listOpenSQL,
		investigations.FilterFailed: listFailedSQL,
	}
	got := observeReads(s)
	for _, filter := range allFilters {
		want := []readStatement{{countsSQL, 0}, {pages[filter], 2}}

		*got = nil
		mustList(t, s, investigations.ListQuery{Filter: filter})
		if !slices.Equal(*got, want) {
			t.Errorf("%s: statements = %v, want %v", filter, *got, want)
		}

		*got = nil
		mustWrite(t, db, func(ctx context.Context) error {
			_, err := s.List(ctx, investigations.ListQuery{Filter: filter})
			return err
		})
		if !slices.Equal(*got, want) {
			t.Errorf("%s in a Write: statements = %v, want %v", filter, *got, want)
		}
	}
}

// The counts and the page are of one state: an investigation committed
// between the two statements is in neither. In a Write, both see its
// uncommitted rows.
func TestListReadsOneState(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	sum := investigations.Summary{
		Severity: investigations.SeverityLow, Title: "first", Source: "azure", ProjectID: unassigned, OpenedAt: t0,
	}
	addSummary(t, db, sum)

	added := false
	s.observe = func(query string, _ int) {
		if query == listAllSQL && !added {
			added = true
			between := sum
			between.Title = "between"
			addSummary(t, db, between)
		}
	}
	page := mustList(t, s, investigations.ListQuery{Filter: investigations.FilterAll})
	if !added {
		t.Fatal("the page statement was not observed")
	}
	if got := titles(page.Items); page.Total != 1 || !slices.Equal(got, []string{"first"}) {
		t.Errorf("total %d, items %v, want only the first", page.Total, got)
	}

	mustWrite(t, db, func(ctx context.Context) error {
		own := sum
		own.Title = "own"
		if _, err := insertSummary(ctx, db, own); err != nil {
			return err
		}
		page, err := s.List(ctx, investigations.ListQuery{Filter: investigations.FilterAll})
		if err != nil {
			return err
		}
		if got := titles(page.Items); page.Total != 3 || !slices.Equal(got, []string{"own", "between", "first"}) {
			t.Errorf("in a Write: total %d, items %v, want its own row too", page.Total, got)
		}
		return nil
	})
}

func TestListQueryPlans(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	latestLookup := []string{"SEARCH m ", "investigation_runs_number"}
	for _, tc := range []struct {
		name  string
		query string
		args  []any
		// want holds, for each line the plan must have, its parts.
		want [][]string
		// sorted says that the plan may sort.
		sorted bool
	}{
		{"counts", countsSQL, nil, [][]string{
			{"SEARCH investigation_runs ", "investigation_runs_open"}, latestLookup,
		}, false},
		{"all", listAllSQL, []any{investigations.ListPageSize, 0}, [][]string{
			{" i ", "investigations_opened"}, {"SEARCH r ", "investigation_runs_number"}, latestLookup,
		}, false},
		{"failed", listFailedSQL, []any{investigations.ListPageSize, 0}, [][]string{latestLookup}, true},
		{"open", listOpenSQL, []any{investigations.ListPageSize, 0}, [][]string{
			{"SEARCH r ", "investigation_runs_open"},
		}, true},
	} {
		plan := queryPlan(t, s, tc.query, tc.args...)
		t.Logf("%s:\n%s", tc.name, strings.Join(plan, "\n"))
		for _, parts := range tc.want {
			if !planHas(plan, parts...) {
				t.Errorf("%s: plan = %q, want a line with %q", tc.name, plan, parts)
			}
		}
		if !tc.sorted && planHas(plan, "TEMP B-TREE") {
			t.Errorf("%s: plan = %q, want no TEMP B-TREE", tc.name, plan)
		}
	}
}

// mustDetail returns investigation id with its run number run, failing the
// test when the investigation is missing.
func mustDetail(t *testing.T, s *Store, id int64, run int) investigations.Detail {
	t.Helper()
	d, ok, err := s.Detail(t.Context(), id, run)
	if err != nil || !ok {
		t.Fatalf("Detail(%d, %d) = %v, %v", id, run, ok, err)
	}
	return d
}

// addReport inserts a run of investigation invID that ended reported with
// rep.
func addReport(t *testing.T, db *platformsqlite.DB, s *Store, invID, eventID int64, rep investigations.Report) {
	t.Helper()
	r := insertRun(t, db, s, alertRun(invID, eventID))
	if !finish(t, db, s, r.ID, investigations.Finish{State: investigations.RunReported, At: t0, Report: &rep}) {
		t.Fatalf("Finish(run %d) = false, want true", r.Number)
	}
}

// addDocument inserts document id called name, deleted or live.
func addDocument(t *testing.T, db *platformsqlite.DB, id int64, name string, deleted bool) {
	t.Helper()
	var deletedAt, deletedBy any
	if deleted {
		deletedAt, deletedBy = t0.UnixMilli(), "member@example.org"
	}
	if err := exec(t, db, `INSERT INTO documents
		(id, name, type, size_bytes, hash, state, uploaded_at, uploaded_by, uploaded_by_name, deleted_at, deleted_by)
		VALUES (?, ?, 'markdown', 1, ?, 'extracted', ?, 'member@example.org', 'Member', ?, ?)`,
		id, name, key(name), t0.UnixMilli(), deletedAt, deletedBy); err != nil {
		t.Fatalf("insert document %d: %v", id, err)
	}
}

// statementsWith returns the statements of got that contain part.
func statementsWith(got []readStatement, part string) []readStatement {
	var out []readStatement
	for _, st := range got {
		if strings.Contains(st.query, part) {
			out = append(out, st)
		}
	}
	return out
}

func TestDetailHeader(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	inv := newInvestigation("a", t0)
	inv.ProjectID = addProject(t, db, "storefront")
	id := open(t, db, s, inv, firing(t0))
	addRuns(t, db, id, investigations.RunFailed, investigations.RunInvestigating)
	attach(t, db, s, id, firing(t0.Add(time.Minute)))

	want := investigations.Summary{
		ID: id, Severity: investigations.SeverityHigh, Title: inv.Title, Source: "newrelic",
		ProjectID: inv.ProjectID, Project: "storefront", OpenedAt: t0,
		State: investigations.RunInvestigating, LatestRun: 2,
	}
	d := mustDetail(t, s, id, 0)
	if !reflect.DeepEqual(d.Investigation, want) {
		t.Errorf("Investigation = %+v, want %+v", d.Investigation, want)
	}
	if d.IncidentRef != "incident-a" || !d.LastEventAt.Equal(t0.Add(time.Minute)) || d.AlertResolvedAt != nil {
		t.Errorf("incident ref %q, last event %v, resolved %v, want incident-a, a minute after t0, nil",
			d.IncidentRef, d.LastEventAt, d.AlertResolvedAt)
	}

	resolved := t0.Add(5 * time.Minute)
	attach(t, db, s, id, investigations.Event{
		State: investigations.StateResolved, Severity: investigations.SeverityLow, At: resolved,
	})
	// The selected run changes nothing in the header.
	d = mustDetail(t, s, id, 1)
	want.Severity = investigations.SeverityLow
	if !reflect.DeepEqual(d.Investigation, want) {
		t.Errorf("Investigation after the resolve = %+v, want %+v", d.Investigation, want)
	}
	if !d.LastEventAt.Equal(resolved) || d.AlertResolvedAt == nil || !d.AlertResolvedAt.Equal(resolved) {
		t.Errorf("last event %v, resolved %v, want both %v", d.LastEventAt, d.AlertResolvedAt, resolved)
	}

	d, ok, err := s.Detail(t.Context(), id+1000, 0)
	if ok || err != nil || !reflect.DeepEqual(d, investigations.Detail{}) {
		t.Errorf("Detail(unknown) = %+v, %v, %v, want zero, false, nil", d, ok, err)
	}
}

func TestDetailMoreAlerts(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id := open(t, db, s, newInvestigation("a", t0), firing(t0))
	if got := mustDetail(t, s, id, 0).MoreAlerts; got != 0 {
		t.Errorf("1 firing: MoreAlerts = %d, want 0", got)
	}
	for i, state := range []investigations.State{
		investigations.StateResolved, investigations.StateFiring,
		investigations.StateFiring, investigations.StateResolved,
	} {
		attach(t, db, s, id, investigations.Event{
			State: state, Severity: investigations.SeverityHigh, At: t0.Add(time.Duration(i+1) * time.Minute),
		})
	}
	if got := mustDetail(t, s, id, 0).MoreAlerts; got != 2 {
		t.Errorf("3 firing and 2 resolved: MoreAlerts = %d, want 2", got)
	}
}

func TestDetailHistory(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id, ev := openInv(t, db, s, "a")
	const total, plain = 55, 52
	addRuns(t, db, id, slices.Repeat([]investigations.RunState{investigations.RunReported}, plain)...)

	at := func(minutes int) *time.Time {
		v := t0.Add(time.Duration(minutes) * time.Minute)
		return &v
	}
	// Run 53 was stopped, run 54 failed, run 55 is a rerun still queued.
	stopped := insertRun(t, db, s, alertRun(id, ev))
	start(t, db, s, stopped.ID, *at(1))
	mustWrite(t, db, func(ctx context.Context) error {
		return s.RequestStop(ctx, stopped.ID, "stopper@example.org", *at(2))
	})
	finish(t, db, s, stopped.ID, investigations.Finish{State: investigations.RunStopped, At: *at(3)})
	failed := insertRun(t, db, s, alertRun(id, ev))
	start(t, db, s, failed.ID, *at(4))
	finish(t, db, s, failed.ID, investigations.Finish{
		State: investigations.RunFailed, Reason: investigations.ReasonBudgetTime, At: *at(5),
	})
	rerun := alertRun(id, ev)
	rerun.Origin, rerun.RequestedBy, rerun.At = investigations.OriginRerun, "member@example.org", *at(6)
	insertRun(t, db, s, rerun)

	d := mustDetail(t, s, id, 0)
	if d.RunsTotal != total || len(d.Runs) != investigations.MaxHistoryRuns {
		t.Fatalf("RunsTotal = %d, %d runs, want %d and %d", d.RunsTotal, len(d.Runs), total, investigations.MaxHistoryRuns)
	}
	for i, r := range d.Runs {
		if r.Number != total-i {
			t.Fatalf("run %d of the history has number %d, want %d", i, r.Number, total-i)
		}
	}
	want := []investigations.RunSummary{
		{
			Number: 55, Origin: investigations.OriginRerun, RequestedBy: "member@example.org",
			State: investigations.RunQueued, CreatedAt: *at(6),
		},
		{
			Number: 54, Origin: investigations.OriginAlert, State: investigations.RunFailed,
			EndReason: investigations.ReasonBudgetTime, CreatedAt: t0, StartedAt: at(4), FinishedAt: at(5),
		},
		{
			Number: 53, Origin: investigations.OriginAlert, State: investigations.RunStopped,
			StoppedBy: "stopper@example.org", StopRequestedAt: at(2),
			CreatedAt: t0, StartedAt: at(1), FinishedAt: at(3),
		},
	}
	for i, w := range want {
		if !reflect.DeepEqual(d.Runs[i], w) {
			t.Errorf("history run = %+v, want %+v", d.Runs[i], w)
		}
		// The selected run carries the same summary.
		if run := mustDetail(t, s, id, w.Number).Run; run == nil || !reflect.DeepEqual(run.RunSummary, w) {
			t.Errorf("selected run = %+v, want the summary %+v", run, w)
		}
	}
	// A run older than the history can still be selected.
	if run := mustDetail(t, s, id, 1).Run; run == nil || run.Number != 1 {
		t.Errorf("Detail(run 1).Run = %+v, want run 1", run)
	}
}

func TestHistorySelectsSummaryColumnsOnly(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id, _ := openInv(t, db, s, "a")
	addRuns(t, db, id, investigations.RunReported)
	got := observeReads(s)
	mustDetail(t, s, id, 0)
	history := statementsWith(*got, historySQL)
	if len(history) != 1 {
		t.Fatalf("history statements = %v, want one", history)
	}
	for _, column := range []string{"summary", "finding", "fix", "steps_omitted"} {
		if strings.Contains(history[0].query, column) {
			t.Errorf("the history statement reads %s: %s", column, history[0].query)
		}
	}
}

func TestDetailSelectsRun(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id, ev := openInv(t, db, s, "a")
	empty, _ := openInv(t, db, s, "b")
	addReport(t, db, s, id, ev, investigations.Report{Summary: "first summary", Finding: "first finding"})
	r := insertRun(t, db, s, alertRun(id, ev))
	started, finished := t0.Add(time.Minute), t0.Add(2*time.Minute)
	start(t, db, s, r.ID, started)
	spend := investigations.Spend{Tokens: 1200, Turns: 3, Running: 4500 * time.Millisecond}
	report := investigations.Report{
		Summary: "second summary", Finding: "second finding", Fix: "restart it", FixKind: investigations.FixText,
	}
	record(t, db, s, r.ID, investigations.RunUpdate{AddSpend: spend, AddOmitted: 2})
	finish(t, db, s, r.ID, investigations.Finish{State: investigations.RunReported, At: finished, Report: &report})

	want := &investigations.RunView{
		RunSummary: investigations.RunSummary{
			Number: 2, Origin: investigations.OriginAlert, State: investigations.RunReported,
			CreatedAt: t0, StartedAt: &started, FinishedAt: &finished,
		},
		Spend: spend, Report: report, StepsOmitted: 2, Steps: []investigations.StepView{},
	}
	for _, run := range []int{0, 2} {
		if got := mustDetail(t, s, id, run).Run; !reflect.DeepEqual(got, want) {
			t.Errorf("Detail(run %d).Run = %+v, want %+v", run, got, want)
		}
	}

	d := mustDetail(t, s, id, 1)
	if d.Run == nil || d.Run.Number != 1 || d.Run.Report.Summary != "first summary" ||
		d.Run.Spend != (investigations.Spend{}) || d.Run.StepsOmitted != 0 {
		t.Errorf("Detail(run 1).Run = %+v, want run 1", d.Run)
	}

	d = mustDetail(t, s, id, 9)
	if d.Run != nil || d.Investigation.ID != id || d.Investigation.LatestRun != 2 || len(d.Runs) != 2 || d.RunsTotal != 2 {
		t.Errorf("Detail(run 9) = %+v, want no run, with the header and 2 runs", d)
	}

	d = mustDetail(t, s, empty, 0)
	if d.Run != nil || len(d.Runs) != 0 || d.RunsTotal != 0 || d.Investigation.ID != empty ||
		d.Investigation.State != "" || d.Investigation.LatestRun != 0 {
		t.Errorf("Detail(no run) = %+v, want no run and no history", d)
	}

	got := observeReads(s)
	d, ok, err := s.Detail(t.Context(), id, -1)
	if err == nil {
		t.Fatalf("Detail(run -1) = %+v, %v, want an error", d, ok)
	}
	if msg := err.Error(); ok || !strings.HasPrefix(msg, "investigations store: detail: ") || strings.Contains(msg, "-1") {
		t.Errorf("Detail(run -1) = %v, %q, want false, the operation and no value", ok, msg)
	}
	if len(*got) != 0 {
		t.Errorf("Detail(run -1) ran %v, want no statement", *got)
	}
}

func TestDetailPreviews(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(id, ev))
	start(t, db, s, r.ID, t0)
	filler := strings.Repeat("a", investigations.PreviewChars-1)
	long := investigations.StoredStep{
		Tool: "newrelic_query", Arguments: filler + "é€", Outcome: "ok", Answer: strings.Repeat("b", 600),
		Duration: 1234 * time.Millisecond, At: t0.Add(time.Second),
	}
	exact := investigations.StoredStep{
		Tool: "get_doc", Arguments: filler + "é", Outcome: "refused", Answer: "short",
		Duration: 7 * time.Millisecond, At: t0.Add(2 * time.Second),
	}
	record(t, db, s, r.ID, investigations.RunUpdate{Steps: []investigations.StoredStep{long, exact}})
	rowID := func(seq int) int64 {
		return int64(count(t, db, "SELECT id FROM investigation_steps WHERE run_id = ? AND seq = ?", r.ID, seq))
	}

	want := []investigations.StepView{
		{
			ID: rowID(1), Seq: 1, Tool: "newrelic_query", Source: "newrelic",
			Arguments: filler + "é", ArgumentsMore: true, Outcome: "ok",
			Answer: strings.Repeat("b", investigations.PreviewChars), AnswerMore: true,
			Duration: long.Duration, CalledAt: long.At,
		},
		{
			ID: rowID(2), Seq: 2, Tool: "get_doc", Source: "docs",
			Arguments: exact.Arguments, Outcome: "refused", Answer: "short",
			Duration: exact.Duration, CalledAt: exact.At,
		},
	}
	got := observeReads(s)
	d := mustDetail(t, s, id, 0)
	if d.Run == nil || !reflect.DeepEqual(d.Run.Steps, want) {
		t.Errorf("Run = %+v, want the steps %+v", d.Run, want)
	}

	// The texts are cut in SQL, not only by CutPreview after the read.
	steps := statementsWith(*got, "FROM investigation_steps")
	if len(steps) != 1 {
		t.Fatalf("steps statements = %v, want one", steps)
	}
	for _, column := range []string{"arguments", "answer"} {
		if cut := fmt.Sprintf("substr(%s, 1, %d)", column, investigations.PreviewChars+1); !strings.Contains(steps[0].query, cut) {
			t.Errorf("steps statement = %q, want %s", steps[0].query, cut)
		}
	}
}

func TestDetailDocuments(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id, ev := openInv(t, db, s, "a")
	addDocument(t, db, 14, "runbook.md", false)
	addDocument(t, db, 15, "old-runbook.md", true)
	addDocument(t, db, 16, "deploy.md", false)
	doc14 := investigations.DocRef{ID: 14, Name: "runbook.md"}
	doc15 := investigations.DocRef{ID: 15, Name: "old-runbook.md", Deleted: true}
	doc16 := investigations.DocRef{ID: 16, Name: "deploy.md"}

	const many = 60
	var (
		cited    []string
		wantMany []investigations.DocRef
	)
	for i := range many {
		docID := int64(100 + many - i)
		name := fmt.Sprintf("doc-%d.md", docID)
		addDocument(t, db, docID, name, false)
		cited = append(cited, fmt.Sprintf("doc %d", docID))
		if i < investigations.MaxDocRefs {
			wantMany = append(wantMany, investigations.DocRef{ID: docID, Name: name})
		}
	}

	const finding = "see doc 14 and doc 15, doc 99"
	for i, tc := range []struct {
		name   string
		report investigations.Report
		want   []investigations.DocRef
		// args is how many values the documents statement binds; 0 when
		// it must not run.
		args int
	}{
		{"diff fix", investigations.Report{Finding: finding, Fix: "+ see doc 16", FixKind: investigations.FixDiff},
			[]investigations.DocRef{doc14, doc15}, 3},
		{"text fix", investigations.Report{Finding: finding, Fix: "follow doc 16", FixKind: investigations.FixText},
			[]investigations.DocRef{doc14, doc15, doc16}, 4},
		{"summary first", investigations.Report{Summary: "doc 16", Finding: "doc 14"},
			[]investigations.DocRef{doc16, doc14}, 2},
		{"no citation", investigations.Report{Summary: "nothing", Finding: "document 14"}, nil, 0},
		{"only missing", investigations.Report{Finding: "doc 99"}, nil, 1},
		{"60 citations", investigations.Report{Finding: strings.Join(cited, ", ")}, wantMany, investigations.MaxDocRefs},
	} {
		addReport(t, db, s, id, ev, tc.report)
		got := observeReads(s)
		d := mustDetail(t, s, id, i+1)
		if !slices.Equal(d.Documents, tc.want) {
			t.Errorf("%s: Documents = %+v, want %+v", tc.name, d.Documents, tc.want)
		}
		var args []int
		for _, st := range statementsWith(*got, "FROM documents") {
			args = append(args, st.args)
		}
		var wantArgs []int
		if tc.args > 0 {
			wantArgs = []int{tc.args}
		}
		if !slices.Equal(args, wantArgs) {
			t.Errorf("%s: values bound by each documents statement = %v, want %v", tc.name, args, wantArgs)
		}
	}
}

// The whole detail is of the state its first statement read: a run
// committed right after the header is in no part of it.
func TestDetailSnapshot(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id, ev := openInv(t, db, s, "a")
	insertRun(t, db, s, alertRun(id, ev))
	calls := 0
	s.afterHeader = func() {
		calls++
		insertRun(t, db, s, alertRun(id, ev))
	}
	d := mustDetail(t, s, id, 0)
	if calls != 1 {
		t.Fatalf("afterHeader ran %d times, want 1", calls)
	}
	if d.RunsTotal != 1 || len(d.Runs) != 1 || d.Run == nil || d.Run.Number != 1 {
		t.Errorf("RunsTotal = %d, Runs = %+v, Run = %+v, want run 1 only", d.RunsTotal, d.Runs, d.Run)
	}

	s.afterHeader = nil
	if d := mustDetail(t, s, id, 0); d.RunsTotal != 2 || d.Run == nil || d.Run.Number != 2 {
		t.Errorf("next Detail: RunsTotal = %d, Run = %+v, want run 2 of 2", d.RunsTotal, d.Run)
	}

	// The project's recipients of an open run.
	addRecipients(t, db, unassigned, "first@example.test")
	s.afterHeader = func() { addRecipients(t, db, unassigned, "late@example.test") }
	d = mustDetail(t, s, id, 0)
	if want := []string{"first@example.test"}; d.Run == nil || !slices.Equal(d.Run.Delivery.ProjectRecipients, want) {
		t.Errorf("Run = %+v, want the project recipients %v", d.Run, want)
	}

	// The run that can be resent, the delivery and its sends.
	s.afterHeader = nil
	resent, resentEv := openInv(t, db, s, "b")
	report := investigations.Report{Summary: "A summary."}
	addReport(t, db, s, resent, resentEv, report)
	reported := runID(t, db, resent, 1)
	automatic := addNotification(t, db)
	sendID := addFullSend(t, db, automatic, investigations.SendView{Channel: notify.Chat, State: notify.StateQueued, UpdatedAt: t0})
	addDelivery(t, db, s, reported, automatic, "")
	want := mustDetail(t, s, resent, 1)
	if want.ResendRun != 1 || len(want.Run.Delivery.Sends) != 1 {
		t.Fatalf("Detail = %+v, want run 1 to resend and one send", want)
	}
	s.afterHeader = func() {
		addReport(t, db, s, resent, resentEv, report)
		if err := exec(t, db, "UPDATE notification_sends SET attempts = 1 WHERE id = ?", sendID); err != nil {
			t.Fatalf("update send: %v", err)
		}
		addDelivery(t, db, s, reported, addNotification(t, db), resender)
	}
	if got := mustDetail(t, s, resent, 1); !reflect.DeepEqual(got, want) {
		t.Errorf("Detail = %+v, want the state before the commits %+v", got, want)
	}
	s.afterHeader = nil
	if got := mustDetail(t, s, resent, 1); got.ResendRun != 2 || got.Run.Delivery.RequestedBy != resender {
		t.Errorf("next Detail: ResendRun = %d, Delivery = %+v, want 2 and the resend", got.ResendRun, got.Run.Delivery)
	}
}

// addRecipients adds emails to the recipients of project projectID, in
// order.
func addRecipients(t *testing.T, db *platformsqlite.DB, projectID int64, emails ...string) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		for _, email := range emails {
			if _, err := insertRow(ctx, db, "INSERT INTO project_recipients (project_id, email) VALUES (?, ?)",
				projectID, email); err != nil {
				return err
			}
		}
		return nil
	})
}

// addFullSend stores v as a send of notification id, created at t0, and
// returns the send's id.
func addFullSend(t *testing.T, db *platformsqlite.DB, id int64, v investigations.SendView) int64 {
	t.Helper()
	sends := notifysqlite.NewStore(db)
	var sendID int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		if sendID, err = sends.InsertSend(ctx, id, v.Channel, v.Recipients, t0); err != nil {
			return err
		}
		ok, err := sends.UpdateSend(ctx, notify.SendUpdate{
			ID: sendID, State: v.State, Attempts: v.Attempts, Skipped: v.Skipped, At: v.UpdatedAt,
		})
		if err == nil && !ok {
			err = errors.New("the send was not updated")
		}
		return err
	})
	return sendID
}

// runID returns the id of run number of investigation invID.
func runID(t *testing.T, db *platformsqlite.DB, invID int64, number int) int64 {
	t.Helper()
	return int64(count(t, db, "SELECT id FROM investigation_runs WHERE investigation_id = ? AND number = ?", invID, number))
}

func TestDetailDelivery(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	inv := newInvestigation("a", t0)
	inv.ProjectID = addProject(t, db, "storefront")
	id := open(t, db, s, inv, firing(t0))
	ev := eventIDs(t, db, id)[0]
	// Not in the order of the index on (project_id, email).
	recipients := []string{"zoe@example.test", "adam@example.test", "mia@example.test"}
	addRecipients(t, db, inv.ProjectID, recipients...)
	addRecipients(t, db, unassigned, "other@example.test")
	report := investigations.Report{Summary: "A summary."}
	addReport(t, db, s, id, ev, report)
	addReport(t, db, s, id, ev, report)
	first, second := runID(t, db, id, 1), runID(t, db, id, 2)

	// check compares the delivery of run number.
	check := func(t *testing.T, number int, want investigations.DeliveryView) {
		t.Helper()
		got := observeReads(s)
		d := mustDetail(t, s, id, number)
		s.observe = nil
		if d.Run == nil {
			t.Fatalf("Detail(run %d) has no run", number)
		}
		if d.Run.Number != number || !reflect.DeepEqual(d.Run.Delivery, want) {
			t.Errorf("Detail(run %d).Run = %+v, want the delivery %+v", number, d.Run, want)
		}
		reads := len(statementsWith(*got, "project_recipients"))
		if wantReads := map[bool]int{true: 0, false: 1}[d.Run.State.Final()]; reads != wantReads {
			t.Errorf("a %s run: %d reads of the project's recipients, want %d", d.Run.State, reads, wantReads)
		}
	}

	check(t, 2, investigations.DeliveryView{}) // no delivery

	email := investigations.SendView{
		Channel: notify.Email, Recipients: recipients,
		Skipped: []notify.Skipped{
			{Email: "adam@example.test", Reason: notify.ReasonNotAllowed},
			{Email: "mia@example.test", Reason: "550 5.1.1"},
		},
		State: notify.StateSent, Attempts: 1, UpdatedAt: t0.Add(time.Minute),
	}
	chat := investigations.SendView{
		Channel: notify.Chat, Recipients: []string{}, Skipped: []notify.Skipped{},
		State: notify.StateRetrying, Attempts: 2, UpdatedAt: t0.Add(2 * time.Minute),
	}
	automatic := addNotification(t, db)
	emailID := addFullSend(t, db, automatic, email)
	addFullSend(t, db, automatic, chat)
	addDelivery(t, db, s, second, automatic, "")
	check(t, 2, investigations.DeliveryView{Sends: []investigations.SendView{email, chat}})
	check(t, 1, investigations.DeliveryView{}) // another run's delivery

	// A resend replaces the automatic delivery, also on an earlier run.
	queued := investigations.SendView{
		Channel: notify.Chat, Recipients: []string{}, Skipped: []notify.Skipped{}, State: notify.StateQueued, UpdatedAt: t0,
	}
	requestedAt := t0.Add(time.Hour)
	old, resent := addNotification(t, db), addNotification(t, db)
	addFullSend(t, db, old, chat)
	addDelivery(t, db, s, first, old, "")
	addFullSend(t, db, resent, queued)
	if err := tryDelivery(t, db, s, investigations.NewDelivery{
		RunID: first, NotificationID: resent, RequestedBy: resender, At: requestedAt,
	}); err != nil {
		t.Fatalf("resend: %v", err)
	}
	check(t, 1, investigations.DeliveryView{
		RequestedBy: resender, RequestedAt: &requestedAt, Sends: []investigations.SendView{queued},
	})
	check(t, 2, investigations.DeliveryView{Sends: []investigations.SendView{email, chat}})

	// Once its notification is gone, the latest delivery keeps who asked
	// and when, and the earlier one does not come back.
	if err := exec(t, db, "DELETE FROM notifications WHERE id = ?", resent); err != nil {
		t.Fatalf("delete notification: %v", err)
	}
	check(t, 1, investigations.DeliveryView{RequestedBy: resender, RequestedAt: &requestedAt})

	insertRun(t, db, s, alertRun(id, ev))
	check(t, 3, investigations.DeliveryView{ProjectRecipients: recipients})

	// The schema accepts any JSON array; the error quotes none of it.
	for _, column := range []string{"recipients", "skipped_recipients"} {
		var stored string
		if err := db.Reader().QueryRowContext(t.Context(),
			"SELECT "+column+" FROM notification_sends WHERE id = ?", emailID).Scan(&stored); err != nil {
			t.Fatalf("read %s: %v", column, err)
		}
		set := func(value string) {
			if err := exec(t, db, "UPDATE notification_sends SET "+column+" = ? WHERE id = ?", value, emailID); err != nil {
				t.Fatalf("set %s: %v", column, err)
			}
		}
		set(`["planted@example.test", 4711]`)
		d, ok, err := s.Detail(t.Context(), id, 2)
		if err == nil || ok || !reflect.DeepEqual(d, investigations.Detail{}) {
			t.Errorf("malformed %s: Detail = %+v, %v, %v, want an error", column, d, ok, err)
		} else if msg := err.Error(); !strings.HasPrefix(msg, "investigations store: detail: ") ||
			strings.Contains(msg, "planted") || strings.Contains(msg, "4711") {
			t.Errorf("malformed %s: error = %q, want the operation and no value", column, msg)
		}
		set(stored)
	}
}

func TestDetailResendRun(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id, ev := openInv(t, db, s, "a")
	other, otherEv := openInv(t, db, s, "b")
	empty, _ := openInv(t, db, s, "c")
	report := investigations.Report{Summary: "A summary."}
	// fail adds a run that failed without a report.
	fail := func(invID, eventID int64) {
		r := insertRun(t, db, s, alertRun(invID, eventID))
		finish(t, db, s, r.ID, investigations.Finish{
			State: investigations.RunFailed, Reason: investigations.ReasonInvestigatorFailed, At: t0,
		})
	}
	addReport(t, db, s, id, ev, report)
	addReport(t, db, s, id, ev, report)
	fail(id, ev)
	insertRun(t, db, s, alertRun(id, ev))
	fail(other, otherEv)

	for _, tc := range []struct {
		name string
		id   int64
		run  int
		want int
	}{
		{"the latest run, open", id, 0, 2},
		{"an earlier report", id, 1, 2},
		{"the run itself", id, 2, 2},
		{"a run with no report", id, 3, 2},
		{"no such run", id, 9, 2},
		{"no run can be resent", other, 0, 0},
		{"no such run, none can be resent", other, 9, 0},
		{"the investigation has no run", empty, 0, 0},
	} {
		if got := mustDetail(t, s, tc.id, tc.run).ResendRun; got != tc.want {
			t.Errorf("%s: ResendRun = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestDeliveryReadPlans(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	for _, tc := range []struct {
		name  string
		query string
		index string
		// sorted says that the plan may sort.
		sorted bool
	}{
		{"resend run", resendRunSQL, "investigation_runs_number", false},
		{"latest delivery", latestDeliverySQL, "investigation_deliveries_run", false},
		{"sends", deliverySendsSQL, "notification_sends_notification", false},
		// The index is in the order of the emails, not of the rowids.
		{"project recipients", projectRecipientsSQL, "project_recipients_email", true},
	} {
		plan := queryPlan(t, s, tc.query, 1)
		t.Logf("%s:\n%s", tc.name, strings.Join(plan, "\n"))
		if !planHas(plan, "SEARCH ", tc.index) {
			t.Errorf("%s: plan = %q, want a search of %s", tc.name, plan, tc.index)
		}
		if planHas(plan, "SCAN ") {
			t.Errorf("%s: plan = %q, want no scan", tc.name, plan)
		}
		if !tc.sorted && planHas(plan, "TEMP B-TREE") {
			t.Errorf("%s: plan = %q, want no sort", tc.name, plan)
		}
	}
}

func TestStep(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id, ev := openInv(t, db, s, "a")
	other, _ := openInv(t, db, s, "b")
	insertRun(t, db, s, alertRun(id, ev))
	r := insertRun(t, db, s, alertRun(id, ev))
	whole := step("whole", time.Second)
	whole.Tool = "company_search"
	whole.Arguments, whole.Answer = strings.Repeat("é", 40_000), strings.Repeat("b", 40_000)
	record(t, db, s, r.ID, investigations.RunUpdate{Steps: []investigations.StoredStep{step("1", 0), whole}})

	want := investigations.StepView{
		ID:  int64(count(t, db, "SELECT id FROM investigation_steps WHERE run_id = ? AND seq = 2", r.ID)),
		Seq: 2, Tool: "company_search", Source: "company", Arguments: whole.Arguments,
		Outcome: "ok", Answer: whole.Answer, Duration: whole.Duration, CalledAt: whole.At,
	}
	got, ok, err := s.Step(t.Context(), id, 2, 2)
	if err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("Step = id %d seq %d, %d and %d bytes, %v, %v, want the whole step %d",
			got.ID, got.Seq, len(got.Arguments), len(got.Answer), ok, err, want.ID)
	}

	for _, tc := range []struct {
		name     string
		id       int64
		run, seq int
	}{
		{"unknown investigation", id + 1000, 2, 2},
		{"another investigation", other, 2, 2},
		{"unknown run", id, 3, 2},
		{"another run", id, 1, 2},
		{"unknown seq", id, 2, 3},
	} {
		got, ok, err := s.Step(t.Context(), tc.id, tc.run, tc.seq)
		if ok || err != nil || got != (investigations.StepView{}) {
			t.Errorf("%s: Step = seq %d, %v, %v, want zero, false, nil", tc.name, got.Seq, ok, err)
		}
	}
}

// A new attempt deletes the steps of the one before and numbers its own
// from 1 again (ADR 0024 §12.1); only the id tells them apart.
func TestStepDeletedByNewAttempt(t *testing.T) {
	t.Parallel()
	db, s := openRunStore(t)
	id, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(id, ev))
	start(t, db, s, r.ID, t0)
	record(t, db, s, r.ID, investigations.RunUpdate{Steps: []investigations.StoredStep{step("old", 0)}})
	old, ok, err := s.Step(t.Context(), id, 1, 1)
	if err != nil || !ok {
		t.Fatalf("Step = %v, %v, want the first attempt's step", ok, err)
	}

	start(t, db, s, r.ID, t0.Add(time.Minute))
	if _, ok, err := s.Step(t.Context(), id, 1, 1); ok || err != nil {
		t.Errorf("Step after a new Start = %v, %v, want false, nil", ok, err)
	}
	record(t, db, s, r.ID, investigations.RunUpdate{Steps: []investigations.StoredStep{step("new", 0)}})
	got, ok, err := s.Step(t.Context(), id, 1, 1)
	if err != nil || !ok || got.Seq != 1 || got.ID == old.ID || got.Answer != "answer new" {
		t.Errorf("Step after a new Record = %+v, %v, %v, want a new id, not %d", got, ok, err, old.ID)
	}
}

func TestDetailQueryPlans(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	for _, tc := range []struct {
		name  string
		query string
		args  []any
		index string
	}{
		{"header", detailHeaderSQL, []any{1}, "investigation_runs_number"},
		{"steps", stepsPreviewSQL, []any{1}, "investigation_steps_seq"},
	} {
		plan := queryPlan(t, s, tc.query, tc.args...)
		t.Logf("%s:\n%s", tc.name, strings.Join(plan, "\n"))
		if !planHas(plan, "SEARCH ", tc.index) {
			t.Errorf("%s: plan = %q, want a search of %s", tc.name, plan, tc.index)
		}
		if planHas(plan, "SCAN ") || planHas(plan, "TEMP B-TREE") {
			t.Errorf("%s: plan = %q, want no scan and no sort", tc.name, plan)
		}
	}
}
