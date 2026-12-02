package mcpsdk_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/docstools/adapters/mcpsdk"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

const (
	testPublicURL = "https://ops.example.test"
	// wantChallenge is the WWW-Authenticate of every 401 (ADR 0014
	// decision 4).
	wantChallenge = `Bearer resource_metadata="https://ops.example.test/.well-known/oauth-protected-resource/mcp"`
	// maxBody is the /mcp body bound (ADR 0014 decision 2).
	maxBody = 64 << 10
)

// Synthetic credentials the fake checker refuses or faults on.
var (
	refusedToken = synthetic('r')
	faultyKey    = "oc_" + synthetic('f')
)

// testClock is a settable clock.Clock for the rate limiter.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeChecker admits testToken as connection 7 and testKey as key 9,
// faults on faultyKey and refuses anything else. It records every call.
type fakeChecker struct {
	mu        sync.Mutex
	checks    int
	connTouch []int64
	keyTouch  []int64
	// flushed, when set, is called by each touch and recorded, so a test
	// can see the answer was flushed before the stamp.
	flushed        func() bool
	touchedFlushed []bool
	// touchCtxErr is the context error each touch saw.
	touchCtxErr []error
}

var testPrincipal = auth.Principal{Email: "member@example.test", HostedDomain: "example.test", Role: auth.RoleMember}

func (c *fakeChecker) CheckAccessToken(ctx context.Context, v string) (auth.Principal, int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checks++
	if ctx.Err() != nil {
		// As oauth.Service does when its store read is cancelled.
		return auth.Principal{}, 0, fmt.Errorf("oauth: check access token: %w", ctx.Err())
	}
	if v == testToken {
		return testPrincipal, 7, nil
	}
	return auth.Principal{}, 0, mcpsdk.ErrRefused
}

func (c *fakeChecker) CheckKey(ctx context.Context, v string) (auth.Principal, int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checks++
	if ctx.Err() != nil {
		return auth.Principal{}, 0, fmt.Errorf("apikeys: check: %w", ctx.Err())
	}
	switch v {
	case testKey:
		return testPrincipal, 9, nil
	case faultyKey:
		return auth.Principal{}, 0, errors.New("apikeys: check: database is locked")
	}
	return auth.Principal{}, 0, mcpsdk.ErrRefused
}

func (c *fakeChecker) TouchConnection(ctx context.Context, id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.touchCtxErr = append(c.touchCtxErr, ctx.Err())
	c.connTouch = append(c.connTouch, id)
	c.recordFlushed()
}

func (c *fakeChecker) TouchKey(ctx context.Context, id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.touchCtxErr = append(c.touchCtxErr, ctx.Err())
	c.keyTouch = append(c.keyTouch, id)
	c.recordFlushed()
}

func (c *fakeChecker) recordFlushed() {
	if c.flushed != nil {
		c.touchedFlushed = append(c.touchedFlushed, c.flushed())
	}
}

func (c *fakeChecker) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.checks
}

// seen is what the next handler saw of one request.
type seen struct {
	header  http.Header
	body    []byte
	readErr error
	caller  mcpsdk.Caller
	hasCall bool
}

// harness is a Middleware around a recording next handler.
type harness struct {
	handler http.Handler
	checker *fakeChecker
	clock   *testClock
	logs    *syncBuffer
	// next, when set, replaces the default next handler's answer after
	// it recorded the request.
	next func(w http.ResponseWriter, r *http.Request)

	mu   sync.Mutex
	seen []seen
}

// syncBuffer is a bytes.Buffer safe for the logger and the test at once.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func newHarness(t *testing.T, opts func(*mcpsdk.MiddlewareOptions)) *harness {
	t.Helper()
	h := &harness{
		checker: &fakeChecker{},
		clock:   &testClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)},
		logs:    &syncBuffer{},
	}
	o := mcpsdk.MiddlewareOptions{
		PublicURL: testPublicURL,
		Checker:   h.checker,
		Limiter:   httpserver.NewRateLimiter(60, time.Minute, 10_000, h.clock),
		Logger:    slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if opts != nil {
		opts(&o)
	}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := seen{header: r.Header.Clone()}
		s.body, s.readErr = io.ReadAll(r.Body)
		s.caller, s.hasCall = mcpsdk.CallerFrom(r.Context())
		h.mu.Lock()
		h.seen = append(h.seen, s)
		h.mu.Unlock()
		if h.next != nil {
			h.next(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	h.handler = mcpsdk.Middleware(next, o)
	return h
}

func (h *harness) seenCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.seen)
}

func (h *harness) last(t *testing.T) seen {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.seen) == 0 {
		t.Fatal("next handler was not called")
	}
	return h.seen[len(h.seen)-1]
}

// do serves one request built by newRequest and returns the recorder.
func (h *harness) do(r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, r)
	return rec
}

// newRequest returns a POST /mcp with body and the given header lines.
func newRequest(body string, header ...string) *http.Request {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, testPublicURL+"/mcp", rd)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	return r
}

// envelope decodes the JSON error envelope of rec.
func envelope(t *testing.T, rec *httptest.ResponseRecorder) (string, string) {
	t.Helper()
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("body %q is not the error envelope: %v", rec.Body.String(), err)
	}
	return e.Error.Code, e.Error.Message
}

// checkNoCORS fails when h holds any Access-Control-* header.
func checkNoCORS(t *testing.T, h http.Header) {
	t.Helper()
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "access-control-") {
			t.Errorf("answer carries CORS header %s", k)
		}
	}
}

func TestMiddlewareOrigin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		origin []string
		want   int
	}{
		{name: "absent", want: http.StatusOK},
		{name: "equal", origin: []string{testPublicURL}, want: http.StatusOK},
		{name: "other", origin: []string{"https://evil.example.test"}, want: http.StatusForbidden},
		{name: "other port", origin: []string{testPublicURL + ":8443"}, want: http.StatusForbidden},
		{name: "trailing slash", origin: []string{testPublicURL + "/"}, want: http.StatusForbidden},
		{name: "http scheme", origin: []string{"http://ops.example.test"}, want: http.StatusForbidden},
		{name: "null", origin: []string{"null"}, want: http.StatusForbidden},
		{name: "empty", origin: []string{""}, want: http.StatusForbidden},
		{name: "repeated", origin: []string{testPublicURL, testPublicURL}, want: http.StatusForbidden},
		{name: "unparsable", origin: []string{"https://%zz"}, want: http.StatusForbidden},
		// "Exactly" is byte for byte: another case of the host is refused.
		{name: "upper-case host", origin: []string{"https://OPS.example.test"}, want: http.StatusForbidden},
		{name: "upper-case scheme", origin: []string{"HTTPS://ops.example.test"}, want: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, nil)
			r := newRequest(`{}`, "Authorization", "Bearer "+testToken)
			for _, o := range tt.origin {
				r.Header.Add("Origin", o)
			}
			rec := h.do(r)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.want, rec.Body)
			}
			if tt.want != http.StatusForbidden {
				return
			}
			if code, msg := envelope(t, rec); code != "forbidden" || msg != "origin not allowed" {
				t.Errorf("error = %q %q, want forbidden \"origin not allowed\"", code, msg)
			}
			if n := h.checker.calls(); n != 0 {
				t.Errorf("checker called %d times before the Origin refusal", n)
			}
			if rec.Header().Get("WWW-Authenticate") != "" {
				t.Error("403 carries WWW-Authenticate")
			}
			if h.seenCount() != 0 {
				t.Error("next handler ran after the Origin refusal")
			}
		})
	}
}

// TestMiddlewareUnauthenticatedIdentical checks that a missing credential,
// one of the wrong shape and a refused one get byte-equal answers, and that
// only the refused one reaches the checker.
func TestMiddlewareUnauthenticatedIdentical(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		header    []string
		wantCheck int
	}{
		{name: "missing"},
		{name: "wrong shape", header: []string{"Authorization", "Bearer " + testToken[:42]}},
		{name: "two sources", header: []string{"Authorization", "Bearer " + testToken, "X-Api-Key", testKey}},
		{name: "token as x-api-key", header: []string{"X-Api-Key", testToken}},
		{name: "basic", header: []string{"Authorization", "Basic " + testToken}},
		{name: "refused token", header: []string{"Authorization", "Bearer " + refusedToken}, wantCheck: 1},
		{name: "refused key", header: []string{"X-Api-Key", "oc_" + refusedToken}, wantCheck: 1},
	}
	var first *httptest.ResponseRecorder
	for _, tt := range tests {
		h := newHarness(t, nil)
		rec := h.do(newRequest(`{}`, tt.header...))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", tt.name, rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != wantChallenge {
			t.Errorf("%s: WWW-Authenticate = %q, want %q", tt.name, got, wantChallenge)
		}
		if code, _ := envelope(t, rec); code != "unauthenticated" {
			t.Errorf("%s: code = %q, want unauthenticated", tt.name, code)
		}
		if n := h.checker.calls(); n != tt.wantCheck {
			t.Errorf("%s: checker called %d times, want %d", tt.name, n, tt.wantCheck)
		}
		if h.seenCount() != 0 {
			t.Errorf("%s: next handler ran", tt.name)
		}
		if first == nil {
			first = rec
			continue
		}
		if !bytes.Equal(rec.Body.Bytes(), first.Body.Bytes()) {
			t.Errorf("%s: body %q differs from %q", tt.name, rec.Body, first.Body)
		}
		if fmt.Sprint(rec.Header()) != fmt.Sprint(first.Header()) {
			t.Errorf("%s: header %v differs from %v", tt.name, rec.Header(), first.Header())
		}
	}
}

// TestMiddlewareRateLimit checks the limit of ADR 0014 decision 4: missing
// and wrong-shape credentials and faults are not counted; the 61st refused
// credential in a minute answers 429 without WWW-Authenticate, while a
// valid credential still passes.
func TestMiddlewareRateLimit(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)
	for i := range 100 {
		for _, hdr := range [][]string{
			nil,
			{"Authorization", "Bearer " + testToken[:42]},
			{"X-Api-Key", faultyKey},
		} {
			rec := h.do(newRequest(`{}`, hdr...))
			if rec.Code == http.StatusTooManyRequests {
				t.Fatalf("request %d with %v counted against the limit", i, hdr)
			}
		}
	}
	for i := range 60 {
		if rec := h.do(newRequest(`{}`, "Authorization", "Bearer "+refusedToken)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("refusal %d: status = %d, want 401", i+1, rec.Code)
		}
	}

	rec := h.do(newRequest(`{}`, "Authorization", "Bearer "+refusedToken))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("61st refusal: status = %d, want 429", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "60" {
		t.Errorf("Retry-After = %q, want 60", got)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "" {
		t.Errorf("429 carries WWW-Authenticate %q", got)
	}
	if code, _ := envelope(t, rec); code != "too_many_requests" {
		t.Errorf("code = %q, want too_many_requests", code)
	}

	for _, hdr := range [][]string{{"Authorization", "Bearer " + testToken}, {"X-Api-Key", testKey}} {
		if rec := h.do(newRequest(`{}`, hdr...)); rec.Code != http.StatusOK {
			t.Errorf("valid %s past the limit: status = %d, want 200", hdr[0], rec.Code)
		}
	}
	// A missing credential past the limit still answers 401.
	if rec := h.do(newRequest(`{}`)); rec.Code != http.StatusUnauthorized {
		t.Errorf("missing credential past the limit: status = %d, want 401", rec.Code)
	}

	h.clock.Add(time.Minute)
	if rec := h.do(newRequest(`{}`, "Authorization", "Bearer "+refusedToken)); rec.Code != http.StatusUnauthorized {
		t.Errorf("refusal after the window: status = %d, want 401", rec.Code)
	}
}

// TestMiddlewareRateLimitPerClientIP checks that refusals count against
// httpserver.ClientIP with the trusted header.
func TestMiddlewareRateLimitPerClientIP(t *testing.T) {
	t.Parallel()

	h := newHarness(t, func(o *mcpsdk.MiddlewareOptions) { o.TrustedIPHeader = "CF-Connecting-IP" })
	refuse := func(ip string) int {
		r := newRequest(`{}`, "Authorization", "Bearer "+refusedToken, "CF-Connecting-IP", ip)
		return h.do(r).Code
	}
	for range 60 {
		refuse("198.51.100.1")
	}
	if got := refuse("198.51.100.1"); got != http.StatusTooManyRequests {
		t.Errorf("61st from one client = %d, want 429", got)
	}
	if got := refuse("198.51.100.2"); got != http.StatusUnauthorized {
		t.Errorf("first from another client = %d, want 401", got)
	}
}

func TestMiddlewareCheckerFault(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)
	rec := h.do(newRequest(`{}`, "X-Api-Key", faultyKey))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if code, msg := envelope(t, rec); code != "internal" || strings.Contains(msg, "database") {
		t.Errorf("error = %q %q, want internal with a fixed message", code, msg)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "" {
		t.Errorf("500 carries WWW-Authenticate %q", got)
	}
	if h.seenCount() != 0 {
		t.Error("next handler ran after a checker fault")
	}
	logs := h.logs.String()
	if !strings.Contains(logs, "database is locked") {
		t.Errorf("the fault is not logged: %s", logs)
	}
	if strings.Contains(logs, faultyKey) || strings.Contains(logs, synthetic('f')) {
		t.Errorf("the log holds the credential: %s", logs)
	}
}

// TestMiddlewareCancelledCheck checks that a check that fails because the
// request context is done (the client went away) is neither counted nor
// logged at error level, and that nothing is served or stamped.
func TestMiddlewareCancelledCheck(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 100 {
		for _, hdr := range [][]string{{"Authorization", "Bearer " + testToken}, {"X-Api-Key", testKey}} {
			rec := h.do(newRequest(`{}`, hdr...).WithContext(ctx))
			if rec.Code == http.StatusOK || rec.Code == http.StatusUnauthorized || rec.Code == http.StatusTooManyRequests {
				t.Fatalf("cancelled check answered %d", rec.Code)
			}
			if rec.Header().Get("WWW-Authenticate") != "" {
				t.Fatal("cancelled check carries WWW-Authenticate")
			}
		}
	}
	if h.seenCount() != 0 {
		t.Error("next handler ran after a cancelled check")
	}
	if rec := h.do(newRequest(`{}`, "Authorization", "Bearer "+refusedToken)); rec.Code != http.StatusUnauthorized {
		t.Errorf("first refusal after cancelled checks = %d, want 401 (cancelled checks counted)", rec.Code)
	}
	logs := h.logs.String()
	if strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("a cancelled check is logged at error level: %s", logs)
	}
	for _, v := range []string{testToken, testKey} {
		if strings.Contains(logs, v) {
			t.Errorf("the log holds the credential: %s", logs)
		}
	}
	h.checker.mu.Lock()
	defer h.checker.mu.Unlock()
	if len(h.checker.connTouch)+len(h.checker.keyTouch) != 0 {
		t.Error("a cancelled check was stamped")
	}
}

// TestMiddlewareForwardsCleanRequest checks that next sees no credential or
// cookie header, the caller in the context, and the body intact.
func TestMiddlewareForwardsCleanRequest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		header []string
		kind   mcpsdk.CredKind
		id     int64
	}{
		{name: "token", header: []string{"Authorization", "Bearer " + testToken}, kind: mcpsdk.CredToken, id: 7},
		{name: "key bearer", header: []string{"Authorization", "Bearer " + testKey}, kind: mcpsdk.CredKey, id: 9},
		{name: "key header", header: []string{"X-Api-Key", testKey}, kind: mcpsdk.CredKey, id: 9},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, nil)
			hdr := append([]string{"Cookie", "__Host-oc_session=" + synthetic('s'), "Mcp-Protocol-Version", "2025-06-18"}, tt.header...)
			r := newRequest(`{"jsonrpc":"2.0"}`, hdr...)
			rec := h.do(r)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body)
			}
			s := h.last(t)
			for _, k := range []string{"Authorization", "X-Api-Key", "Cookie"} {
				if v := s.header.Values(k); len(v) != 0 {
					t.Errorf("next sees %s", k)
				}
			}
			if s.header.Get("Mcp-Protocol-Version") != "2025-06-18" {
				t.Error("next lost an unrelated header")
			}
			if string(s.body) != `{"jsonrpc":"2.0"}` || s.readErr != nil {
				t.Errorf("next read %q, %v", s.body, s.readErr)
			}
			want := mcpsdk.Caller{Principal: testPrincipal, Kind: tt.kind, ID: tt.id}
			if !s.hasCall || s.caller != want {
				t.Errorf("caller = %+v (%v), want %+v", s.caller, s.hasCall, want)
			}
			if r.Header.Get("Cookie") == "" {
				t.Error("the caller's request was changed; the middleware must clone it")
			}
		})
	}
}

func TestMiddlewareBatchPeek(t *testing.T) {
	t.Parallel()

	long := "  \n\t{" + strings.Repeat("a", 50_000) + "}"
	tests := []struct {
		name     string
		body     string
		want     int
		wantCode string
	}{
		{name: "batch", body: `[{"jsonrpc":"2.0"}]`, want: http.StatusBadRequest, wantCode: "bad_request"},
		{name: "batch after blanks", body: " \r\n\t [{}]", want: http.StatusBadRequest, wantCode: "bad_request"},
		{name: "batch after many blanks", body: strings.Repeat(" ", 10_000) + "[", want: http.StatusBadRequest, wantCode: "bad_request"},
		{name: "object", body: `{"jsonrpc":"2.0"}`, want: http.StatusOK},
		{name: "object after blanks", body: " \n{\"a\":[1]}", want: http.StatusOK},
		{name: "long object", body: long, want: http.StatusOK},
		{name: "not json", body: "hello [", want: http.StatusOK},
		{name: "empty", body: "", want: http.StatusOK},
		{name: "only blanks", body: "   \n", want: http.StatusOK},
		{name: "64 KiB of blanks", body: strings.Repeat(" ", maxBody), want: http.StatusOK},
		{name: "over 64 KiB of blanks", body: strings.Repeat(" ", maxBody+1), want: http.StatusRequestEntityTooLarge, wantCode: "too_large"},
		{name: "much more blanks", body: strings.Repeat("\n", 4*maxBody), want: http.StatusRequestEntityTooLarge, wantCode: "too_large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, nil)
			rec := h.do(newRequest(tt.body, "Authorization", "Bearer "+testToken))
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d; body %.200s", rec.Code, tt.want, rec.Body)
			}
			if tt.wantCode != "" {
				if code, _ := envelope(t, rec); code != tt.wantCode {
					t.Errorf("code = %q, want %q", code, tt.wantCode)
				}
				if h.seenCount() != 0 {
					t.Error("next handler ran")
				}
				return
			}
			s := h.last(t)
			if s.readErr != nil || string(s.body) != tt.body {
				t.Errorf("next read %d bytes (%v), want the %d bytes sent", len(s.body), s.readErr, len(tt.body))
			}
		})
	}
}

// TestMiddlewareGetPasses checks that a GET with no body reaches next.
func TestMiddlewareGetPasses(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, testPublicURL+"/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+testToken)
	if rec := h.do(r); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if s := h.last(t); len(s.body) != 0 || s.readErr != nil {
		t.Errorf("next read %q, %v", s.body, s.readErr)
	}
}

// TestMiddlewareNoStore checks Cache-Control: no-store and the absence of
// CORS headers on answers of next and of the middleware.
func TestMiddlewareNoStore(t *testing.T) {
	t.Parallel()

	nexts := map[string]func(w http.ResponseWriter, r *http.Request){
		"write after no-cache": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			_, _ = io.WriteString(w, "{}")
		},
		"header after no-cache": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("access-control-expose-headers", "Mcp-Session-Id")
			w.WriteHeader(http.StatusAccepted)
		},
		"first flush": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cache-Control", "max-age=60")
			if err := http.NewResponseController(w).Flush(); err != nil {
				panic(err)
			}
		},
		"nothing": func(http.ResponseWriter, *http.Request) {},
	}
	for name, next := range nexts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, nil)
			h.next = next
			rec := h.do(newRequest(`{}`, "Authorization", "Bearer "+testToken))
			if got := rec.Result().Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			checkNoCORS(t, rec.Result().Header)
		})
	}

	refusals := map[string]*http.Request{
		"401":         newRequest(`{}`),
		"403":         newRequest(`{}`, "Origin", "null", "Authorization", "Bearer "+testToken),
		"500":         newRequest(`{}`, "X-Api-Key", faultyKey),
		"400 batch":   newRequest(`[]`, "Authorization", "Bearer "+testToken),
		"preflight":   preflight(),
		"413 blanks":  newRequest(strings.Repeat(" ", maxBody+1), "Authorization", "Bearer "+testToken),
		"cors origin": newRequest(`{}`, "Origin", "https://evil.example.test"),
	}
	for name, r := range refusals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, nil)
			rec := h.do(r)
			if rec.Code < 400 {
				t.Fatalf("status = %d, want a refusal", rec.Code)
			}
			if got := rec.Result().Header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			checkNoCORS(t, rec.Result().Header)
		})
	}
}

// preflight returns a CORS preflight request with no credential.
func preflight() *http.Request {
	r := newRequest("", "Origin", testPublicURL, "Access-Control-Request-Method", "POST")
	r.Method = http.MethodOptions
	return r
}

// TestMiddlewareTouchAfterFlush checks the stamp of ADR 0014 decision 5:
// once per accepted request, for the credential's kind, after the answer
// was flushed; never for a refusal.
func TestMiddlewareTouchAfterFlush(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		header   []string
		wantConn []int64
		wantKey  []int64
	}{
		{name: "token", header: []string{"Authorization", "Bearer " + testToken}, wantConn: []int64{7}},
		{name: "key", header: []string{"X-Api-Key", testKey}, wantKey: []int64{9}},
		{name: "refused", header: []string{"Authorization", "Bearer " + refusedToken}},
		{name: "missing"},
		{name: "fault", header: []string{"X-Api-Key", faultyKey}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t, nil)
			rec := httptest.NewRecorder()
			h.checker.flushed = func() bool { return rec.Flushed }
			h.handler.ServeHTTP(rec, newRequest(`{}`, tt.header...))

			c := h.checker
			c.mu.Lock()
			defer c.mu.Unlock()
			if fmt.Sprint(c.connTouch) != fmt.Sprint(tt.wantConn) || fmt.Sprint(c.keyTouch) != fmt.Sprint(tt.wantKey) {
				t.Errorf("touches: connections %v, keys %v; want %v, %v", c.connTouch, c.keyTouch, tt.wantConn, tt.wantKey)
			}
			for _, f := range c.touchedFlushed {
				if !f {
					t.Error("touched before the answer was flushed")
				}
			}
		})
	}
}

// TestMiddlewareTouchAfterBatchRefusal checks that a request refused by the
// batch peek is not stamped: the stamp follows the next handler only.
func TestMiddlewareTouchAfterBatchRefusal(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)
	h.do(newRequest(`[]`, "Authorization", "Bearer "+testToken))
	h.checker.mu.Lock()
	defer h.checker.mu.Unlock()
	if len(h.checker.connTouch) != 0 {
		t.Errorf("batch refusal stamped connection %v", h.checker.connTouch)
	}
}

// rawPost opens a connection to srv, sends a POST /mcp with the valid token,
// the declared length and the partial body, and returns the connection
// without sending the rest.
func rawPost(t *testing.T, srv *httptest.Server, length int, partial string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	req := fmt.Sprintf("POST /mcp HTTP/1.1\r\nHost: ops.example.test\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", testToken, length, partial)
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	return conn
}

func smallBodyWindow(o *mcpsdk.MiddlewareOptions) {
	o.BodyBase = 200 * time.Millisecond
	o.BodyMinRate = 1 << 30
}

// TestMiddlewareStallBeforeFirstByte checks that a body that stalls before
// its first byte answers the 400 envelope from the peek (ADR 0009 §2).
func TestMiddlewareStallBeforeFirstByte(t *testing.T) {
	t.Parallel()

	h := newHarness(t, smallBodyWindow)
	srv := httptest.NewServer(h.handler)
	t.Cleanup(srv.Close)

	for _, partial := range []string{"", "  \n"} {
		conn := rawPost(t, srv, 100, partial)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("partial %q: %v", partial, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("partial %q: status = %d, want 400; body %s", partial, resp.StatusCode, body)
		}
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		if err := json.Unmarshal(body, &e); err != nil || e.Error.Code != "bad_request" {
			t.Errorf("partial %q: body %s, want the bad_request envelope", partial, body)
		}
		if strings.Contains(string(body), "tcp") || strings.Contains(string(body), "timeout") {
			t.Errorf("partial %q: body %s holds a net error", partial, body)
		}
		if h.seenCount() != 0 {
			t.Errorf("partial %q: next handler ran", partial)
		}
	}
}

// TestMiddlewareStallAfterPeek checks that a body that stalls after its
// first non-blank byte reaches next with the fixed error, not a net error.
func TestMiddlewareStallAfterPeek(t *testing.T) {
	t.Parallel()

	h := newHarness(t, smallBodyWindow)
	h.next = func(w http.ResponseWriter, _ *http.Request) {
		s := h.last(t)
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", fmt.Sprint(s.readErr))
	}
	srv := httptest.NewServer(h.handler)
	t.Cleanup(srv.Close)

	conn := rawPost(t, srv, 100, ` {"jsonrpc"`)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	s := h.last(t)
	if s.readErr == nil {
		t.Fatal("next read the stalled body without an error")
	}
	if got := s.readErr.Error(); got != "body stopped arriving" {
		t.Errorf("next's read error = %q, want the fixed \"body stopped arriving\"", got)
	}
	if string(s.body) != ` {"jsonrpc"` {
		t.Errorf("next read %q, want the peeked bytes", s.body)
	}
	var tooLarge *http.MaxBytesError
	if errors.As(s.readErr, &tooLarge) {
		t.Error("a stall reads as MaxBytesError")
	}
}

// TestMiddlewareBodyBoundReachesNext checks that a body over 64 KiB whose
// first byte is not blank reaches next, which sees http.MaxBytesError
// unchanged, so the SDK can answer 413.
func TestMiddlewareBodyBoundReachesNext(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)
	h.do(newRequest("{"+strings.Repeat("a", maxBody), "Authorization", "Bearer "+testToken))
	s := h.last(t)
	var tooLarge *http.MaxBytesError
	if !errors.As(s.readErr, &tooLarge) {
		t.Errorf("next's read error = %v, want *http.MaxBytesError", s.readErr)
	}
	if len(s.body) != maxBody {
		t.Errorf("next read %d bytes, want %d", len(s.body), maxBody)
	}
}

func TestMiddlewarePanicsOnBadOptions(t *testing.T) {
	t.Parallel()

	good := func() mcpsdk.MiddlewareOptions {
		return mcpsdk.MiddlewareOptions{
			PublicURL: testPublicURL,
			Checker:   &fakeChecker{},
			Limiter:   httpserver.NewRateLimiter(60, time.Minute, 10_000, &testClock{}),
			Logger:    slog.New(slog.DiscardHandler),
		}
	}
	tests := map[string]func(*mcpsdk.MiddlewareOptions){
		"no public url":    func(o *mcpsdk.MiddlewareOptions) { o.PublicURL = "" },
		"path in url":      func(o *mcpsdk.MiddlewareOptions) { o.PublicURL = testPublicURL + "/x" },
		"no checker":       func(o *mcpsdk.MiddlewareOptions) { o.Checker = nil },
		"no limiter":       func(o *mcpsdk.MiddlewareOptions) { o.Limiter = nil },
		"no logger":        func(o *mcpsdk.MiddlewareOptions) { o.Logger = nil },
		"negative base":    func(o *mcpsdk.MiddlewareOptions) { o.BodyBase = -time.Second },
		"negative rate":    func(o *mcpsdk.MiddlewareOptions) { o.BodyMinRate = -1 },
		"relative url":     func(o *mcpsdk.MiddlewareOptions) { o.PublicURL = "ops.example.test" },
		"trailing slash":   func(o *mcpsdk.MiddlewareOptions) { o.PublicURL = testPublicURL + "/" },
		"query in url":     func(o *mcpsdk.MiddlewareOptions) { o.PublicURL = testPublicURL + "?a" },
		"user info in url": func(o *mcpsdk.MiddlewareOptions) { o.PublicURL = "https://u@ops.example.test" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			o := good()
			mutate(&o)
			defer func() {
				if recover() == nil {
					t.Error("Middleware did not panic")
				}
			}()
			mcpsdk.Middleware(http.NotFoundHandler(), o)
		})
	}
	// The good options do not panic.
	mcpsdk.Middleware(http.NotFoundHandler(), good())
}

// failingBody is a request body that fails the test when it is read: a
// refusal must be answered before any body byte is read.
type failingBody struct{ t *testing.T }

func (b failingBody) Read([]byte) (int, error) {
	b.t.Error("the body was read before the refusal")
	return 0, errors.New("failingBody: read")
}

func (failingBody) Close() error { return nil }

// TestMiddlewareRefusesBeforePeek checks the order of ADR 0014 decision 3:
// Origin and the credential are checked before the batch peek, so a batch
// or an oversized blank body from a client that may not call answers 403,
// the one 401 or 429, never 400 or 413, and no body byte is read first.
func TestMiddlewareRefusesBeforePeek(t *testing.T) {
	t.Parallel()

	ref := newHarness(t, nil).do(newRequest(`{}`))
	if ref.Code != http.StatusUnauthorized {
		t.Fatalf("reference status = %d, want 401", ref.Code)
	}
	same401 := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401; body %s", rec.Code, rec.Body)
		}
		if !bytes.Equal(rec.Body.Bytes(), ref.Body.Bytes()) || fmt.Sprint(rec.Header()) != fmt.Sprint(ref.Header()) {
			t.Errorf("401 = %v %q, want the one 401 %v %q", rec.Header(), rec.Body, ref.Header(), ref.Body)
		}
	}
	// oneRefusal is a limiter that lets one counted refusal through, so a
	// second one shows the first was counted.
	oneRefusal := func(o *mcpsdk.MiddlewareOptions) {
		o.Limiter = httpserver.NewRateLimiter(1, time.Minute, 10_000, &testClock{})
	}
	bodies := []struct {
		name string
		body func(t *testing.T) io.ReadCloser
	}{
		{"batch", func(*testing.T) io.ReadCloser { return io.NopCloser(strings.NewReader("[]")) }},
		{"blanks over 64 KiB", func(*testing.T) io.ReadCloser {
			return io.NopCloser(strings.NewReader(strings.Repeat(" ", maxBody+1)))
		}},
		{"unreadable", func(t *testing.T) io.ReadCloser { return failingBody{t: t} }},
	}
	for _, b := range bodies {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			request := func(header ...string) *http.Request {
				r := newRequest("", header...)
				r.Body = b.body(t)
				return r
			}

			h := newHarness(t, nil)
			same401(t, h.do(request()))
			if n := h.checker.calls(); n != 0 {
				t.Errorf("missing credential: checker called %d times", n)
			}

			h = newHarness(t, oneRefusal)
			same401(t, h.do(request("Authorization", "Bearer "+refusedToken)))
			rec := h.do(request("Authorization", "Bearer "+refusedToken))
			if rec.Code != http.StatusTooManyRequests {
				t.Errorf("second refusal: status = %d, want 429 (the first was not counted)", rec.Code)
			}

			h = newHarness(t, nil)
			rec = h.do(request("Authorization", "Bearer "+testToken, "Origin", "https://evil.example.test"))
			if rec.Code != http.StatusForbidden {
				t.Errorf("bad Origin: status = %d, want 403", rec.Code)
			}
			if h.seenCount() != 0 {
				t.Error("next handler ran")
			}
		})
	}
}

// TestMiddlewareIgnoresQuery checks that a credential is never read from
// the query string (ADR 0014 decision 4): a valid token and key there,
// with no header, answer the one 401 without a checker call.
func TestMiddlewareIgnoresQuery(t *testing.T) {
	t.Parallel()

	h := newHarness(t, nil)
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost,
		testPublicURL+"/mcp?access_token="+testToken+"&api_key="+testKey+"&x-api-key="+testKey+
			"&authorization=Bearer+"+testToken+"&token="+testToken+"&key="+testKey,
		strings.NewReader(`{}`))
	rec := h.do(r)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != wantChallenge {
		t.Errorf("status = %d, challenge %q; want the one 401", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	if n := h.checker.calls(); n != 0 {
		t.Errorf("checker called %d times", n)
	}
	if h.seenCount() != 0 {
		t.Error("next handler ran")
	}
}

// TestMiddlewareTouchOutlivesRequest checks that the stamp gets a context
// that is not done although the request's ended (ADR 0014 decision 5): the
// middleware detaches it, so a body timeout or a client gone does not stop
// the stamp.
func TestMiddlewareTouchOutlivesRequest(t *testing.T) {
	t.Parallel()

	for _, header := range [][]string{
		{"Authorization", "Bearer " + testToken},
		{"X-Api-Key", testKey},
	} {
		h := newHarness(t, nil)
		ctx, cancel := context.WithCancel(context.Background())
		h.next = func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"ok":true}`)
			cancel()
		}
		r := newRequest(`{}`, header...).WithContext(ctx)
		if rec := h.do(r); rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", header[0], rec.Code)
		}
		c := h.checker
		c.mu.Lock()
		if len(c.touchCtxErr) != 1 || c.touchCtxErr[0] != nil {
			t.Errorf("%s: touch context errors = %v, want one touch with a live context", header[0], c.touchCtxErr)
		}
		c.mu.Unlock()
	}
}
