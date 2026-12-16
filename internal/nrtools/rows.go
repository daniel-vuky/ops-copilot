package nrtools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Limits of an answer in characters (ADR 0022 decisions 3 and 5). With the
// fixed notes, what stands beside the rows stays within 2,000.
const (
	// rowsMax bounds the rows of an answer with the commas between them. A
	// first row over it is sent alone.
	rowsMax = 28_000
	// messagesMax bounds the JSON form of the list of New Relic's messages.
	messagesMax = 1_000
	// queryErrorMax bounds what New Relic said of a refused query.
	queryErrorMax = 1_000
)

// maxCutTurns is how often cutFiltered cuts a text at most. No text
// tried needed more than 2 cuts; the bound is there so that a change of the
// filter cannot make a call spin and keep its slot.
const maxCutTurns = 8

// ellipsis is the last item of a list of messages that is not whole. It is an
// item of its own, since text right after the name of a secret is taken for
// the secret when Toolset.Call filters the answer again.
const ellipsis = "…"

// answer is what a tool found, before the filter (ADR 0022 decision 5).
type answer struct {
	// since and until are the span read, "" when it is not known.
	since, until string
	// messages are New Relic's.
	messages []string
	// notes are fixed texts of this package. They are not filtered.
	notes []string
	// rows are all rows New Relic gave, and offset is the first to show.
	rows   []json.RawMessage
	offset int
	// identifiers are the identifier fields of the rows, nil for none.
	identifiers []string
}

// encode returns the answer as one JSON document that holds only filtered
// text and the fixed notes:
//
//	{"since":"…","until":"…","messages":["…"],"notes":["…"],
//	 "row_count":3,"offset":0,"next_offset":2,"rows":[…]}
//
// where since, until, messages and notes are left out when there are none,
// and next_offset when no row follows. The rows come last, so a first row
// that Toolset.Call has to cut takes nothing else with it.
//
// An error is the context's as it came, or wraps the secret filter's. No
// error comes with an answer.
func (a answer) encode(ctx context.Context) (json.RawMessage, error) {
	rows, next, err := a.page(ctx)
	if err != nil {
		return nil, err
	}
	out := []byte{'{'}
	if a.since != "" {
		out = append(out, `"since":`...)
		out = secretfilter.AppendJSONString(out, a.since)
		out = append(out, ',')
	}
	if a.until != "" {
		out = append(out, `"until":`...)
		out = secretfilter.AppendJSONString(out, a.until)
		out = append(out, ',')
	}
	messages, err := fitMessages(a.messages)
	if err != nil {
		return nil, err
	}
	out = appendList(out, "messages", messages)
	out = appendList(out, "notes", a.notes)
	out = append(out, `"row_count":`...)
	out = strconv.AppendInt(out, int64(len(a.rows)), 10)
	out = append(out, `,"offset":`...)
	out = strconv.AppendInt(out, int64(a.offset), 10)
	if next > 0 {
		out = append(out, `,"next_offset":`...)
		out = strconv.AppendInt(out, int64(next), 10)
	}
	out = append(out, `,"rows":[`...)
	out = append(out, rows...)
	return append(out, `]}`...), nil
}

// page returns the filtered rows from offset on that fit in rowsMax, with
// commas between them, and the offset of the first row left out, 0 for none.
// The first row is always there, so paging moves forward. Each row is
// measured after the filter, since a marker can make it longer.
func (a answer) page(ctx context.Context) (rows []byte, next int, err error) {
	o := secretfilter.Options{ToolOutput: true, Identifiers: a.identifiers}
	used := 0
	for i := a.offset; i < len(a.rows); i++ {
		// A row can hold up to 4 MiB.
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		row, err := secretfilter.JSON(a.rows[i], o)
		if err != nil {
			return nil, 0, fmt.Errorf("nrtools: filter a row: %w", err)
		}
		used += utf8.RuneCount(row)
		if i > a.offset {
			used++ // the comma
			if used > rowsMax {
				return rows, i, nil
			}
			rows = append(rows, ',')
		}
		rows = append(rows, row...)
	}
	return rows, 0, nil
}

// appendList appends the member name with the list of items and a comma, or
// nothing when there is no item.
func appendList(dst []byte, name string, items []string) []byte {
	if len(items) == 0 {
		return dst
	}
	dst = secretfilter.AppendJSONString(dst, name)
	dst = append(dst, `:[`...)
	for i, item := range items {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = secretfilter.AppendJSONString(dst, item)
	}
	return append(dst, `],`...)
}

// fitMessages returns the filtered messages whose JSON list stays within
// messagesMax characters. Empty ones are left out. The first that does not
// fit is cut, and the list ends there with the ellipsis, for which there is
// always room.
func fitMessages(messages []string) ([]string, error) {
	const brackets, comma = len(`[]`), len(`,`)
	room := messagesMax - brackets - comma - jsonLen(ellipsis)
	var items []string
	for _, m := range messages {
		text, err := filterText(m)
		if err != nil {
			return nil, err
		}
		if text == "" {
			continue
		}
		shown, err := cutFiltered(text, func(s string) int { return fitJSON(s, room) })
		if err != nil {
			return nil, err
		}
		if shown != "" {
			items = append(items, shown)
			room -= jsonLen(shown) + comma
		}
		if shown != text {
			return append(items, ellipsis), nil
		}
	}
	return items, nil
}

// filterText filters a text of New Relic's that is shown on its own.
func filterText(s string) (string, error) {
	out, err := secretfilter.Text(s, secretfilter.Options{ToolOutput: true})
	if err != nil {
		return "", fmt.Errorf("nrtools: filter a text: %w", err)
	}
	return out, nil
}

// cutFiltered cuts the filtered text s to its first fit(s) characters, never
// inside a marker. What a cut leaves is filtered again, so that the filter of
// Toolset.Call finds nothing more in it: a cut before the marker of
// "Authorization: Bearer [REDACTED:…]" leaves "Bearer" as the value of the
// header, for one. A marker that adds can make the text too long again, so it
// is cut again, at most maxCutTurns times. A text that does not fit even then
// gives "", so that nothing of it is shown.
func cutFiltered(s string, fit func(s string) int) (string, error) {
	cut, wasCut := secretfilter.Cut(s, fit(s))
	for range maxCutTurns {
		if !wasCut {
			return s, nil
		}
		var err error
		if s, err = filterText(cut); err != nil {
			return "", err
		}
		cut, wasCut = secretfilter.Cut(s, fit(s))
	}
	if wasCut {
		return "", nil
	}
	return s, nil
}

// fitJSON returns how many of the first characters of s have a JSON form of
// at most maxJSON characters together, its quotes included.
func fitJSON(s string, maxJSON int) int {
	const quotes = len(`""`)
	used, n := quotes, 0
	for i := 0; i < len(s); n++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		if used += jsonLen(s[i:i+size]) - quotes; used > maxJSON {
			break
		}
		i += size
	}
	return n
}

// jsonLen returns the length of the JSON form of s in characters, its quotes
// included.
func jsonLen(s string) int {
	var buf [16]byte
	return utf8.RuneCount(secretfilter.AppendJSONString(buf[:0], s))
}
