package knowledge_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// chunkAll runs ChunkPages and returns every chunk it emitted, in order,
// and the size of each batch.
func chunkAll(t *testing.T, pages []knowledge.Page, typ knowledge.Type) ([]knowledge.Chunk, []int) {
	t.Helper()
	var all []knowledge.Chunk
	var sizes []int
	err := knowledge.ChunkPages(pages, typ, func(batch []knowledge.Chunk) error {
		sizes = append(sizes, len(batch))
		all = append(all, batch...)
		return nil
	})
	if err != nil {
		t.Fatalf("ChunkPages: %v", err)
	}
	return all, sizes
}

// checkChunks checks the rules every chunk keeps (ADR 0010 §2): Seq runs
// from 1, Start and End slice its page's text, the text is at most
// MaxChunkBytes and not only white space, the body is FoldChunk of that
// text, the sections are in order, and only white space of a page is left
// out of its chunks.
func checkChunks(t *testing.T, pages []knowledge.Page, chunks []knowledge.Chunk) {
	t.Helper()
	text := map[int]string{}
	for _, p := range pages {
		text[p.Number] = p.Text
	}
	// prevEnd is the End of the last chunk of each page: between chunks,
	// and after the last one, a page holds only white space.
	prevEnd := map[int]int{}
	for i, c := range chunks {
		if c.Seq != i+1 {
			t.Errorf("chunk %d: Seq = %d, want %d", i, c.Seq, i+1)
		}
		pt, ok := text[c.Page]
		if !ok || c.Start < 0 || c.Start >= c.End || c.End > len(pt) {
			t.Fatalf("chunk %d: page %d [%d,%d) outside its page", i, c.Page, c.Start, c.End)
		}
		if prev := prevEnd[c.Page]; c.Start < prev || strings.TrimSpace(pt[prev:c.Start]) != "" {
			t.Errorf("chunk %d: starts at %d after the last chunk of page %d ended at %d, with text between",
				i, c.Start, c.Page, prev)
		}
		prevEnd[c.Page] = c.End
		s := pt[c.Start:c.End]
		if len(s) > knowledge.MaxChunkBytes {
			t.Errorf("chunk %d: %d bytes, want <= %d", i, len(s), knowledge.MaxChunkBytes)
		}
		if strings.TrimSpace(s) == "" {
			t.Errorf("chunk %d: only white space", i)
		}
		if c.Body != knowledge.FoldChunk(s) {
			t.Errorf("chunk %d: Body is not FoldChunk of its text", i)
		}
		if c.FirstSection > c.Section || c.Section > c.LastSection {
			t.Errorf("chunk %d: sections %d <= %d <= %d broken", i, c.FirstSection, c.Section, c.LastSection)
		}
		if c.FoldedTitle != cutTitle(knowledge.Fold(c.SectionTitle)) {
			t.Errorf("chunk %d: FoldedTitle %q is not the cut fold of %q", i, c.FoldedTitle, c.SectionTitle)
		}
		if i > 0 && c.FirstSection < chunks[i-1].LastSection {
			t.Errorf("chunk %d: FirstSection %d before the last chunk's %d", i, c.FirstSection, chunks[i-1].LastSection)
		}
	}
	for _, p := range pages {
		if tail := p.Text[min(prevEnd[p.Number], len(p.Text)):]; strings.TrimSpace(tail) != "" {
			t.Errorf("page %d: text after its last chunk at %d is not white space", p.Number, prevEnd[p.Number])
		}
	}
}

// cutTitle cuts a folded title to MaxFoldedTitle bytes at a UTF-8
// boundary, for valid UTF-8.
func cutTitle(s string) string {
	if len(s) <= knowledge.MaxFoldedTitle {
		return s
	}
	n := knowledge.MaxFoldedTitle
	for !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// markdownPage builds a Markdown page with its ATX headings, each "#"* level,
// a space and the title on a line of its own.
func markdownPage(text string) knowledge.Page {
	p := knowledge.Page{Number: 1, Text: text}
	off := 0
	for line := range strings.Lines(text) {
		trimmed := strings.TrimRight(line, "\n")
		level := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
		if level > 0 && level <= 6 && strings.HasPrefix(trimmed[level:], " ") {
			p.Headings = append(p.Headings, knowledge.Heading{
				Offset: off, Level: level, Title: strings.TrimSpace(trimmed[level:]),
			})
		}
		off += len(line)
	}
	return p
}

func TestChunkConstants(t *testing.T) {
	t.Parallel()

	if knowledge.MaxChunkBytes != 4000 || knowledge.MergeFloorBytes != 1000 ||
		knowledge.ChunkBatch != 200 || knowledge.MaxFoldedTitle != 2048 {
		t.Errorf("constants = %d, %d, %d, %d; want 4000, 1000, 200, 2048",
			knowledge.MaxChunkBytes, knowledge.MergeFloorBytes, knowledge.ChunkBatch, knowledge.MaxFoldedTitle)
	}
}

func TestChunkSectionsAtHeadings(t *testing.T) {
	t.Parallel()

	a := strings.Repeat("alpha ", 250) // 1,500 bytes
	b := strings.Repeat("bravo ", 250)
	text := "intro\n# A\n" + a + "\n# B\n" + b
	pages := []knowledge.Page{markdownPage(text)}
	chunks, _ := chunkAll(t, pages, knowledge.TypeMarkdown)
	checkChunks(t, pages, chunks)

	if len(chunks) != 2 {
		t.Fatalf("got %d chunks, want 2: %+v", len(chunks), chunks)
	}
	bAt := strings.Index(text, "# B")
	first, second := chunks[0], chunks[1]
	if first.Start != 0 || first.End != bAt || text[first.Start:first.End] != "intro\n# A\n"+a+"\n" {
		t.Errorf("first chunk [%d,%d), want [0,%d)", first.Start, first.End, bAt)
	}
	if first.FirstSection != 0 || first.LastSection != 1 || first.Section != 1 || first.SectionTitle != "A" {
		t.Errorf("first chunk sections = %d..%d section %d %q, want 0..1 section 1 \"A\"",
			first.FirstSection, first.LastSection, first.Section, first.SectionTitle)
	}
	if second.Start != bAt || second.End != len(text) {
		t.Errorf("second chunk [%d,%d), want [%d,%d)", second.Start, second.End, bAt, len(text))
	}
	if second.FirstSection != 2 || second.LastSection != 2 || second.Section != 2 || second.SectionTitle != "B" {
		t.Errorf("second chunk sections = %d..%d section %d %q, want 2..2 section 2 \"B\"",
			second.FirstSection, second.LastSection, second.Section, second.SectionTitle)
	}
	if first.FoldedTitle != "A" || second.FoldedTitle != "B" {
		t.Errorf("folded titles = %q, %q", first.FoldedTitle, second.FoldedTitle)
	}
	if first.Page != 1 || second.Page != 1 {
		t.Errorf("pages = %d, %d, want 1, 1", first.Page, second.Page)
	}
}

func TestChunkTitleThenIntro(t *testing.T) {
	t.Parallel()

	text := "# Title\n## Intro\n" + strings.Repeat("words ", 200) // 1,200 bytes
	pages := []knowledge.Page{markdownPage(text)}
	chunks, _ := chunkAll(t, pages, knowledge.TypeMarkdown)
	checkChunks(t, pages, chunks)

	if len(chunks) != 1 {
		t.Fatalf("got %d chunks, want 1", len(chunks))
	}
	c := chunks[0]
	// Section 0 is empty, section 1 is "# Title\n", section 2 is Intro.
	if c.Start != 0 || c.End != len(text) || c.FirstSection != 1 || c.LastSection != 2 ||
		c.Section != 2 || c.SectionTitle != "Intro" {
		t.Errorf("chunk = [%d,%d) sections %d..%d section %d %q, want [0,%d) 1..2 section 2 \"Intro\"",
			c.Start, c.End, c.FirstSection, c.LastSection, c.Section, c.SectionTitle, len(text))
	}
}

func TestChunkLongestPieceTie(t *testing.T) {
	t.Parallel()

	// Two sections of equal size merge into one chunk: the first wins.
	text := "# A\nxxxx\n# B\nyyyy\n"
	pages := []knowledge.Page{markdownPage(text)}
	chunks, _ := chunkAll(t, pages, knowledge.TypeMarkdown)
	checkChunks(t, pages, chunks)

	if len(chunks) != 1 || chunks[0].Section != 1 || chunks[0].SectionTitle != "A" ||
		chunks[0].FirstSection != 1 || chunks[0].LastSection != 2 {
		t.Fatalf("chunks = %+v, want one chunk of sections 1..2, section 1 \"A\"", chunks)
	}
}

func TestChunkCutPreference(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		// ends are the End of each chunk.
		ends []int
	}{
		{
			name: "blank lines",
			// Blank lines end at 3,000 and 6,500.
			text: strings.Repeat("a", 2998) + "\n\n" + strings.Repeat("b\n", 1750) + "\n" +
				strings.Repeat("c", 2499),
			ends: []int{3000, 6501, 9000},
		},
		{
			name: "blank line with spaces",
			text: strings.Repeat("a", 2996) + "\n \t\n" + strings.Repeat("b", 3000),
			ends: []int{3000, 6000},
		},
		{
			name: "line breaks",
			text: strings.Repeat("a", 3499) + "\n" + strings.Repeat("b", 5500),
			ends: []int{3500, 7500, 9000},
		},
		{
			name: "spaces",
			text: strings.Repeat("abcdefghi ", 900), // a space every 10 bytes
			ends: []int{4000, 8000, 9000},
		},
		{
			name: "spaces before 4,000",
			text: strings.Repeat("a", 3990) + " " + strings.Repeat("b", 5009),
			ends: []int{3991, 7991, 9000},
		},
		{
			name: "one long word",
			// 3,000 three-byte runes: 4,000 is inside a rune.
			text: strings.Repeat("€", 3000),
			ends: []int{3999, 7998, 9000},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if len(tt.text) != 9000 && tt.name != "blank line with spaces" {
				t.Fatalf("text is %d bytes, want 9,000", len(tt.text))
			}
			pages := []knowledge.Page{{Number: 1, Text: tt.text}}
			chunks, _ := chunkAll(t, pages, knowledge.TypePDF)
			checkChunks(t, pages, chunks)
			var ends []int
			for _, c := range chunks {
				ends = append(ends, c.End)
				if !utf8.ValidString(tt.text[c.Start:c.End]) {
					t.Errorf("chunk [%d,%d) splits a rune", c.Start, c.End)
				}
			}
			if !slices.Equal(ends, tt.ends) {
				t.Errorf("ends = %v, want %v", ends, tt.ends)
			}
		})
	}
}

func TestChunkMergeStaysWithinMax(t *testing.T) {
	t.Parallel()

	// A 500-byte section before a 3,600-byte one: merged they would pass
	// 4,000 bytes, so they stay apart.
	text := "# A\n" + strings.Repeat("a", 495) + "\n# B\n" + strings.Repeat("b", 3596)
	pages := []knowledge.Page{markdownPage(text)}
	chunks, _ := chunkAll(t, pages, knowledge.TypeMarkdown)
	checkChunks(t, pages, chunks)

	if len(chunks) != 2 || chunks[0].End != 500 || chunks[0].Section != 1 || chunks[1].Section != 2 {
		t.Fatalf("chunks = %+v, want [0,500) section 1 and [500,4100) section 2", chunks)
	}
}

func TestChunkMergeEdges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		text string
		ends []int
	}{
		{
			// A piece of exactly 1,000 bytes is not under the floor.
			name: "1,000-byte piece stays apart",
			text: "# A\n" + strings.Repeat("a", 995) + "\n# B\nbb\n",
			ends: []int{1000, 1007},
		},
		{
			// 999 + 3,001 bytes is exactly 4,000: they merge.
			name: "pieces summing to 4,000 merge",
			text: "# A\n" + strings.Repeat("a", 994) + "\n# B\n" + strings.Repeat("b", 2996) + "\n",
			ends: []int{4000},
		},
		{
			name: "pieces summing to 4,001 stay apart",
			text: "# A\n" + strings.Repeat("a", 994) + "\n# B\n" + strings.Repeat("b", 2997) + "\n",
			ends: []int{999, 4001},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			pages := []knowledge.Page{markdownPage(tt.text)}
			chunks, _ := chunkAll(t, pages, knowledge.TypeMarkdown)
			checkChunks(t, pages, chunks)
			var ends []int
			for _, c := range chunks {
				ends = append(ends, c.End)
			}
			if !slices.Equal(ends, tt.ends) {
				t.Errorf("ends = %v, want %v", ends, tt.ends)
			}
		})
	}
}

func TestChunkNeverCrossesPage(t *testing.T) {
	t.Parallel()

	pages := []knowledge.Page{
		{Number: 1, Text: strings.Repeat("p", 100)},
		{Number: 2, Text: strings.Repeat("q", 100)},
	}
	chunks, _ := chunkAll(t, pages, knowledge.TypePDF)
	checkChunks(t, pages, chunks)

	if len(chunks) != 2 {
		t.Fatalf("got %d chunks, want 2", len(chunks))
	}
	for i, c := range chunks {
		if c.Page != i+1 || c.Start != 0 || c.End != 100 || c.Section != 0 ||
			c.SectionTitle != "" || c.FoldedTitle != "" {
			t.Errorf("chunk %d = %+v, want page %d [0,100) section 0 with no title", i, c, i+1)
		}
	}
}

func TestChunkSectionContinuesOnNextPage(t *testing.T) {
	t.Parallel()

	// A section is cut at the page end but keeps its number and title on
	// the next page.
	pages := []knowledge.Page{
		{Number: 1, Text: "# A\naaaa\n", Headings: []knowledge.Heading{{Offset: 0, Level: 1, Title: "A"}}},
		{Number: 3, Text: "more of A\n# B\nbbbb\n", Headings: []knowledge.Heading{{Offset: 10, Level: 1, Title: "B"}}},
	}
	chunks, _ := chunkAll(t, pages, knowledge.TypeDOCX)
	checkChunks(t, pages, chunks)

	if len(chunks) != 2 {
		t.Fatalf("got %d chunks, want 2", len(chunks))
	}
	if c := chunks[0]; c.Page != 1 || c.FirstSection != 1 || c.LastSection != 1 || c.SectionTitle != "A" {
		t.Errorf("chunk 1 = %+v, want page 1 section 1 \"A\"", c)
	}
	if c := chunks[1]; c.Page != 3 || c.FirstSection != 1 || c.LastSection != 2 || c.Section != 1 ||
		c.SectionTitle != "A" {
		t.Errorf("chunk 2 = %+v, want page 3 sections 1..2, section 1 \"A\"", c)
	}
}

func TestChunkDrawioTitle(t *testing.T) {
	t.Parallel()

	pages := []knowledge.Page{{Number: 1, Title: "Payments", Text: "API gateway -> ledger"}}
	chunks, _ := chunkAll(t, pages, knowledge.TypeDrawio)
	checkChunks(t, pages, chunks)

	if len(chunks) != 1 {
		t.Fatalf("got %d chunks, want 1", len(chunks))
	}
	if c := chunks[0]; c.SectionTitle != "Payments" || c.FoldedTitle != knowledge.Fold("Payments") || c.Section != 0 {
		t.Errorf("chunk = %+v, want section 0 titled Payments", c)
	}
}

func TestChunkDrawioSections(t *testing.T) {
	t.Parallel()

	// Each draw.io page with text is its own section, numbered from 0 in
	// page order; a page with only white space opens none.
	pages := []knowledge.Page{
		{Number: 1, Title: "Overview", Text: "users -> web"},
		{Number: 2, Title: "Empty", Text: " \n\t "},
		{Number: 3, Title: "", Text: "web -> db"},
		{Number: 4, Title: "Payments", Text: "web -> ledger"},
	}
	chunks, _ := chunkAll(t, pages, knowledge.TypeDrawio)
	checkChunks(t, pages, chunks)

	want := []struct {
		page, section int
		title         string
	}{{1, 0, "Overview"}, {3, 1, ""}, {4, 2, "Payments"}}
	if len(chunks) != len(want) {
		t.Fatalf("got %d chunks, want %d", len(chunks), len(want))
	}
	for i, w := range want {
		c := chunks[i]
		if c.Page != w.page || c.Section != w.section || c.FirstSection != w.section ||
			c.LastSection != w.section || c.SectionTitle != w.title {
			t.Errorf("chunk %d = %+v, want page %d section %d %q", i, c, w.page, w.section, w.title)
		}
	}
}

func TestChunkPageTitleOnlyForDrawio(t *testing.T) {
	t.Parallel()

	pages := []knowledge.Page{{Number: 1, Title: "Cover", Text: "text"}}
	chunks, _ := chunkAll(t, pages, knowledge.TypePDF)
	if len(chunks) != 1 || chunks[0].SectionTitle != "" {
		t.Fatalf("chunks = %+v, want one chunk with no title", chunks)
	}
}

func TestChunkHeadingEveryLine(t *testing.T) {
	t.Parallel()

	const lines = 20000
	p := knowledge.Page{Number: 1, Text: strings.Repeat("# h\n", lines)}
	for i := range lines {
		p.Headings = append(p.Headings, knowledge.Heading{Offset: 4 * i, Level: 1, Title: "h"})
	}
	pages := []knowledge.Page{p}
	chunks, _ := chunkAll(t, pages, knowledge.TypeMarkdown)
	checkChunks(t, pages, chunks)

	if limit := len(p.Text)/1000 + 1; len(chunks) > limit {
		t.Errorf("got %d chunks, want <= %d", len(chunks), limit)
	}
	last := chunks[len(chunks)-1]
	if last.End != len(p.Text) || last.LastSection != lines {
		t.Errorf("last chunk ends at %d section %d, want %d section %d", last.End, last.LastSection, len(p.Text), lines)
	}
}

func TestChunkLongDrawioTitle(t *testing.T) {
	t.Parallel()

	// U+337F folds to four Han characters, each spaced: 3 bytes become 20.
	title := strings.Repeat("\u337F", 3334) // 10,002 bytes
	pages := []knowledge.Page{{Number: 1, Title: title, Text: "box"}}
	chunks, _ := chunkAll(t, pages, knowledge.TypeDrawio)
	checkChunks(t, pages, chunks)

	if len(chunks) != 1 {
		t.Fatalf("got %d chunks, want 1", len(chunks))
	}
	c := chunks[0]
	if len(c.SectionTitle) > 1000 || !utf8.ValidString(c.SectionTitle) || !strings.HasPrefix(title, c.SectionTitle) ||
		len(c.SectionTitle) < 997 {
		t.Errorf("SectionTitle is %d bytes (valid %v), want a 997 to 1,000-byte valid prefix",
			len(c.SectionTitle), utf8.ValidString(c.SectionTitle))
	}
	if len(c.FoldedTitle) > knowledge.MaxFoldedTitle || !utf8.ValidString(c.FoldedTitle) ||
		len(c.FoldedTitle) < knowledge.MaxFoldedTitle-3 {
		t.Errorf("FoldedTitle is %d bytes (valid %v), want 2,045 to 2,048 valid bytes",
			len(c.FoldedTitle), utf8.ValidString(c.FoldedTitle))
	}
}

func TestChunkDropsWhitespace(t *testing.T) {
	t.Parallel()

	// The second piece of page 1 is only spaces; page 2 is only white
	// space; page 3 has text.
	pages := []knowledge.Page{
		{Number: 1, Text: strings.Repeat("a", 3500) + strings.Repeat(" ", 3000)},
		{Number: 2, Text: " \n\t\r\n "},
		{Number: 3, Text: "\n\n  text  \n"},
	}
	chunks, _ := chunkAll(t, pages, knowledge.TypePDF)
	checkChunks(t, pages, chunks)

	if len(chunks) != 2 {
		t.Fatalf("got %d chunks, want 2: %+v", len(chunks), chunks)
	}
	if c := chunks[0]; c.Page != 1 || c.Start != 0 || c.End != 4000 {
		t.Errorf("chunk 1 = page %d [%d,%d), want page 1 [0,4000)", c.Page, c.Start, c.End)
	}
	if c := chunks[1]; c.Page != 3 || c.Seq != 2 {
		t.Errorf("chunk 2 = page %d seq %d, want page 3 seq 2", c.Page, c.Seq)
	}
}

func TestChunkNoText(t *testing.T) {
	t.Parallel()

	called := false
	err := knowledge.ChunkPages([]knowledge.Page{{Number: 1, Text: "  "}}, knowledge.TypePDF,
		func([]knowledge.Chunk) error { called = true; return nil })
	if err != nil || called {
		t.Fatalf("ChunkPages = %v, emit called %v; want nil and no call", err, called)
	}
	if err := knowledge.ChunkPages(nil, knowledge.TypeMarkdown, nil); err != nil {
		t.Fatalf("ChunkPages(nil) = %v", err)
	}
}

func TestChunkBatches(t *testing.T) {
	t.Parallel()

	// 450 pages of one chunk each.
	pages := make([]knowledge.Page, 450)
	for i := range pages {
		pages[i] = knowledge.Page{Number: i + 1, Text: "page text"}
	}
	chunks, sizes := chunkAll(t, pages, knowledge.TypePDF)
	checkChunks(t, pages, chunks)

	if !slices.Equal(sizes, []int{200, 200, 50}) {
		t.Errorf("batch sizes = %v, want [200 200 50]", sizes)
	}
	if len(chunks) != 450 || chunks[449].Seq != 450 {
		t.Errorf("got %d chunks, want 450 with Seq 1..450", len(chunks))
	}
}

func TestChunkBatchesAreNotReused(t *testing.T) {
	t.Parallel()

	pages := make([]knowledge.Page, 2*knowledge.ChunkBatch)
	for i := range pages {
		pages[i] = knowledge.Page{Number: i + 1, Text: "page text"}
	}
	var batches [][]knowledge.Chunk
	err := knowledge.ChunkPages(pages, knowledge.TypePDF, func(b []knowledge.Chunk) error {
		batches = append(batches, b)
		return nil
	})
	if err != nil || len(batches) != 2 {
		t.Fatalf("ChunkPages = %v with %d batches, want 2", err, len(batches))
	}
	if batches[0][0].Seq != 1 || batches[1][0].Seq != knowledge.ChunkBatch+1 {
		t.Errorf("a kept batch was overwritten: first Seqs %d, %d", batches[0][0].Seq, batches[1][0].Seq)
	}
}

func TestChunkEmitErrorStops(t *testing.T) {
	t.Parallel()

	pages := make([]knowledge.Page, 450)
	for i := range pages {
		pages[i] = knowledge.Page{Number: i + 1, Text: "page text"}
	}
	stop := errors.New("stop")
	calls := 0
	err := knowledge.ChunkPages(pages, knowledge.TypePDF, func([]knowledge.Chunk) error {
		calls++
		return stop
	})
	if !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("ChunkPages = %v after %d calls, want stop after 1", err, calls)
	}
}

func TestChunkFoldsBody(t *testing.T) {
	t.Parallel()

	// Kangxi radical, Adobe small caps, đ and a private-use code point.
	text := "\u2F42 \uF761\uF762 đường a\uF0B7b"
	pages := []knowledge.Page{{Number: 1, Text: text}}
	chunks, _ := chunkAll(t, pages, knowledge.TypePDF)
	checkChunks(t, pages, chunks)

	if len(chunks) != 1 || chunks[0].Body != knowledge.FoldChunk(text) || chunks[0].Body == text {
		t.Fatalf("chunks = %+v, want one chunk whose Body is FoldChunk of the text", chunks)
	}
	if !strings.Contains(chunks[0].Body, "dường") {
		t.Errorf("Body %q does not hold the folded đường", chunks[0].Body)
	}
}

func TestChunkClampsHeadings(t *testing.T) {
	t.Parallel()

	// Offsets out of order or past the text never panic, and the chunks
	// still cover the page within its bounds.
	pages := []knowledge.Page{{Number: 1, Text: "one\ntwo\n", Headings: []knowledge.Heading{
		{Offset: 4, Level: 1, Title: "B"}, {Offset: 2, Level: 1, Title: "A"}, {Offset: 99, Level: 1, Title: "C"},
	}}}
	chunks, _ := chunkAll(t, pages, knowledge.TypeMarkdown)
	checkChunks(t, pages, chunks)
	if len(chunks) != 1 || chunks[0].Start != 0 || chunks[0].End != 8 {
		t.Fatalf("chunks = %+v, want one chunk [0,8)", chunks)
	}
}
