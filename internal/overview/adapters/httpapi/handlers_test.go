package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/overview"
	"github.com/daniel-vuky/ops-copilot/internal/overview/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

const (
	statusURL    = "/api/status"
	dashboardURL = "/api/dashboard"

	wantFault = "overview: request failed"
	// sentinel marks what must reach no answer and no log line.
	sentinel = "SENTINEL-7f3a"
)

var bothURLs = []string{statusURL, dashboardURL}

// The people of these tests. Only example domains appear here.
var (
	member = auth.Principal{Email: "mia@example.org", Name: "Mia Example", Role: auth.RoleMember}
	admin  = auth.Principal{Email: "ada@example.org", Name: "Ada Example", Role: auth.RoleAdmin}
)

type apiMux struct{ mux *http.ServeMux }

func (m apiMux) HandleAPI(pattern string, h http.Handler) { m.mux.Handle(pattern, h) }

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }

// fakes are the ports behind the service: they answer what they hold and
// count the reads. The part named fail fails with err.
type fakes struct {
	reads int
	fail  string
	err   error

	investigation investigations.Overview
	investigating int64
	investigator  investigations.InvestigatorState
	cve           cve.Overview
	urgent        int64
	documents     knowledge.Totals
	webhooks      []monitoring.SourceCalls
	channels      []notify.ChannelStatus
	scheduler     jobs.Status
	company       companymcp.State
}

func (f *fakes) read(part string) error {
	f.reads++
	if part == f.fail {
		return f.err
	}
	return nil
}

type fakeInvestigations struct{ *fakes }

func (f fakeInvestigations) Overview(context.Context, time.Time) (investigations.Overview, error) {
	return f.investigation, f.read("investigations")
}

func (f fakeInvestigations) InvestigatingCount(context.Context) (int64, error) {
	return f.investigating, f.read("investigations")
}

type fakeInvestigator struct{ *fakes }

func (f fakeInvestigator) InvestigatorState() investigations.InvestigatorState { return f.investigator }

type fakeCVE struct{ *fakes }

func (f fakeCVE) Overview(context.Context) (cve.Overview, error) { return f.cve, f.read("cve") }

func (f fakeCVE) NewUrgentCount(context.Context) (int64, error) { return f.urgent, f.read("cve") }

type fakeDocuments struct{ *fakes }

func (f fakeDocuments) Totals(context.Context) (knowledge.Totals, error) {
	return f.documents, f.read("documents")
}

type fakeWebhooks struct{ *fakes }

func (f fakeWebhooks) Calls(context.Context) ([]monitoring.SourceCalls, error) {
	return f.webhooks, f.read("webhooks")
}

type fakeChannels struct{ *fakes }

func (f fakeChannels) Channels(context.Context) ([]notify.ChannelStatus, error) {
	return f.channels, f.read("channels")
}

type fakeScheduler struct{ *fakes }

func (f fakeScheduler) Status() jobs.Status { return f.scheduler }

type fakeCompany struct{ *fakes }

func (f fakeCompany) Status() companymcp.Status { return companymcp.Status{State: f.company} }

// emptyFakes are the ports of a server with nothing configured or stored.
func emptyFakes() *fakes {
	return &fakes{investigator: investigations.InvestigatorOff, company: companymcp.StateOff}
}

// filledFakes answer every member of both answers. Their times are not in
// UTC, which the answers must be.
func filledFakes() *fakes {
	zone := time.FixedZone("UTC+7", 7*60*60)
	at := func(h, m int) *time.Time {
		t := time.Date(2026, 12, 25, h, m, 0, 0, zone)
		return &t
	}
	fixed := "7.9.2"
	return &fakes{
		investigation: investigations.Overview{
			NewRelic: 3, Azure: 1, Investigating: 1, Queued: 5,
			Current: []investigations.CurrentRun{
				{
					InvestigationID: 42, Title: "High error rate <b>", Source: "newrelic", Number: 1, StartedAt: at(9, 30),
					Spend: investigations.Spend{Tokens: 41200, Turns: 7, Running: 192 * time.Second},
				},
				{InvestigationID: 41, Source: "azure", Number: 2},
			},
			Alerts: []investigations.AlertItem{
				{
					EventID: 88, At: *at(9, 29), Severity: investigations.SeverityHigh, InvestigationID: 42,
					Title: "High error rate", Source: "newrelic", ProjectID: 3, Project: "storefront", First: true,
					State: investigations.RunInvestigating, Turns: 7,
				},
				{
					EventID: 87, At: *at(9, 0), Severity: investigations.SeverityLow, InvestigationID: 40,
					Title: "Disk full", Source: "azure", ProjectID: 3, Project: "storefront",
					State: investigations.RunFailed, EndReason: investigations.ReasonBudgetTurns, Turns: 30, HasFix: true,
				},
				{
					EventID: 86, At: *at(8, 0), Severity: investigations.SeverityMedium, InvestigationID: 39,
					Source: "azure", ProjectID: 4, Project: "warehouse", First: true,
				},
			},
		},
		investigating: 1,
		investigator:  investigations.InvestigatorReady,
		cve: cve.Overview{
			New:  cve.NewCounts{Critical: 4, High: 2, Medium: 1, Low: 6},
			Scan: cve.ScanInfo{LastAt: at(6, 0), FailedAt: at(7, 0), NextAt: *at(23, 0), Active: true},
			Findings: []cve.RecentFinding{
				{
					ID: 12, At: *at(6, 0), Severity: "high", AdvisoryID: "GHSA-aaaa-bbbb-cccc", Package: "guzzlehttp/guzzle",
					Installed: "7.4.0", Fixed: &fixed, Source: "composer.lock", ProjectID: 3, Project: "storefront",
					State: "open", New: true,
				},
				{
					ID: 11, At: *at(6, 0), Severity: "low", AdvisoryID: "GHSA-dddd-eeee-ffff", Package: "left-pad",
					Installed: "1.0.0", Source: "by_hand", ProjectID: 4, Project: "warehouse", State: "ignored",
				},
			},
		},
		urgent:    6,
		documents: knowledge.Totals{Count: 128, SizeBytes: 77594624, WithoutText: 3},
		webhooks: []monitoring.SourceCalls{
			{Source: monitoring.SourceNewRelic, Set: true, LastAcceptedAt: at(9, 29)},
			{Source: monitoring.SourceAzure},
		},
		channels: []notify.ChannelStatus{
			{
				Channel: notify.Email, Configured: true, Target: sentinel, State: notify.StatusRetrying,
				FailedAttempts: 2, LastAt: at(9, 31), Pending: true,
			},
			{Channel: notify.Chat, Configured: true, Target: sentinel, State: notify.StatusNone},
		},
		scheduler: jobs.Status{Running: true, LastRunAt: at(9, 38)},
		company:   companymcp.StateReachable,
	}
}

// env is the adapter mounted on a plain mux over a service on fakes.
type env struct {
	t     *testing.T
	fakes *fakes
	mux   *http.ServeMux
	logs  *bytes.Buffer
}

// newEnv mounts the adapter; mode is the investigator mode.
func newEnv(t *testing.T, f *fakes, mode string) *env {
	t.Helper()
	svc := overview.New(overview.Deps{
		Investigations: fakeInvestigations{f},
		Investigator:   fakeInvestigator{f},
		CVE:            fakeCVE{f},
		Documents:      fakeDocuments{f},
		Webhooks:       fakeWebhooks{f},
		Channels:       fakeChannels{f},
		Scheduler:      fakeScheduler{f},
		Company:        fakeCompany{f},
		Clock:          fixedClock{time.Date(2026, 12, 25, 2, 38, 0, 0, time.UTC)},
		Settings: overview.Settings{
			Mode:        mode,
			Budget:      investigations.Budget{Tokens: 200000, Turns: 30, Time: 10 * time.Minute},
			Concurrency: 2,
			DisplayTZ:   "Asia/Ho_Chi_Minh",
		},
	})
	logs := &bytes.Buffer{}
	mux := http.NewServeMux()
	httpapi.Register(apiMux{mux: mux}, svc, newLogger(logs))
	return &env{t: t, fakes: f, mux: mux, logs: logs}
}

func newLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// serve sends a request as p (no Principal when p is nil). The request
// logger writes to the same buffer, so a line written through it is seen
// too.
func (e *env) serve(ctx context.Context, method, target string, p *auth.Principal) *httptest.ResponseRecorder {
	e.t.Helper()
	ctx = logging.WithRequestID(ctx, "req-test-1")
	ctx = logging.WithLogger(ctx, newLogger(e.logs))
	if p != nil {
		ctx = auth.WithPrincipal(ctx, *p)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, method, target, nil))
	return rec
}

// get sends a GET and checks no-store, which every answer of the handlers
// carries.
func (e *env) get(target string, p *auth.Principal) *httptest.ResponseRecorder {
	e.t.Helper()
	rec := e.serve(e.t.Context(), http.MethodGet, target, p)
	wantNoStore(e.t, rec)
	return rec
}

func wantNoStore(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// wantAnswer checks the status, the content type and the exact body.
func wantAnswer(t *testing.T, rec *httptest.ResponseRecorder, status int, body string) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("status = %d, want %d", rec.Code, status)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.Body.String(); got != body {
		t.Errorf("body =\n%s\nwant\n%s", got, body)
	}
}

const internalBody = `{"error":{"code":"internal","message":"internal error"}}`

func TestAnswers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, url, mode string
		fakes           func() *fakes
		want            string
	}{
		{
			name: "status filled", url: statusURL, mode: "cli", fakes: filledFakes,
			want: `{"display_tz":"Asia/Ho_Chi_Minh",` +
				`"investigator":{"state":"ready","mode":"cli"},` +
				`"scheduler":{"state":"running","last_run_at":"2026-12-25T02:38:00Z"},` +
				`"company_mcp":{"state":"reachable"},` +
				`"secret_filter":{"state":"on"},` +
				`"badges":{"investigating":1,"new_urgent_findings":6}}`,
		},
		{
			name: "status empty", url: statusURL, mode: "", fakes: emptyFakes,
			want: `{"display_tz":"Asia/Ho_Chi_Minh",` +
				`"investigator":{"state":"off","mode":"off"},` +
				`"scheduler":{"state":"stalled","last_run_at":null},` +
				`"company_mcp":{"state":"off"},` +
				`"secret_filter":{"state":"on"},` +
				`"badges":{"investigating":0,"new_urgent_findings":0}}`,
		},
		{
			name: "dashboard filled", url: dashboardURL, mode: "cli", fakes: filledFakes,
			want: `{"display_tz":"Asia/Ho_Chi_Minh","now":"2026-12-25T02:38:00Z",` +
				`"alerts":{"newrelic":3,"azure":1},` +
				`"runs":{"investigating":1,"queued":5,"limit":2,"current":[` +
				`{"investigation_id":42,"title":"High error rate \u003cb\u003e","source":"newrelic","number":1,` +
				`"started_at":"2026-12-25T02:30:00Z","turns":7,"tokens":41200,"running_ms":192000},` +
				`{"investigation_id":41,"title":"","source":"azure","number":2,` +
				`"started_at":null,"turns":0,"tokens":0,"running_ms":0}]},` +
				`"budget":{"tokens":200000,"turns":30,"minutes":10},` +
				`"cves":{"new":{"critical":4,"high":2,"medium":1,"low":6},` +
				`"scan":{"last_at":"2026-12-24T23:00:00Z","failed_at":"2026-12-25T00:00:00Z","active":true}},` +
				`"documents":{"count":128,"size_bytes":77594624,"without_text":3},` +
				`"activity":{"alerts":[` +
				`{"event_id":88,"at":"2026-12-25T02:29:00Z","severity":"high","investigation_id":42,` +
				`"title":"High error rate","source":"newrelic","project_id":3,"project":"storefront","first":true,` +
				`"state":"investigating","end_reason":null,"turns":7,"has_fix":false},` +
				`{"event_id":87,"at":"2026-12-25T02:00:00Z","severity":"low","investigation_id":40,` +
				`"title":"Disk full","source":"azure","project_id":3,"project":"storefront","first":false,` +
				`"state":"failed","end_reason":"budget_turns","turns":30,"has_fix":true},` +
				`{"event_id":86,"at":"2026-12-25T01:00:00Z","severity":"medium","investigation_id":39,` +
				`"title":"","source":"azure","project_id":4,"project":"warehouse","first":true,` +
				`"state":null,"end_reason":null,"turns":0,"has_fix":false}],` +
				`"findings":[` +
				`{"finding_id":12,"at":"2026-12-24T23:00:00Z","severity":"high","advisory_id":"GHSA-aaaa-bbbb-cccc",` +
				`"package":"guzzlehttp/guzzle","installed":"7.4.0","fixed":"7.9.2","source":"composer.lock",` +
				`"project_id":3,"project":"storefront","state":"open","new":true},` +
				`{"finding_id":11,"at":"2026-12-24T23:00:00Z","severity":"low","advisory_id":"GHSA-dddd-eeee-ffff",` +
				`"package":"left-pad","installed":"1.0.0","fixed":null,"source":"by_hand",` +
				`"project_id":4,"project":"warehouse","state":"ignored","new":false}]},` +
				`"webhooks":[{"source":"newrelic","state":"set","last_accepted_at":"2026-12-25T02:29:00Z"},` +
				`{"source":"azure","state":"not_set","last_accepted_at":null}],` +
				`"channels":[{"channel":"email","state":"retrying","failed_attempts":2,"last_at":"2026-12-25T02:31:00Z"},` +
				`{"channel":"chat","state":"none","failed_attempts":0,"last_at":null}]}`,
		},
		{
			name: "dashboard empty", url: dashboardURL, mode: "", fakes: emptyFakes,
			want: `{"display_tz":"Asia/Ho_Chi_Minh","now":"2026-12-25T02:38:00Z",` +
				`"alerts":{"newrelic":0,"azure":0},` +
				`"runs":{"investigating":0,"queued":0,"limit":2,"current":[]},` +
				`"budget":{"tokens":200000,"turns":30,"minutes":10},` +
				`"cves":{"new":{"critical":0,"high":0,"medium":0,"low":0},` +
				`"scan":{"last_at":null,"failed_at":null,"active":false}},` +
				`"documents":{"count":0,"size_bytes":0,"without_text":0},` +
				`"activity":{"alerts":[],"findings":[]},` +
				`"webhooks":[],"channels":[]}`,
		},
	}
	for _, tt := range tests {
		for _, who := range []auth.Principal{member, admin} {
			t.Run(tt.name+"/"+who.Name, func(t *testing.T) {
				t.Parallel()

				e := newEnv(t, tt.fakes(), tt.mode)
				wantAnswer(t, e.get(tt.url, &who), http.StatusOK, tt.want)
				if e.logs.Len() != 0 {
					t.Errorf("logged %s, want nothing", e.logs)
				}
			})
		}
	}
}

func TestQueryIsRefused(t *testing.T) {
	t.Parallel()

	for _, url := range bothURLs {
		for _, query := range []string{"?x=1", "?x", "?display_tz=UTC", "?%zz"} {
			t.Run(url+query, func(t *testing.T) {
				t.Parallel()

				e := newEnv(t, filledFakes(), "cli")
				wantAnswer(t, e.get(url+query, &member), http.StatusBadRequest,
					`{"error":{"code":"bad_request","message":"this route takes no query parameter"}}`)
				if e.fakes.reads != 0 {
					t.Errorf("%d reads, want none", e.fakes.reads)
				}
			})
		}
	}
}

func TestOnlyGet(t *testing.T) {
	t.Parallel()

	for _, url := range bothURLs {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			t.Run(method+" "+url, func(t *testing.T) {
				t.Parallel()

				e := newEnv(t, filledFakes(), "cli")
				rec := e.serve(t.Context(), method, url, &member)
				if rec.Code != http.StatusMethodNotAllowed {
					t.Errorf("status = %d, want 405", rec.Code)
				}
				if e.fakes.reads != 0 {
					t.Errorf("%d reads, want none", e.fakes.reads)
				}
			})
		}
	}
}

func TestNoPrincipal(t *testing.T) {
	t.Parallel()

	for _, url := range bothURLs {
		t.Run(url, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, filledFakes(), "cli")
			wantAnswer(t, e.get(url, nil), http.StatusInternalServerError, internalBody)
			if e.fakes.reads != 0 {
				t.Errorf("%d reads, want none", e.fakes.reads)
			}
		})
	}
}

// storeError is a root cause whose text must not be logged.
type storeError struct{ text string }

func (e *storeError) Error() string { return e.text }

// faultLine is a fault line, every member it may have.
type faultLine struct {
	Time      time.Time `json:"time"`
	Level     string    `json:"level"`
	Msg       string    `json:"msg"`
	Part      string    `json:"part"`
	Class     string    `json:"class"`
	Cause     string    `json:"cause"`
	RequestID string    `json:"request_id"`
}

// wantFaultLine checks that the one line logged is want, with no other
// member, and holds no sentinel.
func wantFaultLine(t *testing.T, logs *bytes.Buffer, want faultLine) {
	t.Helper()
	raw := logs.String()
	if strings.Contains(raw, sentinel) {
		t.Errorf("the log holds the error's text: %s", raw)
	}
	if n := strings.Count(raw, "\n"); n != 1 {
		t.Fatalf("%d log lines, want 1: %s", n, raw)
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var got faultLine
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("fault line %s: %v", raw, err)
	}
	got.Time = time.Time{}
	want.Msg, want.RequestID = wantFault, "req-test-1"
	if got != want {
		t.Errorf("fault line = %+v, want %+v", got, want)
	}
}

func TestFailingPart(t *testing.T) {
	t.Parallel()

	parts := map[string][]string{
		statusURL:    {"investigations", "cve"},
		dashboardURL: {"investigations", "cve", "documents", "webhooks", "channels"},
	}
	for url, names := range parts {
		for _, part := range names {
			t.Run(url+"/"+part, func(t *testing.T) {
				t.Parallel()

				f := filledFakes()
				f.fail, f.err = part, fmt.Errorf("read: %w", &storeError{text: sentinel})
				e := newEnv(t, f, "cli")
				wantAnswer(t, e.get(url, &member), http.StatusInternalServerError, internalBody)
				wantFaultLine(t, e.logs, faultLine{
					Level: "ERROR", Part: part, Class: "other", Cause: "*httpapi_test.storeError",
				})
			})
		}
	}
}

func TestFaultClasses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, class string
		err         error
	}{
		{"writer busy", "writer_busy", store.ErrWriterBusy},
		{"deadline", "deadline", context.DeadlineExceeded},
		{"canceled", "canceled", context.Canceled},
		{"other", "other", errors.New(sentinel)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := filledFakes()
			f.fail, f.err = "cve", fmt.Errorf("%s: %w", sentinel, tt.err)
			e := newEnv(t, f, "cli")
			wantAnswer(t, e.get(statusURL, &member), http.StatusInternalServerError, internalBody)
			wantFaultLine(t, e.logs, faultLine{
				Level: "ERROR", Part: "cve", Class: tt.class, Cause: fmt.Sprintf("%T", tt.err),
			})
		})
	}
}

// TestCancelledRequestLogsAtDebug checks that a client that went away is
// not logged as a fault of the server.
func TestCancelledRequestLogsAtDebug(t *testing.T) {
	t.Parallel()

	for _, url := range bothURLs {
		t.Run(url, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			f := filledFakes()
			f.fail, f.err = "investigations", fmt.Errorf("read: %w", ctx.Err())
			e := newEnv(t, f, "cli")
			rec := e.serve(ctx, http.MethodGet, url, &member)
			wantNoStore(t, rec)
			wantAnswer(t, rec, http.StatusInternalServerError, internalBody)
			wantFaultLine(t, e.logs, faultLine{
				Level: "DEBUG", Part: "investigations", Class: "canceled", Cause: fmt.Sprintf("%T", context.Canceled),
			})
		})
	}
}

// TestAnswersHoldNoSecret checks that a channel's target reaches no answer
// (ADR 0031 decisions 2 and 11).
func TestAnswersHoldNoSecret(t *testing.T) {
	t.Parallel()

	f := filledFakes()
	for _, c := range f.channels {
		if c.Target != sentinel {
			t.Fatalf("the target of %s is not the sentinel", c.Channel)
		}
	}
	e := newEnv(t, f, "cli")
	for _, url := range bothURLs {
		rec := e.get(url, &admin)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", url, rec.Code)
		}
		if strings.Contains(rec.Body.String(), sentinel) {
			t.Errorf("%s holds a channel's target: %s", url, rec.Body)
		}
	}
}
