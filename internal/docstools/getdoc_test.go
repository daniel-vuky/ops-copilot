package docstools_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
	"unsafe"

	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// filler returns n bytes of ASCII text with a newline every 80 bytes.
func filler(n int) string {
	var b strings.Builder
	b.Grow(n)
	for i := 0; i < n; i++ {
		if i%80 == 79 {
			b.WriteByte('\n')
		} else {
			b.WriteByte('a' + byte(i%26))
		}
	}
	return b.String()
}

// headingsAt returns headings at offsets, titled "H<offset>".
func headingsAt(offsets ...int) []knowledge.Heading {
	hs := make([]knowledge.Heading, 0, len(offsets))
	for _, o := range offsets {
		hs = append(hs, knowledge.Heading{Offset: o, Level: 2, Title: fmt.Sprintf("H%d", o)})
	}
	return hs
}

func ptr(n int) *int { return &n }

func newTools(f *fakeDocs) *docstools.Tools { return docstools.New(f) }

// getDoc calls GetDoc and fails the test on an error.
func getDoc(t *testing.T, tools *docstools.Tools, in docstools.GetDocInput) docstools.DocPart {
	t.Helper()
	part, err := tools.GetDoc(context.Background(), in)
	if err != nil {
		t.Fatalf("GetDoc(%+v) error = %v", in, err)
	}
	return part
}

func cursor(page, offset int) *knowledge.TextCursor {
	return &knowledge.TextCursor{Page: page, Offset: offset}
}

func TestGetDocShortDocumentWhole(t *testing.T) {
	text := filler(6000)
	f := newFake()
	f.add(1, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: text, Headings: headingsAt(0, 1000, 5000)})

	part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 1})

	if part.Text != text {
		t.Errorf("Text has %d bytes, want the whole %d", len(part.Text), len(text))
	}
	if part.Next != nil {
		t.Errorf("Next = %+v, want nil", part.Next)
	}
	if want := []string{"H0", "H1000", "H5000"}; !slices.Equal(part.Sections, want) {
		t.Errorf("Sections = %q, want %q", part.Sections, want)
	}
	if want := []int{1}; !slices.Equal(part.Pages, want) {
		t.Errorf("Pages = %v, want %v", part.Pages, want)
	}
	if got := f.textMax; !slices.Equal(got, []int{docstools.PartMax}) {
		t.Errorf("Text maxBytes = %v, want [%d]", got, docstools.PartMax)
	}
}

func TestGetDocStopsAtSection(t *testing.T) {
	text := filler(30000)
	tests := []struct {
		name         string
		headings     []int
		page, offset *int
		wantText     string
		wantNext     *knowledge.TextCursor
		wantSections []string
	}{
		{
			name:         "last heading after the floor",
			headings:     []int{0, 3000, 10000, 20000, 26000},
			wantText:     text[:20000],
			wantNext:     cursor(1, 20000),
			wantSections: []string{"H0", "H3000", "H10000"},
		},
		{
			name:         "from a heading start to the end",
			headings:     []int{0, 3000, 10000, 20000, 26000},
			page:         ptr(1),
			offset:       ptr(20000),
			wantText:     text[20000:],
			wantSections: []string{"H20000", "H26000"},
		},
		{
			name:         "open section at a start between headings",
			headings:     []int{0, 3000, 10000, 20000, 26000},
			page:         ptr(1),
			offset:       ptr(15000),
			wantText:     text[15000:],
			wantSections: []string{"H10000", "H20000", "H26000"},
		},
		{
			name:         "heading just past the floor",
			headings:     []int{4001},
			wantText:     text[:4001],
			wantNext:     cursor(1, 4001),
			wantSections: nil,
		},
		{
			name:         "heading at the floor is not a cut",
			headings:     []int{100, 4000},
			wantText:     text[:docstools.PartMax],
			wantNext:     cursor(1, docstools.PartMax),
			wantSections: []string{"H100", "H4000"},
		},
		{
			name:         "heading at the read's end is in the next part",
			headings:     []int{docstools.PartMax},
			wantText:     text[:docstools.PartMax],
			wantNext:     cursor(1, docstools.PartMax),
			wantSections: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.add(1, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: text, Headings: headingsAt(tt.headings...)})

			part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 1, Page: tt.page, Offset: tt.offset})

			if part.Text != tt.wantText {
				t.Errorf("Text has %d bytes, want %d", len(part.Text), len(tt.wantText))
			}
			if !equalCursor(part.Next, tt.wantNext) {
				t.Errorf("Next = %+v, want %+v", part.Next, tt.wantNext)
			}
			if !slices.Equal(part.Sections, tt.wantSections) {
				t.Errorf("Sections = %q, want %q", part.Sections, tt.wantSections)
			}
		})
	}
}

func TestGetDocStopsAtPageEnd(t *testing.T) {
	pages := func(n, size int) []knowledge.Page {
		ps := make([]knowledge.Page, n)
		for i := range ps {
			ps[i] = knowledge.Page{Number: i + 1, Text: strings.Repeat(string(rune('A'+i%26)), size)}
		}
		return ps
	}
	// join is the part text of whole pages: one line break between pages.
	join := func(ps []knowledge.Page) string {
		texts := make([]string, len(ps))
		for i, p := range ps {
			texts[i] = p.Text
		}
		return strings.Join(texts, "\n")
	}
	seven := pages(5, 7000)
	two := pages(20, 2000)
	gaps := []knowledge.Page{
		{Number: 1, Text: strings.Repeat("a", 3000)},
		{Number: 3, Text: strings.Repeat("b", 5000)},
		{Number: 4, Text: strings.Repeat("c", 30000)},
	}
	tests := []struct {
		name      string
		pages     []knowledge.Page
		wantText  string
		wantPages []int
		wantNext  *knowledge.TextCursor
	}{
		{"cut at the last page end", seven, join(seven[:3]), []int{1, 2, 3}, cursor(4, 0)},
		{"read ends at a page end", two, join(two[:12]), []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, cursor(13, 0)},
		{"pages without text are skipped", gaps, join(gaps[:2]), []int{1, 3}, cursor(4, 0)},
		{
			"page end at the floor is not a cut",
			[]knowledge.Page{{Number: 1, Text: strings.Repeat("a", 4000)}, {Number: 2, Text: strings.Repeat("b", 30000)}},
			strings.Repeat("a", 4000) + "\n" + strings.Repeat("b", 20000), []int{1, 2}, cursor(2, 20000),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.add(2, knowledge.TypePDF, tt.pages...)

			part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 2})

			if part.Text != tt.wantText {
				t.Errorf("Text has %d bytes, want %d", len(part.Text), len(tt.wantText))
			}
			if !slices.Equal(part.Pages, tt.wantPages) {
				t.Errorf("Pages = %v, want %v", part.Pages, tt.wantPages)
			}
			if !equalCursor(part.Next, tt.wantNext) {
				t.Errorf("Next = %+v, want %+v", part.Next, tt.wantNext)
			}
			if len(part.Sections) != 0 {
				t.Errorf("Sections = %q, want none", part.Sections)
			}
		})
	}
}

// TestGetDocSectionStartBeforePageEnd pins the order of the part rule (ADR
// 0014 decision 7): when a read holds both a section start and a page end
// past the floor, the part ends at the section start, even though the page
// end comes later in the read.
func TestGetDocSectionStartBeforePageEnd(t *testing.T) {
	one := filler(6000)
	f := newFake()
	f.add(3, knowledge.TypeMarkdown,
		knowledge.Page{Number: 1, Text: one, Headings: headingsAt(0, 5000)},
		knowledge.Page{Number: 2, Text: filler(30000)},
	)

	part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 3})

	if part.Text != one[:5000] {
		t.Errorf("Text has %d bytes, want the first 5,000 of page 1", len(part.Text))
	}
	if want := cursor(1, 5000); !equalCursor(part.Next, want) {
		t.Errorf("Next = %+v, want %+v (the section start, not the page end)", part.Next, want)
	}
	if want := []int{1}; !slices.Equal(part.Pages, want) {
		t.Errorf("Pages = %v, want %v", part.Pages, want)
	}
	if want := []string{"H0"}; !slices.Equal(part.Sections, want) {
		t.Errorf("Sections = %q, want %q", part.Sections, want)
	}
}

func TestGetDocUTF8Cut(t *testing.T) {
	// "€" is 3 bytes at 23,999–24,001, across the part size.
	text := strings.Repeat("a", 23999) + "€" + strings.Repeat("b", 30000-24002)
	f := newFake()
	f.add(3, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: text, Headings: headingsAt(0)})
	tools := newTools(f)

	part := getDoc(t, tools, docstools.GetDocInput{Doc: 3})

	if part.Text != text[:23999] {
		t.Errorf("Text has %d bytes, want 23999", len(part.Text))
	}
	if want := cursor(1, 23999); !equalCursor(part.Next, want) {
		t.Fatalf("Next = %+v, want %+v", part.Next, want)
	}
	if !slices.Equal(part.Sections, []string{"H0"}) {
		t.Errorf("Sections = %q, want [H0]", part.Sections)
	}

	rest := getDoc(t, tools, docstools.GetDocInput{Doc: 3, Page: &part.Next.Page, Offset: &part.Next.Offset})
	if !strings.HasPrefix(rest.Text, "€") || rest.Next != nil || part.Text+rest.Text != text {
		t.Errorf("second part does not continue at the character: %d bytes, Next %+v", len(rest.Text), rest.Next)
	}
	if !slices.Equal(rest.Sections, []string{"H0"}) {
		t.Errorf("second part Sections = %q, want the open section [H0]", rest.Sections)
	}
}

func TestGetDocFromHitStart(t *testing.T) {
	const at = 1_900_000
	marker := "## Hit section\nthe matched words"
	text := filler(at) + marker + filler(2<<20-at-len(marker))
	f := newFake()
	f.add(4, knowledge.TypeMarkdown, knowledge.Page{
		Number: 1, Text: text,
		Headings: []knowledge.Heading{{Offset: 0, Level: 1, Title: "Top"}, {Offset: at, Level: 2, Title: "Hit section"}},
	})
	f.hits = []knowledge.Hit{{DocumentID: 4, Name: "big.md", Type: knowledge.TypeMarkdown, Page: 1,
		Section: "Hit section", Start: at, End: at + 4000, Snippet: []knowledge.Segment{{Text: "the matched words", Mark: true}}}}
	tools := newTools(f)

	res, err := tools.SearchDocs(context.Background(), docstools.SearchInput{Query: "matched words"})
	if err != nil || len(res.Hits) != 1 {
		t.Fatalf("SearchDocs = %d hits, %v; want 1 hit", len(res.Hits), err)
	}
	hit := res.Hits[0]
	part := getDoc(t, tools, docstools.GetDocInput{Doc: hit.Doc, Page: &hit.Page, Offset: &hit.Offset})

	if !strings.HasPrefix(part.Text, marker) {
		t.Errorf("part starts with %q, want the hit %q", part.Text[:min(40, len(part.Text))], marker)
	}
	if want := []knowledge.TextCursor{{Page: 1, Offset: at}}; !slices.Equal(f.textFrom, want) {
		t.Errorf("Text reads = %+v, want one read at the hit %+v", f.textFrom, want)
	}
	if len(part.Sections) == 0 || part.Sections[0] != "Hit section" {
		t.Errorf("Sections = %q, want the hit's section first", part.Sections)
	}
}

func TestGetDocPagesToEnd(t *testing.T) {
	// A Markdown text with headings at irregular places and multi-byte
	// characters, and a PDF with pages of mixed sizes and a page gap.
	var md strings.Builder
	var mdHeadings []knowledge.Heading
	for i := 0; md.Len() < 150000; i++ {
		if i%7 == 0 {
			mdHeadings = append(mdHeadings, knowledge.Heading{Offset: md.Len(), Level: 2, Title: fmt.Sprintf("Section %d", i)})
			fmt.Fprintf(&md, "## Section %d\n", i)
		}
		md.WriteString(strings.Repeat("Tiếng Việt có dấu – ", 10+i%300))
		md.WriteString("\n")
	}
	var pdf []knowledge.Page
	for i, size := range []int{100, 9000, 2, 40000, 3999, 4001, 24000, 24001, 500} {
		if i == 2 {
			continue // page 3 has no text
		}
		pdf = append(pdf, knowledge.Page{Number: i + 1, Text: strings.Repeat("π", size/2) + strings.Repeat("x", size%2)})
	}
	tests := []struct {
		name  string
		typ   knowledge.Type
		pages []knowledge.Page
	}{
		{"markdown", knowledge.TypeMarkdown, []knowledge.Page{{Number: 1, Text: md.String(), Headings: mdHeadings}}},
		{"pdf", knowledge.TypePDF, pdf},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.add(6, tt.typ, tt.pages...)
			tools := newTools(f)
			byNumber := map[int]string{}
			for _, p := range tt.pages {
				byNumber[p.Number] = p.Text
			}

			// got collects, per page, the text the parts gave for it.
			got := map[int]string{}
			start := knowledge.TextCursor{Page: tt.pages[0].Number}
			in := docstools.GetDocInput{Doc: 6}
			for calls := 0; ; calls++ {
				if calls > 100 {
					t.Fatal("more than 100 calls without reaching the end")
				}
				part := getDoc(t, tools, in)
				if n := len(part.Text) - (len(part.Pages) - 1); n > docstools.PartMax || n <= 0 {
					t.Fatalf("part %d has %d bytes of document text", calls, n)
				}
				if n := utf8.RuneCountInString(part.Body); n > docstools.ResultMaxChars {
					t.Fatalf("part %d body has %d characters", calls, n)
				}
				// The part is its pages' runs, from the start to the next
				// start, joined by one line break.
				runs := make([]string, len(part.Pages))
				for i, pg := range part.Pages {
					from, to := 0, len(byNumber[pg])
					if i == 0 {
						from = start.Offset
					}
					if i == len(part.Pages)-1 && part.Next != nil && part.Next.Page == pg {
						to = part.Next.Offset
					}
					runs[i] = byNumber[pg][from:to]
					got[pg] += runs[i]
				}
				if want := strings.Join(runs, "\n"); part.Text != want {
					t.Fatalf("part %d text (%d bytes) is not its pages' runs joined by line breaks (%d bytes)",
						calls, len(part.Text), len(want))
				}
				if part.Next == nil {
					break
				}
				start = *part.Next
				in = docstools.GetDocInput{Doc: 6, Page: ptr(part.Next.Page), Offset: ptr(part.Next.Offset)}
			}
			for _, p := range tt.pages {
				if got[p.Number] != p.Text {
					t.Errorf("page %d: parts gave %d bytes, want the page's %d", p.Number, len(got[p.Number]), len(p.Text))
				}
			}
		})
	}
}

func TestGetDocAnswerNamesPagesSectionsAndNext(t *testing.T) {
	text := strings.Repeat("z", 30000)
	f := newFake()
	f.add(7, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: text, Headings: headingsAt(0, 10000, 20000)})
	f.docs[7][0].Name = "runbook.md"
	tools := newTools(f)

	part := getDoc(t, tools, docstools.GetDocInput{Doc: 7, Page: ptr(1), Offset: ptr(5000)})

	for _, want := range []string{
		"Document 7: runbook.md", "Page 1\n", "- H0\n", "- H10000\n",
		"call get_doc with doc 7, page 1, offset 20000",
	} {
		if !strings.Contains(part.Body, want) {
			t.Errorf("Body misses %q:\n%s", want, head(part.Body))
		}
	}
	if !strings.HasSuffix(part.Body, part.Text) {
		t.Error("Body does not end with the part's text")
	}
	if strings.Contains(part.Body, "H20000") {
		t.Error("Body names a section the part does not cover")
	}

	last := getDoc(t, tools, docstools.GetDocInput{Doc: 7, Page: ptr(1), Offset: ptr(20000)})
	if strings.Contains(last.Body, "offset") || !strings.Contains(last.Body, "End of document.") {
		t.Errorf("last part Body names a next start or misses the end:\n%s", head(last.Body))
	}

	f.add(8, knowledge.TypePDF, knowledge.Page{Number: 2, Text: "one"}, knowledge.Page{Number: 5, Text: "two"})
	multi := getDoc(t, tools, docstools.GetDocInput{Doc: 8})
	if !strings.Contains(multi.Body, "Pages 2 to 5\n") || strings.Contains(multi.Body, "Sections") {
		t.Errorf("multi-page Body:\n%s", head(multi.Body))
	}
}

func TestGetDocAtEndOfText(t *testing.T) {
	f := newFake()
	f.add(9, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: "short text"})

	part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 9, Page: ptr(1), Offset: ptr(len("short text"))})

	if part.Text != "" || part.Next != nil || len(part.Pages) != 0 {
		t.Errorf("part = %+v, want no text and no next", part)
	}
	if !strings.Contains(part.Body, "End of document.") {
		t.Errorf("Body misses the end:\n%s", part.Body)
	}
	if f.docCalls[9] != 2 {
		t.Errorf("Document read %d times, want 2 (read again after no part)", f.docCalls[9])
	}
}

func TestGetDocSectionListShortened(t *testing.T) {
	line := func(i int) string { return fmt.Sprintf("# Mục %05d\n", i) }
	var short strings.Builder
	var shortHeadings []knowledge.Heading
	for i := 0; short.Len() < 40000; i++ {
		l := line(i)
		shortHeadings = append(shortHeadings, knowledge.Heading{Offset: short.Len(), Level: 1, Title: strings.TrimSpace(l[2:])})
		short.WriteString(l)
	}
	var long strings.Builder
	var longHeadings []knowledge.Heading
	for i := 0; long.Len() < 40000; i++ {
		title := fmt.Sprintf("%03d", i) + strings.Repeat("t", 996)
		longHeadings = append(longHeadings, knowledge.Heading{Offset: long.Len(), Level: 1, Title: title})
		long.WriteString("# " + title + "\n")
	}
	tests := []struct {
		name string
		page knowledge.Page
	}{
		{"many short headings", knowledge.Page{Number: 1, Text: short.String(), Headings: shortHeadings}},
		{"long headings", knowledge.Page{Number: 1, Text: long.String(), Headings: longHeadings}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.add(10, knowledge.TypeMarkdown, tt.page)

			part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 10})

			if n := utf8.RuneCountInString(part.Body); n > docstools.ResultMaxChars {
				t.Errorf("Body has %d characters, want at most %d", n, docstools.ResultMaxChars)
			}
			if !strings.HasSuffix(part.Body, part.Text) || len(part.Text) < docstools.PartMax-1000 {
				t.Errorf("Body does not hold the whole part text (%d bytes)", len(part.Text))
			}
			if part.MoreSections == 0 {
				t.Fatal("MoreSections = 0, want the list shortened")
			}
			inPart := 0
			for _, h := range tt.page.Headings {
				if h.Offset < len(part.Text) {
					inPart++
				}
			}
			if len(part.Sections)+part.MoreSections != inPart {
				t.Errorf("Sections %d + MoreSections %d, want the %d headings of the part",
					len(part.Sections), part.MoreSections, inPart)
			}
			if want := fmt.Sprintf("- and %d more sections\n", part.MoreSections); !strings.Contains(part.Body, want) {
				t.Errorf("Body misses %q", want)
			}
			for _, s := range part.Sections {
				if !strings.Contains(part.Body, "- "+s+"\n") {
					t.Errorf("Body misses kept section %q", s)
				}
			}
		})
	}
}

// TestGetDocSectionTitlesOneLine pins the section list's titles: put on
// one line, non-graphic runes left out except the joiners U+200C and
// U+200D, and a title left empty by that not listed at all.
func TestGetDocSectionTitlesOneLine(t *testing.T) {
	text := filler(3000)
	f := newFake()
	f.add(18, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: text, Headings: []knowledge.Heading{
		{Offset: 0, Level: 1, Title: "\u200b\u200b"},
		{Offset: 500, Level: 2, Title: "ok\x1b[31m red\nx"},
		{Offset: 1000, Level: 2, Title: "\x01"},
		{Offset: 1500, Level: 2, Title: "👩\u200d💻 dev"},
		{Offset: 2000, Level: 2, Title: "می\u200cخواهم"},
	}})

	part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 18})

	want := []string{"ok[31m red x", "👩\u200d💻 dev", "می\u200cخواهم"}
	if !slices.Equal(part.Sections, want) || part.MoreSections != 0 {
		t.Errorf("Sections = %q (+%d), want %q", part.Sections, part.MoreSections, want)
	}
	if strings.Contains(part.Body, "- \n") {
		t.Errorf("Body lists an empty section:\n%s", head(part.Body))
	}
	for _, s := range want {
		if !strings.Contains(part.Body, "- "+s+"\n") {
			t.Errorf("Body misses section %q", s)
		}
	}
}

func TestGetDocErrors(t *testing.T) {
	const posText = "That position is not valid for document 5; start again without page and offset"
	doc := func(state knowledge.State, deleted bool) knowledge.Document {
		d := knowledge.Document{ID: 5, Name: "x.md", Type: knowledge.TypeMarkdown, State: state}
		if deleted {
			d.DeletedAt = &deletedAt
		}
		return d
	}
	pages := []knowledge.Page{{Number: 1, Text: "aé b"}}
	tests := []struct {
		name         string
		docs         []knowledge.Document
		noText       bool
		in           docstools.GetDocInput
		want         string
		wantNoText   bool // Text is never called
		wantDocReads int
	}{
		{"deleted", []knowledge.Document{doc(knowledge.StateIndexed, true)}, false,
			docstools.GetDocInput{Doc: 5}, "Document 5 was deleted", true, 1},
		{"extracting", []knowledge.Document{doc(knowledge.StateExtracting, false)}, false,
			docstools.GetDocInput{Doc: 5}, "Document 5 is still being processed", true, 1},
		{"extracted", []knowledge.Document{doc(knowledge.StateExtracted, false)}, false,
			docstools.GetDocInput{Doc: 5}, "Document 5 is still being processed", true, 1},
		{"no text", []knowledge.Document{doc(knowledge.StateNoText, false)}, false,
			docstools.GetDocInput{Doc: 5}, "Document 5 has no text", true, 1},
		{"failed", []knowledge.Document{doc(knowledge.StateFailed, false)}, false,
			docstools.GetDocInput{Doc: 5}, "Document 5 failed", true, 1},
		{"unknown", nil, false, docstools.GetDocInput{Doc: 99}, "No document 99", true, 0},
		{"page without text", []knowledge.Document{doc(knowledge.StateIndexed, false)}, false,
			docstools.GetDocInput{Doc: 5, Page: ptr(3)}, posText, false, 1},
		{"offset inside a character", []knowledge.Document{doc(knowledge.StateIndexed, false)}, false,
			docstools.GetDocInput{Doc: 5, Page: ptr(1), Offset: ptr(2)}, posText, false, 1},
		{"offset past the end", []knowledge.Document{doc(knowledge.StateIndexed, false)}, false,
			docstools.GetDocInput{Doc: 5, Page: ptr(1), Offset: ptr(6)}, posText, false, 1},
		{"negative offset", []knowledge.Document{doc(knowledge.StateIndexed, false)}, false,
			docstools.GetDocInput{Doc: 5, Page: ptr(1), Offset: ptr(-1)}, posText, false, 1},
		{"offset without page", []knowledge.Document{doc(knowledge.StateIndexed, false)}, false,
			docstools.GetDocInput{Doc: 5, Offset: ptr(1)}, posText, false, 1},
		{"page 0", []knowledge.Document{doc(knowledge.StateIndexed, false)}, false,
			docstools.GetDocInput{Doc: 5, Page: ptr(0)}, posText, true, 1},
		{"page 0 with an offset", []knowledge.Document{doc(knowledge.StateIndexed, false)}, false,
			docstools.GetDocInput{Doc: 5, Page: ptr(0), Offset: ptr(0)}, posText, true, 1},
		{"negative page", []knowledge.Document{doc(knowledge.StateIndexed, false)}, false,
			docstools.GetDocInput{Doc: 5, Page: ptr(-1)}, posText, true, 1},
		{"page 0 of a deleted document", []knowledge.Document{doc(knowledge.StateIndexed, true)}, false,
			docstools.GetDocInput{Doc: 5, Page: ptr(0)}, "Document 5 was deleted", true, 1},
		{"deleted between reads", []knowledge.Document{doc(knowledge.StateIndexed, false), doc(knowledge.StateIndexed, true)}, true,
			docstools.GetDocInput{Doc: 5}, "Document 5 was deleted", false, 2},
		{"replaced between reads", []knowledge.Document{doc(knowledge.StateIndexed, false), doc(knowledge.StateExtracting, false)}, true,
			docstools.GetDocInput{Doc: 5}, "Document 5 is still being processed", false, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			if tt.docs != nil {
				f.docs[5] = tt.docs
				f.pages[5] = pages
			}
			if tt.noText {
				f.noText[5] = 1
			}

			part, err := newTools(f).GetDoc(context.Background(), tt.in)

			var ue *docstools.UserError
			if !errors.As(err, &ue) {
				t.Fatalf("GetDoc = %+v, %v; want a UserError", part, err)
			}
			if ue.Text != tt.want || err.Error() != tt.want {
				t.Errorf("UserError = %q, want %q", ue.Text, tt.want)
			}
			if tt.wantNoText && len(f.textFrom) != 0 {
				t.Errorf("Text was read %d times, want none", len(f.textFrom))
			}
			if got := f.docCalls[tt.in.Doc]; got != tt.wantDocReads {
				t.Errorf("Document read %d times, want %d", got, tt.wantDocReads)
			}
		})
	}
}

// TestGetDocDeletedBetweenReads pins ADR 0014 decision 7: a document read
// as indexed whose text read gives no part is read again, and its new state
// answers.
func TestGetDocDeletedBetweenReads(t *testing.T) {
	f := newFake()
	f.add(11, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: "gone soon"})
	gone := f.docs[11][0]
	gone.DeletedAt = &deletedAt
	f.docs[11] = append(f.docs[11], gone)
	f.noText[11] = 1

	_, err := newTools(f).GetDoc(context.Background(), docstools.GetDocInput{Doc: 11})

	var ue *docstools.UserError
	if !errors.As(err, &ue) || ue.Text != "Document 11 was deleted" {
		t.Fatalf("GetDoc error = %v, want %q", err, "Document 11 was deleted")
	}
}

func TestGetDocTextNotFiltered(t *testing.T) {
	// Synthetic, documentation-style secrets (AWS's documented examples).
	text := "# Keys\naws_access_key_id = AKIAIOSFODNN7EXAMPLE\n" +
		"aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\npassword: hunter2-example\n"
	f := newFake()
	f.add(12, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: text, Headings: headingsAt(0)})

	part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 12})

	if part.Text != text || !strings.HasSuffix(part.Body, text) {
		t.Errorf("text changed:\n%q", part.Text)
	}
}

func TestGetDocTextDoesNotAlias(t *testing.T) {
	text := filler(5000)
	f := newFake()
	f.add(13, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: text, Headings: headingsAt(0)})

	part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 13})

	if part.Text != text {
		t.Fatal("Text differs from the page")
	}
	if overlaps(part.Text, text) {
		t.Error("Text shares memory with the port's string")
	}
	for _, s := range part.Sections {
		if overlaps(s, f.pages[13][0].Headings[0].Title) {
			t.Error("a section title shares memory with the port's string")
		}
	}

	// The open section of a part that starts between two headings.
	mid := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 13, Page: ptr(1), Offset: ptr(100)})
	if len(mid.Sections) == 0 || mid.Sections[0] != "H0" {
		t.Fatalf("Sections = %q, want the open section H0 first", mid.Sections)
	}
	if overlaps(mid.Sections[0], f.pages[13][0].Headings[0].Title) {
		t.Error("the open section's title shares memory with the port's string")
	}
}

func TestGetDocPortFailure(t *testing.T) {
	tests := []struct {
		name string
		set  func(*fakeDocs)
	}{
		{"document read", func(f *fakeDocs) { f.errDoc = errStore }},
		{"text read", func(f *fakeDocs) { f.errText = errStore }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.add(14, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: "text"})
			tt.set(f)

			_, err := newTools(f).GetDoc(context.Background(), docstools.GetDocInput{Doc: 14})

			var ue *docstools.UserError
			if err == nil || errors.As(err, &ue) || !errors.Is(err, errStore) {
				t.Errorf("GetDoc error = %v, want an internal error wrapping the fault", err)
			}
		})
	}
}

func TestGetDocUnknownState(t *testing.T) {
	f := newFake()
	f.docs[15] = []knowledge.Document{{ID: 15, Name: "odd.md", State: "weird"}}

	// The tools hold no logger (docstools.New takes none): the handler
	// logs internal errors once, without arguments (ADR 0014 decision 7).
	_, err := newTools(f).GetDoc(context.Background(), docstools.GetDocInput{Doc: 15})

	var ue *docstools.UserError
	if err == nil || errors.As(err, &ue) {
		t.Errorf("GetDoc error = %v, want an internal error", err)
	}
}

// TestGetDocManyPagesWithinLimit pins the size bound with line breaks
// between pages: a read holds at most knowledge.MaxPages parts, so PartMax
// bytes, MaxPages-1 line breaks and the header stay within ResultMaxChars.
func TestGetDocManyPagesWithinLimit(t *testing.T) {
	pages := make([]knowledge.Page, knowledge.MaxPages)
	for i := range pages {
		pages[i] = knowledge.Page{Number: i + 1, Text: fmt.Sprintf("%05d", i+1)}
	}
	f := newFake()
	f.add(16, knowledge.TypePDF, pages...)
	f.docs[16][0].Name = strings.Repeat("n", 252) + ".md"

	part := getDoc(t, newTools(f), docstools.GetDocInput{Doc: 16})

	if n := utf8.RuneCountInString(part.Body); n > docstools.ResultMaxChars {
		t.Errorf("Body has %d characters, want at most %d", n, docstools.ResultMaxChars)
	}
	const perPart = docstools.PartMax / 5
	if len(part.Pages) != perPart || !equalCursor(part.Next, cursor(perPart+1, 0)) {
		t.Errorf("part covers %d pages, Next %+v; want %d pages and the next page", len(part.Pages), part.Next, perPart)
	}
	texts := make([]string, perPart)
	for i := range texts {
		texts[i] = pages[i].Text
	}
	if want := strings.Join(texts, "\n"); part.Text != want || !strings.HasSuffix(part.Body, "\n\n"+want) {
		t.Errorf("Text has %d bytes, want the %d pages joined by line breaks (%d bytes)", len(part.Text), perPart, len(want))
	}
}

// TestGetDocReindexedBetweenReads pins that an empty read with no start,
// of a document still indexed when read again, is read once more rather
// than answered as the end of the text.
func TestGetDocReindexedBetweenReads(t *testing.T) {
	tests := []struct {
		name      string
		noText    int
		in        docstools.GetDocInput
		wantText  string
		wantErr   string
		wantReads int
	}{
		{"second read gives the text", 1, docstools.GetDocInput{Doc: 17}, "fresh text", "", 2},
		{"second read empty too", 2, docstools.GetDocInput{Doc: 17}, "", "Document 17 is still being processed", 2},
		{"explicit start is the end", 1, docstools.GetDocInput{Doc: 17, Page: ptr(1), Offset: ptr(0)}, "", "", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.add(17, knowledge.TypeMarkdown, knowledge.Page{Number: 1, Text: "fresh text"})
			f.docs[17] = append(f.docs[17], f.docs[17][0])
			f.noText[17] = tt.noText

			part, err := newTools(f).GetDoc(context.Background(), tt.in)

			if tt.wantErr != "" {
				var ue *docstools.UserError
				if !errors.As(err, &ue) || ue.Text != tt.wantErr {
					t.Errorf("GetDoc error = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil || part.Text != tt.wantText {
				t.Errorf("GetDoc = %q, %v; want %q", part.Text, err, tt.wantText)
			}
			if len(f.textFrom) != tt.wantReads {
				t.Errorf("Text read %d times, want %d", len(f.textFrom), tt.wantReads)
			}
		})
	}
}

func equalCursor(a, b *knowledge.TextCursor) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// overlaps reports whether a and b share any bytes of memory.
func overlaps(a, b string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	pa, pb := uintptr(unsafe.Pointer(unsafe.StringData(a))), uintptr(unsafe.Pointer(unsafe.StringData(b))) //nolint:gosec // G103: compares addresses only, never dereferences
	return pa < pb+uintptr(len(b)) && pb < pa+uintptr(len(a))
}

func head(s string) string { return s[:min(len(s), 400)] }
