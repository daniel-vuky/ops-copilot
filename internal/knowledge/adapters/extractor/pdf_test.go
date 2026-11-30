package extractor

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ledongthuc/pdf"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// writePDF returns a PDF file holding objs as objects 1..len(objs), with
// object 1 as the catalog, a computed cross-reference table and a trailer.
func writePDF(objs []string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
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
	orig := pdfPageText
	t.Cleanup(func() { pdfPageText = orig })
	pdfPageText = func(pdf.Page) (string, error) { panic("page text crashed") }

	code, stdout, stderr := runWith(bytes.NewReader(makePDF(pdfPageOne)), "pdf", "100000")
	checkRefused(t, code, stdout, stderr, "cannot be parsed")
}
