package httpserver

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestRequestIDHeader(t *testing.T) {
	t.Parallel()

	r, _ := newTestRouter(t, true, nil)

	first := serve(r, http.MethodGet, "/healthz", http.Header{"X-Request-Id": {"abc"}})
	id1 := first.Header().Get("X-Request-Id")
	if !requestIDPattern.MatchString(id1) {
		t.Fatalf("X-Request-Id = %q, want 32 lowercase hex characters", id1)
	}
	if id1 == "abc" {
		t.Fatal("incoming X-Request-Id was echoed")
	}

	second := serve(r, http.MethodGet, "/healthz", nil)
	if id2 := second.Header().Get("X-Request-Id"); id2 == id1 {
		t.Errorf("two requests got the same id %q", id1)
	}
}

func TestRequestIDInContext(t *testing.T) {
	t.Parallel()

	r, buf := newTestRouter(t, true, nil)
	var seen string
	r.mux.Handle("GET /api/ctx", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		seen = logging.RequestID(req.Context())
		logging.FromContext(req.Context()).Info("x")
		w.WriteHeader(http.StatusNoContent)
	}))

	rec := serve(r, http.MethodGet, "/api/ctx", nil)
	id := rec.Header().Get("X-Request-Id")
	if seen != id {
		t.Errorf("logging.RequestID(ctx) = %q, want header value %q", seen, id)
	}

	var found bool
	for _, l := range logLines(t, buf) {
		if l["msg"] == "x" {
			found = true
			if l["request_id"] != id {
				t.Errorf("handler log request_id = %v, want %q", l["request_id"], id)
			}
		}
	}
	if !found {
		t.Error("no log line written by the handler")
	}
}

func TestAccessLogFields(t *testing.T) {
	t.Parallel()

	r, buf := newTestRouter(t, true, nil)
	rec := serve(r, http.MethodGet, "/api/nope", nil)

	lines := accessLines(logLines(t, buf))
	if len(lines) != 1 {
		t.Fatalf("got %d access-log lines, want 1: %v", len(lines), lines)
	}
	l := lines[0]
	for _, k := range []string{"method", "route", "path", "status", "bytes", "duration_ms", "request_id"} {
		if _, ok := l[k]; !ok {
			t.Errorf("access log has no %q field: %v", k, l)
		}
	}
	checks := map[string]any{
		"level":      "INFO",
		"method":     "GET",
		"route":      "/api/",
		"path":       "/api/nope",
		"status":     float64(404),
		"bytes":      float64(len(notFoundBody)),
		"request_id": rec.Header().Get("X-Request-Id"),
	}
	for k, want := range checks {
		if l[k] != want {
			t.Errorf("%s = %v, want %v", k, l[k], want)
		}
	}
}

func TestAccessLogLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		ready     bool
		target    string
		wantLevel string
	}{
		{name: "healthz ok", ready: true, target: "/healthz", wantLevel: "DEBUG"},
		{name: "healthz not ready", ready: false, target: "/healthz", wantLevel: "INFO"},
		{name: "api not found", ready: true, target: "/api/nope", wantLevel: "INFO"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, buf := newTestRouter(t, tt.ready, nil)
			serve(r, http.MethodGet, tt.target, nil)
			lines := accessLines(logLines(t, buf))
			if len(lines) != 1 {
				t.Fatalf("got %d access-log lines, want 1", len(lines))
			}
			if lines[0]["level"] != tt.wantLevel {
				t.Errorf("level = %v, want %s", lines[0]["level"], tt.wantLevel)
			}
		})
	}
}

// TestAccessLogLevelOfPolledRoutes: only a 200 from exactly GET /api/status
// or GET /api/dashboard is a debug line; every other answer, and every other
// route, is an info line (ADR 0031 decision 2).
func TestAccessLogLevelOfPolledRoutes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		method, target string
		// guarded is the status the guard answers with before the route is
		// matched; 0 lets the request through.
		guarded int
		// status is what the route answers; 0 writes nothing.
		status     int
		wantStatus int
		wantRoute  string
		wantLevel  string
	}{
		{"status ok", "GET", "/api/status", 0, 200, 200, "GET /api/status", "DEBUG"},
		{"dashboard ok", "GET", "/api/dashboard", 0, 200, 200, "GET /api/dashboard", "DEBUG"},
		{"status without a written header", "GET", "/api/status", 0, 0, 200, "GET /api/status", "DEBUG"},
		{"status head", "HEAD", "/api/status", 0, 200, 200, "GET /api/status", "DEBUG"},
		{"status unauthenticated", "GET", "/api/status", 401, 200, 401, "/api/", "INFO"},
		{"dashboard unauthenticated", "GET", "/api/dashboard", 401, 200, 401, "/api/", "INFO"},
		{"status refused by the route", "GET", "/api/status?x=1", 0, 400, 400, "GET /api/status", "INFO"},
		{"status failed", "GET", "/api/status", 0, 500, 500, "GET /api/status", "INFO"},
		{"dashboard failed", "GET", "/api/dashboard", 0, 500, 500, "GET /api/dashboard", "INFO"},
		{"another success", "GET", "/api/dashboard", 0, 204, 204, "GET /api/dashboard", "INFO"},
		{"below status", "GET", "/api/status/x", 0, 200, 404, "/api/", "INFO"},
		{"below dashboard", "GET", "/api/dashboard/x", 0, 200, 404, "/api/", "INFO"},
		{"another method", "POST", "/api/status", 0, 200, 200, "POST /api/status", "INFO"},
		{"a wider pattern", "GET", "/api/wide/status", 0, 200, 200, "GET /api/wide/{rest...}", "INFO"},
		{"another route", "GET", "/api/me", 0, 200, 200, "GET /api/me", "INFO"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			answer := func(w http.ResponseWriter, _ *http.Request) {
				if tt.status != 0 {
					w.WriteHeader(tt.status)
				}
			}
			mux := http.NewServeMux()
			for _, p := range []string{
				"GET /api/status", "GET /api/dashboard", "POST /api/status", "GET /api/wide/{rest...}", "GET /api/me",
			} {
				mux.HandleFunc(p, answer)
			}
			mux.HandleFunc("/api/", notFound)
			api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.guarded != 0 {
					w.WriteHeader(tt.guarded)
					return
				}
				mux.ServeHTTP(w, r)
			})
			var buf bytes.Buffer
			r := NewRouter(logging.New(&buf, slog.LevelDebug), nil, nil, api, nil)
			serve(r, tt.method, tt.target, nil)

			lines := accessLines(logLines(t, &buf))
			if len(lines) != 1 {
				t.Fatalf("got %d access-log lines, want 1: %v", len(lines), lines)
			}
			l := lines[0]
			if l["level"] != tt.wantLevel || l["status"] != float64(tt.wantStatus) || l["route"] != tt.wantRoute {
				t.Errorf("access line = %v, want %s with status %d and route %q", l, tt.wantLevel, tt.wantStatus, tt.wantRoute)
			}
		})
	}
}

// TestAccessLogLevelOfAbortedPolls: a 200 that a panic cut off is an info
// line on the polled routes too.
func TestAccessLogLevelOfAbortedPolls(t *testing.T) {
	t.Parallel()

	for _, pattern := range []string{"GET /healthz", "GET /api/status", "GET /api/dashboard"} {
		t.Run(pattern, func(t *testing.T) {
			t.Parallel()

			mux := http.NewServeMux()
			mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				panic(http.ErrAbortHandler)
			})
			var buf bytes.Buffer
			// accessLog alone: the router owns /healthz.
			h := requestID(logging.New(&buf, slog.LevelDebug), accessLog(mux))
			func() {
				defer func() { _ = recover() }()
				serve(h, http.MethodGet, strings.TrimPrefix(pattern, "GET "), nil)
			}()

			lines := accessLines(logLines(t, &buf))
			if len(lines) != 1 {
				t.Fatalf("got %d access-log lines, want 1: %v", len(lines), lines)
			}
			l := lines[0]
			if l["level"] != "INFO" || l["status"] != float64(200) || l["route"] != pattern || l["aborted"] != true {
				t.Errorf("access line = %v, want INFO with status 200, route %q and aborted", l, pattern)
			}
		})
	}
}

func TestAccessLogRedactsHooks(t *testing.T) {
	t.Parallel()

	tests := []struct{ method, target string }{
		{http.MethodPost, "/hooks/secret-token"},
		{http.MethodPost, "//hooks/secret-token"},
		{http.MethodPost, "/hooks/../hooks/secret-token"},
		{http.MethodPost, "/hooks/secret-token/../../x"},
		{http.MethodGet, "/hooks"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			t.Parallel()

			r, buf := newTestRouter(t, true, nil)
			serve(r, tt.method, tt.target, nil)

			if strings.Contains(buf.String(), "secret-token") {
				t.Errorf("log contains the hook token: %s", buf.String())
			}
			lines := accessLines(logLines(t, buf))
			if len(lines) != 1 {
				t.Fatalf("got %d access-log lines, want 1", len(lines))
			}
			if lines[0]["path"] != "/hooks/[redacted]" {
				t.Errorf("path = %v, want /hooks/[redacted]", lines[0]["path"])
			}
		})
	}
}

func TestAccessLogPathCleanedAndCut(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, target string
		check        func(t *testing.T, got string)
	}{
		{
			name:   "cleaned",
			target: "/a/./b/../c",
			check: func(t *testing.T, got string) {
				t.Helper()
				if got != "/a/c" {
					t.Errorf("path = %q, want /a/c", got)
				}
			},
		},
		{
			name:   "long",
			target: "/" + strings.Repeat("a", 4999),
			check: func(t *testing.T, got string) {
				t.Helper()
				if len(got) == 0 || len(got) > maxLoggedPath {
					t.Errorf("logged path has %d bytes, want 1..%d", len(got), maxLoggedPath)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, buf := newTestRouter(t, true, nil)
			serve(r, http.MethodGet, tt.target, nil)
			lines := accessLines(logLines(t, buf))
			if len(lines) != 1 {
				t.Fatalf("got %d access-log lines, want 1", len(lines))
			}
			got, _ := lines[0]["path"].(string)
			tt.check(t, got)
		})
	}
}

func TestLogPath(t *testing.T) {
	t.Parallel()

	// long is one percent-encoded run in the target, so it is masked (the
	// accepted cost of ADR 0013 §8); dotted has no run, so it is cut.
	long := "/" + strings.Repeat("é", 1000)      // 2001 bytes
	dotted := "/ab" + strings.Repeat("é.", 1000) // 3003 bytes
	// cutPrefix puts the token across maxLoggedPath: a cut before the mask
	// would log its first 23 characters.
	cutPrefix := "/" + strings.Repeat("a/", 500) // 1001 bytes
	tests := []struct {
		raw, pattern string
		want         string
	}{
		{"/hooks/abc", "/hooks/", redactedHooksPath},
		{"/hooks", "", redactedHooksPath},
		{"//hooks/abc", "", redactedHooksPath},
		{"/hooks/abc/../../x", "", redactedHooksPath},
		{"/api/hooks/x", "/api/", redactedHooksPath},
		{"/hooksx/abc", "/", "/hooksx/abc"},
		{"/api/webhooks", "GET /api/webhooks", "/api/webhooks"},
		{"/docs/git-hooks", "/", "/docs/git-hooks"},
		// ADR 0012 §9: raw is decoded once by net/http, so a whitespace,
		// quote, '?' or '#' in it would end the process logger's redaction
		// before the token; a hooks word in any case or encoding is enough.
		{"/HOOKS/azure/ tok", "/", redactedHooksPath},
		{"/Hooks/azure/\ttok", "/", redactedHooksPath},
		{"/%68ooks/azure/ tok", "/", redactedHooksPath},
		{"/%2568ooks/azure/#tok", "/", redactedHooksPath},
		{"/hooks /azure/tok", "/", redactedHooksPath},
		{"/hooks?/azure/tok", "/", redactedHooksPath},
		{"/x\"hooks\"/azure/tok", "/", redactedHooksPath},
		{"/x/%" + strings.Repeat("25", 9) + "68ooks/azure/tok", "/", redactedHooksPath},
		// ADR 0012 §9: the source is kept only when the route pattern is one
		// of the two hook routes.
		{"/hooks/newrelic/abc", HookPatternNewRelic, "/hooks/newrelic/[redacted]"},
		{"/hooks/azure/abc", HookPatternAzure, "/hooks/azure/[redacted]"},
		{"/hooks/azure/abc", "/hooks/", redactedHooksPath},
		{"/hooks/newrelic/abc", "", redactedHooksPath},
		{"/hooks/azure/abc", "POST /hooks/azure/{x}", redactedHooksPath},
		{"/hooks/azure/abc", "GET /hooks/azure/{token}", redactedHooksPath},
		// ADR 0013 §8: in every other path, every run of 43 or more
		// base64url characters (a token's length), anywhere in the path
		// after the same decoding, is written as "[redacted]".
		{"/hooks./azure/" + hookToken, "/", "/hooks./azure/[redacted]"},
		{"/hook/azure/" + hookToken, "/", "/hook/azure/[redacted]"},
		{"/webhooks/azure/" + hookToken, "/", "/webhooks/azure/[redacted]"},
		{"/api/webhooks/azure/" + hookToken, "/api/", "/api/webhooks/azure/[redacted]"},
		{"/hook/azure/" + hookToken + "/", "/", "/hook/azure/[redacted]"},
		{"/hook/azure/" + hookToken + ".", "/", "/hook/azure/[redacted]."},
		// Sent as %22<token>%22: the run is caught in the target, where '%'
		// is a run character, so the escapes go with the token.
		{"/hook/azure/\"" + hookToken + "\"", "/", "/hook/azure/[redacted]"},
		{"/hook/azure" + hookToken, "/", "/hook/[redacted]"},
		{"/hook/azure/" + hookToken + "x", "/", "/hook/azure/[redacted]"},
		{"/hook/azure/%5A" + hookToken[1:], "/", "/hook/azure/[redacted]"},
		// Sent as /hook%252Fazure%252F<token>: one run in the target.
		{"/hook%2Fazure%2F" + hookToken, "/", "/[redacted]"},
		// A stray '%' before a token that starts with hex digits: the run
		// is masked before decoding could eat part of it.
		{"/hook/azure/%" + hexHookToken, "/", "/hook/azure/[redacted]"},
		{"/hook/azure/%2" + hexHookToken, "/", "/hook/azure/[redacted]"},
		{"/webhooks/azure/%25" + hexHookToken, "/", "/webhooks/azure/[redacted]"},
		{"/hook/azure/" + hookToken[:42], "/", "/hook/azure/" + hookToken[:42]},
		{"/hook/azure/" + hookToken[:42] + ".", "/", "/hook/azure/" + hookToken[:42] + "."},
		// The mask runs before the cut, so the cut never leaves a shorter
		// run of a token.
		{cutPrefix + hookToken, "/", cutPrefix + "[redacted]"},
		{"", "/", "/"},
		{"/a//b/", "/", "/a/b"},
		{long, "/", "/[redacted]"},
		{dotted, "/", dotted[:1023]}, // cut on a rune boundary: 3 + 340*3 bytes
	}
	for _, tt := range tests {
		t.Run(tt.raw+" "+tt.pattern, func(t *testing.T) {
			t.Parallel()

			// The target a client would send for this path.
			target := (&url.URL{Path: tt.raw}).EscapedPath()
			if got := logPath(target, tt.raw, tt.pattern); got != tt.want {
				t.Errorf("logPath(%q, %q, %q) = %q, want %q", target, tt.raw, tt.pattern, got, tt.want)
			}
		})
	}
}

// TestLogPathRawTarget checks stage 0 of ADR 0013 §8: runs of 43 or more
// base64url characters are looked for in the request target as received,
// before net/http's own decode. A bare '%' before a token whose first
// characters are hex digits is decoded by net/http into one byte, leaving
// only 41 or 42 of its characters in the path; the raw target still holds the
// whole run.
func TestLogPathRawTarget(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, target, raw, want string
	}{
		{"bare percent", "/hook/azure/%" + hexHookToken, "/hook/azure/\xab" + hexHookToken[2:], "/hook/azure/[redacted]"},
		{"bare percent 2", "/hook/azure/%2" + hexHookToken, "/hook/azure/*" + hexHookToken[1:], "/hook/azure/[redacted]"},
		{"bare percent under webhooks", "/webhooks/azure/%" + hexHookToken + "/x",
			"/webhooks/azure/\xab" + hexHookToken[2:] + "/x", "/webhooks/azure/[redacted]/x"},
		{"run in the target, more escapes after", "/hook//azure/%" + hexHookToken + "/%2541",
			"/hook//azure/\xab" + hexHookToken[2:] + "/%41", "/hook/azure/[redacted]/A"},
		{"no run in the target", "/a/%41b", "/a/Ab", "/a/Ab"},
		{"run with an escape in the target", "/x/" + hookToken[:21] + "%41" + hookToken[22:],
			"/x/" + hookToken[:21] + "A" + hookToken[22:], "/x/[redacted]"},
		// '%' counts as a run character in the target (ADR 0013 §8): a stray
		// '%' that net/http decodes with the token's own hex digits shortens
		// every decoded run below 43, and the decoded byte that is logged
		// would give the eaten digits back.
		{"stray percent, escaped token character", "/x/%" + hexHookToken[:2] + escByte(hexHookToken[2]) + hexHookToken[3:], "", "/x/[redacted]"},
		{"stray percent 2, escaped token character", "/x/%2" + hexHookToken[:2] + escByte(hexHookToken[2]) + hexHookToken[3:], "", "/x/[redacted]"},
		{"stray percent inside the token", "/x/" + hexHookToken[:20] + "%" + hexHookToken[20:], "", "/x/[redacted]"},
		{"stray percent, decoded byte joins the run", "/x/" + hexHookToken[:6] + "%" + hexHookToken[6:8] + escByte(hexHookToken[8]) + hexHookToken[9:], "", "/x/[redacted]"},
		{"stray percent, decoded byte joins the run unescaped", "/x/" + hexHookToken[:6] + "%" + hexHookToken[6:], "", "/x/[redacted]"},
		// The accepted cost: a long percent-encoded name is masked.
		{"percent-encoded Vietnamese slug", "/docs/" + url.PathEscape(viSlug), "", "/docs/[redacted]"},
		// Paths with no run of 43 log as before.
		{"42 characters", "/x/" + hookToken[:42], "", "/x/" + hookToken[:42]},
		{"root", "/", "", "/"},
		{"projects", "/projects", "", "/projects"},
		{"api webhooks", "/api/webhooks/azure", "", "/api/webhooks/azure"},
		{"short escapes", "/a%20b/c%2Fd", "", "/a b/c/d"},
		{"encoded e acute", "/caf%C3%A9", "", "/caf\u00e9"},
		{"dots and slashes", "/x/../y//z/", "", "/y/z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			raw := tt.raw
			if raw == "" {
				// The path net/http decodes from the target.
				u, err := url.ParseRequestURI(tt.target)
				if err != nil {
					t.Fatalf("parse %q: %v", tt.target, err)
				}
				raw = u.Path
			}
			got := logPath(tt.target, raw, "/")
			if got != tt.want {
				t.Errorf("logPath(%q, %q) = %q, want %q", tt.target, raw, got, tt.want)
			}
			if strings.Contains(tt.want, redactedMark) {
				for i := 0; i+12 <= len(hexHookToken); i++ {
					if strings.Contains(got, hexHookToken[i:i+12]) || strings.Contains(got, hookToken[i:i+12]) {
						t.Errorf("logPath(%q) = %q keeps a piece of the token at offset %d", tt.target, got, i)
						break
					}
				}
			}
		})
	}
}

// TestRequestTargetPath checks where stage 0 of ADR 0013 §8 is read from:
// the path part of the request target as received, the path after the
// authority for an absolute-form target, and the escaped path when the target
// is empty or has no path to read.
func TestRequestTargetPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, requestURI, want string
	}{
		{"origin form", "/hook/azure/%" + hexHookToken + "?q=1", "/hook/azure/%" + hexHookToken},
		{"no query", "/a/b", "/a/b"},
		{"absolute form", "http://example.test/hook/azure/%" + hexHookToken + "?q=" + hexHookToken,
			"/hook/azure/%" + hexHookToken},
		{"absolute form without a path", "http://example.test?q=1", ""},
		{"empty falls back", "", "/a/%25b"},
		{"asterisk falls back", "*", "/a/%25b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := httptest.NewRequest(http.MethodGet, "/a/%25b", nil)
			r.RequestURI = tt.requestURI
			if got := requestTargetPath(r); got != tt.want {
				t.Errorf("requestTargetPath(RequestURI %q) = %q, want %q", tt.requestURI, got, tt.want)
			}
		})
	}

	// Targets that are neither origin-form nor "scheme://" form, read by
	// net/http itself. Their path holds a byte that is not a valid path
	// encoding, so r.URL.EscapedPath() would re-encode the decoded path and
	// lose the escapes as sent: stage 0 must still see them.
	parsed := []struct {
		name, method, target, want string
		// noRequestURI clears RequestURI after parsing.
		noRequestURI bool
	}{
		{"scheme without slashes", http.MethodGet, "foo:/{/a%41", "/{/a%41", false},
		{"connect authority with a path", http.MethodConnect, "h:1/{/a%41", "/{/a%41", false},
		{"scheme slashes inside the path", http.MethodGet, "foo:/a://b/{/c%41", "/a://b/{/c%41", false},
		{"stray percent before a token", http.MethodGet, "foo:/{/x/" + hexHookToken[:6] + "%" + hexHookToken[6:],
			"/{/x/" + hexHookToken[:6] + "%" + hexHookToken[6:], false},
		{"empty request URI", http.MethodGet, "foo:/{/a%41", "/{/a%41", true},
	}
	for _, tt := range parsed {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			raw := tt.method + " " + tt.target + " HTTP/1.1\r\nHost: example.test\r\n\r\n"
			r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(raw)))
			if err != nil {
				t.Fatalf("read %s %s: %v", tt.method, tt.target, err)
			}
			if tt.noRequestURI {
				r.RequestURI = ""
			}
			if got := requestTargetPath(r); got != tt.want {
				t.Errorf("requestTargetPath(%s %s) = %q, want %q", tt.method, tt.target, got, tt.want)
			}
		})
	}
}

// TestAccessLogMasksRawTargetRun sends a bare '%' before a hex-leading
// token through the access log: the line must not hold the token's tail
// (ADR 0013 §8).
func TestAccessLogMasksRawTargetRun(t *testing.T) {
	t.Parallel()

	r, buf := newTestRouter(t, true, nil)
	serve(r, http.MethodGet, "/hook/azure/%"+hexHookToken, nil)
	lines := accessLines(logLines(t, buf))
	if len(lines) != 1 {
		t.Fatalf("got %d access-log lines, want 1", len(lines))
	}
	if got, _ := lines[0]["path"].(string); got != "/hook/azure/[redacted]" {
		t.Errorf("path = %q, want %q", got, "/hook/azure/[redacted]")
	}
	if strings.Contains(buf.String(), hexHookToken[2:18]) {
		t.Errorf("the log holds part of the token: %s", buf.String())
	}
}

// TestAccessLogRedactsHooksBeforeTerminators sends hook paths in another case
// or encoding with an escaped whitespace, quote, '?' or '#' before the token,
// which net/http decodes into the path: the access log must write
// "/hooks/[redacted]", never the token after the terminator (ADR 0012 §9).
func TestAccessLogRedactsHooksBeforeTerminators(t *testing.T) {
	t.Parallel()

	prefixes := []string{
		"/HOOKS/azure/", "/Hooks/newrelic/", "/%2568ooks/azure/", "/%252568ooks/azure/",
		"/hooks%20/azure/", "/hooks%3F/azure/", "/x%23hooks%22/azure/", "/hooks/azure/",
	}
	for _, prefix := range prefixes {
		for _, esc := range []string{"%20", "%09", "%22", "%3F", "%23"} {
			for _, method := range []string{http.MethodPost, http.MethodGet} {
				target := prefix + esc + hookToken
				t.Run(method+" "+target, func(t *testing.T) {
					t.Parallel()

					r, buf := newHookRouter(t)
					serve(r, method, target, nil)

					if strings.Contains(buf.String(), hookToken[:16]) || strings.Contains(buf.String(), hookToken[27:]) {
						t.Errorf("log contains the hook token: %s", buf.String())
					}
					lines := accessLines(logLines(t, buf))
					if len(lines) != 1 {
						t.Fatalf("got %d access-log lines, want 1", len(lines))
					}
					// A POST whose escaped path is clean reaches the hook
					// route, which refuses the token; the source is then kept.
					want := redactedHooksPath
					if lines[0]["route"] == HookPatternAzure {
						want = "/hooks/azure/" + redactedMark
					}
					if lines[0]["path"] != want {
						t.Errorf("path = %v (route %v), want %s", lines[0]["path"], lines[0]["route"], want)
					}
				})
			}
		}
	}
}

// hookToken is a synthetic webhook token: 43 base64url characters.
const hookToken = "Zm9vYmFyLXN5bnRoZXRpYy10b2tlbi1mb3ItdGVzdHM" //nolint:gosec // G101: synthetic test value, not a credential

// hexHookToken is a synthetic webhook token whose first characters are hex
// digits, so a stray '%' before it decodes as an escape.
const hexHookToken = "ab12cd34EXAMPLEhexLEADINGwebhookTOKEN000000" //nolint:gosec // G101: synthetic test value, not a credential

// viSlug is a 15-character Vietnamese name: percent-encoded it is one run of
// 54 characters.
const viSlug = "\u0111\u01b0\u1eddng-ph\u1ed1-c\u1ed5-h\u00e0"

// escByte returns the percent-escape of c, such as "%31" for '1'.
func escByte(c byte) string {
	return fmt.Sprintf("%%%02X", c)
}

// newHookRouter returns a test router with both hook routes registered, as
// the monitoring adapter does, answering 503 like an accepted request.
func newHookRouter(t *testing.T) (*Router, *bytes.Buffer) {
	t.Helper()
	r, buf := newTestRouter(t, true, nil)
	accepted := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.Header().Set("Connection", "close")
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	r.Handle(HookPatternNewRelic, accepted)
	r.Handle(HookPatternAzure, accepted)
	return r, buf
}

func TestAccessLogHookRoutes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		method, target string
		wantRoute      string
		wantPath       string
	}{
		{http.MethodPost, "/hooks/newrelic/" + hookToken, HookPatternNewRelic, "/hooks/newrelic/[redacted]"},
		{http.MethodPost, "/hooks/azure/" + hookToken, HookPatternAzure, "/hooks/azure/[redacted]"},
		{http.MethodPost, "/hooks/azure/" + hookToken + "?x=1", HookPatternAzure, "/hooks/azure/[redacted]"},
		// Everything else is refused by the hooks gate before the mux, so no
		// route is set (ADR 0012 §7, §9).
		{http.MethodPost, "/hooks/azure/" + url.PathEscape(hookToken+"/x"), "", redactedHooksPath},
		{http.MethodGet, "/hooks/azure/" + hookToken, "", redactedHooksPath},
		{http.MethodHead, "/hooks/newrelic/" + hookToken, "", redactedHooksPath},
		{http.MethodPost, "/hooks/foo/" + hookToken, "", redactedHooksPath},
		{http.MethodPost, "/hooks/AZURE/" + hookToken, "", redactedHooksPath},
		{http.MethodPost, "/hooks/azure/" + hookToken + "/y", "", redactedHooksPath},
		{http.MethodPost, "/hooks/azure/" + hookToken + "/", "", redactedHooksPath},
		{http.MethodPost, "/hooks/azure//" + hookToken, "", redactedHooksPath},
		{http.MethodPost, "/hooks/azure/./" + hookToken, "", redactedHooksPath},
		{http.MethodPost, "/hooks/x/../azure/" + hookToken, "", redactedHooksPath},
		{http.MethodPost, "//hooks/azure/" + hookToken, "", redactedHooksPath},
		{http.MethodPost, "/hooks%2Fazure%2F" + hookToken, "", redactedHooksPath},
		{http.MethodPost, "/a%2Fb/../hooks/azure/" + hookToken, "", redactedHooksPath},
		{http.MethodGet, "/a%2Fb/../hooks/azure/" + hookToken, "", redactedHooksPath},
		{http.MethodGet, "/a%2Fb/../hooks", "", redactedHooksPath},
		{http.MethodPost, "/a%2Fb/../%68ooks/azure/" + hookToken, "", redactedHooksPath},
		{http.MethodPost, "/hooks/azure/T-_k", HookPatternAzure, "/hooks/azure/[redacted]"},
		{http.MethodPost, "/hooks/azure/", "", redactedHooksPath},
		{http.MethodPost, "/hooks/" + hookToken, "", redactedHooksPath},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			t.Parallel()

			// The router logs through logging.New, so this checks the access
			// log and the redactor of ADR 0012 §9 together.
			r, buf := newHookRouter(t)
			serve(r, tt.method, tt.target, nil)

			if strings.Contains(buf.String(), hookToken) {
				t.Errorf("log contains the hook token: %s", buf.String())
			}
			lines := accessLines(logLines(t, buf))
			if len(lines) != 1 {
				t.Fatalf("got %d access-log lines, want 1", len(lines))
			}
			if lines[0]["route"] != tt.wantRoute {
				t.Errorf("route = %v, want %s", lines[0]["route"], tt.wantRoute)
			}
			if lines[0]["path"] != tt.wantPath {
				t.Errorf("path = %v, want %s", lines[0]["path"], tt.wantPath)
			}
		})
	}
}

func TestRecoverWritesInternalError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, target string
		wantType     string
		wantBody     string
	}{
		{name: "api", target: "/api/boom", wantType: jsonType, wantBody: internalBody},
		{name: "ui", target: "/boom", wantType: "text/plain; charset=utf-8", wantBody: "internal error\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, buf := newTestRouter(t, true, nil)
			r.mux.Handle("GET "+tt.target, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				panic("kaboom-" + tt.name)
			}))

			rec := serve(r, http.MethodGet, tt.target, nil)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != tt.wantType {
				t.Errorf("Content-Type = %q, want %q", got, tt.wantType)
			}
			if got := body(t, rec); got != tt.wantBody {
				t.Errorf("body = %q, want %q", got, tt.wantBody)
			}

			lines := logLines(t, buf)
			var errLine map[string]any
			for _, l := range lines {
				if l["level"] == "ERROR" {
					errLine = l
				}
			}
			if errLine == nil {
				t.Fatal("no ERROR line for the panic")
			}
			if errLine["panic"] != "kaboom-"+tt.name {
				t.Errorf("panic = %v, want %q", errLine["panic"], "kaboom-"+tt.name)
			}
			acc := accessLines(lines)
			if len(acc) != 1 || acc[0]["status"] != float64(500) {
				t.Errorf("access log = %v, want one line with status 500", acc)
			}
			if len(acc) == 1 && acc[0]["aborted"] != nil {
				t.Errorf("aborted = %v, want absent for a recovered panic", acc[0]["aborted"])
			}

			if rec := serve(r, http.MethodGet, "/healthz", nil); rec.Code != http.StatusOK {
				t.Errorf("GET /healthz after panic = %d, want 200", rec.Code)
			}
		})
	}
}

// countingRecorder counts WriteHeader calls that reach the recorder.
type countingRecorder struct {
	*httptest.ResponseRecorder
	writeHeaders int
}

func (c *countingRecorder) WriteHeader(code int) {
	c.writeHeaders++
	c.ResponseRecorder.WriteHeader(code)
}

// serveExpectAbort sends one request through h and fails unless ServeHTTP
// panics with http.ErrAbortHandler.
func serveExpectAbort(t *testing.T, h http.Handler, w http.ResponseWriter, target string) {
	t.Helper()
	defer func() {
		v := recover()
		err, ok := v.(error)
		if !ok || !errors.Is(err, http.ErrAbortHandler) {
			t.Errorf("recovered %v, want http.ErrAbortHandler", v)
		}
	}()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	t.Error("ServeHTTP returned normally, want an http.ErrAbortHandler panic")
}

func TestRecoverAfterResponseStarted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		handler          http.HandlerFunc
		wantBody         string
		wantWriteHeaders int // calls made by the handler itself
	}{
		{
			name: "partial write",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "partial")
				panic("late")
			},
			wantBody:         "partial",
			wantWriteHeaders: 1,
		},
		{
			name: "flushed",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.(http.Flusher).Flush()
				panic("late")
			},
			wantBody:         "",
			wantWriteHeaders: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, buf := newTestRouter(t, true, nil)
			r.mux.Handle("GET /api/late", tt.handler)

			rec := &countingRecorder{ResponseRecorder: httptest.NewRecorder()}
			serveExpectAbort(t, r, rec, "/api/late")
			if rec.Code != http.StatusOK {
				t.Errorf("status = %d, want 200", rec.Code)
			}
			if got := rec.Body.String(); got != tt.wantBody {
				t.Errorf("body = %q, want %q", got, tt.wantBody)
			}
			if rec.writeHeaders != tt.wantWriteHeaders {
				t.Errorf("WriteHeader calls = %d, want %d (no second WriteHeader)", rec.writeHeaders, tt.wantWriteHeaders)
			}
			lines := logLines(t, buf)
			var sawError bool
			for _, l := range lines {
				sawError = sawError || (l["level"] == "ERROR" && l["panic"] == "late")
			}
			if !sawError {
				t.Error("no ERROR line for the panic")
			}
			acc := accessLines(lines)
			if len(acc) != 1 || acc[0]["status"] != float64(200) || acc[0]["aborted"] != true {
				t.Errorf("access log = %v, want one line with status 200 and aborted true", acc)
			}

			if rec := serve(r, http.MethodGet, "/healthz", nil); rec.Code != http.StatusOK {
				t.Errorf("GET /healthz after abort = %d, want 200", rec.Code)
			}
		})
	}
}

func TestRecoverInvalidWriteHeaderCode(t *testing.T) {
	t.Parallel()

	r, buf := newTestRouter(t, true, nil)
	r.mux.Handle("GET /api/zero", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(0)
	}))

	rec := serve(r, http.MethodGet, "/api/zero", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := body(t, rec); got != internalBody {
		t.Errorf("body = %q, want %q", got, internalBody)
	}
	acc := accessLines(logLines(t, buf))
	if len(acc) != 1 || acc[0]["status"] != float64(500) {
		t.Errorf("access log = %v, want one line with status 500", acc)
	}
}

func TestRecoverDropsContentHeaders(t *testing.T) {
	t.Parallel()

	r, _ := newTestRouter(t, true, nil)
	r.mux.Handle("GET /api/cached", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "public, max-age=3600")
		h.Set("ETag", `"v1"`)
		h.Set("Last-Modified", "Mon, 02 Jan 2026 03:04:05 GMT")
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Length", "99")
		panic("boom")
	}))

	rec := serve(r, http.MethodGet, "/api/cached", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	for _, k := range []string{"ETag", "Last-Modified", "Content-Encoding", "Content-Length"} {
		if got := rec.Header().Get(k); got != "" {
			t.Errorf("%s = %q, want it removed", k, got)
		}
	}
	if got := body(t, rec); got != internalBody {
		t.Errorf("body = %q, want %q", got, internalBody)
	}
}

func TestRecoverRepanicsAbortHandler(t *testing.T) {
	t.Parallel()

	r, buf := newTestRouter(t, true, nil)
	r.mux.Handle("GET /api/abort", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))

	serveExpectAbort(t, r, httptest.NewRecorder(), "/api/abort")

	lines := logLines(t, buf)
	for _, l := range lines {
		if l["level"] == "ERROR" {
			t.Errorf("unexpected ERROR line: %v", l)
		}
	}
	// Nothing was written before the abort, so no status was sent: 0, not 200.
	if acc := accessLines(lines); len(acc) != 1 || acc[0]["status"] != float64(0) || acc[0]["aborted"] != true {
		t.Errorf("access log = %v, want one line with status 0 and aborted true", acc)
	}

	if rec := serve(r, http.MethodGet, "/healthz", nil); rec.Code != http.StatusOK {
		t.Errorf("GET /healthz after abort = %d, want 200", rec.Code)
	}
}

func TestHandlerWithoutWriteLoggedAs200(t *testing.T) {
	t.Parallel()

	r, buf := newTestRouter(t, true, nil)
	r.mux.Handle("GET /api/silent", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	rec := serve(r, http.MethodGet, "/api/silent", nil)
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	acc := accessLines(logLines(t, buf))
	if len(acc) != 1 || acc[0]["status"] != float64(200) || acc[0]["bytes"] != float64(0) {
		t.Errorf("access log = %v, want one line with status 200 and 0 bytes", acc)
	}
}

func TestFlushThroughWrapper(t *testing.T) {
	t.Parallel()

	r, _ := newTestRouter(t, true, nil)
	r.mux.Handle("GET /api/flush", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "chunk")
		w.(http.Flusher).Flush()
	}))

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/flush", nil))
	if !rec.Flushed {
		t.Error("recorder was not flushed")
	}
	if rec.Body.String() != "chunk" {
		t.Errorf("body = %q, want chunk", rec.Body.String())
	}
}

func TestResponseWriterStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		do         func(w http.ResponseWriter)
		wantStatus int
		wantBytes  int64
		wantHeader bool
	}{
		{name: "nothing", do: func(http.ResponseWriter) {}, wantStatus: 0, wantHeader: false},
		{name: "write", do: func(w http.ResponseWriter) { _, _ = io.WriteString(w, "abc") }, wantStatus: 200, wantBytes: 3, wantHeader: true},
		{name: "explicit", do: func(w http.ResponseWriter) { w.WriteHeader(http.StatusTeapot) }, wantStatus: 418, wantHeader: true},
		{name: "informational then final", do: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusCreated)
		}, wantStatus: 201, wantHeader: true},
		{name: "second WriteHeader ignored", do: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusAccepted)
			w.WriteHeader(http.StatusBadGateway)
		}, wantStatus: 202, wantHeader: true},
		{name: "flush", do: func(w http.ResponseWriter) { w.(http.Flusher).Flush() }, wantStatus: 200, wantHeader: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rw := &responseWriter{ResponseWriter: httptest.NewRecorder()}
			tt.do(rw)
			if rw.status != tt.wantStatus || rw.bytes != tt.wantBytes || rw.wroteHeader != tt.wantHeader {
				t.Errorf("status, bytes, wroteHeader = %d, %d, %v; want %d, %d, %v",
					rw.status, rw.bytes, rw.wroteHeader, tt.wantStatus, tt.wantBytes, tt.wantHeader)
			}
			if rw.Unwrap() == nil {
				t.Error("Unwrap() = nil")
			}
		})
	}
}

// plainWriter is a ResponseWriter that cannot flush.
type plainWriter struct{ h http.Header }

func (p *plainWriter) Header() http.Header         { return p.h }
func (p *plainWriter) Write(b []byte) (int, error) { return len(b), nil }
func (p *plainWriter) WriteHeader(int)             {}

func TestFlushError(t *testing.T) {
	t.Parallel()

	t.Run("supported", func(t *testing.T) {
		t.Parallel()

		rec := httptest.NewRecorder()
		rw := &responseWriter{ResponseWriter: rec}
		if err := http.NewResponseController(rw).Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		if !rec.Flushed || !rw.wroteHeader || rw.status != http.StatusOK {
			t.Errorf("Flushed, wroteHeader, status = %v, %v, %d; want true, true, 200", rec.Flushed, rw.wroteHeader, rw.status)
		}
	})
	t.Run("not supported", func(t *testing.T) {
		t.Parallel()

		rw := &responseWriter{ResponseWriter: &plainWriter{h: http.Header{}}}
		err := rw.FlushError()
		if !errors.Is(err, http.ErrNotSupported) {
			t.Errorf("FlushError = %v, want http.ErrNotSupported", err)
		}
		if rw.wroteHeader {
			t.Error("failed flush marked the headers written")
		}
	})
}

func TestSecurityHeadersSetBeforeNext(t *testing.T) {
	t.Parallel()

	var seen http.Header
	h := securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		seen = w.Header().Clone()
	}))
	serve(h, http.MethodGet, "/", nil)

	want := map[string]string{
		"Content-Security-Policy": contentSecurityPolicy,
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "same-origin",
	}
	for k, v := range want {
		if got := seen.Get(k); got != v {
			t.Errorf("next saw %s = %q, want %q", k, got, v)
		}
	}
}
