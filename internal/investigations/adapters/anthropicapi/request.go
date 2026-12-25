package anthropicapi

import (
	"bytes"
	"encoding/json"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// maxTokens is the output limit of one answer, its thinking included (ADR 0033
// decision 4).
const maxTokens = 32_000

// newParams returns the first request of a run (ADR 0033 decision 4). The later
// ones differ from it only by the messages added at the end, so that the API
// finds what it has cached. The breakpoints are the one on the system block,
// which covers the tools too, and the automatic one of the request, which
// follows the last message (decision 5).
func newParams(req investigations.Request, tools []investigator.ToolInfo) anthropic.MessageNewParams {
	return anthropic.MessageNewParams{
		Model:        req.Model,
		MaxTokens:    maxTokens,
		CacheControl: anthropic.NewCacheControlEphemeralParam(),
		System: []anthropic.TextBlockParam{{
			Text:         req.System,
			CacheControl: anthropic.NewCacheControlEphemeralParam(),
		}},
		Tools:    toolParams(tools),
		Messages: []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(req.Prompt))},
	}
}

// toolParams returns tools in their order, each with its schema as listed. It
// returns nil for none, which leaves the member out of the request.
func toolParams(tools []investigator.ToolInfo) []anthropic.ToolUnionParam {
	var out []anthropic.ToolUnionParam
	for _, tool := range tools {
		out = append(out, anthropic.ToolUnionParam{OfTool: &anthropic.ToolParam{
			Name:        tool.Name,
			Description: anthropic.String(tool.Description),
			InputSchema: param.Override[anthropic.ToolInputSchemaParam](tool.InputSchema),
		}})
	}
	return out
}

// resultBlock returns the result of the call id. The API refuses an empty text
// block, so an empty answer goes out as a result with no content.
func resultBlock(id string, got investigator.Answer) anthropic.ContentBlockParamUnion {
	result := anthropic.ToolResultBlockParam{ToolUseID: id}
	if got.Text != "" {
		result.Content = []anthropic.ToolResultBlockParamContentUnion{{OfText: &anthropic.TextBlockParam{Text: got.Text}}}
	}
	if got.IsError() {
		result.IsError = anthropic.Bool(true)
	}
	return anthropic.ContentBlockParamUnion{OfToolResult: &result}
}

// runnable reports whether there are calls and each has a JSON object as its
// input, as it was streamed (ADR 0033 decision 8).
func runnable(calls []toolCall) bool {
	for _, call := range calls {
		if !json.Valid(call.input) || !bytes.HasPrefix(bytes.TrimSpace(call.input), []byte("{")) {
			return false
		}
	}
	return len(calls) > 0
}
