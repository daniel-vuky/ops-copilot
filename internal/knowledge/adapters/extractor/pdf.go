package extractor

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/ledongthuc/pdf"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func init() {
	Register(string(knowledge.TypePDF), parsePDF)
}

// pdfPageText returns the plain text of one PDF page. It is a variable so
// that a test can make it panic.
var pdfPageText = func(p pdf.Page) (string, error) {
	return p.GetPlainText(nil)
}

// Bounds on the walk of a PDF page tree, so that a tree that contains
// itself or is padded with nodes fails instead of running on.
const (
	maxPageTreeDepth = 64
	maxPageTreeNodes = 4 * knowledge.MaxPages
)

// errPDF is the cause of a PDF that cannot be parsed.
var errPDF = fmt.Errorf("%w: malformed PDF", knowledge.ErrUnparseable)

// parsePDF returns one untitled page per PDF page, in page-tree order, with
// the page's plain text trimmed of surrounding white space; a page with no
// text, such as a scanned one, is an empty page (ADR 0008 §4). The PDF
// library decompresses streams itself, so the child's output, time and
// memory limits bound it (ADR 0008 §5). A file the library cannot read, or
// a page whose text it cannot read, cannot be parsed; a panic in the
// library is recovered by Run as "cannot be parsed".
func parsePDF(data []byte, maxText int64) ([]Page, error) {
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errPDF
	}
	leaves, err := pdfLeaves(r)
	if err != nil {
		return nil, err
	}
	budget := &textBudget{left: maxText}
	pages := make([]Page, 0, len(leaves))
	for _, leaf := range leaves {
		text, err := pdfPageText(leaf)
		if err != nil {
			return nil, errPDF
		}
		text = strings.TrimSpace(text)
		if err := budget.take(len(text)); err != nil {
			return nil, err
		}
		pages = append(pages, Page{Text: text})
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
