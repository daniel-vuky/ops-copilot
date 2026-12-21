package sqlite

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// openRunStore is openStore with one investigation of two events already
// stored, so the ids of later investigations and their events never
// coincide.
func openRunStore(t *testing.T) (*platformsqlite.DB, *Store) {
	t.Helper()
	db, s := openStore(t)
	pad := open(t, db, s, newInvestigation("padding", t0), firing(t0))
	attach(t, db, s, pad, firing(t0))
	return db, s
}

// openInv opens investigation name with a firing first event at t0 and
// returns its id and the first event's id, checked against the stored
// row.
func openInv(t *testing.T, db *platformsqlite.DB, s *Store, name string) (id, eventID int64) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, eventID, err = s.Open(ctx, newInvestigation(name, t0), firing(t0))
		return err
	})
	if ids := eventIDs(t, db, id); len(ids) != 1 || ids[0] != eventID || eventID == id {
		t.Fatalf("Open(%s) = investigation %d, event %d; stored events %v", name, id, eventID, ids)
	}
	return id, eventID
}

// alertRun returns a new run of origin alert on investigation invID and
// event eventID, created at t0.
func alertRun(invID, eventID int64) investigations.NewRun {
	return investigations.NewRun{
		InvestigationID: invID,
		AlertEventID:    eventID,
		Origin:          investigations.OriginAlert,
		At:              t0,
	}
}

// insertRun runs InsertRun in its own Write.
func insertRun(t *testing.T, db *platformsqlite.DB, s *Store, nr investigations.NewRun) investigations.Run {
	t.Helper()
	var r investigations.Run
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		r, err = s.InsertRun(ctx, nr)
		return err
	})
	return r
}

// mustRun returns run id, failing the test when it is missing.
func mustRun(t *testing.T, s *Store, id int64) investigations.Run {
	t.Helper()
	r, ok, err := s.GetRun(t.Context(), id)
	if err != nil || !ok {
		t.Fatalf("GetRun(%d) = %v, %v", id, ok, err)
	}
	return r
}

// start runs Start in its own Write and returns its result.
func start(t *testing.T, db *platformsqlite.DB, s *Store, id int64, at time.Time) bool {
	t.Helper()
	var ok bool
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		ok, err = s.Start(ctx, id, at)
		return err
	})
	return ok
}

// record runs Record in its own Write.
func record(t *testing.T, db *platformsqlite.DB, s *Store, id int64, u investigations.RunUpdate) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error {
		return s.Record(ctx, id, u)
	})
}

// finish runs Finish in its own Write and returns its result.
func finish(t *testing.T, db *platformsqlite.DB, s *Store, id int64, f investigations.Finish) bool {
	t.Helper()
	var ok bool
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		ok, err = s.Finish(ctx, id, f)
		return err
	})
	return ok
}

// requeue runs Requeue in its own Write and returns its result.
func requeue(t *testing.T, db *platformsqlite.DB, s *Store, id int64) bool {
	t.Helper()
	var ok bool
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		ok, err = s.Requeue(ctx, id)
		return err
	})
	return ok
}

// steps returns the stored steps of run id.
func steps(t *testing.T, s *Store, id int64) []investigations.StoredStep {
	t.Helper()
	out, err := s.Steps(t.Context(), id)
	if err != nil {
		t.Fatalf("Steps(%d): %v", id, err)
	}
	return out
}

// step returns a stored step whose texts end in name, at t0 plus offset.
func step(name string, offset time.Duration) investigations.StoredStep {
	return investigations.StoredStep{
		Tool:      "echo",
		Arguments: `{"text":"` + name + `"}`,
		Outcome:   "ok",
		Answer:    "answer " + name,
		Duration:  1234 * time.Millisecond,
		At:        t0.Add(offset),
	}
}

// exec runs one statement in its own Write and returns its error.
func exec(t *testing.T, db *platformsqlite.DB, query string, args ...any) error {
	t.Helper()
	return db.Write(t.Context(), func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
}

// count returns the result of a count query on the reader pool.
func count(t *testing.T, db *platformsqlite.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// eventIDs returns the ids of investigation id's events in insert order.
func eventIDs(t *testing.T, db *platformsqlite.DB, id int64) []int64 {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(),
		"SELECT id FROM alert_events WHERE investigation_id = ? ORDER BY id", id)
	if err != nil {
		t.Fatalf("read event ids: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan event id: %v", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read event ids: %v", err)
	}
	return out
}

func TestInsertRunNumbers(t *testing.T) {
	db, s := openRunStore(t)
	a, ea := openInv(t, db, s, "a")
	b, eb := openInv(t, db, s, "b")

	for want := 1; want <= 3; want++ {
		r := insertRun(t, db, s, alertRun(a, ea))
		if r.ID <= 0 || r.Number != want || r.InvestigationID != a || r.AlertEventID != ea {
			t.Errorf("run %d = id %d number %d inv %d event %d, want number %d inv %d event %d",
				want, r.ID, r.Number, r.InvestigationID, r.AlertEventID, want, a, ea)
		}
		if r.State != investigations.RunQueued || r.Origin != investigations.OriginAlert ||
			r.RequestedBy != "" || r.EndReason != "" || r.JobID != 0 || r.StoppedBy != "" ||
			r.StopRequestedAt != nil || r.StartedAt != nil || r.FinishedAt != nil ||
			r.Spend != (investigations.Spend{}) || r.Report != (investigations.Report{}) || r.StepsOmitted != 0 {
			t.Errorf("run %d = %+v, want a fresh queued alert run", want, r)
		}
		if !r.CreatedAt.Equal(t0) || r.CreatedAt.Location() != time.UTC {
			t.Errorf("CreatedAt = %v, want %v in UTC", r.CreatedAt, t0)
		}
		if got := mustRun(t, s, r.ID); !reflect.DeepEqual(got, r) {
			t.Errorf("GetRun = %+v, want the inserted %+v", got, r)
		}
	}

	// Numbers are counted per investigation.
	rb := insertRun(t, db, s, alertRun(b, eb))
	if rb.Number != 1 {
		t.Errorf("first run of b: number %d, want 1", rb.Number)
	}

	// A rerun keeps who asked for it.
	nr := alertRun(b, eb)
	nr.Origin, nr.RequestedBy = investigations.OriginRerun, "member@example.com"
	rerun := insertRun(t, db, s, nr)
	if rerun.Number != 2 || rerun.Origin != investigations.OriginRerun || rerun.RequestedBy != "member@example.com" ||
		rerun.State != investigations.RunQueued {
		t.Errorf("rerun = %+v, want number 2, rerun, member@example.com, queued", rerun)
	}
}

func TestRunChecks(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")

	// number is unique per investigation, so every case gets its own.
	number := 0
	insert := func(edit map[string]any) error {
		number++
		cols := map[string]any{
			"investigation_id": inv, "number": number, "alert_event_id": ev,
			"origin": "alert", "requested_by": nil, "state": "queued", "end_reason": nil,
			"job_id": nil, "stopped_by": nil, "stop_requested_at": nil,
			"tokens": 0, "turns": 0, "running_ms": 0,
			"created_at": t0.UnixMilli(), "started_at": nil, "finished_at": nil,
			"summary": nil, "finding": nil, "fix": nil, "fix_kind": nil, "steps_omitted": 0,
		}
		maps.Copy(cols, edit)
		names := slices.Sorted(maps.Keys(cols))
		args := make([]any, len(names))
		for i, n := range names {
			args[i] = cols[n]
		}
		q := "INSERT INTO investigation_runs (" + strings.Join(names, ", ") + ") VALUES (?" +
			strings.Repeat(", ?", len(names)-1) + ")"
		return exec(t, db, q, args...)
	}
	final := map[string]any{"state": "failed", "finished_at": t0.UnixMilli()}
	with := func(base map[string]any, kv ...any) map[string]any {
		out := maps.Clone(base)
		if out == nil {
			out = map[string]any{}
		}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}

	accepted := []struct {
		name string
		edit map[string]any
	}{
		{"a fresh queued run", nil},
		{"a rerun with requested_by", with(nil, "origin", "rerun", "requested_by", "member@example.com")},
		{"a fix with its kind", with(final, "state", "reported", "fix", "x", "fix_kind", "diff", "summary", "s", "finding", "f")},
		{"a final run with a reason", with(final, "end_reason", "budget_time")},
		{"a stop request", with(nil, "stopped_by", "member@example.com", "stop_requested_at", t0.UnixMilli())},
	}
	for _, tc := range accepted {
		if err := insert(tc.edit); err != nil {
			t.Errorf("%s: %v, want accepted", tc.name, err)
		}
	}

	refused := []struct {
		name string
		edit map[string]any
	}{
		{"unknown state", with(nil, "state", "running")},
		{"unknown reason", with(final, "end_reason", "timeout")},
		{"reason on a run that is not final", with(nil, "end_reason", "budget_time")},
		{"final run without finished_at", with(nil, "state", "reported")},
		{"finished_at on a run that is not final", with(nil, "finished_at", t0.UnixMilli())},
		{"unknown origin", with(nil, "origin", "manual")},
		{"fix without fix_kind", with(final, "fix", "x")},
		{"fix_kind without fix", with(final, "fix_kind", "text")},
		{"unknown fix_kind", with(final, "fix", "x", "fix_kind", "patch")},
		{"rerun without requested_by", with(nil, "origin", "rerun")},
		{"alert with requested_by", with(nil, "requested_by", "member@example.com")},
		{"stopped_by without stop_requested_at", with(nil, "stopped_by", "member@example.com")},
		{"stop_requested_at without stopped_by", with(nil, "stop_requested_at", t0.UnixMilli())},
		{"negative tokens", with(nil, "tokens", -1)},
		{"negative turns", with(nil, "turns", -1)},
		{"negative running_ms", with(nil, "running_ms", -1)},
		{"negative steps_omitted", with(nil, "steps_omitted", -1)},
		{"number 0", with(nil, "number", 0)},
		{"NUL in finding", with(nil, "finding", "a\x00b")},
		{"NUL in summary", with(nil, "summary", "a\x00b")},
		{"NUL in fix", with(final, "fix", "a\x00b", "fix_kind", "text")},
		{"NUL in requested_by", with(nil, "origin", "rerun", "requested_by", "a\x00b")},
		{"NUL in stopped_by", with(nil, "stopped_by", "a\x00b", "stop_requested_at", t0.UnixMilli())},
		{"created_at as text", with(nil, "created_at", "2026-12-01")},
		{"unknown event", with(nil, "alert_event_id", ev+1000)},
	}
	for _, tc := range refused {
		if err := insert(tc.edit); err == nil {
			t.Errorf("%s: accepted, want a refusal", tc.name)
		}
	}

	// Steps.
	run := insertRun(t, db, s, alertRun(inv, ev))
	seq := 0
	insertStep := func(edit map[string]any) error {
		seq++
		cols := map[string]any{
			"run_id": run.ID, "seq": seq, "tool": "echo", "arguments": "{}", "outcome": "ok",
			"answer": "fine", "duration_ms": 0, "called_at": t0.UnixMilli(),
		}
		maps.Copy(cols, edit)
		names := slices.Sorted(maps.Keys(cols))
		args := make([]any, len(names))
		for i, n := range names {
			args[i] = cols[n]
		}
		q := "INSERT INTO investigation_steps (" + strings.Join(names, ", ") + ") VALUES (?" +
			strings.Repeat(", ?", len(names)-1) + ")"
		return exec(t, db, q, args...)
	}
	for _, outcome := range []string{"ok", "refused", "busy", "cancelled", "ended", "dropped", "failed"} {
		if err := insertStep(with(nil, "outcome", outcome)); err != nil {
			t.Errorf("step with outcome %s: %v, want accepted", outcome, err)
		}
	}
	stepRefused := []struct {
		name string
		edit map[string]any
	}{
		{"unknown outcome", with(nil, "outcome", "timeout")},
		{"NUL in answer", with(nil, "answer", "a\x00b")},
		{"NUL in arguments", with(nil, "arguments", "{\x00}")},
		{"NUL in tool", with(nil, "tool", "a\x00b")},
		{"negative duration_ms", with(nil, "duration_ms", -1)},
		{"seq 0", with(nil, "seq", 0)},
		{"duplicate seq", with(nil, "seq", 1)},
		{"unknown run", with(nil, "run_id", run.ID+1000)},
	}
	for _, tc := range stepRefused {
		if err := insertStep(tc.edit); err == nil {
			t.Errorf("step %s: accepted, want a refusal", tc.name)
		}
	}
}

func TestStartClearsAttempt(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(inv, ev))
	t1, t2 := t0.Add(time.Minute), t0.Add(2*time.Minute)

	if !start(t, db, s, r.ID, t1) {
		t.Fatal("Start(queued) = false, want true")
	}
	record(t, db, s, r.ID, investigations.RunUpdate{
		AddSpend:   investigations.Spend{Tokens: 10, Turns: 1, Running: time.Second},
		Steps:      []investigations.StoredStep{step("1", 0), step("2", time.Second)},
		AddOmitted: 3,
		SetFinding: true,
		Finding:    "provisional",
	})
	// Provisional summary and fix are not written by Record; set them so
	// Start is seen clearing them.
	if err := exec(t, db, "UPDATE investigation_runs SET summary = 's', fix = 'f', fix_kind = 'text' WHERE id = ?", r.ID); err != nil {
		t.Fatal(err)
	}

	// Start again while investigating: an attempt that was cut off.
	if !start(t, db, s, r.ID, t2) {
		t.Fatal("Start(investigating) = false, want true")
	}
	got := mustRun(t, s, r.ID)
	if got.State != investigations.RunInvestigating {
		t.Errorf("state = %s, want investigating", got.State)
	}
	if got.StartedAt == nil || !got.StartedAt.Equal(t1) {
		t.Errorf("StartedAt = %v, want %v from the first start", got.StartedAt, t1)
	}
	if got.Report != (investigations.Report{}) || got.StepsOmitted != 0 {
		t.Errorf("Report = %+v, StepsOmitted = %d, want cleared", got.Report, got.StepsOmitted)
	}
	if n := count(t, db, `SELECT count(*) FROM investigation_runs WHERE id = ?
		AND summary IS NULL AND finding IS NULL AND fix IS NULL AND fix_kind IS NULL`, r.ID); n != 1 {
		t.Errorf("report columns not all NULL")
	}
	if st := steps(t, s, r.ID); len(st) != 0 {
		t.Errorf("steps = %d, want none", len(st))
	}
	// The spend is kept (ADR 0024 §12.6, ADR 0004 §6).
	if want := (investigations.Spend{Tokens: 10, Turns: 1, Running: time.Second}); got.Spend != want {
		t.Errorf("Spend = %+v, want %+v kept", got.Spend, want)
	}

	// After a requeue the next start also keeps the first started_at.
	if !requeue(t, db, s, r.ID) || !start(t, db, s, r.ID, t2) {
		t.Fatal("Requeue then Start = false, want true")
	}
	if got := mustRun(t, s, r.ID); got.StartedAt == nil || !got.StartedAt.Equal(t1) {
		t.Errorf("StartedAt after requeue = %v, want %v", got.StartedAt, t1)
	}
}

func TestStartRefusesFinal(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(inv, ev))
	start(t, db, s, r.ID, t0)
	record(t, db, s, r.ID, investigations.RunUpdate{Steps: []investigations.StoredStep{step("1", 0)}})
	finish(t, db, s, r.ID, investigations.Finish{
		State:  investigations.RunReported,
		At:     t0.Add(time.Minute),
		Report: &investigations.Report{Summary: "s", Finding: "f"},
	})
	before := mustRun(t, s, r.ID)

	if start(t, db, s, r.ID, t0.Add(2*time.Minute)) {
		t.Error("Start(reported) = true, want false")
	}
	if got := mustRun(t, s, r.ID); !reflect.DeepEqual(got, before) {
		t.Errorf("run after refused Start = %+v, want %+v", got, before)
	}
	if st := steps(t, s, r.ID); len(st) != 1 {
		t.Errorf("steps after refused Start = %d, want 1 kept", len(st))
	}
	if start(t, db, s, r.ID+1000, t0) {
		t.Error("Start(unknown) = true, want false")
	}
}

func TestRecordAppendsStepsAndSpend(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(inv, ev))
	start(t, db, s, r.ID, t0)

	s1, s2, s3 := step("1", 0), step("2", time.Second), step("3", 2*time.Second)
	s3.Outcome, s3.Duration = "dropped", 0
	record(t, db, s, r.ID, investigations.RunUpdate{
		AddSpend:   investigations.Spend{Tokens: 100, Turns: 1, Running: 1500 * time.Millisecond},
		Steps:      []investigations.StoredStep{s1, s2},
		SetFinding: true,
		Finding:    "first finding",
	})
	record(t, db, s, r.ID, investigations.RunUpdate{
		AddSpend:   investigations.Spend{Tokens: 50, Turns: 1, Running: 500 * time.Millisecond},
		Steps:      []investigations.StoredStep{s3},
		AddOmitted: 2,
	})

	if got, want := steps(t, s, r.ID), []investigations.StoredStep{s1, s2, s3}; !reflect.DeepEqual(got, want) {
		t.Errorf("Steps = %+v, want %+v", got, want)
	}
	if n := count(t, db, "SELECT count(*) FROM investigation_steps WHERE run_id = ? AND seq IN (1, 2, 3)", r.ID); n != 3 {
		t.Errorf("seq 1, 2, 3 rows = %d, want 3", n)
	}
	got := mustRun(t, s, r.ID)
	if want := (investigations.Spend{Tokens: 150, Turns: 2, Running: 2 * time.Second}); got.Spend != want {
		t.Errorf("Spend = %+v, want %+v", got.Spend, want)
	}
	if got.Report.Finding != "first finding" || got.StepsOmitted != 2 {
		t.Errorf("Finding = %q, StepsOmitted = %d, want the first finding kept and 2", got.Report.Finding, got.StepsOmitted)
	}
	if got.Report.Summary != "" || got.Report.Fix != "" {
		t.Errorf("Report = %+v, want only the finding", got.Report)
	}

	// SetFinding with "" stores NULL.
	record(t, db, s, r.ID, investigations.RunUpdate{SetFinding: true})
	if n := count(t, db, "SELECT count(*) FROM investigation_runs WHERE id = ? AND finding IS NULL", r.ID); n != 1 {
		t.Error("finding after SetFinding \"\" is not NULL")
	}

	// On a final run, SetFinding no longer replaces the finding; the spend
	// still adds.
	finish(t, db, s, r.ID, investigations.Finish{State: investigations.RunReported, At: t0,
		Report: &investigations.Report{Summary: "s", Finding: "final finding"}})
	before := mustRun(t, s, r.ID)
	record(t, db, s, r.ID, investigations.RunUpdate{
		AddSpend: investigations.Spend{Tokens: 1}, SetFinding: true, Finding: "late provisional",
	})
	after := mustRun(t, s, r.ID)
	if after.Report != before.Report {
		t.Errorf("final report after Record = %+v, want unchanged %+v", after.Report, before.Report)
	}
	if after.Spend.Tokens != before.Spend.Tokens+1 {
		t.Errorf("tokens after Record on a final run = %d, want %d", after.Spend.Tokens, before.Spend.Tokens+1)
	}

	// A run that does not exist, or a negative addition, is refused.
	for name, tc := range map[string]struct {
		id int64
		u  investigations.RunUpdate
	}{
		"unknown run":      {r.ID + 1000, investigations.RunUpdate{AddSpend: investigations.Spend{Tokens: 1}}},
		"negative tokens":  {r.ID, investigations.RunUpdate{AddSpend: investigations.Spend{Tokens: -1}}},
		"negative turns":   {r.ID, investigations.RunUpdate{AddSpend: investigations.Spend{Turns: -1}}},
		"negative running": {r.ID, investigations.RunUpdate{AddSpend: investigations.Spend{Running: -time.Millisecond}}},
		"negative omitted": {r.ID, investigations.RunUpdate{AddOmitted: -1}},
	} {
		err := db.Write(t.Context(), func(ctx context.Context) error { return s.Record(ctx, tc.id, tc.u) })
		if err == nil {
			t.Errorf("Record(%s) = nil, want an error", name)
		}
	}
}

func TestFinishOnlyOnce(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(inv, ev))
	start(t, db, s, r.ID, t0)
	t1 := t0.Add(time.Minute)

	report := investigations.Report{Summary: "s", Finding: "f", Fix: "@@ -1 +1 @@", FixKind: investigations.FixDiff}
	if !finish(t, db, s, r.ID, investigations.Finish{State: investigations.RunReported, At: t1, Report: &report}) {
		t.Fatal("first Finish = false, want true")
	}
	got := mustRun(t, s, r.ID)
	if got.State != investigations.RunReported || got.EndReason != "" || got.Report != report ||
		got.FinishedAt == nil || !got.FinishedAt.Equal(t1) {
		t.Errorf("after Finish: %+v, want reported with %+v at %v", got, report, t1)
	}

	if finish(t, db, s, r.ID, investigations.Finish{
		State: investigations.RunFailed, Reason: investigations.ReasonInvestigatorFailed,
		At: t1.Add(time.Minute), Report: &investigations.Report{Summary: "other", Finding: "other"},
	}) {
		t.Error("second Finish = true, want false")
	}
	if again := mustRun(t, s, r.ID); !reflect.DeepEqual(again, got) {
		t.Errorf("after second Finish: %+v, want unchanged %+v", again, got)
	}

	// A state that is not final is refused before any statement.
	err := db.Write(t.Context(), func(ctx context.Context) error {
		_, err := s.Finish(ctx, r.ID, investigations.Finish{State: investigations.RunQueued, At: t1})
		return err
	})
	if err == nil {
		t.Error("Finish(queued) = nil, want an error")
	}
}

func TestFinishBudgetSummary(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	const budget = "Partial finding: the run reached its token budget."

	// With a provisional finding, the summary is set and the finding kept.
	a := insertRun(t, db, s, alertRun(inv, ev))
	start(t, db, s, a.ID, t0)
	record(t, db, s, a.ID, investigations.RunUpdate{SetFinding: true, Finding: "partial"})
	if !finish(t, db, s, a.ID, investigations.Finish{
		State: investigations.RunFailed, Reason: investigations.ReasonBudgetTokens, At: t0, BudgetSummary: budget,
	}) {
		t.Fatal("Finish(a) = false, want true")
	}
	got := mustRun(t, s, a.ID)
	if got.State != investigations.RunFailed || got.EndReason != investigations.ReasonBudgetTokens ||
		got.Report != (investigations.Report{Summary: budget, Finding: "partial"}) {
		t.Errorf("run a = %s %s %+v, want failed budget_tokens with the budget summary", got.State, got.EndReason, got.Report)
	}

	// With no finding, the summary stays NULL.
	b := insertRun(t, db, s, alertRun(inv, ev))
	start(t, db, s, b.ID, t0)
	if !finish(t, db, s, b.ID, investigations.Finish{
		State: investigations.RunFailed, Reason: investigations.ReasonBudgetTurns, At: t0, BudgetSummary: budget,
	}) {
		t.Fatal("Finish(b) = false, want true")
	}
	if n := count(t, db, "SELECT count(*) FROM investigation_runs WHERE id = ? AND summary IS NULL AND finding IS NULL", b.ID); n != 1 {
		t.Error("run b: summary set without a finding")
	}

	// With no report and no budget summary, the provisional finding is kept.
	c := insertRun(t, db, s, alertRun(inv, ev))
	start(t, db, s, c.ID, t0)
	record(t, db, s, c.ID, investigations.RunUpdate{SetFinding: true, Finding: "kept"})
	finish(t, db, s, c.ID, investigations.Finish{State: investigations.RunStopped, At: t0})
	if got := mustRun(t, s, c.ID); got.Report != (investigations.Report{Finding: "kept"}) {
		t.Errorf("run c report = %+v, want the finding kept", got.Report)
	}
}

func TestFinishSkippedFromQueued(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(inv, ev))
	t1 := t0.Add(time.Second)

	if !finish(t, db, s, r.ID, investigations.Finish{
		State: investigations.RunSkipped, Reason: investigations.ReasonQueueFull, At: t1,
	}) {
		t.Fatal("Finish(queued, no job) = false, want true")
	}
	got := mustRun(t, s, r.ID)
	if got.State != investigations.RunSkipped || got.EndReason != investigations.ReasonQueueFull ||
		got.FinishedAt == nil || !got.FinishedAt.Equal(t1) || got.JobID != 0 || got.StartedAt != nil {
		t.Errorf("skipped run = %+v, want skipped queue_full at %v with no job and no start", got, t1)
	}
}

func TestSetJob(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(inv, ev))
	mustWrite(t, db, func(ctx context.Context) error { return s.SetJob(ctx, r.ID, 42) })
	if got := mustRun(t, s, r.ID); got.JobID != 42 {
		t.Errorf("JobID = %d, want 42", got.JobID)
	}
	for name, ids := range map[string][2]int64{"unknown run": {r.ID + 1000, 7}, "job 0": {r.ID, 0}} {
		err := db.Write(t.Context(), func(ctx context.Context) error { return s.SetJob(ctx, ids[0], ids[1]) })
		if err == nil {
			t.Errorf("SetJob(%s) = nil, want an error", name)
		}
	}
}

func TestRequestStopKeepsFirst(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(inv, ev))
	t1, t2 := t0.Add(time.Minute), t0.Add(2*time.Minute)

	mustWrite(t, db, func(ctx context.Context) error { return s.RequestStop(ctx, r.ID, "first@example.com", t1) })
	mustWrite(t, db, func(ctx context.Context) error { return s.RequestStop(ctx, r.ID, "second@example.com", t2) })
	got := mustRun(t, s, r.ID)
	if got.StoppedBy != "first@example.com" || got.StopRequestedAt == nil || !got.StopRequestedAt.Equal(t1) {
		t.Errorf("stop = %q %v, want first@example.com %v", got.StoppedBy, got.StopRequestedAt, t1)
	}
	if got.State != investigations.RunQueued {
		t.Errorf("state = %s, want queued: RequestStop changes no state", got.State)
	}

	err := db.Write(t.Context(), func(ctx context.Context) error {
		return s.RequestStop(ctx, r.ID+1000, "first@example.com", t1)
	})
	if err == nil {
		t.Error("RequestStop(unknown) = nil, want an error")
	}
}

func TestRequeue(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(inv, ev))

	if requeue(t, db, s, r.ID) {
		t.Error("Requeue(queued) = true, want false")
	}
	start(t, db, s, r.ID, t0)
	record(t, db, s, r.ID, investigations.RunUpdate{AddSpend: investigations.Spend{Tokens: 5}})
	if !requeue(t, db, s, r.ID) {
		t.Fatal("Requeue(investigating) = false, want true")
	}
	got := mustRun(t, s, r.ID)
	if got.State != investigations.RunQueued || got.StartedAt == nil || got.Spend.Tokens != 5 {
		t.Errorf("after Requeue = %+v, want queued with started_at and spend kept", got)
	}
	start(t, db, s, r.ID, t0)
	finish(t, db, s, r.ID, investigations.Finish{State: investigations.RunStopped, At: t0})
	if requeue(t, db, s, r.ID) {
		t.Error("Requeue(stopped) = true, want false")
	}
}

func TestResetInvestigating(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	queued := insertRun(t, db, s, alertRun(inv, ev))
	inv1 := insertRun(t, db, s, alertRun(inv, ev))
	inv2 := insertRun(t, db, s, alertRun(inv, ev))
	done := insertRun(t, db, s, alertRun(inv, ev))
	for _, id := range []int64{inv1.ID, inv2.ID, done.ID} {
		start(t, db, s, id, t0)
	}
	record(t, db, s, inv1.ID, investigations.RunUpdate{AddSpend: investigations.Spend{Tokens: 7, Turns: 1}})
	finish(t, db, s, done.ID, investigations.Finish{State: investigations.RunReported, At: t0,
		Report: &investigations.Report{Summary: "s", Finding: "f"}})
	queuedBefore, doneBefore := mustRun(t, s, queued.ID), mustRun(t, s, done.ID)

	var n int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		n, err = s.ResetInvestigating(ctx)
		return err
	})
	if n != 2 {
		t.Errorf("ResetInvestigating = %d, want 2", n)
	}
	for _, id := range []int64{inv1.ID, inv2.ID} {
		if got := mustRun(t, s, id); got.State != investigations.RunQueued {
			t.Errorf("run %d state = %s, want queued", id, got.State)
		}
	}
	if got := mustRun(t, s, inv1.ID); got.Spend != (investigations.Spend{Tokens: 7, Turns: 1}) {
		t.Errorf("spend after reset = %+v, want kept", got.Spend)
	}
	if got := mustRun(t, s, queued.ID); !reflect.DeepEqual(got, queuedBefore) {
		t.Errorf("queued run changed: %+v, want %+v", got, queuedBefore)
	}
	if got := mustRun(t, s, done.ID); !reflect.DeepEqual(got, doneBefore) {
		t.Errorf("final run changed: %+v, want %+v", got, doneBefore)
	}
}

func TestRerunEvent(t *testing.T) {
	db, s := openRunStore(t)
	inv, _ := openInv(t, db, s, "a")
	attach(t, db, s, inv, firing(t0.Add(time.Second))) // the latest firing event with a payload
	resolved := firing(t0.Add(2 * time.Second))
	resolved.State = investigations.StateResolved
	attach(t, db, s, inv, resolved) // later, resolved, with a payload
	noPayload := firing(t0.Add(3 * time.Second))
	noPayload.Payload = nil
	attach(t, db, s, inv, noPayload) // later, firing, without a payload
	ids := eventIDs(t, db, inv)

	got, err := s.RerunEvent(t.Context(), inv)
	if err != nil || got != ids[1] {
		t.Errorf("RerunEvent = %d, %v, want %d", got, err, ids[1])
	}

	// With no firing event that keeps its payload, the latest event.
	first := firing(t0)
	first.Payload = nil
	other := open(t, db, s, newInvestigation("b", t0), first)
	attach(t, db, s, other, resolved)
	ids = eventIDs(t, db, other)
	got, err = s.RerunEvent(t.Context(), other)
	if err != nil || got != ids[1] {
		t.Errorf("RerunEvent(no payload) = %d, %v, want the latest %d", got, err, ids[1])
	}

	if _, err := s.RerunEvent(t.Context(), other+1000); err == nil {
		t.Error("RerunEvent(unknown) = nil error, want one")
	}
}

func TestLatestRunAndByNumber(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	other, oev := openInv(t, db, s, "b")

	if _, ok, err := s.LatestRun(t.Context(), inv); ok || err != nil {
		t.Errorf("LatestRun(no run) = %v, %v, want false, nil", ok, err)
	}
	r1 := insertRun(t, db, s, alertRun(inv, ev))
	start(t, db, s, r1.ID, t0)
	finish(t, db, s, r1.ID, investigations.Finish{State: investigations.RunReported, At: t0,
		Report: &investigations.Report{Summary: "s", Finding: "f"}})
	r2 := insertRun(t, db, s, alertRun(inv, ev))
	insertRun(t, db, s, alertRun(other, oev))

	latest, ok, err := s.LatestRun(t.Context(), inv)
	if err != nil || !ok || latest.ID != r2.ID || latest.Number != 2 {
		t.Errorf("LatestRun = %+v, %v, %v, want run 2", latest, ok, err)
	}
	// The investigation's state is its latest run's (ADR 0024 §6).
	if latest.State != investigations.RunQueued {
		t.Errorf("latest state = %s, want queued", latest.State)
	}

	byNumber, ok, err := s.RunByNumber(t.Context(), inv, 1)
	if err != nil || !ok || !reflect.DeepEqual(byNumber, mustRun(t, s, r1.ID)) {
		t.Errorf("RunByNumber(1) = %+v, %v, %v, want run 1", byNumber, ok, err)
	}
	if _, ok, err := s.RunByNumber(t.Context(), inv, 3); ok || err != nil {
		t.Errorf("RunByNumber(3) = %v, %v, want false, nil", ok, err)
	}
	if _, ok, err := s.GetRun(t.Context(), r2.ID+1000); ok || err != nil {
		t.Errorf("GetRun(unknown) = %v, %v, want false, nil", ok, err)
	}

	// Inside a Write, reads see the Write's rows.
	mustWrite(t, db, func(ctx context.Context) error {
		r3, err := s.InsertRun(ctx, alertRun(inv, ev))
		if err != nil {
			return err
		}
		got, ok, err := s.LatestRun(ctx, inv)
		if err != nil {
			return err
		}
		if !ok || got.ID != r3.ID || got.Number != 3 {
			t.Errorf("LatestRun in Write = %+v, %v, want run 3", got, ok)
		}
		return nil
	})
}

func TestEventPayloadNull(t *testing.T) {
	db, s := openRunStore(t)
	_, ev := openInv(t, db, s, "a")
	p, ok, err := s.EventPayload(t.Context(), ev)
	if err != nil || !ok || string(p) != string(firing(t0).Payload) {
		t.Errorf("EventPayload = %q, %v, %v, want the stored payload", p, ok, err)
	}

	first := firing(t0)
	first.Payload = nil
	nullInv := open(t, db, s, newInvestigation("b", t0), first)
	nullEv := eventIDs(t, db, nullInv)[0]
	if p, ok, err := s.EventPayload(t.Context(), nullEv); ok || err != nil || p != nil {
		t.Errorf("EventPayload(NULL) = %q, %v, %v, want nil, false, nil", p, ok, err)
	}
	if p, ok, err := s.EventPayload(t.Context(), nullEv+1000); ok || err != nil || p != nil {
		t.Errorf("EventPayload(unknown) = %q, %v, %v, want nil, false, nil", p, ok, err)
	}

	// Retention clears payloads.
	if err := exec(t, db, "UPDATE alert_events SET payload = NULL WHERE id = ?", ev); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.EventPayload(t.Context(), ev); ok || err != nil {
		t.Errorf("EventPayload after retention = %v, %v, want false, nil", ok, err)
	}
}

func TestRunWritesNeedWriteTx(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	r := insertRun(t, db, s, alertRun(inv, ev))
	ctx := t.Context()

	calls := map[string]func() error{
		"InsertRun": func() error { _, err := s.InsertRun(ctx, alertRun(inv, ev)); return err },
		"SetJob":    func() error { return s.SetJob(ctx, r.ID, 1) },
		"RequestStop": func() error {
			return s.RequestStop(ctx, r.ID, "member@example.com", t0)
		},
		"Start": func() error { _, err := s.Start(ctx, r.ID, t0); return err },
		"Record": func() error {
			return s.Record(ctx, r.ID, investigations.RunUpdate{AddSpend: investigations.Spend{Tokens: 1}})
		},
		"Requeue": func() error { _, err := s.Requeue(ctx, r.ID); return err },
		"Finish": func() error {
			_, err := s.Finish(ctx, r.ID, investigations.Finish{State: investigations.RunStopped, At: t0})
			return err
		},
		"ResetInvestigating": func() error { _, err := s.ResetInvestigating(ctx); return err },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, store.ErrNoWriteTx) {
			t.Errorf("%s outside a Write: %v, want ErrNoWriteTx", name, err)
		}
	}
	if got := mustRun(t, s, r.ID); !reflect.DeepEqual(got, r) {
		t.Errorf("run after refused writes = %+v, want unchanged %+v", got, r)
	}
}

func TestCascadeDeletesRunsAndSteps(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	keep, kev := openInv(t, db, s, "b")
	r := insertRun(t, db, s, alertRun(inv, ev))
	start(t, db, s, r.ID, t0)
	record(t, db, s, r.ID, investigations.RunUpdate{Steps: []investigations.StoredStep{step("1", 0), step("2", 0)}})
	kept := insertRun(t, db, s, alertRun(keep, kev))

	if err := exec(t, db, "DELETE FROM investigations WHERE id = ?", inv); err != nil {
		t.Fatalf("delete investigation: %v", err)
	}
	if n := count(t, db, "SELECT count(*) FROM investigation_runs WHERE investigation_id = ?", inv); n != 0 {
		t.Errorf("runs left = %d, want 0", n)
	}
	if n := count(t, db, "SELECT count(*) FROM investigation_steps WHERE run_id = ?", r.ID); n != 0 {
		t.Errorf("steps left = %d, want 0", n)
	}
	if n := count(t, db, "SELECT count(*) FROM alert_events WHERE investigation_id = ?", inv); n != 0 {
		t.Errorf("events left = %d, want 0", n)
	}
	if _, ok, err := s.GetRun(t.Context(), kept.ID); !ok || err != nil {
		t.Errorf("other investigation's run = %v, %v, want kept", ok, err)
	}

	// An event a run names cannot be deleted on its own.
	if err := exec(t, db, "DELETE FROM alert_events WHERE id = ?", kev); err == nil {
		t.Error("deleting an event a run names = nil, want a foreign key error")
	}
}

func TestInsertRunRefused(t *testing.T) {
	db, s := openRunStore(t)
	inv, ev := openInv(t, db, s, "a")
	cases := []struct {
		name string
		nr   investigations.NewRun
	}{
		{"unknown investigation", alertRun(inv+1000, ev)},
		{"unknown event", alertRun(inv, ev+1000)},
		{"rerun without requested_by", investigations.NewRun{
			InvestigationID: inv, AlertEventID: ev, Origin: investigations.OriginRerun, At: t0,
		}},
		{"alert with requested_by", investigations.NewRun{
			InvestigationID: inv, AlertEventID: ev, Origin: investigations.OriginAlert,
			RequestedBy: "member@example.com", At: t0,
		}},
		{"unknown origin", investigations.NewRun{InvestigationID: inv, AlertEventID: ev, Origin: "manual", At: t0}},
		{"zero time", investigations.NewRun{InvestigationID: inv, AlertEventID: ev, Origin: investigations.OriginAlert}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := db.Write(t.Context(), func(ctx context.Context) error {
				_, err := s.InsertRun(ctx, tc.nr)
				return err
			})
			if err == nil {
				t.Error("InsertRun = nil, want an error")
			}
		})
	}
	if n := count(t, db, "SELECT count(*) FROM investigation_runs"); n != 0 {
		t.Errorf("runs after refused inserts = %d, want 0", n)
	}
}

func TestResetInvestigatingUsesOpenIndex(t *testing.T) {
	db, _ := openRunStore(t)
	var plan []string
	mustWrite(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, "EXPLAIN QUERY PLAN "+resetInvestigatingSQL)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				id, parent, unused int64
				detail             string
			)
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			plan = append(plan, detail)
		}
		return rows.Err()
	})
	if !strings.Contains(strings.Join(plan, "\n"), "investigation_runs_open") {
		t.Errorf("query plan = %q, want it to use investigation_runs_open", plan)
	}
}
