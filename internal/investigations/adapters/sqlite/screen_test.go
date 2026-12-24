package sqlite

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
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
