package mcpsdk_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/investigator/adapters/mcpsdk"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/mcphttp"
)

// serve serves h on ln until the test ends, and gives e a client of its own.
func (e *endpoint) serve(t *testing.T, ln net.Listener, h http.Handler) {
	t.Helper()

	srv := &http.Server{
		Handler: h, ReadHeaderTimeout: 10 * time.Second,
		ErrorLog: slog.NewLogLogger(slog.NewJSONHandler(e.logs, nil), slog.LevelError),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	transport := &http.Transport{}
	e.client = &http.Client{Transport: transport}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		_ = srv.Close()
		<-done
	})
}

// TestHandlerChecks checks the order of the checks, their answers and their
// log lines (ADR 0021 decision 8). Each row changes a good request. No
// refused request reaches a tool, every 401 is the same, and a refusal logs
// its status and nothing else.
func TestHandlerChecks(t *testing.T) {
	t.Parallel()

	const (
		notFound     = `{"error":{"code":"not_found","message":"not found"}}`
		forbidden    = `{"error":{"code":"forbidden","message":"host or origin not allowed"}}`
		unauthorized = `{"error":{"code":"unauthenticated","message":"a valid run token is required"}}`
	)
	newToken := func() string {
		token, err := auth.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	type edit = func(*http.Request, *endpoint)
	path := func(p string) edit {
		return func(r *http.Request, e *endpoint) {
			u, err := r.URL.Parse(e.origin + p)
			if err != nil {
				t.Errorf("path %q: %v", p, err)
				return
			}
			r.URL = u
		}
	}
	host := func(format string) edit {
		return func(r *http.Request, e *endpoint) {
			r.Host = strings.ReplaceAll(format, "PORT", e.port())
		}
	}
	header := func(name string, values ...string) edit {
		return func(r *http.Request, e *endpoint) {
			r.Header.Del(name)
			for _, v := range values {
				v = strings.ReplaceAll(v, "ORIGIN", e.origin)
				v = strings.ReplaceAll(v, "PORT", e.port())
				r.Header.Add(name, strings.ReplaceAll(v, "TOKEN", e.token))
			}
		}
	}
	all := func(edits ...edit) edit {
		return func(r *http.Request, e *endpoint) {
			for _, change := range edits {
				change(r, e)
			}
		}
	}
	noToken := header("Authorization")
	body := func(s string) edit {
		return func(r *http.Request, _ *endpoint) {
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(s)), int64(len(s))
		}
	}

	for _, tt := range []struct {
		name   string
		edit   edit
		status int
		body   string // of a refusal
	}{
		{"good", all(), 200, ""},
		{"query is not read", path("/mcp?token=made-up"), 200, ""},
		{"scheme in lower case", header("Authorization", "bearer TOKEN"), 200, ""},
		{"own origin", header("Origin", "ORIGIN"), 200, ""},
		{"x-api-key beside the token is not read", header("X-Api-Key", "made-up"), 200, ""},

		{"root", path("/"), 404, notFound},
		{"path below", path("/mcp/"), 404, notFound},
		{"escaped path", path("/%6dcp"), 404, notFound},
		{"two slashes", path("//mcp"), 404, notFound},
		{"public health", path("/healthz"), 404, notFound},
		{"path comes before the host", all(path("/x"), host("made-up.test"), noToken), 404, notFound},

		{"localhost", host("localhost:PORT"), 403, forbidden},
		{"another port", host("127.0.0.1:1"), 403, forbidden},
		{"no port", host("127.0.0.1"), 403, forbidden},
		{"another loopback address", host("127.0.0.2:PORT"), 403, forbidden},
		{"a name", host("made-up.test:PORT"), 403, forbidden},
		{"host comes before the token", all(host("made-up.test"), noToken), 403, forbidden},

		{"origin null", header("Origin", "null"), 403, forbidden},
		{"empty origin", header("Origin", ""), 403, forbidden},
		{"public origin", header("Origin", "https://ops.example.test"), 403, forbidden},
		{"localhost origin", header("Origin", "http://localhost:PORT"), 403, forbidden},
		{"https origin", header("Origin", "https://127.0.0.1:PORT"), 403, forbidden},
		{"own origin twice", header("Origin", "ORIGIN", "ORIGIN"), 403, forbidden},
		{"origin comes before the token", all(header("Origin", "null"), noToken), 403, forbidden},

		{"no credential", noToken, 401, unauthorized},
		{"empty credential", header("Authorization", ""), 401, unauthorized},
		{"scheme alone", header("Authorization", "Bearer"), 401, unauthorized},
		{"token alone", header("Authorization", "TOKEN"), 401, unauthorized},
		{"basic", header("Authorization", "Basic TOKEN"), 401, unauthorized},
		{"more than the token", header("Authorization", "Bearer TOKEN TOKEN"), 401, unauthorized},
		{"two headers", header("Authorization", "Bearer TOKEN", "Bearer TOKEN"), 401, unauthorized},
		{"token in x-api-key", all(noToken, header("X-Api-Key", "TOKEN")), 401, unauthorized},
		{"token in the query", func(r *http.Request, e *endpoint) {
			r.Header.Del("Authorization")
			r.URL.RawQuery = "token=" + e.token + "&access_token=" + e.token
		}, 401, unauthorized},
		{"token in a cookie", all(noToken, header("Cookie", "token=TOKEN")), 401, unauthorized},
		{"unknown token, as an OAuth one looks", header("Authorization", "Bearer "+newToken()), 401, unauthorized},
		{"API key", header("Authorization", "Bearer oc_"+newToken()), 401, unauthorized},
		{"token comes before the batch", all(noToken, body(`[{"jsonrpc":"2.0","id":1,"method":"ping"}]`)), 401, unauthorized},
		{"token comes before the body bound", all(noToken, body(strings.Repeat(" ", int(mcphttp.MaxBody)+1))), 401, unauthorized},
		{"token of a closed run", func(_ *http.Request, e *endpoint) { e.run.Close() }, 401, unauthorized},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEndpoint(t, []investigator.Tool{echoTool()}, nil)
			req := e.request(t.Context(), t, toolCall(legacyProtocol, "echo", `{"text":"a"}`))
			tt.edit(req, e)
			a := e.do(t, req)
			if a.status != tt.status {
				t.Fatalf("status = %d, body %q; want %d", a.status, a.body, tt.status)
			}
			if tt.status == http.StatusOK {
				if len(e.steps.all()) != 1 {
					t.Errorf("steps = %+v, want one", e.steps.all())
				}
				return
			}
			if a.body != tt.body {
				t.Errorf("body = %q, want %q", a.body, tt.body)
			}
			challenge := ""
			if tt.status == http.StatusUnauthorized {
				challenge = "Bearer"
			}
			if got := a.header.Get("WWW-Authenticate"); got != challenge {
				t.Errorf("WWW-Authenticate = %q, want %q", got, challenge)
			}
			if steps := e.steps.all(); len(steps) != 0 {
				t.Errorf("steps = %+v, want none", steps)
			}
			want := []map[string]any{{
				"level": "WARN", "msg": "investigator: request refused", "status": float64(tt.status),
			}}
			if got := e.logs.lines(t); !reflect.DeepEqual(got, want) {
				t.Errorf("log = %v, want %v", got, want)
			}
		})
	}
}

// port returns the port of the endpoint.
func (e *endpoint) port() string { return e.origin[strings.LastIndexByte(e.origin, ':')+1:] }

// TestBatchRefused checks that a JSON-RPC batch is refused whole, whatever
// white space comes before it.
func TestBatchRefused(t *testing.T) {
	t.Parallel()

	e := newEndpoint(t, []investigator.Tool{echoTool()}, nil)
	for _, space := range []string{"", " \r\n\t", strings.Repeat(" ", 2000)} {
		body := space + `[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{"text":"a"}}}]`
		if a := e.do(t, e.post(t.Context(), t, body)); a.status != http.StatusBadRequest {
			t.Errorf("after %d blanks: status %d, body %q; want 400", len(space), a.status, a.body)
		}
	}
	if steps := e.steps.all(); len(steps) != 0 {
		t.Errorf("steps = %+v, want none", steps)
	}
}

// TestBodyBound checks that a body of 64 KiB is read and one byte more is
// not, with and without a declared length.
func TestBodyBound(t *testing.T) {
	t.Parallel()

	e := newEndpoint(t, []investigator.Tool{echoTool()}, nil)
	const start, end = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"echo","arguments":{"text":"`, `"}}}`
	for _, tt := range []struct {
		name    string
		size    int
		chunked bool
		status  int
	}{
		{"at the bound", int(mcphttp.MaxBody), false, http.StatusOK},
		{"over it", int(mcphttp.MaxBody) + 1, false, http.StatusRequestEntityTooLarge},
		{"over it, chunked", int(mcphttp.MaxBody) + 1, true, http.StatusRequestEntityTooLarge},
	} {
		req := e.post(t.Context(), t, start+strings.Repeat("a", tt.size-len(start)-len(end))+end)
		if tt.chunked {
			req.ContentLength = -1
		}
		if a := e.do(t, req); a.status != tt.status {
			t.Errorf("%s: status %d, body %.200q; want %d", tt.name, a.status, a.body, tt.status)
		}
	}
	if steps := e.steps.all(); len(steps) != 1 {
		t.Errorf("%d steps, want one, of the body at the bound", len(steps))
	}
}

// TestStalledBody checks that a body that stops arriving is given up at its
// read deadline (ADR 0009 §2) with an answer that names no address, whether
// or not its first byte came.
func TestStalledBody(t *testing.T) {
	t.Parallel()

	for _, partial := range []string{"", `{"jsonrpc"`} {
		t.Run(fmt.Sprintf("after %d bytes", len(partial)), func(t *testing.T) {
			t.Parallel()

			e := newEndpoint(t, []investigator.Tool{echoTool()}, func(o *mcpsdk.Options) {
				o.BodyBase, o.BodyMinRate = 100*time.Millisecond, 1<<20
			})
			host := strings.TrimPrefix(e.origin, "http://")
			conn, err := net.Dial("tcp", host)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprintf(conn, "POST /mcp HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n"+
				"Content-Type: application/json\r\nAccept: application/json, text/event-stream\r\n"+
				"Content-Length: 200\r\n\r\n%s", host, e.token, partial); err != nil {
				t.Fatal(err)
			}
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatalf("no answer to a stalled body: %v", err)
			}
			body, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusBadRequest || res.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("status %d, Cache-Control %q; want 400 and no-store", res.StatusCode, res.Header.Get("Cache-Control"))
			}
			for _, bad := range []string{"127.0.0.1", "tcp", "timeout"} {
				if strings.Contains(string(body), bad) {
					t.Errorf("body %q holds %q", body, bad)
				}
			}
		})
	}
}

// TestPanicInHTTPLayer checks that a panic outside the SDK's methods answers
// a fixed 500, or cuts the connection when the answer has started, and that
// its log line holds the type and a stack, never the value (ADR 0021 decision
// 8). http.ErrAbortHandler is no fault and is not logged.
func TestPanicInHTTPLayer(t *testing.T) {
	t.Parallel()

	const marker = "PANIC-MARKER-91ce"
	for _, tt := range []struct {
		name string
		next http.HandlerFunc
		cut  bool
		log  bool
	}{
		{"before the answer", func(http.ResponseWriter, *http.Request) { panic(errors.New(marker)) }, false, true},
		{"after the header was set", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "1000")
			w.Header().Set("Content-Type", "text/plain")
			panic(errors.New(marker))
		}, false, true},
		{"after a write", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "half an answer")
			panic(errors.New(marker))
		}, true, true},
		{"after a status", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			panic(errors.New(marker))
		}, true, true},
		{"after a flush", func(w http.ResponseWriter, _ *http.Request) {
			_ = http.NewResponseController(w).Flush()
			panic(errors.New(marker))
		}, true, true},
		{"abort", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEndpoint(t, []investigator.Tool{echoTool()}, nil)
			ln, err := mcpsdk.Listen(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			e.url, e.origin = mcpsdk.URL(ln), strings.TrimSuffix(mcpsdk.URL(ln), "/mcp")
			e.serve(t, ln, mcpsdk.Protect(tt.next, mcpsdk.Options{
				Runs: e.runs, Addr: mcpsdk.Addr(ln), Logger: slog.New(slog.NewJSONHandler(e.logs, nil)),
			}))

			req := e.post(context.Background(), t, `{}`)
			if tt.cut {
				res, err := e.client.Do(req)
				if err == nil {
					_, err = io.ReadAll(res.Body)
					_ = res.Body.Close()
				}
				if err == nil {
					t.Error("the answer ended well, want the connection cut")
				}
			} else if a := e.do(t, req); a.status != http.StatusInternalServerError ||
				a.body != `{"error":{"code":"internal","message":"internal error"}}` {
				t.Errorf("status %d, body %q; want the fixed 500", a.status, a.body)
			}

			lines := e.logs.lines(t)
			if !tt.log {
				if len(lines) != 0 {
					t.Errorf("log = %v, want nothing", lines)
				}
				return
			}
			if len(lines) != 1 {
				t.Fatalf("log = %v, want one line", lines)
			}
			stack, _ := lines[0]["stack"].(string)
			if lines[0]["panic"] != "*errors.errorString" || !strings.Contains(stack, "TestPanicInHTTPLayer") || len(lines[0]) != 4 {
				t.Errorf("log line = %v, want the panic's type and the stack", lines[0])
			}
			if strings.Contains(e.logs.String(), marker) {
				t.Errorf("the log holds the panic value: %s", e.logs.String())
			}
		})
	}
}
