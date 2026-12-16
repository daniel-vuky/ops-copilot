package docstools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Limits of the investigator's tools (ADR 0021 decisions 10, 12 and 13). The
// JSON form of a string is what secretfilter.AppendJSONString writes, its
// quotes included, and is counted in characters. With these bounds an answer
// of either tool stays within 30,000 characters, which leaves room below
// ResultMaxChars for a marker the second filter pass may add.
const (
	// filterMargin is how many bytes of text on each side of a range are
	// filtered with it.
	filterMargin = 64 << 10
	// textJSONMax bounds the JSON form of a get_doc text.
	textJSONMax = 25000
	// sectionsJSONMax bounds the JSON form of a get_doc section list.
	sectionsJSONMax = 4000
	// nameJSONMax bounds the JSON form of the name in get_doc.
	nameJSONMax = 600
	// hitNameJSONMax and hitSectionJSONMax bound the JSON form of the name
	// and of the section title of a hit, and excerptJSONMax that of its
	// excerpt, which also has at most HitSnippetMax characters.
	hitNameJSONMax    = 300
	hitSectionJSONMax = 300
	excerptJSONMax    = 800
	// excerptBefore is how many bytes before the located word an excerpt
	// starts at most.
	excerptBefore = 200
	// wholeTitleMax is the most bytes of a title that storage surely did not
	// cut: a longer one may have lost its end at knowledge.MaxHeadingTitle,
	// at a character boundary.
	wholeTitleMax = knowledge.MaxHeadingTitle - utf8.UTFMax
)

// Filtered runs search_docs and get_doc for the investigator (ADR 0021
// decisions 11 to 13): the inputs and the fixed texts are those of Tools,
// and the answer is one JSON document that holds only filtered text. It is
// safe for concurrent use when its FilteredDocs is. Like Tools it logs
// nothing.
type Filtered struct {
	docs  FilteredDocs
	tools *Tools
}

// NewFiltered returns the investigator's tools over d (ADR 0021 decision
// 11).
func NewFiltered(d FilteredDocs) *Filtered {
	return &Filtered{docs: d, tools: New(d)}
}

// GetDoc runs get_doc for the investigator (ADR 0021 decision 12). It
// answers
//
//	{"doc":1,"name":"…","first_page":1,"last_page":2,
//	 "next":{"page":2,"offset":10},"sections":["…"],"more_sections":3,"text":"…"}
//
// where next is left out at the end of the text, more_sections when every
// title is listed, and the pages when the start is the end of the text.
// Positions are those of the stored text.
//
// Its errors are those of Tools.GetDoc, with two differences: a start inside
// a character is moved back to that character's start, and a document that
// changed while it was read is still being processed. A failure of the
// secret filter is an internal error that wraps the filter's own. No error
// comes with an answer.
func (f *Filtered) GetDoc(ctx context.Context, in GetDocInput) (json.RawMessage, error) {
	r, err := f.readPart(ctx, in)
	if err != nil {
		return nil, err
	}
	raw, err := f.answer(ctx, r)
	if err != nil {
		var ue *UserError
		if errors.As(err, &ue) {
			return nil, err
		}
		return nil, fmt.Errorf("docstools: get_doc %d: %w", in.Doc, err)
	}
	return raw, nil
}

// readPart is Tools.readPart for a start that may lie inside a character: a
// start the library refuses is tried again 1 to 3 bytes earlier, and taken
// when the character there reaches over the start asked for. So the
// positions that are refused do not show where the characters of a masked
// text begin (ADR 0021 decision 12).
func (f *Filtered) readPart(ctx context.Context, in GetDocInput) (docRead, error) {
	r, err := f.tools.readPart(ctx, in)
	if !errors.Is(err, errStart) {
		return r, err
	}
	if in.Page == nil || *in.Page < 1 || in.Offset == nil {
		return docRead{}, errBadPosition(in.Doc)
	}
	for k := 1; k < utf8.UTFMax && *in.Offset-k >= 0; k++ {
		offset := *in.Offset - k
		r, err := f.tools.readPart(ctx, GetDocInput{Doc: in.Doc, Page: in.Page, Offset: &offset})
		if errors.Is(err, errStart) {
			continue
		}
		if err != nil {
			return docRead{}, err
		}
		// At the end of a page the read goes on with the next page, or gives
		// no part: there is no character at offset then.
		if len(r.parts) > 0 && r.parts[0].Page == *in.Page && r.parts[0].Offset == offset {
			if _, size := utf8.DecodeRuneInString(r.parts[0].Text); size > k {
				return r, nil
			}
		}
		break
	}
	return docRead{}, errBadPosition(in.Doc)
}

// answer filters the part r with the text around it and returns the
// answer of GetDoc.
func (f *Filtered) answer(ctx context.Context, r docRead) (json.RawMessage, error) {
	name, err := filterText(r.doc.Name)
	if err != nil {
		return nil, err
	}
	out := strconv.AppendInt([]byte(`{"doc":`), r.doc.ID, 10)
	out = append(out, `,"name":`...)
	out = secretfilter.AppendJSONString(out, shorten(name, nameJSONMax, nameJSONMax))
	if len(r.parts) == 0 {
		return append(out, `,"sections":[],"text":""}`...), nil
	}

	first, last := r.parts[0], r.parts[len(r.parts)-1]
	w, err := f.docs.TextAround(ctx, r.doc.ID,
		knowledge.TextCursor{Page: first.Page, Offset: first.Offset},
		knowledge.TextCursor{Page: last.Page, Offset: last.Offset + len(last.Text)}, filterMargin)
	if changed(err) || err == nil && !samePart(w.Text[w.Start:w.End], r.parts) {
		return nil, errProcessing(r.doc.ID)
	}
	if err != nil {
		return nil, err
	}
	view, err := secretfilter.Filter(w.Text, secretfilter.Options{ToolOutput: true})
	if err != nil {
		return nil, fmt.Errorf("filter the text: %w", err)
	}
	fit, err := fitText(view, w)
	if err != nil {
		return nil, err
	}
	end, lastPage, next := endPart(r, fit)
	text, err := view.Slice(w.Start, w.Start+end)
	if err != nil {
		return nil, fmt.Errorf("slice the text: %w", err)
	}
	titles, err := filterSections(view, w, r.parts, end)
	if err != nil {
		return nil, err
	}

	out = append(out, `,"first_page":`...)
	out = strconv.AppendInt(out, int64(first.Page), 10)
	out = append(out, `,"last_page":`...)
	out = strconv.AppendInt(out, int64(lastPage), 10)
	if next != nil {
		out = append(out, `,"next":{"page":`...)
		out = strconv.AppendInt(out, int64(next.Page), 10)
		out = append(out, `,"offset":`...)
		out = strconv.AppendInt(out, int64(next.Offset), 10)
		out = append(out, '}')
	}
	out = append(out, `,"sections":`...)
	out, more := appendSections(out, titles)
	if more > 0 {
		out = append(out, `,"more_sections":`...)
		out = strconv.AppendInt(out, int64(more), 10)
	}
	out = append(out, `,"text":`...)
	out = secretfilter.AppendJSONString(out, text)
	return append(out, '}'), nil
}

// changed reports whether err, from a TextAround of a range that was read or
// found before, means that the document changed since (ADR 0021 decisions 12
// and 13).
func changed(err error) bool {
	return errors.Is(err, knowledge.ErrNotFound) || errors.Is(err, knowledge.ErrBadRequest)
}

// samePart reports whether text is the texts of parts joined by one line
// break each, as TextAround joins pages.
func samePart(text string, parts []knowledge.TextPart) bool {
	for k, p := range parts {
		if k > 0 {
			if !strings.HasPrefix(text, "\n") {
				return false
			}
			text = text[1:]
		}
		if !strings.HasPrefix(text, p.Text) {
			return false
		}
		text = text[len(p.Text):]
	}
	return text == ""
}

// fitText returns the largest number of bytes of the range of w whose
// filtered text keeps its JSON form within textJSONMax, at a character
// boundary (ADR 0021 decision 12). A longer range never has a shorter form:
// a match shows as its whole marker from its first byte on. One character or
// marker always fits, so the result is above 0 and get_doc moves forward.
func fitText(view *secretfilter.View, w knowledge.TextWindow) (int, error) {
	part := w.Text[w.Start:w.End]
	// boundary moves n back to a character boundary.
	boundary := func(n int) int {
		for n > 0 && n < len(part) && !utf8.RuneStart(part[n]) {
			n--
		}
		return n
	}
	var (
		buf     []byte
		failure error
	)
	// The first n, from 0, for which n+1 bytes do not fit.
	n := sort.Search(len(part), func(i int) bool {
		s, err := view.Slice(w.Start, w.Start+boundary(i+1))
		if err != nil {
			failure = err
			return true
		}
		buf = secretfilter.AppendJSONString(buf[:0], s)
		return utf8.RuneCount(buf) > textJSONMax
	})
	if failure != nil {
		return 0, fmt.Errorf("slice the text: %w", failure)
	}
	return boundary(n), nil
}

// endPart ends the part r after the first fit bytes of its joined text. It
// returns the end, the page of the last byte shown, and the start of the
// next part: r's own when all of r fits, else the first byte not shown. A
// line break between two pages is no position of a page, so a part that
// would end at either side of one ends before it, and the next part starts
// with the later page.
func endPart(r docRead, fit int) (end, page int, next *knowledge.TextCursor) {
	pos := 0 // where the part starts in the joined text
	for k, p := range r.parts {
		stop := pos + len(p.Text)
		if fit < stop {
			return fit, p.Page, &knowledge.TextCursor{Page: p.Page, Offset: p.Offset + fit - pos}
		}
		if k == len(r.parts)-1 {
			return stop, p.Page, r.next
		}
		if fit <= stop+1 {
			after := r.parts[k+1]
			return stop, p.Page, &knowledge.TextCursor{Page: after.Page, Offset: after.Offset}
		}
		pos = stop + 1
	}
	return 0, 0, nil // not reached: r has a part
}

// filterSections returns the filtered titles of the sections that the first
// end bytes of the part cover: the section open at its start, then each
// heading in it, without those that start inside a match and those left
// empty (ADR 0021 decision 12). The open section has no position, so its
// title is filtered alone and shown also when its heading was in a match.
func filterSections(view *secretfilter.View, w knowledge.TextWindow, parts []knowledge.TextPart, end int,
) ([]string, error) {
	var titles []string
	add := func(raw string) error {
		title, err := filterTitle(raw)
		if err == nil && title != "" {
			titles = append(titles, title)
		}
		return err
	}
	// As in newDocPart, a heading at the part's start is the open section.
	p := parts[0]
	if p.OpenSection != "" && (len(p.Headings) == 0 || p.Headings[0].Offset != p.Offset) {
		if err := add(p.OpenSection); err != nil {
			return nil, err
		}
	}
	pos := 0 // where the part starts in the joined text
	for _, p := range parts {
		for _, h := range p.Headings {
			at := pos + h.Offset - p.Offset
			if at >= end {
				return titles, nil
			}
			if view.Masked(w.Start + at) {
				continue
			}
			if err := add(h.Title); err != nil {
				return nil, err
			}
		}
		pos += len(p.Text) + 1
	}
	return titles, nil
}

// appendSections appends the first titles whose JSON array stays within
// sectionsJSONMax characters, and returns how many were left out.
func appendSections(out []byte, titles []string) ([]byte, int) {
	out = append(out, '[')
	var buf []byte
	used := len("[]")
	for i, title := range titles {
		buf = buf[:0]
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = secretfilter.AppendJSONString(buf, title)
		if used += utf8.RuneCount(buf); used > sectionsJSONMax {
			return append(out, ']'), len(titles) - i
		}
		out = append(out, buf...)
	}
	return append(out, ']'), 0
}

// SearchDocs runs search_docs for the investigator (ADR 0021 decision 13).
// It answers
//
//	{"hits":[{"doc":1,"page":2,"offset":0,"name":"…","section":"…","snippet":"…"}]}
//
// where section is left out when it is not known. The snippet is an excerpt
// of the hit's filtered chunk, never the snippet of the search, whose edges
// follow the query. A hit whose text is gone since the search is left out.
//
// Its errors are those of Tools.SearchDocs. A failure of the secret filter
// is an internal error that wraps the filter's own. No error comes with an
// answer.
func (f *Filtered) SearchDocs(ctx context.Context, in SearchInput) (json.RawMessage, error) {
	if strings.TrimSpace(in.Query) == "" {
		return nil, &UserError{Text: textEmptyQuery}
	}
	limit := LimitDefault
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 || limit > LimitMax {
		return nil, &UserError{Text: textBadLimit}
	}
	found, err := f.docs.Search(ctx, in.Query)
	if err != nil {
		return nil, fmt.Errorf("docstools: search_docs: %w", err)
	}
	out := []byte(`{"hits":[`)
	empty := len(out)
	for _, h := range found[:min(len(found), limit)] {
		// Each hit filters a window of about 132 KiB.
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("docstools: search_docs: %w", err)
		}
		snippet, err := f.excerpt(ctx, h)
		if changed(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("docstools: search_docs: doc %d: %w", h.DocumentID, err)
		}
		if len(out) > empty {
			out = append(out, ',')
		}
		// Written at once: snippet may share memory with the window.
		if out, err = appendHit(out, h, snippet); err != nil {
			return nil, fmt.Errorf("docstools: search_docs: doc %d: %w", h.DocumentID, err)
		}
	}
	return append(out, `]}`...), nil
}

// appendHit appends the JSON of hit h with its excerpt.
func appendHit(out []byte, h knowledge.Hit, snippet string) ([]byte, error) {
	name, err := filterText(h.Name)
	if err != nil {
		return nil, err
	}
	section, err := filterTitle(h.Section)
	if err != nil {
		return nil, err
	}
	out = append(out, `{"doc":`...)
	out = strconv.AppendInt(out, h.DocumentID, 10)
	out = append(out, `,"page":`...)
	out = strconv.AppendInt(out, int64(h.Page), 10)
	out = append(out, `,"offset":`...)
	out = strconv.AppendInt(out, int64(h.Start), 10)
	out = append(out, `,"name":`...)
	out = secretfilter.AppendJSONString(out, shorten(name, hitNameJSONMax, hitNameJSONMax))
	if section != "" {
		out = append(out, `,"section":`...)
		out = secretfilter.AppendJSONString(out, shorten(section, hitSectionJSONMax, hitSectionJSONMax))
	}
	out = append(out, `,"snippet":`...)
	out = secretfilter.AppendJSONString(out, snippet)
	return append(out, '}'), nil
}

// excerpt returns the excerpt of hit h (ADR 0021 decision 13): the chunk
// filtered with its margins, folded, filtered again, since the fold can turn
// full-width letters into a key name, and cut to one line around the first
// marked word of the search's snippet, or from the chunk's start when that
// word is not in the filtered text. The error of a document that changed
// since the search is one changed knows.
func (f *Filtered) excerpt(ctx context.Context, h knowledge.Hit) (string, error) {
	w, err := f.docs.TextAround(ctx, h.DocumentID,
		knowledge.TextCursor{Page: h.Page, Offset: h.Start},
		knowledge.TextCursor{Page: h.Page, Offset: h.End}, filterMargin)
	if err != nil {
		return "", err
	}
	stored, err := secretfilter.Filter(w.Text, secretfilter.Options{ToolOutput: true})
	if err != nil {
		return "", fmt.Errorf("filter the text: %w", err)
	}
	chunk, err := stored.Slice(w.Start, w.End)
	if err != nil {
		return "", fmt.Errorf("slice the text: %w", err)
	}
	folded := knowledge.Fold(chunk)
	view, err := secretfilter.Filter(folded, secretfilter.Options{ToolOutput: true})
	if err != nil {
		return "", fmt.Errorf("filter the folded text: %w", err)
	}
	line := func(start, end int) (string, error) {
		s, err := view.Slice(start, end)
		if err != nil {
			return "", fmt.Errorf("slice the folded text: %w", err)
		}
		return filterLine(s)
	}

	start := 0
	word := markedWord(h.Snippet)
	if at := locate(view, folded, word); at >= 0 {
		start = excerptStart(folded, at)
		// Markers and escapes can make the text before the word longer than
		// the excerpt. It then starts at the word.
		lead, err := line(start, at+len(word))
		if err != nil {
			return "", err
		}
		if shorten(lead, HitSnippetMax-2, excerptJSONMax-2) != lead {
			start = at
		}
	}
	s, err := line(start, len(folded))
	if err != nil {
		return "", err
	}
	if start == 0 {
		return shorten(s, HitSnippetMax, excerptJSONMax), nil
	}
	return ellipsis + shorten(s, HitSnippetMax-1, excerptJSONMax-1), nil
}

// markedWord returns the first marked run of a search snippet, or "".
func markedWord(snippet []knowledge.Segment) string {
	for _, s := range snippet {
		if s.Mark && s.Text != "" {
			return s.Text
		}
	}
	return ""
}

// locate returns where word first stands in text as a whole word, outside
// every match of view, which is text filtered, and outside the markers text
// already holds, or -1. So an excerpt does not show where in a secret a word
// is, and a search for "secret" or "key" finds the word and not a marker.
func locate(view *secretfilter.View, text, word string) int {
	if word == "" {
		return -1
	}
	_, step := utf8.DecodeRuneInString(word)
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return -1
		}
		at := from + i
		if wholeWord(text, at, at+len(word)) && !inMarker(text, at) && !anyMasked(view, at, at+len(word)) {
			return at
		}
		from = at + step
	}
}

// wholeWord reports whether no letter or number touches text[start:end], as
// the search's tokenizer splits words.
func wholeWord(text string, start, end int) bool {
	before, _ := utf8.DecodeLastRuneInString(text[:start])
	after, _ := utf8.DecodeRuneInString(text[end:])
	return !isWordRune(before) && !isWordRune(after)
}

// isWordRune reports whether r is a letter or a number.
func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

// inMarker reports whether byte at of text lies in the kind of a
// [REDACTED:<kind>] marker of an earlier filter pass. Only the place of an
// excerpt depends on it. No kind is longer than the bytes it looks back.
func inMarker(text string, at int) bool {
	const lookBack = 64
	before := text[max(at-lookBack, 0):at]
	i := strings.LastIndex(before, "[REDACTED:")
	return i >= 0 && !strings.Contains(before[i:], "]")
}

// anyMasked reports whether a byte of [start, end) lies in a match of view.
func anyMasked(view *secretfilter.View, start, end int) bool {
	for i := start; i < end; i++ {
		if view.Masked(i) {
			return true
		}
	}
	return false
}

// excerptStart returns where an excerpt around the word at at starts: the
// first start of a run of non-space characters at most excerptBefore bytes
// before it, or at itself when there is none.
func excerptStart(text string, at int) int {
	i := at - excerptBefore
	if i <= 0 {
		return 0
	}
	// From the character before, which tells whether i starts a run.
	i--
	for i > 0 && !utf8.RuneStart(text[i]) {
		i--
	}
	space := strings.IndexFunc(text[i:at], unicode.IsSpace)
	if space < 0 {
		return at
	}
	i += space
	run := strings.IndexFunc(text[i:at], func(r rune) bool { return !unicode.IsSpace(r) })
	if run < 0 {
		return at
	}
	return i + run
}

// filterText filters a string that is shown on its own, such as a name.
func filterText(s string) (string, error) {
	out, err := secretfilter.Text(s, secretfilter.Options{ToolOutput: true})
	if err != nil {
		return "", fmt.Errorf("filter a string: %w", err)
	}
	return out, nil
}

// filterLine puts filtered text on one line and filters it again: oneLine
// leaves characters out, which can join a key name or a token that they
// split, and the filter must see it whole before the line is cut.
func filterLine(s string) (string, error) { return filterText(oneLine(s)) }

// filterTitle returns a section title filtered and on one line. A title that
// storage may have cut loses its last run of non-space characters first,
// since the cut may have split a secret (ADR 0021 decision 11). The result
// can be empty.
func filterTitle(title string) (string, error) {
	if len(title) > wholeTitleMax {
		title = strings.TrimRightFunc(title, unicode.IsSpace)
		title = title[:max(strings.LastIndexFunc(title, unicode.IsSpace), 0)]
	}
	title, err := filterText(title)
	if err != nil {
		return "", err
	}
	return filterLine(title)
}

// shorten returns the filtered text s when it has at most maxChars
// characters and its JSON form at most maxJSON. Otherwise it cuts s before a
// marker it would split (secretfilter.Cut) and ends it with "…", within both
// limits (ADR 0021 decisions 12 and 13).
func shorten(s string, maxChars, maxJSON int) string {
	n := utf8.RuneCountInString(s)
	if n <= maxChars && fitJSON(s, maxJSON) == n {
		return s
	}
	cut, _ := secretfilter.Cut(s, min(maxChars-1, fitJSON(s, maxJSON-1)))
	return cut + ellipsis
}

// fitJSON returns how many of the first characters of s have a JSON form of
// at most maxJSON characters together.
func fitJSON(s string, maxJSON int) int {
	const quotes = len(`""`)
	var buf [16]byte
	used, n := quotes, 0
	for i := 0; i < len(s); n++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		used += utf8.RuneCount(secretfilter.AppendJSONString(buf[:0], s[i:i+size])) - quotes
		if used > maxJSON {
			break
		}
		i += size
	}
	return n
}
