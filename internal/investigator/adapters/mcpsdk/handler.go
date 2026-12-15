package mcpsdk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/mcphttp"
)

// Options configures NewHandler.
type Options struct {
	// Toolset is what the endpoint serves.
	Toolset *investigator.Toolset
	// Runs finds the run of a token.
	Runs *investigator.Runs
	// Addr is the address of the listener, from Addr: the only Host and
	// Origin the endpoint accepts are made from it.
	Addr netip.AddrPort
	// Version is the server version the SDK reports to clients.
	Version string
	// Logger receives refused requests and recovered panics, never a path,
	// a header value or a panic value (ADR 0021 decision 8). Tool calls are
	// logged by Toolset.
	Logger *slog.Logger
	// BodyBase is the read deadline's base (ADR 0009 §2); 0 means
	// httpserver.DefaultBodyBase. Tests shorten it.
	BodyBase time.Duration
	// BodyMinRate is the read deadline's rate in bytes per second (ADR
	// 0009 §2); 0 means httpserver.DefaultBodyMinRate.
	BodyMinRate int64
}

// NewHandler returns the handler of the internal endpoint: the MCP SDK's
// streamable HTTP handler serving the tools of o.Toolset, behind the checks
// of ADR 0021 decision 8 (see protect).
//
// Every tools/call the SDK dispatches, whatever tool it names, is answered by
// Toolset.Call in the run of the request's token, so the SDK answers none of
// them in its own words (decision 1). The exception is a request the SDK
// refuses before it dispatches: params that do not decode, null or missing
// params, a missing id, and on the 2026-07-28 protocol a missing or
// mismatched Mcp-Method or Mcp-Name header or a _meta without
// clientCapabilities. The SDK answers it, no tool runs, and it leaves no step
// and no log line.
//
// A call ends when the client goes away. The SDK is set as for public /mcp
// (ADR 0014 decision 2: stateless, JSON answers, no stream, no listChanged,
// no logging) with two differences: its localhost protection stays on, and
// nothing it lists may be cached.
//
// NewHandler panics when Toolset, Runs or Logger is nil, when Addr is not
// 127.0.0.1 with a port, and when BodyBase or BodyMinRate is negative.
func NewHandler(o Options) http.Handler {
	return newHandler(o)
}

// newHandler is NewHandler with extra receiving middleware, added inside the
// panic recovery; tests use it to see what the SDK got.
func newHandler(o Options, extra ...mcp.Middleware) http.Handler {
	if o.Toolset == nil || o.Runs == nil || o.Logger == nil || o.Addr.Addr() != loopback || o.Addr.Port() == 0 ||
		o.BodyBase < 0 || o.BodyMinRate < 0 {
		panic(fmt.Sprintf("mcpsdk: invalid Options: tool set %v, runs %v, logger %v, address %v, body base %v, body rate %d",
			o.Toolset != nil, o.Runs != nil, o.Logger != nil, o.Addr, o.BodyBase, o.BodyMinRate))
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "ops-copilot-investigator", Version: o.Version}, &mcp.ServerOptions{
		Logger:       nil,
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		KeepAlive:    0,
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.TTLMs, c.CacheScope = 0, "private"
		},
	})
	for _, tool := range o.Toolset.Tools() {
		srv.AddTool(&mcp.Tool{
			Name:        tool.Name,
			Title:       tool.Title,
			Description: tool.Description,
			InputSchema: tool.InputSchema,
			Annotations: &mcp.ToolAnnotations{Title: tool.Title, ReadOnlyHint: true},
		}, notReached)
	}
	srv.AddReceivingMiddleware(callTools(o.Toolset))
	srv.AddReceivingMiddleware(extra...)
	srv.AddReceivingMiddleware(mcphttp.RecoverPanics(o.Logger))

	sdk := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 true,
		MaxRequestBodyBytes:          mcphttp.MaxBody,
		DisableLocalhostProtection:   false,
		PropagateRequestCancellation: true,
		Logger:                       nil,
	})
	return protect(sdk, o)
}

// notReached is the SDK's handler of every tool. callTools answers before
// it, so it runs no tool: one that ran here would skip the filter.
func notReached(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return nil, errors.New(msgInternal)
}

// callTools returns the receiving middleware that answers every tools/call
// with Toolset.Call, in the run protect found (ADR 0021 decision 1).
//
// The SDK keeps the values of the HTTP request's context but not its end,
// save on the 2026-07-28 protocol. The call's context therefore also ends
// with the request's, so a client that goes away frees its slot on every
// protocol.
func callTools(tools *investigator.Toolset) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			// protect always sets the caller. Without one the assertion
			// panics, and RecoverPanics answers "internal error".
			caller := ctx.Value(callerKey{}).(*caller)
			params := req.(*mcp.CallToolRequest).Params

			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			stop := context.AfterFunc(caller.request, cancel)
			defer stop()

			answer := tools.Call(ctx, caller.run, params.Name, params.Arguments)
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: answer.Text}},
				IsError: answer.IsError(),
			}, nil
		}
	}
}
