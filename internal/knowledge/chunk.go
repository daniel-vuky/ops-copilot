package knowledge

import "strings"

// Chunk sizes and batching (ADR 0010 §2 and §5).
const (
	// MaxChunkBytes is the largest piece, and the largest chunk, in bytes
	// of page text (ADR 0010 §2).
	MaxChunkBytes = 4000
	// MergeFloorBytes is the size under which a piece is merged into the
	// next piece of its page while the result stays within MaxChunkBytes
	// (ADR 0010 §2).
	MergeFloorBytes = 1000
	// ChunkBatch is the most chunks ChunkPages builds, folds and emits at
	// a time, and so the most one write transaction holds (ADR 0010 §5).
	ChunkBatch = 200
	// MaxFoldedTitle is the most bytes of a section's folded title (ADR
	// 0010 §2), so a long draw.io page title is not copied in full onto
	// every chunk of its page. The title itself is cut to MaxHeadingTitle.
	MaxFoldedTitle = 2048
)

// ChunkPages splits the pages of a file of type typ into search chunks by
// ADR 0010 §2 and calls emit with them in order. Each chunk is folded as
// it is added to the current batch, and a batch of at most ChunkBatch
// chunks is emitted when it fills and at the end, so no more than one
// batch is held at a time (ADR 0010 §5). Seq
// runs from 1 across the file. It returns the first error of emit, as is,
// and emits nothing more; emit is not called when the file has no chunk.
// A batch is a new slice each time, so emit may keep it.
//
// Sections are numbered from 0 across the file. Section 0 is the text
// before the first heading, and each heading opens the next section, which
// runs across page ends to the next heading. A draw.io file has no
// headings: each of its pages that holds more than white space is its own
// section, numbered from 0 in page order, titled with the page's title.
// Pages whose text is only white space are skipped and open no section, so
// the numbering is the same whether or not they are passed (ADR 0008 §4
// does not store them).
//
// Each part of a section on one page is cut into pieces of at most
// MaxChunkBytes, at the last blank line, else line break, else space or
// tab, else UTF-8 boundary in that size. A piece shorter than
// MergeFloorBytes takes in the next pieces of its page while it is shorter
// than MergeFloorBytes and the result stays within MaxChunkBytes. A chunk
// whose text is only white space is dropped. A chunk's Section is the
// section of its longest piece, the first on a tie.
//
// The pages are read as the parent accepted them (ADR 0010 §1); heading
// offsets out of order or past the text are clamped rather than trusted.
func ChunkPages(pages []Page, typ Type, emit func([]Chunk) error) error {
	c := chunker{emit: emit, titleSection: -1}
	section, title := 0, ""
	opened := false
	var pieces []piece
	for _, p := range pages {
		if strings.TrimSpace(p.Text) == "" {
			continue
		}
		if typ == TypeDrawio {
			if opened {
				section++
			}
			title = p.Title
		}
		opened = true

		pieces = pieces[:0]
		pos := 0
		for _, h := range p.Headings {
			off := min(max(h.Offset, pos), len(p.Text))
			pieces = appendPieces(pieces, p.Text, pos, off, section, title)
			section++
			title = h.Title
			pos = off
		}
		pieces = appendPieces(pieces, p.Text, pos, len(p.Text), section, title)

		for i := 0; i < len(pieces); {
			j := i + 1
			for j < len(pieces) && pieces[j-1].end-pieces[i].start < MergeFloorBytes &&
				pieces[j].end-pieces[i].start <= MaxChunkBytes {
				j++
			}
			if err := c.add(p, pieces[i:j]); err != nil {
				return err
			}
			i = j
		}
	}
	return c.flush()
}

// piece is a run of one section's text on one page: [start, end) in the
// page's text.
type piece struct {
	start, end int
	section    int
	title      string
}

// appendPieces cuts text[from:to], one section's part of a page, into
// pieces of at most MaxChunkBytes and appends them to dst.
func appendPieces(dst []piece, text string, from, to, section int, title string) []piece {
	for from < to {
		n := pieceLen(text[from:to])
		dst = append(dst, piece{start: from, end: from + n, section: section, title: title})
		from += n
	}
	return dst
}

// pieceLen returns the length of the first piece of s (ADR 0010 §2): all
// of s when it fits in MaxChunkBytes, else a cut after the last blank line,
// else after the last line break, else after the last space or tab, else at
// the last UTF-8 boundary within MaxChunkBytes. It is always above 0.
func pieceLen(s string) int {
	if len(s) <= MaxChunkBytes {
		return len(s)
	}
	w := s[:MaxChunkBytes]
	if n := afterLastBlankLine(w); n > 0 {
		return n
	}
	if i := strings.LastIndexByte(w, '\n'); i >= 0 {
		return i + 1
	}
	if i := strings.LastIndexAny(w, " \t"); i >= 0 {
		return i + 1
	}
	return len(cutUTF8(s, MaxChunkBytes))
}

// afterLastBlankLine returns the offset just past the line feed that ends
// the last blank line of s (a line of only spaces, tabs or a carriage
// return), or 0 when s has none.
func afterLastBlankLine(s string) int {
	for i := strings.LastIndexByte(s, '\n'); i > 0; i = strings.LastIndexByte(s[:i], '\n') {
		k := i - 1
		for k >= 0 && (s[k] == ' ' || s[k] == '\t' || s[k] == '\r') {
			k--
		}
		if k >= 0 && s[k] == '\n' {
			return i + 1
		}
	}
	return 0
}

// chunker numbers chunks, folds them and emits them in batches.
type chunker struct {
	emit  func([]Chunk) error
	seq   int
	batch []Chunk
	// titleSection, title and foldedTitle cache the last section's cut and
	// folded title: the chunks of one section are consecutive.
	titleSection int
	title        string
	foldedTitle  string
}

// add makes one chunk of p from the consecutive pieces ps, unless its text
// is only white space, and emits the batch when it is full.
func (c *chunker) add(p Page, ps []piece) error {
	start, end := ps[0].start, ps[len(ps)-1].end
	text := p.Text[start:end]
	if strings.TrimSpace(text) == "" {
		return nil
	}
	longest := ps[0]
	for _, x := range ps[1:] {
		if x.end-x.start > longest.end-longest.start {
			longest = x
		}
	}
	if longest.section != c.titleSection {
		c.titleSection = longest.section
		c.title = cutUTF8(longest.title, MaxHeadingTitle)
		c.foldedTitle = cutUTF8(Fold(c.title), MaxFoldedTitle)
	}
	if c.batch == nil {
		c.batch = make([]Chunk, 0, ChunkBatch)
	}
	c.seq++
	c.batch = append(c.batch, Chunk{
		Seq:          c.seq,
		Page:         p.Number,
		Start:        start,
		End:          end,
		FirstSection: ps[0].section,
		LastSection:  ps[len(ps)-1].section,
		Section:      longest.section,
		SectionTitle: c.title,
		FoldedTitle:  c.foldedTitle,
		Body:         FoldChunk(text),
	})
	if len(c.batch) == ChunkBatch {
		return c.flush()
	}
	return nil
}

// flush emits the batch, if any, and starts a new one.
func (c *chunker) flush() error {
	if len(c.batch) == 0 {
		return nil
	}
	b := c.batch
	c.batch = nil
	return c.emit(b)
}
