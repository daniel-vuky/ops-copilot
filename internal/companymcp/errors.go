package companymcp

// UserError is an error Claude can act on (ADR 0023 decisions 6 to 8). In one
// from Proxy.Call, what the company MCP said is filtered already.
type UserError struct{ Text string }

// Error returns the text. It can hold what the company MCP said, so it is not
// for a log.
func (e *UserError) Error() string { return e.Text }

// The adapter's errors (ADR 0023 decision 8). All are pointer types, so that
// errors.As finds them and the log can name them, and none wraps a cause.
// Error gives a fixed text for each.

// ServerError is a JSON-RPC error of the company MCP for the call. It is the
// only error with text of the server's, in Message, and Error leaves that out.
type ServerError struct{ Message string }

// Error returns a fixed text without Message.
func (e *ServerError) Error() string { return "company mcp: call refused" }

// TokenError reports that the company MCP refused the token: a 401 or 403
// answer.
type TokenError struct{}

// Error returns a fixed text.
func (e *TokenError) Error() string { return "company mcp: token refused" }

// UnreachableError reports that no HTTP answer came, or that it broke off.
type UnreachableError struct{}

// Error returns a fixed text.
func (e *UnreachableError) Error() string { return "company mcp: unreachable" }

// RateLimitError reports a 429 answer.
type RateLimitError struct{}

// Error returns a fixed text.
func (e *RateLimitError) Error() string { return "company mcp: rate limited" }

// StatusError reports a status that is not 2xx and that no other error covers.
// The status is in Code, which the log may name, and Error leaves that out.
type StatusError struct{ Code int }

// Error returns a fixed text without Code.
func (e *StatusError) Error() string { return "company mcp: unexpected status" }

// AnswerError reports an answer of another shape than the protocol's.
type AnswerError struct{}

// Error returns a fixed text.
func (e *AnswerError) Error() string { return "company mcp: bad answer" }

// TooLargeError reports an answer over 4 MiB.
type TooLargeError struct{}

// Error returns a fixed text.
func (e *TooLargeError) Error() string { return "company mcp: answer too large" }

// LeakError reports an answer that holds the token, of which nothing is shown
// (ADR 0023 decision 7).
type LeakError struct{}

// Error returns a fixed text.
func (e *LeakError) Error() string { return "company mcp: answer holds the token" }
