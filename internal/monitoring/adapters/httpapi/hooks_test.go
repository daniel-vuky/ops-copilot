package httpapi_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

const (
	testPublicURL = "https://ops.example.test"
	testAdmin     = "admin@example.test"
	// unknownToken is a synthetic, well-formed token that is never issued.
	unknownToken = "Zm9vYmFyLXN5bnRoZXRpYy10b2tlbi1mb3ItdGVzdHM" //nolint:gosec // G101: synthetic test value, not a credential
)

// errStoreTouched is what the fakes return once armed.
var errStoreTouched = errors.New("store touched")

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

func (r *fakeRepo) MarkUsed(_ context.Context, id int64, _, _ time.Time) error {
	if err := r.check("MarkUsed"); err != nil {
		return err
	}
	r.marked <- id
	return nil
}

// fakeTx is a store.Transactor that runs fn directly. Once armed, any call
// fails the test. When block is set, a Write that is not a rotation waits
// for it to close or for its ctx to end, and closes timedOut in the second
// case.
type fakeTx struct {
	t     *testing.T
	armed *atomic.Bool

	rotating atomic.Bool
	block    chan struct{}
	entered  chan struct{}
	timedOut chan struct{}
}

func (x *fakeTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	if x.armed.Load() {
		x.t.Error("Transactor.Write called on an anonymous request")
		return errStoreTouched
	}
	if x.block != nil && !x.rotating.Load() {
		close(x.entered)
		select {
		case <-x.block:
		case <-ctx.Done():
			close(x.timedOut)
			return ctx.Err()
		}
	}
	return fn(ctx)
}

// env is the real router with the hook routes of a Service on fakes.
type env struct {
	router *httpserver.Router
	repo   *fakeRepo
	tx     *fakeTx
	armed  *atomic.Bool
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
	armed := &atomic.Bool{}
	repo := &fakeRepo{t: t, armed: armed, marked: make(chan int64, 16)}
	tx := &fakeTx{t: t, armed: armed}
	svc := monitoring.NewService(monitoring.ServiceDeps{
		Repo:      repo,
		Tx:        tx,
		PublicURL: testPublicURL,
		Logger:    slog.New(slog.DiscardHandler),
	})
	if err := svc.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	e := &env{repo: repo, tx: tx, armed: armed, ids: map[string]int64{}}

	rotate := func(src monitoring.Source, seen string) string {
		t.Helper()
		tx.rotating.Store(true)
		defer tx.rotating.Store(false)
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
	if withNewRelic {
		e.newRelic = rotate(monitoring.SourceNewRelic, "")
	}

	e.router = httpserver.NewRouter(slog.New(slog.DiscardHandler), nil, nil, nil, nil)
	httpapi.RegisterHooks(e.router, svc)
	return e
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

// response is the part of a hook response a client can tell apart.
type response struct {
	status                                                  int
	body, contentType, connection, cacheControl, retryAfter string
}

func responseOf(rec *httptest.ResponseRecorder) response {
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

func TestHookRefusalsAreTheSingle404(t *testing.T) {
	t.Parallel()

	ref := httptest.NewRecorder()
	httpserver.WriteHookNotFound(ref)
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
		})
	}
}

func TestHookAcceptedAnswers503WithoutReadingTheBody(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		route string
		token func(e *env) string
	}{
		{"azure", "/hooks/azure/", func(e *env) string { return e.azure }},
		{"new relic", "/hooks/newrelic/", func(e *env) string { return e.newRelic }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, true)
			token := tt.token(e)
			rec, body := e.post(tt.route + token)

			want := response{
				status:       http.StatusServiceUnavailable,
				connection:   "close",
				cacheControl: "no-store",
				retryAfter:   "60",
			}
			if got := responseOf(rec); got != want {
				t.Errorf("response = %+v, want %+v", got, want)
			}
			if n := body.reads.Load(); n != 0 {
				t.Errorf("request body read %d times, want 0", n)
			}
			select {
			case id := <-e.repo.marked:
				if id != e.ids[token] {
					t.Errorf("MarkUsed(%d), want the accepted token's row %d", id, e.ids[token])
				}
			default:
				t.Error("an accepted request was not stamped (MarkUsed not called)")
			}
		})
	}
}

func TestHookAcceptedResponseDoesNotWaitForTouch(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	e.tx.block = make(chan struct{})
	e.tx.entered = make(chan struct{})
	e.tx.timedOut = make(chan struct{})
	srv := httptest.NewServer(e.router)
	t.Cleanup(srv.Close)

	type result struct {
		resp *http.Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
			srv.URL+"/hooks/azure/"+e.azure, strings.NewReader(`{"alert":"synthetic"}`))
		if err != nil {
			done <- result{err: err}
			return
		}
		resp, err := srv.Client().Do(req)
		done <- result{resp, err}
	}()

	// The stamp's Write blocks until released; a handler that waited for it
	// would answer only once Touch's own 2 s bound ends it.
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("POST: %v", res.err)
		}
		defer func() { _ = res.resp.Body.Close() }()
		if res.resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("status = %d, want 503", res.resp.StatusCode)
		}
		if got := res.resp.Header.Get("Retry-After"); got != "60" {
			t.Errorf("Retry-After = %q, want 60", got)
		}
		if !res.resp.Close {
			t.Error("the response does not close the connection")
		}
		if res.resp.ContentLength != 0 {
			t.Errorf("Content-Length = %d, want 0", res.resp.ContentLength)
		}
	case <-e.tx.timedOut:
		t.Fatal("the response waited for the last-used stamp")
	}

	select {
	case <-e.tx.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the accepted request was never stamped")
	}
	close(e.tx.block)
	select {
	case id := <-e.repo.marked:
		if id != e.ids[e.azure] {
			t.Errorf("MarkUsed(%d), want %d", id, e.ids[e.azure])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("MarkUsed was not called after the stamp's Write was released")
	}
}

func TestHookStalledBodyDoesNotHoldTheConnection(t *testing.T) {
	t.Parallel()

	// net/http drains up to 256 KiB of an unread body after the handler,
	// whatever Connection header the response has; with no ReadTimeout a
	// client that declares a body and never sends it would hold the
	// connection forever (ADR 0012 §7, ADR 0009 §1).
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

			e := newEnv(t, false)
			srv := httptest.NewServer(e.router)
			t.Cleanup(srv.Close)
			status := sendStalledBody(t, srv.Listener.Addr().String(), tt.method, tt.target(e))
			if status != tt.wantStatus {
				t.Errorf("status = %d, want %d", status, tt.wantStatus)
			}
		})
	}
}

// sendStalledBody sends method target with Content-Length: 1000 and no body
// on a raw connection, reads the response, and fails the test unless the
// server then closes the connection within 2 s. It returns the status.
func sendStalledBody(t *testing.T, addr, method, target string) int {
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
		"Content-Type: application/json\r\nContent-Length: 1000\r\n\r\n", method, target); err != nil {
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
	return resp.StatusCode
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
var _ monitoring.Repository = (*fakeRepo)(nil)
