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

// xmlNS is a namespace declaration, xmlns:prefix="uri".
type xmlNS struct {
	prefix string
	uri    string
}

// docxBodyNS wraps body in a w:document element whose w: prefix is ns and
// that also declares extra.
func docxBodyNS(ns, body string, extra ...xmlNS) string {
	var decls strings.Builder
	for _, x := range extra {
		decls.WriteString(` xmlns:` + x.prefix + `="` + x.uri + `"`)
	}
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:document xmlns:w="` + ns + `"` + decls.String() + `>` +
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

	t.Run("a skipped Fallback past the bound is text too large", func(t *testing.T) {
		// The Fallback is skipped, but its bytes are still read through the
		// bounded reader.
		pad := "<!--" + strings.Repeat(" ", 4*maxText) + "-->"
		body := `<w:p><w:r><mc:AlternateContent><mc:Choice Requires="a"><w:t>small</w:t></mc:Choice>` +
			`<mc:Fallback>` + pad + `<w:t>small</w:t></mc:Fallback></mc:AlternateContent></w:r></w:p>`
		_, err := parseDOCX(makeDOCX(t, altContentDocument("", "", body)), maxText)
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
			name: "truncated inside a skipped Fallback",
			data: func(t *testing.T) []byte {
				doc := altContentDocument("", "", altTextBox)
				cut := strings.Index(doc, "</w:txbxContent></v:textbox>")
				if cut < 0 {
					t.Fatal("fixture has no Fallback text box")
				}
				return makeDOCX(t, doc[:cut])
			},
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

// Namespaces of the alternate content fixtures.
const (
	testWordNS       = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	testWordStrictNS = "http://purl.oclc.org/ooxml/wordprocessingml/main"
	testMCNS         = "http://schemas.openxmlformats.org/markup-compatibility/2006"
)

// altNS declares the namespaces Word uses inside alternate content, besides
// the markup-compatibility one.
var altNS = []xmlNS{
	{prefix: "wps", uri: "http://schemas.microsoft.com/office/word/2010/wordprocessingShape"},
	{prefix: "v", uri: "urn:schemas-microsoft-com:vml"},
	{prefix: "w16se", uri: "http://schemas.microsoft.com/office/word/2015/wordml/symex"},
}

// altTextBox is a paragraph "Before " whose second run holds a text box
// "Box" twice: as a wps shape in the Choice and as VML in the Fallback,
// the way Word writes it.
const altTextBox = `<w:p><w:r><w:t xml:space="preserve">Before </w:t></w:r>` +
	`<w:r><mc:AlternateContent>` +
	`<mc:Choice Requires="wps"><w:drawing><wps:wsp><wps:txbx><w:txbxContent>` +
	`<w:p><w:r><w:t>Box</w:t></w:r></w:p>` +
	`</w:txbxContent></wps:txbx></wps:wsp></w:drawing></mc:Choice>` +
	`<mc:Fallback><w:pict><v:shape><v:textbox><w:txbxContent>` +
	`<w:p><w:r><w:t>Box</w:t></w:r></w:p>` +
	`</w:txbxContent></v:textbox></v:shape></w:pict></mc:Fallback>` +
	`</mc:AlternateContent></w:r></w:p>`

// docxAltContentTests are the mc:AlternateContent cases of
// TestParseDOCXAlternateContent, also the seeds of FuzzDOCXText.
var docxAltContentTests = []struct {
	name string
	ns   string // the w: namespace
	mc   string // the prefix bound to the markup-compatibility namespace
	body string
	want string
}{
	{
		// The text box paragraph is a second paragraph.
		name: "wps text box with a VML fallback is read once",
		body: altTextBox,
		want: "Before \nBox",
	},
	{
		// The host paragraph is empty before its text box, so the text box
		// paragraph starts on the second line; the host's own text after
		// it starts on a third.
		name: "host paragraph text after a text box is on its own line",
		body: `<w:p><w:r><mc:AlternateContent>` +
			`<mc:Choice Requires="wps"><w:drawing><wps:wsp><wps:txbx><w:txbxContent>` +
			`<w:p><w:r><w:t>Box text</w:t></w:r></w:p>` +
			`</w:txbxContent></wps:txbx></wps:wsp></w:drawing></mc:Choice>` +
			`<mc:Fallback><w:pict><v:shape><v:textbox><w:txbxContent>` +
			`<w:p><w:r><w:t>Box text</w:t></w:r></w:p>` +
			`</w:txbxContent></v:textbox></v:shape></w:pict></mc:Fallback>` +
			`</mc:AlternateContent></w:r><w:r><w:t>Host paragraph</w:t></w:r></w:p>`,
		want: "\nBox text\nHost paragraph",
	},
	{
		// The tab and the text after the text box share the new line.
		name: "a tab after a text box starts the new line",
		body: `<w:p><w:r><w:t>Host</w:t><w:txbxContent><w:p><w:r><w:t>Box</w:t></w:r></w:p>` +
			`</w:txbxContent><w:tab/><w:t>after</w:t></w:r></w:p><w:p><w:r><w:t>Next</w:t></w:r></w:p>`,
		want: "Host\nBox\n\tafter\nNext",
	},
	{
		name: "nested alternate content is read once",
		body: `<w:p><w:r><mc:AlternateContent><mc:Choice Requires="a">` +
			`<mc:AlternateContent><mc:Choice Requires="b"><w:t>Inner</w:t></mc:Choice>` +
			`<mc:Fallback><w:t>Inner</w:t></mc:Fallback></mc:AlternateContent>` +
			`</mc:Choice><mc:Fallback><w:t>Inner</w:t></mc:Fallback>` +
			`</mc:AlternateContent></w:r></w:p>`,
		want: "Inner",
	},
	{
		name: "only the first of two Choices is read",
		body: `<w:p><w:r><mc:AlternateContent>` +
			`<mc:Choice Requires="a"><w:t>One</w:t></mc:Choice>` +
			`<mc:Choice Requires="b"><w:t>Two</w:t></mc:Choice>` +
			`<mc:Fallback><w:t>Three</w:t></mc:Fallback>` +
			`</mc:AlternateContent></w:r></w:p>`,
		want: "One",
	},
	{
		// Word's emoji form: the Choice holds no w:t, the text is only in
		// the Fallback.
		name: "symEx Choice without text reads the Fallback",
		body: `<w:p><w:r><mc:AlternateContent><mc:Choice Requires="w16se">` +
			`<w16se:symEx w16se:font="Segoe UI Emoji" w16se:char="1F600"/></mc:Choice>` +
			`<mc:Fallback><w:t>😀</w:t></mc:Fallback></mc:AlternateContent></w:r></w:p>`,
		want: "😀",
	},
	{
		name: "only a Fallback is read",
		body: `<w:p><w:r><mc:AlternateContent><mc:Fallback><w:t>Fb</w:t></mc:Fallback>` +
			`</mc:AlternateContent></w:r></w:p>`,
		want: "Fb",
	},
	{
		// The Choice's empty paragraph is the first line (empty) and the
		// Fallback's paragraph the second: a paragraph newline is not text,
		// so the Fallback is read.
		name: "Choice with only an empty paragraph reads the Fallback",
		body: `<mc:AlternateContent><mc:Choice Requires="a"><w:p/></mc:Choice>` +
			`<mc:Fallback><w:p><w:r><w:t>Fb</w:t></w:r></w:p></mc:Fallback></mc:AlternateContent>`,
		want: "\nFb",
	},
	{
		name: "text after the alternate content is kept",
		body: `<w:p><w:r><mc:AlternateContent><mc:Choice Requires="a"><w:t>Alt</w:t></mc:Choice>` +
			`<mc:Fallback><w:t>Alt</w:t></mc:Fallback></mc:AlternateContent>` +
			`<w:t xml:space="preserve"> After</w:t></w:r></w:p>` +
			`<w:p><w:r><w:t>Next</w:t></w:r></w:p>`,
		want: "Alt After\nNext",
	},
	{
		name: "a stray Fallback outside alternate content is read",
		body: `<w:p><w:r><mc:Fallback><w:t>Stray</w:t></mc:Fallback></w:r></w:p>`,
		want: "Stray",
	},
	{
		name: "a stray Choice outside alternate content is read",
		body: `<w:p><w:r><mc:Choice Requires="a"><w:t>Stray</w:t></mc:Choice></w:r></w:p>`,
		want: "Stray",
	},
	{
		// Schema-invalid order: the Fallback is read because no Choice
		// wrote text yet, and the Choice after it is the first Choice, so
		// both are read, as before alternate content was handled.
		name: "a Fallback before the Choice reads both",
		body: `<w:p><w:r><mc:AlternateContent><mc:Fallback><w:t>F</w:t></mc:Fallback>` +
			`<mc:Choice Requires="a"><w:t>C</w:t></mc:Choice>` +
			`</mc:AlternateContent></w:r></w:p>`,
		want: "FC",
	},
	{
		// The inner mc:Choice is a grandchild of the AlternateContent, so it
		// is an ordinary element and does not count as a second Choice.
		name: "a Choice that is not a direct child is an ordinary element",
		body: `<w:p><w:r><mc:AlternateContent><mc:Choice Requires="a">` +
			`<w:t>A</w:t><w:r><mc:Choice Requires="b"><w:t>B</w:t></mc:Choice></w:r>` +
			`</mc:Choice><mc:Fallback><w:t>F</w:t></mc:Fallback>` +
			`</mc:AlternateContent></w:r></w:p>`,
		want: "AB",
	},
	{
		name: "Strict namespace text box is read once",
		ns:   testWordStrictNS,
		body: altTextBox,
		want: "Before \nBox",
	},
	{
		name: "the markup-compatibility namespace is matched by URI, not prefix",
		mc:   "x",
		body: strings.NewReplacer("<mc:", "<x:", "</mc:", "</x:").Replace(altTextBox),
		want: "Before \nBox",
	},
}

// altContentDocument returns the document.xml of an alternate content case.
func altContentDocument(ns, mc, body string) string {
	if ns == "" {
		ns = testWordNS
	}
	if mc == "" {
		mc = "mc"
	}
	decls := append([]xmlNS{{prefix: mc, uri: testMCNS}}, altNS...)
	return docxBodyNS(ns, body, decls...)
}

func TestParseDOCXAlternateContent(t *testing.T) {
	for _, tt := range docxAltContentTests {
		t.Run(tt.name, func(t *testing.T) {
			data := makeDOCX(t, altContentDocument(tt.ns, tt.mc, tt.body))
			pages, err := parseDOCX(data, 1000)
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

func FuzzDOCXText(f *testing.F) {
	for _, tt := range docxAltContentTests {
		f.Add(altContentDocument(tt.ns, tt.mc, tt.body))
	}
	f.Fuzz(func(t *testing.T, doc string) {
		const maxText = 1000
		text, err := docxText(strings.NewReader(doc), maxText)
		if err == nil && int64(len(text)) > maxText {
			t.Errorf("docxText() returned %d bytes, want at most %d", len(text), maxText)
		}
	})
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
