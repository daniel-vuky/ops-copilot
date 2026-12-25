package claudecli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// recorded returns the lines of testdata/<name>.jsonl, a stream of the real
// CLI, without their line breaks.
func recorded(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".jsonl")) //nolint:gosec // G304: a recorded stream named by the test
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// swap returns s with from, which it must hold exactly once, changed to to.
func swap(t *testing.T, s, from, to string) string {
	t.Helper()
	if n := strings.Count(s, from); n != 1 {
		t.Fatalf("%q is %d times in the line, want once", from, n)
	}
	return strings.Replace(s, from, to, 1)
}

// played is what a reader made of a stream.
type played struct {
	r     *reader
	turns []investigations.TurnReport
	// at holds, for each turn, the line (from 1) it was reported at.
	at []int
	// errLine is the line (from 1) whose error stopped the stream, else 0.
	errLine int
	lineErr error
	out     investigations.Outcome
	err     error
}

// play feeds lines to a new reader as the adapter does: it stops at the
// first error, and reuses one buffer for every line. turn, when not nil,
// answers the n-th report (from 1).
func play(t *testing.T, lines []string, turn func(n int) error) *played {
	t.Helper()
	p := &played{}
	n := 0
	p.r = newReader(func(tr investigations.TurnReport) error {
		p.turns = append(p.turns, tr)
		p.at = append(p.at, n)
		if turn != nil {
			return turn(len(p.turns))
		}
		return nil
	})
	var buf []byte
	for i, l := range lines {
		n = i + 1
		buf = append(buf[:0], l...)
		err := p.r.line(buf)
		for j := range buf {
			buf[j] = 'x'
		}
		if err != nil {
			p.errLine, p.lineErr = n, err
			break
		}
	}
	p.out, p.err = p.r.end()
	if p.lineErr != nil && !errors.Is(p.err, p.lineErr) {
		t.Errorf("end() error = %v, want the error of the line, %v", p.err, p.lineErr)
	}
	if p.out.Text != p.r.text() {
		t.Errorf("end() text = %q, text() = %q", p.out.Text, p.r.text())
	}
	return p
}

// use is a Usage in the order input, cache creation, cache read, output.
func use(in, creation, read, out int64) investigations.Usage {
	return investigations.Usage{Input: in, CacheCreation: creation, CacheRead: read, Output: out}
}

func report(u investigations.Usage, final bool, text string) investigations.TurnReport {
	return investigations.TurnReport{Usage: u, Final: final, Text: text}
}

func (p *played) wantTurns(t *testing.T, want ...investigations.TurnReport) {
	t.Helper()
	if !slices.Equal(p.turns, want) {
		t.Errorf("turns:\n got %+v\nwant %+v", p.turns, want)
	}
}

func (p *played) wantSuccess(t *testing.T, text string) {
	t.Helper()
	if p.lineErr != nil || p.err != nil {
		t.Fatalf("errors = %v at line %d, %v at the end; want none", p.lineErr, p.errLine, p.err)
	}
	if p.out.Text != text {
		t.Errorf("Outcome.Text = %q, want %q", p.out.Text, text)
	}
	if !p.r.done() {
		t.Error("done() = false after the result")
	}
}

// wantPlain checks for an error that a retry may help.
func wantPlain(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("error = nil, want one")
	}
	if errors.Is(err, investigations.ErrPermanent) {
		t.Errorf("error %v wraps ErrPermanent", err)
	}
}

func (p *played) wantNoFinal(t *testing.T) {
	t.Helper()
	for i, tr := range p.turns {
		if tr.Final {
			t.Errorf("turn %d is final: %+v", i+1, tr)
		}
	}
}

func (p *played) spent() investigations.Usage {
	var u investigations.Usage
	for _, tr := range p.turns {
		u.Input += tr.Usage.Input
		u.CacheCreation += tr.Usage.CacheCreation
		u.CacheRead += tr.Usage.CacheRead
		u.Output += tr.Usage.Output
	}
	return u
}

// modelTotals reads the sum of modelUsage in the last line, apart from the code
// under test.
func modelTotals(t *testing.T, lines []string) investigations.Usage {
	t.Helper()
	var res struct {
		ModelUsage map[string]struct {
			InputTokens, CacheCreationInputTokens, CacheReadInputTokens, OutputTokens int64
		}
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &res); err != nil {
		t.Fatal(err)
	}
	var u investigations.Usage
	for _, m := range res.ModelUsage {
		u.Input += m.InputTokens
		u.CacheCreation += m.CacheCreationInputTokens
		u.CacheRead += m.CacheReadInputTokens
		u.Output += m.OutputTokens
	}
	return u
}

// Lines in the shape of the recorded ones, for orders the recordings do not
// hold.

func startLine(id, usage string) string {
	return fmt.Sprintf(`{"type":"stream_event","event":{"type":"message_start","message":{"id":%q,"content":[],"usage":%s}},"parent_tool_use_id":null}`, id, usage)
}

func deltaLine(usage string) string {
	return fmt.Sprintf(`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":%s},"parent_tool_use_id":null}`, usage)
}

const stopLine = `{"type":"stream_event","event":{"type":"message_stop"},"parent_tool_use_id":null}`

// blockLine is an assistant event whose usage, as the CLI prints it, is the
// one of the start of the answer.
func blockLine(id string, blocks ...string) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"id":%q,"content":[%s],"usage":{"input_tokens":5,"output_tokens":1}},"parent_tool_use_id":null}`, id, strings.Join(blocks, ","))
}

func errorLine(id, kind string) string {
	return fmt.Sprintf(`{"type":"assistant","message":{"id":%q,"content":[{"type":"text","text":"API Error: made up"}],"usage":{"input_tokens":0,"output_tokens":0}},"parent_tool_use_id":null,"error":%q}`, id, kind)
}

func retryLine(kind string) string {
	return fmt.Sprintf(`{"type":"system","subtype":"api_retry","attempt":1,"error":%q}`, kind)
}

func resultLine(in, out int64) string {
	return fmt.Sprintf(`{"type":"result","subtype":"success","is_error":false,"modelUsage":{"m":{"inputTokens":%d,"outputTokens":%d}}}`, in, out)
}

func textBlock(s string) string { return fmt.Sprintf(`{"type":"text","text":%q}`, s) }

const (
	callBlock     = `{"type":"tool_use","id":"toolu_1","name":"mcp__ops__echo","input":{}}`
	thinkingBlock = `{"type":"thinking","thinking":"THINK","signature":"sig"}`
	statusLine    = `{"type":"system","subtype":"status","status":"requesting"}`
)

func initLine(t *testing.T) string {
	t.Helper()
	return recorded(t, "final-only")[0]
}

// streamed is a whole streamed answer.
func streamed(id string, out int, blocks ...string) []string {
	lines := []string{startLine(id, `{"input_tokens":5,"output_tokens":1}`)}
	for _, b := range blocks {
		lines = append(lines, blockLine(id, b))
	}
	return append(lines, deltaLine(fmt.Sprintf(`{"output_tokens":%d}`, out)), stopLine)
}

// stream joins an init, parts and nothing else.
func stream(t *testing.T, parts ...[]string) []string {
	t.Helper()
	return append([]string{initLine(t)}, slices.Concat(parts...)...)
}

func TestRecordedStreams(t *testing.T) {
	first := report(use(100, 10, 1000, 50), false, "Text A1\nText B1")
	broken := report(use(7, 0, 0, 1), false, "Broken text")
	last := func(in, out int64) investigations.TurnReport {
		return report(use(in, 20, 2000, out), true, "Text A2\nText B2")
	}
	type turns = []investigations.TurnReport
	tests := []struct {
		file    string
		turns   turns
		errLine int
		err     error
	}{
		{file: "final-only", turns: turns{report(use(100, 10, 1000, 50), true, "Text A1\nText B1")}},
		{file: "two-tool-answers", turns: turns{
			first,
			report(use(200, 20, 2000, 100), false, "Text A2\nText B2"),
			report(use(300, 30, 3000, 150), true, "Text A3\nText B3"),
		}},
		{file: "parallel-calls", turns: turns{first, last(200, 100)}},
		{file: "break-http529", turns: turns{first, last(200, 100)}},
		{file: "break-http404", turns: turns{report(use(100, 10, 1000, 50), false, "Text N1"), last(200, 100)}},
		{file: "break-start", turns: turns{first, last(207, 101)}},
		{file: "break-midtext", turns: turns{first, last(207, 104)}},
		{file: "break-text", turns: turns{broken, first, last(200, 103)}},
		{file: "break-overloaded", turns: turns{broken, first, last(200, 100)}},
		{file: "break-tool", turns: turns{broken, first, last(200, 113)}},
		{file: "endpoint-refuses", errLine: 1, err: errNotReady},
		{file: "no-credential", errLine: 3, err: investigations.ErrCredentialExpired},
		{file: "refused-credential", errLine: 4, err: investigations.ErrCredentialExpired},
		{file: "refused-oauth", errLine: 4, err: investigations.ErrCredentialExpired},
	}
	files, err := filepath.Glob("testdata/*.jsonl")
	if err != nil || len(files) != len(tests) {
		t.Errorf("testdata holds %d streams (%v), the table %d", len(files), err, len(tests))
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			lines := recorded(t, tt.file)
			p := play(t, lines, nil)
			p.wantTurns(t, tt.turns...)
			if tt.err != nil {
				if !errors.Is(p.lineErr, tt.err) || p.errLine != tt.errLine {
					t.Errorf("error = %v at line %d, want %v at line %d", p.lineErr, p.errLine, tt.err, tt.errLine)
				}
				if p.out.Text != "" {
					t.Errorf("Outcome.Text = %q, want none", p.out.Text)
				}
				return
			}
			p.wantSuccess(t, tt.turns[len(tt.turns)-1].Text)
			if got, want := p.spent(), modelTotals(t, lines); got != want {
				t.Errorf("the turns hold %+v, modelUsage %+v", got, want)
			}
		})
	}
}

func TestInitRules(t *testing.T) {
	good := initLine(t)
	const (
		tools   = `"tools":["mcp__ops__echo","mcp__ops__slow"]`
		servers = `"mcp_servers":[{"name":"ops","status":"connected","source":"dynamic"}]`
		version = `"claude_code_version":"2.1.326"`
	)
	with := func(from, to string) []string { return []string{swap(t, good, from, to)} }
	final := streamed("msg_1", 2, textBlock("text"))

	locks := []struct {
		name  string
		lines []string
		kind  string
	}{
		{"an assistant event first", []string{blockLine("msg_1", textBlock("text"))}, "order"},
		{"an assistant event with an error first", []string{errorLine("x", "authentication_failed")}, "order"},
		{"a stream event first", []string{statusLine, startLine("msg_1", `{}`)}, "order"},
		{"an unknown stream event first", []string{`{"type":"stream_event"}`}, "order"},
		{"tool Bash", with(tools, `"tools":["mcp__ops__echo","Bash"]`), "tool"},
		{"tool of another server", with(tools, `"tools":["mcp__ops__echo","mcp__other__x"]`), "tool"},
		{"tool whose name only holds the prefix", with(tools, `"tools":["x_mcp__ops__echo"]`), "tool"},
		{"tool null", with(tools, `"tools":["mcp__ops__echo",null]`), "tool"},
		{"tool an object", with(tools, `"tools":["mcp__ops__echo",{"name":"Bash"}]`), "tool"},
		{"tools an object", with(tools, `"tools":{"Bash":true}`), "tool"},
		{"tools null", with(tools, `"tools":null`), "tool"},
		{"tools missing", with(tools, `"tool_names":["Bash"]`), "tool"},
		{"tools in another case", with(tools, `"Tools":["mcp__ops__echo"]`), "tool"},
		{"tool Bash and ops not connected", []string{swap(t, swap(t, good, `"connected"`, `"failed"`), tools, `"tools":["Bash"]`)}, "tool"},
		{"a second server", with(servers, `"mcp_servers":[{"name":"ops","status":"connected"},{"name":"other","status":"connected"}]`), "server"},
		{"a second server not connected", with(servers, `"mcp_servers":[{"name":"ops","status":"connected"},{"name":"other","status":"failed"}]`), "server"},
		{"two servers ops", with(servers, `"mcp_servers":[{"name":"ops","status":"connected"},{"name":"ops","status":"connected"}]`), "server"},
		{"another server only", with(`"name":"ops"`, `"name":"other"`), "server"},
		{"server without a name", with(`"name":"ops",`, ``), "server"},
		{"server a string", with(servers, `"mcp_servers":["ops"]`), "server"},
		{"servers null", with(servers, `"mcp_servers":null`), "server"},
		{"servers missing", with(servers, `"servers":[]`), "server"},
		{"another version", with(version, `"claude_code_version":"2.1.327"`), "version"},
		{"a longer version", with(version, `"claude_code_version":"2.1.326-beta"`), "version"},
		{"version missing", with(version, `"version":"2.1.326"`), "version"},
		{"version a number", with(version, `"claude_code_version":2.1`), "version"},
		{"a bad second init", slices.Concat([]string{good}, final[:2], with(tools, `"tools":["Bash"]`)), "tool"},
	}
	for _, tt := range locks {
		t.Run(tt.name, func(t *testing.T) {
			p := play(t, tt.lines, nil)
			var lock *lockError
			if !errors.As(p.lineErr, &lock) || lock.kind != tt.kind {
				t.Fatalf("error = %#v, want a lockError of kind %q", p.lineErr, tt.kind)
			}
			if p.errLine != len(tt.lines) {
				t.Errorf("error at line %d, want %d", p.errLine, len(tt.lines))
			}
			var check *investigations.CheckError
			if !errors.As(p.err, &check) || check.Reason != investigations.CheckLockBroken {
				t.Errorf("error %v is no CheckError with lock_broken", p.err)
			}
			if !errors.Is(p.err, investigations.ErrPermanent) {
				t.Errorf("error %v does not wrap ErrPermanent", p.err)
			}
			if len(p.turns) != 0 {
				t.Errorf("turns = %+v, want none", p.turns)
			}
			if first := len(tt.lines) == 1; first && p.r.inited() {
				t.Error("inited() = true after a bad init")
			}
		})
	}

	waits := []struct {
		name  string
		lines []string
	}{
		{"ops failed", with(`"connected"`, `"failed"`)},
		{"ops pending", with(`"connected"`, `"pending"`)},
		{"ops without a status", with(`,"status":"connected"`, ``)},
		{"no server", with(servers, `"mcp_servers":[]`)},
		{"no tool", with(tools, `"tools":[]`)},
		{"a second init with no tool", append([]string{good}, with(tools, `"tools":[]`)...)},
	}
	for _, tt := range waits {
		t.Run(tt.name, func(t *testing.T) {
			p := play(t, tt.lines, nil)
			wantPlain(t, p.lineErr)
			if !errors.Is(p.lineErr, errNotReady) || p.errLine != len(tt.lines) {
				t.Errorf("error = %v at line %d, want errNotReady at line %d", p.lineErr, p.errLine, len(tt.lines))
			}
		})
	}

	t.Run("inited", func(t *testing.T) {
		r := newReader(nil)
		if err := r.line([]byte(statusLine)); err != nil || r.inited() {
			t.Errorf("before init: %v, inited() = %v", err, r.inited())
		}
		if err := r.line([]byte(good)); err != nil || !r.inited() {
			t.Errorf("after init: %v, inited() = %v", err, r.inited())
		}
	})
	t.Run("a good second init", func(t *testing.T) {
		p := play(t, slices.Concat([]string{good}, final[:2], []string{good}, final[2:], []string{resultLine(5, 2)}), nil)
		p.wantSuccess(t, "text")
		p.wantTurns(t, report(use(5, 0, 0, 2), true, "text"))
	})
}

func TestUsage(t *testing.T) {
	const start = `{"input_tokens":10,"cache_creation_input_tokens":20,"cache_read_input_tokens":30,"output_tokens":1}`
	answer := func(delta string) []string {
		return []string{startLine("msg_1", start), blockLine("msg_1", callBlock), deltaLine(delta), stopLine}
	}
	overlays := []struct {
		name, delta string
		want        investigations.Usage
	}{
		{"output only", `{"output_tokens":7}`, use(10, 20, 30, 7)},
		{"every figure", `{"input_tokens":1,"cache_creation_input_tokens":2,"cache_read_input_tokens":3,"output_tokens":4}`, use(1, 2, 3, 4)},
		{"null figures", `{"input_tokens":null,"cache_read_input_tokens":0,"output_tokens":7}`, use(10, 20, 0, 7)},
		{"no usage", `null`, use(10, 20, 30, 1)},
	}
	for _, tt := range overlays {
		t.Run("message_delta with "+tt.name, func(t *testing.T) {
			play(t, stream(t, answer(tt.delta)), nil).wantTurns(t, report(tt.want, false, ""))
		})
	}

	t.Run("two models", func(t *testing.T) {
		lines := recorded(t, "break-tool")
		end := len(lines) - 1
		lines[end] = swap(t, lines[end], `"modelUsage":{`,
			`"modelUsage":{"other":{"inputTokens":1000,"outputTokens":2000,"cacheReadInputTokens":3000,"cacheCreationInputTokens":4000},`)
		p := play(t, lines, nil)
		p.wantSuccess(t, "Text A2\nText B2")
		if got, want := p.turns[len(p.turns)-1], report(use(1200, 4020, 5000, 2113), true, "Text A2\nText B2"); got != want {
			t.Errorf("the final turn = %+v, want %+v", got, want)
		}
		if got, want := p.spent(), modelTotals(t, lines); got != want {
			t.Errorf("the turns hold %+v, modelUsage %+v", got, want)
		}
	})
	t.Run("a negative difference counts as 0 for its figure", func(t *testing.T) {
		p := play(t, stream(t, streamed("msg_1", 10, callBlock), streamed("msg_2", 10, textBlock("end")),
			[]string{resultLine(3, 25)}), nil)
		p.wantSuccess(t, "end")
		p.wantTurns(t, report(use(5, 0, 0, 10), false, ""), report(use(5, 0, 0, 15), true, "end"))
	})
	t.Run("without streaming the last assistant event counts", func(t *testing.T) {
		more := swap(t, blockLine("msg_1", callBlock), `"output_tokens":1`, `"output_tokens":9`)
		p := play(t, stream(t, []string{blockLine("msg_1", textBlock("one")), more}, streamed("msg_2", 2, callBlock)), nil)
		p.wantTurns(t, report(use(5, 0, 0, 9), false, "one"), report(use(5, 0, 0, 2), false, "one"))
	})

	for name, figure := range map[string]string{
		"negative": `-1`, "huge": `1e30`, "over int64": `99999999999999999999`, "near int64": `9223372036854775807`,
		"a string": `"7"`, "a fraction": `1.5`, "an object": `{}`,
	} {
		t.Run("a figure that is "+name, func(t *testing.T) {
			usage := `{"output_tokens":` + figure + `}`
			final := streamed("msg_1", 2, textBlock("end"))
			for where, lines := range map[string][]string{
				"message_start": {startLine("msg_1", usage)},
				"message_delta": {startLine("msg_1", start), deltaLine(usage)},
				"assistant":     {swap(t, blockLine("msg_1", callBlock), `"output_tokens":1`, `"output_tokens":`+figure)},
				"result":        append(final, swap(t, resultLine(5, 2), `"outputTokens":2`, `"outputTokens":`+figure)),
			} {
				p := play(t, stream(t, lines), nil)
				wantPlain(t, p.lineErr)
				p.wantNoFinal(t)
				if p.errLine != len(lines)+1 {
					t.Errorf("%s: error at line %d, want line %d", where, p.errLine, len(lines)+1)
				}
				// Only the answer before the result is complete.
				want := 0
				if where == "result" {
					want = 1
				}
				if len(p.turns) != want {
					t.Errorf("%s: %d turns, want %d", where, len(p.turns), want)
				}
			}
		})
	}
	for name, change := range map[string][2]string{
		"missing":               {`"modelUsage"`, `"model_usage"`},
		"null":                  {`"modelUsage":{"m":{"inputTokens":5,"outputTokens":2}}`, `"modelUsage":null`},
		"a list":                {`"modelUsage":{"m":{"inputTokens":5,"outputTokens":2}}`, `"modelUsage":[]`},
		"no object for a model": {`{"m":{"inputTokens":5,"outputTokens":2}}`, `{"m":7}`},
	} {
		t.Run("modelUsage "+name, func(t *testing.T) {
			p := play(t, stream(t, streamed("msg_1", 2, textBlock("end")),
				[]string{swap(t, resultLine(5, 2), change[0], change[1])}), nil)
			wantPlain(t, p.err)
			p.wantNoFinal(t)
		})
	}
}

func TestTurnOrder(t *testing.T) {
	lines := stream(t,
		streamed("msg_1", 2, thinkingBlock, textBlock("one"), textBlock(""), textBlock("two"), callBlock), // 2-9
		streamed("msg_2", 3, thinkingBlock, callBlock),                                                    // 10-14
		streamed("msg_3", 4, textBlock("three")),                                                          // 15-18
		[]string{statusLine},                                                                              // 19
		streamed("msg_4", 5, thinkingBlock, textBlock("")),                                                // 20-24
		[]string{resultLine(20, 14)},                                                                      // 25
	)
	p := play(t, lines, nil)
	p.wantSuccess(t, "three")
	p.wantTurns(t,
		report(use(5, 0, 0, 2), false, "one\ntwo"),
		report(use(5, 0, 0, 3), false, "one\ntwo"),
		report(use(5, 0, 0, 4), false, "three"),
		report(use(5, 0, 0, 5), true, "three"),
	)
	// msg_3 is known not to be final at the first block of msg_4.
	if want := []int{9, 14, 21, 25}; !slices.Equal(p.at, want) {
		t.Errorf("the turns came at lines %v, want %v", p.at, want)
	}

	t.Run("a final answer without streaming", func(t *testing.T) {
		lines := recorded(t, "break-http404")
		// The first two assistant events, both text, then the result.
		lines = []string{
			lines[0], lines[2],
			swap(t, lines[2], `"text":"Text N1"`, `"text":"Text N2"`),
			swap(t, resultLine(100, 50), `"inputTokens":100`, `"inputTokens":100,"cacheCreationInputTokens":10,"cacheReadInputTokens":1000`),
		}
		p := play(t, lines, nil)
		p.wantSuccess(t, "Text N1\nText N2")
		p.wantTurns(t, report(use(100, 10, 1000, 50), true, "Text N1\nText N2"))
	})
	t.Run("answers without streaming one after the other", func(t *testing.T) {
		p := play(t, stream(t, []string{
			blockLine("msg_1", textBlock("one")),
			blockLine("msg_2", textBlock("two")),
			blockLine("msg_2", callBlock),
			blockLine("msg_3", textBlock("three")),
			resultLine(15, 3),
		}), nil)
		p.wantSuccess(t, "three")
		p.wantTurns(t, report(use(5, 0, 0, 1), false, "one"), report(use(5, 0, 0, 1), false, "two"), report(use(5, 0, 0, 1), true, "three"))
		if want := []int{3, 5, 6}; !slices.Equal(p.at, want) {
			t.Errorf("the turns came at lines %v, want %v", p.at, want)
		}
	})
	t.Run("a message with no block after the last answer is no answer", func(t *testing.T) {
		p := play(t, stream(t, streamed("msg_1", 2, textBlock("one")), streamed("msg_2", 1), []string{resultLine(10, 3)}), nil)
		p.wantSuccess(t, "one")
		p.wantTurns(t, report(use(10, 0, 0, 3), true, "one"))
	})
	t.Run("a streamed message that another replaces", func(t *testing.T) {
		p := play(t, stream(t, streamed("msg_1", 2, textBlock("one"))[:2], streamed("msg_2", 2, textBlock("two")), []string{resultLine(10, 3)}), nil)
		p.wantSuccess(t, "two")
		p.wantTurns(t, report(use(5, 0, 0, 1), false, "one"), report(use(5, 0, 0, 2), true, "two"))
	})
	t.Run("a block of an answer already complete", func(t *testing.T) {
		for _, late := range []string{blockLine("msg_1", callBlock), startLine("msg_1", `{}`)} {
			p := play(t, stream(t, streamed("msg_1", 2, textBlock("one")), []string{late, resultLine(5, 2)}), nil)
			wantPlain(t, p.lineErr)
			p.wantTurns(t, report(use(5, 0, 0, 2), false, "one"))
		}
	})
	t.Run("a second start of an answer", func(t *testing.T) {
		one := streamed("msg_1", 2, textBlock("one"))
		p := play(t, stream(t, one[:2], one, []string{resultLine(5, 2)}), nil)
		wantPlain(t, p.lineErr)
		if p.errLine != 4 || len(p.turns) != 0 {
			t.Errorf("error at line %d with turns %+v, want line 4 and none", p.errLine, p.turns)
		}
	})
	t.Run("a block of a type not known counts as a call", func(t *testing.T) {
		redacted := `{"type":"redacted_thinking","data":"x"}`
		for _, block := range []string{`{"type":"server_tool_use","id":"x","name":"x","input":{}}`, `{"type":"made_up"}`} {
			p := play(t, stream(t, streamed("msg_1", 2, textBlock("one"), block), []string{resultLine(5, 2)}), nil)
			wantPlain(t, p.lineErr)
			p.wantTurns(t, report(use(5, 0, 0, 2), false, "one"))
			if p.errLine != 7 || p.at[0] != 6 {
				t.Errorf("error at line %d, turn at line %d; want 7 and 6", p.errLine, p.at[0])
			}
		}
		p := play(t, stream(t, streamed("msg_1", 2, thinkingBlock, redacted, textBlock("one")), []string{resultLine(5, 2)}), nil)
		p.wantSuccess(t, "one")
		p.wantTurns(t, report(use(5, 0, 0, 2), true, "one"))
	})
	t.Run("the text so far", func(t *testing.T) {
		p := play(t, stream(t, streamed("msg_1", 2, textBlock("one"), callBlock), streamed("msg_2", 2, textBlock("two"))[:2]), nil)
		wantPlain(t, p.err)
		p.wantTurns(t, report(use(5, 0, 0, 2), false, "one"))
		if p.out.Text != "two" {
			t.Errorf("Outcome.Text = %q, want the text of the open answer", p.out.Text)
		}
	})
}

func TestRefusal(t *testing.T) {
	refused := &investigations.BudgetError{Reason: investigations.ReasonBudgetTurns}
	plain := []string{blockLine("msg_1", callBlock), blockLine("msg_2", textBlock("two")), resultLine(10, 2)}
	tests := []struct {
		name    string
		lines   []string
		refuse  int
		errLine int
		text    string
	}{
		{"at message_stop", recorded(t, "two-tool-answers"), 1, 0, "Text A1\nText B1"},
		{"at the first block of the next answer", stream(t, streamed("msg_1", 2, textBlock("one")), streamed("msg_2", 2, textBlock("two"))), 1, 7, "one"},
		{"at the next answer without streaming", stream(t, plain), 1, 3, ""},
		{"at an error event", stream(t, []string{plain[0], errorLine("x", "authentication_failed")}), 1, 3, ""},
		{"at the result", stream(t, []string{plain[0], resultLine(5, 1)}), 1, 3, ""},
		{"of the final answer", stream(t, plain), 2, 4, "two"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := play(t, tt.lines, func(n int) error {
				if n == tt.refuse {
					return refused
				}
				return nil
			})
			var budget *investigations.BudgetError
			if !errors.Is(p.lineErr, refused) || !errors.As(p.lineErr, &budget) || !errors.Is(p.err, investigations.ErrBudget) {
				t.Fatalf("errors = %v, %v; want ones wrapping the refusal", p.lineErr, p.err)
			}
			if errors.Unwrap(p.lineErr) == nil {
				t.Error("the refusal is not wrapped")
			}
			if tt.errLine != 0 && p.errLine != tt.errLine {
				t.Errorf("refused at line %d, want %d", p.errLine, tt.errLine)
			}
			if p.out.Text != tt.text {
				t.Errorf("Outcome.Text = %q, want %q", p.out.Text, tt.text)
			}
			// Whatever still comes, turn is not called again.
			for _, l := range tt.lines[p.errLine:] {
				_ = p.r.line([]byte(l))
			}
			if len(p.turns) != tt.refuse {
				t.Errorf("turn was called %d times, want %d", len(p.turns), tt.refuse)
			}
			if _, err := p.r.end(); !errors.Is(err, refused) {
				t.Errorf("end() error = %v, want the refusal still", err)
			}
		})
	}
}

// TestFailedRunKeepsUsage: end reports the answer that waits when a run
// fails, once and never as final (ADR 0029, Consequences).
func TestFailedRunKeepsUsage(t *testing.T) {
	type turns = []investigations.TurnReport
	only, two, plain := recorded(t, "final-only"), recorded(t, "two-tool-answers"), recorded(t, "break-http404")
	failed := slices.Clone(only)
	failed[len(only)-1] = swap(t, failed[len(only)-1], `"is_error":false`, `"is_error":true`)
	text := report(use(5, 0, 0, 2), false, "one")
	one := streamed("msg_1", 2, textBlock("one"))
	bash := swap(t, only[0], `"tools":["mcp__ops__echo",`, `"tools":["Bash",`)
	badUsage := swap(t, blockLine("msg_1", textBlock("two")), `"output_tokens":1`, `"output_tokens":-1`)

	tests := []struct {
		name  string
		lines []string
		turns turns
		err   error
	}{
		{"is_error on the result", failed, turns{report(use(100, 10, 1000, 50), false, "Text A1\nText B1")}, errFailed},
		{"no result", two[:len(two)-1], turns{
			report(use(100, 10, 1000, 50), false, "Text A1\nText B1"),
			report(use(200, 20, 2000, 100), false, "Text A2\nText B2"),
			report(use(300, 30, 3000, 150), false, "Text A3\nText B3"),
		}, errNoResult},
		{"the credential fails after an answer", stream(t, one, []string{errorLine("x", "authentication_failed")}), turns{text}, investigations.ErrCredentialExpired},
		{"a call without streaming, then no more", plain[:6], turns{report(use(100, 10, 1000, 50), false, "Text N1")}, errNoResult},
		{"a text without streaming, then no more", plain[:3], turns{report(use(100, 10, 1000, 50), false, "Text N1")}, errNoResult},
		{"a broken lock", stream(t, one, []string{bash}), turns{text}, investigations.ErrPermanent},
		{"a bad line", stream(t, one, []string{"not JSON"}), turns{text}, errBadLine},
		{"a next message with no block", stream(t, one, streamed("msg_2", 2)[:1]), turns{text}, errNoResult},
		{"a bad figure keeps the one before", stream(t, []string{blockLine("msg_1", textBlock("one")), badUsage}), turns{report(use(5, 0, 0, 1), false, "one")}, errBadEvent},
		{"a streamed answer without its end", stream(t, one[:len(one)-1]), nil, errNoResult},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := play(t, tt.lines, nil)
			if !errors.Is(p.err, tt.err) {
				t.Errorf("end() error = %v, want %v", p.err, tt.err)
			}
			p.wantTurns(t, tt.turns...)
			if _, err := p.r.end(); !errors.Is(err, tt.err) {
				t.Errorf("a second end() error = %v, want %v", err, tt.err)
			}
			p.wantTurns(t, tt.turns...)
			if len(tt.turns) == 0 {
				return
			}

			// turn refuses this last report.
			own := p.err.Error()
			refused := &investigations.BudgetError{Reason: investigations.ReasonBudgetTokens}
			p = play(t, tt.lines, func(n int) error {
				if n == len(tt.turns) {
					return refused
				}
				return nil
			})
			for range 2 {
				var budget *investigations.BudgetError
				if !errors.Is(p.err, tt.err) || !errors.Is(p.err, refused) || !errors.As(p.err, &budget) {
					t.Errorf("end() error = %v, want one wrapping %v and the refusal", p.err, tt.err)
				}
				if got := p.err.Error(); !strings.HasPrefix(got, own+"; ") || !strings.HasSuffix(got, refused.Error()) {
					t.Errorf("end() error = %q, want %q, then the refusal", got, own)
				}
				p.wantTurns(t, tt.turns...)
				_, p.err = p.r.end()
			}
		})
	}

	t.Run("no report after a refusal", func(t *testing.T) {
		refused := errors.New("refused")
		p := play(t, stream(t, one, []string{blockLine("msg_2", textBlock("two"))}), func(int) error { return refused })
		if !errors.Is(p.err, refused) || errors.Is(p.err, errNoResult) {
			t.Errorf("end() error = %v, want the refusal only", p.err)
		}
		p.wantTurns(t, text)
	})
}

func TestResultRules(t *testing.T) {
	good := recorded(t, "final-only")
	end := len(good) - 1
	with := func(from, to string) []string {
		return append(slices.Clone(good[:end]), swap(t, good[end], from, to))
	}
	const ok, success = `"is_error":false`, `"subtype":"success"`
	tests := []struct {
		name  string
		lines []string
		turns int
	}{
		{"is_error with the subtype success", with(ok, `"is_error":true`), 1},
		{"is_error missing", with(ok, `"no_error":true`), 1},
		{"is_error null", with(ok, `"is_error":null`), 1},
		{"is_error a string", with(ok, `"is_error":"false"`), 1},
		{"another subtype", with(success, `"subtype":"error_during_execution"`), 1},
		{"subtype missing", with(success, `"sub":"success"`), 1},
		{"after an answer with tool calls", stream(t, streamed("msg_1", 2, textBlock("one"), callBlock), []string{resultLine(5, 2)}), 1},
		{"after a call without streaming", stream(t, []string{blockLine("msg_1", callBlock), resultLine(5, 1)}), 1},
		{"after an answer that did not end", stream(t, streamed("msg_1", 2, textBlock("one"))[:2], []string{resultLine(5, 2)}), 0},
		{"after no answer", []string{good[0], good[end]}, 0},
		{"before init", []string{good[end]}, 0},
		{"no result", good[:end], 1},
		{"no line", nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := play(t, tt.lines, nil)
			wantPlain(t, p.err)
			p.wantNoFinal(t)
			if len(p.turns) != tt.turns {
				t.Errorf("turns = %+v, want %d", p.turns, tt.turns)
			}
			// A result that is no success is told at once.
			if hasResult := len(tt.lines) > 0 && strings.Contains(tt.lines[len(tt.lines)-1], `"type":"result"`); hasResult != p.r.done() || hasResult != (p.lineErr != nil) {
				t.Errorf("done() = %v, error of the line = %v", p.r.done(), p.lineErr)
			}
		})
	}

	t.Run("what follows a result is ignored", func(t *testing.T) {
		after := []string{good[end], good[1], recorded(t, "endpoint-refuses")[0], "not JSON", ""}
		p := play(t, append(slices.Clone(good), after...), nil)
		p.wantSuccess(t, "Text A1\nText B1")
		if len(p.turns) != 1 {
			t.Errorf("turns = %+v, want 1", p.turns)
		}
	})
	t.Run("a broken lock after a result", func(t *testing.T) {
		bad := swap(t, good[0], `"tools":["mcp__ops__echo",`, `"tools":["Bash",`)
		p := play(t, append(slices.Clone(good), "not JSON", bad), nil)
		var lock *lockError
		if !errors.As(p.lineErr, &lock) || lock.kind != lockTool || p.errLine != len(good)+2 {
			t.Errorf("error = %v at line %d, want a lockError at line %d", p.lineErr, p.errLine, len(good)+2)
		}
		if !errors.As(p.err, &lock) {
			t.Errorf("end() error = %v, want the lockError", p.err)
		}
		p.wantTurns(t, report(use(100, 10, 1000, 50), true, "Text A1\nText B1"))
	})
	t.Run("the first error comes back after a failed result", func(t *testing.T) {
		p := play(t, with(ok, `"is_error":true`), nil)
		bad := swap(t, good[0], `"tools":["mcp__ops__echo",`, `"tools":["Bash",`)
		for _, l := range []string{good[1], "not JSON", bad} {
			if err := p.r.line([]byte(l)); !errors.Is(err, errFailed) {
				t.Errorf("line() error = %v, want the error of the result", err)
			}
		}
	})
}

func TestCredentialErrors(t *testing.T) {
	next := streamed("msg_1", 2, textBlock("one"))
	tests := []struct {
		name  string
		lines []string
		// expired says the last line gives ErrCredentialExpired; else no
		// line gives an error.
		expired bool
		// turns is how many answers are reported, none of them final.
		turns int
	}{
		{"assistant authentication_failed", []string{errorLine("x", "authentication_failed")}, true, 0},
		{"assistant oauth_org_not_allowed", []string{errorLine("x", "oauth_org_not_allowed")}, true, 0},
		{"assistant rate_limit", []string{errorLine("x", "rate_limit")}, false, 0},
		{"assistant server_error", []string{errorLine("x", "server_error")}, false, 0},
		{"assistant unknown value", []string{errorLine("x", "authentication_failed_not")}, false, 0},
		{"one retry", []string{retryLine("authentication_failed")}, false, 0},
		{"two retries", []string{retryLine("authentication_failed"), retryLine("authentication_failed")}, true, 0},
		{"two retries oauth_org_not_allowed", []string{retryLine("oauth_org_not_allowed"), retryLine("oauth_org_not_allowed")}, true, 0},
		{"two retries of both kinds", []string{retryLine("oauth_org_not_allowed"), retryLine("authentication_failed")}, true, 0},
		{"two retries around a status", []string{retryLine("authentication_failed"), statusLine, retryLine("authentication_failed")}, true, 0},
		{"two retries around an answer", slices.Concat([]string{retryLine("authentication_failed")}, next, []string{retryLine("authentication_failed")}), false, 1},
		{"two retries around a stream event", []string{retryLine("authentication_failed"), next[0], retryLine("authentication_failed")}, false, 0},
		{"two retries around an assistant event", []string{retryLine("authentication_failed"), errorLine("x", "server_error"), retryLine("authentication_failed")}, false, 0},
		{"two retries around another error", []string{retryLine("authentication_failed"), retryLine("overloaded"), retryLine("authentication_failed")}, false, 0},
		{"three retries rate_limit", []string{retryLine("rate_limit"), retryLine("rate_limit"), retryLine("rate_limit")}, false, 0},
		{"retries server_error", []string{retryLine("server_error"), retryLine("server_error")}, false, 0},
		{"retries unknown value", []string{retryLine("made_up"), retryLine("made_up")}, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := stream(t, tt.lines)
			p := play(t, lines, nil)
			switch {
			case !tt.expired && p.lineErr != nil:
				t.Errorf("error = %v at line %d, want none", p.lineErr, p.errLine)
			case tt.expired && (!errors.Is(p.lineErr, investigations.ErrCredentialExpired) || p.errLine != len(lines)):
				t.Errorf("error = %v at line %d, want ErrCredentialExpired at line %d", p.lineErr, p.errLine, len(lines))
			}
			p.wantNoFinal(t)
			if len(p.turns) != tt.turns {
				t.Errorf("turns = %+v, want %d", p.turns, tt.turns)
			}
		})
	}

	t.Run("recorded with oauth_org_not_allowed", func(t *testing.T) {
		lines := recorded(t, "no-credential")
		lines[2] = swap(t, lines[2], `"authentication_failed"`, `"oauth_org_not_allowed"`)
		if p := play(t, lines, nil); !errors.Is(p.lineErr, investigations.ErrCredentialExpired) || p.errLine != 3 {
			t.Errorf("error = %v at line %d, want ErrCredentialExpired at line 3", p.lineErr, p.errLine)
		}
	})
	t.Run("the answer before keeps its usage", func(t *testing.T) {
		p := play(t, stream(t, []string{blockLine("msg_1", callBlock), errorLine("x", "authentication_failed")}), nil)
		if !errors.Is(p.err, investigations.ErrCredentialExpired) {
			t.Errorf("error = %v, want ErrCredentialExpired", p.err)
		}
		p.wantTurns(t, report(use(5, 0, 0, 1), false, ""))
	})
}

func TestErrorEventIsNoAnswer(t *testing.T) {
	fail := errorLine("x", "server_error")
	turns := []investigations.TurnReport{report(use(5, 0, 0, 2), false, "one"), report(use(5, 0, 0, 3), true, "two")}
	one, two := streamed("msg_1", 2, textBlock("one"), callBlock), streamed("msg_2", 3, textBlock("two"))
	end := []string{resultLine(10, 5)}
	for name, lines := range map[string][]string{
		"between answers":           stream(t, one, []string{fail}, two, end),
		"while an answer streams":   stream(t, one[:2], []string{fail}, one[2:], two, end),
		"with the answer's own id":  stream(t, one[:2], []string{errorLine("msg_1", "server_error")}, one[2:], two, end),
		"after the last answer":     stream(t, one, two, []string{fail}, end),
		"with an error of its own":  stream(t, one, []string{swap(t, fail, `"error":"server_error"`, `"error":{"a":1}`)}, two, end),
		"with a message of its own": stream(t, one, []string{`{"type":"assistant","error":"server_error"}`}, two, end),
		"before the first answer":   stream(t, []string{fail}, one, two, end),
		"at a complete tool answer": stream(t, one[:len(one)-1], []string{fail}, one[len(one)-1:], two, end),
	} {
		t.Run(name, func(t *testing.T) {
			p := play(t, lines, nil)
			p.wantSuccess(t, "two")
			p.wantTurns(t, turns...)
		})
	}
}

func TestBadLines(t *testing.T) {
	answer := blockLine("msg_1", textBlock("one"))
	start := startLine("msg_1", `{"output_tokens":1}`)
	bad := map[string]string{
		"not JSON":                   `Error: something`,
		"cut off":                    answer[:len(answer)-1],
		"two objects":                statusLine + statusLine,
		"an array":                   `[{"type":"system"}]`,
		"empty":                      ``,
		"blank":                      `  `,
		"null":                       `null`,
		"a string":                   `"system"`,
		"a number":                   `7`,
		"deep":                       strings.Repeat(`{"type":`, 20000),
		"no type":                    `{"subtype":"init"}`,
		"type not a string":          `{"type":["system"]}`,
		"system without subtype":     `{"type":"system"}`,
		"no message":                 `{"type":"assistant"}`,
		"message a string":           `{"type":"assistant","message":"x"}`,
		"message without id":         swap(t, answer, `"id":"msg_1",`, ``),
		"message with an empty id":   swap(t, answer, `"id":"msg_1"`, `"id":""`),
		"message id a number":        swap(t, answer, `"id":"msg_1"`, `"id":1`),
		"no content":                 swap(t, answer, `"content"`, `"contents"`),
		"content a string":           swap(t, answer, `[{"type":"text","text":"one"}]`, `"one"`),
		"block a string":             swap(t, answer, `{"type":"text","text":"one"}`, `"one"`),
		"block without type":         swap(t, answer, `"type":"text",`, ``),
		"text a number":              swap(t, answer, `"one"`, `1`),
		"text missing":               swap(t, answer, `,"text":"one"`, ``),
		"assistant without usage":    swap(t, answer, `"usage"`, `"used"`),
		"no event":                   `{"type":"stream_event"}`,
		"event a string":             `{"type":"stream_event","event":"message_stop"}`,
		"event without type":         `{"type":"stream_event","event":{}}`,
		"message_start without id":   swap(t, start, `"id":"msg_1",`, ``),
		"message_start with no body": `{"type":"stream_event","event":{"type":"message_start"}}`,
		"message_start no usage":     swap(t, start, `"usage"`, `"used"`),
		"synthetic without error":    swap(t, answer, `"id":"msg_1"`, `"id":"msg_1","model":"<synthetic>"`),
	}
	for name, line := range bad {
		t.Run(name, func(t *testing.T) {
			p := play(t, stream(t, []string{line, resultLine(1, 1)}), nil)
			wantPlain(t, p.lineErr)
			if p.errLine != 2 || len(p.turns) != 0 {
				t.Errorf("error at line %d with turns %+v, want line 2 and none", p.errLine, p.turns)
			}
		})
	}

	t.Run("a sub-agent", func(t *testing.T) {
		const none, some = `"parent_tool_use_id":null`, `"parent_tool_use_id":"toolu_1"`
		for i, l := range recorded(t, "final-only") {
			if !strings.Contains(l, none) {
				continue
			}
			lines := recorded(t, "final-only")
			lines[i] = swap(t, l, none, some)
			p := play(t, lines, nil)
			wantPlain(t, p.lineErr)
			if p.errLine != i+1 || len(p.turns) != 0 {
				t.Errorf("error at line %d with turns %+v, want line %d and none", p.errLine, p.turns, i+1)
			}
		}
		p := play(t, stream(t, []string{`{"type":"user","parent_tool_use_id":""}`}), nil)
		wantPlain(t, p.lineErr)
	})
	t.Run("unknown events are ignored", func(t *testing.T) {
		unknown := []string{
			`{"type":"made_up","message":7}`,
			`{"type":"system","subtype":"made_up","error":"authentication_failed"}`,
			`{"type":"stream_event","event":{"type":"made_up","usage":7}}`,
			`{"type":"user","message":7}`,
			deltaLine(`{"output_tokens":9}`),
			stopLine,
		}
		p := play(t, stream(t, unknown, streamed("msg_1", 2, textBlock("one")), unknown, []string{resultLine(5, 2)}), nil)
		p.wantSuccess(t, "one")
		p.wantTurns(t, report(use(5, 0, 0, 2), true, "one"))
	})
}

const marker = "STREAMTEXT"

// mark puts marker into every string value of v but those under a key of
// keep.
func mark(v any, keep ...string) any {
	switch v := v.(type) {
	case string:
		return marker + v
	case []any:
		for i := range v {
			v[i] = mark(v[i], keep...)
		}
	case map[string]any:
		for k := range v {
			if !slices.Contains(keep, k) {
				v[k] = mark(v[k], keep...)
			}
		}
	}
	return v
}

func TestErrorsHoldNoStreamText(t *testing.T) {
	failures := 0
	check := func(t *testing.T, lines []string) {
		t.Helper()
		p := play(t, lines, nil)
		if p.err == nil {
			return
		}
		failures++
		for err := p.err; err != nil; err = errors.Unwrap(err) {
			if text := fmt.Sprintf("%v %+v %#v", err, err, err); strings.Contains(strings.ToUpper(text), marker) {
				t.Errorf("the error holds text of the stream: %s", text)
			}
		}
	}
	files, err := filepath.Glob("testdata/*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	keeps := [][]string{
		nil,
		{"type", "subtype"},
		{"type", "subtype", "error"},
		{"type", "subtype", "tools"},
		{"type", "subtype", "tools", "claude_code_version"},
		{"type", "subtype", "tools", "claude_code_version", "mcp_servers"},
		{"type", "subtype", "tools", "claude_code_version", "mcp_servers", "parent_tool_use_id", "error"},
	}
	for _, f := range files {
		lines := recorded(t, strings.TrimSuffix(filepath.Base(f), ".jsonl"))
		for _, keep := range keeps {
			marked := make([]string, len(lines))
			for i, l := range lines {
				var v any
				if err := json.Unmarshal([]byte(l), &v); err != nil {
					t.Fatal(err)
				}
				b, err := json.Marshal(mark(v, keep...))
				if err != nil {
					t.Fatal(err)
				}
				marked[i] = string(b)
				// This line alone, too.
				check(t, slices.Concat(lines[:i], marked[i:i+1], lines[i+1:]))
			}
			check(t, marked)
		}
	}
	// What a JSON decoder quotes in its own errors.
	answer := blockLine("msg_1", textBlock("one"))
	for _, l := range []string{
		marker, `{"type":` + marker, `{"type":"` + marker, `{"` + marker + `":}`,
		swap(t, answer, `"output_tokens":1`, `"output_tokens":"`+marker+`"`),
		swap(t, answer, `"content":[`, `"content":["`+marker+`",`),
		swap(t, resultLine(1, 1), `"outputTokens":1`, `"outputTokens":"`+marker+`"`),
		swap(t, resultLine(1, 1), `"is_error":false`, `"is_error":"`+marker+`"`),
	} {
		check(t, stream(t, []string{l}))
	}
	if failures < 100 {
		t.Errorf("only %d streams failed: the test proves little", failures)
	}
}
