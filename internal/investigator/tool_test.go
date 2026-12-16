package investigator_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// textBadArguments is the fixed text of every refused argument document.
const textBadArguments = "The arguments are not valid for this tool"

// lookupArgs are the arguments of the test tools.
type lookupArgs struct {
	Query string `json:"query"`
	Limit *int   `json:"limit,omitempty"`
}

func TestDecodeArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     string
		required []string
		want     string // the decoded query
		refused  bool
	}{
		{name: "all members", args: `{"query":"disk","limit":3}`, required: []string{"query"}, want: "disk"},
		{name: "optional member left out", args: ` {"query":"disk"} `, required: []string{"query"}, want: "disk"},
		{name: "optional member null", args: `{"query":"disk","limit":null}`, required: []string{"query"}, want: "disk"},
		{name: "required member empty", args: `{"query":""}`, required: []string{"query"}},
		{name: "empty means no members"},
		{name: "white space means no members", args: " \n"},
		{name: "null means no members", args: " null "},

		{name: "empty with a required member", required: []string{"query"}, refused: true},
		{name: "null with a required member", args: "null", required: []string{"query"}, refused: true},
		{name: "required member missing", args: `{"limit":3}`, required: []string{"query"}, refused: true},
		{name: "required member null", args: `{"query":null}`, required: []string{"query"}, refused: true},
		{name: "second required member missing", args: `{"query":"disk"}`, required: []string{"query", "limit"}, refused: true},
		{name: "unknown member", args: `{"query":"disk","sentinel":1}`, refused: true},
		{name: "member in other case", args: `{"Query":"disk"}`, refused: true},
		{name: "required member again in other case", args: `{"query":"disk","Query":null}`, required: []string{"query"}, refused: true},
		{name: "member twice", args: `{"query":"disk","query":"sentinel"}`, refused: true},
		{name: "wrong type", args: `{"query":["sentinel"]}`, required: []string{"query"}, refused: true},
		{name: "number out of range", args: `{"limit":1e99}`, refused: true},
		{name: "not an object", args: `["sentinel"]`, refused: true},
		{name: "trailing value", args: `{"query":"disk"} {"query":"sentinel"}`, required: []string{"query"}, refused: true},
		{name: "trailing bytes", args: `{"query":"disk"}]`, refused: true},
		{name: "truncated", args: `{"query":"sentinel`, refused: true},
		{name: "no JSON", args: `sentinel`, refused: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var in lookupArgs
			err := investigator.DecodeArgs(json.RawMessage(tt.args), &in, tt.required...)
			if !tt.refused {
				if err != nil {
					t.Fatalf("DecodeArgs: %v", err)
				}
				if in.Query != tt.want {
					t.Errorf("query = %q, want %q", in.Query, tt.want)
				}
				return
			}
			var userErr *investigator.UserError
			if !errors.As(err, &userErr) {
				t.Fatalf("err = %v, want a *UserError", err)
			}
			if userErr.Text != textBadArguments || userErr.Error() != textBadArguments {
				t.Errorf("text = %q, error = %q, want %q", userErr.Text, userErr.Error(), textBadArguments)
			}
		})
	}
}

func TestAnswerIsError(t *testing.T) {
	t.Parallel()

	for _, o := range []investigator.Outcome{"ok", "refused", "busy", "cancelled", "ended", "dropped", "failed", ""} {
		if got, want := (investigator.Answer{Outcome: o}).IsError(), o != "ok"; got != want {
			t.Errorf("outcome %q: IsError = %v, want %v", o, got, want)
		}
	}
}
