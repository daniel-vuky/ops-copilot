package investigator

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"time"
)

// RunInfo says which run a call belongs to. A tool reads it and cannot
// change it (ADR 0021 decisions 1 and 6).
type RunInfo struct {
	// ID is the run's number, 0 for the start-up check of ADR 0003 §4.
	ID int64
	// ProjectID is the run's project, 0 for none.
	ProjectID int64
}

// Tool is one tool of the investigator (ADR 0021 decision 1). It only reads
// (ADR 0003 §6).
type Tool struct {
	// Name is what Claude calls the tool by. Title and Description tell it
	// what the tool is for. A title, description or schema that does not
	// come from this binary must have passed the secret filter and a size
	// bound already.
	Name, Title, Description string
	// InputSchema is the JSON Schema of the arguments, an object with
	// "type":"object". It only tells Claude what to send: the tool checks
	// its arguments itself, with DecodeArgs.
	InputSchema json.RawMessage
	// Identifiers are the dotted key paths of the tool's identifier fields
	// (secretfilter.Options). They apply to a JSON result only.
	Identifiers []string
	// Timeout is the budget of one call, the wait for a slot included
	// (ADR 0021 decision 4). 0 means the tool set's.
	Timeout time.Duration
	// Call runs the tool. It bounds what it reads to at most 4 MiB (ADR
	// 0012 §10) and returns when ctx ends; until it returns it keeps its
	// slot. What it returns is not filtered yet: Toolset.Call does that.
	//
	// A *UserError is an error Claude can act on. An error that wraps
	// secretfilter.ErrInput or secretfilter.ErrInternal says the filter
	// failed in the tool. Any other error is internal and its text is never
	// shown or logged.
	Call func(ctx context.Context, run RunInfo, args json.RawMessage) (Result, error)
}

// ToolInfo is what both adapters announce of a tool (ADR 0021 decision 1).
type ToolInfo struct {
	// Name, Title and Description are those of the Tool.
	Name, Title, Description string
	// InputSchema is the JSON Schema of the arguments.
	InputSchema json.RawMessage
}

// resultKind says what a Result holds.
type resultKind uint8

const (
	resultNone resultKind = iota
	resultText
	resultJSON
)

// Result is what a tool answers: either text or one JSON document, never
// both (ADR 0021 decision 2). Make one with TextResult or JSONResult; the
// zero Result holds neither, and a call that gives it has failed.
type Result struct {
	kind resultKind
	text string
	json json.RawMessage
}

// TextResult returns a result of free text.
func TextResult(s string) Result { return Result{kind: resultText, text: s} }

// JSONResult returns a result of one JSON document. A document that is not
// valid JSON cannot be checked for secrets, so the call is dropped.
func JSONResult(raw json.RawMessage) Result { return Result{kind: resultJSON, json: raw} }

// UserError is an error Claude can act on (ADR 0021 decision 2). Its text is
// filtered and cut like a result before it is shown.
type UserError struct {
	// Text is what Claude reads.
	Text string
}

// Error returns the text. It is not filtered, so it is not for a log.
func (e *UserError) Error() string { return e.Text }

// DecodeArgs decodes the arguments of a call into dst, a pointer to a struct
// with a json tag on each field, and is strict (ADR 0021 decision 1). An
// unknown member, a member given twice, a name in another letter case, a
// wrong type, data after the object, and a member of required that is
// missing or null all answer a *UserError with one fixed text, which repeats
// nothing of args. Empty or null args mean an object with no members.
//
// After an error, dst may be filled in part.
func DecodeArgs(args json.RawMessage, dst any, required ...string) error {
	if noArguments(args) {
		args = json.RawMessage(`{}`)
	}
	if err := jsonv2.Unmarshal(args, dst, jsonv2.RejectUnknownMembers(true)); err != nil {
		return &UserError{Text: textBadArguments} // the cause may quote args
	}
	if len(required) == 0 {
		return nil
	}
	var members map[string]jsontext.Value
	if err := jsonv2.Unmarshal(args, &members); err != nil {
		return &UserError{Text: textBadArguments}
	}
	for _, name := range required {
		if v, ok := members[name]; !ok || v.Kind() == 'n' {
			return &UserError{Text: textBadArguments}
		}
	}
	return nil
}

// noArguments reports whether args is empty or null, which both mean an
// object with no members.
func noArguments(args json.RawMessage) bool {
	trimmed := bytes.TrimSpace(args)
	return len(trimmed) == 0 || string(trimmed) == "null"
}
