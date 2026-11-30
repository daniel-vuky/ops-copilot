package extractor

import (
	"archive/zip"
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// zipEntry is one file of a generated zip archive.
type zipEntry struct {
	name string
	body string
}

// makeZip returns a zip archive holding entries, deflated, in order.
func makeZip(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatalf("zip Create(%q): %v", e.name, err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatalf("zip Write(%q): %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip Close: %v", err)
	}
	return buf.Bytes()
}

// docxBody wraps body in a transitional WordprocessingML document element.
func docxBody(body string) string {
	return docxBodyNS("http://schemas.openxmlformats.org/wordprocessingml/2006/main", body)
}

// docxBodyNS wraps body in a w:document element whose w: prefix is ns.
func docxBodyNS(ns, body string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:document xmlns:w="` + ns + `">` +
		`<w:body>` + body + `</w:body></w:document>`
}

// makeDOCX returns a minimal DOCX whose word/document.xml is documentXML.
func makeDOCX(t *testing.T, documentXML string) []byte {
	t.Helper()
	return makeZip(t,
		zipEntry{name: "[Content_Types].xml", body: `<Types/>`},
		zipEntry{name: "word/document.xml", body: documentXML},
	)
}

func TestParseDOCX(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "paragraphs become lines",
			body: `<w:p><w:r><w:t>First line</w:t></w:r></w:p>` +
				`<w:p><w:r><w:t xml:space="preserve">Second </w:t></w:r><w:r><w:t>line</w:t></w:r></w:p>`,
			want: "First line\nSecond line",
		},
		{
			name: "tabs and breaks",
			body: `<w:p><w:r><w:t>Name</w:t><w:tab/><w:t>Value</w:t><w:br/><w:t>Next &amp; last</w:t></w:r></w:p>`,
			want: "Name\tValue\nNext & last",
		},
		{
			name: "tab stops in paragraph properties are not text",
			body: `<w:p><w:pPr><w:tabs><w:tab w:val="left" w:pos="720"/></w:tabs></w:pPr>` +
				`<w:r><w:t>Indented</w:t></w:r></w:p>`,
			want: "Indented",
		},
		{
			name: "empty paragraphs keep their lines",
			body: `<w:p><w:r><w:t>Top</w:t></w:r></w:p><w:p/><w:p><w:r><w:t>Bottom</w:t></w:r></w:p>`,
			want: "Top\n\nBottom",
		},
		{
			name: "table cells are paragraphs",
			body: `<w:tbl><w:tr><w:tc><w:p><w:r><w:t>A1</w:t></w:r></w:p></w:tc>` +
				`<w:tc><w:p><w:r><w:t>B1</w:t></w:r></w:p></w:tc></w:tr></w:tbl>`,
			want: "A1\nB1",
		},
		{
			name: "no paragraphs gives one empty page",
			body: ``,
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pages, err := parseDOCX(makeDOCX(t, docxBody(tt.body)), 1000)
			if err != nil {
				t.Fatalf("parseDOCX() error = %v", err)
			}
			want := []Page{{Text: tt.want}}
			if !reflect.DeepEqual(pages, want) {
				t.Errorf("parseDOCX() = %q, want %q", pages, want)
			}
		})
	}
}

func TestParseDOCXStrictNamespace(t *testing.T) {
	body := `<w:p><w:r><w:t>Strict</w:t><w:tab/><w:t>text</w:t></w:r></w:p><w:p><w:r><w:t>two</w:t></w:r></w:p>`
	data := makeDOCX(t, docxBodyNS("http://purl.oclc.org/ooxml/wordprocessingml/main", body))
	pages, err := parseDOCX(data, 1000)
	if err != nil {
		t.Fatalf("parseDOCX() error = %v", err)
	}
	if want := []Page{{Text: "Strict\ttext\ntwo"}}; !reflect.DeepEqual(pages, want) {
		t.Errorf("parseDOCX() = %q, want %q", pages, want)
	}
}

func TestParseDOCXDecompressionBound(t *testing.T) {
	const maxText = 1000
	doc := func(size int) string {
		// Pad with a comment in the body so only the size changes.
		const para = `<w:p><w:r><w:t>small</w:t></w:r></w:p>`
		pad := size - len(docxBody(para+"<!---->"))
		return docxBody(para + "<!--" + strings.Repeat(" ", pad) + "-->")
	}

	t.Run("an entry of exactly four times the limit is read", func(t *testing.T) {
		xml := doc(4 * maxText)
		if len(xml) != 4*maxText {
			t.Fatalf("fixture is %d bytes, want %d", len(xml), 4*maxText)
		}
		pages, err := parseDOCX(makeDOCX(t, xml), maxText)
		if err != nil {
			t.Fatalf("parseDOCX() error = %v", err)
		}
		if want := []Page{{Text: "small"}}; !reflect.DeepEqual(pages, want) {
			t.Errorf("parseDOCX() = %q, want %q", pages, want)
		}
	})

	t.Run("one byte more is text too large", func(t *testing.T) {
		data := makeDOCX(t, doc(4*maxText+1))
		if len(data) > maxText {
			t.Fatalf("fixture is %d bytes, want at most %d", len(data), maxText)
		}
		_, err := parseDOCX(data, maxText)
		if !errors.Is(err, knowledge.ErrTextTooLarge) {
			t.Errorf("parseDOCX() error = %v, want ErrTextTooLarge", err)
		}
	})

	t.Run("an entry far past the bound is text too large", func(t *testing.T) {
		data := makeDOCX(t, doc(1<<20))
		_, err := parseDOCX(data, maxText)
		if !errors.Is(err, knowledge.ErrTextTooLarge) {
			t.Errorf("parseDOCX() error = %v, want ErrTextTooLarge", err)
		}
	})
}

func TestParseDOCXRefused(t *testing.T) {
	tests := []struct {
		name string
		data func(t *testing.T) []byte
		max  int64
		want error
	}{
		{
			name: "empty input",
			data: func(*testing.T) []byte { return nil },
			want: knowledge.ErrUnparseable,
		},
		{
			name: "garbage",
			data: func(*testing.T) []byte { return []byte("this is not a zip archive") },
			want: knowledge.ErrUnparseable,
		},
		{
			name: "missing word/document.xml",
			data: func(t *testing.T) []byte {
				return makeZip(t, zipEntry{name: "word/styles.xml", body: "<w:styles/>"})
			},
			want: knowledge.ErrUnparseable,
		},
		{
			name: "malformed XML",
			data: func(t *testing.T) []byte {
				return makeDOCX(t, `<w:document xmlns:w="x"><w:body><w:p>`)
			},
			want: knowledge.ErrUnparseable,
		},
		{
			name: "root in another namespace",
			data: func(t *testing.T) []byte {
				return makeDOCX(t, docxBodyNS("urn:example:not-word", `<w:p><w:r><w:t>x</w:t></w:r></w:p>`))
			},
			want: knowledge.ErrUnparseable,
		},
		{
			name: "root that is not a document",
			data: func(t *testing.T) []byte {
				return makeDOCX(t, `<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"/>`)
			},
			want: knowledge.ErrUnparseable,
		},
		{
			name: "root without a namespace",
			data: func(t *testing.T) []byte { return makeDOCX(t, `<document><p><r><t>x</t></r></p></document>`) },
			want: knowledge.ErrUnparseable,
		},
		{
			name: "one text node over the limit",
			data: func(t *testing.T) []byte {
				return makeDOCX(t, docxBody(`<w:p><w:r><w:t>`+strings.Repeat("x", 99)+`</w:t><w:t>yy</w:t></w:r></w:p>`))
			},
			max:  100,
			want: knowledge.ErrTextTooLarge,
		},
		{
			name: "text over the limit",
			data: func(t *testing.T) []byte {
				return makeDOCX(t, docxBody(`<w:p><w:r><w:t>`+strings.Repeat("x", 101)+`</w:t></w:r></w:p>`))
			},
			max:  100,
			want: knowledge.ErrTextTooLarge,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			maxText := tt.max
			if maxText == 0 {
				maxText = 1000
			}
			pages, err := parseDOCX(tt.data(t), maxText)
			if !errors.Is(err, tt.want) {
				t.Errorf("parseDOCX() = %q, %v, want error %v", pages, err, tt.want)
			}
		})
	}
}

func TestRunDOCX(t *testing.T) {
	data := makeDOCX(t, docxBody(`<w:p><w:r><w:t>Runbook &lt;b&gt;</w:t></w:r></w:p>`))
	code, stdout, stderr := runWith(bytes.NewReader(data), "docx", "100000")
	if code != 0 {
		t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
	}
	if want := `{"pages":[{"title":"","text":"Runbook <b>"}]}` + "\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	code, stdout, stderr = runWith(bytes.NewReader(nil), "docx", "100000")
	checkRefused(t, code, stdout, stderr, "cannot be parsed")
}
