package docstools

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// ellipsis ends a cut section title or snippet.
const ellipsis = "…"

// oneLine returns s with every run of white space, line breaks included,
// replaced by one space and none at either end, and every other rune that
// is not graphic (controls, format characters such as U+200B, tags, private
// use) left out, so a title or a snippet takes one line of a result and
// each of its characters counts once against ResultMaxChars. The joiners
// U+200C and U+200D stay: they belong to the spelling of Persian and Indic
// words and to emoji sequences.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case r == '\u200c', r == '\u200d':
			return r
		case !unicode.IsGraphic(r):
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// cutChars returns s when it has at most n characters (runes); otherwise
// its first n-1 characters followed by "…", n characters in all.
func cutChars(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i, count := 0, 0
	for i = range s {
		if count == n-1 {
			break
		}
		count++
	}
	return s[:i] + ellipsis
}

// formatHits returns the text of a search_docs result (ADR 0014 decision
// 7): for each hit, its document, page, section when known, snippet, and
// the get_doc start. With HitSectionMax and HitSnippetMax, LimitMax hits
// with 255-byte names (ADR 0008 §6) stay within ResultMaxChars.
func formatHits(hits []SearchHit) string {
	if len(hits) == 0 {
		return textNoMatches
	}
	var b strings.Builder
	if len(hits) == 1 {
		b.WriteString("1 hit:\n")
	} else {
		fmt.Fprintf(&b, "%d hits:\n", len(hits))
	}
	for i, h := range hits {
		fmt.Fprintf(&b, "\n%d. doc %d: %s, page %d", i+1, h.Doc, h.Name, h.Page)
		if h.Section != "" {
			// Not %q: escaping would make a title longer than
			// HitSectionMax characters (ADR 0014 decision 7).
			fmt.Fprintf(&b, ", section \"%s\"", h.Section)
		}
		fmt.Fprintf(&b, "\n   %s\n   Read it: get_doc with doc %d, page %d, offset %d\n",
			h.Snippet, h.Doc, h.Page, h.Offset)
	}
	return b.String()
}

// partHeadMax bounds the characters of a get_doc Body other than the part
// text and the section lines: the document line (a name of at most 255
// bytes, ADR 0008 §6), the pages line, the next or end line, "Sections:"
// and the "more" line. TestGetDocManyPagesWithinLimit measures it.
const partHeadMax = 500

// A read holds at most knowledge.MaxPages parts, so a part's text is at
// most PartMax bytes plus MaxPages-1 line breaks between pages; with the
// header it stays within ResultMaxChars (ADR 0014 decision 7). The
// constant fails to compile if that stops holding.
const _ uint = ResultMaxChars - PartMax - (knowledge.MaxPages - 1) - partHeadMax

// formatPart returns the Body of a get_doc answer (ADR 0014 decision 7):
// the document, the pages and section titles the part covers, the start of
// the next part or the end, then the part's text, which is never cut. When
// the Body would pass ResultMaxChars characters, section titles are left
// out from the end of the list and a last line says how many. Titles are
// put on one line by oneLine, and a title that leaves empty is not listed
// or counted. It returns the titles kept, how many were left out, and the
// Body.
func formatPart(p DocPart) ([]string, int, string) {
	var head strings.Builder
	fmt.Fprintf(&head, "Document %d: %s\n", p.Doc, p.Name)
	switch n := len(p.Pages); {
	case n == 0:
		head.WriteString("No text after this position.\n")
	case n == 1 || p.Pages[0] == p.Pages[n-1]:
		fmt.Fprintf(&head, "Page %d\n", p.Pages[0])
	default:
		fmt.Fprintf(&head, "Pages %d to %d\n", p.Pages[0], p.Pages[n-1])
	}

	var tail strings.Builder
	if p.Next != nil {
		fmt.Fprintf(&tail, "More text follows: call get_doc with doc %d, page %d, offset %d.\n",
			p.Doc, p.Next.Page, p.Next.Offset)
	} else {
		tail.WriteString("End of document.\n")
	}
	tail.WriteString("\n")

	sections := make([]string, 0, len(p.Sections))
	for _, s := range p.Sections {
		if s = oneLine(s); s != "" {
			sections = append(sections, s)
		}
	}
	const sectionsHead = "Sections:\n"
	avail := ResultMaxChars - utf8.RuneCountInString(head.String()) - utf8.RuneCountInString(tail.String()) -
		utf8.RuneCountInString(p.Text) - utf8.RuneCountInString(sectionsHead)
	kept, more := fitSections(sections, avail)

	var b strings.Builder
	b.WriteString(head.String())
	if len(sections) > 0 {
		b.WriteString(sectionsHead)
		for _, s := range kept {
			b.WriteString("- " + s + "\n")
		}
		if more > 0 {
			b.WriteString(moreLine(more))
		}
	}
	b.WriteString(tail.String())
	b.WriteString(p.Text)
	return kept, more, b.String()
}

// fitSections returns the first titles of sections whose lines ("- title"
// and a line break) fit in avail characters, leaving room for the "more"
// line when not all fit, and how many were left out.
func fitSections(sections []string, avail int) ([]string, int) {
	total := 0
	for _, s := range sections {
		total += sectionChars(s)
	}
	if total <= avail {
		return sections, 0
	}
	avail -= utf8.RuneCountInString(moreLine(len(sections)))
	used, k := 0, 0
	for k < len(sections) && used+sectionChars(sections[k]) <= avail {
		used += sectionChars(sections[k])
		k++
	}
	return sections[:k], len(sections) - k
}

// sectionChars is the number of characters of a section title's line.
func sectionChars(s string) int { return utf8.RuneCountInString(s) + len("- \n") }

// moreLine is the last line of a shortened section list.
func moreLine(n int) string {
	if n == 1 {
		return "- and 1 more section\n"
	}
	return fmt.Sprintf("- and %d more sections\n", n)
}
