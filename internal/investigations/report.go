package investigations

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// The fixed summaries of ADR 0024 §13.
const (
	// SummaryNotFormatted is the summary of a final answer that is not in
	// the report format; the whole answer is then the finding.
	SummaryNotFormatted = "The investigator's answer was not in the report format."
	// SummaryStopped is the summary of a partial finding of a stopped run.
	SummaryStopped = "Partial finding: the run was stopped."
)

// The budget summaries of a partial finding (ADR 0024 §13).
const (
	summaryBudgetTokens = "Partial finding: the run reached its token budget."
	summaryBudgetTurns  = "Partial finding: the run reached its turn budget."
	summaryBudgetTime   = "Partial finding: the run reached its time budget."
)

// Bounds of a report (ADR 0024 §13).
const (
	// reportWindow is how much of the end of the final text the parser
	// reads, in bytes.
	reportWindow = 256 << 10
	// The stored length of each part, in characters (runes).
	summaryMaxChars = 2_000
	findingMaxChars = 64_000
	fixMaxChars     = 128_000
)

// BudgetSummary returns the summary of a partial finding for a run that
// reached budget r: token, turn or time; "" for any other reason (ADR 0024
// §13).
func BudgetSummary(r EndReason) string {
	switch r {
	case ReasonBudgetTokens:
		return summaryBudgetTokens
	case ReasonBudgetTurns:
		return summaryBudgetTurns
	case ReasonBudgetTime:
		return summaryBudgetTime
	default:
		return ""
	}
}

// ParseReport reads the report of ADR 0024 §13 from the final text of a
// run. It reads at most the last 256 KiB of text and, in one pass that
// tracks strings and depth, takes the last top-level JSON object, inside a
// fenced block or not. "summary" and "finding" must be non-empty strings;
// "fix" may be absent or null (no fix), else it is an object whose "text"
// is the fix (absent, null or empty: no fix) and whose "kind" is "diff"
// only when it says so and the text has a line starting "@@", else
// "text". Other members are ignored; of duplicate keys the last wins.
//
// When there is no such object, or it does not hold the members above as
// described, ParseReport returns false and the fallback report: the summary
// SummaryNotFormatted and the whole text as the finding. The report is not
// filtered or cut: FilterReport does that before it is stored.
func ParseReport(text string) (Report, bool) {
	window := text
	if len(window) > reportWindow {
		window = window[len(window)-reportWindow:]
	}
	if obj, ok := lastObject(window); ok {
		if r, ok := decodeReport(obj); ok {
			return r, true
		}
	}
	return Report{Summary: SummaryNotFormatted, Finding: text}, false
}

// PartialReport is the partial finding of ADR 0024 §13: the report text
// yields through ParseReport, else text as the finding with summary and no
// fix. An empty text gives no report.
func PartialReport(text, summary string) Report {
	if text == "" {
		return Report{}
	}
	if r, ok := ParseReport(text); ok {
		return r
	}
	return Report{Summary: summary, Finding: text}
}

// FilterReport makes r ready to store (ADR 0024 §5, §13): each part is
// cleaned by CleanText, filtered by secretfilter.Text with no exemption,
// then cut by secretfilter.Cut to 2,000 (summary), 64,000 (finding) or
// 128,000 (fix) characters. When any part fails the filter, it returns no
// report and an error wrapping ErrFilter. In the result FixKind is set
// exactly when Fix is: a fix with no kind, an unknown one, or a diff with
// no line starting "@@" is FixText.
func FilterReport(r Report) (Report, error) {
	summary, err := filterPart(r.Summary, summaryMaxChars)
	if err != nil {
		return Report{}, fmt.Errorf("%w: summary: %w", ErrFilter, err)
	}
	finding, err := filterPart(r.Finding, findingMaxChars)
	if err != nil {
		return Report{}, fmt.Errorf("%w: finding: %w", ErrFilter, err)
	}
	fix, err := filterPart(r.Fix, fixMaxChars)
	if err != nil {
		return Report{}, fmt.Errorf("%w: fix: %w", ErrFilter, err)
	}
	return Report{Summary: summary, Finding: finding, Fix: fix, FixKind: fixKind(r.FixKind, fix)}, nil
}

// FilterFinding makes a provisional finding ready to store (ADR 0024
// §12.4): CleanText, secretfilter.Text with no exemption, then a cut to
// 64,000 characters. A filter failure returns "" and an error wrapping
// ErrFilter.
func FilterFinding(text string) (string, error) {
	out, err := filterPart(text, findingMaxChars)
	if err != nil {
		return "", fmt.Errorf("%w: finding: %w", ErrFilter, err)
	}
	return out, nil
}

// CleanText replaces each NUL byte and each byte that is not valid UTF-8
// with U+FFFD, so model or tool text never fails a text CHECK (ADR 0024
// §5).
func CleanText(s string) string {
	if utf8.ValidString(s) && strings.IndexByte(s, 0) < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == 0 || (r == utf8.RuneError && size == 1) {
			b.WriteRune(utf8.RuneError)
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}

// filterPart cleans, filters with no exemption, then cuts s to maxChars
// characters. "" stays "" without reaching the filter.
func filterPart(s string, maxChars int) (string, error) {
	if s == "" {
		return "", nil
	}
	out, err := secretfilter.Text(CleanText(s), secretfilter.Options{})
	if err != nil {
		return "", err
	}
	out, _ = secretfilter.Cut(out, maxChars)
	return out, nil
}

// fixKind returns the stored kind of fix as declared by kind: "" with no
// fix, FixDiff for a declared diff with a line starting "@@", else FixText.
func fixKind(kind FixKind, fix string) FixKind {
	switch {
	case fix == "":
		return ""
	case kind == FixDiff && hasHunk(fix):
		return FixDiff
	default:
		return FixText
	}
}

// hasHunk reports whether s has a line starting "@@".
func hasHunk(s string) bool {
	return strings.HasPrefix(s, "@@") || strings.Contains(s, "\n@@")
}

// lastObject returns the last top-level JSON object of s, found in one
// forward pass that tracks string state and brace depth. Quotes count
// everywhere, prose included, so an unbalanced quote before the object
// hides it: the caller then falls back. Depth is a counter, so deep
// nesting costs no stack.
func lastObject(s string) (string, bool) {
	var (
		inString, escaped bool
		depth             int
		cur               = -1
		start, end        = -1, -1
	)
	for i := range len(s) {
		c := s[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			if depth == 0 {
				cur = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 {
					start, end = cur, i+1
				}
			}
		}
	}
	if start < 0 {
		return "", false
	}
	return s[start:end], true
}

// decodeReport decodes obj into a report as ParseReport describes. Members
// are decoded into a map of raw values so keys match exactly, the last of
// duplicate keys wins, and a type mismatch is detected.
func decodeReport(obj string) (Report, bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(obj), &m); err != nil {
		return Report{}, false
	}
	summary, ok := nonEmptyString(m["summary"])
	if !ok {
		return Report{}, false
	}
	finding, ok := nonEmptyString(m["finding"])
	if !ok {
		return Report{}, false
	}
	r := Report{Summary: summary, Finding: finding}
	raw, present := m["fix"]
	if !present || isNull(raw) {
		return r, true
	}
	var f map[string]json.RawMessage
	if err := json.Unmarshal(raw, &f); err != nil {
		return Report{}, false // a fix that is not an object
	}
	var text string
	if t, present := f["text"]; present && !isNull(t) {
		if err := json.Unmarshal(t, &text); err != nil {
			return Report{}, false // a fix text that is not a string
		}
	}
	var kind string
	if k, present := f["kind"]; present {
		_ = json.Unmarshal(k, &kind) // a kind that is not a string is text
	}
	r.Fix = text
	r.FixKind = fixKind(FixKind(kind), text)
	return r, true
}

// nonEmptyString returns raw as a string when it is a non-empty JSON
// string.
func nonEmptyString(raw json.RawMessage) (string, bool) {
	if raw == nil || isNull(raw) {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || s == "" {
		return "", false
	}
	return s, true
}

// isNull reports whether raw is the JSON literal null.
func isNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}
