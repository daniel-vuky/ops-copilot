package extractor

import (
	"bytes"
	"io"
	"strings"

	"github.com/ledongthuc/pdf"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// budgetSpent is the type of errBudget.
type budgetSpent struct{}

// errBudget is the value a pageWriter panics with when the text budget is
// overspent. readPage recovers it and returns knowledge.ErrTextTooLarge, so
// the text limit fails the file instead of the page.
var errBudget = budgetSpent{}

// pageWriter collects the text of one PDF page and charges every write to
// the text budget.
type pageWriter struct {
	b      strings.Builder
	budget *textBudget
}

// write appends s to the page text. It panics with errBudget once the
// budget is overspent, which stops the walk of the page.
func (w *pageWriter) write(s string) {
	if w.budget.take(len(s)) != nil {
		panic(errBudget)
	}
	w.b.WriteString(s)
}

// pdfPageWalk writes the text of page p to w. A panic fails the page and
// keeps what was written before it. It is a variable so that a test can make
// it fail.
var pdfPageWalk = func(p pdf.Page, w *pageWriter) {
	text, err := p.GetPlainText(nil)
	if err != nil {
		panic(err)
	}
	w.write(text)
}

// readPage returns the normalised text of page p and whether its walk
// failed. A page with no /Contents is empty and not failed. A panic during
// the walk fails the page and keeps the text written before it; the
// recovered value is dropped, since library panics quote file bytes. Running
// out of budget returns knowledge.ErrTextTooLarge. The walk charges budget
// for the raw text, an upper bound; the page then settles it to the length
// of the normalised text, so white space that is not kept is not counted.
func readPage(p pdf.Page, budget *textBudget) (text string, failed bool, err error) {
	left := budget.left
	w := &pageWriter{budget: budget}
	func() {
		defer func() {
			if r := recover(); r != nil {
				if r == errBudget {
					err = knowledge.ErrTextTooLarge
					return
				}
				failed = true
			}
		}()
		if p.V.Key("Contents").IsNull() {
			return
		}
		pdfPageWalk(p, w)
	}()
	if err != nil {
		return "", false, err
	}
	text = normalizePageText(w.b.String())
	budget.left = left - int64(len(text))
	return text, failed, nil
}

// normalizePageText right-trims spaces, tabs and carriage returns from each
// line of s, so a line holding only those is empty, collapses runs of empty
// lines to one empty line and trims white space around the whole text. The
// result is a copy that does not keep s or a larger buffer alive.
func normalizePageText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	first, prevEmpty := true, false
	for rest, more := s, true; more; {
		var line string
		line, rest, more = strings.Cut(rest, "\n")
		line = strings.TrimRight(line, " \t\r")
		if line == "" && prevEmpty {
			continue
		}
		prevEmpty = line == ""
		if !first {
			b.WriteByte('\n')
		}
		first = false
		b.WriteString(line)
	}
	return strings.Clone(strings.TrimSpace(b.String()))
}

// pdf17Header is the header the PDF library is shown for a PDF 2.x file.
const pdf17Header = "%PDF-1.7"

// pdfReaderAt returns a reader of data for the PDF library. The library
// only opens files whose header is "%PDF-1.0" to "%PDF-1.7", so for a file
// that starts with "%PDF-2." and a digit the reader serves "%PDF-1.7" over
// bytes 0 to 7 and data for the rest. data itself is not changed; byte 8
// must still be CR or LF, as the library requires.
func pdfReaderAt(data []byte) io.ReaderAt {
	r := bytes.NewReader(data)
	if len(data) < len(pdf17Header) || !bytes.HasPrefix(data, []byte("%PDF-2.")) ||
		data[7] < '0' || data[7] > '9' {
		return r
	}
	return headerOverlay{r: r}
}

// headerOverlay reads the underlying reader with pdf17Header in place of
// its first bytes.
type headerOverlay struct{ r *bytes.Reader }

// ReadAt implements io.ReaderAt.
func (h headerOverlay) ReadAt(p []byte, off int64) (int, error) {
	n, err := h.r.ReadAt(p, off)
	if off >= 0 && off < int64(len(pdf17Header)) {
		copy(p[:n], pdf17Header[off:])
	}
	return n, err
}
