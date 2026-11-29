package httpserver

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	return NewRouter(logging.New(&buf, slog.LevelDebug), rd, ui, nil), &buf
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
	for _, name := range []string{"/api", "/hooks", "/oauth"} {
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
	r.Handle("GET /api/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "pong")
	}))

	rec := serve(r, http.MethodGet, "/api/ping", nil)
	if rec.Code != http.StatusOK || body(t, rec) != "pong" {
		t.Errorf("GET /api/ping = %d %q, want 200 pong", rec.Code, body(t, rec))
	}
	if rec := serve(r, http.MethodGet, "/api/other", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET /api/other = %d, want 404", rec.Code)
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
	r := NewRouter(nil, nil, nil, api)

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

func TestAPIPanicIsJSON(t *testing.T) {
	t.Parallel()

	api := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })
	r := NewRouter(logging.New(io.Discard, slog.LevelDebug), nil, nil, api)

	rec := serve(r, http.MethodGet, "/api/x", nil)
	if rec.Code != http.StatusInternalServerError || body(t, rec) != internalBody {
		t.Errorf("GET /api/x = %d %q, want 500 %s", rec.Code, body(t, rec), internalBody)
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
	r.Handle("GET /api/panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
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
