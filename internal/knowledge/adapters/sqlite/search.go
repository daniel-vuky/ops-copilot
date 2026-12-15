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

// readAroundQuery selects the bytes around a range of the stored text of a
// hash (ADR 0021 decision 10). It sees the pages joined by one line break
// each as one run of bytes:
//
//   - sizes holds each page's length. octet_length() reads it from the row's
//     header, without the text;
//   - placed adds where each page starts in the run;
//   - span is the range in the run. It has no row when a position is not in
//     the text, the range ends before it starts, or it is over ?6 bytes;
//   - win holds the pages the range and its margins (?7) touch, each with
//     the bytes to take. One byte past the far margin is taken too, so the
//     caller can tell whether the margin ends inside a character.
//
// Each step is MATERIALIZED, so that only numbers are kept in it and never
// a page's text. The last SELECT walks document_pages by its key, which
// gives the order without a sort, and CROSS JOIN keeps it the outer loop;
// so SQLite holds one page's text at a time. The text is cut as a BLOB,
// since substr() of TEXT counts characters.
const readAroundQuery = `WITH sizes AS MATERIALIZED (
	SELECT page, octet_length(text) AS size FROM document_pages WHERE hash = ?1
), placed AS MATERIALIZED (
	SELECT page, size,
	       coalesce(sum(size + 1) OVER (ORDER BY page ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING), 0) AS base
	FROM sizes
), span AS MATERIALIZED (
	SELECT f.base + ?3 AS from_at, t.base + ?5 AS to_at
	FROM placed f, placed t
	WHERE f.page = ?2 AND ?3 BETWEEN 0 AND f.size
	  AND t.page = ?4 AND ?5 BETWEEN 0 AND t.size
	  AND t.base + ?5 - (f.base + ?3) BETWEEN 0 AND ?6
), win AS MATERIALIZED (
	SELECT page, base, from_at, to_at,
	       max(from_at - ?7 - base, 0) AS lo, min(to_at + ?7 + 1 - base, size) AS hi
	FROM placed, span
	WHERE base + size >= from_at - ?7 AND base <= to_at + ?7
)
SELECT w.base + w.lo, w.from_at, w.to_at, substr(CAST(p.text AS BLOB), w.lo + 1, w.hi - w.lo)
FROM document_pages p CROSS JOIN win w ON w.page = p.page
WHERE p.hash = ?1 AND p.page BETWEEN (SELECT min(page) FROM win) AND (SELECT max(page) FROM win)
ORDER BY p.page`

// ReadAround implements knowledge.Repository (ADR 0021 decision 10). One
// statement finds the range and reads the bytes around it, so the read sees
// one snapshot and holds one reader connection (ADR 0005 §2). A range it
// refuses gives no row.
func (r *Documents) ReadAround(ctx context.Context, hash string, from, to knowledge.TextCursor, margin int,
) (knowledge.TextWindow, error) {
	if margin < 0 || margin > knowledge.MaxTextPart {
		return knowledge.TextWindow{}, fmt.Errorf("documents store: read around: margin %d is not 0 to %d bytes: %w",
			margin, knowledge.MaxTextPart, knowledge.ErrBadRequest)
	}
	rows, err := r.db.Querier(ctx).QueryContext(ctx, readAroundQuery,
		hash, from.Page, from.Offset, to.Page, to.Offset, knowledge.MaxTextPart, margin)
	if err != nil {
		return knowledge.TextWindow{}, fmt.Errorf("documents store: read around: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var (
		buf        []byte
		start, end int // the range in buf
		found      bool
	)
	for rows.Next() {
		var (
			pieceAt, fromAt, toAt int          // positions in the joined text
			piece                 sql.RawBytes // valid until the next step only
		)
		if err := rows.Scan(&pieceAt, &fromAt, &toAt, &piece); err != nil {
			return knowledge.TextWindow{}, fmt.Errorf("documents store: read around: %w", err)
		}
		if found {
			buf = append(buf, '\n')
		} else {
			found = true
			start, end = fromAt-pieceAt, toAt-pieceAt
		}
		buf = append(buf, piece...)
	}
	if err := rows.Err(); err != nil {
		return knowledge.TextWindow{}, fmt.Errorf("documents store: read around: %w", err)
	}
	if !found {
		return knowledge.TextWindow{}, fmt.Errorf(
			"documents store: read around: %+v to %+v is not a range of at most %d bytes of the text: %w",
			from, to, knowledge.MaxTextPart, knowledge.ErrBadRequest)
	}
	if !atBoundary(buf, start) || !atBoundary(buf, end) {
		return knowledge.TextWindow{}, fmt.Errorf("documents store: read around: %+v or %+v is not a character start: %w",
			from, to, knowledge.ErrBadRequest)
	}

	// The margins move inwards to a character boundary. They stop at the
	// range at the latest, whose ends are boundaries.
	lo, hi := 0, min(end+margin, len(buf))
	for !atBoundary(buf, lo) {
		lo++
	}
	for !atBoundary(buf, hi) {
		hi--
	}
	return knowledge.TextWindow{Text: string(buf[lo:hi]), Start: start - lo, End: end - lo}, nil
}

// atBoundary reports whether position i of b lies between two characters.
// ReadAround's buffer reaches one byte past every position it checks,
// unless a page ends there, so a position at the end of b is a boundary.
// Stored text is valid UTF-8 (ADR 0008 §5).
func atBoundary(b []byte, i int) bool {
	return i == len(b) || utf8.RuneStart(b[i])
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
