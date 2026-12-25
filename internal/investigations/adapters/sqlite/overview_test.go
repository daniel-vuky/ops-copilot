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

// addEvent inserts an event of investigation invID and returns its id.
func addEvent(t *testing.T, db *platformsqlite.DB, invID int64, state investigations.State, severity investigations.Severity, at time.Time) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = insertRow(ctx, db, `INSERT INTO alert_events (investigation_id, state, severity, received_at, payload)
			VALUES (?, ?, ?, ?, '{"id":"x"}')`, invID, string(state), string(severity), at)
		return err
	})
	return id
}

// addRun inserts r with its event, state, end reason, spend, start and
// report, finished at t0 when its state is final.
func addRun(t *testing.T, db *platformsqlite.DB, r investigations.Run) {
	t.Helper()
	var started, finished any
	if r.StartedAt != nil {
		started = *r.StartedAt
	}
	if r.State.Final() {
		finished = t0
	}
	mustWrite(t, db, func(ctx context.Context) error {
		_, err := insertRow(ctx, db, `INSERT INTO investigation_runs
			(investigation_id, number, alert_event_id, origin, state, end_reason, tokens, turns, running_ms,
			created_at, started_at, finished_at, summary, finding, fix, fix_kind)
			VALUES (?, ?, ?, 'alert', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.InvestigationID, r.Number, r.AlertEventID, string(r.State), nullText(string(r.EndReason)),
			r.Spend.Tokens, r.Spend.Turns, r.Spend.Running.Milliseconds(), t0, started, finished,
			nullText(r.Report.Summary), nullText(r.Report.Finding), nullText(r.Report.Fix), nullText(string(r.Report.FixKind)))
		return err
	})
}

// addStartedRun opens an investigation called title from New Relic with
// one event and one run in state, started at at, and returns the run as
// Overview.Current shows it.
func addStartedRun(t *testing.T, db *platformsqlite.DB, title string, state investigations.RunState, at time.Time) investigations.CurrentRun {
	t.Helper()
	invID := addSummary(t, db, investigations.Summary{
		Severity: investigations.SeverityHigh, Title: title, Source: "newrelic", ProjectID: unassigned, OpenedAt: t0,
	})
	spend := investigations.Spend{Tokens: 41200 + invID, Turns: 7 + invID, Running: 192 * time.Second}
	addRun(t, db, investigations.Run{
		InvestigationID: invID,
		Number:          1,
		AlertEventID:    addEvent(t, db, invID, investigations.StateFiring, investigations.SeverityHigh, t0),
		State:           state,
		Spend:           spend,
		StartedAt:       &at,
	})
	return investigations.CurrentRun{
		InvestigationID: invID, Title: title, Source: "newrelic", Number: 1, StartedAt: &at, Spend: spend,
	}
}

// mustOverview returns the overview with the alerts since since.
func mustOverview(t *testing.T, s *Store, since time.Time) investigations.Overview {
	t.Helper()
	o, err := s.Overview(t.Context(), since)
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	return o
}

// checkInvestigating checks InvestigatingCount and Overview.Investigating
// against want.
func checkInvestigating(t *testing.T, s *Store, o investigations.Overview, want int64) {
	t.Helper()
	got, err := s.InvestigatingCount(t.Context())
	if err != nil {
		t.Fatalf("InvestigatingCount: %v", err)
	}
	if got != want || o.Investigating != want {
		t.Errorf("InvestigatingCount = %d, Overview.Investigating = %d, want %d", got, o.Investigating, want)
	}
}

func TestOverviewCountsFiringEventsSince(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	since := t0
	newrelic := addSummary(t, db, investigations.Summary{
		Severity: investigations.SeverityHigh, Title: "a", Source: "newrelic", ProjectID: unassigned, OpenedAt: t0,
	})
	azure := addSummary(t, db, investigations.Summary{
		Severity: investigations.SeverityHigh, Title: "b", Source: "azure", ProjectID: unassigned, OpenedAt: t0,
	})
	for _, ev := range []struct {
		inv    int64
		state  investigations.State
		offset time.Duration
	}{
		// The first event of newrelic is too old; the later ones, attached
		// to it, still count.
		{newrelic, investigations.StateFiring, -time.Millisecond},
		{newrelic, investigations.StateFiring, 0},
		{newrelic, investigations.StateFiring, time.Millisecond},
		{newrelic, investigations.StateResolved, 2 * time.Millisecond},
		{azure, investigations.StateFiring, time.Millisecond},
		{azure, investigations.StateResolved, 2 * time.Millisecond},
	} {
		addEvent(t, db, ev.inv, ev.state, investigations.SeverityHigh, since.Add(ev.offset))
	}

	o := mustOverview(t, s, since)
	if o.NewRelic != 2 || o.Azure != 1 {
		t.Errorf("NewRelic, Azure = %d, %d, want 2, 1", o.NewRelic, o.Azure)
	}
}

func TestOverviewRuns(t *testing.T) {
	t.Parallel()
	t.Run("states", func(t *testing.T) {
		t.Parallel()
		db, s := openStore(t)
		later := addStartedRun(t, db, "later", investigations.RunInvestigating, t0.Add(2*time.Minute))
		earlier := addStartedRun(t, db, "earlier", investigations.RunInvestigating, t0.Add(time.Minute))
		addStartedRun(t, db, "waiting", investigations.RunQueued, t0.Add(3*time.Minute))
		addStartedRun(t, db, "done", investigations.RunReported, t0.Add(4*time.Minute))

		o := mustOverview(t, s, t0)
		checkInvestigating(t, s, o, 2)
		if o.Queued != 1 {
			t.Errorf("Queued = %d, want 1", o.Queued)
		}
		if want := []investigations.CurrentRun{later, earlier}; !reflect.DeepEqual(o.Current, want) {
			t.Errorf("Current = %+v, want %+v", o.Current, want)
		}
	})
	t.Run("more than Current holds", func(t *testing.T) {
		t.Parallel()
		db, s := openStore(t)
		var want []investigations.CurrentRun
		for i := range investigations.OverviewCurrent + 1 {
			want = append(want, addStartedRun(t, db, fmt.Sprintf("run %d", i), investigations.RunInvestigating,
				t0.Add(time.Duration(i)*time.Minute)))
		}
		slices.Reverse(want)

		o := mustOverview(t, s, t0)
		checkInvestigating(t, s, o, 9)
		if !reflect.DeepEqual(o.Current, want[:8]) {
			t.Errorf("Current = %+v, want %+v", o.Current, want[:8])
		}
	})
}

func TestOverviewAlertItems(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	storefront := addProject(t, db, "storefront")
	// Every investigation is low and no event is, so a low item would show
	// the investigation's severity.
	summary := investigations.Summary{Severity: investigations.SeverityLow, OpenedAt: t0}
	addInv := func(title, source string, projectID int64) int64 {
		sum := summary
		sum.Title, sum.Source, sum.ProjectID = title, source, projectID
		return addSummary(t, db, sum)
	}
	noRun := addInv("no run", "newrelic", unassigned)
	rerun := addInv("checkout errors", "newrelic", storefront)
	untitled := addInv("", "azure", unassigned)

	firing := func(inv int64, severity investigations.Severity, offset time.Duration) int64 {
		return addEvent(t, db, inv, investigations.StateFiring, severity, t0.Add(offset))
	}
	// 16 events of noRun, the first of which is the 21st newest.
	var attached []int64
	for i := range 16 {
		attached = append(attached, firing(noRun, investigations.SeverityMedium, time.Duration(i)*time.Minute))
	}
	rerunFirst := firing(rerun, investigations.SeverityCritical, time.Hour)
	// Three events of one millisecond: the ids rise, the investigations do
	// not.
	untitledFirst := firing(untitled, investigations.SeverityHigh, 2*time.Hour)
	rerunSecond := firing(rerun, investigations.SeverityMedium, 2*time.Hour)
	rerunThird := firing(rerun, investigations.SeverityHigh, 2*time.Hour)
	// Received before them, stored after them.
	untitledSecond := firing(untitled, investigations.SeverityMedium, 90*time.Minute)
	addEvent(t, db, untitled, investigations.StateResolved, investigations.SeverityHigh, t0.Add(3*time.Hour))

	fix := investigations.Report{Summary: "s", Finding: "f", Fix: "restart it", FixKind: investigations.FixText}
	// The run with the highest number is not the one with the highest id.
	addRun(t, db, investigations.Run{
		InvestigationID: rerun, Number: 2, AlertEventID: rerunFirst, State: investigations.RunFailed,
		EndReason: investigations.ReasonBudgetTurns, Spend: investigations.Spend{Turns: 30},
	})
	addRun(t, db, investigations.Run{
		InvestigationID: rerun, Number: 1, AlertEventID: rerunFirst, State: investigations.RunReported,
		Spend: investigations.Spend{Turns: 9}, Report: fix,
	})
	addRun(t, db, investigations.Run{
		InvestigationID: untitled, Number: 1, AlertEventID: untitledFirst, State: investigations.RunReported,
		Spend: investigations.Spend{Turns: 5}, Report: fix,
	})

	ofRerun := investigations.AlertItem{
		InvestigationID: rerun, Title: "checkout errors", Source: "newrelic", ProjectID: storefront, Project: "storefront",
		State: investigations.RunFailed, EndReason: investigations.ReasonBudgetTurns, Turns: 30,
	}
	ofUntitled := investigations.AlertItem{
		InvestigationID: untitled, Source: "azure", ProjectID: unassigned, Project: "Unassigned",
		State: investigations.RunReported, Turns: 5, HasFix: true,
	}
	ofNoRun := investigations.AlertItem{
		InvestigationID: noRun, Title: "no run", Source: "newrelic", ProjectID: unassigned, Project: "Unassigned",
	}
	item := func(of investigations.AlertItem, id int64, severity investigations.Severity, offset time.Duration, first bool) investigations.AlertItem {
		of.EventID, of.Severity, of.At, of.First = id, severity, t0.Add(offset), first
		return of
	}
	want := []investigations.AlertItem{
		item(ofUntitled, untitledFirst, investigations.SeverityHigh, 2*time.Hour, true),
		item(ofRerun, rerunThird, investigations.SeverityHigh, 2*time.Hour, false),
		item(ofRerun, rerunSecond, investigations.SeverityMedium, 2*time.Hour, false),
		item(ofUntitled, untitledSecond, investigations.SeverityMedium, 90*time.Minute, false),
		item(ofRerun, rerunFirst, investigations.SeverityCritical, time.Hour, true),
	}
	for i := 15; i >= 1; i-- {
		want = append(want, item(ofNoRun, attached[i], investigations.SeverityMedium, time.Duration(i)*time.Minute, false))
	}

	// The list does not depend on since.
	got := mustOverview(t, s, t0.Add(24*time.Hour)).Alerts
	if len(got) != 20 || len(want) != 20 {
		t.Fatalf("%d alerts, %d wanted, want 20 of each", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("alert %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestOverviewEmpty(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	o := mustOverview(t, s, t0)
	want := investigations.Overview{Current: []investigations.CurrentRun{}, Alerts: []investigations.AlertItem{}}
	if !reflect.DeepEqual(o, want) {
		t.Errorf("Overview = %#v, want zero counts and empty slices that are not nil", o)
	}
	checkInvestigating(t, s, o, 0)
}

// The parts are of one state: a run and its event committed after the
// first statement are in none of the later ones (ADR 0031 decision 1).
func TestOverviewReadsOneState(t *testing.T) {
	t.Parallel()
	db, s := openStore(t)
	added := false
	s.observe = func(query string, _ int) {
		if query == overviewRunCountsSQL && !added {
			added = true
			addStartedRun(t, db, "between", investigations.RunInvestigating, t0)
		}
	}
	o := mustOverview(t, s, t0)
	if !added {
		t.Fatal("the run counts statement was not observed")
	}
	if o.NewRelic != 0 || o.Investigating != 0 || len(o.Current) != 0 || len(o.Alerts) != 0 {
		t.Errorf("Overview = %+v, want nothing committed after it began", o)
	}
}

func TestOverviewReadsNoReportText(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	got := observeReads(s)
	mustOverview(t, s, t0)
	if _, err := s.InvestigatingCount(t.Context()); err != nil {
		t.Fatalf("InvestigatingCount: %v", err)
	}
	if len(*got) == 0 {
		t.Fatal("no statement observed")
	}
	fixes := 0
	for _, st := range *got {
		for _, column := range []string{"summary", "finding", "payload"} {
			if strings.Contains(st.query, column) {
				t.Errorf("a statement names %s: %s", column, st.query)
			}
		}
		fixes += strings.Count(st.query, "fix IS NOT NULL")
		if rest := strings.ReplaceAll(st.query, "fix IS NOT NULL", ""); strings.Contains(rest, "fix") {
			t.Errorf("a statement reads fix: %s", st.query)
		}
	}
	if fixes != 1 {
		t.Errorf("fix IS NOT NULL appears %d times, want once", fixes)
	}
}

func TestOverviewPlans(t *testing.T) {
	t.Parallel()
	_, s := openStore(t)
	for _, tc := range []struct {
		name  string
		query string
		args  []any
		// want holds, for each line the plan must have, its parts.
		want [][]string
		// sorted says that the plan may sort.
		sorted bool
	}{
		{"alert counts", overviewAlertCountsSQL, []any{t0}, [][]string{
			{"SEARCH e ", "COVERING INDEX alert_events_firing", "received_at>?"},
			{"SEARCH i ", "INTEGER PRIMARY KEY"},
		}, true},
		{"newest event ids", newestFiringSQL, []any{investigations.OverviewAlerts}, [][]string{
			{"COVERING INDEX alert_events_firing"},
		}, false},
		{"alerts", overviewAlertsSQL, []any{investigations.OverviewAlerts}, [][]string{
			{"COVERING INDEX alert_events_firing"},
			{"SEARCH e ", "INTEGER PRIMARY KEY"},
			{"SEARCH i ", "INTEGER PRIMARY KEY"},
			{"SEARCH p ", "INTEGER PRIMARY KEY"},
			{"SEARCH r ", "investigation_runs_number"},
			{"SEARCH m ", "investigation_runs_number"},
			{"SEARCH f ", "alert_events_investigation"},
		}, true},
		{"run counts", overviewRunCountsSQL, nil, [][]string{{"SEARCH ", "investigation_runs_open"}}, false},
		{"current runs", overviewCurrentSQL, []any{investigations.OverviewCurrent}, [][]string{
			{"SEARCH r ", "investigation_runs_open"},
		}, true},
		{"investigating count", investigatingCountSQL, nil, [][]string{{"SEARCH ", "investigation_runs_open"}}, false},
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
