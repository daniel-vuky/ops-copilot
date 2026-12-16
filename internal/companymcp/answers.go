package companymcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// The bounds of what is shown of an answer, in characters (ADR 0023 decision
// 7).
const (
	// pageChars is the longest part of an answer.
	pageChars = 30_000
	// shownChars is the longest a part may be with its last line once
	// Toolset.Call has filtered it again. It is a little under the length at
	// which Toolset.Call cuts (ADR 0021 decision 2), which would take the
	// last line.
	shownChars = 31_900
	// serverErrorChars is the longest message of a JSON-RPC error.
	serverErrorChars = 1_000
)

// maxCutTurns is how often cutPart tries at most. A part that the filter makes
// too long keeps at most three quarters each turn, so the last keeps an eighth,
// and no filtered text tried grew more than fivefold. The bound is there so
// that a change of the filter cannot make a call spin and keep its slot.
const maxCutTurns = 8

// The fixed lines that stand for what is not shown (ADR 0023 decision 7).
const (
	textImage   = "[An image was left out.]"
	textAudio   = "[An audio recording was left out.]"
	textBinary  = "[A binary file was left out.]"
	textLink    = "[A link was left out.]"
	textNothing = "[The company MCP gave an empty answer.]"
)

// The fixed texts of the errors Claude can act on after a call has left (ADR
// 0023 decisions 7 and 8).
const (
	// textRefused is followed by what the company MCP said, if anything.
	textRefused     = "The company MCP refused the call"
	textNeedsInput  = "The company MCP asked for more input, which nobody can give here; call it in another way"
	textRateLimit   = "The company MCP is limiting requests; wait a little, then try again"
	textAnswerLarge = "The answer of the company MCP is too large; narrow the call"
	textPastEnd     = OffsetArg + " is at or past the end of the answer"
	textNoPart      = "This part of the answer cannot be shown; narrow the call"
)

// Reply is what a call gives Claude. It is filtered.
type Reply struct {
	// Text is the answer, or a part of one. It is empty only beside JSON.
	Text string
	// JSON is a whole answer that is JSON, nil for any other.
	JSON json.RawMessage
}

// reply returns what is shown of an answer from offset on (ADR 0023 decision
// 7). Its error is a *UserError, an *AnswerError for an item of no known kind,
// or wraps the secret filter's. No reply comes with an error.
func reply(a Answer, offset int) (Reply, error) {
	if a.NeedsInput {
		return Reply{}, &UserError{Text: textNeedsInput}
	}
	for _, item := range a.Items {
		if item.Kind < ItemText || item.Kind > ItemLink {
			return Reply{}, &AnswerError{}
		}
	}
	text, isJSON := render(a)
	// The whole is filtered before anything is cut, so a secret across a cut
	// is masked whole.
	whole, err := filtered(text, isJSON)
	switch {
	case err != nil:
		return Reply{}, err
	case a.IsError:
		return Reply{}, &UserError{Text: whole} // Toolset.Call cuts it
	case offset > 0 || utf8.RuneCountInString(whole) > pageChars:
		part, next, err := page(whole, offset)
		if err != nil {
			return Reply{}, err
		}
		if next > 0 {
			part += goesOn(next)
		}
		return Reply{Text: part}, nil
	case isJSON:
		return Reply{JSON: json.RawMessage(whole)}, nil
	default:
		return Reply{Text: whole}, nil
	}
}

// callError returns what a failed call gives: a *UserError for what Claude can
// act on, with what the company MCP said filtered and cut, and any other error
// as it came (ADR 0023 decisions 7 and 8).
func callError(err error) error {
	var refused *ServerError
	var limited *RateLimitError
	var large *TooLargeError
	switch {
	case errors.As(err, &refused):
		message, err := filtered(refused.Message, false)
		if err != nil {
			return err
		}
		if strings.TrimSpace(message) == "" {
			return &UserError{Text: textRefused}
		}
		message, _ = secretfilter.Cut(message, serverErrorChars)
		return &UserError{Text: textRefused + ": " + message}
	case errors.As(err, &limited):
		return &UserError{Text: textRateLimit}
	case errors.As(err, &large):
		return &UserError{Text: textAnswerLarge}
	default:
		return err
	}
}

// render returns an answer as one text, not filtered yet, and whether it is
// JSON (ADR 0023 decision 7). The text is never blank. A text that only looks
// like JSON is text, and so is one beside another item.
func render(a Answer) (text string, isJSON bool) {
	lines := make([]string, 0, len(a.Items))
	hasText := false
	for _, item := range a.Items {
		switch item.Kind {
		case ItemText:
			hasText = hasText || strings.TrimSpace(item.Text) != ""
			lines = append(lines, item.Text)
		case ItemImage:
			lines = append(lines, textImage)
		case ItemAudio:
			lines = append(lines, textAudio)
		case ItemBinary:
			lines = append(lines, textBinary)
		case ItemLink:
			lines = append(lines, textLink)
		}
	}
	// A blank text says nothing, so it does not hide the structured content.
	if !hasText && len(a.Structured) > 0 {
		return string(a.Structured), true
	}
	text = strings.Join(lines, "\n")
	if !hasText {
		text = strings.TrimSpace(text)
	}
	if text == "" {
		return textNothing, false
	}
	return text, len(lines) == 1 && isContainer(text)
}

// isContainer reports whether s is one JSON object or array.
func isContainer(s string) bool {
	start := strings.TrimLeft(s, " \t\r\n")
	return start != "" && (start[0] == '{' || start[0] == '[') && json.Valid([]byte(s))
}

// filtered returns s filtered as a tool's output, as JSON when isJSON, so that
// the filter sees the strings of a document and not their escapes (ADR 0023
// decision 7). Its error wraps the secret filter's, without output.
func filtered(s string, isJSON bool) (string, error) {
	o := secretfilter.Options{ToolOutput: true}
	if isJSON {
		out, err := secretfilter.JSON([]byte(s), o)
		if err != nil {
			return "", fmt.Errorf("companymcp: filter an answer: %w", err)
		}
		return string(out), nil
	}
	out, err := secretfilter.Text(s, o)
	if err != nil {
		return "", fmt.Errorf("companymcp: filter an answer: %w", err)
	}
	return out, nil
}

// page returns the part of a filtered answer that starts at offset, and where
// the next part starts, 0 when there is none (ADR 0023 decision 7). Both count
// characters of the whole. An offset inside a marker goes back to before it.
func page(whole string, offset int) (part string, next int, err error) {
	head, more := secretfilter.Cut(whole, offset)
	if !more {
		return "", 0, &UserError{Text: textPastEnd}
	}
	start := utf8.RuneCountInString(head)
	part, more, err = cutPart(whole[len(head):], start, secretfilter.Filter)
	if err != nil || !more {
		return part, 0, err
	}
	return part, start + utf8.RuneCountInString(part), nil
}

// cutPart returns the first characters of rest, which starts at start in the
// whole answer, and whether more follow. It never splits a marker. filter is
// secretfilter.Filter.
//
// Toolset.Call filters the reply once more, as text, and cuts it. That can make
// the part longer, since it masks numbers of a JSON document that the first
// filter kept. It can also take the last line: a string that holds the name of
// a secret and a quote that nothing closes makes the rest of the part, the last
// line included, the value of the secret. So the part is made shorter until its
// last line comes through whole.
func cutPart(
	rest string, start int, filter func(string, secretfilter.Options) (*secretfilter.View, error),
) (part string, more bool, err error) {
	keep := pageChars
	stepped := false // the turn before left out one character
	for range maxCutTurns {
		part, more = secretfilter.Cut(rest, keep)
		n := utf8.RuneCountInString(part)
		if n == 0 {
			break
		}
		line := ""
		if more {
			line = goesOn(start + n)
		}
		view, err := filter(part+line, secretfilter.Options{ToolOutput: true})
		if err != nil {
			return "", false, fmt.Errorf("companymcp: filter a part: %w", err)
		}
		shown, err := view.Slice(0, len(part+line))
		if err != nil {
			return "", false, fmt.Errorf("companymcp: filter a part: %w", err)
		}
		size := utf8.RuneCountInString(shown)
		if size > shownChars {
			keep = min(n*shownChars/size, n*3/4)
			continue
		}
		if strings.HasSuffix(shown, line) {
			return part, more, nil
		}
		// End the part where the value that took the line starts. When that is
		// the line itself, what opens the value is the end of the part, most
		// often a quote: leave out that one character, and more if the line is
		// still taken then.
		end := valueStart(part, view)
		switch {
		case end < len(part):
			keep, stepped = utf8.RuneCountInString(part[:end]), false
		case !stepped:
			keep, stepped = n-1, true
		default:
			keep, stepped = n*3/4, false
		}
	}
	return "", false, &UserError{Text: textNoPart}
}

// valueStart returns where the masked text at the end of part starts, len(part)
// when its end is not masked. view is of a text that starts with part. After an
// open quote the filter reads every later quote as the end of one value and the
// start of the next, so a quote with masked text before it does not stop it.
func valueStart(part string, view *secretfilter.View) int {
	end := len(part)
	for end > 0 {
		quote := part[end-1] == '"' || part[end-1] == '\''
		between := quote && view.Masked(end-2)
		if !between && !view.Masked(end-1) {
			break
		}
		end--
	}
	return end
}

// goesOn returns the last line of a part that is followed by one at next, with
// the line break before it.
func goesOn(next int) string {
	return fmt.Sprintf("\n[The result goes on. Call again with the same arguments and %s %d.]", OffsetArg, next)
}
