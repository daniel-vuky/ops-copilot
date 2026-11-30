package extractor

import (
	"fmt"

	"github.com/ledongthuc/pdf"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func init() {
	Register(string(knowledge.TypePDF), parsePDF)
}

// Bounds on the walk of a PDF page tree, so that a tree that contains
// itself or is padded with nodes fails instead of running on.
const (
	maxPageTreeDepth = 64
	maxPageTreeNodes = 4 * knowledge.MaxPages
)

// errPDF is the cause of a PDF that cannot be parsed.
var errPDF = fmt.Errorf("%w: malformed PDF", knowledge.ErrUnparseable)

// parsePDF returns one untitled page per PDF page, in page-tree order; a
// page with no text, such as a scanned one, is an empty page and keeps its
// number (ADR 0008 §4). A file whose header says PDF 2.x is read like a PDF
// 1.7 file. Each page's text is normalised by normalizePageText. The PDF
// library decompresses streams itself, so the child's output, time and
// memory limits bound it (ADR 0008 §5). A file the library cannot open
// cannot be parsed.
//
// A page whose text cannot be read, such as one with a damaged stream, is
// failed: it keeps the text read before the failure, or is empty. The file
// cannot be parsed when more than half of its pages failed, or when a page
// failed and no page has text (a failed page's partial text counts as text);
// so a one-page file whose only page fails cannot be parsed. Running out of
// text budget on any page fails the file as text too large. A panic in the
// library outside a page is recovered by Run as "cannot be parsed".
//
// A page's text is read by walkPage, which keeps word and line breaks by
// the position of each run of text. Known limitations:
//   - text inside Form XObjects is not read;
//   - text comes in content-stream order, not layout reading order, and
//     right-to-left text is not reordered;
//   - hyphenated words stay split, and /ActualText is not used;
//   - Identity-V and other-CMap Type0 fonts have unknown widths, and so has
//     a Type3 font whose /FontMatrix is not a plain scale (b = 0, a > 0):
//     their runs are joined by baseline alone;
//   - a Type3 font that scales its glyphs through the CTM (/FontMatrix
//     [1 0 0 1 0 0], Tf size 1) has an em, taken from Tf, far smaller than
//     its glyphs, so its word gaps may split words;
//   - a font with a /ToUnicode CMap decodes through it (Skia's Type3 fonts
//     for system fonts, CJK fallback and emoji included); a code the CMap
//     does not map reads through the font's WinAnsi, MacRoman or
//     /Differences encoding, or as U+FFFD for any other font, and a
//     control character other than tab, LF and CR reads as U+FFFD. A CMap
//     whose only entries map to U+0000 (a Skia subset whose glyphs have no
//     Unicode) maps nothing, and its codes read as that fallback too. The
//     library never reads a ToUnicode stream, since its reader has no
//     caps: a CMap past its caps or its page's (entries, or 256 ToUnicode
//     streams), or one with no usable mapping on a font with no /Encoding
//     or with /Identity-H, maps nothing, so all of that font's codes take
//     the fallback;
//   - letter-spacing of half an em or more splits a word into its letters;
//   - within one text object (BT … ET), two one-glyph words spaced by less
//     than half an em, with no space glyph between them (as in pdfTeX's
//     [(I)-333(a)] TJ), are joined; one-glyph runs of separate text
//     objects, such as Chrome's table cells, keep the normal word gap;
//   - a small line directly under a much larger heading may be joined to it
//     with a space: the baseline tolerance is half the larger em, by
//     design, so that a superscript placed by Td stays on its line;
//   - invisible text (Tr 3, such as an OCR layer) is kept on purpose;
//   - the library tokenises inline images (BI … ID … EI), so a stray
//     delimiter in their data fails that page;
//   - the streams of a /Contents array are read one at a time, so an
//     operator that needs operands from the end of the previous stream is
//     skipped and the old font or position stays (PDF 32000 §7.8.2 lets a
//     split fall between any two tokens); T* still runs, and " still shows
//     its string;
//   - for the same reason, a TJ array opened in one stream and closed in
//     the next is not shown, and a split inside a token fails the page (a
//     string) or loses the token (a name);
//   - an unmapped glyph reads as U+FFFD;
//   - a font's decoder is parsed again on every page that uses it, as
//     before, and its width data is now parsed on every page too;
//   - the font caps bound the entries read and kept, not the library's
//     cost of re-parsing an indirect object each time it is accessed;
//     that cost is bounded by the child's time and memory limits (ADR 0008
//     §5).
func parsePDF(data []byte, maxText int64) ([]Page, error) {
	r, err := pdf.NewReader(pdfReaderAt(data), int64(len(data)))
	if err != nil {
		return nil, errPDF
	}
	leaves, err := pdfLeaves(r)
	if err != nil {
		return nil, err
	}
	budget := &textBudget{left: maxText}
	pages := make([]Page, 0, len(leaves))
	failed, hasText := 0, false
	for _, leaf := range leaves {
		text, pageFailed, err := readPage(leaf, budget)
		if err != nil {
			return nil, err
		}
		if pageFailed {
			failed++
		}
		if text != "" {
			hasText = true
		}
		pages = append(pages, Page{Text: text})
	}
	if 2*failed > len(pages) || failed > 0 && !hasText {
		return nil, errPDF
	}
	return pages, nil
}

// pdfLeaves walks the page tree of r once and returns its pages in order.
// It returns knowledge.ErrTooManyPages as soon as it finds page
// knowledge.MaxPages+1. The library's own Reader.Page walks the tree from
// the root for every page, which is quadratic in the page count.
func pdfLeaves(r *pdf.Reader) ([]pdf.Page, error) {
	root := r.Trailer().Key("Root").Key("Pages")
	if root.Key("Type").Name() != "Pages" {
		return nil, errPDF
	}
	var (
		leaves []pdf.Page
		nodes  int
	)
	var walk func(node pdf.Value, depth int) error
	walk = func(node pdf.Value, depth int) error {
		if depth > maxPageTreeDepth {
			return errPDF
		}
		kids := node.Key("Kids")
		for i := range kids.Len() {
			nodes++
			if nodes > maxPageTreeNodes {
				return errPDF
			}
			kid := kids.Index(i)
			switch kid.Key("Type").Name() {
			case "Pages":
				if err := walk(kid, depth+1); err != nil {
					return err
				}
			case "Page":
				if len(leaves) == knowledge.MaxPages {
					return knowledge.ErrTooManyPages
				}
				leaves = append(leaves, pdf.Page{V: kid})
			}
		}
		return nil
	}
	if err := walk(root, 0); err != nil {
		return nil, err
	}
	return leaves, nil
}
