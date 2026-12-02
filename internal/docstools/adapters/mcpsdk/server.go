package mcpsdk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// Defaults of HandlerOptions (ADR 0014 decisions 3 and 7).
const (
	// DefaultToolTimeout is the budget of one tool call, the wait for a
	// slot included.
	DefaultToolTimeout = 10 * time.Second
	// DefaultMaxInFlight is the most tool calls running at once across
	// the process.
	DefaultMaxInFlight = 4
)

// The tool names (ADR 0002 §12, ADR 0014 decision 7).
const (
	toolSearchDocs = "search_docs"
	toolGetDoc     = "get_doc"
)

// The fixed texts of a tool call that did not get a docstools answer (ADR
// 0014 decision 7).
const (
	textBusy     = "The server is busy; try again"
	textInternal = "internal error"
)

// methodCallTool is the MCP method of a tool call.
const methodCallTool = "tools/call"

// errInternal answers a method other than a tool call that panicked. The
// SDK sends its text to the client.
var errInternal = errors.New(textInternal)

// HandlerOptions configures NewHandler.
type HandlerOptions struct {
	// Middleware configures the /mcp middleware in front of the SDK.
	Middleware MiddlewareOptions
	// Version is the server version the SDK reports to clients.
	Version string
	// Logger receives tool faults, busy calls and recovered panics, never
	// a tool's arguments.
	Logger *slog.Logger
	// ToolTimeout is the budget of one tool call, started when it reaches
	// the tool's handler; the wait for a slot counts against it. 0 means
	// DefaultToolTimeout.
	ToolTimeout time.Duration
	// MaxInFlight is the most tool calls running at once. 0 means
	// DefaultMaxInFlight.
	MaxInFlight int
}

// NewHandler returns the /mcp handler: the MCP SDK's streamable HTTP
// handler serving search_docs and get_doc from t, behind Middleware (ADR
// 0014 decisions 2, 3 and 7).
//
// One mcp.Server serves every request. It advertises the tools capability
// without listChanged and no logging, and sends no keep-alive, so no
// request opens a stream (decision 2). The handler is stateless, answers
// JSON, reads at most maxBody bytes, has the SDK's localhost protection off
// (the Middleware's Origin check does that job) and ties each call to its
// HTTP request on the protocols that allow it. Neither the server nor the
// handler logs through the SDK.
//
// A receiving middleware recovers panics for every method: a tool call
// answers the "internal error" result, any other method the JSON-RPC error
// "internal error", and the process lives.
//
// NewHandler panics when t or Logger is nil, ToolTimeout or MaxInFlight is
// negative, or Middleware panics on o.Middleware.
func NewHandler(t *docstools.Tools, o HandlerOptions) http.Handler {
	return newHandler(t, o)
}

// newHandler is NewHandler with extra receiving middleware, added inside the
// panic recovery; tests use it to see what a tool sees.
func newHandler(t *docstools.Tools, o HandlerOptions, extra ...mcp.Middleware) http.Handler {
	if t == nil || o.Logger == nil || o.ToolTimeout < 0 || o.MaxInFlight < 0 {
		panic(fmt.Sprintf("mcpsdk: invalid HandlerOptions: tools %v, logger %v, tool timeout %v, max in flight %d",
			t != nil, o.Logger != nil, o.ToolTimeout, o.MaxInFlight))
	}
	timeout, inFlight := o.ToolTimeout, o.MaxInFlight
	if timeout == 0 {
		timeout = DefaultToolTimeout
	}
	if inFlight == 0 {
		inFlight = DefaultMaxInFlight
	}
	h := &toolHandlers{
		tools:   t,
		log:     o.Logger,
		timeout: timeout,
		slots:   make(chan struct{}, inFlight),
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "ops-copilot", Version: o.Version}, &mcp.ServerOptions{
		Logger:       nil,
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		KeepAlive:    0,
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:  toolSearchDocs,
		Title: "Search documents",
		Description: "Search the documents of the Ops Copilot knowledge library. Each hit names the " +
			"document (doc N), its page and section, a snippet, and the page and offset to pass to " +
			"get_doc to read from where it matched.",
		Annotations: readOnly("Search documents"),
	}, h.searchDocs)
	mcp.AddTool(srv, &mcp.Tool{
		Name:  toolGetDoc,
		Title: "Read a document",
		Description: "Read one part of a document's text, at most 24,000 bytes, from its start or " +
			"from a page and offset. The answer names the pages and sections it covers and, when " +
			"more text follows, the page and offset to pass to read the next part.",
		Annotations: readOnly("Read a document"),
	}, h.getDoc)
	srv.AddReceivingMiddleware(extra...)
	srv.AddReceivingMiddleware(h.recoverPanics)

	sdk := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		MaxRequestBodyBytes:          maxBody,
		DisableLocalhostProtection:   true,
		PropagateRequestCancellation: true,
		Logger:                       nil,
	})
	return Middleware(sdk, o.Middleware)
}

// readOnly returns the annotations of a tool that only reads the library.
func readOnly(title string) *mcp.ToolAnnotations {
	openWorld := false
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &openWorld}
}

// toolHandlers runs the tools under one budget per call and a bound on the
// calls in flight (ADR 0014 decisions 3 and 7).
type toolHandlers struct {
	tools   *docstools.Tools
	log     *slog.Logger
	timeout time.Duration
	// slots holds one value per running call.
	slots chan struct{}
}

// searchDocs is the handler of search_docs. Its structured content is set
// only on success; an error result carries the text alone.
func (h *toolHandlers) searchDocs(ctx context.Context, _ *mcp.CallToolRequest, in SearchIn) (*mcp.CallToolResult, SearchOut, error) {
	var r docstools.SearchResult
	res := h.run(ctx, toolSearchDocs, func(ctx context.Context) (string, error) {
		var err error
		r, err = h.tools.SearchDocs(ctx, in.searchInput())
		return r.Text, err
	})
	if res.IsError {
		return res, SearchOut{}, nil
	}
	return res, searchOut(r), nil
}

// getDoc is the handler of get_doc. Its structured content carries the
// part's data but never the formatted Body, which is the text content.
func (h *toolHandlers) getDoc(ctx context.Context, _ *mcp.CallToolRequest, in GetDocIn) (*mcp.CallToolResult, DocOut, error) {
	var p docstools.DocPart
	res := h.run(ctx, toolGetDoc, func(ctx context.Context) (string, error) {
		var err error
		p, err = h.tools.GetDoc(ctx, in.getDocInput())
		return p.Body, err
	})
	if res.IsError {
		return res, DocOut{}, nil
	}
	return res, docOut(p), nil
}

// run runs work under the call's one budget (ADR 0014 decision 7): a
// context of h.timeout starts now, and both the wait for a slot and the
// work run under it. It returns the result to send, never an error, with
// Content always set:
//
//   - no slot in time, or the budget over when work returns (whatever work
//     returned, a wrapped context error included): "The server is busy; try
//     again", logged at warn with the tool name only;
//   - a *docstools.UserError: its fixed text, as an error result;
//   - any other error: "internal error", logged without the arguments;
//   - otherwise the text work returned.
//
// The slot is held until work returns, even past the budget, so at most
// cap(h.slots) calls read the library at once.
func (h *toolHandlers) run(ctx context.Context, tool string, work func(context.Context) (string, error)) *mcp.CallToolResult {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()

	select {
	case h.slots <- struct{}{}:
	case <-ctx.Done():
		return h.busy(parent, tool)
	}
	text, err := func() (string, error) {
		defer func() { <-h.slots }()
		return work(ctx)
	}()
	if ctx.Err() != nil {
		return h.busy(parent, tool)
	}

	var userErr *docstools.UserError
	switch {
	case err == nil:
		return textResult(text, false)
	case errors.As(err, &userErr):
		return textResult(userErr.Text, true)
	default:
		h.log.ErrorContext(ctx, "mcp: tool failed", faultAttrs(ctx, tool, err)...)
		return textResult(textInternal, true)
	}
}

// busy answers a call that got no slot or did not finish in its budget. It
// logs at warn with the tool name only; when the call ended because its
// request did (the client went away), it logs at debug, since no one reads
// the answer.
func (h *toolHandlers) busy(parent context.Context, tool string) *mcp.CallToolResult {
	if parent.Err() != nil {
		h.log.DebugContext(parent, "mcp: tool call ended with its request", slog.String("tool", tool))
	} else {
		h.log.WarnContext(parent, "mcp: tool call busy", slog.String("tool", tool))
	}
	return textResult(textBusy, true)
}

// faultAttrs returns the log attributes of an internal tool error: the
// tool, the request id and the caller's credential kind and id when ctx
// holds them, the type of the error's root cause and, when it has one, its
// code (an SQLite result code, for example). The error's text is left out,
// because docstools and the library put tool arguments in it (the
// document number, a cursor), and ADR 0014 decision 7 logs internal errors
// without arguments.
func faultAttrs(ctx context.Context, tool string, err error) []any {
	root := err
	for {
		next := errors.Unwrap(root)
		if next == nil {
			break
		}
		root = next
	}
	attrs := []any{slog.String("tool", tool)}
	if id := logging.RequestID(ctx); id != "" {
		attrs = append(attrs, slog.String("request_id", id))
	}
	if c, ok := CallerFrom(ctx); ok {
		attrs = append(attrs, slog.String("kind", c.Kind.String()), slog.Int64("credential_id", c.ID))
	}
	attrs = append(attrs, slog.String("cause", fmt.Sprintf("%T", root)))
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		attrs = append(attrs, slog.Int("code", coded.Code()))
	}
	return attrs
}

// textResult returns a result whose one content block is text.
func textResult(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isError}
}

// recoverPanics is the receiving middleware that recovers a panic in any
// method, schema check included (ADR 0014 decision 7). A tool call answers
// the "internal error" result, any other method the error "internal error".
// The log line names the method, the panic's type and the stack as
// functions, files and lines only (panicStack). It holds neither the panic
// value nor argument words: even a runtime error's text can hold an
// argument ("index out of range [N]").
func (h *toolHandlers) recoverPanics(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			attrs := []any{slog.String("method", method), slog.String("panic", fmt.Sprintf("%T", v))}
			attrs = append(attrs, slog.String("stack", panicStack()))
			h.log.ErrorContext(ctx, "mcp: handler panicked", attrs...)
			if method == methodCallTool {
				res, err = textResult(textInternal, true), nil
				return
			}
			res, err = nil, errInternal
		}()
		return next(ctx, method, req)
	}
}

// stackDepth is the most frames panicStack reports.
const stackDepth = 64

// panicStack returns the calling goroutine's stack as one "function
// file:line" line per frame. Unlike debug.Stack it prints no argument
// words, which can hold a tool argument such as a document number (ADR 0014
// decision 7).
func panicStack() string {
	pcs := make([]uintptr, stackDepth)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	var b strings.Builder
	for {
		f, more := frames.Next()
		fmt.Fprintf(&b, "%s\n\t%s:%d\n", f.Function, f.File, f.Line)
		if !more {
			break
		}
	}
	return b.String()
}
