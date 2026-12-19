package investigatortest

import (
	"encoding/json"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// ScriptCall is one tool call the scripted model makes.
type ScriptCall struct {
	// Name is the tool's name; it need not be one the harness has.
	Name string
	// Args are the arguments, a JSON object; nil means none.
	Args json.RawMessage
}

// ScriptTurn is one answer of the scripted model. It is final when Calls
// is empty.
type ScriptTurn struct {
	// Text is the answer's text, "" for none; Thinking is its thinking,
	// which never reaches Outcome.Text or TurnReport.Text.
	Text, Thinking string
	// Calls are the tool calls of the answer, in order.
	Calls []ScriptCall
	// Usage is the tokens the model reports for the answer.
	Usage investigations.Usage
}

// Script is what a scripted model answers, turn by turn.
type Script struct {
	// Turns are the answers, in order.
	Turns []ScriptTurn
	// FailAt, when above 0, makes turn FailAt (counted from 1) fail with
	// Fail before its Turn: the model's transport fails there. The turns
	// before it play as scripted.
	FailAt int
	// Fail is the failure at FailAt. Its text is the script's own: no
	// adapter puts it in an error. An adapter passes on only that it wraps
	// investigations.ErrPermanent (or investigations.ErrCredentialExpired).
	// nil means a failure of no particular kind. The test set's check that
	// no error holds script text only bites when the adapter's fake model
	// shows Fail's text to the adapter, such as in an HTTP error body or on
	// stderr.
	Fail error
}
