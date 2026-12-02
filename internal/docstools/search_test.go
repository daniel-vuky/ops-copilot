package docstools_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// hitsN returns n hits on documents 1..n, page i+1, start 100*i.
func hitsN(n int) []knowledge.Hit {
	hs := make([]knowledge.Hit, n)
	for i := range hs {
		hs[i] = knowledge.Hit{
			DocumentID: int64(i + 1), Name: fmt.Sprintf("guide-%d.md", i+1), Type: knowledge.TypeMarkdown,
			Page: i + 1, Section: fmt.Sprintf("Section %d", i+1), Start: 100 * i, End: 100*i + 50,
			Snippet: []knowledge.Segment{{Text: "before "}, {Text: fmt.Sprintf("match%d", i+1), Mark: true}, {Text: " after"}},
		}
	}
	return hs
}

func TestSearchDocsFormat(t *testing.T) {
	f := newFake()
	f.hits = hitsN(5)
	f.hits[2].Section = ""

	res, err := newTools(f).SearchDocs(context.Background(), docstools.SearchInput{Query: "deploy", Limit: ptr(3)})
	if err != nil {
		t.Fatalf("SearchDocs error = %v", err)
	}

	if len(res.Hits) != 3 {
		t.Fatalf("got %d hits, want 3", len(res.Hits))
	}
	for i, h := range res.Hits {
		src := f.hits[i]
		want := docstools.SearchHit{Doc: src.DocumentID, Name: src.Name, Page: src.Page, Section: src.Section,
			Snippet: fmt.Sprintf("before match%d after", i+1), Offset: src.Start}
		if h != want {
			t.Errorf("hit %d = %+v, want %+v", i, h, want)
		}
		for _, s := range []string{
			fmt.Sprintf("doc %d: %s", h.Doc, h.Name),
			fmt.Sprintf("page %d", h.Page),
			h.Snippet,
			fmt.Sprintf("get_doc with doc %d, page %d, offset %d", h.Doc, h.Page, h.Offset),
		} {
			if !strings.Contains(res.Text, s) {
				t.Errorf("Text misses %q:\n%s", s, res.Text)
			}
		}
	}
	if !strings.Contains(res.Text, `section "Section 1"`) || !strings.Contains(res.Text, `section "Section 2"`) {
		t.Errorf("Text misses a known section:\n%s", res.Text)
	}
	if strings.Count(res.Text, "section \"") != 2 {
		t.Errorf("Text names a section for the hit without one:\n%s", res.Text)
	}
	if strings.Contains(res.Text, "guide-4.md") {
		t.Error("Text holds a hit past the limit")
	}
}

func TestSearchDocsNoMatches(t *testing.T) {
	f := newFake()
	f.hits = []knowledge.Hit{}

	res, err := newTools(f).SearchDocs(context.Background(), docstools.SearchInput{Query: "nothing"})

	if err != nil || res.Text != "No matches" || len(res.Hits) != 0 || res.Hits == nil {
		t.Errorf("SearchDocs = %+v, %v; want \"No matches\" and an empty hit list", res, err)
	}
}

func TestSearchDocsEmptyQuery(t *testing.T) {
	for _, q := range []string{"", "   ", "\t\n "} {
		f := newFake()
		_, err := newTools(f).SearchDocs(context.Background(), docstools.SearchInput{Query: q})

		var ue *docstools.UserError
		if !errors.As(err, &ue) || ue.Text != "The query is empty; give one or more words to search for" {
			t.Errorf("SearchDocs(%q) error = %v, want the empty-query UserError", q, err)
		}
		if len(f.searchQ) != 0 {
			t.Errorf("SearchDocs(%q) reached the port", q)
		}
	}
}

func TestSearchDocsQueryPassedThrough(t *testing.T) {
	q := strings.Repeat("ab ", 199) + "ộộộ" // 606 bytes
	f := newFake()

	if _, err := newTools(f).SearchDocs(context.Background(), docstools.SearchInput{Query: q}); err != nil {
		t.Fatalf("SearchDocs error = %v", err)
	}

	if len(f.searchQ) != 1 || f.searchQ[0] != q {
		t.Errorf("port got %d queries, want the query unchanged", len(f.searchQ))
	}
}

func TestSearchDocsLimit(t *testing.T) {
	tests := []struct {
		name    string
		limit   *int // nil: left out
		want    int
		wantErr bool
	}{
		{"left out", nil, docstools.LimitDefault, false},
		{"1", ptr(1), 1, false},
		{"20", ptr(20), 20, false},
		{"0", ptr(0), 0, true}, // an explicit 0 is out of range, not the default
		{"21", ptr(21), 0, true},
		{"-1", ptr(-1), 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			f.hits = hitsN(knowledge.MaxHits)

			res, err := newTools(f).SearchDocs(context.Background(), docstools.SearchInput{Query: "q", Limit: tt.limit})

			if tt.wantErr {
				var ue *docstools.UserError
				if !errors.As(err, &ue) || ue.Text != "The limit must be between 1 and 20" {
					t.Errorf("error = %v, want the limit UserError", err)
				}
				if len(f.searchQ) != 0 {
					t.Error("a refused limit reached the port")
				}
				return
			}
			if err != nil || len(res.Hits) != tt.want {
				t.Errorf("got %d hits, %v; want %d", len(res.Hits), err, tt.want)
			}
		})
	}
}

func TestSearchDocsCutsLongHit(t *testing.T) {
	name := strings.Repeat("n", 251) + ".md" // 254 bytes, then one 1-byte rune
	name += "x"
	tests := []struct {
		name    string
		section string
		snippet string
	}{
		// 1,000 bytes, 500 characters.
		{"printable", strings.Repeat("ș", 500), strings.Repeat("ộ", 5000)},
		// Runes that %q would escape to 4 to 10 characters each.
		{"zero width space", strings.Repeat("x\u200b", 500), strings.Repeat("y\u200b", 5000)},
		{"control", strings.Repeat("x\x01", 500), strings.Repeat("y\x01", 5000)},
		{"tag", strings.Repeat("x\U000e0001", 500), strings.Repeat("y\U000e0001", 5000)},
		// Runes %q would escape though they are graphic.
		{"quote and backslash", strings.Repeat(`x"\`, 200), strings.Repeat("y", 5000)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake()
			for i := range knowledge.MaxHits {
				f.hits = append(f.hits, knowledge.Hit{
					DocumentID: int64(1000 + i), Name: name, Page: 3, Section: tt.section, Start: 123456 + i,
					Snippet: []knowledge.Segment{{Text: tt.snippet[:len(tt.snippet)/2]}, {Text: tt.snippet[len(tt.snippet)/2:], Mark: true}},
				})
			}

			res, err := newTools(f).SearchDocs(context.Background(), docstools.SearchInput{Query: "q", Limit: ptr(20)})
			if err != nil {
				t.Fatalf("SearchDocs error = %v", err)
			}

			if n := utf8.RuneCountInString(res.Text); n > docstools.ResultMaxChars {
				t.Errorf("Text has %d characters, want at most %d", n, docstools.ResultMaxChars)
			}
			if len(res.Hits) != 20 {
				t.Fatalf("got %d hits, want 20", len(res.Hits))
			}
			for i, h := range res.Hits {
				if utf8.RuneCountInString(h.Section) > docstools.HitSectionMax || !strings.HasSuffix(h.Section, "…") {
					t.Errorf("hit %d section has %d characters", i, utf8.RuneCountInString(h.Section))
				}
				if utf8.RuneCountInString(h.Snippet) > docstools.HitSnippetMax || !strings.HasSuffix(h.Snippet, "…") {
					t.Errorf("hit %d snippet has %d characters", i, utf8.RuneCountInString(h.Snippet))
				}
				for _, r := range h.Section + h.Snippet {
					if !unicode.IsGraphic(r) {
						t.Fatalf("hit %d keeps the non-graphic rune %U", i, r)
					}
				}
				if h.Doc != int64(1000+i) || h.Page != 3 || h.Offset != 123456+i || h.Name != name {
					t.Errorf("hit %d = doc %d page %d offset %d, want doc/page/offset and name intact", i, h.Doc, h.Page, h.Offset)
				}
				for _, want := range []string{
					`section "` + h.Section + `"`,
					fmt.Sprintf("get_doc with doc %d, page 3, offset %d", h.Doc, h.Offset),
				} {
					if !strings.Contains(res.Text, want) {
						t.Fatalf("Text misses hit %d's %q", i, want)
					}
				}
			}
		})
	}
}

func TestSearchDocsSnippetOnOneLine(t *testing.T) {
	f := newFake()
	f.hits = []knowledge.Hit{{DocumentID: 1, Name: "a.md", Page: 1, Section: "Line\none",
		Snippet: []knowledge.Segment{{Text: "first\nsecond\r\n\tthird"}}}}

	res, err := newTools(f).SearchDocs(context.Background(), docstools.SearchInput{Query: "q"})
	if err != nil {
		t.Fatalf("SearchDocs error = %v", err)
	}

	if h := res.Hits[0]; h.Snippet != "first second third" || h.Section != "Line one" {
		t.Errorf("hit = %+v, want white space folded to single spaces", h)
	}
}

func TestSearchDocsKeepsJoiners(t *testing.T) {
	f := newFake()
	f.hits = []knowledge.Hit{{DocumentID: 1, Name: "a.md", Page: 1, Section: "👩\u200d💻",
		Snippet: []knowledge.Segment{{Text: "می\u200cخواهم"}}}}

	res, err := newTools(f).SearchDocs(context.Background(), docstools.SearchInput{Query: "q"})
	if err != nil {
		t.Fatalf("SearchDocs error = %v", err)
	}

	if h := res.Hits[0]; h.Section != "👩\u200d💻" || h.Snippet != "می\u200cخواهم" {
		t.Errorf("hit section %+q, snippet %+q; want the joiners kept", h.Section, h.Snippet)
	}
}

func TestSearchDocsPortFailure(t *testing.T) {
	f := newFake()
	f.errFind = errStore

	_, err := newTools(f).SearchDocs(context.Background(), docstools.SearchInput{Query: "q"})

	var ue *docstools.UserError
	if err == nil || errors.As(err, &ue) || !errors.Is(err, errStore) {
		t.Errorf("SearchDocs error = %v, want an internal error wrapping the fault", err)
	}
}
