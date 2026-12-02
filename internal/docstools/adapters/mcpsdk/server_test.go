package mcpsdk_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/docstools/adapters/mcpsdk"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// textBusy is the answer of a call that got no slot or did not finish in
// its budget (ADR 0014 decision 7).
const textBusy = "The server is busy; try again"

// textInternal is the answer of a call that failed inside the server.
const textInternal = "internal error"

// partText is the text of document 1's one part. partMarker appears in it
// once.
const (
	partMarker = "PART-MARKER-5c1e"
	partText   = "# Restart\nRestart the worker with " + partMarker + ".\n"
)

// portDocs is a docstools.Docs whose answers a test may replace. By
// default it holds document 1 (indexed, one Markdown page) and finds one
// hit in it. It counts every call.
type portDocs struct {
	calls    atomic.Int64
	search   func(ctx context.Context, q string) ([]knowledge.Hit, error)
	document func(ctx context.Context, id int64) (knowledge.Document, error)
	text     func(ctx context.Context, id int64, from knowledge.TextCursor) ([]knowledge.TextPart, *knowledge.TextCursor, error)
}

func (d *portDocs) Search(ctx context.Context, q string) ([]knowledge.Hit, error) {
	d.calls.Add(1)
	if d.search != nil {
		return d.search(ctx, q)
	}
	return []knowledge.Hit{{
		DocumentID: 1, Name: "runbook.md", Type: knowledge.TypeMarkdown, Page: 1,
		Section: "Restart", Start: 0, End: len(partText),
		Snippet: []knowledge.Segment{{Text: "Restart the "}, {Text: "worker", Mark: true}},
	}}, nil
}

func (d *portDocs) Document(ctx context.Context, id int64) (knowledge.Document, error) {
	d.calls.Add(1)
	if d.document != nil {
		return d.document(ctx, id)
	}
	if id != 1 {
		return knowledge.Document{}, knowledge.ErrNotFound
	}
	return knowledge.Document{ID: 1, Name: "runbook.md", Type: knowledge.TypeMarkdown, State: knowledge.StateIndexed}, nil
}

func (d *portDocs) Text(ctx context.Context, id int64, from knowledge.TextCursor, _ int) ([]knowledge.TextPart, *knowledge.TextCursor, error) {
	d.calls.Add(1)
	if d.text != nil {
		return d.text(ctx, id, from)
	}
	if id != 1 {
		return nil, nil, knowledge.ErrNotFound
	}
	if from != (knowledge.TextCursor{}) && from != (knowledge.TextCursor{Page: 1}) {
		return nil, nil, fmt.Errorf("read: %w", knowledge.ErrBadRequest)
	}
	return []knowledge.TextPart{{
		Page: 1, Offset: 0, Text: partText,
		Headings:    []knowledge.Heading{{Offset: 0, Level: 1, Title: "Restart"}},
		OpenSection: "Restart",
	}}, nil, nil
}

// testRequestID is the request id every test request carries.
const testRequestID = "req-test-1"

// server is NewHandler over a portDocs, served on a test listener.
type server struct {
	docs *portDocs
	logs *syncBuffer
	url  string
}

// newServer serves NewHandlerWithMiddleware over docs with the fake checker
// of the middleware tests; opts may change the options.
func newServer(t *testing.T, docs *portDocs, opts func(*mcpsdk.HandlerOptions), extra ...mcp.Middleware) *server {
	t.Helper()
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	clk := &testClock{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	o := mcpsdk.HandlerOptions{
		Middleware: mcpsdk.MiddlewareOptions{
			PublicURL: testPublicURL,
			Checker:   &fakeChecker{},
			Limiter:   httpserver.NewRateLimiter(60, time.Minute, 10_000, clk),
			Logger:    logger,
		},
		Version: "test",
		Logger:  logger,
	}
	if opts != nil {
		opts(&o)
	}
	h := mcpsdk.NewHandlerWithMiddleware(docstools.New(docs), o, extra...)
	// As the router's request logger does.
	withID := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(logging.WithRequestID(r.Context(), testRequestID)))
	})
	srv := httptest.NewServer(withID)
	t.Cleanup(srv.Close)
	return &server{docs: docs, logs: logs, url: srv.URL}
}

// headerTransport adds fixed header lines to every request.
type headerTransport struct {
	header http.Header
}

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h.header {
		r.Header[k] = v
	}
	return http.DefaultTransport.RoundTrip(r)
}

// connect returns an SDK client session on s that sends header (by default
// the valid access token).
func (s *server) connect(t *testing.T, header http.Header) *mcp.ClientSession {
	t.Helper()
	if header == nil {
		header = http.Header{"Authorization": {"Bearer " + testToken}}
	}
	transport := &mcp.StreamableClientTransport{
		Endpoint:             s.url + "/mcp",
		HTTPClient:           &http.Client{Transport: headerTransport{header: header}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	cs, err := client.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call calls tool with args and fails on a protocol error.
func call(t *testing.T, cs *mcp.ClientSession, tool string, args any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", tool, err)
	}
	return res
}

// resultText returns the text of res's one content block.
func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("result has %d content blocks, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content is %T, want text", res.Content[0])
	}
	return tc.Text
}

// logLines decodes the JSON log lines in s.
func logLines(t *testing.T, s string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(s) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// TestToolList checks that the server lists exactly the two tools with the
// schemas of ADR 0014 decision 7, and advertises no listChanged and no
// logging (decision 2).
func TestToolList(t *testing.T) {
	t.Parallel()

	s := newServer(t, &portDocs{}, nil)
	cs := s.connect(t, nil)
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	type schema struct {
		Type                 string         `json:"type"`
		Properties           map[string]any `json:"properties"`
		Required             []string       `json:"required"`
		AdditionalProperties *bool          `json:"additionalProperties"`
	}
	want := map[string]struct{ props, required []string }{
		"search_docs": {props: []string{"limit", "query"}, required: []string{"query"}},
		"get_doc":     {props: []string{"doc", "offset", "page"}, required: []string{"doc"}},
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var sc schema
		if err := json.Unmarshal(raw, &sc); err != nil {
			t.Fatal(err)
		}
		w, ok := want[tool.Name]
		if !ok {
			continue
		}
		var props []string
		for k := range sc.Properties {
			props = append(props, k)
		}
		sort.Strings(props)
		if sc.Type != "object" || !slices.Equal(props, w.props) || !slices.Equal(sc.Required, w.required) {
			t.Errorf("%s schema = %s, want properties %v, required %v", tool.Name, raw, w.props, w.required)
		}
		if sc.AdditionalProperties == nil || *sc.AdditionalProperties {
			t.Errorf("%s schema accepts other properties: %s", tool.Name, raw)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not marked read-only", tool.Name)
		}
	}
	sort.Strings(names)
	if !slices.Equal(names, []string{"get_doc", "search_docs"}) {
		t.Errorf("tools = %v, want exactly get_doc and search_docs", names)
	}

	// The legacy handshake shows the capabilities.
	legacy, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{
			Endpoint:             s.url + "/mcp",
			HTTPClient:           &http.Client{Transport: headerTransport{header: http.Header{"Authorization": {"Bearer " + testToken}}}},
			MaxRetries:           -1,
			DisableStandaloneSSE: true,
		}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = legacy.Close() })
	init := legacy.InitializeResult()
	if init == nil {
		t.Fatal("no initialize result")
	}
	// Checked on the wire form: the Logging field is deprecated in the SDK.
	caps, err := json.Marshal(init.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	if string(caps) != `{"tools":{}}` {
		t.Errorf("capabilities = %s, want only tools, without listChanged", caps)
	}
	if init.ServerInfo == nil || init.ServerInfo.Name != "ops-copilot" || init.ServerInfo.Version != "test" {
		t.Errorf("server info = %+v, want ops-copilot test", init.ServerInfo)
	}
}

// TestSchemaErrors checks that argument-shape errors come from the SDK's
// schema check as isError results, without reaching docstools (ADR 0014
// decision 7).
func TestSchemaErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		tool string
		args any
	}{
		{"missing query", "search_docs", map[string]any{}},
		{"unknown argument", "search_docs", map[string]any{"query": "restart", "user": "someone"}},
		{"string limit", "search_docs", map[string]any{"query": "restart", "limit": "5"}},
		{"string doc", "get_doc", map[string]any{"doc": "1"}},
		{"missing doc", "get_doc", map[string]any{"page": 1}},
		{"unknown argument on get_doc", "get_doc", map[string]any{"doc": 1, "length": 5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t, &portDocs{}, nil)
			res := call(t, s.connect(t, nil), tt.tool, tt.args)
			if !res.IsError {
				t.Errorf("result is not an error: %q", resultText(t, res))
			}
			if n := s.docs.calls.Load(); n != 0 {
				t.Errorf("docstools reached the port %d times", n)
			}
		})
	}
}

// TestUserErrors checks that a docstools UserError is an isError result
// with its fixed text.
func TestUserErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		tool string
		args any
		want string
	}{
		{"blank query", "search_docs", map[string]any{"query": "   "},
			"The query is empty; give one or more words to search for"},
		{"limit out of range", "search_docs", map[string]any{"query": "restart", "limit": 21},
			"The limit must be between 1 and 20"},
		{"limit 0", "search_docs", map[string]any{"query": "restart", "limit": 0},
			"The limit must be between 1 and 20"},
		{"page 0", "get_doc", map[string]any{"doc": 1, "page": 0},
			"That position is not valid for document 1; start again without page and offset"},
		{"unknown document", "get_doc", map[string]any{"doc": 99}, "No document 99"},
		{"refused start", "get_doc", map[string]any{"doc": 1, "page": 2, "offset": 7},
			"That position is not valid for document 1; start again without page and offset"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t, &portDocs{}, nil)
			res := call(t, s.connect(t, nil), tt.tool, tt.args)
			if got := resultText(t, res); !res.IsError || got != tt.want {
				t.Errorf("result = %q (isError %v), want the error %q", got, res.IsError, tt.want)
			}
			if res.StructuredContent != nil {
				t.Errorf("error result carries structured content %v", res.StructuredContent)
			}
			if logs := s.logs.String(); logs != "" {
				t.Errorf("a UserError wrote a log line: %s", logs)
			}
		})
	}
}

// TestInternalError checks that any other error is the generic text: the
// error's text reaches neither the answer nor, with the arguments, the log.
func TestInternalError(t *testing.T) {
	t.Parallel()

	const queryMarker = "QUERY-MARKER-91d2"
	docs := &portDocs{search: func(context.Context, string) ([]knowledge.Hit, error) {
		return nil, errors.New("database is locked: STORE-DETAIL-77")
	}}
	s := newServer(t, docs, nil)
	res := call(t, s.connect(t, nil), "search_docs", map[string]any{"query": queryMarker})
	if got := resultText(t, res); !res.IsError || got != textInternal {
		t.Errorf("result = %q (isError %v), want %q", got, res.IsError, textInternal)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), "STORE-DETAIL") || strings.Contains(string(raw), "locked") {
		t.Errorf("answer holds the error's text: %s", raw)
	}
	logs := s.logs.String()
	if strings.Contains(logs, queryMarker) {
		t.Errorf("log holds the query: %s", logs)
	}
	var found bool
	for _, l := range logLines(t, logs) {
		// The line ties the fault to its request and credential, none of
		// which is a tool argument.
		if l["level"] == "ERROR" && l["tool"] == "search_docs" && l["request_id"] == testRequestID &&
			l["kind"] == "access_token" && l["credential_id"] == float64(7) {
			found = true
		}
	}
	if !found {
		t.Errorf("no error line with the tool, request id and credential: %s", logs)
	}

	// get_doc puts the document number, an argument, in its error's text:
	// the log keeps the cause's type and code, not the text.
	docs = &portDocs{document: func(context.Context, int64) (knowledge.Document, error) {
		return knowledge.Document{}, fmt.Errorf("knowledge: read: %w", codedError{code: 5})
	}}
	s = newServer(t, docs, nil)
	res = call(t, s.connect(t, nil), "get_doc", map[string]any{"doc": 4242})
	if got := resultText(t, res); !res.IsError || got != textInternal {
		t.Errorf("get_doc = %q (isError %v), want %q", got, res.IsError, textInternal)
	}
	logs = s.logs.String()
	if strings.Contains(logs, "4242") || strings.Contains(logs, "CODED-DETAIL") {
		t.Errorf("log holds the error's text or the document number: %s", logs)
	}
	found = false
	for _, l := range logLines(t, logs) {
		if l["level"] == "ERROR" && l["tool"] == "get_doc" && l["code"] == float64(5) {
			found = true
		}
	}
	if !found {
		t.Errorf("no error line with the tool and the cause's code: %s", logs)
	}
}

// codedError is a fault with a result code, as an SQLite error has.
type codedError struct{ code int }

func (e codedError) Error() string { return fmt.Sprintf("CODED-DETAIL (%d)", e.code) }

func (e codedError) Code() int { return e.code }

// TestPanicRecovered checks that a panicking tool answers the generic
// error, the process lives, and its slot is freed.
func TestPanicRecovered(t *testing.T) {
	t.Parallel()

	const queryMarker = "QUERY-MARKER-0b7a"
	var panicked atomic.Bool
	docs := &portDocs{}
	docs.search = func(context.Context, string) ([]knowledge.Hit, error) {
		if panicked.CompareAndSwap(false, true) {
			panic("tool fault " + queryMarker)
		}
		return nil, nil
	}
	s := newServer(t, docs, func(o *mcpsdk.HandlerOptions) { o.MaxInFlight = 1 })
	cs := s.connect(t, nil)
	res := call(t, cs, "search_docs", map[string]any{"query": queryMarker})
	if got := resultText(t, res); !res.IsError || got != textInternal {
		t.Errorf("panicking call = %q (isError %v), want %q", got, res.IsError, textInternal)
	}
	if raw, _ := json.Marshal(res); strings.Contains(string(raw), "tool fault") {
		t.Errorf("answer holds the panic: %s", raw)
	}
	if strings.Contains(s.logs.String(), queryMarker) {
		t.Errorf("log holds the panic value or the query: %s", s.logs.String())
	}

	// The one slot is free again and the server still answers.
	res = call(t, cs, "search_docs", map[string]any{"query": "restart"})
	if got := resultText(t, res); res.IsError || got != "No matches" {
		t.Errorf("call after the panic = %q (isError %v), want No matches", got, res.IsError)
	}
}

// TestGetDocResult checks get_doc's answer: Content is the formatted text,
// the structured content holds the part text once and no Body.
func TestGetDocResult(t *testing.T) {
	t.Parallel()

	s := newServer(t, &portDocs{}, nil)
	res := call(t, s.connect(t, nil), "get_doc", map[string]any{"doc": 1})
	text := resultText(t, res)
	if res.IsError || !strings.Contains(text, partText) || !strings.HasPrefix(text, "Document 1: runbook.md") {
		t.Errorf("text = %q (isError %v), want the formatted part", text, res.IsError)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), partMarker); n != 1 {
		t.Errorf("structured content holds the part text %d times, want once: %s", n, raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range out {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if want := []string{"doc", "first_page", "last_page", "name", "sections", "text"}; !slices.Equal(keys, want) {
		t.Errorf("structured keys = %v, want %v", keys, want)
	}
	var got mcpsdk.DocOut
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := mcpsdk.DocOut{Doc: 1, Name: "runbook.md", FirstPage: 1, LastPage: 1, Sections: []string{"Restart"}, Text: partText}
	if got.Doc != want.Doc || got.Name != want.Name || got.FirstPage != 1 || got.LastPage != 1 ||
		!slices.Equal(got.Sections, want.Sections) || got.Text != want.Text || got.Next != nil || got.MoreSections != 0 {
		t.Errorf("structured = %+v, want %+v", got, want)
	}
}

// TestSearchDocsResult checks search_docs' answer: Content is the
// formatted text, the structured content the same hits.
func TestSearchDocsResult(t *testing.T) {
	t.Parallel()

	s := newServer(t, &portDocs{}, nil)
	res := call(t, s.connect(t, nil), "search_docs", map[string]any{"query": "restart worker", "limit": 3})
	text := resultText(t, res)
	if res.IsError || !strings.Contains(text, "doc 1: runbook.md") {
		t.Errorf("text = %q (isError %v), want the formatted hit", text, res.IsError)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var got mcpsdk.SearchOut
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := []mcpsdk.HitOut{{Doc: 1, Name: "runbook.md", Page: 1, Section: "Restart", Snippet: "Restart the worker", Offset: 0}}
	if !slices.Equal(got.Hits, want) {
		t.Errorf("hits = %+v, want %+v", got.Hits, want)
	}

	// No hit: "No matches" and an empty list, not null.
	s = newServer(t, &portDocs{search: func(context.Context, string) ([]knowledge.Hit, error) { return nil, nil }}, nil)
	res = call(t, s.connect(t, nil), "search_docs", map[string]any{"query": "nothing"})
	raw, _ = json.Marshal(res.StructuredContent)
	if got := resultText(t, res); res.IsError || got != "No matches" || string(raw) != `{"hits":[]}` {
		t.Errorf("no hit = %q, %s; want No matches and an empty list", got, raw)
	}
}

// checkBusyLog checks that the log has a warn line naming tool, no error
// line, and not the marker.
func checkBusyLog(t *testing.T, logs, tool, marker string) {
	t.Helper()
	if strings.Contains(logs, marker) {
		t.Errorf("log holds the argument: %s", logs)
	}
	var warned bool
	for _, l := range logLines(t, logs) {
		if l["level"] == "ERROR" {
			t.Errorf("error-level line on a busy call: %v", l)
		}
		if l["level"] == "WARN" && l["tool"] == tool {
			warned = true
		}
	}
	if !warned {
		t.Errorf("no warn line naming %s: %s", tool, logs)
	}
}

// TestToolTimeoutBusy checks that a call that does not finish in its budget
// answers busy, whatever the port returned, with a warn line holding the
// tool name only.
func TestToolTimeoutBusy(t *testing.T) {
	t.Parallel()

	const queryMarker = "QUERY-MARKER-3f60"
	docs := &portDocs{search: func(ctx context.Context, _ string) ([]knowledge.Hit, error) {
		<-ctx.Done()
		// As SQLite does: the context's error, wrapped.
		return nil, fmt.Errorf("knowledge: search: interrupted (9): %w", ctx.Err())
	}}
	s := newServer(t, docs, func(o *mcpsdk.HandlerOptions) { o.ToolTimeout = 200 * time.Millisecond })
	start := time.Now()
	res := call(t, s.connect(t, nil), "search_docs", map[string]any{"query": queryMarker})
	if got := resultText(t, res); !res.IsError || got != textBusy {
		t.Errorf("result = %q (isError %v), want %q", got, res.IsError, textBusy)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("busy answer took %v", took)
	}
	checkBusyLog(t, s.logs.String(), "search_docs", queryMarker)
}

// TestMaxInFlightBusy checks that past MaxInFlight calls in flight, one more
// answers busy after its budget without reaching the port, and that it runs
// once a slot frees.
func TestMaxInFlightBusy(t *testing.T) {
	t.Parallel()

	const (
		inFlight    = 2
		queryMarker = "QUERY-MARKER-a48e"
	)
	release := make(chan struct{})
	entered := make(chan struct{}, inFlight)
	var holding atomic.Bool
	holding.Store(true)
	docs := &portDocs{}
	docs.search = func(context.Context, string) ([]knowledge.Hit, error) {
		if holding.Load() {
			entered <- struct{}{}
			<-release // holds its slot, whatever its budget says
		}
		return nil, nil
	}
	s := newServer(t, docs, func(o *mcpsdk.HandlerOptions) {
		o.MaxInFlight = inFlight
		o.ToolTimeout = 300 * time.Millisecond
	})
	cs := s.connect(t, nil)

	var wg sync.WaitGroup
	for range inFlight {
		wg.Go(func() {
			_, _ = cs.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "search_docs", Arguments: map[string]any{"query": "hold"}})
		})
	}
	for range inFlight {
		<-entered
	}

	start := time.Now()
	res := call(t, cs, "search_docs", map[string]any{"query": queryMarker})
	if got := resultText(t, res); !res.IsError || got != textBusy {
		t.Errorf("extra call = %q (isError %v), want %q", got, res.IsError, textBusy)
	}
	if took := time.Since(start); took < 300*time.Millisecond {
		t.Errorf("busy answer after %v, before the budget", took)
	}
	if n := docs.calls.Load(); n != inFlight {
		t.Errorf("port calls = %d, want %d: the extra call reached the port", n, inFlight)
	}
	checkBusyLog(t, s.logs.String(), "search_docs", queryMarker)

	holding.Store(false)
	close(release)
	wg.Wait()
	res = call(t, cs, "search_docs", map[string]any{"query": "again"})
	if got := resultText(t, res); res.IsError || got != "No matches" {
		t.Errorf("call after the slots freed = %q (isError %v), want No matches", got, res.IsError)
	}
}

// TestBudgetIncludesSlotWait checks that the wait for a slot and the work
// share one budget: a call that waits 0.6 of it for a slot, then works 0.6
// of it, answers busy although its work returned.
func TestBudgetIncludesSlotWait(t *testing.T) {
	t.Parallel()

	const budget = 500 * time.Millisecond
	work := budget * 6 / 10
	entered := make(chan struct{}, 2)
	docs := &portDocs{}
	docs.search = func(context.Context, string) ([]knowledge.Hit, error) {
		entered <- struct{}{}
		time.Sleep(work) // ignores the context: the work returns, late
		return nil, nil
	}
	s := newServer(t, docs, func(o *mcpsdk.HandlerOptions) {
		o.MaxInFlight = 1
		o.ToolTimeout = budget
	})
	cs := s.connect(t, nil)

	first := make(chan *mcp.CallToolResult, 1)
	go func() {
		res, _ := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "search_docs", Arguments: map[string]any{"query": "first"}})
		first <- res
	}()
	<-entered
	res := call(t, cs, "search_docs", map[string]any{"query": "second"})
	if got := resultText(t, res); !res.IsError || got != textBusy {
		t.Errorf("waiting call = %q (isError %v), want %q", got, res.IsError, textBusy)
	}
	if n := docs.calls.Load(); n != 2 {
		t.Errorf("port calls = %d, want 2: the waiting call should get the slot and work", n)
	}
	if r := <-first; r == nil || r.IsError {
		t.Errorf("first call = %+v, want its answer within its budget", r)
	}
}

// rawMCPPost opens a connection to url, sends a POST /mcp with the valid
// token, the headers the SDK requires, the declared length and the
// partial body, and returns the connection.
func rawMCPPost(t *testing.T, url string, length int, partial string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	req := fmt.Sprintf("POST /mcp HTTP/1.1\r\nHost: ops.example.test\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\nAccept: application/json, text/event-stream\r\n"+
		"Content-Length: %d\r\n\r\n%s", testToken, length, partial)
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	return conn
}

// TestStalledBodyAfterFirstByte checks that a body that stalls after its
// first byte answers 400 from the SDK with no net error text or address
// (ADR 0009 §2).
func TestStalledBodyAfterFirstByte(t *testing.T) {
	t.Parallel()

	s := newServer(t, &portDocs{}, func(o *mcpsdk.HandlerOptions) { smallBodyWindow(&o.Middleware) })
	conn := rawMCPPost(t, s.url, 200, `{"jsonrpc"`)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", resp.StatusCode, body)
	}
	host, _, _ := net.SplitHostPort(strings.TrimPrefix(s.url, "http://"))
	for _, bad := range []string{"tcp", host, "timeout", "i/o"} {
		if strings.Contains(string(body), bad) {
			t.Errorf("body %q holds %q", body, bad)
		}
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// TestNonLoopbackHost checks that the SDK's localhost protection is off: a
// request on a loopback listener with the public host name is served (ADR
// 0014 decision 2), with no-store.
func TestNonLoopbackHost(t *testing.T) {
	t.Parallel()

	s := newServer(t, &portDocs{}, nil)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	conn := rawMCPPost(t, s.url, len(body), body)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(got), "search_docs") {
		t.Errorf("status = %d, body %s; want the tool list", resp.StatusCode, got)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	// JSONResponse (ADR 0014 decision 2): a JSON answer, not a stream.
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

// TestToolSeesNoCredential checks that a tool's request holds no
// Authorization, X-Api-Key or Cookie header, for either credential (ADR
// 0014 decision 4).
func TestToolSeesNoCredential(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		header http.Header
	}{
		{"token", http.Header{"Authorization": {"Bearer " + testToken}, "Cookie": {"__Host-oc_session=synthetic"}}},
		{"key in x-api-key", http.Header{"X-Api-Key": {testKey}, "Cookie": {"__Host-oc_session=synthetic"}}},
		{"key as bearer", http.Header{"Authorization": {"Bearer " + testKey}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var seenHeader http.Header
			capture := func(next mcp.MethodHandler) mcp.MethodHandler {
				return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
					if method == "tools/call" {
						mu.Lock()
						if extra := req.GetExtra(); extra != nil {
							seenHeader = extra.Header.Clone()
						}
						mu.Unlock()
					}
					return next(ctx, method, req)
				}
			}
			s := newServer(t, &portDocs{}, nil, capture)
			res := call(t, s.connect(t, tt.header), "search_docs", map[string]any{"query": "restart"})
			if res.IsError {
				t.Fatalf("call failed: %q", resultText(t, res))
			}
			mu.Lock()
			defer mu.Unlock()
			if seenHeader == nil || seenHeader.Get("Content-Type") == "" {
				t.Fatalf("the tool saw no request header: %v", seenHeader)
			}
			for _, h := range []string{"Authorization", "X-Api-Key", "Cookie"} {
				if v := seenHeader.Values(h); len(v) != 0 {
					t.Errorf("the tool saw %s", h)
				}
			}
		})
	}
}

// TestNewHandlerPanicsOnBadOptions checks that NewHandler refuses options
// it cannot run with.
func TestNewHandlerPanicsOnBadOptions(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	clk := &testClock{}
	good := mcpsdk.HandlerOptions{
		Middleware: mcpsdk.MiddlewareOptions{
			PublicURL: testPublicURL, Checker: &fakeChecker{},
			Limiter: httpserver.NewRateLimiter(60, time.Minute, 10_000, clk), Logger: logger,
		},
		Logger: logger,
	}
	tools := docstools.New(&portDocs{})
	for _, tt := range []struct {
		name  string
		tools *docstools.Tools
		edit  func(*mcpsdk.HandlerOptions)
	}{
		{"nil tools", nil, func(*mcpsdk.HandlerOptions) {}},
		{"nil logger", tools, func(o *mcpsdk.HandlerOptions) { o.Logger = nil }},
		{"negative timeout", tools, func(o *mcpsdk.HandlerOptions) { o.ToolTimeout = -time.Second }},
		{"negative in flight", tools, func(o *mcpsdk.HandlerOptions) { o.MaxInFlight = -1 }},
		{"bad middleware", tools, func(o *mcpsdk.HandlerOptions) { o.Middleware.Checker = nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			o := good
			tt.edit(&o)
			defer func() {
				if recover() == nil {
					t.Error("NewHandler did not panic")
				}
			}()
			mcpsdk.NewHandler(tt.tools, o)
		})
	}
	mcpsdk.NewHandler(tools, good) // the good options do not panic
}

// TestDefaults pins the values of ADR 0014 decisions 3 and 7.
func TestDefaults(t *testing.T) {
	t.Parallel()

	if mcpsdk.DefaultToolTimeout != 10*time.Second {
		t.Errorf("DefaultToolTimeout = %v, want 10s", mcpsdk.DefaultToolTimeout)
	}
	if mcpsdk.DefaultMaxInFlight != 4 {
		t.Errorf("DefaultMaxInFlight = %d, want 4", mcpsdk.DefaultMaxInFlight)
	}
}

// TestPanicInOtherMethod checks that the recovery covers every method, not
// only tools/call (ADR 0014 decision 7): a panic in tools/list answers the
// JSON-RPC error "internal error", is logged once with its method, and the
// server goes on answering.
func TestPanicInOtherMethod(t *testing.T) {
	t.Parallel()

	const panicMarker = "PANIC-MARKER-6d2c"
	var panicked atomic.Bool
	explode := func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" && panicked.CompareAndSwap(false, true) {
				panic(panicMarker)
			}
			return next(ctx, method, req)
		}
	}
	s := newServer(t, &portDocs{}, nil, explode)
	cs := s.connect(t, nil)
	_, err := cs.ListTools(t.Context(), nil)
	if err == nil || !strings.Contains(err.Error(), textInternal) || strings.Contains(err.Error(), panicMarker) {
		t.Errorf("tools/list error = %v, want %q without the panic value", err, textInternal)
	}
	var lines int
	for _, l := range logLines(t, s.logs.String()) {
		if l["msg"] == "mcp: handler panicked" {
			lines++
			if l["method"] != "tools/list" {
				t.Errorf("panic line method = %v, want tools/list", l["method"])
			}
		}
	}
	if lines != 1 {
		t.Errorf("%d panic lines, want 1: %s", lines, s.logs.String())
	}
	if strings.Contains(s.logs.String(), panicMarker) {
		t.Errorf("log holds the panic value: %s", s.logs.String())
	}
	res := call(t, cs, "search_docs", map[string]any{"query": "restart"})
	if res.IsError {
		t.Errorf("call after the panic failed: %q", resultText(t, res))
	}
}

// TestPanicStackHoldsNoArgument checks that the panic line's stack prints
// no argument words (ADR 0014 decision 7): a panic under get_doc for
// document 11259375 (0xabcdef) leaves neither form of the number in the
// log.
func TestPanicStackHoldsNoArgument(t *testing.T) {
	t.Parallel()

	const doc = 0xabcdef
	docs := &portDocs{document: func(_ context.Context, id int64) (knowledge.Document, error) {
		seen := make([]bool, 1)
		seen[id] = true // index out of range: a runtime error, deep under get_doc
		return knowledge.Document{}, nil
	}}
	s := newServer(t, docs, nil)
	res := call(t, s.connect(t, nil), "get_doc", map[string]any{"doc": doc})
	if got := resultText(t, res); !res.IsError || got != textInternal {
		t.Errorf("result = %q (isError %v), want %q", got, res.IsError, textInternal)
	}
	logs := s.logs.String()
	if !strings.Contains(logs, "mcp: handler panicked") || !strings.Contains(logs, "docstools.(*Tools).GetDoc") {
		t.Fatalf("no panic line with a stack: %s", logs)
	}
	for _, bad := range []string{"abcdef", "ABCDEF", "11259375"} {
		if strings.Contains(logs, bad) {
			t.Errorf("log holds the document number as %q: %s", bad, logs)
		}
	}
}

// TestGetDocMapping checks the get_doc mapping both ways: page and offset
// reach the library as its cursor, and the part's pages and next start
// come back in the structured content.
func TestGetDocMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args map[string]any
		want knowledge.TextCursor
	}{
		{"page and offset", map[string]any{"doc": 1, "page": 3, "offset": 120}, knowledge.TextCursor{Page: 3, Offset: 120}},
		{"page only", map[string]any{"doc": 1, "page": 3}, knowledge.TextCursor{Page: 3}},
		{"offset only", map[string]any{"doc": 1, "offset": 120}, knowledge.TextCursor{Offset: 120}},
		{"neither", map[string]any{"doc": 1}, knowledge.TextCursor{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var mu sync.Mutex
			var got []knowledge.TextCursor
			docs := &portDocs{text: func(_ context.Context, _ int64, from knowledge.TextCursor) ([]knowledge.TextPart, *knowledge.TextCursor, error) {
				mu.Lock()
				got = append(got, from)
				mu.Unlock()
				return []knowledge.TextPart{
					{Page: 3, Offset: 120, Text: "end of page three\n"},
					{Page: 4, Offset: 0, Text: "all of page four\n"},
				}, &knowledge.TextCursor{Page: 5, Offset: 17}, nil
			}}
			s := newServer(t, docs, nil)
			res := call(t, s.connect(t, nil), "get_doc", tt.args)
			if res.IsError {
				t.Fatalf("get_doc failed: %q", resultText(t, res))
			}
			mu.Lock()
			if len(got) != 1 || got[0] != tt.want {
				t.Errorf("library read from %v, want %v", got, tt.want)
			}
			mu.Unlock()
			raw, _ := json.Marshal(res.StructuredContent)
			var out mcpsdk.DocOut
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			if out.FirstPage != 3 || out.LastPage != 4 || out.Next == nil || *out.Next != (mcpsdk.CursorOut{Page: 5, Offset: 17}) {
				t.Errorf("structured = %s, want pages 3 to 4 and next {5 17}", raw)
			}
			if text := resultText(t, res); !strings.Contains(text, "page 5, offset 17") {
				t.Errorf("text does not name the next start: %q", text)
			}
		})
	}
}

// structuredMaxChars bounds the structured content of a worst-case result
// as a client serializes it. The 32,000-character rule covers the text
// content only (ADR 0014 decision 7); this pins what the structured form
// costs, so a change that grows it is seen.
const structuredMaxChars = 64000

// clientJSONChars returns the length in characters of v serialized as a
// JavaScript client would (no HTML escaping).
func clientJSONChars(t *testing.T, v any) int {
	t.Helper()
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	return utf8.RuneCountInString(strings.TrimSuffix(b.String(), "\n"))
}

// TestResultSizeWorstCase pins both sizes of a worst-case result: the text
// content within 32,000 characters, the structured content over it but
// within structuredMaxChars. The get_doc part has a heading on every line,
// so its section list is shortened, and more_sections equals the count
// the text gives. Measured: get_doc 31,993 and 62,092 characters,
// search_docs 24,842 and 47,501.
func TestResultSizeWorstCase(t *testing.T) {
	t.Parallel()

	quotes := func(n int) string { return strings.Repeat(`"`, n) }
	line := quotes(10) + "\n"
	n := (docstools.PartMax - 10) / len(line)
	var headings []knowledge.Heading
	for i := range n {
		headings = append(headings, knowledge.Heading{Offset: i * len(line), Level: 2, Title: quotes(10)})
	}
	part := knowledge.TextPart{Page: 1, Text: strings.Repeat(line, n), Headings: headings, OpenSection: quotes(10)}
	var hits []knowledge.Hit
	for i := range docstools.LimitMax {
		hits = append(hits, knowledge.Hit{
			DocumentID: int64(i + 1), Name: quotes(255), Type: knowledge.TypeMarkdown, Page: 1,
			Section: quotes(1000), Snippet: []knowledge.Segment{{Text: quotes(5000)}},
		})
	}
	docs := &portDocs{
		text: func(context.Context, int64, knowledge.TextCursor) ([]knowledge.TextPart, *knowledge.TextCursor, error) {
			return []knowledge.TextPart{part}, nil, nil
		},
		search: func(context.Context, string) ([]knowledge.Hit, error) { return hits, nil },
	}
	s := newServer(t, docs, nil)
	cs := s.connect(t, nil)

	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"get_doc", map[string]any{"doc": 1}},
		{"search_docs", map[string]any{"query": "quotes", "limit": docstools.LimitMax}},
	} {
		res := call(t, cs, c.tool, c.args)
		if res.IsError {
			t.Fatalf("%s failed: %q", c.tool, resultText(t, res))
		}
		text := utf8.RuneCountInString(resultText(t, res))
		structured := clientJSONChars(t, res.StructuredContent)
		t.Logf("%s: text %d characters, structured %d characters", c.tool, text, structured)
		if text > docstools.ResultMaxChars {
			t.Errorf("%s: text is %d characters, over %d", c.tool, text, docstools.ResultMaxChars)
		}
		if structured <= docstools.ResultMaxChars || structured > structuredMaxChars {
			t.Errorf("%s: structured content is %d characters, want over %d and at most %d",
				c.tool, structured, docstools.ResultMaxChars, structuredMaxChars)
		}
		if c.tool != "get_doc" {
			continue
		}
		raw, _ := json.Marshal(res.StructuredContent)
		var out mcpsdk.DocOut
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`- and (\d+) more sections\n`).FindStringSubmatch(resultText(t, res))
		if m == nil {
			t.Fatal("the text does not shorten the section list")
		}
		// A heading at the part's start: no separate open section, so n titles.
		if want, _ := strconv.Atoi(m[1]); out.MoreSections != want || len(out.Sections)+want != n {
			t.Errorf("more_sections = %d with %d titles, want %d of %d", out.MoreSections, len(out.Sections), want, n)
		}
	}
}

// protocolTransport records the protocol version header of every request
// and sends the valid access token.
type protocolTransport struct {
	mu       sync.Mutex
	versions []string
}

func (p *protocolTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	p.versions = append(p.versions, r.Header.Get("Mcp-Protocol-Version"))
	p.mu.Unlock()
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+testToken)
	return http.DefaultTransport.RoundTrip(r)
}

// TestClientGoneEndsCall checks that on the 2026-07-28 protocol a client
// that goes away mid-call ends the call's context at once, well before its
// budget (PropagateRequestCancellation, ADR 0014 decision 2), and that the
// call is logged at debug, not as busy.
func TestClientGoneEndsCall(t *testing.T) {
	t.Parallel()

	const budget = 5 * time.Second
	entered := make(chan struct{})
	ended := make(chan time.Time, 1)
	docs := &portDocs{search: func(ctx context.Context, _ string) ([]knowledge.Hit, error) {
		close(entered)
		<-ctx.Done()
		ended <- time.Now()
		return nil, fmt.Errorf("knowledge: search: %w", ctx.Err())
	}}
	s := newServer(t, docs, func(o *mcpsdk.HandlerOptions) { o.ToolTimeout = budget })
	pt := &protocolTransport{}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{
			Endpoint: s.url + "/mcp", HTTPClient: &http.Client{Transport: pt},
			MaxRetries: -1, DisableStandaloneSSE: true,
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "search_docs", Arguments: map[string]any{"query": "hold"}})
	}()
	<-entered
	gone := time.Now()
	cancel()
	<-done
	select {
	case at := <-ended:
		if d := at.Sub(gone); d > budget/5 {
			t.Errorf("the call's context ended %v after the client left, want well before the %v budget", d, budget)
		}
	case <-time.After(budget + 2*time.Second):
		t.Fatal("the call's context never ended")
	}

	pt.mu.Lock()
	last := pt.versions[len(pt.versions)-1]
	pt.mu.Unlock()
	if last != "2026-07-28" {
		t.Fatalf("the call was sent with protocol %q, want 2026-07-28", last)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		var debug, warn int
		for _, l := range logLines(t, s.logs.String()) {
			switch {
			case l["level"] == "DEBUG" && l["msg"] == "mcp: tool call ended with its request" && l["tool"] == "search_docs":
				debug++
			case l["level"] == "WARN" || l["level"] == "ERROR":
				warn++
			}
		}
		if debug == 1 && warn == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("log has %d debug and %d warn or error lines, want 1 and 0: %s", debug, warn, s.logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
