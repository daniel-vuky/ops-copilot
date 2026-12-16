package mcphttp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// textInternal is the fixed answer to a call that panicked (ADR 0014
// decision 7).
const textInternal = "internal error"

// methodCallTool is the MCP method of a tool call.
const methodCallTool = "tools/call"

// errInternal answers a method other than a tool call that panicked. The
// SDK sends its text to the client.
var errInternal = errors.New(textInternal)

// RecoverPanics returns the receiving middleware that recovers a panic in
// any method, schema check included (ADR 0014 decision 7), and logs it to
// log. A tool call answers the "internal error" result, any other method the
// error "internal error". The log line names the method, the panic's type
// and the stack as functions, files and lines only (PanicStack). It holds
// neither the panic value nor argument words: even a runtime error's text
// can hold an argument ("index out of range [N]").
//
// RecoverPanics panics when log is nil.
func RecoverPanics(log *slog.Logger) mcp.Middleware {
	if log == nil {
		panic("mcphttp: RecoverPanics needs a logger")
	}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				attrs := []any{slog.String("method", method), slog.String("panic", fmt.Sprintf("%T", v))}
				attrs = append(attrs, slog.String("stack", PanicStack()))
				log.ErrorContext(ctx, "mcp: handler panicked", attrs...)
				if method == methodCallTool {
					res, err = &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: textInternal}},
						IsError: true,
					}, nil
					return
				}
				res, err = nil, errInternal
			}()
			return next(ctx, method, req)
		}
	}
}

// stackDepth is the most frames PanicStack reports.
const stackDepth = 64

// PanicStack returns the calling goroutine's stack, from its caller on, as
// one "function file:line" line per frame. Unlike debug.Stack it prints no
// argument words, which can hold a tool argument such as a document number
// (ADR 0014 decision 7).
func PanicStack() string {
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
