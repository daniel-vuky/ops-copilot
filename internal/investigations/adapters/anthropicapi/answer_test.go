package anthropicapi

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// written returns each call as its id, its name and its input.
func written(calls []toolCall) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.id+" "+c.name+" "+string(c.input))
	}
	return out
}

func TestAskAnswer(t *testing.T) {
	t.Parallel()

	f := newFakeAPI(t)
	f.Play(fakeAnswer{
		Blocks: []fakeBlock{
			thinkingBlock("let me see", "c2ln"),
			textBlock("", "Look", "ing."),
			textBlock(),
			textBlock("Two calls."),
			callBlock("toolu_1", "list_stacks"),
			callBlock("toolu_2", "run_nrql", `{"b": 1,`, ``, ` "a":"x<y"}`),
		},
		Stop:  "tool_use",
		Usage: fakeUsage{Input: 10, CacheCreation: 20, CacheRead: 30, Output: 77},
	}.Reply("req_abc123"))

	var texts []string
	got, err := newTestClient(f).ask(t.Context(), testParams(), func(text string) { texts = append(texts, text) })
	if err != nil {
		t.Fatalf("ask: %v", err)
	}

	if got, want := written(got.calls), []string{
		`toolu_1 list_stacks {}`,
		`toolu_2 run_nrql {"b": 1, "a":"x<y"}`,
	}; !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
	if want := "Looking.\nTwo calls."; got.text != want || !got.hasText {
		t.Errorf("text = %q, %v, want %q", got.text, got.hasText, want)
	}
	if want := []string{"Look", "Looking.", "Looking.\nTwo calls."}; !slices.Equal(texts, want) {
		t.Errorf("onText got %q, want %q", texts, want)
	}
	if want := (investigations.Usage{Input: 10, CacheCreation: 20, CacheRead: 30, Output: 77}); got.usage != want {
		t.Errorf("usage = %+v, want %+v", got.usage, want)
	}
	if got.stop != anthropic.StopReasonToolUse || got.category != "" || got.requestID != "req_abc123" {
		t.Errorf("stop, category, request id = %q, %q, %q", got.stop, got.category, got.requestID)
	}

	var message struct {
		Role    string
		Content []map[string]any
	}
	raw, err := json.Marshal(got.message)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatal(err)
	}
	if message.Role != "assistant" || len(message.Content) != 6 {
		t.Fatalf("the message sent back = %s", raw)
	}
	if b := message.Content[0]; b["type"] != "thinking" || b["thinking"] != "let me see" || b["signature"] != "c2ln" {
		t.Errorf("the thinking block sent back = %v", b)
	}
	if b := message.Content[1]; b["type"] != "text" || b["text"] != "Looking." {
		t.Errorf("the text block sent back = %v", b)
	}
	if b := message.Content[5]; b["type"] != "tool_use" || b["id"] != "toolu_2" || b["name"] != "run_nrql" {
		t.Errorf("the call sent back = %v", b)
	}
}

// TestAskInput checks the input of a call that is not a complete object, and
// that the message sent back always holds an object the API accepts.
func TestAskInput(t *testing.T) {
	t.Parallel()

	const start = `{"type":"tool_use","id":"toolu_1","name":"list_stacks"`
	tests := []struct {
		name       string
		block      fakeBlock
		want, back string
	}{
		{"cut", callBlock("toolu_1", "list_stacks", `{"a":`), `{"a":`, `{}`},
		{"list", callBlock("toolu_1", "list_stacks", `[1]`), `[1]`, `[1]`},
		{"empty delta", callBlock("toolu_1", "list_stacks", ``), `{}`, `{}`},
		{"no input at all", fakeBlock{Start: start + `}`}, `{}`, `{}`},
		{"input in the start", fakeBlock{Start: start + `,"input":{"a":1}}`}, `{"a":1}`, `{"a":1}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeAPI(t)
			f.Play(fakeAnswer{Blocks: []fakeBlock{tt.block}, Stop: "tool_use"}.Reply(""))
			got, err := newTestClient(f).ask(t.Context(), testParams(), ignoreText)
			if err != nil {
				t.Fatalf("ask: %v", err)
			}
			if got, want := written(got.calls), []string{"toolu_1 list_stacks " + tt.want}; !slices.Equal(got, want) {
				t.Errorf("calls = %q, want %q", got, want)
			}
			if got.hasText || got.text != "" {
				t.Errorf("text = %q, %v, want none", got.text, got.hasText)
			}
			raw, err := json.Marshal(got.message)
			if err != nil {
				t.Fatal(err)
			}
			if want := `"input":` + tt.back; !strings.Contains(string(raw), want) {
				t.Errorf("the message sent back = %s, want %s in it", raw, want)
			}
		})
	}
}

func TestAskRefusal(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, stop, details, want string }{
		{"known", "refusal", `{"type":"refusal","category":"cyber","explanation":"sentinel"}`, "cyber"},
		{"unknown", "refusal", `{"type":"refusal","category":"sentinel","explanation":null}`, "other"},
		{"no category", "refusal", `{"type":"refusal","category":null,"explanation":null}`, ""},
		{"no details", "refusal", ``, ""},
		{"another stop", "end_turn", `{"type":"refusal","category":"cyber","explanation":null}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeAPI(t)
			f.Play(fakeAnswer{Blocks: []fakeBlock{textBlock("I")}, Stop: tt.stop, Details: tt.details}.Reply(""))
			got, err := newTestClient(f).ask(t.Context(), testParams(), ignoreText)
			if err != nil {
				t.Fatalf("ask: %v", err)
			}
			if string(got.stop) != tt.stop || got.category != tt.want {
				t.Errorf("stop, category = %q, %q, want %q, %q", got.stop, got.category, tt.stop, tt.want)
			}
		})
	}
}

// TestAskShape checks answers whose events come in an order, or with a delta,
// that the API does not send today.
func TestAskShape(t *testing.T) {
	t.Parallel()

	text := func(s string) string { return `{"type":"text_delta","text":` + quoted(s) + `}` }
	input := func(s string) string { return `{"type":"input_json_delta","partial_json":` + quoted(s) + `}` }
	tests := []struct {
		name   string
		blocks []part
		text   string
		texts  []string // what onText got
		calls  []string
	}{
		{
			name: "interleaved texts",
			blocks: []part{
				blockStart(0, textBlock()), blockStart(1, textBlock()), blockStart(2, textBlock()),
				blockDelta(0, text("a")), blockDelta(2, text("x")), blockDelta(0, text("b")),
				blockDelta(2, text("y")), blockDelta(1, text("m")), blockDelta(2, text("z")),
				blockStop(0), blockStop(1), blockStop(2),
			},
			text:  "ab\nm\nxyz",
			texts: []string{"a", "a\nx", "ab\nx", "ab\nxy", "ab\nm\nxy", "ab\nm\nxyz"},
		},
		{
			name: "deltas of another kind of block",
			blocks: []part{
				blockStart(0, callBlock("toolu_1", "list_stacks")),
				blockDelta(0, text("sentinel")), blockDelta(0, input(`{"a":1}`)), blockStop(0),
				blockStart(1, textBlock()),
				blockDelta(1, input(`{"b":2}`)), blockDelta(1, text("hi")), blockStop(1),
			},
			text:  "hi",
			texts: []string{"hi"},
			calls: []string{`toolu_1 list_stacks {"a":1}`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			whole := fakeAnswer{Stop: "tool_use"}.Parts() // start, delta, stop
			f := newFakeAPI(t)
			f.Play(reply{Parts: slices.Concat(whole[:1], tt.blocks, whole[1:])})
			var texts []string
			got, err := newTestClient(f).ask(t.Context(), testParams(), func(s string) { texts = append(texts, s) })
			if err != nil {
				t.Fatalf("ask: %v", err)
			}
			if got.text != tt.text || !got.hasText {
				t.Errorf("text = %q, %v, want %q", got.text, got.hasText, tt.text)
			}
			if !slices.Equal(texts, tt.texts) {
				t.Errorf("onText got %q, want %q", texts, tt.texts)
			}
			if calls := written(got.calls); !slices.Equal(calls, tt.calls) {
				t.Errorf("calls = %q, want %q", calls, tt.calls)
			}
		})
	}
}

// TestAskEmptyMessageID checks that an answer needs a message_start, not an id.
func TestAskEmptyMessageID(t *testing.T) {
	t.Parallel()

	r := fakeAnswer{Blocks: []fakeBlock{textBlock("hi")}, Stop: "end_turn"}.Reply("")
	start := strings.Replace(r.Parts[0].Data, `"id":"msg_test"`, `"id":""`, 1)
	if start == r.Parts[0].Data {
		t.Fatal("the fake's message_start holds no id to change")
	}
	r.Parts[0].Data = start
	f := newFakeAPI(t)
	f.Play(r)
	got, err := newTestClient(f).ask(t.Context(), testParams(), ignoreText)
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	if got.text != "hi" {
		t.Errorf("text = %q, want hi", got.text)
	}
}
