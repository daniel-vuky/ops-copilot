package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// searchQuery finds the best chunks of live indexed documents for a match
// (ADR 0010 §4). The CTE top filters, ranks and limits, so snippet() runs
// only for the rows returned; the outer query binds the same match again,
// since snippet() needs a full-text cursor. Ties on bm25() keep chunk id
// order. The snippet is of column 1, the folded text, with U+0002 and
// U+0003 around each hit and at most 16 tokens.
const searchQuery = `WITH top AS (
	SELECT c.id, d.id AS doc_id, d.name, d.type, c.page, coalesce(c.section_title, '') AS section,
	       c.start_byte, c.end_byte, bm25(document_chunks_fts) AS rank
	FROM document_chunks_fts
	JOIN document_chunks c ON c.id = document_chunks_fts.rowid
	JOIN documents d ON d.hash = c.hash AND d.deleted_at IS NULL AND d.state = 'indexed'
	WHERE document_chunks_fts MATCH ?
	ORDER BY bm25(document_chunks_fts), c.id
	LIMIT ?
)
SELECT top.doc_id, top.name, top.type, top.page, top.section, top.start_byte, top.end_byte,
       snippet(document_chunks_fts, 1, char(2), char(3), '…', 16), top.rank
FROM top JOIN document_chunks_fts ON document_chunks_fts.rowid = top.id
WHERE document_chunks_fts MATCH ?
ORDER BY top.rank, top.id`

// Search implements knowledge.Repository (ADR 0010 §4). FTS5 refuses an
// empty query, so an empty match, which has no phrase and so no hits,
// returns before any query runs.
func (r *Documents) Search(ctx context.Context, match string, limit int) ([]knowledge.Hit, error) {
	if limit <= 0 || limit > knowledge.MaxHits {
		limit = knowledge.MaxHits
	}
	out := []knowledge.Hit{}
	if match == "" {
		return out, nil
	}
	rows, err := r.db.Querier(ctx).QueryContext(ctx, searchQuery, match, limit, match)
	if err != nil {
		return nil, fmt.Errorf("documents store: search: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var (
			h       knowledge.Hit
			typ     string
			snippet string
			rank    float64
		)
		if err := rows.Scan(&h.DocumentID, &h.Name, &typ, &h.Page, &h.Section, &h.Start, &h.End,
			&snippet, &rank); err != nil {
			return nil, fmt.Errorf("documents store: search: %w", err)
		}
		h.Type = knowledge.Type(typ)
		h.Snippet = snippetSegments(snippet)
		h.Score = -rank
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("documents store: search: %w", err)
	}
	return out, nil
}

// snippetSegments splits a snippet at its hit markers, U+0002 before and
// U+0003 after each hit, into runs. Empty runs are left out. A stored
// folded text never holds the markers (ADR 0010 §3), so every one comes
// from snippet().
func snippetSegments(s string) []knowledge.Segment {
	out := []knowledge.Segment{}
	mark := false
	for {
		marker := byte('\x02') // the marker that ends the current run
		if mark {
			marker = '\x03'
		}
		end := strings.IndexByte(s, marker)
		if end < 0 {
			end = len(s)
		}
		if end > 0 {
			out = append(out, knowledge.Segment{Text: s[:end], Mark: mark})
		}
		if end == len(s) {
			return out
		}
		s = s[end+1:]
		mark = !mark
	}
}

// readTextQuery loads the stored pages of hash from a page number on, in
// order, with their headings, as one statement, so a read sees one
// snapshot (ADR 0010 §7, ADR 0014 decision 6).
const readTextQuery = "SELECT page, title, text, headings FROM document_pages WHERE hash = ? AND page >= ? ORDER BY page"

// ReadText implements knowledge.Repository (ADR 0010 §7). One statement
// reads the pages in order from the start page on, and the loop stops
// stepping it once the budget is spent. When the budget ends exactly at
// the end of a page, the next row is stepped to learn its number, so that
// row is loaded too.
//
// Each part carries its headings and the section open at its start (ADR
// 0014 decision 6, amending ADR 0010 §7), so the headings of every page a
// part comes from are decoded on each read. ADR 0014's consequences accept
// that cost: get_doc reads are bounded by the 4 tool calls in flight (ADR
// 0014 decision 3), and the UI's reads are outside that limit, as before.
// A heading whose offset equals its page's length (ADR 0010 §1) lies in no
// part.
func (r *Documents) ReadText(ctx context.Context, hash string, from knowledge.TextCursor, maxBytes int,
) ([]knowledge.TextPart, *knowledge.TextCursor, error) {
	if maxBytes < utf8.UTFMax {
		return nil, nil, fmt.Errorf("documents store: read text: budget %d is below %d bytes: %w",
			maxBytes, utf8.UTFMax, knowledge.ErrBadRequest)
	}
	explicit := from != (knowledge.TextCursor{})
	startPage := 1
	if explicit {
		if from.Page < 1 || from.Offset < 0 {
			return nil, nil, fmt.Errorf("documents store: read text: cursor %+v: %w", from, knowledge.ErrBadRequest)
		}
		startPage = from.Page
	}
	budget := min(maxBytes, knowledge.MaxTextPart)

	rows, err := r.db.Querier(ctx).QueryContext(ctx, readTextQuery, hash, startPage)
	if err != nil {
		return nil, nil, fmt.Errorf("documents store: read text: %w", err)
	}
	defer func() { _ = rows.Close() }()

	parts := []knowledge.TextPart{}
	offset := from.Offset
	first := true
	for rows.Next() {
		var (
			number   int
			title    sql.NullString
			text     string
			headings sql.NullString
		)
		if err := rows.Scan(&number, &title, &text, &headings); err != nil {
			return nil, nil, fmt.Errorf("documents store: read text: %w", err)
		}
		if budget == 0 {
			// The budget ended exactly at the end of the previous page.
			return parts, &knowledge.TextCursor{Page: number}, nil
		}
		if first {
			first = false
			if explicit {
				if err := checkStart(from, number, text); err != nil {
					return nil, nil, fmt.Errorf("documents store: read text: %w", err)
				}
			}
		}
		rest := text[offset:]
		n := cutAt(rest, budget)
		if n > 0 {
			hs, err := decodeHeadings(headings)
			if err != nil {
				return nil, nil, fmt.Errorf("documents store: read text: page %d: %w", number, err)
			}
			in, open := partHeadings(hs, offset, offset+n)
			parts = append(parts, knowledge.TextPart{
				Page: number, Title: title.String, Offset: offset, Text: rest[:n],
				Headings: in, OpenSection: open,
			})
			budget -= n
		}
		if n < len(rest) {
			return parts, &knowledge.TextCursor{Page: number, Offset: offset + n}, nil
		}
		offset = 0
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("documents store: read text: %w", err)
	}
	if first && explicit {
		return nil, nil, fmt.Errorf("documents store: read text: page %d has no text: %w",
			from.Page, knowledge.ErrBadRequest)
	}
	return parts, nil, nil
}

// partHeadings returns the headings of hs, a page's headings in the order
// of their offsets (ADR 0010 §1), whose offset lies in [start, end), or nil
// when there are none, and the title of the last heading at or before
// start, or "" (ADR 0014 decision 6). A heading at start is in both. The
// headings returned are a copy, so a part does not keep all of a page's
// headings alive.
func partHeadings(hs []knowledge.Heading, start, end int) ([]knowledge.Heading, string) {
	lo, _ := slices.BinarySearchFunc(hs, start, compareOffset)     // the first heading at or past start
	hi, _ := slices.BinarySearchFunc(hs, end, compareOffset)       // the first heading at or past end
	past, _ := slices.BinarySearchFunc(hs, start+1, compareOffset) // the first heading past start
	open := ""
	if past > 0 {
		open = hs[past-1].Title
	}
	if lo >= hi {
		return nil, open
	}
	return slices.Clone(hs[lo:hi]), open
}

// compareOffset orders a heading against a byte offset for a binary
// search that finds the first heading at or past that offset.
func compareOffset(h knowledge.Heading, offset int) int {
	return cmp.Compare(h.Offset, offset)
}

// checkStart refuses a start whose page, the first row read (number), is
// not stored, or whose offset is past the end of the page's text or
// inside a character (ADR 0010 §7). An offset equal to the length is valid.
func checkStart(from knowledge.TextCursor, number int, text string) error {
	if number != from.Page {
		return fmt.Errorf("page %d has no text: %w", from.Page, knowledge.ErrBadRequest)
	}
	if from.Offset > len(text) || (from.Offset < len(text) && !utf8.RuneStart(text[from.Offset])) {
		return fmt.Errorf("offset %d of page %d is not a character start: %w",
			from.Offset, from.Page, knowledge.ErrBadRequest)
	}
	return nil
}

// cutAt returns how many bytes of s, at most n, a read takes without
// splitting a character: n moves back to the start of the character it
// would cut, which may be 0 when the first character is longer than n.
// Stored text is valid UTF-8 (ADR 0008 §5).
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
