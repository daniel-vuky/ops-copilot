package extractor

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/ledongthuc/pdf"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// writePDF returns a PDF 1.4 file holding objs as objects 1..len(objs),
// with object 1 as the catalog, a computed cross-reference table and a
// trailer.
func writePDF(objs []string) []byte {
	return writePDFVersion("1.4", objs)
}

// writePDFVersion is writePDF with a header line of "%PDF-" followed by
// version and a line feed.
func writePDFVersion(version string, objs []string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-" + version + "\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, len(objs))
	for i, body := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

// pdfStream returns a stream object with dict entries and data.
func pdfStream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

// zlibStream returns a stream object holding data compressed with zlib and
// marked /FlateDecode.
func zlibStream(data string) string {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	_, _ = zw.Write([]byte(data)) // writes to a bytes.Buffer do not fail
	_ = zw.Close()
	return pdfStream("/Filter /FlateDecode", buf.String())
}

// Content streams for the PDF fixtures. The octal \351 is é in
// WinAnsiEncoding.
const (
	pdfPageOne   = `BT /F1 12 Tf 72 720 Td (Hello) Tj T* (page one) Tj ET`
	pdfPageTwo   = `BT /F1 12 Tf 72 720 Td (Caf\351 menu) Tj ET`
	pdfImageOnly = `q 100 0 0 100 72 600 cm /Im1 Do Q`
)

// makePDF returns a PDF with one page per content stream. Every page uses a
// Helvetica font with /WinAnsiEncoding and can draw a 1x1 image.
func makePDF(contents ...string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"", // the page tree, filled in below
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		pdfStream("/Type /XObject /Subtype /Image /Width 1 /Height 1 /ColorSpace /DeviceGray /BitsPerComponent 8", "\x80"),
	}
	kids := make([]string, 0, len(contents))
	for _, c := range contents {
		page := len(objs) + 1
		kids = append(kids, fmt.Sprintf("%d 0 R", page))
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] "+
				"/Resources << /Font << /F1 3 0 R >> /XObject << /Im1 4 0 R >> >> /Contents %d 0 R >>", page+1),
			pdfStream("", c),
		)
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(contents))
	return writePDF(objs)
}

// makeEmptyPagesPDF returns a PDF with n pages that have no content.
func makeEmptyPagesPDF(n int) []byte {
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", ""}
	kids := make([]string, 0, n)
	for range n {
		kids = append(kids, fmt.Sprintf("%d 0 R", len(objs)+1))
		objs = append(objs, "<< /Type /Page /Parent 2 0 R >>")
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)
	return writePDF(objs)
}

func TestParsePDF(t *testing.T) {
	tests := []struct {
		name string
		data []byte
		want []Page
	}{
		{
			name: "two text pages with WinAnsiEncoding",
			data: makePDF(pdfPageOne, pdfPageTwo),
			want: []Page{{Text: "Hello\npage one"}, {Text: "Café menu"}},
		},
		{
			name: "an image-only page gives no text",
			data: makePDF(pdfPageOne, pdfImageOnly, pdfPageTwo),
			want: []Page{{Text: "Hello\npage one"}, {Text: ""}, {Text: "Café menu"}},
		},
		{
			name: "pages in a nested page tree keep their order",
			data: writePDF([]string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R 6 0 R] /Count 2 >>",
				"<< /Type /Pages /Parent 2 0 R /Kids [4 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 3 0 R /Contents 5 0 R >>",
				pdfStream("", `BT (inner) Tj ET`),
				"<< /Type /Page /Parent 2 0 R /Contents 7 0 R >>",
				pdfStream("", `BT (outer) Tj ET`),
			}),
			want: []Page{{Text: "inner"}, {Text: "outer"}},
		},
		{
			name: "a content stream compressed with FlateDecode",
			data: writePDF([]string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
				zlibStream(`BT /F1 12 Tf 72 720 Td (Compressed caf\351) Tj ET`),
				"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
			}),
			want: []Page{{Text: "Compressed café"}},
		},
		{
			name: "no pages",
			data: makeEmptyPagesPDF(0),
			want: []Page{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pages, err := parsePDF(tt.data, 100000)
			if err != nil {
				t.Fatalf("parsePDF() error = %v", err)
			}
			if !reflect.DeepEqual(pages, tt.want) {
				t.Errorf("parsePDF() = %q, want %q", pages, tt.want)
			}
		})
	}
}

func TestParsePDFPageLimit(t *testing.T) {
	pages, err := parsePDF(makeEmptyPagesPDF(knowledge.MaxPages), 1<<20)
	if err != nil {
		t.Fatalf("parsePDF(%d pages) error = %v", knowledge.MaxPages, err)
	}
	if len(pages) != knowledge.MaxPages {
		t.Errorf("parsePDF(%d pages) gave %d pages", knowledge.MaxPages, len(pages))
	}

	_, err = parsePDF(makeEmptyPagesPDF(knowledge.MaxPages+1), 1<<20)
	if !errors.Is(err, knowledge.ErrTooManyPages) {
		t.Errorf("parsePDF(%d pages) error = %v, want ErrTooManyPages", knowledge.MaxPages+1, err)
	}
}

func TestParsePDFRefused(t *testing.T) {
	valid := makePDF(pdfPageOne)
	tests := []struct {
		name string
		data []byte
		max  int64
		want error
	}{
		{name: "empty input", data: nil, want: knowledge.ErrUnparseable},
		{name: "garbage", data: []byte(strings.Repeat("not a PDF at all ", 20)), want: knowledge.ErrUnparseable},
		{name: "truncated", data: valid[:len(valid)/2], want: knowledge.ErrUnparseable},
		{
			name: "a page tree that contains itself",
			data: writePDF([]string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [2 0 R 2 0 R] /Count 1 >>",
			}),
			want: knowledge.ErrUnparseable,
		},
		{
			name: "no page tree",
			data: writePDF([]string{"<< /Type /Catalog >>"}),
			want: knowledge.ErrUnparseable,
		},
		{
			name: "text over the limit",
			data: makePDF(`BT (` + strings.Repeat("x", 101) + `) Tj ET`),
			max:  100,
			want: knowledge.ErrTextTooLarge,
		},
		{
			name: "text over the limit across pages",
			data: makePDF(`BT (`+strings.Repeat("x", 60)+`) Tj ET`, `BT (`+strings.Repeat("y", 60)+`) Tj ET`),
			max:  100,
			want: knowledge.ErrTextTooLarge,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			maxText := tt.max
			if maxText == 0 {
				maxText = 100000
			}
			pages, err := parsePDF(tt.data, maxText)
			if !errors.Is(err, tt.want) {
				t.Errorf("parsePDF() = %q, %v, want error %v", pages, err, tt.want)
			}
		})
	}
}

func TestRunPDF(t *testing.T) {
	code, stdout, stderr := runWith(bytes.NewReader(makePDF(pdfPageOne, pdfImageOnly)), "pdf", "100000")
	if code != 0 {
		t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
	}
	want := `{"pages":[{"title":"","text":"Hello\npage one"},{"title":"","text":""}]}` + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	for _, data := range [][]byte{nil, []byte("%PDF-1.4\ngarbage")} {
		code, stdout, stderr = runWith(bytes.NewReader(data), "pdf", "100000")
		checkRefused(t, code, stdout, stderr, "cannot be parsed")
	}
}

func TestRunPDFPanic(t *testing.T) {
	// The only page fails, so the page rule refuses the file.
	stubPageWalk(t, func(pdf.Page, *pageWriter) { panic("page walk crashed") })

	code, stdout, stderr := runWith(bytes.NewReader(makePDF(pdfPageOne)), "pdf", "100000")
	checkRefused(t, code, stdout, stderr, "cannot be parsed")
}

// stubPageWalk replaces pdfPageWalk with walk for the rest of the test.
func stubPageWalk(t *testing.T, walk func(pdf.Page, *pageWriter)) {
	t.Helper()
	orig := pdfPageWalk
	t.Cleanup(func() { pdfPageWalk = orig })
	pdfPageWalk = walk
}

// failingWalk writes the trimmed plain text of p, except that text
// "FAIL:xyz" writes xyz (nothing when it is empty) and then panics, like a
// page whose stream breaks after some of its text.
func failingWalk(p pdf.Page, w *pageWriter) {
	text, err := p.GetPlainText(nil)
	if err != nil {
		panic(err)
	}
	text = strings.TrimSpace(text)
	if rest, ok := strings.CutPrefix(text, "FAIL:"); ok {
		if rest != "" {
			w.write(rest)
		}
		panic("page walk failed")
	}
	w.write(text)
}

// pdfPages returns the pages of the PDF in data, in page-tree order.
func pdfPages(t *testing.T, data []byte) []pdf.Page {
	t.Helper()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("pdf.NewReader() error = %v", err)
	}
	pages, err := pdfLeaves(r)
	if err != nil {
		t.Fatalf("pdfLeaves() error = %v", err)
	}
	return pages
}

func TestPDFHeader(t *testing.T) {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
		pdfStream("", pdfPageOne),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
	}

	t.Run("PDF 2.0 is read", func(t *testing.T) {
		data := writePDFVersion("2.0", objs)
		orig := bytes.Clone(data)
		pages, err := parsePDF(data, 100000)
		if err != nil {
			t.Fatalf("parsePDF() error = %v", err)
		}
		if want := []Page{{Text: "Hello\npage one"}}; !reflect.DeepEqual(pages, want) {
			t.Errorf("parsePDF() = %q, want %q", pages, want)
		}
		if !bytes.Equal(data, orig) {
			t.Error("parsePDF() changed its input")
		}
	})

	for _, version := range []string{
		"3.0",
		"2.x",
		"2.0 ", // byte 8 is a space, not CR or LF
	} {
		t.Run("refused "+version, func(t *testing.T) {
			pages, err := parsePDF(writePDFVersion(version, objs), 100000)
			if !errors.Is(err, knowledge.ErrUnparseable) {
				t.Errorf("parsePDF() = %q, %v, want error %v", pages, err, knowledge.ErrUnparseable)
			}
		})
	}
}

func TestPDFReaderAtOverlay(t *testing.T) {
	body := strings.Repeat("abcdefghij", 20)
	tests := []struct {
		name string
		data string
		off  int64
		size int
		want string
	}{
		{name: "PDF 2.0 at 0", data: "%PDF-2.0\n" + body, off: 0, size: 10, want: "%PDF-1.7\na"},
		{name: "PDF 2.0 at 3", data: "%PDF-2.0\n" + body, off: 3, size: 10, want: "F-1.7\nabcd"},
		{name: "PDF 2.9 at 0", data: "%PDF-2.9\n" + body, off: 0, size: 10, want: "%PDF-1.7\na"},
		{name: "PDF 2.0 at 8", data: "%PDF-2.0\n" + body, off: 8, size: 4, want: "\nabc"},
		{name: "PDF 2.0 at 100", data: "%PDF-2.0\n" + body, off: 100, size: 10, want: ("%PDF-2.0\n" + body)[100:110]},
		{name: "PDF 1.4 at 0", data: "%PDF-1.4\n" + body, off: 0, size: 10, want: "%PDF-1.4\na"},
		{name: "PDF 2.x at 0", data: "%PDF-2.x\n" + body, off: 0, size: 10, want: "%PDF-2.x\na"},
		{name: "short PDF 2.", data: "%PDF-2.", off: 0, size: 7, want: "%PDF-2."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := []byte(tt.data)
			got := make([]byte, tt.size)
			n, err := pdfReaderAt(data).ReadAt(got, tt.off)
			if err != nil || n != tt.size {
				t.Fatalf("ReadAt() = %d, %v, want %d, nil", n, err, tt.size)
			}
			if string(got) != tt.want {
				t.Errorf("ReadAt() read %q, want %q", got, tt.want)
			}
			if string(data) != tt.data {
				t.Errorf("ReadAt() changed the data to %q", data)
			}
		})
	}

	t.Run("past the end", func(t *testing.T) {
		data := []byte("%PDF-2.0\n" + body)
		got := make([]byte, 10)
		n, err := pdfReaderAt(data).ReadAt(got, int64(len(data))-4)
		if n != 4 || !errors.Is(err, io.EOF) || string(got[:n]) != body[len(body)-4:] {
			t.Errorf("ReadAt() = %d, %v, %q, want 4, EOF, %q", n, err, got[:n], body[len(body)-4:])
		}
	})
}

func TestParsePDFPageOutcome(t *testing.T) {
	tests := []struct {
		name    string
		data    []byte
		max     int64
		want    []Page
		wantErr error
	}{
		{
			name: "a page failing after some text between two good pages keeps that text",
			data: makePDF(`BT (a) Tj ET`, `BT (FAIL:part) Tj ET`, `BT (c) Tj ET`),
			want: []Page{{Text: "a"}, {Text: "part"}, {Text: "c"}},
		},
		{
			name:    "two failed pages of three",
			data:    makePDF(`BT (a) Tj ET`, `BT (FAIL:b) Tj ET`, `BT (FAIL:c) Tj ET`),
			wantErr: knowledge.ErrUnparseable,
		},
		{
			name:    "the only page fails after some text",
			data:    makePDF(`BT (FAIL:part) Tj ET`),
			wantErr: knowledge.ErrUnparseable,
		},
		{
			name: "one failed page of two is exactly half",
			data: makePDF(`BT (a) Tj ET`, `BT (FAIL:) Tj ET`),
			want: []Page{{Text: "a"}, {Text: ""}},
		},
		{
			name: "a failed page's partial text counts as text",
			data: makePDF(`BT (FAIL:part) Tj ET`, pdfImageOnly, pdfImageOnly),
			want: []Page{{Text: "part"}, {Text: ""}, {Text: ""}},
		},
		{
			name:    "a failed page with no text among image-only pages",
			data:    makePDF(`BT (FAIL:) Tj ET`, pdfImageOnly, pdfImageOnly),
			wantErr: knowledge.ErrUnparseable,
		},
		{
			name:    "a failed page then a page past the text limit",
			data:    makePDF(`BT (FAIL:a) Tj ET`, `BT (`+strings.Repeat("y", 101)+`) Tj ET`),
			max:     100,
			wantErr: knowledge.ErrTextTooLarge,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubPageWalk(t, failingWalk)
			maxText := tt.max
			if maxText == 0 {
				maxText = 100000
			}
			pages, err := parsePDF(tt.data, maxText)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("parsePDF() = %q, %v, want error %v", pages, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePDF() error = %v", err)
			}
			if !reflect.DeepEqual(pages, tt.want) {
				t.Errorf("parsePDF() = %q, want %q", pages, tt.want)
			}
		})
	}
}

// TestParsePDFUnreadableContents checks that a /Contents reference the
// library cannot load fails only its own page: its object header is broken,
// so resolving it panics in the library.
func TestParsePDFUnreadableContents(t *testing.T) {
	data := makePDF(`BT (a) Tj ET`, `BT (b) Tj ET`, `BT (c) Tj ET`)
	// Object 8 is the second page's content stream (see makePDF).
	data = bytes.Replace(data, []byte("\n8 0 obj\n"), []byte("\n8 0 xbj\n"), 1)
	pages, err := parsePDF(data, 100000)
	if err != nil {
		t.Fatalf("parsePDF() error = %v", err)
	}
	if want := []Page{{Text: "a"}, {Text: ""}, {Text: "c"}}; !reflect.DeepEqual(pages, want) {
		t.Errorf("parsePDF() = %q, want %q", pages, want)
	}
}

func TestReadPageBudget(t *testing.T) {
	page := pdfPages(t, makePDF(`BT (x) Tj ET`))[0]

	t.Run("text past the budget mid-walk", func(t *testing.T) {
		writes := 0
		stubPageWalk(t, func(_ pdf.Page, w *pageWriter) {
			for range 3 {
				w.write("aaaaa")
				writes++
			}
		})
		text, failed, err := readPage(page, &textBudget{left: 12})
		if !errors.Is(err, knowledge.ErrTextTooLarge) {
			t.Errorf("readPage() = %q, %v, %v, want error %v", text, failed, err, knowledge.ErrTextTooLarge)
		}
		if writes != 2 {
			t.Errorf("the walk went on after the budget ran out: %d writes, want 2", writes)
		}
	})

	t.Run("raw text past the budget within one page", func(t *testing.T) {
		// The charge during the walk is an upper bound: white space that
		// normalisation would remove still counts until the page ends.
		stubPageWalk(t, func(_ pdf.Page, w *pageWriter) { w.write("x" + strings.Repeat(" ", 30)) })
		text, failed, err := readPage(page, &textBudget{left: 10})
		if !errors.Is(err, knowledge.ErrTextTooLarge) {
			t.Errorf("readPage() = %q, %v, %v, want error %v", text, failed, err, knowledge.ErrTextTooLarge)
		}
	})

	t.Run("pages settle to their normalised length", func(t *testing.T) {
		raw := []string{
			"0123456789  \n\n\n\n  ", // 18 bytes, 10 once normalised
			"abcdefghij ",            // 11 bytes: fits only once page 1 is settled
		}
		want := []string{"0123456789", "abcdefghij"}
		calls := 0
		stubPageWalk(t, func(_ pdf.Page, w *pageWriter) {
			w.write(raw[calls])
			calls++
		})
		budget := &textBudget{left: 22}
		for i := range raw {
			text, failed, err := readPage(page, budget)
			if err != nil || failed || text != want[i] {
				t.Fatalf("readPage(page %d) = %q, %v, %v, want %q, false, nil", i+1, text, failed, err, want[i])
			}
		}
		if wantLeft := int64(22 - 10 - 10); budget.left != wantLeft {
			t.Errorf("budget left = %d, want %d", budget.left, wantLeft)
		}
	})
}

func TestNormalizePageText(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{in: "a  \t\nb\n\n\n\nc \n", want: "a\nb\n\nc"},
		{in: "", want: ""},
		{in: " \n\t\n", want: ""},
		{in: "\n\n  a\t", want: "a"},
		{in: "a\n  b", want: "a\n  b"},
		{in: "a\n \t \n\t\nb", want: "a\n\nb"},
		{in: "a\tb", want: "a\tb"},
		{in: "a\u00a0 \nb", want: "a\u00a0\nb"},
		{in: "a \r\n\r\n \t\r\n\r\nb\r", want: "a\n\nb"},
		{in: "a\rb\r\n", want: "a\rb"},
	}
	for _, tt := range tests {
		if got := normalizePageText(tt.in); got != tt.want {
			t.Errorf("normalizePageText(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestParsePDFNoContents(t *testing.T) {
	mixed := writePDF([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 5 0 R 6 0 R 7 0 R] /Count 4 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		pdfStream("", `BT (a) Tj ET`),
		"<< /Type /Page /Parent 2 0 R >>",
		"<< /Type /Page /Parent 2 0 R /Contents null >>",
		"<< /Type /Page /Parent 2 0 R /Contents 8 0 R >>",
		pdfStream("", `BT (d) Tj ET`),
	})
	tests := []struct {
		name string
		data []byte
		want []Page
	}{
		{
			name: "pages without contents among text pages",
			data: mixed,
			want: []Page{{Text: "a"}, {Text: ""}, {Text: ""}, {Text: "d"}},
		},
		{
			name: "no page has contents",
			data: makeEmptyPagesPDF(3),
			want: []Page{{Text: ""}, {Text: ""}, {Text: ""}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pages, err := parsePDF(tt.data, 100000)
			if err != nil {
				t.Fatalf("parsePDF() error = %v", err)
			}
			if !reflect.DeepEqual(pages, tt.want) {
				t.Errorf("parsePDF() = %q, want %q", pages, tt.want)
			}
		})
		t.Run(tt.name+", not walked", func(t *testing.T) {
			// readPage recovers panics, so the stub reports a walk of a
			// page without contents through t.Error instead.
			stubPageWalk(t, func(p pdf.Page, w *pageWriter) {
				if p.V.Key("Contents").IsNull() {
					t.Error("walked a page without contents")
				}
				failingWalk(p, w)
			})
			pages, err := parsePDF(tt.data, 100000)
			if err != nil {
				t.Fatalf("parsePDF() error = %v", err)
			}
			if !reflect.DeepEqual(pages, tt.want) {
				t.Errorf("parsePDF() = %q, want %q", pages, tt.want)
			}
		})
	}
}
