package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/azure"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/newrelic"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

const (
	testPublicURL = "https://ops.example.test"
	testAdmin     = "admin@example.test"
	// unknownToken is a synthetic, well-formed token that is never issued.
	unknownToken = "Zm9vYmFyLXN5bnRoZXRpYy10b2tlbi1mb3ItdGVzdHM" //nolint:gosec // G101: synthetic test value, not a credential
	// marker is planted in request bodies; no answer or log line may
	// carry it (ADR 0015 §11, §12).
	marker = "ZZMARKERZZ"
	// waitLong bounds every wait for something that should happen at once.
	waitLong = 5 * time.Second
	// shortWait is the slot wait, ingest deadline or body base of the
	// timing tests.
	shortWait = 100 * time.Millisecond
)

var (
	// errStoreTouched is what the fakes return once armed.
	errStoreTouched = errors.New("store touched")
	// errFindFailed is the plain store error of a failing FindRecent.
	errFindFailed = errors.New("synthetic find failure")
)

// fakeRepo is a monitoring.Repository in memory. Once armed, any call
// fails the test: an anonymous request must never reach the store (ADR
// 0012 §7).
type fakeRepo struct {
	t     *testing.T
	armed *atomic.Bool

	mu     sync.Mutex
	nextID int64
	rows   []monitoring.Token
	// marked receives the row id of every MarkUsed call.
	marked chan int64

	// When markBlock is set, MarkUsed closes markEntered, then waits for
	// markBlock to close or for its ctx to end, and closes markTimedOut
	// in the second case. Set before the server starts.
	markBlock, markEntered, markTimedOut chan struct{}
}

func (r *fakeRepo) check(call string) error {
	if r.armed.Load() {
		r.t.Errorf("Repository.%s called on an anonymous request", call)
		return errStoreTouched
	}
	return nil
}

func (r *fakeRepo) Current(_ context.Context, src monitoring.Source) (monitoring.Token, bool, error) {
	if err := r.check("Current"); err != nil {
		return monitoring.Token{}, false, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.rows {
		if row.Source == src && row.ReplacedAt == nil {
			return row, true, nil
		}
	}
	return monitoring.Token{}, false, nil
}

func (r *fakeRepo) Replace(_ context.Context, t monitoring.Token) (int64, error) {
	if err := r.check("Replace"); err != nil {
		return 0, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.rows {
		if r.rows[i].Source == t.Source && r.rows[i].ReplacedAt == nil {
			at := t.CreatedAt
			r.rows[i].ReplacedAt = &at
		}
	}
	r.nextID++
	t.ID = r.nextID
	r.rows = append(r.rows, t)
	return t.ID, nil
}

func (r *fakeRepo) MarkUsed(ctx context.Context, id int64, _, _ time.Time) error {
	if err := r.check("MarkUsed"); err != nil {
		return err
	}
	if r.markBlock != nil {
		close(r.markEntered)
		select {
		case <-r.markBlock:
		case <-ctx.Done():
			close(r.markTimedOut)
			return ctx.Err()
		}
	}
	r.marked <- id
	return nil
}

// fakeTx is a store.Transactor that runs fn directly. Once armed, any call
// fails the test.
type fakeTx struct {
	t     *testing.T
	armed *atomic.Bool
}

func (x *fakeTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	if x.armed.Load() {
		x.t.Error("Transactor.Write called on an anonymous request")
		return errStoreTouched
	}
	return fn(ctx)
}

// fakeInvestigations is an investigations.Repository in memory. Once
// armed, any call fails the test.
type fakeInvestigations struct {
	t     *testing.T
	armed *atomic.Bool
	// findRecent, when set, runs first in every FindRecent, whose error
	// it returns. Set before the server starts.
	findRecent func(ctx context.Context) error

	mu     sync.Mutex
	invs   []investigations.Investigation
	events map[int64][]investigations.Event
}

func (f *fakeInvestigations) check(call string) error {
	if f.armed.Load() {
		f.t.Errorf("investigations.Repository.%s called on an anonymous request", call)
		return errStoreTouched
	}
	return nil
}

func (f *fakeInvestigations) FindRecent(ctx context.Context, key string, since time.Time,
) (investigations.Investigation, bool, error) {
	if err := f.check("FindRecent"); err != nil {
		return investigations.Investigation{}, false, err
	}
	if f.findRecent != nil {
		if err := f.findRecent(ctx); err != nil {
			return investigations.Investigation{}, false, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, inv := range slices.Backward(f.invs) {
		if inv.DedupeKey == key && !inv.OpenedAt.Before(since) {
			return inv, true, nil
		}
	}
	return investigations.Investigation{}, false, nil
}

func (f *fakeInvestigations) Open(_ context.Context, inv investigations.Investigation,
	first investigations.Event,
) (id, firstEventID int64, err error) {
	if err := f.check("Open"); err != nil {
		return 0, 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	inv.ID = int64(len(f.invs) + 1)
	inv.AlertResolvedAt = nil
	f.invs = append(f.invs, inv)
	f.events[inv.ID] = []investigations.Event{first}
	return inv.ID, inv.ID, nil
}

func (f *fakeInvestigations) Attach(_ context.Context, id int64, ev investigations.Event) error {
	if err := f.check("Attach"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || id > int64(len(f.invs)) {
		return fmt.Errorf("attach: no investigation %d", id)
	}
	inv := &f.invs[id-1]
	inv.LastEventAt = ev.At
	inv.Severity = ev.Severity
	switch {
	case ev.State == investigations.StateResolved && inv.AlertResolvedAt == nil:
		at := ev.At
		inv.AlertResolvedAt = &at
	case ev.State == investigations.StateFiring:
		inv.AlertResolvedAt = nil
	}
	f.events[id] = append(f.events[id], ev)
	return nil
}

func (f *fakeInvestigations) Get(_ context.Context, id int64) (investigations.Investigation, bool, error) {
	if err := f.check("Get"); err != nil {
		return investigations.Investigation{}, false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if id < 1 || id > int64(len(f.invs)) {
		return investigations.Investigation{}, false, nil
	}
	return f.invs[id-1], true, nil
}

// stored returns copies of the investigations and the number of events.
func (f *fakeInvestigations) stored() ([]investigations.Investigation, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, evs := range f.events {
		n += len(evs)
	}
	return slices.Clone(f.invs), n
}

// unassignedMatcher puts every alert in the "Unassigned" project.
type unassignedMatcher struct{}

func (unassignedMatcher) MatchAlert(context.Context, projects.ResourceKind, []string) (int64, error) {
	return projects.UnassignedID, nil
}

// logBuffer is a bytes.Buffer safe for concurrent writes.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// countingListener counts every byte the server reads from its
// connections.
type countingListener struct {
	net.Listener
	n *atomic.Int64
}

func (l countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return countingConn{Conn: c, n: l.n}, nil
}

type countingConn struct {
	net.Conn
	n *atomic.Int64
}

func (c countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// timings are the slot wait, ingest deadline and body base of a test.
type timings struct {
	slotWait, ingestTimeout, bodyBase time.Duration
}

// envOptions configure newEnvWith. The zero value is a Service without a
// New Relic token, on the production timings, with the real parsers.
type envOptions struct {
	withNewRelic bool
	// timings, when set, mounts the routes with
	// RegisterHooksWithTimings; nil mounts them with RegisterHooks.
	timings *timings
	// parsers replace the real parser of their source.
	parsers map[monitoring.Source]monitoring.Parser
	// findRecent is fakeInvestigations.findRecent.
	findRecent func(ctx context.Context) error
	// blockMark makes MarkUsed wait for e.repo.markBlock.
	blockMark bool
	// logs, when set, receives the router's and the Service's lines
	// instead of a buffer of the env's own.
	logs *logBuffer
	// countReads, when set, counts the bytes the server reads.
	countReads *atomic.Int64
}

// env is the real router with the hook routes of a Service on fakes,
// served by an httptest.Server.
type env struct {
	router *httpserver.Router
	srv    *httptest.Server
	repo   *fakeRepo
	inv    *fakeInvestigations
	armed  *atomic.Bool
	logs   *logBuffer
	// azure is the current Azure token; azureOld the one it replaced.
	azure, azureOld string
	// newRelic is the current New Relic token; "" when not set.
	newRelic string
	// ids maps each issued token to its row id.
	ids map[string]int64
}

// newEnv builds a loaded Service whose Azure token was rotated once, and
// whose New Relic token is set only when withNewRelic, and mounts its hook
// routes on a real router.
func newEnv(t *testing.T, withNewRelic bool) *env {
	t.Helper()
	return newEnvWith(t, envOptions{withNewRelic: withNewRelic})
}

// newEnvWith is newEnv with o. Every line the router and the Service
// write goes through logging.New, so the access log and the process
// redactor run as in production.
func newEnvWith(t *testing.T, o envOptions) *env {
	t.Helper()
	armed := &atomic.Bool{}
	repo := &fakeRepo{t: t, armed: armed, marked: make(chan int64, 16)}
	if o.blockMark {
		repo.markBlock = make(chan struct{})
		repo.markEntered = make(chan struct{})
		repo.markTimedOut = make(chan struct{})
	}
	inv := &fakeInvestigations{
		t:          t,
		armed:      armed,
		findRecent: o.findRecent,
		events:     map[int64][]investigations.Event{},
	}
	parsers := map[monitoring.Source]monitoring.Parser{
		monitoring.SourceNewRelic: newrelic.Parse,
		monitoring.SourceAzure:    azure.Parse,
	}
	for src, p := range o.parsers {
		parsers[src] = p
	}
	logs := o.logs
	if logs == nil {
		logs = &logBuffer{}
	}
	logger := logging.New(logs, slog.LevelDebug)
	svc := monitoring.NewService(monitoring.ServiceDeps{
		Repo:           repo,
		Tx:             &fakeTx{t: t, armed: armed},
		PublicURL:      testPublicURL,
		Logger:         logger,
		Investigations: inv,
		Projects:       unassignedMatcher{},
		Parsers:        parsers,
	})
	if err := svc.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	e := &env{repo: repo, inv: inv, armed: armed, logs: logs, ids: map[string]int64{}}

	rotate := func(src monitoring.Source, seen string) string {
		t.Helper()
		url, err := svc.CreateOrRotate(t.Context(), src, seen, testAdmin)
		if err != nil {
			t.Fatalf("CreateOrRotate(%s): %v", src, err)
		}
		token := strings.TrimPrefix(url, testPublicURL+"/hooks/"+string(src)+"/")
		repo.mu.Lock()
		e.ids[token] = repo.nextID
		repo.mu.Unlock()
		return token
	}
	e.azureOld = rotate(monitoring.SourceAzure, "")
	e.azure = rotate(monitoring.SourceAzure, e.azureOld[len(e.azureOld)-4:])
	if o.withNewRelic {
		e.newRelic = rotate(monitoring.SourceNewRelic, "")
	}

	e.router = httpserver.NewRouter(logger, nil, nil, nil, nil)
	if o.timings != nil {
		httpapi.RegisterHooksWithTimings(e.router, svc, o.timings.slotWait, o.timings.ingestTimeout, o.timings.bodyBase)
	} else {
		httpapi.RegisterHooks(e.router, svc)
	}
	e.srv = httptest.NewUnstartedServer(e.router)
	if o.countReads != nil {
		e.srv.Listener = countingListener{Listener: e.srv.Listener, n: o.countReads}
	}
	e.srv.Start()
	t.Cleanup(e.srv.Close)
	return e
}

// target returns the hook path of src with its current token.
func (e *env) target(src monitoring.Source) string {
	if src == monitoring.SourceNewRelic {
		return "/hooks/newrelic/" + e.newRelic
	}
	return "/hooks/azure/" + e.azure
}

// readRecorder is a request body that records whether it was read.
type readRecorder struct {
	reads atomic.Int32
}

func (b *readRecorder) Read([]byte) (int, error) {
	b.reads.Add(1)
	return 0, io.EOF
}

func (b *readRecorder) Close() error { return nil }

// post sends a POST with a recording body through e's router.
func (e *env) post(target string) (*httptest.ResponseRecorder, *readRecorder) {
	body := &readRecorder{}
	req := httptest.NewRequest(http.MethodPost, target, nil)
	req.Body = body
	req.ContentLength = 64
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec, body
}

// answer is a response of the test server with its body read.
type answer struct {
	resp *http.Response
	body []byte
}

// send POSTs body to target on e's server. A body of unknown length
// (not a *bytes.Reader) is sent chunked.
func (e *env) send(t *testing.T, target string, body io.Reader) answer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.srv.URL+target, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read answer: %v", err)
	}
	return answer{resp: resp, body: b}
}

// sendBytes POSTs b to target with its length declared.
func (e *env) sendBytes(t *testing.T, target string, b []byte) answer {
	t.Helper()
	return e.send(t, target, bytes.NewReader(b))
}

// fixture reads a parser test fixture of src.
func fixture(t *testing.T, src monitoring.Source, name string) []byte {
	t.Helper()
	b, err := fs.ReadFile(os.DirFS(filepath.Join("..", string(src), "testdata")), name)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return b
}

// wantAnswer fails unless a is the hook answer of status (ADR 0015 §11):
// Cache-Control: no-store always; an empty body for 202 and 503, the
// latter with Retry-After: 60; the JSON envelope with bad_request or
// too_large for 400 and 413. No answer carries the marker.
func wantAnswer(t *testing.T, what string, a answer, status int) {
	t.Helper()
	if a.resp.StatusCode != status {
		t.Fatalf("%s: status %d, body %s; want %d", what, a.resp.StatusCode, a.body, status)
	}
	h := a.resp.Header
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control %q, want no-store", what, got)
	}
	if bytes.Contains(a.body, []byte(marker)) {
		t.Errorf("%s: the answer echoes the payload: %s", what, a.body)
	}
	switch status {
	case http.StatusAccepted, http.StatusServiceUnavailable:
		if len(a.body) != 0 {
			t.Errorf("%s: body %q, want empty", what, a.body)
		}
		wantRetry := ""
		if status == http.StatusServiceUnavailable {
			wantRetry = "60"
		}
		if got := h.Get("Retry-After"); got != wantRetry {
			t.Errorf("%s: Retry-After %q, want %q", what, got, wantRetry)
		}
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		code := "bad_request"
		if status == http.StatusRequestEntityTooLarge {
			code = "too_large"
		}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(a.body, &env); err != nil || env.Error.Code != code || env.Error.Message == "" {
			t.Errorf("%s: body %s, want the %s envelope", what, a.body, code)
		}
	}
}

// logLines returns the JSON lines of logs.
func logLines(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not JSON: %v: %s", err, line)
		}
		lines = append(lines, m)
	}
	return lines
}

// refusals returns the refusal lines of logs (ADR 0015 §12).
func refusals(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range logLines(t, logs) {
		if l["msg"] == "monitoring: alert refused" {
			out = append(out, l)
		}
	}
	return out
}

// wantRefusal fails unless logs hold exactly one refusal line, at warn,
// for src with reason, and member when it is not empty.
func wantRefusal(t *testing.T, logs string, src monitoring.Source, reason, member string) {
	t.Helper()
	lines := refusals(t, logs)
	if len(lines) != 1 {
		t.Fatalf("refusal lines = %d, want 1:\n%s", len(lines), logs)
	}
	l := lines[0]
	if l["level"] != "WARN" || l["source"] != string(src) || l["reason"] != reason {
		t.Errorf("refusal line %v, want WARN, source %s, reason %s", l, src, reason)
	}
	if got, _ := l["member"].(string); got != member {
		t.Errorf("refusal member %q, want %q", got, member)
	}
}

func TestHookRefusalsAreTheSingle404(t *testing.T) {
	t.Parallel()

	ref := httptest.NewRecorder()
	httpserver.WriteHookNotFound(ref)
	type response struct {
		status                                                  int
		body, contentType, connection, cacheControl, retryAfter string
	}
	responseOf := func(rec *httptest.ResponseRecorder) response {
		h := rec.Header()
		return response{
			status:       rec.Code,
			body:         rec.Body.String(),
			contentType:  h.Get("Content-Type"),
			connection:   h.Get("Connection"),
			cacheControl: h.Get("Cache-Control"),
			retryAfter:   h.Get("Retry-After"),
		}
	}
	want := responseOf(ref)

	tests := []struct {
		name         string
		withNewRelic bool
		target       func(e *env) string
	}{
		{"unknown token", true, func(*env) string { return "/hooks/azure/" + unknownToken }},
		{"replaced token", true, func(e *env) string { return "/hooks/azure/" + e.azureOld }},
		{"other source's token", true, func(e *env) string { return "/hooks/azure/" + e.newRelic }},
		{"azure token on new relic", true, func(e *env) string { return "/hooks/newrelic/" + e.azure }},
		{"source not set", false, func(*env) string { return "/hooks/newrelic/" + unknownToken }},
		{"source not set, azure token", false, func(e *env) string { return "/hooks/newrelic/" + e.azure }},
		{"short token", true, func(*env) string { return "/hooks/azure/abc" }},
		{"long token", true, func(e *env) string { return "/hooks/azure/" + e.azure + "A" }},
		{"bad characters", true, func(*env) string { return "/hooks/azure/" + strings.Repeat("~", 43) }},
		{"non-canonical last character", true, func(e *env) string {
			// 43 characters carry 258 bits; the low 2 bits of the last
			// one must be zero, so "B" (1) on a valid prefix is refused.
			return "/hooks/azure/" + e.azure[:42] + "B"
		}},
		{"truncated token", true, func(e *env) string { return "/hooks/azure/" + e.azure[:42] }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, tt.withNewRelic)
			target := tt.target(e)
			// From here on, any store call fails the test.
			e.armed.Store(true)

			rec, body := e.post(target)
			if got := responseOf(rec); got != want {
				t.Errorf("response = %+v, want %+v", got, want)
			}
			if n := body.reads.Load(); n != 0 {
				t.Errorf("request body read %d times, want 0", n)
			}
			select {
			case id := <-e.repo.marked:
				t.Errorf("MarkUsed(%d) on a refused request", id)
			default:
			}
			if lines := refusals(t, e.logs.String()); len(lines) != 0 {
				t.Errorf("an anonymous request logged a refusal: %v", lines)
			}
		})
	}
}

func TestHookIngestAccepted(t *testing.T) {
	t.Parallel()

	nr, az := monitoring.SourceNewRelic, monitoring.SourceAzure
	tests := []struct {
		name      string
		src       monitoring.Source
		fixtures  []string
		wantInvs  int
		wantEvs   int
		wantState investigations.State
	}{
		{"new relic activated", nr, []string{"activated.json"}, 1, 1, investigations.StateFiring},
		{"new relic activated then closed", nr, []string{"activated.json", "closed.json"}, 1, 2, investigations.StateResolved},
		{"new relic closed alone is dropped", nr, []string{"closed.json"}, 0, 0, ""},
		{"new relic multi entity", nr, []string{"multi_entity.json"}, 1, 1, investigations.StateFiring},
		{"azure fired", az, []string{"fired.json"}, 1, 1, investigations.StateFiring},
		{"azure fired then resolved", az, []string{"fired.json", "resolved.json"}, 1, 2, investigations.StateResolved},
		{"azure resolved alone is dropped", az, []string{"resolved.json"}, 0, 0, ""},
		{"azure multi target", az, []string{"multi_target.json"}, 1, 1, investigations.StateFiring},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEnvWith(t, envOptions{withNewRelic: true})
			for _, name := range tt.fixtures {
				a := e.sendBytes(t, e.target(tt.src), fixture(t, tt.src, name))
				wantAnswer(t, name, a, http.StatusAccepted)
				if a.resp.Close {
					t.Errorf("%s: a 202 closes the connection", name)
				}
			}
			invs, evs := e.inv.stored()
			if len(invs) != tt.wantInvs || evs != tt.wantEvs {
				t.Fatalf("stored %d investigations and %d events, want %d and %d", len(invs), evs, tt.wantInvs, tt.wantEvs)
			}
			if tt.wantInvs == 0 {
				return
			}
			inv := invs[0]
			if inv.Source != string(tt.src) || inv.ProjectID != projects.UnassignedID {
				t.Errorf("investigation source %q project %d, want %s in Unassigned", inv.Source, inv.ProjectID, tt.src)
			}
			if resolved := inv.AlertResolvedAt != nil; resolved != (tt.wantState == investigations.StateResolved) {
				t.Errorf("alert resolved = %v, want state %s", resolved, tt.wantState)
			}
			if lines := refusals(t, e.logs.String()); len(lines) != 0 {
				t.Errorf("an accepted event logged a refusal: %v", lines)
			}
		})
	}
}

// padTo returns b followed by spaces up to n bytes, still the same JSON.
func padTo(b []byte, n int) []byte {
	return append(slices.Clip(b), bytes.Repeat([]byte(" "), n-len(b))...)
}

func TestHookBodyCap(t *testing.T) {
	t.Parallel()

	src := monitoring.SourceNewRelic
	t.Run("exactly the cap", func(t *testing.T) {
		t.Parallel()
		e := newEnvWith(t, envOptions{withNewRelic: true})
		a := e.sendBytes(t, e.target(src), padTo(fixture(t, src, "activated.json"), httpapi.MaxHookBody))
		wantAnswer(t, "a body of 262,144 bytes", a, http.StatusAccepted)
		if invs, _ := e.inv.stored(); len(invs) != 1 {
			t.Errorf("stored %d investigations, want 1", len(invs))
		}
	})
	t.Run("one byte over", func(t *testing.T) {
		t.Parallel()
		e := newEnvWith(t, envOptions{withNewRelic: true})
		a := e.sendBytes(t, e.target(src), padTo(fixture(t, src, "activated.json"), httpapi.MaxHookBody+1))
		wantAnswer(t, "a body of 262,145 bytes", a, http.StatusRequestEntityTooLarge)
		if !a.resp.Close {
			t.Error("the 413 does not close the connection")
		}
		if invs, evs := e.inv.stored(); len(invs) != 0 || evs != 0 {
			t.Errorf("stored %d investigations and %d events, want none", len(invs), evs)
		}
		wantRefusal(t, e.logs.String(), src, "too_large", "")
	})
	t.Run("chunked over the cap", func(t *testing.T) {
		t.Parallel()
		var read atomic.Int64
		e := newEnvWith(t, envOptions{withNewRelic: true, countReads: &read})
		body := io.MultiReader(
			bytes.NewReader(fixture(t, src, "activated.json")),
			strings.NewReader(strings.Repeat(" ", 4<<20)),
		)
		// A plain io.Reader has no known length, so it is sent chunked.
		a := e.send(t, e.target(src), struct{ io.Reader }{body})
		wantAnswer(t, "a chunked body over the cap", a, http.StatusRequestEntityTooLarge)
		if !a.resp.Close {
			t.Error("the 413 does not close the connection")
		}
		// The cap plus one, the request head, the chunk framing and one
		// read buffer; never the 4 MiB the client offered.
		if n, limit := read.Load(), int64(httpapi.MaxHookBody+16<<10); n > limit {
			t.Errorf("the server read %d bytes, want at most %d", n, limit)
		}
		if invs, evs := e.inv.stored(); len(invs) != 0 || evs != 0 {
			t.Errorf("stored %d investigations and %d events, want none", len(invs), evs)
		}
	})
}

func TestHookInvalid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		src    monitoring.Source
		body   string
		member string
	}{
		{"not JSON", monitoring.SourceNewRelic, `{"id":"` + marker + `", not json`, "body"},
		{"missing priority", monitoring.SourceNewRelic,
			`{"id":"` + marker + `-1","title":"` + marker + `","state":"ACTIVATED","impactedEntities":["` + marker + `"]}`,
			"priority"},
		{"azure without the common schema", monitoring.SourceAzure, `{"schemaId":"` + marker + `"}`, "schemaId"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEnvWith(t, envOptions{withNewRelic: true})
			a := e.sendBytes(t, e.target(tt.src), []byte(tt.body))
			wantAnswer(t, tt.name, a, http.StatusBadRequest)
			logs := e.logs.String()
			if strings.Contains(logs, marker) {
				t.Errorf("the logs hold the payload:\n%s", logs)
			}
			wantRefusal(t, logs, tt.src, "invalid", tt.member)
			if invs, evs := e.inv.stored(); len(invs) != 0 || evs != 0 {
				t.Errorf("stored %d investigations and %d events, want none", len(invs), evs)
			}
		})
	}
}

func TestHookRetryable(t *testing.T) {
	t.Parallel()

	t.Run("ingest fails", func(t *testing.T) {
		t.Parallel()
		e := newEnvWith(t, envOptions{findRecent: func(context.Context) error { return errFindFailed }})
		a := e.sendBytes(t, e.target(monitoring.SourceAzure), fixture(t, monitoring.SourceAzure, "fired.json"))
		wantAnswer(t, "a failing store", a, http.StatusServiceUnavailable)
		if invs, evs := e.inv.stored(); len(invs) != 0 || evs != 0 {
			t.Errorf("stored %d investigations and %d events, want none", len(invs), evs)
		}
		wantRefusal(t, e.logs.String(), monitoring.SourceAzure, "store", "")
	})
	t.Run("stalled body", func(t *testing.T) {
		t.Parallel()
		e := newEnvWith(t, envOptions{timings: &timings{slotWait: waitLong, ingestTimeout: waitLong, bodyBase: shortWait}})
		status, h := sendStalledBody(t, e.srv.Listener.Addr().String(), http.MethodPost,
			e.target(monitoring.SourceAzure), 100, marker)
		if status != http.StatusServiceUnavailable || h.Get("Retry-After") != "60" || h.Get("Cache-Control") != "no-store" {
			t.Errorf("status %d, Retry-After %q, Cache-Control %q; want 503, 60, no-store",
				status, h.Get("Retry-After"), h.Get("Cache-Control"))
		}
		wantRefusal(t, e.logs.String(), monitoring.SourceAzure, "stalled", "")
		// Touch runs on the stalled path too.
		select {
		case id := <-e.repo.marked:
			if id != e.ids[e.azure] {
				t.Errorf("MarkUsed(%d), want the azure token's row %d", id, e.ids[e.azure])
			}
		case <-time.After(waitLong):
			t.Error("the stalled request was not stamped")
		}
	})
}

func TestHookUnreadableBody(t *testing.T) {
	t.Parallel()

	e := newEnvWith(t, envOptions{})
	// A chunk size that is not hex breaks the chunked encoding.
	a := sendRaw(t, e.srv.Listener.Addr().String(), "POST "+e.target(monitoring.SourceAzure)+
		" HTTP/1.1\r\nHost: ops.example.test\r\nContent-Type: application/json\r\n"+
		"Transfer-Encoding: chunked\r\n\r\nzz\r\n")
	wantAnswer(t, "a broken chunked body", a, http.StatusBadRequest)
	wantRefusal(t, e.logs.String(), monitoring.SourceAzure, "unreadable", "")
	if invs, evs := e.inv.stored(); len(invs) != 0 || evs != 0 {
		t.Errorf("stored %d investigations and %d events, want none", len(invs), evs)
	}
}

// sendRaw writes req as given on a raw connection to addr and returns the
// answer.
func sendRaw(t *testing.T, addr, req string) answer {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(waitLong)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatalf("write request: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return answer{resp: resp, body: b}
}

func TestHookIngestDeadline(t *testing.T) {
	t.Parallel()

	e := newEnvWith(t, envOptions{
		timings: &timings{slotWait: waitLong, ingestTimeout: shortWait, bodyBase: httpserver.DefaultBodyBase},
		findRecent: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	})
	start := time.Now()
	a := e.sendBytes(t, e.target(monitoring.SourceAzure), fixture(t, monitoring.SourceAzure, "fired.json"))
	wantAnswer(t, "an ingest past its deadline", a, http.StatusServiceUnavailable)
	if d := time.Since(start); d < shortWait || d > waitLong {
		t.Errorf("answered after %v, want about %v", d, shortWait)
	}
	wantRefusal(t, e.logs.String(), monitoring.SourceAzure, "deadline", "")
}

func TestHookPanicReleasesSlot(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	e := newEnvWith(t, envOptions{
		withNewRelic: true,
		timings:      &timings{slotWait: shortWait, ingestTimeout: waitLong, bodyBase: httpserver.DefaultBodyBase},
		parsers: map[monitoring.Source]monitoring.Parser{
			monitoring.SourceNewRelic: func(raw []byte) (monitoring.Alert, error) {
				if calls.Add(1) <= 5 {
					panic("synthetic parser panic")
				}
				return newrelic.Parse(raw)
			},
		},
	})
	body := fixture(t, monitoring.SourceNewRelic, "activated.json")
	for i := range 5 {
		a := e.sendBytes(t, e.target(monitoring.SourceNewRelic), body)
		if a.resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("request %d: status %d, want the recovered 500", i+1, a.resp.StatusCode)
		}
	}
	// Four slots: a leaked slot per panic would leave none for this one.
	wantAnswer(t, "after five panics", e.sendBytes(t, e.target(monitoring.SourceNewRelic), body), http.StatusAccepted)
}

// fillSlots starts 4 ingests on e's New Relic route, whose parser is the
// one blockingParser returned with entered and release, and waits until
// all 4 hold a slot. The returned wait releases them and returns their
// statuses; release also runs at cleanup, before e's server closes.
func fillSlots(t *testing.T, e *env, entered <-chan struct{}, release func()) func() []int {
	t.Helper()
	t.Cleanup(release)
	body := fixture(t, monitoring.SourceNewRelic, "activated.json")
	statuses := make(chan int, 4)
	for range 4 {
		go func() {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
				e.srv.URL+e.target(monitoring.SourceNewRelic), bytes.NewReader(body))
			if err != nil {
				statuses <- 0
				return
			}
			resp, err := e.srv.Client().Do(req)
			if err != nil {
				statuses <- 0
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			statuses <- resp.StatusCode
		}()
	}
	timeout := time.After(waitLong)
	for range 4 {
		select {
		case <-entered:
		case <-timeout:
			t.Fatal("4 ingests did not start")
		}
	}
	return func() []int {
		release()
		out := make([]int, 0, 4)
		for range 4 {
			select {
			case s := <-statuses:
				out = append(out, s)
			case <-time.After(waitLong):
				t.Fatal("a blocked ingest did not finish")
			}
		}
		return out
	}
}

// blockingParser returns a New Relic parser that signals entered on each
// call, then waits until release (idempotent) runs.
func blockingParser(t *testing.T) (monitoring.Parser, <-chan struct{}, func()) {
	t.Helper()
	entered := make(chan struct{}, 16)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	p := func(raw []byte) (monitoring.Alert, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-gate
		return newrelic.Parse(raw)
	}
	return p, entered, release
}

func TestHookSlots(t *testing.T) {
	t.Parallel()

	parse, entered, release := blockingParser(t)
	e := newEnvWith(t, envOptions{
		withNewRelic: true,
		timings:      &timings{slotWait: shortWait, ingestTimeout: waitLong, bodyBase: httpserver.DefaultBodyBase},
		parsers:      map[monitoring.Source]monitoring.Parser{monitoring.SourceNewRelic: parse},
	})
	wait := fillSlots(t, e, entered, release)

	// The fifth request, on the other route: the slots are shared.
	start := time.Now()
	rec, body := e.post(e.target(monitoring.SourceAzure))
	elapsed := time.Since(start)
	h := rec.Header()
	if rec.Code != http.StatusServiceUnavailable || h.Get("Retry-After") != "60" ||
		h.Get("Connection") != "close" || h.Get("Cache-Control") != "no-store" || rec.Body.Len() != 0 {
		t.Errorf("fifth request: status %d, headers %v, body %q; want the empty 503 with Retry-After 60, "+
			"Connection: close and no-store", rec.Code, h, rec.Body.String())
	}
	if elapsed < shortWait || elapsed > waitLong {
		t.Errorf("the fifth request answered after %v, want about %v", elapsed, shortWait)
	}
	if n := body.reads.Load(); n != 0 {
		t.Errorf("the fifth request's body was read %d times, want 0", n)
	}
	select {
	case id := <-e.repo.marked:
		if id != e.ids[e.azure] {
			t.Errorf("MarkUsed(%d), want the azure token's row %d", id, e.ids[e.azure])
		}
	case <-time.After(waitLong):
		t.Error("the refused fifth request was not stamped")
	}
	wantRefusal(t, e.logs.String(), monitoring.SourceAzure, "busy", "")

	for _, s := range wait() {
		if s != http.StatusAccepted {
			t.Errorf("a blocked ingest answered %d, want 202", s)
		}
	}
}

func TestHookNoSlotStopsReading(t *testing.T) {
	t.Parallel()

	// A request refused for want of a slot never reads its body: without
	// the read deadline of now, net/http would wait after the handler for
	// the declared body a client never sends (ADR 0015 §11).
	parse, entered, release := blockingParser(t)
	e := newEnvWith(t, envOptions{
		withNewRelic: true,
		timings:      &timings{slotWait: shortWait, ingestTimeout: waitLong, bodyBase: httpserver.DefaultBodyBase},
		parsers:      map[monitoring.Source]monitoring.Parser{monitoring.SourceNewRelic: parse},
	})
	wait := fillSlots(t, e, entered, release)

	status, h := sendStalledBody(t, e.srv.Listener.Addr().String(), http.MethodPost,
		e.target(monitoring.SourceAzure), 1000, "")
	if status != http.StatusServiceUnavailable || h.Get("Retry-After") != "60" {
		t.Errorf("status %d, Retry-After %q; want 503 and 60", status, h.Get("Retry-After"))
	}
	for _, s := range wait() {
		if s != http.StatusAccepted {
			t.Errorf("a blocked ingest answered %d, want 202", s)
		}
	}
}

// wantAnsweredBeforeTouch sends body to target on e, whose MarkUsed
// blocks, and fails unless the answer is status and arrives while the
// stamp is still blocked, and the stamp then runs for target's token.
func wantAnsweredBeforeTouch(t *testing.T, e *env, target string, body []byte, status int, token string) {
	t.Helper()
	done := make(chan answer, 1)
	go func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.srv.URL+target,
			bytes.NewReader(body))
		if err != nil {
			done <- answer{}
			return
		}
		resp, err := e.srv.Client().Do(req)
		if err != nil {
			done <- answer{}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		done <- answer{resp: resp, body: b}
	}()

	// The stamp's Write blocks until released; a handler that waited for
	// it would answer only once Touch's own 2 s bound ends it.
	select {
	case a := <-done:
		if a.resp == nil {
			t.Fatal("the request failed")
		}
		wantAnswer(t, "the answer", a, status)
	case <-e.repo.markTimedOut:
		t.Fatal("the response waited for the last-used stamp")
	}
	select {
	case <-e.repo.markEntered:
	case <-time.After(waitLong):
		t.Fatal("the request was never stamped")
	}
	close(e.repo.markBlock)
	select {
	case id := <-e.repo.marked:
		if id != e.ids[token] {
			t.Errorf("MarkUsed(%d), want %d", id, e.ids[token])
		}
	case <-time.After(waitLong):
		t.Fatal("MarkUsed was not called after the stamp's Write was released")
	}
}

func TestHookAcceptedResponseDoesNotWaitForTouch(t *testing.T) {
	t.Parallel()

	e := newEnvWith(t, envOptions{blockMark: true})
	wantAnsweredBeforeTouch(t, e, e.target(monitoring.SourceAzure),
		fixture(t, monitoring.SourceAzure, "fired.json"), http.StatusAccepted, e.azure)
}

func TestHookTouchAfterAnswer(t *testing.T) {
	t.Parallel()

	fired := func(t *testing.T) []byte { return fixture(t, monitoring.SourceAzure, "fired.json") }
	tests := []struct {
		name       string
		findRecent func(ctx context.Context) error
		body       func(t *testing.T) []byte
		status     int
	}{
		{"accepted", nil, fired, http.StatusAccepted},
		{"invalid", nil, func(*testing.T) []byte { return []byte(`not json`) }, http.StatusBadRequest},
		{"too large", nil, func(t *testing.T) []byte { return padTo(fired(t), httpapi.MaxHookBody+1) },
			http.StatusRequestEntityTooLarge},
		{"ingest failed", func(context.Context) error { return errFindFailed }, fired, http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnvWith(t, envOptions{blockMark: true, findRecent: tt.findRecent})
			wantAnsweredBeforeTouch(t, e, e.target(monitoring.SourceAzure), tt.body(t), tt.status, e.azure)
		})
	}
}

func TestHookStalledBodyDoesNotHoldTheConnection(t *testing.T) {
	t.Parallel()

	// net/http drains up to 256 KiB of an unread body after the handler,
	// whatever Connection header the response has; with no ReadTimeout a
	// client that declares a body and never sends it would hold the
	// connection forever (ADR 0012 §7, ADR 0009 §1). An authenticated
	// request reads its body under the read deadline of ADR 0015 §7.3, so
	// it answers 503 once the deadline passes.
	tests := []struct {
		name       string
		method     string
		target     func(e *env) string
		wantStatus int
	}{
		{"accepted", http.MethodPost, func(e *env) string { return "/hooks/azure/" + e.azure }, http.StatusServiceUnavailable},
		{"unknown token", http.MethodPost, func(*env) string { return "/hooks/azure/" + unknownToken }, http.StatusNotFound},
		{"source not set", http.MethodPost, func(*env) string { return "/hooks/newrelic/" + unknownToken }, http.StatusNotFound},
		{"refused by the gate", http.MethodGet, func(*env) string { return "/hooks/azure/x" }, http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEnvWith(t, envOptions{
				timings: &timings{slotWait: waitLong, ingestTimeout: waitLong, bodyBase: shortWait},
			})
			status, _ := sendStalledBody(t, e.srv.Listener.Addr().String(), tt.method, tt.target(e), 1000, "")
			if status != tt.wantStatus {
				t.Errorf("status = %d, want %d", status, tt.wantStatus)
			}
		})
	}
}

// sendStalledBody sends method target with Content-Length: declared and
// only sent as its body on a raw connection, reads the response, and fails
// the test unless the server then closes the connection within 2 s. It
// returns the status and the header.
func sendStalledBody(t *testing.T, addr, method, target string, declared int, sent string) (int, http.Header) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err := fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: ops.example.test\r\n"+
		"Content-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", method, target, declared, sent); err != nil {
		t.Fatalf("write request: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatalf("read response body: %v", err)
	}
	_ = resp.Body.Close()
	if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
		t.Errorf("the server did not close the connection after the answer: %v", err)
	}
	return resp.StatusCode, resp.Header
}

// forbiddenTexts returns the text no log line may carry (ADR 0015 §12):
// every string of every fixture of 4 bytes or more but the source names,
// the resource names the parsers derive, and the marker.
func forbiddenTexts(t *testing.T) []string {
	t.Helper()
	out := []string{marker, "rg-shop", "rg-unknown", "rg-b", "rg-a"}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			if len(v) >= 4 && v != string(monitoring.SourceNewRelic) && v != string(monitoring.SourceAzure) {
				out = append(out, v)
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	for src, names := range map[monitoring.Source][]string{
		monitoring.SourceNewRelic: {"activated.json", "closed.json", "multi_entity.json"},
		monitoring.SourceAzure:    {"fired.json", "resolved.json", "multi_target.json"},
	} {
		for _, name := range names {
			var v any
			if err := json.Unmarshal(fixture(t, src, name), &v); err != nil {
				t.Fatalf("fixture %s: %v", name, err)
			}
			walk(v)
		}
	}
	return out
}

func TestHookLogsNoPayload(t *testing.T) {
	t.Parallel()

	logs := &logBuffer{}
	nr, az := monitoring.SourceNewRelic, monitoring.SourceAzure
	fast := &timings{slotWait: shortWait, ingestTimeout: waitLong, bodyBase: shortWait}

	// Every fixture, a resolved one first so a dropped line is written.
	e := newEnvWith(t, envOptions{withNewRelic: true, logs: logs})
	for _, f := range []struct {
		src  monitoring.Source
		name string
	}{
		{nr, "closed.json"}, {nr, "activated.json"}, {nr, "closed.json"}, {nr, "multi_entity.json"},
		{az, "resolved.json"}, {az, "fired.json"}, {az, "resolved.json"}, {az, "multi_target.json"},
	} {
		wantAnswer(t, f.name, e.sendBytes(t, e.target(f.src), fixture(t, f.src, f.name)), http.StatusAccepted)
	}
	// Invalid and too large.
	wantAnswer(t, "not JSON", e.sendBytes(t, e.target(nr), []byte(marker+" not json")), http.StatusBadRequest)
	wantAnswer(t, "missing priority", e.sendBytes(t, e.target(nr),
		[]byte(`{"id":"`+marker+`","title":"`+marker+`","state":"ACTIVATED"}`)), http.StatusBadRequest)
	wantAnswer(t, "too large", e.sendBytes(t, e.target(az),
		padTo(append(fixture(t, az, "fired.json"), marker...), httpapi.MaxHookBody+1)), http.StatusRequestEntityTooLarge)

	// Failed ingest.
	failing := newEnvWith(t, envOptions{
		logs:       logs,
		findRecent: func(context.Context) error { return errFindFailed },
	})
	wantAnswer(t, "failed", failing.sendBytes(t, failing.target(az), fixture(t, az, "multi_target.json")),
		http.StatusServiceUnavailable)

	// Stalled body.
	stalled := newEnvWith(t, envOptions{logs: logs, timings: fast})
	if status, _ := sendStalledBody(t, stalled.srv.Listener.Addr().String(), http.MethodPost,
		stalled.target(az), 100, marker); status != http.StatusServiceUnavailable {
		t.Errorf("stalled: status %d, want 503", status)
	}

	// Panic.
	panicking := newEnvWith(t, envOptions{
		withNewRelic: true,
		logs:         logs,
		timings:      fast,
		parsers: map[monitoring.Source]monitoring.Parser{
			nr: func([]byte) (monitoring.Alert, error) { panic("synthetic parser panic") },
		},
	})
	if a := panicking.sendBytes(t, panicking.target(nr), fixture(t, nr, "multi_entity.json")); a.resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("panic: status %d, want 500", a.resp.StatusCode)
	}

	// Busy.
	parse, entered, release := blockingParser(t)
	busy := newEnvWith(t, envOptions{
		withNewRelic: true,
		logs:         logs,
		timings:      fast,
		parsers:      map[monitoring.Source]monitoring.Parser{nr: parse},
	})
	wait := fillSlots(t, busy, entered, release)
	wantAnswer(t, "busy", busy.sendBytes(t, busy.target(az), fixture(t, az, "fired.json")), http.StatusServiceUnavailable)
	wait()

	forbidden := forbiddenTexts(t)
	var walk func(line map[string]any, v any)
	walk = func(line map[string]any, v any) {
		switch v := v.(type) {
		case string:
			for _, f := range forbidden {
				if strings.Contains(v, f) {
					t.Errorf("a log line holds payload text %q: %v", f, line)
				}
			}
		case map[string]any:
			for _, x := range v {
				walk(line, x)
			}
		case []any:
			for _, x := range v {
				walk(line, x)
			}
		}
	}
	reasons := map[string]bool{}
	dropped, panics := 0, 0
	for _, line := range logLines(t, logs.String()) {
		switch line["msg"] {
		case "monitoring: alert ingested":
			if line["outcome"] == string(monitoring.OutcomeDropped) {
				// The one exception of ADR 0015 §12.
				delete(line, "incident_ref")
				dropped++
			}
		case "monitoring: alert refused":
			reasons[line["reason"].(string)] = true
		case "panic serving request":
			panics++
		}
		walk(line, line)
	}
	// The capture covered every path.
	for _, r := range []string{"invalid", "too_large", "store", "stalled", "busy"} {
		if !reasons[r] {
			t.Errorf("no refusal line with reason %s:\n%s", r, logs.String())
		}
	}
	if dropped != 2 || panics != 1 {
		t.Errorf("dropped lines %d, panic lines %d; want 2 and 1", dropped, panics)
	}
}

func TestRegisterHooksPanicsWithoutService(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Error("RegisterHooks(nil service) did not panic")
		}
	}()
	httpapi.RegisterHooks(httpserver.NewRouter(slog.New(slog.DiscardHandler), nil, nil, nil, nil), nil)
}

// Compile-time checks that the fakes implement the ports.
var (
	_ monitoring.Repository     = (*fakeRepo)(nil)
	_ investigations.Repository = (*fakeInvestigations)(nil)
	_ monitoring.AlertMatcher   = unassignedMatcher{}
)
