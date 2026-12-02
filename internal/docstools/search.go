package docstools

import (
	"context"
	"fmt"
	"strings"
)

// SearchInput is the input of search_docs (ADR 0014 decision 7).
type SearchInput struct {
	// Query is the person's words. It is passed to the library unchanged;
	// the library reads its first knowledge.MaxQueryBytes bytes (ADR 0010
	// §4).
	Query string
	// Limit is the most hits to return, 1 to LimitMax; nil (left out)
	// means LimitDefault. An explicit 0 is out of range, like any other
	// value outside 1 to LimitMax.
	Limit *int
}

// SearchHit is one hit of search_docs (ADR 0014 decision 7).
type SearchHit struct {
	// Doc is the document's number, the "doc N" of ADR 0008 §2.
	Doc int64
	// Name is the document's name.
	Name string
	// Page is the page where the hit's chunk starts (knowledge.Hit.Page),
	// to pass to get_doc as page (ADR 0010 §7).
	Page int
	// Section is the title of the hit's section, or "" when not known, on
	// one line and cut to HitSectionMax characters.
	Section string
	// Snippet is the hit's snippet on one line, cut to HitSnippetMax
	// characters.
	Snippet string
	// Offset is the byte offset in the page where the hit's chunk starts
	// (knowledge.Hit.Start), to pass to get_doc as offset (ADR 0010 §7).
	Offset int
}

// SearchResult is the answer of search_docs: the hits and the same data as
// plain text within ResultMaxChars characters (ADR 0014 decision 7).
type SearchResult struct {
	// Hits is never nil.
	Hits []SearchHit
	Text string
}

// SearchDocs runs search_docs (ADR 0014 decision 7). An empty or blank
// query, or a limit given outside 1 to LimitMax (0 included), is a
// *UserError; a library fault is an internal error.
func (t *Tools) SearchDocs(ctx context.Context, in SearchInput) (SearchResult, error) {
	if strings.TrimSpace(in.Query) == "" {
		return SearchResult{}, &UserError{Text: textEmptyQuery}
	}
	limit := LimitDefault
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 || limit > LimitMax {
		return SearchResult{}, &UserError{Text: textBadLimit}
	}
	found, err := t.docs.Search(ctx, in.Query)
	if err != nil {
		return SearchResult{}, fmt.Errorf("docstools: search_docs: %w", err)
	}
	found = found[:min(len(found), limit)]

	hits := make([]SearchHit, 0, len(found))
	for _, h := range found {
		var snippet strings.Builder
		for _, s := range h.Snippet {
			snippet.WriteString(s.Text)
		}
		hits = append(hits, SearchHit{
			Doc:     h.DocumentID,
			Name:    h.Name,
			Page:    h.Page,
			Section: cutChars(oneLine(h.Section), HitSectionMax),
			Snippet: cutChars(oneLine(snippet.String()), HitSnippetMax),
			Offset:  h.Start,
		})
	}
	return SearchResult{Hits: hits, Text: formatHits(hits)}, nil
}
