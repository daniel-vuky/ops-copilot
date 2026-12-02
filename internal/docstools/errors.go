package docstools

import "fmt"

// UserError is an error a person can act on (ADR 0014 decision 7). Its
// Text is one of the fixed texts of this package and is shown to the
// caller as an isError result; any other error from the tools is internal
// and must not reach the caller.
type UserError struct {
	// Text is the fixed text shown to the person.
	Text string
}

// Error returns the fixed text.
func (e *UserError) Error() string { return e.Text }

// The fixed texts of search_docs (ADR 0014 decision 7).
const (
	// textNoMatches answers a search with no hit. It is a result, not an
	// error.
	textNoMatches = "No matches"
	// textEmptyQuery refuses a query that is empty or only white space.
	textEmptyQuery = "The query is empty; give one or more words to search for"
	// textBadLimit refuses a limit given outside 1 to LimitMax, 0
	// included (a limit left out means LimitDefault).
	textBadLimit = "The limit must be between 1 and 20"
)

// The fixed texts of get_doc (ADR 0014 decision 7), with the document's
// number.

func errDeleted(id int64) error {
	return &UserError{Text: fmt.Sprintf("Document %d was deleted", id)}
}

func errProcessing(id int64) error {
	return &UserError{Text: fmt.Sprintf("Document %d is still being processed", id)}
}

func errNoText(id int64) error {
	return &UserError{Text: fmt.Sprintf("Document %d has no text", id)}
}

func errFailed(id int64) error {
	return &UserError{Text: fmt.Sprintf("Document %d failed", id)}
}

func errNoDocument(id int64) error {
	return &UserError{Text: fmt.Sprintf("No document %d", id)}
}

func errBadPosition(id int64) error {
	return &UserError{Text: fmt.Sprintf(
		"That position is not valid for document %d; start again without page and offset", id)}
}
