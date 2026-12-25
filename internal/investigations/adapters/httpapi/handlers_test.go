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
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// apiMember is the member of these tests. Only example domains appear here.
var apiMember = auth.Principal{Email: "mia@example.org", Name: "Mia Example", Role: auth.RoleMember}

// faultMarker is in the text of every fault the fake returns, so a test
// can tell that the error text never reaches a log line.
const faultMarker = "row-text-that-must-not-be-logged"

// rerunCall, stopCall and resendCall record one call to the fake Runs.
type rerunCall struct {
	investigationID int64
	email           string
}

type stopCall struct {
	investigationID int64
	number          int
	email           string
}

type resendCall struct {
	investigationID int64
	number          int
	email           string
}

// fakeRuns is the Runs of these tests: it records each call and answers
// run and err. Like the real RunService, it refuses an empty email with a
// fixed error that is none of its sentinels.
type fakeRuns struct {
	mu      sync.Mutex
	run     investigations.Run
	err     error
	reruns  []rerunCall
	stops   []stopCall
	resends []resendCall
}

func (f *fakeRuns) Rerun(_ context.Context, investigationID int64, email string) (investigations.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reruns = append(f.reruns, rerunCall{investigationID: investigationID, email: email})
	if email == "" {
		return investigations.Run{}, errors.New("investigations: run again: no member email")
	}
	if f.err != nil {
		return investigations.Run{}, f.err
	}
	return f.run, nil
}

func (f *fakeRuns) Stop(_ context.Context, investigationID int64, number int, email string) (investigations.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, stopCall{investigationID: investigationID, number: number, email: email})
	if email == "" {
		return investigations.Run{}, errors.New("investigations: stop run: no member email")
	}
	if f.err != nil {
		return investigations.Run{}, f.err
	}
	return f.run, nil
}

func (f *fakeRuns) Resend(_ context.Context, investigationID int64, number int, email string) (investigations.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resends = append(f.resends, resendCall{investigationID: investigationID, number: number, email: email})
	if email == "" {
		return investigations.Run{}, errors.New("investigations: resend report: no member email")
	}
	if f.err != nil {
		return investigations.Run{}, f.err
	}
	return f.run, nil
}

func (f *fakeRuns) resendCalls() []resendCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]resendCall(nil), f.resends...)
}

func (f *fakeRuns) calls() ([]rerunCall, []stopCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]rerunCall(nil), f.reruns...), append([]stopCall(nil), f.stops...)
}

// apiMux is the APIMux of these tests: a plain mux, with the Principal put
// in the context by env.serve as the /api guard would.
type apiMux struct{ mux *http.ServeMux }

func (m apiMux) HandleAPI(pattern string, h http.Handler) { m.mux.Handle(pattern, h) }

// apiLogs is a bytes.Buffer safe for concurrent writes.
type apiLogs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *apiLogs) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *apiLogs) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// env is the adapter mounted on a plain mux over a fakeRuns.
type env struct {
	t    *testing.T
	runs *fakeRuns
	mux  *http.ServeMux
	logs *apiLogs
}

func newEnv(t *testing.T) *env {
	t.Helper()
	logs := &apiLogs{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	runs := &fakeRuns{}
	mux := http.NewServeMux()
	httpapi.Register(apiMux{mux: mux}, runs, logger)
	return &env{t: t, runs: runs, mux: mux, logs: logs}
}

// serve sends req as p (no Principal when p is nil), with a request id and
// a discarding request logger in the context, as the platform middleware
// would.
func (e *env) serve(req *http.Request, p *auth.Principal) *httptest.ResponseRecorder {
	e.t.Helper()
	ctx := logging.WithRequestID(req.Context(), "req-test-1")
	ctx = logging.WithLogger(ctx, slog.New(slog.DiscardHandler))
	if p != nil {
		ctx = auth.WithPrincipal(ctx, *p)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

func (e *env) post(path string, p *auth.Principal) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.serve(httptest.NewRequest(http.MethodPost, path, nil), p)
}

// errorBody is the envelope of ADR 0007 §6.
type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// wantError checks that rec is an envelope error with status and code.
func wantError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) errorBody {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, status, rec.Body.String())
	}
	var body errorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q is not the error envelope: %v", rec.Body.String(), err)
	}
	if body.Error.Code != code {
		t.Fatalf("code = %q, want %q", body.Error.Code, code)
	}
	if body.Error.Message == "" {
		t.Fatal("error message is empty")
	}
	return body
}

// wantNoLog checks that nothing was logged: only a fault writes a line.
func wantNoLog(t *testing.T, logs *apiLogs) {
	t.Helper()
	if got := logs.String(); got != "" {
		t.Fatalf("log = %s, want no line", got)
	}
}

// wantRun checks a 202 answer holding exactly {"run": {"id", "number",
// "state"}} with Cache-Control: no-store.
func wantRun(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("Content-Type = %q, want JSON", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestRerunAccepted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state investigations.RunState
		want  string
	}{
		{"queued", investigations.RunQueued, `{"run":{"id":41,"number":2,"state":"queued"}}`},
		// A full queue leaves the run skipped; the member sees it in the answer
		// (ADR 0024 §9).
		{"skipped", investigations.RunSkipped, `{"run":{"id":41,"number":2,"state":"skipped"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.runs.run = investigations.Run{
				ID: 41, InvestigationID: 7, Number: 2, State: tc.state,
				Origin: investigations.OriginRerun, RequestedBy: apiMember.Email, JobID: 99,
			}
			rec := e.post("/api/investigations/7/runs", &apiMember)
			wantRun(t, rec, tc.want)
			reruns, stops := e.runs.calls()
			if len(reruns) != 1 || reruns[0] != (rerunCall{investigationID: 7, email: apiMember.Email}) {
				t.Fatalf("Rerun calls = %+v, want one for investigation 7 by the member", reruns)
			}
			if len(stops) != 0 {
				t.Fatalf("Stop calls = %+v, want none", stops)
			}
			wantNoLog(t, e.logs)
		})
	}
}

func TestStopAccepted(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state investigations.RunState
		want  string
	}{
		{"stopped", investigations.RunStopped, `{"run":{"id":52,"number":3,"state":"stopped"}}`},
		// A running job is stopped after the Write commits, so the answer shows
		// the run as the Write left it (ADR 0024 §10).
		{"investigating", investigations.RunInvestigating, `{"run":{"id":52,"number":3,"state":"investigating"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.runs.run = investigations.Run{
				ID: 52, InvestigationID: 7, Number: 3, State: tc.state, StoppedBy: apiMember.Email,
			}
			rec := e.post("/api/investigations/7/runs/3/stop", &apiMember)
			wantRun(t, rec, tc.want)
			reruns, stops := e.runs.calls()
			if len(stops) != 1 || stops[0] != (stopCall{investigationID: 7, number: 3, email: apiMember.Email}) {
				t.Fatalf("Stop calls = %+v, want one for run 3 of investigation 7 by the member", stops)
			}
			if len(reruns) != 0 {
				t.Fatalf("Rerun calls = %+v, want none", reruns)
			}
			wantNoLog(t, e.logs)
		})
	}
}

// badIDs are path segments that are not a positive decimal number written
// without sign or leading zero, or do not fit.
var badIDs = []string{"0", "-1", "01", "+1", "1.0", "x", "12345678901234567890"}

func TestNotFound(t *testing.T) {
	t.Run("rerun", func(t *testing.T) {
		e := newEnv(t)
		e.runs.err = fmt.Errorf("investigations: run investigation 8 again: %w", investigations.ErrNotFound)
		unknown := e.post("/api/investigations/8/runs", &apiMember)
		wantError(t, unknown, http.StatusNotFound, "not_found")
		want := unknown.Body.String()
		for _, id := range badIDs {
			rec := e.post("/api/investigations/"+id+"/runs", &apiMember)
			wantError(t, rec, http.StatusNotFound, "not_found")
			if rec.Body.String() != want {
				t.Fatalf("id %q: body %s, want the unknown id's %s", id, rec.Body.String(), want)
			}
		}
		if reruns, _ := e.runs.calls(); len(reruns) != 1 {
			t.Fatalf("Rerun calls = %+v, want only the unknown id's", reruns)
		}
		wantNoLog(t, e.logs)
	})
	t.Run("stop", func(t *testing.T) {
		e := newEnv(t)
		e.runs.err = fmt.Errorf("investigations: stop run 4 of investigation 8: %w", investigations.ErrNotFound)
		unknown := e.post("/api/investigations/8/runs/4/stop", &apiMember)
		wantError(t, unknown, http.StatusNotFound, "not_found")
		want := unknown.Body.String()
		for _, id := range badIDs {
			for _, path := range []string{
				"/api/investigations/" + id + "/runs/4/stop",
				"/api/investigations/8/runs/" + id + "/stop",
			} {
				rec := e.post(path, &apiMember)
				wantError(t, rec, http.StatusNotFound, "not_found")
				if rec.Body.String() != want {
					t.Fatalf("path %q: body %s, want the unknown run's %s", path, rec.Body.String(), want)
				}
			}
		}
		if _, stops := e.runs.calls(); len(stops) != 1 {
			t.Fatalf("Stop calls = %+v, want only the unknown run's", stops)
		}
		wantNoLog(t, e.logs)
	})
}

func TestConflict(t *testing.T) {
	t.Run("rerun", func(t *testing.T) {
		e := newEnv(t)
		e.runs.err = fmt.Errorf("investigations: run investigation 7 again: %w", investigations.ErrConflict)
		wantError(t, e.post("/api/investigations/7/runs", &apiMember), http.StatusConflict, "duplicate")
		wantNoLog(t, e.logs)
	})
	t.Run("stop", func(t *testing.T) {
		e := newEnv(t)
		e.runs.err = fmt.Errorf("investigations: stop run 3 of investigation 7: %w", investigations.ErrConflict)
		wantError(t, e.post("/api/investigations/7/runs/3/stop", &apiMember), http.StatusConflict, "duplicate")
		wantNoLog(t, e.logs)
	})
}

// logLines returns the JSON log lines written so far.
func logLines(t *testing.T, logs *apiLogs) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if raw == "" {
			continue
		}
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line %q is not JSON: %v", raw, err)
		}
		lines = append(lines, line)
	}
	return lines
}

func TestInternal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		path  string
		attrs map[string]any
	}{
		{"rerun", "/api/investigations/7/runs?note=private-query",
			map[string]any{"op": "rerun", "investigation_id": float64(7),
				"class": "other", "cause": "*errors.errorString"}},
		{"stop", "/api/investigations/7/runs/3/stop?note=private-query",
			map[string]any{"op": "stop", "investigation_id": float64(7), "number": float64(3),
				"class": "other", "cause": "*errors.errorString"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.runs.err = fmt.Errorf("investigations: wrapped: %w",
				errors.New("store failed: "+faultMarker+" "+apiMember.Email))
			body := wantError(t, e.post(tc.path, &apiMember), http.StatusInternalServerError, "internal")
			if strings.Contains(body.Error.Message, faultMarker) || strings.Contains(body.Error.Message, apiMember.Email) {
				t.Fatalf("message %q quotes the error", body.Error.Message)
			}
			raw := e.logs.String()
			for _, banned := range []string{"/api/", "investigations/7", "private-query", "note=", apiMember.Email, faultMarker} {
				if strings.Contains(raw, banned) {
					t.Fatalf("log holds %q: %s", banned, raw)
				}
			}
			lines := logLines(t, e.logs)
			if len(lines) != 1 {
				t.Fatalf("log lines = %d, want 1: %s", len(lines), raw)
			}
			line := lines[0]
			if line["level"] != "ERROR" {
				t.Fatalf("level = %v, want ERROR", line["level"])
			}
			for k, v := range tc.attrs {
				if line[k] != v {
					t.Fatalf("log %s = %v, want %v: %s", k, line[k], v, raw)
				}
			}
			if line["request_id"] != "req-test-1" {
				t.Fatalf("log request_id = %v, want the request's id", line["request_id"])
			}
			allowed := map[string]bool{"time": true, "level": true, "msg": true, "request_id": true}
			for k := range tc.attrs {
				allowed[k] = true
			}
			for k := range line {
				if !allowed[k] {
					t.Fatalf("log has attribute %q beyond the ids: %s", k, raw)
				}
			}
		})
	}
}

func TestInternalAfterClientLeft(t *testing.T) {
	e := newEnv(t)
	e.runs.err = context.Canceled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/investigations/7/runs", nil)
	wantError(t, e.serve(req, &apiMember), http.StatusInternalServerError, "internal")
	lines := logLines(t, e.logs)
	if len(lines) != 1 || lines[0]["level"] != "DEBUG" || lines[0]["class"] != "canceled" {
		t.Fatalf("log = %s, want one DEBUG line of class canceled once the client left", e.logs.String())
	}
}

func TestFaultClass(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		class string
		cause string
	}{
		{"writer busy", fmt.Errorf("investigations: run investigation 7 again: %w", store.ErrWriterBusy),
			"writer_busy", "*errors.errorString"},
		{"deadline", fmt.Errorf("investigations: run investigation 7 again: %w", context.DeadlineExceeded),
			"deadline", "context.deadlineExceededError"},
		{"canceled", fmt.Errorf("investigations: run investigation 7 again: %w", context.Canceled),
			"canceled", "*errors.errorString"},
		{"other", fmt.Errorf("investigations: run investigation 7 again: %w", &faultError{}),
			"other", "*httpapi_test.faultError"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.runs.err = tc.err
			wantError(t, e.post("/api/investigations/7/runs", &apiMember), http.StatusInternalServerError, "internal")
			lines := logLines(t, e.logs)
			if len(lines) != 1 {
				t.Fatalf("log = %s, want one line", e.logs.String())
			}
			if lines[0]["class"] != tc.class || lines[0]["cause"] != tc.cause {
				t.Fatalf("class, cause = %v, %v; want %s, %s", lines[0]["class"], lines[0]["cause"], tc.class, tc.cause)
			}
			if strings.Contains(e.logs.String(), faultMarker) {
				t.Fatalf("log holds the error text: %s", e.logs.String())
			}
		})
	}
}

// faultError is an error type of its own whose text must never be logged.
type faultError struct{}

func (*faultError) Error() string { return "constraint failed: " + faultMarker }

// unreadBody is a request body that records whether it was read or closed.
type unreadBody struct {
	mu   sync.Mutex
	read bool
	r    io.Reader
}

func (b *unreadBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	b.read = true
	b.mu.Unlock()
	return b.r.Read(p)
}

func (b *unreadBody) Close() error { return nil }

func (b *unreadBody) wasRead() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.read
}

func TestBodyIgnored(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		want string
	}{
		{"rerun", "/api/investigations/7/runs", `{"run":{"id":41,"number":2,"state":"queued"}}`},
		{"stop", "/api/investigations/7/runs/2/stop", `{"run":{"id":41,"number":2,"state":"queued"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.runs.run = investigations.Run{ID: 41, InvestigationID: 7, Number: 2, State: investigations.RunQueued}
			body := &unreadBody{r: strings.NewReader(`{"number": 9, "investigation_id": 1} not json`)}
			req := httptest.NewRequest(http.MethodPost, tc.path, nil)
			req.Body = body
			req.ContentLength = 40
			req.Header.Set("Content-Type", "application/json")
			wantRun(t, e.serve(req, &apiMember), tc.want)
			if body.wasRead() {
				t.Fatal("the handler read the body")
			}
			wantNoLog(t, e.logs)
		})
	}
}

func TestOnlyPost(t *testing.T) {
	e := newEnv(t)
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		for _, path := range []string{"/api/investigations/7/runs", "/api/investigations/7/runs/3/stop"} {
			rec := e.serve(httptest.NewRequest(method, path, nil), &apiMember)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s: status %d, want 405", method, path, rec.Code)
			}
		}
	}
	if reruns, stops := e.runs.calls(); len(reruns)+len(stops) != 0 {
		t.Fatalf("calls = %+v %+v, want none", reruns, stops)
	}
}

func TestNoPrincipal(t *testing.T) {
	paths := []string{"/api/investigations/7/runs", "/api/investigations/7/runs/3/stop"}
	t.Run("missing", func(t *testing.T) {
		e := newEnv(t)
		for _, path := range paths {
			wantError(t, e.post(path, nil), http.StatusInternalServerError, "internal")
		}
		if reruns, stops := e.runs.calls(); len(reruns)+len(stops) != 0 {
			t.Fatalf("calls = %+v %+v, want none without a Principal", reruns, stops)
		}
	})
	t.Run("empty email", func(t *testing.T) {
		// The service refuses an empty email with a fixed error that is not a
		// sentinel; the adapter answers it 500 internal.
		e := newEnv(t)
		noEmail := auth.Principal{Name: "No Email", Role: auth.RoleMember}
		for _, path := range paths {
			wantError(t, e.post(path, &noEmail), http.StatusInternalServerError, "internal")
		}
	})
}

// TestResendRoute: POST .../runs/{number}/resend answers as ADR 0030 §6
// sets out.
func TestResendRoute(t *testing.T) {
	const path = "/api/investigations/7/runs/2/resend"

	t.Run("accepted, body unread", func(t *testing.T) {
		e := newEnv(t)
		e.runs.run = investigations.Run{
			ID: 41, InvestigationID: 7, Number: 2, State: investigations.RunReported,
		}
		body := &unreadBody{r: strings.NewReader(`{"number": 9, "email": "other@example.org"} not json`)}
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Body = body
		req.ContentLength = 40
		req.Header.Set("Content-Type", "application/json")
		wantRun(t, e.serve(req, &apiMember), `{"run":{"id":41,"number":2,"state":"reported"}}`)
		if body.wasRead() {
			t.Fatal("the handler read the body")
		}
		want := resendCall{investigationID: 7, number: 2, email: apiMember.Email}
		if got := e.runs.resendCalls(); len(got) != 1 || got[0] != want {
			t.Fatalf("Resend calls = %+v, want one with %+v", got, want)
		}
		if reruns, stops := e.runs.calls(); len(reruns)+len(stops) != 0 {
			t.Fatalf("other calls = %+v %+v, want none", reruns, stops)
		}
		// The service writes the info line, not the route.
		wantNoLog(t, e.logs)
	})

	for _, tc := range []struct {
		name    string
		err     error
		message string
	}{
		{"not the latest finished run", investigations.ErrNotResendable,
			"only the latest finished run with a report can be resent"},
		{"a send pending", investigations.ErrSendPending,
			"this report is still being sent; resend it once the current sends have ended"},
		{"no channel", investigations.ErrNoChannel,
			"nobody would get this report: no channel is configured, or the project has no recipients"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.runs.err = fmt.Errorf("investigations: resend the report of run 2 of investigation 7: %w", tc.err)
			body := wantError(t, e.post(path, &apiMember), http.StatusConflict, "duplicate")
			if body.Error.Message != tc.message {
				t.Fatalf("message = %q, want %q", body.Error.Message, tc.message)
			}
			wantNoLog(t, e.logs)
		})
	}

	t.Run("not found", func(t *testing.T) {
		e := newEnv(t)
		e.runs.err = fmt.Errorf("investigations: resend the report of run 4 of investigation 8: %w", investigations.ErrNotFound)
		unknown := e.post("/api/investigations/8/runs/4/resend", &apiMember)
		wantError(t, unknown, http.StatusNotFound, "not_found")
		want := unknown.Body.String()
		for _, id := range badIDs {
			for _, bad := range []string{
				"/api/investigations/" + id + "/runs/4/resend",
				"/api/investigations/8/runs/" + id + "/resend",
			} {
				rec := e.post(bad, &apiMember)
				wantError(t, rec, http.StatusNotFound, "not_found")
				if rec.Body.String() != want {
					t.Fatalf("path %q: body %s, want the unknown run's %s", bad, rec.Body.String(), want)
				}
			}
		}
		if got := e.runs.resendCalls(); len(got) != 1 {
			t.Fatalf("Resend calls = %+v, want only the unknown run's", got)
		}
		wantNoLog(t, e.logs)
	})

	t.Run("only POST", func(t *testing.T) {
		e := newEnv(t)
		rec := e.serve(httptest.NewRequest(http.MethodGet, path, nil), &apiMember)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
		if got := e.runs.resendCalls(); len(got) != 0 {
			t.Fatalf("Resend calls = %+v, want none", got)
		}
	})

	t.Run("fault", func(t *testing.T) {
		e := newEnv(t)
		e.runs.err = fmt.Errorf("investigations: wrapped: %w",
			errors.New("store failed: "+faultMarker+" "+apiMember.Email))
		body := wantError(t, e.post(path+"?note=private-query", &apiMember), http.StatusInternalServerError, "internal")
		if body.Error.Message != "internal error" {
			t.Fatalf("message = %q, want the fixed one", body.Error.Message)
		}
		lines := logLines(t, e.logs)
		if len(lines) != 1 {
			t.Fatalf("log = %s, want one line", e.logs.String())
		}
		delete(lines[0], "time")
		want := map[string]any{
			"level": "ERROR", "msg": "investigations: run request failed", "op": "resend",
			"investigation_id": float64(7), "number": float64(2),
			"class": "other", "cause": "*errors.errorString", "request_id": "req-test-1",
		}
		// The whole line: no error text, email, path or query in it.
		if !reflect.DeepEqual(lines[0], want) {
			t.Fatalf("log line = %v, want %v", lines[0], want)
		}
	})

	t.Run("no Principal", func(t *testing.T) {
		e := newEnv(t)
		wantError(t, e.post(path, nil), http.StatusInternalServerError, "internal")
		if got := e.runs.resendCalls(); len(got) != 0 {
			t.Fatalf("Resend calls = %+v, want none without a Principal", got)
		}
	})
}

func TestRegisterPanicsWithoutDeps(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	for _, tc := range []struct {
		name   string
		runs   httpapi.Runs
		logger *slog.Logger
	}{
		{"runs", nil, logger},
		{"logger", &fakeRuns{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("Register did not panic")
				}
			}()
			httpapi.Register(apiMux{mux: http.NewServeMux()}, tc.runs, tc.logger)
		})
	}
}
