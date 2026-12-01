package secretfilter

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestJSONStageLists pins the stage lists of ADR 0012 §10 and ADR 0013 §6:
// string values and object keys run the stages of Text, and identifier
// values the same without high_entropy.
func TestJSONStageLists(t *testing.T) {
	kinds := func(stages []stage) []string {
		var out []string
		for _, st := range stages {
			out = append(out, st.kind)
		}
		return out
	}
	known := []string{
		"private_key",
		"bearer", "basic_auth", "jwt",
		"aws_access_key", "github_token", "gitlab_token",
		"azure_key", "azure_client_secret",
		"google_api_key", "google_token",
		"slack_token", "slack_webhook",
		"newrelic_key",
	}
	tests := []struct {
		name   string
		stages []stage
		want   []string
	}{
		{"values", defaultJSONStages.values, kinds(textStages)},
		{"identifiers", defaultJSONStages.identifiers, append(slices.Clone(known), "connection_string", "secret")},
		{"keys", defaultJSONStages.keys, kinds(textStages)},
	}
	for _, tt := range tests {
		if got := kinds(tt.stages); !slices.Equal(got, tt.want) {
			t.Errorf("%s stages = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// TestJSONFailsClosedOnPanic checks that a panic in any stage list, or in
// the walk, answers ErrInternal with no output and a fixed error text
// (ADR 0012 §12).
func TestJSONFailsClosedOnPanic(t *testing.T) {
	const secret = "input-that-must-not-leak"
	boom := []stage{{kind: "boom", find: func(string, Options) []span { panic(secret) }}}
	ok := []stage{}
	tool := Options{ToolOutput: true, Identifiers: []string{"id"}}
	tests := []struct {
		name   string
		stages jsonStages
		in     string
		o      Options
	}{
		{"in a value", jsonStages{values: boom, identifiers: ok, keys: ok}, `{"a":"` + secret + `"}`, Options{}},
		{"in an identifier", jsonStages{values: ok, identifiers: boom, keys: ok}, `{"id":"` + secret + `"}`, tool},
		{"in a key", jsonStages{values: ok, identifiers: ok, keys: boom}, `{"` + secret + `":1}`, Options{}},
	}
	for _, tt := range tests {
		got, err := filterJSON([]byte(tt.in), tt.o, &tt.stages)
		if !errors.Is(err, ErrInternal) {
			t.Fatalf("%s: error = %v, want ErrInternal", tt.name, err)
		}
		if got != nil {
			t.Errorf("%s: output = %q, want none", tt.name, got)
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: error text %q quotes the input", tt.name, err)
		}
	}
}

// TestJSONWriterUnexpectedToken checks that a token type the decoder never
// gives (it gives json.Number, not float64, with UseNumber) panics, which
// filterJSON recovers as ErrInternal.
func TestJSONWriterUnexpectedToken(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("token(float64) did not panic")
		}
	}()
	w := jsonWriter{stages: &defaultJSONStages}
	w.token(1.5)
}

func TestAppendJSONString(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"", `""`},
		{"plain <&> text", `"plain <&> text"`},
		{"q\"b\\", `"q\"b\\"`},
		{"\n\r\t\x00\x01\x08\x0c\x1f\x7f", `"\n\r\t\u0000\u0001\u0008\u000c\u001f` + "\x7f\""},
		{"é😀 ", "\"é😀 \""},
		{"a\xffb\xc3", `"a�b�"`},
		{"\xe2\x82", `"��"`},
	}
	for _, tt := range tests {
		got := string(appendJSONString(nil, tt.in))
		if got != tt.want {
			t.Errorf("appendJSONString(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if !json.Valid([]byte(got)) || !utf8.ValidString(got) {
			t.Errorf("appendJSONString(%q) = %q is not valid JSON", tt.in, got)
		}
		var back string
		if err := json.Unmarshal([]byte(got), &back); err != nil {
			t.Errorf("Unmarshal(%q): %v", got, err)
		} else if utf8.ValidString(tt.in) && back != tt.in {
			t.Errorf("appendJSONString(%q) decodes to %q", tt.in, back)
		}
	}
}
