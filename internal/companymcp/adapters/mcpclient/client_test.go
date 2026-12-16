package mcpclient

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// The two protocol generations (ADR 0023, Context).
const (
	newProtocol = "2026-07-28"
	oldProtocol = "2025-11-25"
)

const (
	testUA      = "ops-copilot/test"
	testVersion = "1.2.3-test"
	// testPath has a character that net/http escapes.
	testPath = `/made-up-path/"mcp"`
	testArgs = `{"repo":"acme/shop","n":12345678901234567890,"e":1e2,"s":"a<b>&\u2028/\/"}`
	testTool = "read_file"
	// longWait ends a test that hangs. No test waits for it otherwise.
	longWait = 20 * time.Second
)

// testToken is put together here so that no file holds a token. It has
// characters that JSON may write in another way.
var testToken = strings.Join([]string{"made", "up/token", "0123456789<x>"}, "-")

// seen is one request as the watcher let it through.
type seen struct{ http, rpc string }

// watcher stands between a Client and the network. It checks what every
// request of every test must have and counts the open answers.
type watcher struct {
	t    *testing.T
	base http.RoundTripper
	want *url.URL
	open sync.WaitGroup

	mu   sync.Mutex
	sent []seen
}

func (w *watcher) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != w.want.String() {
		w.t.Errorf("a request went to another URL than the configured one")
	}
	if got := req.Header.Values("Authorization"); len(got) != 1 || got[0] != "Bearer "+testToken {
		w.t.Errorf("a request carried %d Authorization headers, or a wrong one", len(got))
	}
	if got := req.Header.Values("User-Agent"); len(got) != 1 || got[0] != testUA {
		w.t.Errorf("User-Agent = %q, want one %q", got, testUA)
	}
	w.mu.Lock()
	w.sent = append(w.sent, seen{http: req.Method, rpc: rpcMethod(req)})
	w.mu.Unlock()

	resp, err := w.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	w.open.Add(1)
	resp.Body = &watchedBody{ReadCloser: resp.Body, done: sync.OnceFunc(w.open.Done)}
	return resp, nil
}

// watchedBody tells the watcher that it was closed.
type watchedBody struct {
	io.ReadCloser
	done func()
}

func (b *watchedBody) Close() error {
	defer b.done()
	return b.ReadCloser.Close()
}

// requests returns what was sent so far.
func (w *watcher) requests() []seen {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.sent)
}

// count returns how many requests had the HTTP and the JSON-RPC method.
func (w *watcher) count(httpMethod, rpc string) int {
	n := 0
	for _, s := range w.requests() {
		if s == (seen{httpMethod, rpc}) {
			n++
		}
	}
	return n
}

// testClient returns a Client for a TLS server on loopback that runs h. When
// the test ends, every answer its transport handed out must have been closed.
func testClient(t *testing.T, h http.Handler) (*Client, *watcher) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	srv.StartTLS()
	return clientOf(t, srv)
}

func clientOf(t *testing.T, srv *httptest.Server) (*Client, *watcher) {
	t.Helper()
	t.Cleanup(srv.Close)
	c, w := watchedClient(t, srv.URL)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	w.transport().TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return c, w
}

// bubbleClient is testClient for a test in a synctest bubble: the network is
// in memory and the time is not real. The bubble fails as well when a
// goroutine of a call is left.
func bubbleClient(t *testing.T, h http.Handler) (*Client, *watcher) {
	t.Helper()
	srv := httptest.NewTestServer(t, h)
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	c, w := watchedClient(t, "https://example.com")
	w.transport().DialTLSContext = srv.Client().Transport.(*http.Transport).DialTLSContext
	return c, w
}

func watchedClient(t *testing.T, origin string) (*Client, *watcher) {
	t.Helper()
	c, err := New(Options{
		URL: origin + testPath, Token: config.NewSecret(testToken), UserAgent: testUA, Version: testVersion,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	want, err := url.Parse(origin + testPath)
	if err != nil {
		t.Fatalf("parse the URL of the server: %v", err)
	}
	w := &watcher{t: t, base: c.base, want: want}
	w.transport().Proxy = nil // or HTTPS_PROXY would take the tests to a real proxy
	c.base = w
	t.Cleanup(w.transport().CloseIdleConnections)
	t.Cleanup(func() {
		closed := make(chan struct{})
		go func() { w.open.Wait(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(longWait):
			t.Error("an answer was never closed")
		}
	})
	return c, w
}

// transport returns the transport of the Client.
func (w *watcher) transport() *http.Transport { return w.base.(*http.Transport) }

// call calls the test tool with the test arguments.
func call(ctx context.Context, c *Client) (companymcp.Answer, error) {
	return c.CallTool(ctx, testTool, json.RawMessage(testArgs))
}

// methods are the two calls of the Client, for the rules both follow.
var methods = map[string]func(context.Context, *Client) error{
	"CallTool": func(ctx context.Context, c *Client) error {
		_, err := call(ctx, c)
		return err
	},
	"ListTools": func(ctx context.Context, c *Client) error {
		_, err := c.ListTools(ctx)
		return err
	},
}

// rpcOf is the JSON-RPC request that a method of the Client is there to send.
var rpcOf = map[string]string{"CallTool": "tools/call", "ListTools": "tools/list"}

// wantError checks that err is want itself, or an error of want's type with
// the same fields, wrapped in nothing, and that its text gives nothing away.
func wantError(t *testing.T, err, want error) {
	t.Helper()
	if !reflect.DeepEqual(err, want) {
		t.Errorf("error = %#v, want %#v", err, want)
	}
	if err == nil {
		return
	}
	for _, bad := range []string{testToken, "127.0.0.1", "made-up", "acme"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error %q holds %q", err, bad)
		}
	}
}

// message is a JSON-RPC message as a raw server reads it.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// rawHandler answers one message of a raw server.
type rawHandler func(w http.ResponseWriter, r *http.Request, m message)

// rawServer is a company MCP written by hand, for what a good one never does.
// A method that is not in handlers gets a good handshake of the protocol, and
// 202 for what needs no answer. The key "" takes the answers to its own
// requests, and DELETE the close.
type rawServer struct {
	protocol string
	session  string // the session id, none when empty
	handlers map[string]rawHandler
}

func (s rawServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var m message
	_ = json.Unmarshal(body, &m)
	key := m.Method
	if r.Method != http.MethodPost {
		key = r.Method
	}
	if h, ok := s.handlers[key]; ok {
		h(w, r, m)
		return
	}
	switch key {
	case "server/discover":
		if s.protocol != newProtocol {
			http.Error(w, "made-up: no such method", http.StatusBadRequest)
			return
		}
		result(`{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}}}`)(w, r, m)
	case "initialize":
		if s.session != "" {
			w.Header().Set("Mcp-Session-Id", s.session)
		}
		result(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"fake","version":"0"}}`)(w, r, m)
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

// answer writes body with the status and the content type.
func answer(status int, contentType, body string) rawHandler {
	return func(w http.ResponseWriter, _ *http.Request, _ message) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// result answers a message with a JSON-RPC result, and failure with an error.
func result(json string) rawHandler { return member("result", json) }

func failure(code int, text string) rawHandler {
	return member("error", fmt.Sprintf(`{"code":%d,"message":%q}`, code, text))
}

func member(name, json string) rawHandler {
	return func(w http.ResponseWriter, r *http.Request, m message) {
		answer(http.StatusOK, "application/json", envelope(m.ID, name, json))(w, r, m)
	}
}

func envelope(id json.RawMessage, name, json string) string {
	return `{"jsonrpc":"2.0","id":` + string(id) + `,"` + name + `":` + json + `}`
}

// startStream begins an event stream, and event sends one message on it.
func startStream(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_ = http.NewResponseController(w).Flush()
}

func event(w http.ResponseWriter, data string) {
	_, _ = io.WriteString(w, "data: "+data+"\n\n")
	_ = http.NewResponseController(w).Flush()
}

// hang keeps a request open until the client gives it up.
func hang(_ http.ResponseWriter, r *http.Request, _ message) { <-r.Context().Done() }

// cut breaks the connection.
func cut(http.ResponseWriter, *http.Request, message) { panic(http.ErrAbortHandler) }

// okResult is a good result of both a call and a list.
const okResult = `{"resultType":"complete","content":[{"type":"text","text":"ok"}],"tools":[],"ttlMs":0}`

// fakeMCP is a company MCP made with the SDK, with a read_file that answers
// with "ok". got holds the arguments as they came, and protocols the protocol of
// each call.
type fakeMCP struct {
	old, stateful, stream bool
	calls                 atomic.Int32
	mu                    sync.Mutex
	got                   []string
	protocols             []string
}

const fakeSchema = `{"type":"object","properties":{"repo":{"type":"string"},"path":{"type":"string"}},"required":["repo"]}`

func (f *fakeMCP) handler() http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "0"}, nil)
	for _, name := range []string{testTool, "write_file"} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: json.RawMessage(fakeSchema)},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				f.calls.Add(1)
				f.mu.Lock()
				f.got = append(f.got, string(req.Params.Arguments))
				f.mu.Unlock()
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
			})
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: !f.stateful, JSONResponse: !f.stream})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		var m message
		_ = json.Unmarshal(body, &m)
		if f.old && m.Method == "server/discover" {
			http.Error(w, "made-up: no such method", http.StatusBadRequest)
			return
		}
		if m.Method == "tools/call" {
			f.mu.Lock()
			f.protocols = append(f.protocols, r.Header.Get("Mcp-Protocol-Version"))
			f.mu.Unlock()
		}
		h.ServeHTTP(w, r)
	})
}

// A call and a list work with both protocol generations, with and without a
// session, with JSON and with event streams (ADR 0023 decision 8).
func TestServers(t *testing.T) {
	for _, old := range []bool{false, true} {
		for _, stateful := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				for _, http2 := range []bool{false, true} {
					name := fmt.Sprintf("old=%t/stateful=%t/stream=%t/http2=%t", old, stateful, stream, http2)
					t.Run(name, func(t *testing.T) {
						f := &fakeMCP{old: old, stateful: stateful, stream: stream}
						srv := httptest.NewUnstartedServer(f.handler())
						srv.EnableHTTP2 = http2
						srv.StartTLS()
						c, w := clientOf(t, srv)

						got, err := call(t.Context(), c)
						if err != nil {
							t.Fatalf("CallTool: %v", err)
						}
						want := companymcp.Answer{Items: []companymcp.Item{{Kind: companymcp.ItemText, Text: "ok"}}}
						if !reflect.DeepEqual(got, want) {
							t.Errorf("CallTool = %+v, want %+v", got, want)
						}
						if !slices.Equal(f.got, []string{testArgs}) {
							t.Errorf("arguments = %s\nwant %s", f.got, testArgs)
						}
						protocol, deletes := newProtocol, 0
						if old || stateful { // the new protocol has no sessions
							protocol = oldProtocol
						}
						if stateful {
							deletes = 1
						}
						if !slices.Equal(f.protocols, []string{protocol}) {
							t.Errorf("protocol = %q, want %q", f.protocols, protocol)
						}

						tools, err := c.ListTools(t.Context())
						if err != nil {
							t.Fatalf("ListTools: %v", err)
						}
						if len(tools) != 2 || tools[0].Name != testTool || tools[1].Name != "write_file" {
							t.Errorf("ListTools = %+v", tools)
						}
						if n := w.count(http.MethodDelete, ""); n != 2*deletes {
							t.Errorf("sessions closed = %d, want %d", n, 2*deletes)
						}
						if n := w.count(http.MethodGet, ""); n != 0 {
							t.Errorf("second streams opened = %d, want 0", n)
						}
					})
				}
			}
		}
	}
}

// The handshake says who asks and announces no capability.
func TestHandshake(t *testing.T) {
	for _, tt := range []struct{ protocol, method string }{{newProtocol, "server/discover"}, {oldProtocol, "initialize"}} {
		t.Run(tt.protocol, func(t *testing.T) {
			var params string
			good := rawServer{protocol: tt.protocol}
			c, _ := testClient(t, rawServer{protocol: tt.protocol, handlers: map[string]rawHandler{
				tt.method: func(w http.ResponseWriter, _ *http.Request, m message) {
					params = string(m.Params)
					rec, _ := json.Marshal(map[string]any{"id": m.ID, "method": m.Method})
					r := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(rec))
					good.ServeHTTP(w, r)
				},
				"tools/call": result(okResult),
			}})
			if _, err := call(t.Context(), c); err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if !strings.Contains(params, `"name":"ops-copilot"`) || !strings.Contains(params, testVersion) {
				t.Errorf("%s does not name the client: %s", tt.method, params)
			}
			for _, bad := range []string{"roots", "sampling", "elicitation"} {
				if strings.Contains(params, bad) {
					t.Errorf("%s announces %s: %s", tt.method, bad, params)
				}
			}
		})
	}
}

func TestAnswers(t *testing.T) {
	type items = []companymcp.Item
	text := func(s string) companymcp.Item { return companymcp.Item{Kind: companymcp.ItemText, Text: s} }
	bad := &companymcp.AnswerError{}
	tests := []struct {
		name, result string
		want         companymcp.Answer
		err          error
	}{
		{name: "texts", result: `{"content":[{"type":"text","text":"a<b>"},{"type":"text","text":""}]}`,
			want: companymcp.Answer{Items: items{text("a<b>"), text("")}}},
		{name: "every kind", result: `{"content":[
			{"type":"image","data":"AAAA","mimeType":"image/png"},
			{"type":"audio","data":"AAAA","mimeType":"audio/wav"},
			{"type":"resource","resource":{"uri":"file:///made-up","text":"made-up text"}},
			{"type":"resource","resource":{"uri":"file:///made-up","blob":"AAAA"}},
			{"type":"resource","resource":{"uri":"file:///made-up","blob":""}},
			{"type":"resource_link","uri":"https://example.com/made-up","name":"made-up"}]}`,
			want: companymcp.Answer{Items: items{
				{Kind: companymcp.ItemImage}, {Kind: companymcp.ItemAudio}, text("made-up text"),
				{Kind: companymcp.ItemBinary}, {Kind: companymcp.ItemBinary}, {Kind: companymcp.ItemLink}}}},
		{name: "structured", result: `{"content":[],"structuredContent":{"n":12345678901234567890.10,"s":"a<b>&"}}`,
			want: companymcp.Answer{Items: items{}, Structured: json.RawMessage(`{"n":12345678901234567890.10,"s":"a<b>&"}`)}},
		{name: "structured null", result: `{"content":[],"structuredContent":null}`, want: companymcp.Answer{Items: items{}}},
		{name: "structured false", result: `{"content":[],"structuredContent":false}`,
			want: companymcp.Answer{Items: items{}, Structured: json.RawMessage(`false`)}},
		{name: "nothing", result: `{}`, want: companymcp.Answer{Items: items{}}},
		{name: "error", result: `{"content":[{"type":"text","text":"made-up"}],"isError":true}`,
			want: companymcp.Answer{Items: items{text("made-up")}, IsError: true}},
		{name: "asks for input", result: `{"resultType":"input_required","requestState":"made-up","inputRequests":{"a":{"method":"elicitation/create","params":{"message":"made-up"}}}}`,
			want: companymcp.Answer{Items: items{}, NeedsInput: true}},

		{name: "null content", result: `{"content":[null]}`, err: bad},
		{name: "unknown content", result: `{"content":[{"type":"made-up"}]}`, err: bad},
		{name: "content of another place", result: `{"content":[{"type":"tool_use","id":"1","name":"made-up","input":{}}]}`, err: bad},
		{name: "resource without contents", result: `{"content":[{"type":"resource"}]}`, err: bad},
		{name: "content is a text", result: `{"content":"made-up"}`, err: bad},
		{name: "result is a list", result: `[]`, err: bad},
	}
	for _, tt := range tests {
		for _, protocol := range []string{newProtocol, oldProtocol} {
			t.Run(tt.name+"/"+protocol, func(t *testing.T) {
				c, w := testClient(t, rawServer{protocol: protocol, handlers: map[string]rawHandler{"tools/call": result(tt.result)}})
				got, err := call(t.Context(), c)
				wantError(t, err, tt.err)
				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("CallTool = %+v, want %+v", got, tt.want)
				}
				if n := w.count(http.MethodPost, "tools/call"); n != 1 {
					t.Errorf("calls = %d, want 1", n)
				}
			})
		}
	}
}

func TestListTools(t *testing.T) {
	var cursors []string
	pages := map[string]string{
		"": `{"tools":[
			{"name":"b","title":"B","description":"made-up <b>","inputSchema":{"type":"object","properties":{"repo":{"type":"string","maxLength":10}}},"annotations":{"readOnlyHint":true}},
			{"name":"c","inputSchema":{"type":"object"},"annotations":{"destructiveHint":true}}],"nextCursor":"2"}`,
		"2": `{"tools":[{"name":"b","annotations":{"destructiveHint":false}},{"name":"a","inputSchema":"made-up"}]}`,
	}
	c, _ := testClient(t, rawServer{protocol: newProtocol, handlers: map[string]rawHandler{
		"tools/list": func(w http.ResponseWriter, r *http.Request, m message) {
			var params struct{ Cursor string }
			_ = json.Unmarshal(m.Params, &params)
			cursors = append(cursors, params.Cursor)
			result(pages[params.Cursor])(w, r, m)
		},
	}})
	got, err := c.ListTools(t.Context())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	want := []companymcp.ServerTool{
		{Name: "b", Title: "B", Description: "made-up <b>", ReadOnly: true,
			InputSchema: json.RawMessage(`{"properties":{"repo":{"maxLength":10,"type":"string"}},"type":"object"}`)},
		{Name: "c", InputSchema: json.RawMessage(`{"type":"object"}`), Destructive: true},
		{Name: "b", InputSchema: json.RawMessage(`null`)},
		{Name: "a", InputSchema: json.RawMessage(`"made-up"`)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ListTools = %+v\nwant %+v", got, want)
	}
	if !slices.Equal(cursors, []string{"", "2"}) {
		t.Errorf("cursors = %q", cursors)
	}
}

// breakBody sends the headers and a part of an answer, then breaks off.
func breakBody(contentType string) rawHandler {
	return func(w http.ResponseWriter, _ *http.Request, _ message) {
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, `data: {"jsonrpc":`)
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
}

// failures are the answers that are judged alike wherever they come (ADR 0023
// decision 8). Their texts hold what no error may repeat.
var failures = []struct {
	name   string
	answer rawHandler
	want   error
}{
	{"401", answer(401, "text/plain", "made-up"), &companymcp.TokenError{}},
	{"403", answer(403, "application/json", `{"made-up":1}`), &companymcp.TokenError{}},
	{"429", answer(429, "text/plain", "made-up"), &companymcp.RateLimitError{}},
	{"400", answer(400, "text/plain", "made-up"), &companymcp.StatusError{Code: 400}},
	{"404", answer(404, "text/plain", "made-up"), &companymcp.StatusError{Code: 404}},
	{"500", answer(500, "text/html", "made-up"), &companymcp.StatusError{Code: 500}},
	{"503", answer(503, "text/html", "made-up"), &companymcp.StatusError{Code: 503}},
	{"304", answer(304, "text/plain", ""), &companymcp.StatusError{Code: 304}},
	{"400 with a JSON-RPC error", func(w http.ResponseWriter, r *http.Request, m message) {
		answer(400, "application/json", envelope(m.ID, "error", `{"code":-32602,"message":"made-up"}`))(w, r, m)
	}, &companymcp.StatusError{Code: 400}},
	{"400 over 4 MiB", answer(400, "text/plain", strings.Repeat("made-up ", 1<<20)), &companymcp.StatusError{Code: 400}},

	{"no answer", cut, &companymcp.UnreachableError{}},
	{"JSON that breaks off", breakBody("application/json"), &companymcp.UnreachableError{}},
	{"stream that breaks off", breakBody("text/event-stream"), &companymcp.UnreachableError{}},

	{"204", answer(204, "", ""), &companymcp.AnswerError{}},
	{"202", answer(202, "", ""), &companymcp.AnswerError{}},
	{"html", answer(200, "text/html", "made-up"), &companymcp.AnswerError{}},
	{"not JSON", answer(200, "application/json", "made-up"), &companymcp.AnswerError{}},
	{"empty", answer(200, "application/json", ""), &companymcp.AnswerError{}},
	{"stream that ends", answer(200, "text/event-stream", ": made-up\n\n"), &companymcp.AnswerError{}},
	{"stream that is not JSON", answer(200, "text/event-stream", "data: made-up\n\n"), &companymcp.AnswerError{}},
	{"no result", func(w http.ResponseWriter, r *http.Request, m message) {
		answer(200, "application/json", `{"jsonrpc":"2.0","id":`+string(m.ID)+`}`)(w, r, m)
	}, &companymcp.AnswerError{}},
	{"another content type with a JSON-RPC error", func(w http.ResponseWriter, r *http.Request, m message) {
		answer(200, "text/plain", envelope(m.ID, "error", `{"code":1,"message":"made-up"}`))(w, r, m)
	}, &companymcp.AnswerError{}},

	{"JSON-RPC error", failure(-32602, "made-up <text>"), &companymcp.ServerError{Message: "made-up <text>"}},
	{"JSON-RPC error on a stream", func(w http.ResponseWriter, _ *http.Request, m message) {
		startStream(w)
		event(w, envelope(m.ID, "error", `{"code":5,"message":"made-up"}`))
	}, &companymcp.ServerError{Message: "made-up"}},
	// Codes the SDK uses for its own errors.
	{"code -32004", failure(-32004, "made-up"), &companymcp.AnswerError{}},
	{"code -32005", failure(-32005, "made-up"), &companymcp.AnswerError{}},

	{"over 4 MiB of JSON", answer(200, "application/json", `"`+strings.Repeat("x", maxAnswerBytes)), &companymcp.TooLargeError{}},
	{"over 4 MiB in one event", answer(200, "text/event-stream", "data: "+strings.Repeat("x", maxAnswerBytes)), &companymcp.TooLargeError{}},
	{"over 4 MiB in many events", answer(200, "text/event-stream",
		strings.Repeat(`data: {"jsonrpc":"2.0","method":"notifications/message","params":{"data":"`+strings.Repeat("x", 4000)+"\"}}\n\n", maxAnswerBytes/4000)), &companymcp.TooLargeError{}},
	{"over 4 MiB in gzip", func(w http.ResponseWriter, r *http.Request, _ message) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			http.Error(w, "made-up", http.StatusNotAcceptable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = zw.Write(bytes.Repeat([]byte(" "), maxAnswerBytes+1))
		_ = zw.Close()
	}, &companymcp.TooLargeError{}},
}

func TestFailures(t *testing.T) {
	for _, tt := range failures {
		for name, do := range methods {
			for _, protocol := range []string{newProtocol, oldProtocol} {
				t.Run(tt.name+"/"+name+"/"+protocol, func(t *testing.T) {
					c, w := testClient(t, rawServer{protocol: protocol, session: "made-up-session",
						handlers: map[string]rawHandler{rpcOf[name]: tt.answer}})
					wantError(t, do(t.Context(), c), tt.want)
					if n := w.count(http.MethodPost, rpcOf[name]); n != 1 {
						t.Errorf("%s sent %d times, want once", rpcOf[name], n)
					}
					if n := w.count(http.MethodGet, ""); n != 0 {
						t.Errorf("GET requests = %d, want 0", n)
					}
				})
			}
		}
		t.Run(tt.name+"/handshake", func(t *testing.T) {
			c, w := testClient(t, rawServer{handlers: map[string]rawHandler{
				"server/discover": tt.answer, "initialize": tt.answer,
			}})
			wantError(t, methods["CallTool"](t.Context(), c), tt.want)
			if n := w.count(http.MethodPost, "tools/call"); n != 0 {
				t.Errorf("tools/call sent %d times, want 0", n)
			}
		})
		if _, ok := tt.want.(*companymcp.AnswerError); ok { //nolint:errorlint // want is not wrapped
			continue // the SDK may give the connection up
		}
		t.Run(tt.name+"/refused discover", func(t *testing.T) {
			c, _ := testClient(t, rawServer{handlers: map[string]rawHandler{
				"server/discover": tt.answer, "tools/call": result(okResult),
			}})
			if _, err := call(t.Context(), c); err != nil {
				t.Errorf("CallTool: %v", err)
			}
		})
	}
}

// The SDK can wrap a JSON-RPC error in one of its own for a connection that is
// closed. That is not what the server says of the call.
func TestErrorOfAClosedConnection(t *testing.T) {
	err := fmt.Errorf("%w: %w", mcp.ErrConnectionClosed, &jsonrpc.Error{Code: 1, Message: "made-up"})
	whole := exchange{outcome: answered, status: http.StatusOK}
	wantError(t, judge(t.Context(), err, whole, testToken), &companymcp.AnswerError{})
}

// A failure of the last step of the older handshake counts as well.
func TestInitializedIsRefused(t *testing.T) {
	c, _ := testClient(t, rawServer{handlers: map[string]rawHandler{
		"notifications/initialized": answer(401, "text/plain", "made-up"),
	}})
	wantError(t, methods["ListTools"](t.Context(), c), &companymcp.TokenError{})
}

// A stateful server of the older protocol that refuses server/discover in
// plain text is no error, and what it says of the call is shown.
func TestServerErrorOfAnOldServer(t *testing.T) {
	c, w := testClient(t, rawServer{session: "made-up-session", handlers: map[string]rawHandler{
		"tools/call": failure(-32000, "made-up: no such file"),
	}})
	wantError(t, methods["CallTool"](t.Context(), c), &companymcp.ServerError{Message: "made-up: no such file"})
	want := []seen{
		{"POST", "server/discover"}, {"POST", "initialize"}, {"POST", "notifications/initialized"},
		{"POST", "tools/call"}, {"DELETE", ""},
	}
	if got := w.requests(); !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

// A redirect is not followed, wherever it comes.
func TestRedirect(t *testing.T) {
	var stolen atomic.Int32
	thief := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { stolen.Add(1) }))
	t.Cleanup(thief.Close)
	for _, target := range []string{thief.URL + testPath, "/another-path"} {
		redirect := func(w http.ResponseWriter, _ *http.Request, _ message) {
			w.Header().Set("Location", target)
			w.WriteHeader(http.StatusTemporaryRedirect)
		}
		want := &companymcp.StatusError{Code: http.StatusTemporaryRedirect}
		for _, at := range []string{"initialize", "notifications/initialized", "tools/call"} {
			c, _ := testClient(t, rawServer{session: "made-up", handlers: map[string]rawHandler{at: redirect}})
			wantError(t, methods["CallTool"](t.Context(), c), want)
		}
		for _, at := range []string{"server/discover", http.MethodDelete} {
			c, _ := testClient(t, rawServer{session: "made-up", handlers: map[string]rawHandler{
				at: redirect, "tools/call": result(okResult)}})
			wantError(t, methods["CallTool"](t.Context(), c), nil)
		}
	}
	if n := stolen.Load(); n != 0 {
		t.Errorf("the other server got %d requests", n)
	}
}

// padded returns a good answer to m of exactly n bytes.
func padded(m message, n int) string {
	body := envelope(m.ID, "result", okResult)
	return body + strings.Repeat(" ", n-len(body))
}

func TestAnswerOfExactly4MiB(t *testing.T) {
	for name, do := range methods {
		c, _ := testClient(t, rawServer{protocol: newProtocol, handlers: map[string]rawHandler{
			rpcOf[name]: func(w http.ResponseWriter, r *http.Request, m message) {
				answer(http.StatusOK, "application/json", padded(m, maxAnswerBytes))(w, r, m)
			},
		}})
		if err := do(t.Context(), c); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// pages answers tools/list with the page after the cursor, n in all, each of
// about size bytes. Every page may be cached for an hour.
func pages(n, size int) rawHandler {
	return func(w http.ResponseWriter, r *http.Request, m message) {
		var params struct{ Cursor string }
		_ = json.Unmarshal(m.Params, &params)
		page := len(params.Cursor) + 1
		next := ""
		if page < n {
			next = strings.Repeat("x", page)
		}
		result(fmt.Sprintf(`{"resultType":"complete","tools":[{"name":"t%d","description":%q,"inputSchema":{}}],"nextCursor":%q,"ttlMs":3600000}`,
			page, strings.Repeat("x", size), next))(w, r, m)
	}
}

// samePage always answers with a cursor that leads to itself and a page that
// may be cached, so a client that believes it needs no more requests.
var samePage = result(`{"resultType":"complete","tools":[],"nextCursor":"again","ttlMs":3600000}`)

// The pages of a list are counted, and so are their bytes, all together (ADR
// 0023 decision 4).
func TestListBounds(t *testing.T) {
	tests := []struct {
		name  string
		pages rawHandler
		want  error
		sent  int
	}{
		{"20 pages", pages(20, 1), nil, 20},
		{"21 pages", pages(21, 1), &companymcp.AnswerError{}, 20},
		{"the same page again", samePage, &companymcp.AnswerError{}, 20},
		{"4 pages of nearly 1 MiB", pages(4, 1<<20-1000), nil, 4},
		{"5 pages of nearly 1 MiB", pages(5, 1<<20-1000), &companymcp.TooLargeError{}, 5},
	}
	for _, tt := range tests {
		for _, protocol := range []string{newProtocol, oldProtocol} {
			t.Run(tt.name+"/"+protocol, func(t *testing.T) {
				c, w := testClient(t, rawServer{protocol: protocol, handlers: map[string]rawHandler{"tools/list": tt.pages}})
				tools, err := c.ListTools(t.Context())
				wantError(t, err, tt.want)
				if err == nil && len(tools) != tt.sent {
					t.Errorf("tools = %d, want %d", len(tools), tt.sent)
				}
				if err != nil && tools != nil {
					t.Errorf("%d tools came with the error", len(tools))
				}
				if n := w.count(http.MethodPost, "tools/list"); n != tt.sent {
					t.Errorf("pages asked for = %d, want %d", n, tt.sent)
				}
			})
		}
	}
}

// The list that CallTool may ask for on its own has the bounds of any list.
func TestHeaderMismatch(t *testing.T) {
	const annotated = `{"tools":[{"name":"read_file","inputSchema":{"type":"object","properties":{"repo":{"type":"string","x-mcp-header":"Repo"}}}}]}`
	tests := []struct {
		name         string
		pages        rawHandler
		want         error
		lists, calls int
	}{
		{"endless pages", pages(1000, 1), &companymcp.AnswerError{}, 20, 1},
		{"the same page again", samePage, &companymcp.AnswerError{}, 20, 1},
		{"large pages", pages(1000, 1<<20), &companymcp.TooLargeError{}, 4, 1},
		{"the tool with a header", result(annotated), nil, 1, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, w := testClient(t, rawServer{protocol: newProtocol, handlers: map[string]rawHandler{
				"tools/list": tt.pages,
				"tools/call": func(w http.ResponseWriter, r *http.Request, m message) {
					if r.Header.Get("Mcp-Param-Repo") == "acme/shop" {
						result(okResult)(w, r, m)
						return
					}
					answer(http.StatusBadRequest, "application/json",
						envelope(m.ID, "error", `{"code":-32020,"message":"made-up"}`))(w, r, m)
				},
			}})
			wantError(t, methods["CallTool"](t.Context(), c), tt.want)
			if n := w.count(http.MethodPost, "tools/list"); n != tt.lists {
				t.Errorf("pages asked for = %d, want %d", n, tt.lists)
			}
			if n := w.count(http.MethodPost, "tools/call"); n != tt.calls {
				t.Errorf("calls = %d, want %d", n, tt.calls)
			}
		})
	}
}

// silences are the places where a server may stop answering.
var silences = map[string]map[string]rawHandler{
	"discover":                            {"server/discover": hang},
	"initialize":                          {"initialize": hang},
	"initialized":                         {"notifications/initialized": hang},
	"call":                                {"tools/call": hang, "tools/list": hang},
	"body":                                {"tools/call": silentBody, "tools/list": silentBody},
	"the call and the notice of a cancel": {"tools/call": hang, "tools/list": hang, methodCancelled: hang},
	"a stream that only talks":            {"tools/call": chatter, "tools/list": chatter},
}

func silentBody(w http.ResponseWriter, r *http.Request, m message) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"jsonrpc":`)
	_ = http.NewResponseController(w).Flush()
	hang(w, r, m)
}

func chatter(w http.ResponseWriter, r *http.Request, m message) {
	startStream(w)
	event(w, `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":1,"progress":1}}`)
	hang(w, r, m)
}

// A call returns when its context ends, wherever the server went silent, and
// gives the context's own error. What the SDK sends after that holds the call
// up for 2 seconds at most, all together.
func TestContextEnds(t *testing.T) {
	const budget = 30 * time.Second
	for where, handlers := range silences {
		for name, do := range methods {
			t.Run(where+"/"+name+"/deadline", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					c, _ := bubbleClient(t, rawServer{session: "made-up", handlers: handlers})
					ctx, cancel := context.WithTimeout(t.Context(), budget)
					defer cancel()
					start := time.Now()
					wantError(t, do(ctx, c), context.DeadlineExceeded)
					if took := time.Since(start); took < budget || took > budget+2*time.Second {
						t.Errorf("the call took %v", took)
					}
				})
			})
			t.Run(where+"/"+name+"/cancel", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					c, _ := bubbleClient(t, rawServer{session: "made-up", handlers: handlers})
					ctx, cancel := context.WithCancel(t.Context())
					start := time.Now()
					go func() {
						synctest.Wait() // until the server is silent
						cancel()
					}()
					wantError(t, do(ctx, c), context.Canceled)
					if took := time.Since(start); took > 2*time.Second {
						t.Errorf("the call took %v", took)
					}
				})
			})
		}
	}
}

// The same when nothing is answered that the SDK sends after the call. This one
// runs in real time, since the SDK holds a lock over its close, which stops the
// time of a bubble.
func TestNothingIsAnsweredAfterTheCall(t *testing.T) {
	for name, do := range methods {
		t.Run(name, func(t *testing.T) {
			reached := make(chan struct{}, 1)
			silent := func(w http.ResponseWriter, r *http.Request, m message) {
				reached <- struct{}{}
				hang(w, r, m)
			}
			c, _ := testClient(t, rawServer{session: "made-up", handlers: map[string]rawHandler{
				rpcOf[name]: silent, methodCancelled: hang, http.MethodDelete: hang,
			}})
			c.closeWait = 50 * time.Millisecond
			ctx, cancel := context.WithCancel(t.Context())
			go func() { <-reached; cancel() }()
			start := time.Now()
			wantError(t, do(ctx, c), context.Canceled)
			// The SDK alone would wait 5 seconds for the close.
			if took := time.Since(start); took > 3*time.Second {
				t.Errorf("the call took %v", took)
			}
		})
	}
}

// A session is closed when its call was given up, too.
func TestCloseAfterTheContextEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		closed := ""
		c, _ := bubbleClient(t, rawServer{session: "made-up", handlers: map[string]rawHandler{
			"tools/call": hang,
			http.MethodDelete: func(_ http.ResponseWriter, r *http.Request, _ message) {
				closed = r.Header.Get("Mcp-Session-Id")
			},
		}})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		wantError(t, methods["CallTool"](ctx, c), context.DeadlineExceeded)
		if closed != "made-up" {
			t.Errorf("session closed = %q, want made-up", closed)
		}
	})
}

// A context that has ended sends nothing.
func TestContextHasEnded(t *testing.T) {
	c, w := testClient(t, rawServer{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, do := range methods {
		wantError(t, do(ctx, c), context.Canceled)
	}
	if got := w.requests(); len(got) != 0 {
		t.Errorf("requests = %v, want none", got)
	}
}

// A close that hangs holds the call up for 2 seconds and does not change its
// answer, not even when the deadline of the call passes meanwhile.
func TestCloseHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, w := bubbleClient(t, rawServer{session: "made-up", handlers: map[string]rawHandler{
			"tools/call": result(okResult), http.MethodDelete: hang,
		}})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		start := time.Now()
		got, err := call(ctx, c)
		if err != nil || len(got.Items) != 1 {
			t.Errorf("CallTool = %+v, %v", got, err)
		}
		if took := time.Since(start); took != 2*time.Second {
			t.Errorf("the call took %v, want 2s", took)
		}
		if n := w.count(http.MethodDelete, ""); n != 1 {
			t.Errorf("DELETE requests = %d, want 1", n)
		}
	})
}

// The SDK closes the session itself when the handshake fails. The call is not
// over then, but its close is bounded all the same. In real time, for the
// reason given at TestNothingIsAnsweredAfterTheCall.
func TestCloseHangsInTheHandshake(t *testing.T) {
	c, _ := testClient(t, rawServer{session: "made-up", handlers: map[string]rawHandler{
		"notifications/initialized": answer(401, "text/plain", "made-up"), http.MethodDelete: hang,
	}})
	c.closeWait = 50 * time.Millisecond
	start := time.Now()
	wantError(t, methods["CallTool"](t.Context(), c), &companymcp.TokenError{})
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the call took %v", took)
	}
}

// A stream that the server keeps open after the answer does not hold the call
// up.
func TestStreamGoesOnAfterTheAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := bubbleClient(t, rawServer{protocol: newProtocol, handlers: map[string]rawHandler{
			"tools/call": func(w http.ResponseWriter, r *http.Request, m message) {
				startStream(w)
				event(w, envelope(m.ID, "result", okResult))
				hang(w, r, m)
			},
		}})
		start := time.Now()
		if _, err := call(t.Context(), c); err != nil {
			t.Errorf("CallTool: %v", err)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("the call took %v", took)
		}
	})
}

// An answer of the SDK to the server that is still on its way does not hold the
// call up either.
func TestAnswerToTheServerHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := make(chan struct{})
		c, _ := bubbleClient(t, rawServer{session: "made-up", handlers: map[string]rawHandler{
			"": func(w http.ResponseWriter, r *http.Request, m message) {
				close(asked)
				hang(w, r, m)
			},
			"tools/call": func(w http.ResponseWriter, _ *http.Request, m message) {
				startStream(w)
				event(w, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
				<-asked
				event(w, envelope(m.ID, "result", okResult))
			},
		}})
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		start := time.Now()
		if _, err := call(ctx, c); err != nil {
			t.Errorf("CallTool: %v", err)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("the call took %v", took)
		}
	})
}

// lateContext is past its deadline and does not say so yet.
type lateContext struct{ context.Context }

func (lateContext) Deadline() (time.Time, bool) { return time.Now(), true }

// A connection that fails at the deadline is the deadline's failure, also when
// the context is a moment behind.
func TestDeadlineBeforeTheContextEnds(t *testing.T) {
	err := judge(lateContext{t.Context()}, errNotSent, exchange{}, testToken)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want %v", err, context.DeadlineExceeded)
	}
}

// A stream that could be taken up again is not (ADR 0023 decision 8).
func TestBrokenStreamIsNotRetried(t *testing.T) {
	for _, protocol := range []string{newProtocol, oldProtocol} {
		for _, broken := range []bool{false, true} {
			c, w := testClient(t, rawServer{protocol: protocol, handlers: map[string]rawHandler{
				"tools/call": func(w http.ResponseWriter, _ *http.Request, _ message) {
					startStream(w)
					_, _ = io.WriteString(w, "id: 1\nretry: 1\ndata:\n\n")
					_ = http.NewResponseController(w).Flush()
					if broken {
						panic(http.ErrAbortHandler)
					}
				},
			}})
			var want error = &companymcp.AnswerError{}
			if broken {
				want = &companymcp.UnreachableError{}
			}
			wantError(t, methods["CallTool"](t.Context(), c), want)
			if got := w.requests(); got[len(got)-1] != (seen{"POST", "tools/call"}) {
				t.Errorf("a request followed the broken stream: %v", got)
			}
		}
	}
}

// A server that asks for something gets no data, and its answer still counts.
func TestServerAsks(t *testing.T) {
	asks := map[string]string{
		"roots/list":             `{}`,
		"sampling/createMessage": `{"messages":[],"maxTokens":1}`,
		"elicitation/create":     `{"message":"made-up","requestedSchema":{"type":"object","properties":{}}}`,
	}
	for _, protocol := range []string{newProtocol, oldProtocol} {
		t.Run(protocol, func(t *testing.T) {
			answers := make(chan message, len(asks))
			c, _ := testClient(t, rawServer{protocol: protocol, handlers: map[string]rawHandler{
				"": func(w http.ResponseWriter, _ *http.Request, m message) {
					answers <- m
					// A server may refuse the answer: it says nothing of the call.
					w.WriteHeader(http.StatusServiceUnavailable)
				},
				"tools/call": func(w http.ResponseWriter, r *http.Request, m message) {
					startStream(w)
					for method, params := range asks {
						event(w, `{"jsonrpc":"2.0","id":"`+method+`","method":"`+method+`","params":`+params+`}`)
						select {
						case a := <-answers:
							if a.Result != nil || a.Error == nil {
								t.Errorf("%s was answered with %s", method, a.Result)
							}
						case <-r.Context().Done():
							return
						}
					}
					event(w, envelope(m.ID, "error", `{"code":1,"message":"made-up"}`))
				},
			}})
			wantError(t, methods["CallTool"](t.Context(), c), &companymcp.ServerError{Message: "made-up"})
		})
	}
}

// A server that keeps asking uses up the requests of the session, which ends
// the call.
func TestServerAsksForever(t *testing.T) {
	for _, protocol := range []string{newProtocol, oldProtocol} {
		t.Run(protocol, func(t *testing.T) {
			c, w := testClient(t, rawServer{protocol: protocol, session: "made-up", handlers: map[string]rawHandler{
				"tools/call": func(w http.ResponseWriter, r *http.Request, m message) {
					startStream(w)
					for i := range 100 {
						event(w, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"sampling/createMessage","params":{"messages":[],"maxTokens":1}}`, i))
					}
					hang(w, r, m)
				},
			}})
			ctx, cancel := context.WithTimeout(t.Context(), longWait)
			defer cancel()
			wantError(t, methods["CallTool"](ctx, c), &companymcp.AnswerError{})
			if n := len(w.requests()); n != maxRequests {
				t.Errorf("requests = %d, want %d", n, maxRequests)
			}
		})
	}
}

func TestUntrustedCertificate(t *testing.T) {
	var reached atomic.Int32
	c, w := testClient(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	w.transport().TLSClientConfig = nil
	for _, do := range methods {
		wantError(t, do(t.Context(), c), &companymcp.UnreachableError{})
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("requests served = %d, want 0", n)
	}
}

// Headers are bounded like bodies, by the transport itself.
func TestLargeHeader(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		srv := httptest.NewUnstartedServer(rawServer{protocol: newProtocol, handlers: map[string]rawHandler{
			"tools/call": func(w http.ResponseWriter, r *http.Request, m message) {
				w.Header().Set("Made-Up", strings.Repeat("x", 100<<10))
				result(okResult)(w, r, m)
			},
		}})
		srv.EnableHTTP2 = http2
		srv.StartTLS()
		c, _ := clientOf(t, srv)
		wantError(t, methods["CallTool"](t.Context(), c), &companymcp.UnreachableError{})
	}
}

// The token is found wherever the server repeats it, and nothing of that
// answer is returned (ADR 0023 decision 7).
func TestTokenEchoed(t *testing.T) {
	quoted, err := json.Marshal(testToken) // with < and > as escapes
	if err != nil {
		t.Fatal(err)
	}
	token := string(quoted)
	inJSON, err := json.Marshal(`{"n":1e999,"a":[{"b":` + strings.ReplaceAll(token, "/", `\/`) + `}]}`)
	if err != nil {
		t.Fatal(err)
	}
	longer := `"a ` + token[1:len(token)-1] + ` b"`
	calls := map[string]rawHandler{
		"text":          result(`{"content":[{"type":"text","text":"ok"},{"type":"text","text":` + longer + `}]}`),
		"JSON in text":  result(`{"content":[{"type":"text","text":` + string(inJSON) + `}]}`),
		"error text":    result(`{"isError":true,"content":[{"type":"text","text":` + longer + `}]}`),
		"resource":      result(`{"content":[{"type":"resource","resource":{"uri":"a","text":` + longer + `}}]}`),
		"structured":    result(`{"content":[],"structuredContent":{"a":[1,{"b":` + longer + `}]}}`),
		"member name":   result(`{"content":[],"structuredContent":[{` + longer + `:1}]}`),
		"only a string": result(`{"content":[],"structuredContent":` + token + `}`),
		"message":       member("error", `{"code":1,"message":`+longer+`}`),
	}
	for name, h := range calls {
		t.Run(name, func(t *testing.T) {
			c, _ := testClient(t, rawServer{protocol: newProtocol, handlers: map[string]rawHandler{"tools/call": h}})
			got, err := call(t.Context(), c)
			wantError(t, err, &companymcp.LeakError{})
			if !reflect.DeepEqual(got, companymcp.Answer{}) {
				t.Errorf("an answer came with the error: %+v", got)
			}
		})
	}
	lists := map[string]string{
		"name":        `{"name":` + token + `,"inputSchema":{}}`,
		"title":       `{"name":"a","inputSchema":{},"title":` + longer + `}`,
		"description": `{"name":"a","inputSchema":{},"description":` + longer + `}`,
		"schema":      `{"name":"a","inputSchema":{"properties":{"a":{"enum":["b",` + longer + `]}}}}`,
		"property":    `{"name":"a","inputSchema":{"properties":{` + longer + `:{}}}}`,
	}
	for name, tool := range lists {
		t.Run("list/"+name, func(t *testing.T) {
			c, _ := testClient(t, rawServer{protocol: newProtocol, handlers: map[string]rawHandler{
				"tools/list": result(`{"tools":[{"name":"ok","inputSchema":{}},` + tool + `]}`),
			}})
			got, err := c.ListTools(t.Context())
			wantError(t, err, &companymcp.LeakError{})
			if got != nil {
				t.Errorf("%d tools came with the error", len(got))
			}
		})
	}

	// Tokens that only show once the JSON is written: they span its structure,
	// or are a number.
	half, digits := "abcdefgh", "12345678"
	pair := `{"` + half + `":"` + half + `"}`
	written := []struct{ name, token, method, result string }{
		{"a member and its value", half + `":"` + half, "CallTool", `{"content":[],"structuredContent":` + pair + `}`},
		{"two elements", digits + "," + digits, "CallTool", `{"content":[],"structuredContent":[` + digits + `,` + digits + `]}`},
		{"a number", digits + digits, "CallTool", `{"content":[],"structuredContent":{"a":` + digits + digits + `}}`},
		{"a member and its value in a schema", half + `":"` + half, "ListTools", `{"tools":[{"name":"a","inputSchema":` + pair + `}]}`},
		{"a number in a schema", digits + digits, "ListTools", `{"tools":[{"name":"a","inputSchema":{"default":` + digits + digits + `}}]}`},
	}
	for _, tt := range written {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := testClient(t, rawServer{protocol: newProtocol, handlers: map[string]rawHandler{rpcOf[tt.method]: result(tt.result)}})
			c.base = c.base.(*watcher).base // the watcher wants the usual token
			c.token = &tt.token
			wantError(t, methods[tt.method](t.Context(), c), &companymcp.LeakError{})
		})
	}
}

// roundTrip is a RoundTripper made of a function.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// No URL but the configured one gets a request, and so the token.
func TestOtherURLIsRefused(t *testing.T) {
	const own = "https://mcp.example.com/a%2Fb"
	configured, err := url.Parse(own)
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	base := roundTrip(func(req *http.Request) (*http.Response, error) {
		sent++
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
	})
	for target, want := range map[string]int{
		own:                                    1,
		"http://mcp.example.com/a%2Fb":         0,
		"https://mcp.example.com:8443/a%2Fb":   0,
		"https://mcp.example.com.evil/a%2Fb":   0,
		"https://mcp.example.com/a/b":          0,
		"https://mcp.example.com/a%2Fb/":       0,
		"https://mcp.example.com/a%2Fb?":       0,
		"https://mcp.example.com/a%2Fb?x=1":    0,
		"https://user@mcp.example.com/a%2Fb":   0,
		"https://mcp.example.com/a%2Fb/../../": 0,
	} {
		sent = 0
		tr := newSessionTransport(t.Context(), func() {}, &Client{base: base, url: func() *url.URL { return configured }, token: &testToken})
		body := &closeCounter{Reader: strings.NewReader("{}")}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, body)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if (err == nil) != (want == 1) || sent != want {
			t.Errorf("%s: sent %d times, error %v; want %d", target, sent, err, want)
		}
		if err == nil {
			_ = resp.Body.Close()
		} else if body.closed == 0 {
			t.Errorf("%s: the body of the refused request was not closed", target)
		}
		if req.Header.Get("Authorization") != "" {
			t.Errorf("%s: the caller's request was changed", target)
		}
	}
}

type closeCounter struct {
	io.Reader
	closed int
}

func (c *closeCounter) Close() error { c.closed++; return nil }

func testOptions() Options {
	return Options{URL: "https://mcp.example.com/made-up", Token: config.NewSecret(testToken), UserAgent: testUA, Version: testVersion}
}

func TestNew(t *testing.T) {
	c, err := New(testOptions())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.closeWait != 2*time.Second {
		t.Errorf("closeWait = %v, want 2s", c.closeWait)
	}
	tr, ok := c.base.(*http.Transport)
	if !ok || tr == http.DefaultTransport || tr.MaxIdleConnsPerHost != 5 || tr.DisableCompression {
		t.Errorf("transport = %+v", c.base)
	}
	if tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("the certificate is not verified")
	}
}

func TestNewRefusesBadOptions(t *testing.T) {
	tests := map[string]func(*Options){
		"no token":    func(o *Options) { o.Token = config.Secret{} },
		"empty token": func(o *Options) { o.Token = config.NewSecret("") },
		"no URL":      func(o *Options) { o.URL = "" },
		"http":        func(o *Options) { o.URL = "http://made-up.example.com/" },
		"no host":     func(o *Options) { o.URL = "https:///made-up" },
		"user info":   func(o *Options) { o.URL = "https://made-up@example.com/" },
		"query":       func(o *Options) { o.URL = "https://example.com/?made-up" },
		"empty query": func(o *Options) { o.URL = "https://example.com/made-up?" },
		"fragment":    func(o *Options) { o.URL = "https://example.com/#made-up" },
		"not a URL":   func(o *Options) { o.URL = "https://example.com/made-up%zz" },
	}
	for name, change := range tests {
		o := testOptions()
		change(&o)
		c, err := New(o)
		if err == nil || c != nil {
			t.Errorf("%s: New = %v, %v; want nil and an error", name, c, err)
			continue
		}
		for _, bad := range []string{testToken, "made-up", "example.com"} {
			if strings.Contains(err.Error(), bad) {
				t.Errorf("%s: error %q holds %q", name, err, bad)
			}
		}
	}
}

// No verb prints the token or the URL, not even of a Client inside a value.
func TestClientPrintsItsTypeName(t *testing.T) {
	c, err := New(testOptions())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, v := range []any{c, *c, struct{ c *Client }{c}, struct{ c Client }{*c}, []any{c}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			got := fmt.Sprintf(verb, v)
			for _, bad := range []string{testToken, "example.com", fmt.Sprintf("%x", testToken), fmt.Sprintf("%x", "example.com")} {
				if strings.Contains(got, bad) {
					t.Errorf("%s of %T holds %q: %s", verb, v, bad, got)
				}
			}
		}
	}
	if got := fmt.Sprintf("%v %+v %#v", c, *c, c); got != "mcpclient.Client mcpclient.Client mcpclient.Client" {
		t.Errorf("printed %q", got)
	}
}

// Sessions at the same time do not share their bounds or their judgement.
func TestConcurrentCalls(t *testing.T) {
	var n atomic.Int32
	c, _ := testClient(t, rawServer{protocol: newProtocol, handlers: map[string]rawHandler{
		"tools/call": func(w http.ResponseWriter, r *http.Request, m message) {
			if n.Add(1)%2 == 0 {
				failure(1, "made-up")(w, r, m)
				return
			}
			result(okResult)(w, r, m)
		},
		"tools/list": pages(20, 100),
	}})
	var good, bad atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			switch _, err := call(t.Context(), c); {
			case err == nil:
				good.Add(1)
			case reflect.DeepEqual(err, &companymcp.ServerError{Message: "made-up"}):
				bad.Add(1)
			default:
				t.Errorf("CallTool: %v", err)
			}
		})
		wg.Go(func() {
			if tools, err := c.ListTools(t.Context()); err != nil || len(tools) != 20 {
				t.Errorf("ListTools = %d tools, %v", len(tools), err)
			}
		})
	}
	wg.Wait()
	if good.Load() != 5 || bad.Load() != 5 {
		t.Errorf("good = %d, bad = %d, want 5 and 5", good.Load(), bad.Load())
	}
}

// repositories is the store of the projects' repositories.
type repositories map[int64][]string

func (r repositories) Repositories(_ context.Context, id int64) ([]string, error) { return r[id], nil }

// The four cases of the ticket, with the proxy over the Client and the fake
// company MCP: a call that is refused sends no request at all.
func TestProxyOverClient(t *testing.T) {
	const shopID = 7
	f := &fakeMCP{}
	c, w := testClient(t, f.handler())
	p, err := companymcp.New(companymcp.Options{
		Server:       c,
		Repositories: repositories{shopID: {"acme/shop"}, projects.UnassignedID: {"acme/shop"}},
		Tools:        []string{testTool},
		RepoArg:      "repo",
		Clock:        clock.System{},
		Logger:       slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("companymcp.New: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	defs, err := p.Definitions(t.Context(), shopID)
	cancel()
	if runErr := <-done; err != nil || runErr != nil {
		t.Fatalf("Definitions: %v, Run: %v", err, runErr)
	}
	if got := slices.Collect(maps.Keys(defs)); !slices.Equal(got, []string{testTool}) {
		t.Errorf("tools offered = %q, want %q alone", got, testTool)
	}
	if defs, err := p.Definitions(t.Context(), projects.UnassignedID); err != nil || len(defs) != 0 {
		t.Errorf("Definitions of Unassigned = %v, %v", defs, err)
	}

	tests := []struct {
		name, tool, args string
		project          int64
		sent             bool
	}{
		{"allowed", testTool, `{"repo":"acme/shop","path":"main.go"}`, shopID, true},
		{"tool that is not allowed", "write_file", `{"repo":"acme/shop"}`, shopID, false},
		{"another repository", testTool, `{"repo":"acme/shop-api"}`, shopID, false},
		{"another letter case", testTool, `{"repo":"Acme/shop"}`, shopID, false},
		{"no repository", testTool, `{"path":"main.go"}`, shopID, false},
		{"Unassigned", testTool, `{"repo":"acme/shop"}`, projects.UnassignedID, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before, called := len(w.requests()), f.calls.Load()
			reply, err := p.Call(t.Context(), tt.project, tt.tool, json.RawMessage(tt.args))
			requests, calls := len(w.requests())-before, f.calls.Load()-called
			if tt.sent {
				if err != nil || reply.Text != "ok" || calls != 1 || requests == 0 {
					t.Errorf("Call = %+v, %v with %d requests and %d calls", reply, err, requests, calls)
				}
				return
			}
			var ue *companymcp.UserError
			if !errors.As(err, &ue) {
				t.Errorf("error = %v, want a *UserError", err)
			}
			if requests != 0 || calls != 0 {
				t.Errorf("requests = %d, calls = %d, want none", requests, calls)
			}
		})
	}
}
