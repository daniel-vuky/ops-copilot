package nrtools

// UserError is an error Claude can act on; its text is not filtered yet (ADR
// 0022 decision 7).
type UserError struct{ Text string }

// Error returns the text. It is not filtered, so it is not for a log.
func (e *UserError) Error() string { return e.Text }

// The fixed texts that refuse an NRQL query, one for each rule of ADR 0022
// decision 3. None repeats a part of the query.
const (
	textQueryLong      = "The query is longer than 4,000 bytes; shorten it"
	textQueryStart     = "The query must be NRQL and start with SELECT, FROM, SHOW or WITH"
	textQueryDelete    = "The word DELETE is not allowed; put it in backticks if it is the name of an attribute"
	textQuerySemicolon = "A semicolon is not allowed outside a string; send one query without it"
	textQueryUnclosed  = "A string, a backtick name or a block comment in the query is not closed"
	textQueryBrackets  = "The brackets in the query do not match"
	textQueryCharacter = "The query holds a control character or is not valid UTF-8"
)

// The adapter's errors (ADR 0022 decision 7). All are pointer types, so that
// errors.As finds them and the log can name them, and none wraps a cause.
// Error gives a fixed text for each.

// QueryError reports that New Relic refused the query. It is the only error
// with text of New Relic's, in Message, and Error leaves that out.
type QueryError struct{ Message string }

// Error returns a fixed text without Message.
func (e *QueryError) Error() string { return "new relic: query refused" }

// QueryTimeoutError reports that the query ran too long at New Relic.
type QueryTimeoutError struct{}

// Error returns a fixed text.
func (e *QueryTimeoutError) Error() string { return "new relic: query timeout" }

// RateLimitError reports a 429 answer.
type RateLimitError struct{}

// Error returns a fixed text.
func (e *RateLimitError) Error() string { return "new relic: rate limited" }

// TooLargeError reports an answer over 4 MiB.
type TooLargeError struct{}

// Error returns a fixed text.
func (e *TooLargeError) Error() string { return "new relic: answer too large" }

// KeyError reports that New Relic refused the key: a 401 or 403 answer, or
// the error code BAD_API_KEY.
type KeyError struct{}

// Error returns a fixed text.
func (e *KeyError) Error() string { return "new relic: key refused" }

// UnreachableError reports that no HTTP answer came, or that it broke off.
type UnreachableError struct{}

// Error returns a fixed text.
func (e *UnreachableError) Error() string { return "new relic: unreachable" }

// StatusError reports a status that is not 200 and that no other error covers.
// The status is in Code, and Error leaves that out.
type StatusError struct{ Code int }

// Error returns a fixed text without Code.
func (e *StatusError) Error() string { return "new relic: unexpected status" }

// AnswerError reports an answer that is not JSON, has another shape, or holds
// another GraphQL error.
type AnswerError struct{}

// Error returns a fixed text.
func (e *AnswerError) Error() string { return "new relic: bad answer" }
