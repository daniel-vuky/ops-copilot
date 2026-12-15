package mcphttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/mcphttp"
)

// TestRecoverPanics checks the answer and the one log line of a panic in a
// tool call and in another method (ADR 0014 decision 7): the line holds
// level, message, method, panic type and stack, never the panic value.
func TestRecoverPanics(t *testing.T) {
	t.Parallel()

	const marker = "PANIC-MARKER-2e71"
	tests := []struct {
		name, method string
		value        any
		wantType     string
		wantResult   string
		wantErr      string
	}{
		{name: "tool call", method: "tools/call", value: errors.New(marker), wantType: "*errors.errorString",
			wantResult: `{"content":[{"type":"text","text":"internal error"}],"isError":true}`},
		{name: "other method", method: "tools/list", value: marker, wantType: "string", wantErr: "internal error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer
			h := mcphttp.RecoverPanics(slog.New(slog.NewJSONHandler(&logs, nil)))(
				func(context.Context, string, mcp.Request) (mcp.Result, error) { panic(tt.value) })
			res, err := h(t.Context(), tt.method, nil)

			if tt.wantErr != "" {
				if res != nil || err == nil || err.Error() != tt.wantErr {
					t.Errorf("= %v, %v; want the error %q alone", res, err, tt.wantErr)
				}
			} else {
				raw, mErr := json.Marshal(res)
				if err != nil || mErr != nil || string(raw) != tt.wantResult {
					t.Errorf("= %s, %v; want %s", raw, err, tt.wantResult)
				}
			}

			var line map[string]any
			if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
				t.Fatalf("log %q is not one JSON line: %v", logs.String(), err)
			}
			stack, _ := line["stack"].(string)
			if !strings.Contains(stack, "TestRecoverPanics") {
				t.Errorf("the stack does not reach the panic: %s", stack)
			}
			delete(line, "time")
			delete(line, "stack")
			want := map[string]any{"level": "ERROR", "msg": "mcp: handler panicked", "method": tt.method, "panic": tt.wantType}
			if len(line) != len(want) {
				t.Errorf("log line = %v, want exactly %v besides time and stack", line, want)
			}
			for k, v := range want {
				if line[k] != v {
					t.Errorf("log %s = %v, want %v", k, line[k], v)
				}
			}
			if strings.Contains(logs.String(), marker) {
				t.Errorf("the log holds the panic value: %s", logs.String())
			}
		})
	}
}

// TestRecoverPanicsPassesThrough checks that a method that does not panic
// keeps its result and error, and logs nothing.
func TestRecoverPanicsPassesThrough(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	wantRes, wantErr := &mcp.CallToolResult{}, errors.New("as given")
	h := mcphttp.RecoverPanics(slog.New(slog.NewJSONHandler(&logs, nil)))(
		func(context.Context, string, mcp.Request) (mcp.Result, error) { return wantRes, wantErr })
	res, err := h(t.Context(), "tools/call", nil)
	if res != mcp.Result(wantRes) || !errors.Is(err, wantErr) || logs.Len() != 0 {
		t.Errorf("= %v, %v, log %q; want the result and error as given and no log", res, err, logs.String())
	}
}

// TestRecoverPanicsNilLogger checks that a nil logger is refused when the
// middleware is built, not when a method first panics.
func TestRecoverPanicsNilLogger(t *testing.T) {
	t.Parallel()

	defer func() {
		if got, want := recover(), "mcphttp: RecoverPanics needs a logger"; got != want {
			t.Errorf("recovered %v, want %q", got, want)
		}
	}()
	mcphttp.RecoverPanics(nil)
}

// TestPanicStack checks that the stack starts at its caller and prints no
// argument words.
func TestPanicStack(t *testing.T) {
	t.Parallel()

	stack := stackAt(0xabcdef)
	first, _, _ := strings.Cut(stack, "\n")
	if !strings.HasSuffix(first, ".stackAt") {
		t.Errorf("first frame = %q, want the caller, stackAt", first)
	}
	if !strings.Contains(stack, "panicstack_test.go:") {
		t.Errorf("the stack names no file and line: %s", stack)
	}
	if strings.Contains(strings.ToLower(stack), "abcdef") {
		t.Errorf("the stack holds an argument: %s", stack)
	}
}

// stackAt returns the stack of a call whose argument is n.
//
//go:noinline
func stackAt(n int) string {
	if n == 0 {
		return ""
	}
	return mcphttp.PanicStack()
}
