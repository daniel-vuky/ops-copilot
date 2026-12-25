package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// The messages of the read routes (UC-23 plan, Task 4).
const (
	wantBadListQuery   = "the investigations list takes filter (all, open or failed) and offset, each at most once"
	wantBadDetailQuery = "an investigation takes run, a run number, at most once"
	wantBadStepQuery   = "a step takes no query parameter"
	wantReadFault      = "investigations: read request failed"
)

// One path of each read route.
const (
	listURL   = "/api/investigations"
	detailURL = "/api/investigations/42"
	stepURL   = "/api/investigations/42/runs/2/steps/3"
)

// detailCall and stepReadCall record one call to the fake ScreenReader.
type detailCall struct {
	id  int64
	run int
}

type stepReadCall struct {
	id       int64
	run, seq int
}

// fakeReads is the ScreenReader of these tests: it records each call and
// answers what it holds, its data too when err is set.
type fakeReads struct {
	mu      sync.Mutex
	page    investigations.ListPage
	detail  investigations.Detail
	step    investigations.StepView
	missing bool
	err     error

	lists   []investigations.ListQuery
	details []detailCall
	steps   []stepReadCall
}

func (f *fakeReads) List(_ context.Context, q investigations.ListQuery) (investigations.ListPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists = append(f.lists, q)
	return f.page, f.err
}

func (f *fakeReads) Detail(_ context.Context, id int64, run int) (investigations.Detail, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.details = append(f.details, detailCall{id: id, run: run})
	return f.detail, !f.missing, f.err
}

func (f *fakeReads) Step(_ context.Context, id int64, run, seq int) (investigations.StepView, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, stepReadCall{id: id, run: run, seq: seq})
	return f.step, !f.missing, f.err
}

// calls is how many reads the fake served.
func (f *fakeReads) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.lists) + len(f.details) + len(f.steps)
}

// testScreen is the ScreenSettings of these tests.
var testScreen = httpapi.ScreenSettings{
	Mode:      "cli",
	Model:     "claude-opus-5-5",
	Budget:    investigations.Budget{Tokens: 200000, Turns: 30, Time: 10 * time.Minute},
	DisplayTZ: "Asia/Ho_Chi_Minh",
}

// readEnv is the read routes mounted on a plain mux over a fakeReads.
type readEnv struct {
	t     *testing.T
	reads *fakeReads
	mux   *http.ServeMux
	logs  *apiLogs
}

func newReadEnv(t *testing.T, screen httpapi.ScreenSettings) *readEnv {
	t.Helper()
	logs := &apiLogs{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	reads := &fakeReads{}
	mux := http.NewServeMux()
	httpapi.RegisterScreen(apiMux{mux: mux}, reads, screen, logger)
	return &readEnv{t: t, reads: reads, mux: mux, logs: logs}
}

// serve sends req as p (no Principal when p is nil), as env.serve does.
// The request logger writes to the same buffer, so a line written through
// it is seen too.
func (e *readEnv) serve(req *http.Request, p *auth.Principal) *httptest.ResponseRecorder {
	e.t.Helper()
	ctx := logging.WithRequestID(req.Context(), "req-test-1")
	ctx = logging.WithLogger(ctx, slog.New(slog.NewJSONHandler(e.logs, nil)))
	if p != nil {
		ctx = auth.WithPrincipal(ctx, *p)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// get sends a GET of path as the member and checks no-store, which every
// answer of the read routes carries.
func (e *readEnv) get(path string) *httptest.ResponseRecorder {
	e.t.Helper()
	rec := e.serve(httptest.NewRequest(http.MethodGet, path, nil), &apiMember)
	wantNoStore(e.t, rec)
	return rec
}

func wantNoStore(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

// wantJSON checks a 200 JSON answer equal to want, a JSON text: the same
// keys, no more and no fewer, and the same values, null and [] told apart.
func wantJSON(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want JSON", got)
	}
	var gotV, wantV any
	if err := json.Unmarshal(rec.Body.Bytes(), &gotV); err != nil {
		t.Fatalf("body %q is not JSON: %v", rec.Body.String(), err)
	}
	if err := json.Unmarshal([]byte(want), &wantV); err != nil {
		t.Fatalf("the wanted text is not JSON: %v", err)
	}
	if !reflect.DeepEqual(gotV, wantV) {
		t.Fatalf("body = %s\nwant %s", rec.Body.String(), want)
	}
}

// at is a time of these tests in a zone that is not UTC, so an answer that
// skips the conversion shows.
func at(hour, minute int) time.Time {
	return time.Date(2026, 11, 27, hour, minute, 0, 0, time.UTC).In(time.FixedZone("test", 7*3600))
}

func ptr[T any](v T) *T { return &v }

func testSummary() investigations.Summary {
	return investigations.Summary{
		ID: 42, Severity: investigations.SeverityHigh, Title: "Error rate above 5% on checkout-api",
		Source: "newrelic", ProjectID: 3, Project: "storefront", OpenedAt: at(2, 31),
		State: investigations.RunFailed, LatestRun: 2,
	}
}

func TestListAnswer(t *testing.T) {
	t.Run("page", func(t *testing.T) {
		e := newReadEnv(t, testScreen)
		e.reads.page = investigations.ListPage{
			Counts: investigations.Counts{All: 7, Open: 2, Failed: 1},
			Total:  7,
			Items: []investigations.Summary{
				testSummary(),
				{
					ID: 41, Severity: investigations.SeverityLow, Source: "azure",
					ProjectID: 4, Project: "billing", OpenedAt: at(1, 5),
				},
			},
		}
		wantJSON(t, e.get(listURL), `{
			"display_tz": "Asia/Ho_Chi_Minh",
			"counts": {"all": 7, "open": 2, "failed": 1},
			"total": 7,
			"investigations": [
				{"id": 42, "severity": "high", "title": "Error rate above 5% on checkout-api",
				 "source": "newrelic", "project_id": 3, "project": "storefront",
				 "opened_at": "2026-11-27T02:31:00Z", "state": "failed", "latest_run": 2},
				{"id": 41, "severity": "low", "title": "",
				 "source": "azure", "project_id": 4, "project": "billing",
				 "opened_at": "2026-11-27T01:05:00Z", "state": null, "latest_run": null}
			]
		}`)
	})
	t.Run("empty", func(t *testing.T) {
		e := newReadEnv(t, testScreen)
		wantJSON(t, e.get(listURL), `{
			"display_tz": "Asia/Ho_Chi_Minh",
			"counts": {"all": 0, "open": 0, "failed": 0},
			"total": 0,
			"investigations": []
		}`)
	})
	for _, tc := range []struct {
		query string
		want  investigations.ListQuery
	}{
		{"", investigations.ListQuery{Filter: investigations.FilterAll}},
		{"?filter=all&offset=0", investigations.ListQuery{Filter: investigations.FilterAll}},
		{"?filter=open&offset=100", investigations.ListQuery{Filter: investigations.FilterOpen, Offset: 100}},
		{"?filter=failed", investigations.ListQuery{Filter: investigations.FilterFailed}},
		{"?offset=9223372036854775807", investigations.ListQuery{Filter: investigations.FilterAll, Offset: 9223372036854775807}},
	} {
		t.Run("query "+tc.query, func(t *testing.T) {
			e := newReadEnv(t, testScreen)
			if rec := e.get(listURL + tc.query); rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			if e.reads.calls() != 1 || len(e.reads.lists) != 1 || e.reads.lists[0] != tc.want {
				t.Fatalf("List calls = %+v, want one with %+v", e.reads.lists, tc.want)
			}
		})
	}
}

func TestDetailAnswer(t *testing.T) {
	failed := investigations.RunSummary{
		Number: 2, Origin: investigations.OriginRerun, RequestedBy: "mia@example.org",
		State: investigations.RunFailed, EndReason: "budget_time",
		CreatedAt: at(2, 40), StartedAt: ptr(at(2, 41)), FinishedAt: ptr(at(2, 51)),
	}
	stopped := investigations.RunSummary{
		Number: 1, Origin: investigations.OriginAlert, State: investigations.RunStopped,
		StoppedBy: "lan@example.org", StopRequestedAt: ptr(at(2, 33)), CreatedAt: at(2, 31),
	}
	t.Run("full", func(t *testing.T) {
		// Run 2's report, resent by a member: sent by email to all but one
		// recipient, still retrying on Chat.
		screen := testScreen
		screen.Channels = []notify.ChannelTarget{
			{Channel: notify.Email, Target: "smtp.example.test:587 · ops@example.test"},
			{Channel: notify.Chat, Target: "space AAAA"},
		}
		e := newReadEnv(t, screen)
		e.reads.detail = investigations.Detail{
			Investigation: testSummary(), IncidentRef: "12345", LastEventAt: at(2, 40),
			AlertResolvedAt: ptr(at(3, 0)), MoreAlerts: 2,
			Runs: []investigations.RunSummary{failed, stopped}, RunsTotal: 2, ResendRun: 2,
			Run: &investigations.RunView{
				RunSummary: failed,
				Spend:      investigations.Spend{Tokens: 133412, Turns: 24, Running: 10 * time.Minute},
				Report: investigations.Report{
					Summary: "Partial finding.", Finding: "Errors began after a deploy; see doc 14.",
					Fix: "Roll back <b>now</b>.", FixKind: investigations.FixText,
				},
				StepsOmitted: 4,
				Steps: []investigations.StepView{{
					ID: 9031, Seq: 1, Tool: "newrelic_nrql", Source: "newrelic",
					Arguments: `{"query":"SELECT 1"}`, Outcome: "ok", Answer: "first part", AnswerMore: true,
					Duration: 1830 * time.Millisecond, CalledAt: at(2, 42),
				}, {
					ID: 9032, Seq: 2, Tool: "get_doc", Source: "docs",
					Arguments: `{"id":14}`, ArgumentsMore: true, Outcome: "error",
					Duration: 5 * time.Millisecond, CalledAt: at(2, 43),
				}},
				Delivery: investigations.DeliveryView{
					RequestedBy: "lan@example.org", RequestedAt: ptr(at(3, 10)),
					Sends: []investigations.SendView{{
						Channel: notify.Email, Recipients: []string{"mia@example.org", "gone@example.org"},
						Skipped: []notify.Skipped{{Email: "gone@example.org", Reason: notify.ReasonNotAllowed}},
						State:   notify.StateSent, Attempts: 1, UpdatedAt: at(3, 11),
					}, {
						Channel: notify.Chat, State: notify.StateRetrying, Attempts: 2, UpdatedAt: at(3, 12),
					}},
				},
			},
			Documents: []investigations.DocRef{
				{ID: 14, Name: "Payment gateway timeouts.md", Deleted: true},
				{ID: 9, Name: "Runbook.md"},
			},
		}
		wantJSON(t, e.get(detailURL), `{
			"display_tz": "Asia/Ho_Chi_Minh",
			"investigator": {"mode": "cli", "model": "claude-opus-5-5"},
			"budget": {"tokens": 200000, "turns": 30, "minutes": 10},
			"investigation": {
				"id": 42, "severity": "high", "title": "Error rate above 5% on checkout-api",
				"source": "newrelic", "project_id": 3, "project": "storefront",
				"opened_at": "2026-11-27T02:31:00Z", "state": "failed", "latest_run": 2,
				"incident_ref": "12345", "last_event_at": "2026-11-27T02:40:00Z",
				"alert_resolved_at": "2026-11-27T03:00:00Z", "more_alerts": 2
			},
			"runs": [
				{"number": 2, "origin": "rerun", "requested_by": "mia@example.org", "state": "failed",
				 "end_reason": "budget_time", "stopped_by": null, "stop_requested_at": null,
				 "created_at": "2026-11-27T02:40:00Z", "started_at": "2026-11-27T02:41:00Z",
				 "finished_at": "2026-11-27T02:51:00Z"},
				{"number": 1, "origin": "alert", "requested_by": null, "state": "stopped",
				 "end_reason": null, "stopped_by": "lan@example.org",
				 "stop_requested_at": "2026-11-27T02:33:00Z",
				 "created_at": "2026-11-27T02:31:00Z", "started_at": null, "finished_at": null}
			],
			"runs_total": 2,
			"resend_run": 2,
			"run": {
				"number": 2, "origin": "rerun", "requested_by": "mia@example.org", "state": "failed",
				"end_reason": "budget_time", "stopped_by": null, "stop_requested_at": null,
				"created_at": "2026-11-27T02:40:00Z", "started_at": "2026-11-27T02:41:00Z",
				"finished_at": "2026-11-27T02:51:00Z",
				"spend": {"tokens": 133412, "turns": 24, "running_ms": 600000},
				"report": {"summary": "Partial finding.", "finding": "Errors began after a deploy; see doc 14.",
				           "fix": "Roll back <b>now</b>.", "fix_kind": "text"},
				"steps_omitted": 4,
				"steps": [
					{"id": 9031, "seq": 1, "tool": "newrelic_nrql", "source": "newrelic",
					 "arguments": "{\"query\":\"SELECT 1\"}", "arguments_more": false,
					 "outcome": "ok", "answer": "first part", "answer_more": true,
					 "duration_ms": 1830, "called_at": "2026-11-27T02:42:00Z"},
					{"id": 9032, "seq": 2, "tool": "get_doc", "source": "docs",
					 "arguments": "{\"id\":14}", "arguments_more": true,
					 "outcome": "error", "answer": "", "answer_more": false,
					 "duration_ms": 5, "called_at": "2026-11-27T02:43:00Z"}
				],
				"delivery": {
					"requested_by": "lan@example.org", "requested_at": "2026-11-27T03:10:00Z",
					"channels": [
						{"channel": "email", "target": "smtp.example.test:587 · ops@example.test",
						 "recipients": ["mia@example.org", "gone@example.org"],
						 "skipped": [{"email": "gone@example.org", "reason": "not_allowed"}],
						 "state": "sent", "attempts": 1, "at": "2026-11-27T03:11:00Z"},
						{"channel": "chat", "target": "space AAAA", "recipients": [], "skipped": [],
						 "state": "retrying", "attempts": 2, "at": "2026-11-27T03:12:00Z"}
					]
				}
			},
			"documents": [
				{"id": 14, "name": "Payment gateway timeouts.md", "deleted": true},
				{"id": 9, "name": "Runbook.md", "deleted": false}
			]
		}`)
	})
	t.Run("run without a report", func(t *testing.T) {
		// Every nil slice answers [], and every unset text null. The server
		// has no channel and the run no delivery.
		e := newReadEnv(t, testScreen)
		inv := testSummary()
		inv.State, inv.LatestRun = investigations.RunQueued, 1
		queued := investigations.RunSummary{
			Number: 1, Origin: investigations.OriginAlert, State: investigations.RunQueued, CreatedAt: at(2, 31),
		}
		e.reads.detail = investigations.Detail{
			Investigation: inv, LastEventAt: at(2, 31), RunsTotal: 1,
			Run: &investigations.RunView{RunSummary: queued},
		}
		wantJSON(t, e.get(detailURL), `{
			"display_tz": "Asia/Ho_Chi_Minh",
			"investigator": {"mode": "cli", "model": "claude-opus-5-5"},
			"budget": {"tokens": 200000, "turns": 30, "minutes": 10},
			"investigation": {
				"id": 42, "severity": "high", "title": "Error rate above 5% on checkout-api",
				"source": "newrelic", "project_id": 3, "project": "storefront",
				"opened_at": "2026-11-27T02:31:00Z", "state": "queued", "latest_run": 1,
				"incident_ref": "", "last_event_at": "2026-11-27T02:31:00Z",
				"alert_resolved_at": null, "more_alerts": 0
			},
			"runs": [],
			"runs_total": 1,
			"resend_run": null,
			"run": {
				"number": 1, "origin": "alert", "requested_by": null, "state": "queued",
				"end_reason": null, "stopped_by": null, "stop_requested_at": null,
				"created_at": "2026-11-27T02:31:00Z", "started_at": null, "finished_at": null,
				"spend": {"tokens": 0, "turns": 0, "running_ms": 0},
				"report": {"summary": null, "finding": null, "fix": null, "fix_kind": null},
				"steps_omitted": 0,
				"steps": [],
				"delivery": {
					"requested_by": null, "requested_at": null,
					"channels": [
						{"channel": "email", "target": null, "recipients": [], "skipped": [],
						 "state": "not_configured", "attempts": 0, "at": null},
						{"channel": "chat", "target": null, "recipients": [], "skipped": [],
						 "state": "not_configured", "attempts": 0, "at": null}
					]
				}
			},
			"documents": []
		}`)
	})
	t.Run("no run, investigator off", func(t *testing.T) {
		screen := testScreen
		screen.Mode = ""
		e := newReadEnv(t, screen)
		inv := testSummary()
		inv.State, inv.LatestRun = "", 0
		e.reads.detail = investigations.Detail{Investigation: inv, LastEventAt: at(2, 31)}
		wantJSON(t, e.get(detailURL), `{
			"display_tz": "Asia/Ho_Chi_Minh",
			"investigator": {"mode": "off", "model": "claude-opus-5-5"},
			"budget": {"tokens": 200000, "turns": 30, "minutes": 10},
			"investigation": {
				"id": 42, "severity": "high", "title": "Error rate above 5% on checkout-api",
				"source": "newrelic", "project_id": 3, "project": "storefront",
				"opened_at": "2026-11-27T02:31:00Z", "state": null, "latest_run": null,
				"incident_ref": "", "last_event_at": "2026-11-27T02:31:00Z",
				"alert_resolved_at": null, "more_alerts": 0
			},
			"runs": [],
			"runs_total": 0,
			"resend_run": null,
			"run": null,
			"documents": []
		}`)
	})
	for query, want := range map[string]detailCall{
		"":       {id: 42, run: 0},
		"?run=2": {id: 42, run: 2},
	} {
		t.Run("query "+query, func(t *testing.T) {
			e := newReadEnv(t, testScreen)
			if rec := e.get(detailURL + query); rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			if e.reads.calls() != 1 || len(e.reads.details) != 1 || e.reads.details[0] != want {
				t.Fatalf("Detail calls = %+v, want one with %+v", e.reads.details, want)
			}
		})
	}
}

func TestStepAnswer(t *testing.T) {
	e := newReadEnv(t, testScreen)
	e.reads.step = investigations.StepView{
		ID: 9033, Seq: 3, Tool: "company_search", Source: "company",
		Arguments: `{"q":"timeouts"}`, Outcome: "ok", Answer: "the whole answer",
		Duration: 2 * time.Second, CalledAt: at(2, 44),
	}
	wantJSON(t, e.get(stepURL), `{
		"display_tz": "Asia/Ho_Chi_Minh",
		"step": {"id": 9033, "seq": 3, "tool": "company_search", "source": "company",
		         "arguments": "{\"q\":\"timeouts\"}", "outcome": "ok", "answer": "the whole answer",
		         "duration_ms": 2000, "called_at": "2026-11-27T02:44:00Z"}
	}`)
	if e.reads.calls() != 1 || len(e.reads.steps) != 1 || e.reads.steps[0] != (stepReadCall{id: 42, run: 2, seq: 3}) {
		t.Fatalf("Step calls = %+v, want one for step 3 of run 2 of investigation 42", e.reads.steps)
	}
}

func TestReadRefusals(t *testing.T) {
	for _, tc := range []struct {
		path string
		want string
	}{
		{listURL + "?filter=OPEN", wantBadListQuery},
		{listURL + "?filter=", wantBadListQuery},
		{listURL + "?filter=open&filter=all", wantBadListQuery},
		{listURL + "?offset=01", wantBadListQuery},
		{listURL + "?offset=-1", wantBadListQuery},
		{listURL + "?offset=9223372036854775808", wantBadListQuery},
		{listURL + "?offset=0&offset=0", wantBadListQuery},
		{listURL + "?page=1", wantBadListQuery},
		{listURL + "?filter=open;offset=1", wantBadListQuery},
		{detailURL + "?run=", wantBadDetailQuery},
		{detailURL + "?run=0", wantBadDetailQuery},
		{detailURL + "?run=01", wantBadDetailQuery},
		{detailURL + "?run=abc", wantBadDetailQuery},
		{detailURL + "?run=1&run=2", wantBadDetailQuery},
		{detailURL + "?run=9223372036854775808", wantBadDetailQuery},
		{detailURL + "?x=1", wantBadDetailQuery},
		{detailURL + "?run=1;x=1", wantBadDetailQuery},
		{stepURL + "?x=1", wantBadStepQuery},
		{stepURL + "?run=1", wantBadStepQuery},
		{stepURL + "?x=1;y=2", wantBadStepQuery},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e := newReadEnv(t, testScreen)
			body := wantError(t, e.get(tc.path), http.StatusBadRequest, "bad_request")
			if body.Error.Message != tc.want {
				t.Fatalf("message = %q, want %q", body.Error.Message, tc.want)
			}
			if n := e.reads.calls(); n != 0 {
				t.Fatalf("store calls = %d, want none", n)
			}
			wantNoLog(t, e.logs)
		})
	}
}

func TestReadNotFound(t *testing.T) {
	t.Run("detail", func(t *testing.T) {
		e := newReadEnv(t, testScreen)
		e.reads.missing = true
		unknown := e.get("/api/investigations/8")
		if got := wantError(t, unknown, http.StatusNotFound, "not_found").Error.Message; got != "investigation not found" {
			t.Fatalf("message = %q", got)
		}
		for _, id := range badIDs {
			// A bad id is not found whatever the query.
			for _, query := range []string{"", "?run=0", "?x=1"} {
				rec := e.get("/api/investigations/" + id + query)
				wantError(t, rec, http.StatusNotFound, "not_found")
				if rec.Body.String() != unknown.Body.String() {
					t.Fatalf("id %q%s: body %s, want the unknown id's %s", id, query, rec.Body.String(), unknown.Body.String())
				}
			}
		}
		if n := e.reads.calls(); n != 1 {
			t.Fatalf("store calls = %d, want only the unknown id's", n)
		}
		wantNoLog(t, e.logs)
	})
	t.Run("step", func(t *testing.T) {
		e := newReadEnv(t, testScreen)
		e.reads.missing = true
		unknown := e.get("/api/investigations/8/runs/4/steps/5")
		if got := wantError(t, unknown, http.StatusNotFound, "not_found").Error.Message; got != "step not found" {
			t.Fatalf("message = %q", got)
		}
		for _, id := range badIDs {
			for _, path := range []string{
				"/api/investigations/" + id + "/runs/4/steps/5",
				"/api/investigations/8/runs/" + id + "/steps/5",
				"/api/investigations/8/runs/4/steps/" + id,
				"/api/investigations/" + id + "/runs/4/steps/5?x=1",
			} {
				rec := e.get(path)
				wantError(t, rec, http.StatusNotFound, "not_found")
				if rec.Body.String() != unknown.Body.String() {
					t.Fatalf("path %q: body %s, want the unknown step's %s", path, rec.Body.String(), unknown.Body.String())
				}
			}
		}
		if n := e.reads.calls(); n != 1 {
			t.Fatalf("store calls = %d, want only the unknown step's", n)
		}
		wantNoLog(t, e.logs)
	})
}

func TestReadFault(t *testing.T) {
	const sentinel = "secret-sentinel doc 14 mia@example.org"
	for _, tc := range []struct {
		name  string
		path  string
		attrs map[string]any
	}{
		{"list", listURL + "?filter=failed&offset=77", map[string]any{"op": "list"}},
		{"detail", detailURL + "?run=77", map[string]any{"op": "detail", "investigation_id": float64(42)}},
		{"step", stepURL, map[string]any{
			"op": "step", "investigation_id": float64(42), "number": float64(2), "seq": float64(3)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newReadEnv(t, testScreen)
			e.reads.err = fmt.Errorf("investigations: read: %w", errors.New(sentinel))
			e.reads.missing = true // as the store answers with an error
			inv := testSummary()
			inv.Title = "title-sentinel"
			e.reads.page = investigations.ListPage{Items: []investigations.Summary{inv}}
			e.reads.detail = investigations.Detail{Investigation: inv}
			e.reads.step = investigations.StepView{Answer: "title-sentinel"}

			rec := e.get(tc.path)
			wantError(t, rec, http.StatusInternalServerError, "internal")
			raw := e.logs.String()
			for _, banned := range []string{"secret-sentinel", "doc 14", "mia@example.org", "title-sentinel"} {
				if strings.Contains(raw, banned) || strings.Contains(rec.Body.String(), banned) {
					t.Fatalf("log or answer holds %q: %s %s", banned, raw, rec.Body.String())
				}
			}
			for _, banned := range []string{"/api/", "investigations/42", "filter", "offset", "run="} {
				if strings.Contains(raw, banned) {
					t.Fatalf("log holds %q of the path or query: %s", banned, raw)
				}
			}
			lines := logLines(t, e.logs)
			if len(lines) != 1 {
				t.Fatalf("log lines = %d, want 1: %s", len(lines), raw)
			}
			want := map[string]any{
				"level": "ERROR", "msg": wantReadFault, "request_id": "req-test-1",
				"class": "other", "cause": "*errors.errorString",
			}
			for k, v := range tc.attrs {
				want[k] = v
			}
			delete(lines[0], "time")
			if !reflect.DeepEqual(lines[0], want) {
				t.Fatalf("log line = %v, want %v", lines[0], want)
			}
		})
	}
}

func TestReadsLogNothingOnSuccess(t *testing.T) {
	for _, path := range []string{listURL, detailURL, stepURL} {
		t.Run(path, func(t *testing.T) {
			e := newReadEnv(t, testScreen)
			if rec := e.get(path); rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			wantNoLog(t, e.logs)
		})
	}
}

func TestReadBodyIgnored(t *testing.T) {
	for _, path := range []string{listURL, detailURL, stepURL} {
		t.Run(path, func(t *testing.T) {
			e := newReadEnv(t, testScreen)
			body := &unreadBody{r: strings.NewReader(`{"filter": "open"} not json`)}
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Body = body
			req.ContentLength = 27
			if rec := e.serve(req, &apiMember); rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			if body.wasRead() {
				t.Fatal("the handler read the body")
			}
		})
	}
}

func TestReadWithoutPrincipal(t *testing.T) {
	for _, path := range []string{listURL, detailURL, stepURL} {
		t.Run(path, func(t *testing.T) {
			e := newReadEnv(t, testScreen)
			rec := e.serve(httptest.NewRequest(http.MethodGet, path, nil), nil)
			wantError(t, rec, http.StatusInternalServerError, "internal")
			wantNoStore(t, rec)
			if n := e.reads.calls(); n != 0 {
				t.Fatalf("store calls = %d, want none without a Principal", n)
			}
		})
	}
}

func TestRegisterScreenPanicsWithoutDeps(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reads  investigations.ScreenReader
		logger *slog.Logger
	}{
		{"reads", nil, slog.New(slog.DiscardHandler)},
		{"logger", &fakeReads{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("RegisterScreen did not panic")
				}
			}()
			httpapi.RegisterScreen(apiMux{mux: http.NewServeMux()}, tc.reads, testScreen, tc.logger)
		})
	}
}
