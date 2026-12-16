package mcpsdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/investigator/adapters/mcpsdk"
)

// The protocols the tests speak: the last one with a handshake that clients
// in use send, and the stateless one, on which the SDK ties a call to its
// request.
const (
	legacyProtocol    = "2025-06-18"
	statelessProtocol = "2026-07-28"
)

// protocols are both of them, for the tests that run on each.
var protocols = []string{legacyProtocol, statelessProtocol}

// The fixed texts of ADR 0021 decision 3 the tests look for.
const (
	textEnded    = "This run has ended"
	textInternal = "internal error"
)

// testRun is the run newEndpoint opens.
var testRun = investigator.RunInfo{ID: 41, ProjectID: 7}

// syncBuffer is a bytes.Buffer the server's goroutines and the test share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lines decodes the JSON log lines without their time.
func (b *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()

	var out []map[string]any
	for line := range strings.Lines(b.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		delete(m, "time")
		out = append(out, m)
	}
	return out
}

// stepLog is a run's recorder.
type stepLog struct {
	mu    sync.Mutex
	steps []investigator.Step
}

func (s *stepLog) record(step investigator.Step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, step)
}

func (s *stepLog) all() []investigator.Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.steps)
}

// endpoint is the handler served on a listener of Listen, with one open run
// that has a token.
type endpoint struct {
	tools *investigator.Toolset
	runs  *investigator.Runs
	run   *investigator.Run
	token string
	steps *stepLog
	logs  *syncBuffer
	// url is the endpoint's, and origin the same without its path.
	url, origin string
	client      *http.Client
}

// newEndpoint serves the handler over tools. opts may change its options, and
// extra sees what the SDK got.
func newEndpoint(t *testing.T, tools []investigator.Tool, opts func(*mcpsdk.Options), extra ...mcp.Middleware) *endpoint {
	t.Helper()

	e := &endpoint{runs: investigator.NewRuns(), steps: &stepLog{}, logs: &syncBuffer{}}
	logger := slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var err error
	// The budget is longer than any test waits, so it never ends a call here.
	if e.tools, err = investigator.NewToolset(investigator.Options{Logger: logger, Timeout: time.Minute}, tools...); err != nil {
		t.Fatalf("NewToolset: %v", err)
	}
	e.run = e.runs.Open(t.Context(), testRun, e.steps.record)
	if e.token, err = e.run.IssueToken(); err != nil {
		t.Fatalf("IssueToken: %v", err)
	}

	ln, err := mcpsdk.Listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	e.url = mcpsdk.URL(ln)
	e.origin = strings.TrimSuffix(e.url, "/mcp")
	o := mcpsdk.Options{Toolset: e.tools, Runs: e.runs, Addr: mcpsdk.Addr(ln), Version: "test", Logger: logger}
	if opts != nil {
		opts(&o)
	}
	e.serve(t, ln, mcpsdk.NewHandlerWithMiddleware(o, extra...))
	return e
}

// message is one JSON-RPC message to send. params are the members of its
// params, without the braces.
type message struct {
	protocol, method, params string
	// tool is the tool's name of a tools/call, for the Mcp-Name header.
	tool string
	// meta are the members of _meta on the stateless protocol; empty means
	// the ones it requires.
	meta string
}

// toolCall is the message that calls tool with args, or without arguments
// when args is empty.
func toolCall(protocol, tool, args string) message {
	params := fmt.Sprintf(`"name":%q`, tool)
	if args != "" {
		params += `,"arguments":` + args
	}
	return message{protocol: protocol, method: "tools/call", tool: tool, params: params}
}

// request returns the POST of m with the run's token.
func (e *endpoint) request(ctx context.Context, t *testing.T, m message) *http.Request {
	t.Helper()

	params := m.params
	if m.protocol == statelessProtocol {
		meta := m.meta
		if meta == "" {
			meta = `"io.modelcontextprotocol/protocolVersion":"` + m.protocol + `",` +
				`"io.modelcontextprotocol/clientCapabilities":{}`
		}
		params = strings.TrimSuffix(`"_meta":{`+meta+`},`+params, ",")
	}
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":%q,"params":{%s}}`, m.method, params)
	req := e.post(ctx, t, body)
	req.Header.Set("Mcp-Protocol-Version", m.protocol)
	if m.protocol == statelessProtocol {
		req.Header.Set("Mcp-Method", m.method)
		if m.method == "tools/call" {
			req.Header.Set("Mcp-Name", m.tool)
		}
	}
	return req
}

// post returns a POST of body with the run's token and the headers the SDK
// asks for.
func (e *endpoint) post(ctx context.Context, t *testing.T, body string) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+e.token)
	return req
}

// answer is what the endpoint answered.
type answer struct {
	status int
	header http.Header
	body   string
}

// do sends req and reads the answer, which must be no-store, as every one is
// (ADR 0021 decision 8).
func (e *endpoint) do(t *testing.T, req *http.Request) answer {
	t.Helper()

	res, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("%s: %v", req.Method, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	if got := res.Header.Values("Cache-Control"); !slices.Equal(got, []string{"no-store"}) {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	return answer{status: res.StatusCode, header: res.Header, body: string(body)}
}

// result sends m and returns its JSON-RPC result.
func (e *endpoint) result(t *testing.T, m message) json.RawMessage {
	t.Helper()

	a := e.do(t, e.request(t.Context(), t, m))
	var res struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(a.body), &res); err != nil || a.status != http.StatusOK || res.Result == nil {
		t.Fatalf("%s: status %d, body %q; want a result", m.method, a.status, a.body)
	}
	if got := a.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("%s: Content-Type = %q, want application/json", m.method, got)
	}
	return res.Result
}

// toolResult returns the text and the error flag of a tools/call result,
// which must hold one text and no structured content (ADR 0021 decision 2).
func toolResult(t *testing.T, raw json.RawMessage) (string, bool) {
	t.Helper()

	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError           bool            `json:"isError"`
		StructuredContent json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Content) != 1 || res.Content[0].Type != "text" || res.StructuredContent != nil {
		t.Fatalf("result = %.300s, want one text and no structured content", raw)
	}
	return res.Content[0].Text, res.IsError
}

// tool returns a tool that takes anything and runs call.
func tool(name string, call func(context.Context) (investigator.Result, error)) investigator.Tool {
	return investigator.Tool{
		Name: name, InputSchema: json.RawMessage(`{"type":"object"}`),
		Call: func(ctx context.Context, _ investigator.RunInfo, _ json.RawMessage) (investigator.Result, error) {
			return call(ctx)
		},
	}
}

// echoTool answers its argument text as JSON, with the run it was called in.
func echoTool() investigator.Tool {
	return investigator.Tool{
		Name: "echo", Title: "Echo", Description: "Says it again.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`),
		Call: func(_ context.Context, _ investigator.RunInfo, raw json.RawMessage) (investigator.Result, error) {
			var args struct {
				Text string `json:"text"`
			}
			if err := investigator.DecodeArgs(raw, &args, "text"); err != nil {
				return investigator.Result{}, err
			}
			out, err := json.Marshal(map[string]any{"echo": args.Text})
			return investigator.JSONResult(out), err
		},
	}
}

// waitTool is a tool named "wait" that says on entered that it runs and on
// ended that its context has ended.
func waitTool() (wait investigator.Tool, entered, ended chan struct{}) {
	entered, ended = make(chan struct{}, 1), make(chan struct{}, 1)
	return tool("wait", func(ctx context.Context) (investigator.Result, error) {
		entered <- struct{}{}
		<-ctx.Done()
		ended <- struct{}{}
		return investigator.Result{}, ctx.Err()
	}), entered, ended
}

// sourceFunc is a source of definitions made of a function. Use a pointer to
// it: a function is not comparable.
type sourceFunc func(context.Context, investigator.RunInfo) (map[string]investigator.Definition, error)

func (f *sourceFunc) Definitions(ctx context.Context, run investigator.RunInfo) (map[string]investigator.Definition, error) {
	return (*f)(ctx, run)
}

// receive waits for a value of ch, and fails after 10 s, well before the
// budget of a call.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not happen within 10 s", what)
		panic("not reached")
	}
}

// TestToolsList checks that the endpoint lists exactly the tools of the set,
// as they declare themselves and marked as reading only, and that nothing of
// it may be cached or announces changes (ADR 0021 decisions 1 and 8). The
// order is the set's.
func TestToolsList(t *testing.T) {
	t.Parallel()

	tools := investigator.DocumentTools(docstools.NewFiltered(nil)) // listed, never called
	e := newEndpoint(t, tools, nil)

	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			type cacheable struct {
				TTLMs      *int   `json:"ttlMs"`
				CacheScope string `json:"cacheScope"`
			}
			private := func(method string, c cacheable) {
				t.Helper()
				if c.TTLMs == nil || *c.TTLMs != 0 || c.CacheScope != "private" {
					t.Errorf("%s: ttlMs %v, cacheScope %q; want 0 and private", method, c.TTLMs, c.CacheScope)
				}
			}
			var list struct {
				cacheable
				ResultType string `json:"resultType"`
				Tools      []struct {
					Name        string `json:"name"`
					Title       string `json:"title"`
					Description string `json:"description"`
					InputSchema any    `json:"inputSchema"`
					Annotations struct {
						ReadOnlyHint bool `json:"readOnlyHint"`
					} `json:"annotations"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(e.result(t, message{protocol: protocol, method: "tools/list"}), &list); err != nil {
				t.Fatal(err)
			}
			private("tools/list", list.cacheable)
			if protocol == statelessProtocol && list.ResultType != "complete" {
				t.Errorf("resultType = %q, want complete", list.ResultType)
			}
			var names []string
			for _, got := range list.Tools {
				names = append(names, got.Name)
				i := slices.IndexFunc(tools, func(want investigator.Tool) bool { return want.Name == got.Name })
				if i < 0 {
					continue
				}
				var schema any
				if err := json.Unmarshal(tools[i].InputSchema, &schema); err != nil {
					t.Fatal(err)
				}
				if got.Title != tools[i].Title || got.Description != tools[i].Description ||
					!reflect.DeepEqual(got.InputSchema, schema) {
					t.Errorf("%s is listed as %+v, want what the tool declares", got.Name, got)
				}
				if !got.Annotations.ReadOnlyHint {
					t.Errorf("%s has no readOnlyHint", got.Name)
				}
			}
			if want := []string{"search_docs", "get_doc"}; !slices.Equal(names, want) {
				t.Errorf("tools = %q, want %q", names, want)
			}

			hello := message{protocol: protocol, method: "server/discover"}
			if protocol == legacyProtocol {
				hello.method = "initialize"
				hello.params = `"protocolVersion":"` + protocol + `","capabilities":{},"clientInfo":{"name":"test","version":"0"}`
			}
			var server struct {
				cacheable
				Capabilities map[string]map[string]any `json:"capabilities"`
			}
			if err := json.Unmarshal(e.result(t, hello), &server); err != nil {
				t.Fatal(err)
			}
			if want := map[string]map[string]any{"tools": {}}; !reflect.DeepEqual(server.Capabilities, want) {
				t.Errorf("capabilities = %v, want tools only, without listChanged", server.Capabilities)
			}
			if hello.method == "server/discover" {
				private(hello.method, server.cacheable)
			}
		})
	}
}

// listedNames returns the tool names of a tools/list result and its cursor.
func listedNames(t *testing.T, raw json.RawMessage) (names []string, cursor string) {
	t.Helper()

	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
		NextCursor string `json:"nextCursor"`
	}
	if err := json.Unmarshal(raw, &list); err != nil || list.Tools == nil {
		t.Fatalf("result = %.300s, want a list of tools", raw)
	}
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	return names, list.NextCursor
}

// TestToolsListPerRun checks that a listing is made for the run of the
// request's token (ADR 0023 decision 5), and that it is one page whatever
// cursor the client names.
func TestToolsListPerRun(t *testing.T) {
	t.Parallel()

	code := sourceFunc(func(_ context.Context, run investigator.RunInfo) (map[string]investigator.Definition, error) {
		if run != testRun {
			return nil, nil
		}
		return map[string]investigator.Definition{"code": {
			Title: "Code", Description: "Reads code.", InputSchema: json.RawMessage(`{"type":"object","required":["repo"]}`),
		}}, nil
	})
	sourced := investigator.Tool{Name: "code", Source: &code, Call: echoTool().Call}
	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			e := newEndpoint(t, []investigator.Tool{sourced, echoTool()}, nil)
			for _, params := range []string{``, `"cursor":"bm90IG91cnM="`} {
				raw := e.result(t, message{protocol: protocol, method: "tools/list", params: params})
				names, cursor := listedNames(t, raw)
				if want := []string{"code", "echo"}; !slices.Equal(names, want) || cursor != "" {
					t.Errorf("params %q: tools %q, next cursor %q; want %q and none", params, names, cursor, want)
				}
				if want := `"inputSchema":{"type":"object","required":["repo"]}`; !strings.Contains(string(raw), want) {
					t.Errorf("params %q: result %s, want the source's schema", params, raw)
				}
			}

			run := e.runs.Open(t.Context(), investigator.RunInfo{ID: 42, ProjectID: 8}, nil)
			var err error
			if e.token, err = run.IssueToken(); err != nil {
				t.Fatal(err)
			}
			names, _ := listedNames(t, e.result(t, message{protocol: protocol, method: "tools/list"}))
			if want := []string{"echo"}; !slices.Equal(names, want) {
				t.Errorf("tools of the other run = %q, want %q", names, want)
			}
		})
	}

	t.Run("no params", func(t *testing.T) {
		t.Parallel()

		e := newEndpoint(t, []investigator.Tool{echoTool()}, nil)
		req := e.post(t.Context(), t, `{"jsonrpc":"2.0","id":7,"method":"tools/list"}`)
		req.Header.Set("Mcp-Protocol-Version", legacyProtocol)
		if a := e.do(t, req); a.status != http.StatusOK || !strings.Contains(a.body, `"name":"echo"`) {
			t.Errorf("status %d, body %q; want the list", a.status, a.body)
		}
	})

	t.Run("no tools", func(t *testing.T) {
		t.Parallel()

		e := newEndpoint(t, nil, nil)
		if names, _ := listedNames(t, e.result(t, message{protocol: legacyProtocol, method: "tools/list"})); len(names) != 0 {
			t.Errorf("tools = %q, want none", names)
		}
	})
}

// TestSDKHasNoTool checks that no tool is registered with the SDK (ADR 0023
// decision 5). The SDK refuses a call in its own words when a tool it knows
// asks for an argument in a header and the header is missing; here the call
// must reach the tool.
func TestSDKHasNoTool(t *testing.T) {
	t.Parallel()

	inHeader := echoTool()
	inHeader.InputSchema = json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","x-mcp-header":"Text"}}}`)
	e := newEndpoint(t, []investigator.Tool{inHeader}, nil)
	a := e.do(t, e.request(t.Context(), t, toolCall(statelessProtocol, "echo", `{"text":"a"}`)))
	if a.status != http.StatusOK || !strings.Contains(a.body, `{\"echo\":\"a\"}`) {
		t.Errorf("status %d, body %q; want the tool's answer", a.status, a.body)
	}
}

// bearerTransport sends every request with a run's token.
type bearerTransport struct {
	token string
	next  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// TestSDKClient checks the endpoint with the SDK's own client instead of
// requests built by hand.
func TestSDKClient(t *testing.T) {
	t.Parallel()

	e := newEndpoint(t, []investigator.Tool{echoTool()}, nil)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	cs, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint:             e.url,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: e.token, next: e.client.Transport}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer func() { _ = cs.Close() }()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "hello"}})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || res.IsError || text.Text != `{"echo":"hello"}` {
		t.Errorf("result = %+v, want the echo", res)
	}
}

// TestHTTPEqualsInProcess checks that a call gives the same text, error flag
// and step through the endpoint as through Toolset.Call, whatever happens to
// it, so the SDK answers no call in its own words (ADR 0021 decision 1).
func TestHTTPEqualsInProcess(t *testing.T) {
	t.Parallel()

	const secret = "made-up-Pa55-word-2" // #nosec G101 -- invented for the test
	tools := []investigator.Tool{
		echoTool(),
		tool("prose", func(context.Context) (investigator.Result, error) {
			return investigator.TextResult("<b>Tiếng Việt</b> &   password=\"" + secret + "\"\n"), nil
		}),
		tool("long", func(context.Context) (investigator.Result, error) {
			return investigator.TextResult(strings.Repeat("word ", 10_000)), nil
		}),
		tool("refuses", func(context.Context) (investigator.Result, error) {
			return investigator.Result{}, &investigator.UserError{Text: "try password=\"" + secret + "\""}
		}),
		tool("unfilterable", func(context.Context) (investigator.Result, error) {
			return investigator.JSONResult(json.RawMessage(`{"cut off`)), nil
		}),
		tool("fails", func(context.Context) (investigator.Result, error) {
			return investigator.Result{}, errors.New(secret)
		}),
		tool("panics", func(context.Context) (investigator.Result, error) { panic(secret) }),
	}
	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			for _, tt := range []struct {
				name, tool, args string
				want             investigator.Outcome
			}{
				{"good", "echo", `{"text":"a <b> & \"c\""}`, investigator.OutcomeOK},
				{"secret in the arguments", "echo", `{"text":"password=\"` + secret + `\""}`, investigator.OutcomeOK},
				{"text", "prose", `{}`, investigator.OutcomeOK},
				{"cut", "long", `{}`, investigator.OutcomeOK},
				{"no arguments", "prose", ``, investigator.OutcomeOK},
				{"null arguments", "prose", `null`, investigator.OutcomeOK},
				{"unknown tool", "no_such_tool", `{"text":"a"}`, investigator.OutcomeRefused},
				{"unknown field", "echo", `{"text":"a","more":1}`, investigator.OutcomeRefused},
				{"wrong type", "echo", `{"text":1}`, investigator.OutcomeRefused},
				{"missing field", "echo", `{}`, investigator.OutcomeRefused},
				{"missing arguments", "echo", ``, investigator.OutcomeRefused},
				{"not an object", "echo", `["a"]`, investigator.OutcomeRefused},
				{"member given twice", "echo", `{"text":"a","text":"b"}`, investigator.OutcomeRefused},
				{"refused by the tool", "refuses", `{}`, investigator.OutcomeRefused},
				{"failing filter", "unfilterable", `{}`, investigator.OutcomeDropped},
				{"fault", "fails", `{}`, investigator.OutcomeFailed},
				{"panic", "panics", `{}`, investigator.OutcomeFailed},
			} {
				t.Run(tt.name, func(t *testing.T) {
					t.Parallel()

					e := newEndpoint(t, tools, nil)
					text, isError := toolResult(t, e.result(t, toolCall(protocol, tt.tool, tt.args)))

					var inProcess stepLog
					run := e.runs.Open(t.Context(), testRun, inProcess.record)
					want := e.tools.Call(t.Context(), run, tt.tool, json.RawMessage(tt.args))

					if want.Outcome != tt.want {
						t.Fatalf("in process: outcome %q, want %q", want.Outcome, tt.want)
					}
					if text != want.Text || isError != want.IsError() {
						t.Errorf("endpoint: %.200q, isError %v; in process: %.200q, %v", text, isError, want.Text, want.IsError())
					}
					got, steps := e.steps.all(), inProcess.all()
					for _, s := range [][]investigator.Step{got, steps} {
						for i := range s {
							s[i].Duration = 0
						}
					}
					if len(got) != 1 || !slices.Equal(got, steps) {
						t.Errorf("endpoint steps %.300q, in process %.300q; want the same one", got, steps)
					}
					if strings.Contains(text+e.logs.String(), secret) {
						t.Errorf("the answer or the log holds the secret: %q, %s", text, e.logs.String())
					}
				})
			}
		})
	}
}

// TestUndecodableParams checks the requests the SDK refuses before it
// dispatches them (see NewHandler), such as a tool name that is a number:
// nothing is called, so there is no step, and nothing is logged.
func TestUndecodableParams(t *testing.T) {
	t.Parallel()

	const number = `"name":4815162342,"arguments":{"text":"a"}`
	mismatch := toolCall(statelessProtocol, "echo", `{"text":"a"}`)
	mismatch.tool = "other"
	noCapabilities := toolCall(statelessProtocol, "echo", `{"text":"a"}`)
	noCapabilities.meta = `"io.modelcontextprotocol/protocolVersion":"` + statelessProtocol + `"`
	for _, tt := range []struct {
		name string
		msg  message
	}{
		{"name is a number, " + legacyProtocol,
			message{protocol: legacyProtocol, method: "tools/call", tool: "echo", params: number}},
		{"name is a number, " + statelessProtocol,
			message{protocol: statelessProtocol, method: "tools/call", tool: "echo", params: number}},
		{"Mcp-Name names another tool", mismatch},
		{"no clientCapabilities", noCapabilities},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEndpoint(t, []investigator.Tool{echoTool()}, nil)
			a := e.do(t, e.request(t.Context(), t, tt.msg))
			var res struct {
				Error *struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(a.body), &res); err != nil || res.Error == nil {
				t.Errorf("status %d, body %q; want a JSON-RPC error", a.status, a.body)
			}
			if steps := e.steps.all(); len(steps) != 0 {
				t.Errorf("steps = %+v, want none", steps)
			}
			if logs := e.logs.String(); logs != "" {
				t.Errorf("log = %s, want nothing", logs)
			}
		})
	}
}

// TestClientGoneCancels checks that a client that goes away ends its call at
// once on both protocols, though the SDK ties a call to its request on the
// newer one only.
func TestClientGoneCancels(t *testing.T) {
	t.Parallel()

	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			wait, entered, ended := waitTool()
			steps := make(chan investigator.Step, 1)
			e := newEndpoint(t, []investigator.Tool{wait}, nil)
			run := e.runs.Open(t.Context(), testRun, func(s investigator.Step) { steps <- s })
			var err error
			if e.token, err = run.IssueToken(); err != nil {
				t.Fatal(err)
			}

			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			req := e.request(ctx, t, toolCall(protocol, "wait", `{}`))
			gone := make(chan error, 1)
			go func() {
				res, err := e.client.Do(req)
				if err == nil {
					_ = res.Body.Close()
				}
				gone <- err
			}()
			receive(t, entered, "the call")
			leave()
			if err := receive(t, gone, "the client's end"); !errors.Is(err, context.Canceled) {
				t.Errorf("the client got %v, want context.Canceled", err)
			}
			receive(t, ended, "the end of the call's context")
			if s := receive(t, steps, "the step"); s.Answer.Outcome != investigator.OutcomeCancelled {
				t.Errorf("outcome = %q, want %q", s.Answer.Outcome, investigator.OutcomeCancelled)
			}
		})
	}
}

// TestListingEnds checks that a source that waits stops when the client goes
// away and when the run ends, on both protocols.
func TestListingEnds(t *testing.T) {
	t.Parallel()

	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			entered, ended := make(chan struct{}, 1), make(chan struct{}, 1)
			waits := sourceFunc(func(ctx context.Context, _ investigator.RunInfo) (map[string]investigator.Definition, error) {
				entered <- struct{}{}
				<-ctx.Done()
				ended <- struct{}{}
				return nil, ctx.Err()
			})
			e := newEndpoint(t, []investigator.Tool{{Name: "code", Source: &waits, Call: echoTool().Call}, echoTool()}, nil)
			list := message{protocol: protocol, method: "tools/list"}

			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			req := e.request(ctx, t, list)
			gone := make(chan error, 1)
			go func() {
				res, err := e.client.Do(req)
				if err == nil {
					_ = res.Body.Close()
				}
				gone <- err
			}()
			receive(t, entered, "the listing")
			leave()
			if err := receive(t, gone, "the client's end"); !errors.Is(err, context.Canceled) {
				t.Errorf("the client got %v, want context.Canceled", err)
			}
			receive(t, ended, "the end of the listing's context")

			go func() {
				<-entered
				e.run.Close()
			}()
			names, _ := listedNames(t, e.result(t, list))
			if want := []string{"echo"}; !slices.Equal(names, want) {
				t.Errorf("tools = %q, want %q", names, want)
			}
		})
	}
}

// TestCloseDuringCall checks that a run that ends while the endpoint works for
// it answers that it ended, leaves no step, and that its token opens nothing
// from then on (ADR 0021 decision 6).
func TestCloseDuringCall(t *testing.T) {
	t.Parallel()

	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			wait, entered, _ := waitTool()
			e := newEndpoint(t, []investigator.Tool{wait}, nil)
			go func() {
				<-entered
				e.run.Close()
			}()
			text, isError := toolResult(t, e.result(t, toolCall(protocol, "wait", `{}`)))
			if text != textEnded || !isError {
				t.Errorf("result = %q, isError %v; want %q as an error", text, isError, textEnded)
			}
			if steps := e.steps.all(); len(steps) != 0 {
				t.Errorf("steps = %+v, want none", steps)
			}
			if a := e.do(t, e.request(t.Context(), t, toolCall(protocol, "wait", `{}`))); a.status != http.StatusUnauthorized {
				t.Errorf("status after the end = %d, want 401", a.status)
			}
		})
	}
}

// TestNoStream checks that no request keeps a stream open: a GET is refused
// and a subscriptions/listen ends by itself (ADR 0021 decision 8, as ADR 0014
// decision 2).
func TestNoStream(t *testing.T) {
	t.Parallel()

	e := newEndpoint(t, []investigator.Tool{echoTool()}, nil)
	get := e.post(t.Context(), t, "")
	get.Method, get.Body, get.ContentLength = http.MethodGet, nil, 0
	if a := e.do(t, get); a.status != http.StatusMethodNotAllowed {
		t.Errorf("GET: status %d, want 405", a.status)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := e.do(t, e.request(ctx, t, message{
		protocol: statelessProtocol, method: "subscriptions/listen", params: `"notifications":{"toolsListChanged":true}`,
	}))
	ack := strings.Index(a.body, `"notifications/subscriptions/acknowledged"`)
	result := strings.Index(a.body, `"result"`)
	if a.status != http.StatusOK || ack < 0 || result < ack {
		t.Errorf("subscriptions/listen: status %d, body %q; want the acknowledgment, then the result", a.status, a.body)
	}
}

// TestPanicInOtherMethod checks that a panic in a method that is no tool call
// answers a fixed error, is logged by its type only, and leaves the endpoint
// working.
func TestPanicInOtherMethod(t *testing.T) {
	t.Parallel()

	const marker = "PANIC-MARKER-3b7a"
	explode := func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				panic(marker)
			}
			return next(ctx, method, req)
		}
	}
	e := newEndpoint(t, []investigator.Tool{echoTool()}, nil, explode)
	a := e.do(t, e.request(t.Context(), t, message{protocol: legacyProtocol, method: "tools/list"}))
	if !strings.Contains(a.body, `"message":"`+textInternal+`"`) || strings.Contains(a.body, marker) {
		t.Errorf("body = %q, want the error %q", a.body, textInternal)
	}
	lines := e.logs.lines(t)
	if len(lines) != 1 || lines[0]["method"] != "tools/list" || lines[0]["panic"] != "string" {
		t.Errorf("log = %v, want one line with the method and the panic's type", lines)
	}
	if strings.Contains(e.logs.String(), marker) {
		t.Errorf("the log holds the panic value: %s", e.logs.String())
	}
	if _, isError := toolResult(t, e.result(t, toolCall(legacyProtocol, "echo", `{"text":"a"}`))); isError {
		t.Error("a call after the panic failed")
	}
}

// TestSDKSeesNoCredential checks that the SDK, and so any middleware or tool
// behind it, gets the request without its credential headers (ADR 0021
// decision 8).
func TestSDKSeesNoCredential(t *testing.T) {
	t.Parallel()

	var seen atomic.Pointer[http.Header]
	capture := func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			h := req.GetExtra().Header.Clone()
			seen.Store(&h)
			return next(ctx, method, req)
		}
	}
	e := newEndpoint(t, []investigator.Tool{echoTool()}, nil, capture)
	req := e.request(t.Context(), t, toolCall(legacyProtocol, "echo", `{"text":"a"}`))
	req.Header.Set("X-Api-Key", "oc_made-up")
	req.Header.Set("Cookie", "made_up=1")
	req.Header.Set("X-Other", "kept")
	if a := e.do(t, req); a.status != http.StatusOK {
		t.Fatalf("status = %d, body %q; want 200", a.status, a.body)
	}
	h := *seen.Load()
	if h.Get("X-Other") != "kept" {
		t.Errorf("the SDK saw the headers %v, want the others kept", h)
	}
	for _, name := range []string{"Authorization", "X-Api-Key", "Cookie"} {
		if len(h.Values(name)) != 0 {
			t.Errorf("the SDK saw %s", name)
		}
	}
}

// TestNewHandlerPanicsOnBadOptions checks that NewHandler refuses options it
// cannot run with, an address that is not the endpoint's included.
func TestNewHandlerPanicsOnBadOptions(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	tools, err := investigator.NewToolset(investigator.Options{Logger: logger}, echoTool())
	if err != nil {
		t.Fatal(err)
	}
	addr := func(s string) func(*mcpsdk.Options) {
		return func(o *mcpsdk.Options) { o.Addr = netip.MustParseAddrPort(s) }
	}
	for _, tt := range []struct {
		name   string
		edit   func(*mcpsdk.Options)
		panics bool
	}{
		{"good", func(*mcpsdk.Options) {}, false},
		{"no tool set", func(o *mcpsdk.Options) { o.Toolset = nil }, true},
		{"no runs", func(o *mcpsdk.Options) { o.Runs = nil }, true},
		{"no logger", func(o *mcpsdk.Options) { o.Logger = nil }, true},
		{"no address", func(o *mcpsdk.Options) { o.Addr = netip.AddrPort{} }, true},
		{"no port", addr("127.0.0.1:0"), true},
		{"every address", addr("0.0.0.0:8080"), true},
		{"another loopback address", addr("127.0.0.2:8080"), true},
		{"IPv6", addr("[::1]:8080"), true},
		{"negative body base", func(o *mcpsdk.Options) { o.BodyBase = -time.Second }, true},
		{"negative body rate", func(o *mcpsdk.Options) { o.BodyMinRate = -1 }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o := mcpsdk.Options{
				Toolset: tools, Runs: investigator.NewRuns(), Logger: logger,
				Addr: netip.MustParseAddrPort("127.0.0.1:8080"),
			}
			tt.edit(&o)
			defer func() {
				if got := recover() != nil; got != tt.panics {
					t.Errorf("panicked: %v, want %v", got, tt.panics)
				}
			}()
			mcpsdk.NewHandler(o)
		})
	}
}
