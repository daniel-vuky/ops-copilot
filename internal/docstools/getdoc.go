package docstools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// GetDocInput is the input of get_doc (ADR 0014 decision 7).
type GetDocInput struct {
	// Doc is the document's number.
	Doc int64
	// Page and Offset are the start (ADR 0010 §7); nil Page and Offset
	// mean the first stored page. A Page without an Offset starts at the
	// page's first byte. Pages count from 1: a Page given below 1, 0
	// included, is not a valid start.
	Page, Offset *int
}

// DocPart is the answer of get_doc: one part of a document's text and the
// same data as plain text in Body (ADR 0014 decision 7).
type DocPart struct {
	// Doc and Name are the document's number and name.
	Doc  int64
	Name string
	// Pages are the numbers of the pages the part covers, in order.
	Pages []int
	// Sections are the titles of the sections the part covers, in order:
	// the section open at its start, then each section that starts in it,
	// each on one line, and none that is empty once on one line (oneLine).
	// When Body would pass ResultMaxChars, the list is shortened from the
	// end and MoreSections says how many titles were left out.
	Sections     []string
	MoreSections int
	// Text is the part's text: at most PartMax bytes of the document,
	// with one line break between the texts of consecutive pages, never
	// cut for size and never filtered. It is a copy, so it does not keep
	// the page rows alive.
	Text string
	// Next is the start of the next part, or nil when the part runs to
	// the end of the text.
	Next *knowledge.TextCursor
	// Body is the plain-text answer: the document, its pages and sections,
	// the next start or the end, then Text. It is at most ResultMaxChars
	// characters.
	Body string
}

// GetDoc runs get_doc (ADR 0014 decision 7). It reads at most PartMax
// bytes from the start and ends the part by the part rule (cutPart). A
// document that is deleted, not indexed or unknown, a page given below 1
// (ADR 0010 §7 has no page 0) and a start the library refuses give a
// *UserError with the fixed text; a library fault is an internal error.
func (t *Tools) GetDoc(ctx context.Context, in GetDocInput) (DocPart, error) {
	r, err := t.readPart(ctx, in)
	if errors.Is(err, errStart) {
		return DocPart{}, errBadPosition(in.Doc)
	}
	if err != nil {
		return DocPart{}, err
	}
	return newDocPart(r.doc, r.parts, r.next), nil
}

// errStart reports a start that is not in the document's text. The callers
// of readPart turn it into the fixed text of errBadPosition, the
// investigator's get_doc only after it looked for a character that holds
// the start (ADR 0021 decision 12).
var errStart = errors.New("docstools: start is not in the text")

// docRead is one part of a document before it is formatted: the document,
// the text parts kept by the part rule, and the start of the next part or
// nil. parts is empty for a start at the end of the text.
type docRead struct {
	doc   knowledge.Document
	parts []knowledge.TextPart
	next  *knowledge.TextCursor
}

// readPart checks the document's state, reads from in's start and applies
// the part rule (ADR 0014 decision 7). It is the step the public get_doc
// and the investigator's share (ADR 0021 decision 12). Its errors are those
// of GetDoc, but for errStart in place of the position text.
func (t *Tools) readPart(ctx context.Context, in GetDocInput) (docRead, error) {
	d, err := t.readable(ctx, in.Doc)
	if err != nil {
		return docRead{}, err
	}
	var from knowledge.TextCursor
	if in.Page != nil {
		if *in.Page < 1 {
			// Left as 0, the cursor would mean the first stored page.
			return docRead{}, errStart
		}
		from.Page = *in.Page
	}
	if in.Offset != nil {
		from.Offset = *in.Offset
	}
	parts, next, err := t.read(ctx, in.Doc, from)
	if err != nil {
		return docRead{}, err
	}
	if len(parts) == 0 {
		// The document changed after the first read (deleted, replaced or
		// failed), or the start is the end of its text: its state now
		// answers (ADR 0014 decision 7).
		if d, err = t.readable(ctx, in.Doc); err != nil {
			return docRead{}, err
		}
		if from == (knowledge.TextCursor{}) {
			// An indexed document has text from its start, so it was
			// replaced and indexed again between the reads: read once
			// more, and call it still being processed if that is empty
			// too.
			if parts, next, err = t.read(ctx, in.Doc, from); err != nil {
				return docRead{}, err
			}
			if len(parts) == 0 {
				return docRead{}, errProcessing(in.Doc)
			}
		}
	}
	parts, next = cutPart(parts, next)
	return docRead{doc: d, parts: parts, next: next}, nil
}

// read reads at most PartMax bytes of document id's text from from, and
// maps a refused start to errStart and an unknown id to its fixed text (ADR
// 0014 decision 7).
func (t *Tools) read(ctx context.Context, id int64, from knowledge.TextCursor,
) ([]knowledge.TextPart, *knowledge.TextCursor, error) {
	parts, next, err := t.docs.Text(ctx, id, from, PartMax)
	switch {
	case errors.Is(err, knowledge.ErrBadRequest):
		return nil, nil, errStart
	case errors.Is(err, knowledge.ErrNotFound):
		return nil, nil, errNoDocument(id)
	case err != nil:
		return nil, nil, fmt.Errorf("docstools: get_doc %d: %w", id, err)
	}
	return parts, next, nil
}

// readable reads document id and returns it when it is live and indexed,
// or the error its state gives (ADR 0014 decision 7). StateExtracted holds
// text not yet indexed, so it is still being processed.
func (t *Tools) readable(ctx context.Context, id int64) (knowledge.Document, error) {
	d, err := t.docs.Document(ctx, id)
	if errors.Is(err, knowledge.ErrNotFound) {
		return knowledge.Document{}, errNoDocument(id)
	}
	if err != nil {
		return knowledge.Document{}, fmt.Errorf("docstools: get_doc %d: %w", id, err)
	}
	if d.DeletedAt != nil {
		return knowledge.Document{}, errDeleted(id)
	}
	switch d.State {
	case knowledge.StateIndexed:
		return d, nil
	case knowledge.StateExtracting, knowledge.StateExtracted:
		return knowledge.Document{}, errProcessing(id)
	case knowledge.StateNoText:
		return knowledge.Document{}, errNoText(id)
	case knowledge.StateFailed:
		return knowledge.Document{}, errFailed(id)
	}
	return knowledge.Document{}, fmt.Errorf("docstools: get_doc %d: unknown state %q", id, d.State)
}

// cutPart applies the part rule of ADR 0014 decision 7 to a read of
// PartMax bytes: parts and next as the library gave them. When the text
// ended inside the read (next is nil), the part is all of it. Otherwise it
// ends at the last section start more than PartFloor bytes into the read;
// failing that, at the last page end more than PartFloor bytes into it;
// failing that, where the read ended, at a UTF-8 boundary. "After the
// first 4,000 bytes" is read strictly: a section start or page end at
// exactly PartFloor is not a cut. A heading exactly at the read's end is
// not in the read, so the part ends at an earlier section start when there
// is one; it is still section-aligned. It returns the kept parts and the
// start of the next part. It never changes parts.
func cutPart(parts []knowledge.TextPart, next *knowledge.TextCursor) ([]knowledge.TextPart, *knowledge.TextCursor) {
	if next == nil || len(parts) == 0 {
		return parts, next
	}
	headPart, headIdx, pageEnd := -1, -1, -1
	pos := 0 // bytes of the read before parts[k]
	for k, p := range parts {
		for i, h := range p.Headings {
			if pos+h.Offset-p.Offset > PartFloor {
				headPart, headIdx = k, i
			}
		}
		pos += len(p.Text)
		// A part followed by another one, or by a next start on another
		// page, ends at its page's end.
		endsPage := k < len(parts)-1 || next.Page != p.Page
		if endsPage && pos > PartFloor {
			pageEnd = k
		}
	}
	switch {
	case headPart >= 0:
		p := parts[headPart]
		h := p.Headings[headIdx]
		cut := &knowledge.TextCursor{Page: p.Page, Offset: h.Offset}
		kept := parts[:headPart:headPart]
		if n := h.Offset - p.Offset; n > 0 {
			p.Text = p.Text[:n]
			p.Headings = p.Headings[:headIdx]
			kept = append(kept, p)
		}
		return kept, cut
	case pageEnd == len(parts)-1:
		return parts, next
	case pageEnd >= 0:
		after := parts[pageEnd+1]
		return parts[:pageEnd+1], &knowledge.TextCursor{Page: after.Page, Offset: after.Offset}
	}
	return parts, next
}

// newDocPart builds the answer for document d from the kept parts and the
// next start: the text, with one line break between pages, and section
// titles copied, so the answer does not keep the page rows alive (ADR 0014
// decision 7), and the Body.
func newDocPart(d knowledge.Document, parts []knowledge.TextPart, next *knowledge.TextCursor) DocPart {
	size := max(len(parts)-1, 0) // the line breaks between pages
	for _, p := range parts {
		size += len(p.Text)
	}
	var text strings.Builder
	text.Grow(size)
	pages := make([]int, 0, len(parts))
	var sections []string
	for k, p := range parts {
		if k > 0 {
			// Each part is one page's run; PDF page text is trimmed, so
			// without a break the last word of a page would join the
			// first of the next.
			text.WriteByte('\n')
		}
		text.WriteString(p.Text)
		pages = append(pages, p.Page)
		// The section open at the part's start, unless a heading sits
		// there: that heading is the open section and is in Headings.
		if k == 0 && p.OpenSection != "" && (len(p.Headings) == 0 || p.Headings[0].Offset != p.Offset) {
			sections = append(sections, strings.Clone(p.OpenSection))
		}
		for _, h := range p.Headings {
			sections = append(sections, strings.Clone(h.Title))
		}
	}
	part := DocPart{
		Doc:      d.ID,
		Name:     d.Name,
		Pages:    pages,
		Sections: sections,
		Text:     text.String(),
	}
	if next != nil {
		part.Next = &knowledge.TextCursor{Page: next.Page, Offset: next.Offset}
	}
	part.Sections, part.MoreSections, part.Body = formatPart(part)
	return part
}
