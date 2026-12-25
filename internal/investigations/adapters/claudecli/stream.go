package claudecli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// Version is the pinned version of the Claude CLI, the only one whose stream
// the reader accepts (ADR 0029 decisions 1 and 5).
const Version = "2.1.326"

// serverName is the one MCP server the CLI is given, and toolPrefix what the
// CLI puts before the name of each of its tools.
const (
	serverName = "ops"
	toolPrefix = "mcp__" + serverName + "__"
)

// syntheticModel is the model the CLI names in messages of its own.
const syntheticModel = "<synthetic>"

// maxFigure bounds one token figure. It is far above any real one, and low
// enough that no sum of figures overflows.
const maxFigure = 1 << 40

// The errors of the reader. Their texts are fixed: none holds a word of the
// stream, and none wraps an error of the JSON decoder, which can quote it.
var (
	// errNotReady says that the CLI has no connection to the internal
	// endpoint, or got no tool from it. A retry can help.
	errNotReady = errors.New("claudecli: the CLI did not reach the internal tools")

	errBadLine    = errors.New("claudecli: a line of the CLI is not a JSON object")
	errBadEvent   = errors.New("claudecli: an event of the CLI cannot be read")
	errBadOrder   = errors.New("claudecli: an answer went on after its end")
	errSubAgent   = errors.New("claudecli: the CLI ran a sub-agent")
	errFailed     = errors.New("claudecli: the CLI reported a failure")
	errNoAnswer   = errors.New("claudecli: the CLI ended without a final answer")
	errNoResult   = errors.New("claudecli: the CLI ended without a result")
	errCredential = fmt.Errorf("claudecli: the CLI cannot sign in: %w", investigations.ErrCredentialExpired)
)

// The kinds of a broken lock (ADR 0029 decision 5).
const (
	lockOrder   = "order"
	lockTool    = "tool"
	lockServer  = "server"
	lockVersion = "version"
)

// lockError is a broken lock: the CLI is not held to the read-only tools, or
// is not the pinned version. It wraps an *investigations.CheckError with
// CheckLockBroken.
type lockError struct {
	// kind is one of the lock constants, for the log.
	kind string
}

// Error returns a fixed text, without the kind.
func (e *lockError) Error() string { return "claudecli: the lock of the CLI is broken" }

// Unwrap returns the *investigations.CheckError.
func (e *lockError) Unwrap() error {
	return &investigations.CheckError{Reason: investigations.CheckLockBroken}
}

// reader reads the stream-json output of one CLI process, line by line (ADR
// 0029 decision 5). It is not safe for concurrent use.
//
// At most one answer is open: the one whose events are arriving. When it is
// complete, one with a tool call is reported at once; one without waits,
// until the first block of another answer shows that it was not the final
// one, or the result shows that it was. So while an answer waits, the open
// one has no block yet, and may still turn out to be no answer. When the run
// fails while an answer waits, end reports it as not final.
type reader struct {
	turn func(investigations.TurnReport) error

	hasInit bool
	// ended says a result was read.
	ended bool
	// err is the first error; the stream is not read after it.
	err error
	// refused says turn refused an answer; it is not called again.
	refused bool

	open    *answer
	waiting *answer
	// complete holds the message ids of the complete answers, so none is
	// reported twice.
	complete map[string]struct{}
	// reported is the usage of every Turn so far.
	reported investigations.Usage
	// latest is the text of the latest answer that holds text.
	latest string
	// refusals counts the api_retry events in a row that say the
	// credential does not work.
	refusals int
}

// answer is what the reader keeps of one message id.
type answer struct {
	id string
	// streamed says it began with a message_start, and so is complete at
	// its message_stop.
	streamed bool
	// blocks, text and calls say it has an assistant event, a text that is
	// not empty and a tool call.
	blocks, text, calls bool
	usage               investigations.Usage
}

// newReader returns a reader that gives each complete answer to turn. An
// error of turn ends the run.
func newReader(turn func(investigations.TurnReport) error) *reader {
	return &reader{turn: turn, complete: map[string]struct{}{}}
}

// line reads one line, without its line break; it does not keep b. An error
// ends the run: every later call returns the first one and reads nothing.
// After a result that gave no error, line still checks the lock of every
// init, and ignores the rest.
func (r *reader) line(b []byte) error {
	switch {
	case r.err != nil:
	case r.ended:
		r.err = lockAfterResult(b)
	default:
		r.err = r.read(b)
	}
	return r.err
}

// inited reports whether an init that keeps the lock was read.
func (r *reader) inited() bool { return r.hasInit }

// done reports whether a result was read.
func (r *reader) done() bool { return r.ended }

// text returns the text so far: that of the latest answer that holds text,
// complete or not.
func (r *reader) text() string { return r.latest }

// end returns how the run ended, once no more lines come: the text so far,
// and nil only after a result that says success and follows a final answer.
//
// A run that failed keeps the usage of its answers (ADR 0029, Consequences):
// unless turn refused one before, end gives turn the complete answer that
// still waits, as not final. A streamed answer without its message_stop is
// not complete. When turn refuses this one, the error wraps the run's own
// error first, then the refusal. A second call reports nothing.
func (r *reader) end() (investigations.Outcome, error) {
	if r.err == nil && !r.ended {
		r.err = errNoResult
	}
	if r.err != nil && !r.refused {
		if err := r.reportLast(); err != nil {
			r.err = fmt.Errorf("%w; %w", r.err, err)
		}
	}
	return investigations.Outcome{Text: r.latest}, r.err
}

// reportLast gives turn the answer that is complete but not reported when
// the run fails.
func (r *reader) reportLast() error {
	if err := r.finishUnstreamed(); err != nil {
		return err
	}
	return r.reportWaiting()
}

// read reads one line. The lock is checked before anything else.
func (r *reader) read(b []byte) error {
	event, ok := object(b)
	if !ok {
		return errBadLine
	}
	kind, ok := str(event["type"])
	if !ok {
		return errBadEvent
	}
	var subtype string
	switch kind {
	case "system":
		if subtype, ok = str(event["subtype"]); !ok {
			return errBadEvent
		}
		if subtype == "init" {
			if err := checkInit(event); err != nil {
				return err
			}
			r.hasInit = true
		}
	case "assistant", "stream_event":
		if !r.hasInit {
			return &lockError{kind: lockOrder}
		}
	}
	if !absent(event["parent_tool_use_id"]) {
		return errSubAgent
	}
	switch kind {
	case "system":
		if subtype == "api_retry" {
			return r.retry(event)
		}
		return nil
	case "assistant":
		return r.assistant(event)
	case "stream_event":
		return r.streamEvent(event)
	case "result":
		r.ended = true
		return r.result(event)
	default:
		return nil
	}
}

// lockAfterResult checks the lock of an init that follows the result. Any
// other line, and an init that only says ops is not ready, gives nil.
func lockAfterResult(b []byte) error {
	event, ok := object(b)
	if !ok {
		return nil
	}
	kind, _ := str(event["type"])
	subtype, _ := str(event["subtype"])
	if kind != "system" || subtype != "init" {
		return nil
	}
	if err := checkInit(event); !errors.Is(err, errNotReady) {
		return err
	}
	return nil
}

// checkInit checks the lock: the pinned version, only tools of ops, and no
// other server. What it cannot read is a broken lock too. A lock that holds
// while ops is not connected or lists no tool gives errNotReady.
func checkInit(event map[string]json.RawMessage) error {
	if version, ok := str(event["claude_code_version"]); !ok || version != Version {
		return &lockError{kind: lockVersion}
	}
	tools, ok := list(event["tools"])
	if !ok {
		return &lockError{kind: lockTool}
	}
	for _, tool := range tools {
		if name, ok := str(tool); !ok || !strings.HasPrefix(name, toolPrefix) {
			return &lockError{kind: lockTool}
		}
	}
	// A second server is not ours, whatever its name.
	servers, ok := list(event["mcp_servers"])
	if !ok || len(servers) > 1 {
		return &lockError{kind: lockServer}
	}
	connected := false
	for _, raw := range servers {
		server, ok := object(raw)
		if !ok {
			return &lockError{kind: lockServer}
		}
		if name, ok := str(server["name"]); !ok || name != serverName {
			return &lockError{kind: lockServer}
		}
		status, ok := str(server["status"])
		connected = ok && status == "connected"
	}
	if !connected || len(tools) == 0 {
		return errNotReady
	}
	return nil
}

// retry reads an api_retry event: the second in a row that says the
// credential does not work ends the run.
func (r *reader) retry(event map[string]json.RawMessage) error {
	if !credentialError(event["error"]) {
		r.refusals = 0
		return nil
	}
	r.refusals++
	if r.refusals > 1 {
		return errCredential
	}
	return nil
}

// assistant reads an assistant event: some blocks of an answer, or, with an
// error, a message of the CLI's own that is no answer.
func (r *reader) assistant(event map[string]json.RawMessage) error {
	r.refusals = 0
	message, ok := object(event["message"])
	id, hasID := str(message["id"])

	if failure := event["error"]; !absent(failure) {
		// It is an event of another message, so it completes an answer that
		// came without streaming.
		if r.open != nil && !r.open.streamed && r.open.id != id {
			if err := r.finish(); err != nil {
				return err
			}
		}
		if credentialError(failure) {
			return errCredential
		}
		return nil
	}

	if !ok || !hasID || id == "" {
		return errBadEvent
	}
	// A message of the CLI's own says so with an error; without one it is
	// neither that nor an answer of the model.
	if model, ok := str(message["model"]); ok && model == syntheticModel {
		return errBadEvent
	}
	text, calls, ok := blocks(message["content"])
	if !ok {
		return errBadEvent
	}
	if r.open == nil || r.open.id != id {
		if err := r.begin(&answer{id: id}); err != nil {
			return err
		}
	}
	if !r.open.streamed {
		u, ok := usage(message["usage"], investigations.Usage{}, apiFigures)
		if !ok {
			return errBadEvent
		}
		r.open.usage = u
	}
	// The model went on, so the answer that waits was not the final one.
	if err := r.reportWaiting(); err != nil {
		return err
	}
	r.open.blocks = true
	r.open.calls = r.open.calls || calls
	if text != "" {
		if r.open.text {
			text = r.latest + "\n" + text
		}
		r.open.text, r.latest = true, text
	}
	return nil
}

// streamEvent reads an event of the API: the start, the figures and the end
// of a streamed answer. Any other is ignored.
func (r *reader) streamEvent(event map[string]json.RawMessage) error {
	r.refusals = 0
	inner, ok := object(event["event"])
	if !ok {
		return errBadEvent
	}
	kind, ok := str(inner["type"])
	if !ok {
		return errBadEvent
	}
	current := r.open != nil && r.open.streamed
	switch kind {
	case "message_start":
		message, ok := object(inner["message"])
		if !ok {
			return errBadEvent
		}
		id, ok := str(message["id"])
		if !ok || id == "" {
			return errBadEvent
		}
		u, ok := usage(message["usage"], investigations.Usage{}, apiFigures)
		if !ok {
			return errBadEvent
		}
		return r.begin(&answer{id: id, streamed: true, usage: u})
	case "message_delta":
		if !current || absent(inner["usage"]) {
			return nil
		}
		if r.open.usage, ok = usage(inner["usage"], r.open.usage, apiFigures); !ok {
			return errBadEvent
		}
	case "message_stop":
		if current {
			return r.finish()
		}
	}
	return nil
}

// result reads the result: the run succeeds when it says so and an answer
// waits to be the final one.
func (r *reader) result(event map[string]json.RawMessage) error {
	// A streamed answer without its message_stop never became complete. If
	// it has a block, nothing waits, and the run fails below.
	if err := r.finishUnstreamed(); err != nil {
		return err
	}
	subtype, ok := str(event["subtype"])
	if !ok || subtype != "success" || string(event["is_error"]) != "false" {
		return errFailed
	}
	if r.waiting == nil {
		return errNoAnswer
	}
	total, ok := totals(event["modelUsage"])
	if !ok {
		return errBadEvent
	}
	// The final Turn also carries what the totals hold beyond the figures
	// reported before and its own.
	u, before := r.waiting.usage, r.reported
	r.waiting = nil
	return r.report(investigations.Usage{
		Input:         max(u.Input, total.Input-before.Input),
		CacheCreation: max(u.CacheCreation, total.CacheCreation-before.CacheCreation),
		CacheRead:     max(u.CacheRead, total.CacheRead-before.CacheRead),
		Output:        max(u.Output, total.Output-before.Output),
	}, true)
}

// begin makes a the open answer. The one before it, if any, is over.
func (r *reader) begin(a *answer) error {
	if _, again := r.complete[a.id]; again || r.open != nil && r.open.id == a.id {
		return errBadOrder
	}
	if err := r.finish(); err != nil {
		return err
	}
	r.open = a
	return nil
}

// finish completes the open answer. One with no block is no answer.
func (r *reader) finish() error {
	a := r.open
	r.open = nil
	if a == nil || !a.blocks {
		return nil
	}
	r.complete[a.id] = struct{}{}
	if a.calls {
		return r.report(a.usage, false)
	}
	r.waiting = a
	return nil
}

// finishUnstreamed completes the open answer when it came without streaming:
// no event of its own says where it ends.
func (r *reader) finishUnstreamed() error {
	if r.open == nil || r.open.streamed {
		return nil
	}
	return r.finish()
}

// reportWaiting gives turn the answer that waits, if any, as not final.
func (r *reader) reportWaiting() error {
	a := r.waiting
	r.waiting = nil
	if a == nil {
		return nil
	}
	return r.report(a.usage, false)
}

// report gives turn one answer.
func (r *reader) report(u investigations.Usage, final bool) error {
	r.reported = add(r.reported, u)
	if err := r.turn(investigations.TurnReport{Usage: u, Final: final, Text: r.latest}); err != nil {
		r.refused = true
		return fmt.Errorf("claudecli: the turn was refused: %w", err)
	}
	return nil
}

// credentialError reports whether an event's error says that the credential
// does not work.
func credentialError(raw json.RawMessage) bool {
	kind, ok := str(raw)
	return ok && (kind == "authentication_failed" || kind == "oauth_org_not_allowed")
}

// blocks reads the content of an assistant event: its texts that are not
// empty, joined by a line break, and whether it holds a tool call. A block of
// a type not known here counts as a call, so its answer is never final.
func blocks(raw json.RawMessage) (text string, calls, ok bool) {
	content, ok := list(raw)
	if !ok {
		return "", false, false
	}
	var texts []string
	for _, raw := range content {
		block, ok := object(raw)
		if !ok {
			return "", false, false
		}
		kind, ok := str(block["type"])
		if !ok {
			return "", false, false
		}
		switch kind {
		case "text":
			s, ok := str(block["text"])
			if !ok {
				return "", false, false
			}
			if s != "" {
				texts = append(texts, s)
			}
		case "thinking", "redacted_thinking":
		default: // tool_use, and what is not known
			calls = true
		}
	}
	return strings.Join(texts, "\n"), calls, true
}

// figures are the names of the four figures of a Usage.
type figures struct {
	input, cacheCreation, cacheRead, output string
}

var (
	// apiFigures are the names in a usage of the API.
	apiFigures = figures{"input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens", "output_tokens"}
	// totalFigures are the names in the modelUsage of a result.
	totalFigures = figures{"inputTokens", "cacheCreationInputTokens", "cacheReadInputTokens", "outputTokens"}
)

// usage returns u with the figures of raw over it; one that is missing or
// null stays. It is false when raw is no object, or a figure is not a whole
// number from 0 to maxFigure.
func usage(raw json.RawMessage, u investigations.Usage, names figures) (investigations.Usage, bool) {
	fields, ok := object(raw)
	if !ok {
		return investigations.Usage{}, false
	}
	for _, f := range []struct {
		name string
		to   *int64
	}{
		{names.input, &u.Input},
		{names.cacheCreation, &u.CacheCreation},
		{names.cacheRead, &u.CacheRead},
		{names.output, &u.Output},
	} {
		if absent(fields[f.name]) {
			continue
		}
		var n int64
		if json.Unmarshal(fields[f.name], &n) != nil || n < 0 || n > maxFigure {
			return investigations.Usage{}, false
		}
		*f.to = n
	}
	return u, true
}

// totals returns the sum over the models of a result's modelUsage.
func totals(raw json.RawMessage) (investigations.Usage, bool) {
	models, ok := object(raw)
	if !ok {
		return investigations.Usage{}, false
	}
	var sum investigations.Usage
	for _, raw := range models {
		u, ok := usage(raw, investigations.Usage{}, totalFigures)
		if !ok {
			return investigations.Usage{}, false
		}
		sum = add(sum, u)
	}
	return sum, true
}

func add(a, b investigations.Usage) investigations.Usage {
	return investigations.Usage{
		Input:         a.Input + b.Input,
		CacheCreation: a.CacheCreation + b.CacheCreation,
		CacheRead:     a.CacheRead + b.CacheRead,
		Output:        a.Output + b.Output,
	}
}

// The helpers below read one JSON value, and say false for a missing one,
// null and any other type. Objects are read as maps because the decoder
// matches the fields of a struct without regard to case, and leaves one that
// is null as it was: the lock check must see neither as a good value.

func absent(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

func object(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil, false
	}
	return m, m != nil
}

func list(raw json.RawMessage) ([]json.RawMessage, bool) {
	var l []json.RawMessage
	if json.Unmarshal(raw, &l) != nil {
		return nil, false
	}
	return l, l != nil
}

func str(raw json.RawMessage) (string, bool) {
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}
