package docstools_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// errStore is the fault a failing port returns.
var errStore = errors.New("store fault")

// fakeDocs is an in-memory Docs. Its Text mirrors the reading contract of
// ADR 0010 §7 as the SQLite ReadText implements it, with the headings of
// ADR 0014 decision 6, so the part rules are tested against the same
// cursors the real store gives.
type fakeDocs struct {
	// docs answers Document, in order of calls for an id when it holds
	// more than one value (the last one repeats).
	docs map[int64][]knowledge.Document
	// pages are the stored pages of each document.
	pages map[int64][]knowledge.Page
	// noText makes the first noText[id] Text calls for an id answer no
	// part, as a document replaced or deleted between the reads would.
	noText map[int64]int

	hits     []knowledge.Hit
	searchQ  []string
	errDoc   error
	errText  error
	errFind  error
	docCalls map[int64]int
	textFrom []knowledge.TextCursor
	textMax  []int

	// errAround fails TextAround, and around, when set, changes what it
	// gives, as a document replaced between the two reads would.
	errAround error
	around    func(knowledge.TextWindow) knowledge.TextWindow
	// aroundMax are the margins TextAround was asked for.
	aroundMax []int
}

func newFake() *fakeDocs {
	return &fakeDocs{
		docs:     map[int64][]knowledge.Document{},
		pages:    map[int64][]knowledge.Page{},
		noText:   map[int64]int{},
		docCalls: map[int64]int{},
	}
}

// add stores an indexed document id of type typ with pages.
func (f *fakeDocs) add(id int64, typ knowledge.Type, pages ...knowledge.Page) {
	f.docs[id] = []knowledge.Document{{ID: id, Name: fmt.Sprintf("doc-%d.md", id), Type: typ, State: knowledge.StateIndexed}}
	f.pages[id] = pages
}

func (f *fakeDocs) Search(_ context.Context, q string) ([]knowledge.Hit, error) {
	f.searchQ = append(f.searchQ, q)
	if f.errFind != nil {
		return nil, f.errFind
	}
	return f.hits, nil
}

func (f *fakeDocs) Document(_ context.Context, id int64) (knowledge.Document, error) {
	if f.errDoc != nil {
		return knowledge.Document{}, f.errDoc
	}
	ds, ok := f.docs[id]
	if !ok {
		return knowledge.Document{}, knowledge.ErrNotFound
	}
	i := min(f.docCalls[id], len(ds)-1)
	f.docCalls[id]++
	return ds[i], nil
}

func (f *fakeDocs) Text(_ context.Context, id int64, from knowledge.TextCursor, maxBytes int,
) ([]knowledge.TextPart, *knowledge.TextCursor, error) {
	f.textFrom = append(f.textFrom, from)
	f.textMax = append(f.textMax, maxBytes)
	if f.errText != nil {
		return nil, nil, f.errText
	}
	if _, ok := f.docs[id]; !ok {
		return nil, nil, knowledge.ErrNotFound
	}
	if f.noText[id] > 0 {
		f.noText[id]--
		return []knowledge.TextPart{}, nil, nil
	}
	return readText(f.pages[id], from, maxBytes)
}

func (f *fakeDocs) TextAround(_ context.Context, id int64, from, to knowledge.TextCursor, margin int,
) (knowledge.TextWindow, error) {
	f.aroundMax = append(f.aroundMax, margin)
	if f.errAround != nil {
		return knowledge.TextWindow{}, f.errAround
	}
	if _, ok := f.docs[id]; !ok {
		return knowledge.TextWindow{}, knowledge.ErrNotFound
	}
	w, err := readAround(f.pages[id], from, to, margin)
	if err == nil && f.around != nil {
		w = f.around(w)
	}
	return w, err
}

// readAround is the SQLite ReadAround of ADR 0021 decision 10 over pages in
// memory.
func readAround(pages []knowledge.Page, from, to knowledge.TextCursor, margin int) (knowledge.TextWindow, error) {
	text := joinPages(pages)
	start, okFrom := absolute(pages, from)
	end, okTo := absolute(pages, to)
	if margin < 0 || !okFrom || !okTo || start > end || !startsRune(text, start) || !startsRune(text, end) {
		return knowledge.TextWindow{}, fmt.Errorf("fake: read around: %w", knowledge.ErrBadRequest)
	}
	lo, hi := max(start-margin, 0), min(end+margin, len(text))
	for !startsRune(text, lo) {
		lo++
	}
	for !startsRune(text, hi) {
		hi--
	}
	return knowledge.TextWindow{Text: text[lo:hi], Start: start - lo, End: end - lo}, nil
}

// joinPages returns the texts of pages joined by one line break each.
func joinPages(pages []knowledge.Page) string {
	texts := make([]string, 0, len(pages))
	for _, p := range pages {
		texts = append(texts, p.Text)
	}
	return strings.Join(texts, "\n")
}

// absolute returns where c lies in joinPages(pages), and whether it names a
// position of them.
func absolute(pages []knowledge.Page, c knowledge.TextCursor) (int, bool) {
	base := 0
	for _, p := range pages {
		if p.Number == c.Page {
			return base + c.Offset, 0 <= c.Offset && c.Offset <= len(p.Text)
		}
		base += len(p.Text) + 1
	}
	return 0, false
}

// startsRune reports whether position i of s, from 0 to len(s), is between
// two characters.
func startsRune(s string, i int) bool { return i == len(s) || utf8.RuneStart(s[i]) }

// readText is the SQLite ReadText of ADR 0010 §7 over pages in memory.
func readText(pages []knowledge.Page, from knowledge.TextCursor, maxBytes int,
) ([]knowledge.TextPart, *knowledge.TextCursor, error) {
	if maxBytes < utf8.UTFMax {
		return nil, nil, knowledge.ErrBadRequest
	}
	explicit := from != (knowledge.TextCursor{})
	startPage := 1
	if explicit {
		if from.Page < 1 || from.Offset < 0 {
			return nil, nil, knowledge.ErrBadRequest
		}
		startPage = from.Page
	}
	budget := min(maxBytes, knowledge.MaxTextPart)
	parts := []knowledge.TextPart{}
	offset := from.Offset
	first := true
	for _, p := range pages {
		if p.Number < startPage {
			continue
		}
		if budget == 0 {
			return parts, &knowledge.TextCursor{Page: p.Number}, nil
		}
		if first {
			first = false
			if explicit && (p.Number != from.Page || from.Offset > len(p.Text) ||
				from.Offset < len(p.Text) && !utf8.RuneStart(p.Text[from.Offset])) {
				return nil, nil, knowledge.ErrBadRequest
			}
		}
		rest := p.Text[offset:]
		n := cutAt(rest, budget)
		if n > 0 {
			in, open := partHeadings(p.Headings, offset, offset+n)
			parts = append(parts, knowledge.TextPart{
				Page: p.Number, Title: p.Title, Offset: offset, Text: rest[:n],
				Headings: in, OpenSection: open,
			})
			budget -= n
		}
		if n < len(rest) {
			return parts, &knowledge.TextCursor{Page: p.Number, Offset: offset + n}, nil
		}
		offset = 0
	}
	if first && explicit {
		return nil, nil, knowledge.ErrBadRequest
	}
	return parts, nil, nil
}

func partHeadings(hs []knowledge.Heading, start, end int) ([]knowledge.Heading, string) {
	var in []knowledge.Heading
	open := ""
	for _, h := range hs {
		if h.Offset <= start {
			open = h.Title
		}
		if h.Offset >= start && h.Offset < end {
			in = append(in, h)
		}
	}
	return slices.Clone(in), open
}

func cutAt(s string, n int) int {
	if len(s) <= n {
		return len(s)
	}
	for i := n; i >= 0 && i > n-utf8.UTFMax; i-- {
		if utf8.RuneStart(s[i]) {
			return i
		}
	}
	return n
}

// deletedAt is a fixed deletion time for deleted documents.
var deletedAt = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
