package httpserver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

const (
	notFoundBody = `{"error":{"code":"not_found","message":"not found"}}`
	internalBody = `{"error":{"code":"internal","message":"internal error"}}`
	jsonType     = "application/json; charset=utf-8"
)

// newTestRouter returns a router whose logger writes JSON at debug level into
// the returned buffer. ready sets the initial readiness.
func newTestRouter(t *testing.T, ready bool, ui http.Handler) (*Router, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	rd := &Readiness{}
	rd.SetReady(ready)
	return NewRouter(logging.New(&buf, slog.LevelDebug), rd, ui, nil, nil), &buf
}

// serve sends one request through h and returns the recorded response.
func serve(h http.Handler, method, target string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// logLines parses every JSON line written to buf.
func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("log line is not JSON: %v: %q", err, sc.Text())
		}
		out = append(out, m)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan log: %v", err)
	}
	return out
}

// accessLines returns the access-log lines among lines.
func accessLines(lines []map[string]any) []map[string]any {
	var out []map[string]any
	for _, l := range lines {
		if l["msg"] == accessLogMessage {
			out = append(out, l)
		}
	}
	return out
}

// body reads the whole recorded body.
func body(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	b, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func TestRouteTable(t *testing.T) {
	t.Parallel()

	r, _ := newTestRouter(t, true, nil)
	tests := []struct {
		method, target string
		wantStatus     int
		wantType       string
		wantBody       string // exact, when not empty
		wantContains   string // substring, when not empty
		wantAllow      string
		wantCSP        string
	}{
		{method: http.MethodGet, target: "/healthz", wantStatus: 200, wantType: "text/plain; charset=utf-8", wantBody: "ok"},
		{method: http.MethodGet, target: "/api/nope", wantStatus: 404, wantType: jsonType, wantBody: notFoundBody},
		{method: http.MethodPost, target: "/api/x/y", wantStatus: 404, wantType: jsonType, wantBody: notFoundBody},
		{method: http.MethodGet, target: "/mcp", wantStatus: 404, wantType: jsonType, wantBody: notFoundBody},
		{method: http.MethodGet, target: "/oauth/authorize", wantStatus: 404, wantType: jsonType, wantBody: notFoundBody},
		{method: http.MethodGet, target: "/.well-known/x", wantStatus: 404, wantType: jsonType, wantBody: notFoundBody},
		{method: http.MethodPost, target: "/hooks/abc", wantStatus: 404, wantType: jsonType, wantBody: notFoundBody},
		{method: http.MethodGet, target: "/", wantStatus: 200, wantType: "text/html; charset=utf-8", wantContains: "<title>Ops Copilot</title>", wantCSP: "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"},
		{method: http.MethodGet, target: "/investigations/42", wantStatus: 200, wantType: "text/html; charset=utf-8", wantContains: "<title>Ops Copilot</title>"},
		{method: http.MethodGet, target: "/mcp/x", wantStatus: 200, wantType: "text/html; charset=utf-8", wantContains: "<title>Ops Copilot</title>"},
		{method: http.MethodHead, target: "/", wantStatus: 200},
		{method: http.MethodPost, target: "/", wantStatus: 405, wantAllow: "GET, HEAD"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			t.Parallel()

			rec := serve(r, tt.method, tt.target, nil)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.wantType != "" {
				if got := rec.Header().Get("Content-Type"); got != tt.wantType {
					t.Errorf("Content-Type = %q, want %q", got, tt.wantType)
				}
			}
			got := body(t, rec)
			if tt.wantBody != "" && got != tt.wantBody {
				t.Errorf("body = %q, want %q", got, tt.wantBody)
			}
			if tt.wantContains != "" && !strings.Contains(got, tt.wantContains) {
				t.Errorf("body %q does not contain %q", got, tt.wantContains)
			}
			if tt.wantAllow != "" {
				if allow := rec.Header().Get("Allow"); allow != tt.wantAllow {
					t.Errorf("Allow = %q, want %q", allow, tt.wantAllow)
				}
			}
			if tt.wantCSP != "" {
				if got := rec.Header().Get("Content-Security-Policy"); got != tt.wantCSP {
					t.Errorf("Content-Security-Policy = %q, want %q", got, tt.wantCSP)
				}
			}
			if tt.wantType == jsonType {
				if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
					t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
				}
			}
		})
	}
}

func TestBareNamesRedirect(t *testing.T) {
	t.Parallel()

	r, _ := newTestRouter(t, true, nil)
	// /hooks is not redirected: it gets the hook 404 (ADR 0012 §7), see
	// TestHookFallbackIdentical404.
	for _, name := range []string{"/api", "/oauth"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rec := serve(r, http.MethodGet, name, nil)
			if rec.Code != http.StatusTemporaryRedirect {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusTemporaryRedirect)
			}
			if got := rec.Header().Get("Location"); got != name+"/" {
				t.Errorf("Location = %q, want %q", got, name+"/")
			}
		})
	}
}

func TestHandleAfterConstructionWins(t *testing.T) {
	t.Parallel()

	r, _ := newTestRouter(t, true, nil)
	r.Handle("GET /oauth/google/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "pong")
	}))

	rec := serve(r, http.MethodGet, "/oauth/google/ping", nil)
	if rec.Code != http.StatusOK || body(t, rec) != "pong" {
		t.Errorf("GET /oauth/google/ping = %d %q, want 200 pong", rec.Code, body(t, rec))
	}
	if rec := serve(r, http.MethodGet, "/oauth/other", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET /oauth/other = %d, want 404", rec.Code)
	}
}

// handlePanic calls r.Handle(pattern) and returns what it panicked with, or
// nil when it returned normally.
func handlePanic(r *Router, pattern string) (v any) {
	defer func() { v = recover() }()
	r.Handle(pattern, http.NotFoundHandler())
	return nil
}

func TestHandleRefusesAPIPatterns(t *testing.T) {
	t.Parallel()

	// Every pattern that could take an /api path outside the guard
	// (ADR 0007 §6) is refused with a message naming the ADR.
	for _, pattern := range []string{
		"/api",
		"/api/",
		"/api/x",
		"GET /api/",
		"POST /api/x/y",
		"GET\t/api/x",
		"example.com/api/x",
		"GET example.com/api/",
		"/api/{id}",
		"/api/{rest...}",
		"/%61pi/x",
		"/{seg}/x",
		"example.com/{seg}/x",
		"/{rest...}",
	} {
		t.Run(pattern, func(t *testing.T) {
			t.Parallel()

			r, _ := newTestRouter(t, true, nil)
			v := handlePanic(r, pattern)
			msg, ok := v.(string)
			if !ok || !strings.Contains(msg, "ADR 0007 §6") {
				t.Errorf("Handle(%q) panicked with %v, want a message naming ADR 0007 §6", pattern, v)
			}
		})
	}

	// Patterns that only look alike, or live outside /api, still register.
	for _, pattern := range []string{"/oauth/x", "GET /oauth/google/start", "/apix", "GET /{$}", "example.com/oauth/x"} {
		t.Run("allowed "+pattern, func(t *testing.T) {
			t.Parallel()

			r, _ := newTestRouter(t, true, nil)
			if v := handlePanic(r, pattern); v != nil {
				t.Errorf("Handle(%q) panicked: %v", pattern, v)
			}
		})
	}
}

// Every answer the router makes itself under /api, /oauth and /.well-known
// carries Cache-Control: no-store (ADR 0007 §6, ADR 0037 decision 7).
func TestNoStore(t *testing.T) {
	t.Parallel()

	r, _ := newTestRouter(t, true, nil)
	mounted := NewRouter(nil, nil, nil, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "api")
	}), nil)

	tests := []struct {
		name, target string
		router       *Router
		wantStatus   int
		wantNoStore  bool
	}{
		{"bare /api redirect", "/api", r, http.StatusTemporaryRedirect, true},
		{"path-cleaning redirect", "/api//x", r, http.StatusTemporaryRedirect, true},
		{"dot-segment redirect", "/api/./x", r, http.StatusTemporaryRedirect, true},
		{"nil-api JSON 404", "/api/x", r, http.StatusNotFound, true},
		{"mounted api", "/api/x", mounted, http.StatusOK, true},
		{"mounted bare /api redirect", "/api", mounted, http.StatusTemporaryRedirect, true},
		{"redirect out of /api", "/api/../x", r, http.StatusTemporaryRedirect, false},
		{"bare /oauth redirect", "/oauth", r, http.StatusTemporaryRedirect, true},
		{"oauth path-cleaning redirect", "/oauth//token", r, http.StatusTemporaryRedirect, true},
		{"oauth JSON 404", "/oauth/x", r, http.StatusNotFound, true},
		{"redirect out of /oauth", "/oauth/../x", r, http.StatusTemporaryRedirect, false},
		{"bare /.well-known redirect", "/.well-known", r, http.StatusTemporaryRedirect, true},
		{"well-known dot-segment redirect", "/.well-known/./x", r, http.StatusTemporaryRedirect, true},
		{"well-known JSON 404", "/.well-known/x", r, http.StatusNotFound, true},
		// The mux routes on the escaped path, so these stay under the prefix.
		{"escaped slash under /oauth", "/oauth/..%2fx", r, http.StatusNotFound, true},
		{"escaped dots under /oauth", "/oauth/%2e%2e/x", r, http.StatusNotFound, true},
		{"escaped dots redirect", "/oauth/%2e%2e//x", r, http.StatusTemporaryRedirect, true},
		{"escaped dots under /.well-known", "/.well-known/%2e%2e/x", r, http.StatusNotFound, true},
		{"escaped dots under /api", "/api/%2e%2e/x", r, http.StatusNotFound, true},
		{"escaped letter in the prefix", "/%6fauth/x", r, http.StatusNotFound, true},
		{"escaped slash after oauth", "/oauth%2fx", r, http.StatusOK, false},
		{"escaped slash before oauth", "/x/..%2foauth/x", r, http.StatusOK, false},
		{"UI", "/", r, http.StatusOK, false},
		{"UI look-alike", "/apix", r, http.StatusOK, false},
		{"oauth look-alike", "/oauthx", r, http.StatusOK, false},
		{"well-known look-alike", "/.well-knownx", r, http.StatusOK, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := serve(tt.router, http.MethodGet, tt.target, nil)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			got := rec.Header().Get("Cache-Control")
			if tt.wantNoStore && got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if !tt.wantNoStore && got == "no-store" {
				t.Errorf("Cache-Control = no-store on a path outside /api, /oauth and /.well-known")
			}
		})
	}

	// The mux does not clean the path of a CONNECT request.
	for _, tt := range []struct {
		target      string
		wantStatus  int
		wantNoStore bool
	}{
		{"/oauth/../x", http.StatusNotFound, true},
		{"/a/../oauth/x", http.StatusMethodNotAllowed, false},
	} {
		t.Run("CONNECT "+tt.target, func(t *testing.T) {
			t.Parallel()

			rec := serve(r, http.MethodConnect, tt.target, nil)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if got := rec.Header().Get("Cache-Control") == "no-store"; got != tt.wantNoStore {
				t.Errorf("no-store = %v, want %v", got, tt.wantNoStore)
			}
		})
	}
}

func TestAPIHandlerMounted(t *testing.T) {
	t.Parallel()

	// The handler reports the path it saw in a header, so the test can check
	// the router passes it through unchanged (no prefix stripping).
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Path", r.URL.Path)
		_, _ = io.WriteString(w, "api")
	})
	r := NewRouter(nil, nil, nil, api, nil)

	tests := []struct {
		method, target string
	}{
		{http.MethodGet, "/api/x"},
		{http.MethodPost, "/api/x/y"},
		{http.MethodGet, "/api/"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			t.Parallel()

			rec := serve(r, tt.method, tt.target, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			h := rec.Header()
			if got := body(t, rec); got != "api" {
				t.Errorf("body = %q, want %q", got, "api")
			}
			if got := h.Get("X-Seen-Path"); got != tt.target {
				t.Errorf("path seen by api = %q, want %q", got, tt.target)
			}
			if got := h.Get("Content-Security-Policy"); got != contentSecurityPolicy {
				t.Errorf("Content-Security-Policy = %q, want %q", got, contentSecurityPolicy)
			}
			if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := h.Get("Referrer-Policy"); got != "same-origin" {
				t.Errorf("Referrer-Policy = %q, want same-origin", got)
			}
			if h.Get(requestIDHeader) == "" {
				t.Errorf("%s is empty", requestIDHeader)
			}
		})
	}

	// The bare name still redirects to the mounted prefix.
	rec := serve(r, http.MethodGet, "/api", nil)
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/api/" {
		t.Errorf("GET /api = %d Location %q, want 307 /api/", rec.Code, rec.Header().Get("Location"))
	}
	// The other machine prefixes keep their JSON 404.
	rec = serve(r, http.MethodGet, "/oauth/x", nil)
	if rec.Code != http.StatusNotFound || body(t, rec) != notFoundBody {
		t.Errorf("GET /oauth/x = %d %q, want 404 %s", rec.Code, body(t, rec), notFoundBody)
	}
	// A UI path never reaches the api handler.
	rec = serve(r, http.MethodGet, "/apix", nil)
	if body(t, rec) == "api" {
		t.Errorf("GET /apix reached the api handler")
	}
}

func TestRouterMCPHandler(t *testing.T) {
	t.Parallel()

	// The stub reports the path it saw, so the test can check the router
	// passes the exact path through.
	mcp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Seen-Path", r.URL.Path)
		_, _ = io.WriteString(w, "mcp")
	})
	mounted := NewRouter(logging.New(io.Discard, slog.LevelDebug), nil, nil, nil, mcp)
	unmounted := NewRouter(logging.New(io.Discard, slog.LevelDebug), nil, nil, nil, nil)

	// A non-nil handler serves the exact path /mcp for every method
	// (ADR 0014 decision 2), OPTIONS included, so the handler alone decides
	// that /mcp sends no CORS header.
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodOptions} {
		t.Run("mounted "+method+" /mcp", func(t *testing.T) {
			t.Parallel()

			rec := serve(mounted, method, "/mcp", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if got := body(t, rec); got != "mcp" {
				t.Errorf("body = %q, want %q", got, "mcp")
			}
			if got := rec.Header().Get("X-Seen-Path"); got != "/mcp" {
				t.Errorf("path seen by mcp = %q, want /mcp", got)
			}
		})
	}

	// Paths under /mcp/ never reach the handler: they answer exactly as they
	// do without one.
	for _, tt := range []struct{ method, target string }{
		{http.MethodGet, "/mcp/x"},
		{http.MethodPost, "/mcp/x"},
		{http.MethodGet, "/mcp/"},
	} {
		t.Run("mounted "+tt.method+" "+tt.target, func(t *testing.T) {
			t.Parallel()

			rec := serve(mounted, tt.method, tt.target, nil)
			want := serve(unmounted, tt.method, tt.target, nil)
			got, wantBody := body(t, rec), body(t, want)
			if got == "mcp" || rec.Header().Get("X-Seen-Path") != "" {
				t.Fatalf("%s %s reached the mcp handler", tt.method, tt.target)
			}
			if rec.Code != want.Code || got != wantBody {
				t.Errorf("%s %s = %d %q, want %d %q (as without a handler)", tt.method, tt.target, rec.Code, got, want.Code, wantBody)
			}
		})
	}

	// With nil, /mcp keeps the JSON 404 for every method.
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		t.Run("nil "+method+" /mcp", func(t *testing.T) {
			t.Parallel()

			rec := serve(unmounted, method, "/mcp", nil)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != jsonType {
				t.Errorf("Content-Type = %q, want %q", got, jsonType)
			}
			if got := body(t, rec); got != notFoundBody {
				t.Errorf("body = %q, want %q", got, notFoundBody)
			}
		})
	}

	// A panic in the mounted handler answers the JSON 500, as on /api.
	t.Run("mounted panic is JSON", func(t *testing.T) {
		t.Parallel()

		boom := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
		r := NewRouter(logging.New(io.Discard, slog.LevelDebug), nil, nil, nil, boom)
		rec := serve(r, http.MethodPost, "/mcp", nil)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != jsonType {
			t.Errorf("Content-Type = %q, want %q", got, jsonType)
		}
		if got := body(t, rec); got != internalBody {
			t.Errorf("body = %q, want %q", got, internalBody)
		}
	})
}

func TestHandleRefusesMCPPatterns(t *testing.T) {
	t.Parallel()

	// Every pattern whose cleaned path is /mcp is refused, whatever the
	// method or host, so nothing serves /mcp outside the handler given to
	// NewRouter (ADR 0014 decision 2).
	for _, pattern := range []string{
		"/mcp",
		"/mcp/",
		"GET /mcp",
		"POST /mcp",
		"OPTIONS /mcp",
		"DELETE\t/mcp",
		"example.com/mcp",
		"POST example.com/mcp",
		"/%6dcp",
		"/x/../mcp",
		"//mcp",
	} {
		t.Run(pattern, func(t *testing.T) {
			t.Parallel()

			r, _ := newTestRouter(t, true, nil)
			v := handlePanic(r, pattern)
			msg, ok := v.(string)
			if !ok || !strings.Contains(msg, "ADR 0014 decision 2") {
				t.Errorf("Handle(%q) panicked with %v, want a message naming ADR 0014 decision 2", pattern, v)
			}
		})
	}

	// Paths under /mcp/ and look-alikes still register: they belong to the UI
	// or to no route, never to the mcp handler.
	for _, pattern := range []string{"/mcp/x", "GET /mcp/{id}", "/mcpx", "/MCP", "POST /oauth/mcp"} {
		t.Run("allowed "+pattern, func(t *testing.T) {
			t.Parallel()

			r, _ := newTestRouter(t, true, nil)
			if v := handlePanic(r, pattern); v != nil {
				t.Errorf("Handle(%q) panicked: %v", pattern, v)
			}
		})
	}
}

func TestAPIPanicIsJSON(t *testing.T) {
	t.Parallel()

	api := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	r := NewRouter(logging.New(io.Discard, slog.LevelDebug), nil, nil, api, nil)

	rec := serve(r, http.MethodGet, "/api/x", nil)
	if rec.Code != http.StatusInternalServerError || body(t, rec) != internalBody {
		t.Errorf("GET /api/x = %d %q, want 500 %s", rec.Code, body(t, rec), internalBody)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestWriteJSONError(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Length", "99")
	WriteJSONError(rec, http.StatusForbidden, "csrf", "bad token")
	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != jsonType {
		t.Errorf("Content-Type = %q, want %q", got, jsonType)
	}
	if got := rec.Header().Get("Content-Length"); got != "" {
		t.Errorf("Content-Length = %q, want it removed", got)
	}
	if got, want := body(t, rec), `{"error":{"code":"csrf","message":"bad token"}}`; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestCustomUIHandler(t *testing.T) {
	t.Parallel()

	ui := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "spa")
	})
	r, _ := newTestRouter(t, true, ui)

	tests := []struct {
		method, target string
		wantStatus     int
		wantBody       string
	}{
		{http.MethodGet, "/", 200, "spa"},
		{http.MethodGet, "/investigations/42", 200, "spa"},
		{http.MethodPost, "/", 405, ""},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			t.Parallel()

			rec := serve(r, tt.method, tt.target, nil)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.wantBody != "" && body(t, rec) != tt.wantBody {
				t.Errorf("body = %q, want %q", body(t, rec), tt.wantBody)
			}
			if tt.wantStatus == 405 && rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("Allow = %q, want %q", rec.Header().Get("Allow"), "GET, HEAD")
			}
		})
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	t.Parallel()

	// ADR 0002 §6, verbatim: guards the constant against edits.
	const wantCSP = "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
	if contentSecurityPolicy != wantCSP {
		t.Fatalf("contentSecurityPolicy = %q, want %q", contentSecurityPolicy, wantCSP)
	}

	r, _ := newTestRouter(t, true, nil)
	r.mux.Handle("GET /api/panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	// A UI path, so recoverPanic answers its text 500.
	r.Handle("GET /ui-panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	notReady, _ := newTestRouter(t, false, nil)
	spa := newSPARouter()

	tests := []struct {
		name, method, target string
		router               *Router
		wantStatus           int
		wantTypePrefix       string // Content-Type prefix, when not empty
	}{
		{"placeholder UI", http.MethodGet, "/", r, http.StatusOK, ""},
		{"healthz", http.MethodGet, "/healthz", r, http.StatusOK, ""},
		{"healthz not ready", http.MethodGet, "/healthz", notReady, http.StatusServiceUnavailable, ""},
		{"JSON 404", http.MethodGet, "/api/x", r, http.StatusNotFound, ""},
		{"mcp JSON 404", http.MethodGet, "/mcp", r, http.StatusNotFound, ""},
		{"UI 405", http.MethodPost, "/", r, http.StatusMethodNotAllowed, ""},
		{"recovered panic", http.MethodGet, "/api/panic", r, http.StatusInternalServerError, ""},
		{"recovered UI panic", http.MethodGet, "/ui-panic", r, http.StatusInternalServerError, "text/plain"},
		{"clean-path redirect", http.MethodGet, "/a/../b", r, http.StatusTemporaryRedirect, ""},
		{"SPA deep link", http.MethodGet, "/investigations/1", spa, http.StatusOK, ""},
		{"SPA asset", http.MethodGet, "/assets/index-AbC123.js", spa, http.StatusOK, ""},
		{"SPA missing asset", http.MethodGet, "/assets/gone-1.js", spa, http.StatusNotFound, ""},
		{"SPA assets dir", http.MethodGet, "/assets/", spa, http.StatusNotFound, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := serve(tt.router, tt.method, tt.target, nil)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			h := rec.Header()
			if tt.wantTypePrefix != "" && !strings.HasPrefix(h.Get("Content-Type"), tt.wantTypePrefix) {
				t.Errorf("Content-Type = %q, want prefix %q", h.Get("Content-Type"), tt.wantTypePrefix)
			}
			if got := h.Get("Content-Security-Policy"); got != contentSecurityPolicy {
				t.Errorf("Content-Security-Policy = %q, want %q", got, contentSecurityPolicy)
			}
			if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := h.Get("Referrer-Policy"); got != "same-origin" {
				t.Errorf("Referrer-Policy = %q, want same-origin", got)
			}
		})
	}
}

func TestHooksGateLetsCleanRoutesThrough(t *testing.T) {
	t.Parallel()

	r, _ := newTestRouter(t, true, nil)
	served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })
	r.Handle(HookPatternNewRelic, served)
	r.Handle(HookPatternAzure, served)
	for _, target := range []string{"/hooks/azure/T-_k", "/hooks/newrelic/" + hookToken, "/hooks/azure/" + hookToken + "?a=b"} {
		if rec := serve(r, http.MethodPost, target, nil); rec.Code != http.StatusAccepted {
			t.Errorf("POST %s = %d, want 202 from the route", target, rec.Code)
		}
	}
}

func TestHookPatternsAcceptedByGate(t *testing.T) {
	t.Parallel()

	// Every hook route's own path, with a token, passes isCleanHookPath, and
	// isHookRoute knows every pattern.
	for _, pattern := range []string{HookPatternNewRelic, HookPatternAzure} {
		p := strings.Replace(strings.TrimPrefix(pattern, "POST "), "{token}", hookToken, 1)
		if !isCleanHookPath(p) {
			t.Errorf("isCleanHookPath(%q) = false for route %q", p, pattern)
		}
		if !isHookRoute(pattern) {
			t.Errorf("isHookRoute(%q) = false", pattern)
		}
	}
	if len(hookSources) != 2 {
		t.Errorf("hookSources has %d entries, want 2 (one per HookPattern)", len(hookSources))
	}
}

func TestWriteHookNotFound(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Length", "99")
	WriteHookNotFound(rec)

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
	if got := body(t, rec); got != notFoundBody {
		t.Errorf("body = %q, want %q", got, notFoundBody)
	}
	want := map[string]string{
		"Content-Type":   jsonType,
		"Connection":     "close",
		"Cache-Control":  "no-store",
		"Content-Length": "",
	}
	for k, v := range want {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

// readFlag is a request body that records whether it was read.
type readFlag struct{ read bool }

func (f *readFlag) Read([]byte) (int, error) {
	f.read = true
	return 0, io.EOF
}

// hookResponse is the part of a response that must not differ between the
// ways a hook request is refused (ADR 0012 §7).
type hookResponse struct {
	status                                      int
	body, contentType, connection, cacheControl string
}

func TestHookFallbackIdentical404(t *testing.T) {
	t.Parallel()

	// The monitoring adapter refuses an unknown token on its own route with
	// WriteHookNotFound; every other way must answer exactly the same.
	r, _ := newTestRouter(t, true, nil)
	refuse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { WriteHookNotFound(w) })
	r.Handle(HookPatternNewRelic, refuse)
	r.Handle(HookPatternAzure, refuse)
	bare, _ := newTestRouter(t, true, nil)

	want := hookResponse{
		status:       http.StatusNotFound,
		body:         notFoundBody,
		contentType:  jsonType,
		connection:   "close",
		cacheControl: "no-store",
	}
	tests := []struct {
		name, method, target string
		router               *Router
	}{
		{"refused by the route", http.MethodPost, "/hooks/azure/" + hookToken, r},
		{"GET newrelic", http.MethodGet, "/hooks/newrelic/" + hookToken, r},
		{"HEAD newrelic", http.MethodHead, "/hooks/newrelic/" + hookToken, r},
		{"GET azure", http.MethodGet, "/hooks/azure/" + hookToken, r},
		{"HEAD azure", http.MethodHead, "/hooks/azure/" + hookToken, r},
		{"PUT azure", http.MethodPut, "/hooks/azure/" + hookToken, r},
		{"unknown source", http.MethodPost, "/hooks/foo/x", r},
		{"extra segment", http.MethodPost, "/hooks/azure/x/y", r},
		{"no token", http.MethodPost, "/hooks/azure/", r},
		{"hooks root", http.MethodPost, "/hooks/", r},
		{"bare hooks", http.MethodGet, "/hooks", r},
		{"bare hooks POST", http.MethodPost, "/hooks", r},
		{"double slash", http.MethodPost, "/hooks/azure//" + hookToken, r},
		{"dot segment", http.MethodPost, "/hooks/azure/./" + hookToken, r},
		{"dot-dot segment", http.MethodPost, "/hooks/x/../azure/" + hookToken, r},
		{"leading double slash", http.MethodPost, "//hooks/azure/" + hookToken, r},
		{"trailing slash", http.MethodPost, "/hooks/azure/" + hookToken + "/", r},
		{"escaped slash in token", http.MethodPost, "/hooks/azure/a%2Fb", r},
		{"escaped dot-dot token", http.MethodPost, "/hooks/azure/%2E%2E", r},
		{"escaped hooks segment", http.MethodPost, "/hooks%2Fazure%2F" + hookToken, r},
		// The mux cleans the escaped path, so these reach /hooks only in its
		// view, not in the decoded path's.
		{"escaped slash then dot-dot POST", http.MethodPost, "/a%2Fb/../hooks/azure/" + hookToken, r},
		{"escaped slash then dot-dot GET", http.MethodGet, "/a%2Fb/../hooks/azure/" + hookToken, r},
		{"escaped slash then bare hooks", http.MethodGet, "/a%2Fb/../hooks", r},
		{"escaped slash then escaped hooks", http.MethodPost, "/a%2Fb/../%68ooks/azure/T", r},
		{"no hook routes", http.MethodPost, "/hooks/azure/" + hookToken, bare},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			flag := &readFlag{}
			req := httptest.NewRequest(tt.method, tt.target, flag)
			rec := httptest.NewRecorder()
			tt.router.ServeHTTP(rec, req)

			h := rec.Header()
			got := hookResponse{
				status:       rec.Code,
				body:         body(t, rec),
				contentType:  h.Get("Content-Type"),
				connection:   h.Get("Connection"),
				cacheControl: h.Get("Cache-Control"),
			}
			if got != want {
				t.Errorf("response = %+v, want %+v", got, want)
			}
			if flag.read {
				t.Error("the request body was read")
			}
		})
	}
}

func TestHookFallbackClosesConnection(t *testing.T) {
	t.Parallel()

	r, _ := newTestRouter(t, true, nil)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/hooks/foo/x", strings.NewReader(`{"a":1}`))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
	if !resp.Close {
		t.Error("response does not close the connection")
	}
}

func TestHookNotFoundStalledBodyClosesConnection(t *testing.T) {
	t.Parallel()

	// net/http drains up to 256 KiB of an unread body after the handler,
	// whatever Connection header the response has, so a client that
	// declares a body and never sends it must not hold the connection (ADR
	// 0012 §7).
	r, _ := newTestRouter(t, true, nil)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	tests := []struct{ name, method, target string }{
		{"gate, GET", http.MethodGet, "/hooks/azure/x"},
		{"gate, dot segment", http.MethodPost, "/hooks/azure/./x"},
		{"fallback, no hook routes", http.MethodPost, "/hooks/azure/" + hookToken},
		{"fallback, unknown source", http.MethodPost, "/hooks/foo/x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer func() { _ = conn.Close() }()
			if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatalf("set deadline: %v", err)
			}
			if _, err := fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: ops.example.test\r\n"+
				"Content-Length: 1000\r\n\r\n", tt.method, tt.target); err != nil {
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
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("status = %d, want 404", resp.StatusCode)
			}
			if _, err := br.ReadByte(); !errors.Is(err, io.EOF) {
				t.Errorf("the server did not close the connection after the 404: %v", err)
			}
		})
	}
}
