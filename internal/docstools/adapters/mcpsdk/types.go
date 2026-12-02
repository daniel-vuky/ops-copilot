package mcpsdk

import "github.com/daniel-vuky/ops-copilot/internal/docstools"

// The wire types of the two tools (ADR 0014 decision 7). The SDK derives
// each tool's input and output JSON Schema from them (mcp.AddTool): a field
// without omitempty is required, and no other property is accepted. They
// map to and from the docstools types, which carry no JSON tags.

// SearchIn is the input of search_docs.
type SearchIn struct {
	Query string `json:"query" jsonschema:"the words to search for; only the first 500 bytes are used"`
	Limit *int   `json:"limit,omitempty" jsonschema:"the most hits to return, 1 to 20; 10 when left out"`
}

// GetDocIn is the input of get_doc.
type GetDocIn struct {
	Doc    int64 `json:"doc" jsonschema:"the document's number, the N of doc N"`
	Page   *int  `json:"page,omitempty" jsonschema:"the page to start at, from a search hit or the previous part; the first page when left out"`
	Offset *int  `json:"offset,omitempty" jsonschema:"the byte offset in that page to start at, from a search hit or the previous part; 0 when left out"`
}

// SearchOut is the structured content of search_docs: the same hits as its
// text. The 32,000-character bound of ADR 0014 decision 7 covers the text
// content only: as JSON, the structured content of 20 hits whose names,
// sections and snippets are full of quotes is longer (about 48,000
// characters; TestResultSizeWorstCase pins it).
type SearchOut struct {
	Hits []HitOut `json:"hits"`
}

// HitOut is one search hit. Page and Offset are where it matched, to pass
// to get_doc.
type HitOut struct {
	Doc     int64  `json:"doc"`
	Name    string `json:"name"`
	Page    int    `json:"page"`
	Section string `json:"section,omitempty"`
	Snippet string `json:"snippet"`
	Offset  int    `json:"offset"`
}

// DocOut is the structured content of get_doc: the same data as its text,
// without the formatted text itself. It names the first and last page the
// part covers rather than every page, so a part of many short pages does not
// list them all; MoreSections counts the section titles the text left out
// to stay within docstools.ResultMaxChars. That bound (ADR 0014 decision 7)
// covers the text content only: as JSON, a part full of quotes and line
// breaks is longer (about 62,000 characters for a heading on every line;
// TestResultSizeWorstCase pins it).
type DocOut struct {
	Doc          int64      `json:"doc"`
	Name         string     `json:"name"`
	FirstPage    int        `json:"first_page,omitempty"`
	LastPage     int        `json:"last_page,omitempty"`
	Sections     []string   `json:"sections"`
	MoreSections int        `json:"more_sections,omitempty"`
	Text         string     `json:"text"`
	Next         *CursorOut `json:"next,omitempty"`
}

// CursorOut is the start of the next part, to pass to get_doc as page and
// offset.
type CursorOut struct {
	Page   int `json:"page"`
	Offset int `json:"offset"`
}

// searchInput maps the wire input to the docstools input.
func (in SearchIn) searchInput() docstools.SearchInput {
	return docstools.SearchInput{Query: in.Query, Limit: in.Limit}
}

// getDocInput maps the wire input to the docstools input.
func (in GetDocIn) getDocInput() docstools.GetDocInput {
	return docstools.GetDocInput{Doc: in.Doc, Page: in.Page, Offset: in.Offset}
}

// searchOut maps a docstools result to the structured content. Hits is
// never nil.
func searchOut(r docstools.SearchResult) SearchOut {
	hits := make([]HitOut, 0, len(r.Hits))
	for _, h := range r.Hits {
		hits = append(hits, HitOut{
			Doc: h.Doc, Name: h.Name, Page: h.Page,
			Section: h.Section, Snippet: h.Snippet, Offset: h.Offset,
		})
	}
	return SearchOut{Hits: hits}
}

// docOut maps a docstools part to the structured content, leaving out the
// formatted Body. Sections is never nil.
func docOut(p docstools.DocPart) DocOut {
	out := DocOut{
		Doc:          p.Doc,
		Name:         p.Name,
		Sections:     p.Sections,
		MoreSections: p.MoreSections,
		Text:         p.Text,
	}
	if out.Sections == nil {
		out.Sections = []string{}
	}
	if len(p.Pages) > 0 {
		out.FirstPage, out.LastPage = p.Pages[0], p.Pages[len(p.Pages)-1]
	}
	if p.Next != nil {
		out.Next = &CursorOut{Page: p.Next.Page, Offset: p.Next.Offset}
	}
	return out
}
