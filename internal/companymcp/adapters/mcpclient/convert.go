package mcpclient

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
)

// convertTools returns the listed tools as the proxy needs them. Its error is
// an *AnswerError, or a *LeakError when a string of any tool holds the token
// (ADR 0023 decision 7).
func convertTools(listed []*mcp.Tool, token string) ([]companymcp.ServerTool, error) {
	tools := make([]companymcp.ServerTool, 0, len(listed))
	for _, tool := range listed {
		for _, s := range []string{tool.Name, tool.Title, tool.Description} {
			if holdsToken(s, token) {
				return nil, &companymcp.LeakError{}
			}
		}
		schema, err := encode(tool.InputSchema, token)
		if err != nil {
			return nil, err
		}
		converted := companymcp.ServerTool{
			Name:        tool.Name,
			Title:       tool.Title,
			Description: tool.Description,
			InputSchema: schema,
		}
		if hints := tool.Annotations; hints != nil {
			converted.ReadOnly = hints.ReadOnlyHint
			converted.Destructive = hints.DestructiveHint != nil && *hints.DestructiveHint
		}
		tools = append(tools, converted)
	}
	return tools, nil
}

// convertAnswer returns the answer to a call as the proxy needs it (ADR 0023
// decision 7). Its error is an *AnswerError for a content of no known kind, or
// a *LeakError when a string of the answer holds the token; nothing of the
// answer comes with either.
func convertAnswer(result *mcp.CallToolResult, token string) (companymcp.Answer, error) {
	answer := companymcp.Answer{
		Items:      make([]companymcp.Item, 0, len(result.Content)),
		IsError:    result.IsError,
		NeedsInput: result.NeedsInput(),
	}
	for _, content := range result.Content {
		item, ok := convertItem(content)
		if !ok {
			return companymcp.Answer{}, &companymcp.AnswerError{}
		}
		if holdsToken(item.Text, token) {
			return companymcp.Answer{}, &companymcp.LeakError{}
		}
		answer.Items = append(answer.Items, item)
	}

	structured, err := encode(result.StructuredContent, token)
	if err != nil {
		return companymcp.Answer{}, err
	}
	// No structuredContent and a null one are the same: none.
	if string(structured) != "null" {
		answer.Structured = structured
	}
	return answer, nil
}

// convertItem returns false for a content that a tool may not answer with.
func convertItem(content mcp.Content) (companymcp.Item, bool) {
	switch c := content.(type) {
	case *mcp.TextContent:
		return companymcp.Item{Kind: companymcp.ItemText, Text: c.Text}, true
	case *mcp.ImageContent:
		return companymcp.Item{Kind: companymcp.ItemImage}, true
	case *mcp.AudioContent:
		return companymcp.Item{Kind: companymcp.ItemAudio}, true
	case *mcp.ResourceLink:
		return companymcp.Item{Kind: companymcp.ItemLink}, true
	case *mcp.EmbeddedResource:
		switch {
		case c.Resource == nil:
			return companymcp.Item{}, false
		case c.Resource.Blob != nil:
			return companymcp.Item{Kind: companymcp.ItemBinary}, true
		default:
			return companymcp.Item{Kind: companymcp.ItemText, Text: c.Resource.Text}, true
		}
	default:
		return companymcp.Item{}, false
	}
}

// encode returns a decoded JSON value as JSON, with the members in order, the
// numbers as their text where the SDK kept it, and <, > and & as they are. Its
// error is an *AnswerError, or a *LeakError when the value holds the token.
func encode(value any, token string) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, &companymcp.AnswerError{}
	}
	// The strings can hold it where the JSON has escapes. The JSON can hold it
	// where no string does: as a number, or across two values.
	if valueHoldsToken(value, token) || bytes.Contains(buf.Bytes(), []byte(token)) {
		return nil, &companymcp.LeakError{}
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// valueHoldsToken reports whether a string or a member name of a decoded JSON
// value holds the token.
func valueHoldsToken(value any, token string) bool {
	switch v := value.(type) {
	case string:
		return holdsToken(v, token)
	case []any:
		for _, element := range v {
			if valueHoldsToken(element, token) {
				return true
			}
		}
	case map[string]any:
		for name, member := range v {
			if holdsToken(name, token) || valueHoldsToken(member, token) {
				return true
			}
		}
	}
	return false
}

// holdsToken reports whether s holds the token. A text is often a JSON
// document, which may write the token with escapes, so one is decoded as well.
func holdsToken(s, token string) bool {
	if strings.Contains(s, token) {
		return true
	}
	start := strings.TrimLeft(s, " \t\r\n")
	if start == "" || (start[0] != '{' && start[0] != '[') {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(start))
	dec.UseNumber() // or a number out of range would end the decoding
	var document any
	return dec.Decode(&document) == nil && valueHoldsToken(document, token)
}
