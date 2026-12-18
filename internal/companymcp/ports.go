package companymcp

import (
	"context"
	"encoding/json"
	"time"
)

// CallTimeout is the budget of one call and of one list (ADR 0023 decision
// 8).
const CallTimeout = 30 * time.Second

// ToolPrefix starts the name of every proxied tool, so none can take the name
// of another tool (ADR 0023 decision 3).
const ToolPrefix = "company_"

// OffsetArg is the argument of ours that every proxied tool takes for paging.
// It is never forwarded (ADR 0023 decision 7).
const OffsetArg = "result_offset"

// Server is the company MCP as the proxy needs it. Its errors are the error
// types of this package, or the context's.
type Server interface {
	// ListTools returns the whole list, the names as the server gives them
	// and a name twice when the server lists it twice.
	ListTools(ctx context.Context) ([]ServerTool, error)
	// CallTool calls the tool name with args, which it sends as they are.
	CallTool(ctx context.Context, name string, args json.RawMessage) (Answer, error)
}

// ServerTool is one tool as the company MCP lists it (ADR 0023 decision 4).
// Nothing in it is checked or filtered yet.
type ServerTool struct {
	Name, Title, Description string
	// InputSchema is the JSON Schema of the arguments.
	InputSchema json.RawMessage
	// ReadOnly and Destructive are what the server says: readOnlyHint true
	// and destructiveHint true. Neither is a proof.
	ReadOnly, Destructive bool
}

// ItemKind says what an Item is.
type ItemKind uint8

// The kinds of Item (ADR 0023 decision 7).
const (
	// ItemText is text content, or the text of an embedded text resource.
	ItemText ItemKind = iota + 1
	ItemImage
	ItemAudio
	// ItemBinary is an embedded resource that is not text.
	ItemBinary
	// ItemLink is a link to a resource, without its address.
	ItemLink
)

// Item is one content item of an answer.
type Item struct {
	Kind ItemKind
	// Text is set for ItemText only. It is not filtered yet.
	Text string
}

// Answer is what the company MCP answers to a call (ADR 0023 decision 7).
// Nothing in it is filtered yet.
type Answer struct {
	Items []Item
	// Structured is the structuredContent, nil when there is none.
	Structured json.RawMessage
	// IsError says that the server marked the answer as an error, and
	// NeedsInput that it asks for more input.
	IsError, NeedsInput bool
}

// Repositories reads the repositories of a project when it is asked (ADR 0023
// decision 6).
type Repositories interface {
	// Repositories returns none, and no error, for an unknown project.
	Repositories(ctx context.Context, projectID int64) ([]string, error)
}
