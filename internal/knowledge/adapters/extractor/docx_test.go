package extractor

import (
	"archive/zip"
	"bytes"
	"errors"
	"reflect"
	"strconv"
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

// docxTextTests are the cases of TestParseDOCX, also checked by
// TestDocxTextUnchanged.
var docxTextTests = []struct {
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

func TestParseDOCX(t *testing.T) {
	for _, tt := range docxTextTests {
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
		text, headings, err := docxText(strings.NewReader(doc), maxText, docxStyleSet{})
		if err != nil {
			return
		}
		if int64(len(text)) > maxText {
			t.Errorf("docxText() returned %d bytes, want at most %d", len(text), maxText)
		}
		checkHeadingOffsets(t, Page{Text: text, Headings: headings})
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

// makeDOCXStyles returns a minimal DOCX whose word/document.xml is
// documentXML and whose word/styles.xml is stylesXML.
func makeDOCXStyles(t *testing.T, documentXML, stylesXML string) []byte {
	t.Helper()
	return makeZip(t,
		zipEntry{name: "[Content_Types].xml", body: `<Types/>`},
		zipEntry{name: "word/styles.xml", body: stylesXML},
		zipEntry{name: "word/document.xml", body: documentXML},
	)
}

// docxStylesXML wraps styles in a transitional w:styles element.
func docxStylesXML(styles string) string {
	return docxStylesXMLNS(testWordNS, styles)
}

// docxStylesXMLNS wraps styles in a w:styles element whose w: prefix is ns.
func docxStylesXMLNS(ns, styles string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:styles xmlns:w="` + ns + `">` + styles + `</w:styles>`
}

// docxPara returns a paragraph of text whose w:pPr holds pPr.
func docxPara(pPr, text string) string {
	p := `<w:p>`
	if pPr != "" {
		p += `<w:pPr>` + pPr + `</w:pPr>`
	}
	if text != "" {
		p += `<w:r><w:t xml:space="preserve">` + text + `</w:t></w:r>`
	}
	return p + `</w:p>`
}

// pStyle and outlineLvl are w:pPr children.
func pStyle(id string) string    { return `<w:pStyle w:val="` + id + `"/>` }
func outlineLvl(v string) string { return `<w:outlineLvl w:val="` + v + `"/>` }

// headingStyles are the paragraph styles of TestDocxHeadings. Style ids are
// localized, so only w:name and w:outlineLvl give levels.
const headingStyles = `<w:style w:type="paragraph" w:default="1" w:styleId="Standard"><w:name w:val="Normal"/></w:style>` +
	`<w:style w:type="paragraph" w:styleId="berschrift1"><w:name w:val="heading 1"/><w:basedOn w:val="Standard"/></w:style>` +
	`<w:style w:type="paragraph" w:styleId="berschrift3"><w:name w:val="Heading 3"/><w:basedOn w:val="Standard"/></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Title"><w:name w:val="Title"/></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Custom"><w:name w:val="My custom"/><w:pPr><w:outlineLvl w:val="2"/></w:pPr></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Child"><w:name w:val="Child"/><w:basedOn w:val="berschrift1"/></w:style>` +
	`<w:style w:type="paragraph" w:styleId="Heading2"><w:name w:val="Body"/></w:style>` +
	`<w:style w:type="character" w:styleId="CharHeading"><w:name w:val="heading 2"/></w:style>`

func TestDocxHeadings(t *testing.T) {
	body := docxPara("", "Intro") +
		docxPara(pStyle("berschrift1"), "Überblick") +
		docxPara(pStyle("Title"), "  Doc title  ") +
		docxPara(pStyle("Custom"), "Custom level") +
		docxPara(pStyle("Child"), "Child heading") +
		docxPara(pStyle("berschrift3")+outlineLvl("0"), "Para wins") +
		docxPara(pStyle("berschrift1"), "") +
		docxPara(pStyle("berschrift1"), "   ") +
		docxPara(pStyle("Heading2"), "Not a heading") +
		docxPara(pStyle("CharHeading"), "Character style") +
		docxPara("", "End")
	data := makeDOCXStyles(t, docxBody(body), docxStylesXML(headingStyles))
	pages, err := parseDOCX(data, 1000)
	if err != nil {
		t.Fatalf("parseDOCX() error = %v", err)
	}
	want := []Page{{
		Text: "Intro\nÜberblick\n  Doc title  \nCustom level\nChild heading\nPara wins\n\n   \n" +
			"Not a heading\nCharacter style\nEnd",
		Headings: []Heading{
			{Offset: 6, Level: 1, Title: "Überblick"},
			{Offset: 17, Level: 1, Title: "Doc title"},
			{Offset: 31, Level: 3, Title: "Custom level"},
			{Offset: 44, Level: 1, Title: "Child heading"},
			{Offset: 58, Level: 1, Title: "Para wins"},
		},
	}}
	if !reflect.DeepEqual(pages, want) {
		t.Fatalf("parseDOCX() = %q, want %q", pages, want)
	}
	// Each offset is where its paragraph starts in the text.
	for _, h := range pages[0].Headings {
		if !strings.HasPrefix(strings.TrimLeft(pages[0].Text[h.Offset:], " "), h.Title) ||
			h.Offset > 0 && pages[0].Text[h.Offset-1] != '\n' {
			t.Errorf("heading %v does not start its paragraph", h)
		}
	}
}

func TestDocxHeadingLevels(t *testing.T) {
	styles := docxStylesXML(headingStyles +
		`<w:style w:type="paragraph" w:styleId="H9"><w:name w:val="HEADING 9"/></w:style>` +
		`<w:style w:type="paragraph" w:styleId="H10"><w:name w:val="heading 10"/></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Outline9"><w:name w:val="Body"/><w:pPr><w:outlineLvl w:val="9"/></w:pPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="NameFirst"><w:name w:val="heading 2"/><w:pPr><w:outlineLvl w:val="4"/></w:pPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="NameOver9"><w:name w:val="heading 2"/><w:pPr><w:outlineLvl w:val="9"/></w:pPr></w:style>` +
		// The shape of Word's built-in "TOC Heading".
		`<w:style w:type="paragraph" w:styleId="Inhaltsverzeichnisberschrift"><w:name w:val="TOC Heading"/>` +
		`<w:basedOn w:val="berschrift1"/><w:pPr><w:outlineLvl w:val="9"/></w:pPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="TOCChild"><w:name w:val="TOC child"/>` +
		`<w:basedOn w:val="Inhaltsverzeichnisberschrift"/></w:style>`)
	tests := []struct {
		name string
		body string
		want []Heading
	}{
		{
			name: "paragraph outline level 7 is capped at 6",
			body: docxPara(outlineLvl("7"), "Deep"),
			want: []Heading{{Offset: 0, Level: 6, Title: "Deep"}},
		},
		{
			name: "paragraph outline level 9 on a heading style is body text",
			body: docxPara(pStyle("berschrift3")+outlineLvl("9"), "Body"),
		},
		{
			name: "paragraph outline level 10 falls back to the style",
			body: docxPara(pStyle("berschrift3")+outlineLvl("10"), "Styled"),
			want: []Heading{{Offset: 0, Level: 3, Title: "Styled"}},
		},
		{
			name: "a TOC Heading style (outline level 9, based on heading 1) is no heading",
			body: docxPara(pStyle("Inhaltsverzeichnisberschrift"), "Contents"),
		},
		{
			name: "outline level 9 stops the lookup for styles based on it",
			body: docxPara(pStyle("TOCChild"), "Contents"),
		},
		{
			name: "a malformed paragraph outline level falls back to the style",
			body: docxPara(pStyle("berschrift3")+outlineLvl("x"), "Styled"),
			want: []Heading{{Offset: 0, Level: 3, Title: "Styled"}},
		},
		{
			name: "heading 9 by name is capped at 6",
			body: docxPara(pStyle("H9"), "Nine"),
			want: []Heading{{Offset: 0, Level: 6, Title: "Nine"}},
		},
		{
			name: "heading 10 is not a heading name",
			body: docxPara(pStyle("H10"), "Ten"),
		},
		{
			name: "style outline level 9 is body text",
			body: docxPara(pStyle("Outline9"), "Body"),
		},
		{
			name: "the style name comes before the style outline level",
			body: docxPara(pStyle("NameFirst"), "Two"),
			want: []Heading{{Offset: 0, Level: 2, Title: "Two"}},
		},
		{
			name: "style named heading 2 with its own outlineLvl 9 stays level 2",
			body: docxPara(pStyle("NameOver9"), "Two"),
			want: []Heading{{Offset: 0, Level: 2, Title: "Two"}},
		},
		{
			name: "an unknown style id is the default style",
			body: docxPara(pStyle("Missing"), "Plain"),
		},
		{
			name: "a style in a tracked property change is ignored",
			body: docxPara(`<w:pPrChange w:id="1"><w:pPr>`+pStyle("berschrift1")+`</w:pPr></w:pPrChange>`, "Changed"),
		},
		{
			name: "a style outside w:pPr is ignored",
			body: `<w:p><w:r>` + pStyle("berschrift1") + `<w:t>Run</w:t></w:r></w:p>`,
		},
		{
			name: "breaks and tabs stay in the title",
			body: `<w:p><w:pPr>` + pStyle("berschrift1") + `</w:pPr><w:r><w:tab/><w:t>A</w:t><w:tab/><w:t>B</w:t><w:br/><w:t>C</w:t></w:r></w:p>`,
			want: []Heading{{Offset: 0, Level: 1, Title: "A\tB\nC"}},
		},
		{
			name: "a long title is cut to 1,000 bytes at a character boundary",
			body: docxPara(pStyle("berschrift1"), "x"+strings.Repeat("é", 600)),
			want: []Heading{{Offset: 0, Level: 1, Title: "x" + strings.Repeat("é", 499)}},
		},
		{
			// The text box paragraph is a heading of its own; the host's
			// title is its own text, without the text box.
			name: "a text box paragraph inside a heading",
			body: `<w:p><w:pPr>` + pStyle("Title") + `</w:pPr><w:r><w:t>Host</w:t><w:txbxContent>` +
				docxPara(pStyle("berschrift3"), "Box") +
				`</w:txbxContent><w:t xml:space="preserve"> after</w:t></w:r></w:p>` +
				docxPara(pStyle("Custom"), "Next"),
			want: []Heading{
				{Offset: 0, Level: 1, Title: "Host after"},
				{Offset: 5, Level: 3, Title: "Box"},
				{Offset: 16, Level: 3, Title: "Next"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pages, err := parseDOCX(makeDOCXStyles(t, docxBody(tt.body), styles), 100000)
			if err != nil {
				t.Fatalf("parseDOCX() error = %v", err)
			}
			if len(pages) != 1 {
				t.Fatalf("parseDOCX() = %d pages, want 1", len(pages))
			}
			if !reflect.DeepEqual(pages[0].Headings, tt.want) {
				t.Errorf("headings = %v, want %v (text %q)", pages[0].Headings, tt.want, pages[0].Text)
			}
		})
	}
}

func TestDocxHeadingsNoStyles(t *testing.T) {
	body := docxBody(docxPara(outlineLvl("1"), "Outlined") + docxPara(pStyle("berschrift1"), "Styled"))
	want := []Page{{
		Text:     "Outlined\nStyled",
		Headings: []Heading{{Offset: 0, Level: 2, Title: "Outlined"}},
	}}
	const maxText = 1000
	tests := []struct {
		name string
		data func(t *testing.T) []byte
	}{
		{
			name: "no word/styles.xml",
			data: func(t *testing.T) []byte { return makeDOCX(t, body) },
		},
		{
			name: "malformed styles.xml",
			data: func(t *testing.T) []byte {
				return makeDOCXStyles(t, body, `<w:styles xmlns:w="`+testWordNS+`"><w:style w:styleId="berschrift1">`)
			},
		},
		{
			name: "styles.xml that is not w:styles",
			data: func(t *testing.T) []byte {
				return makeDOCXStyles(t, body, `<w:document xmlns:w="`+testWordNS+`">`+headingStyles+`</w:document>`)
			},
		},
		{
			name: "styles.xml in another namespace",
			data: func(t *testing.T) []byte {
				return makeDOCXStyles(t, body, `<w:styles xmlns:w="urn:example:not-word">`+headingStyles+`</w:styles>`)
			},
		},
		{
			// The part parses, but its trailing white space passes the
			// bound, so finish refuses it.
			name: "complete styles.xml with trailing white space past the bound",
			data: func(t *testing.T) []byte {
				return makeDOCXStyles(t, body, docxStylesXML(headingStyles)+strings.Repeat(" ", 4*maxText))
			},
		},
		{
			name: "styles.xml past the decompression bound",
			data: func(t *testing.T) []byte {
				pad := "<!--" + strings.Repeat(" ", 4*maxText) + "-->"
				return makeDOCXStyles(t, body, docxStylesXML(headingStyles+pad))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pages, err := parseDOCX(tt.data(t), maxText)
			if err != nil {
				t.Fatalf("parseDOCX() error = %v", err)
			}
			if !reflect.DeepEqual(pages, want) {
				t.Errorf("parseDOCX() = %q, want %q", pages, want)
			}
		})
	}

	// filler returns n paragraph styles that give no level.
	filler := func(n int) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(`<w:style w:type="paragraph" w:styleId="F` + strconv.Itoa(i) + `"><w:name w:val="F"/></w:style>`)
		}
		return b.String()
	}
	// headingStyles holds 7 paragraph styles and 1 character style.
	for _, tt := range []struct {
		name   string
		styles int
		want   []Heading
	}{
		{
			name:   "10,000 paragraph styles are read",
			styles: maxDocxStyles,
			want:   []Heading{{Offset: 0, Level: 2, Title: "Outlined"}, {Offset: 9, Level: 1, Title: "Styled"}},
		},
		{
			name:   "10,001 paragraph styles are treated as no styles",
			styles: maxDocxStyles + 1,
			want:   []Heading{{Offset: 0, Level: 2, Title: "Outlined"}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			styles := docxStylesXML(headingStyles + filler(tt.styles-7))
			pages, err := parseDOCX(makeDOCXStyles(t, body, styles), 1<<20)
			if err != nil {
				t.Fatalf("parseDOCX() error = %v", err)
			}
			if !reflect.DeepEqual(pages[0].Headings, tt.want) {
				t.Errorf("headings = %v, want %v", pages[0].Headings, tt.want)
			}
		})
	}

	t.Run("styles.xml of exactly four times the limit is read", func(t *testing.T) {
		styles := docxStylesXML(headingStyles + "<!---->")
		styles = docxStylesXML(headingStyles + "<!--" + strings.Repeat(" ", 4*maxText-len(styles)) + "-->")
		if len(styles) != 4*maxText {
			t.Fatalf("fixture is %d bytes, want %d", len(styles), 4*maxText)
		}
		pages, err := parseDOCX(makeDOCXStyles(t, body, styles), maxText)
		if err != nil {
			t.Fatalf("parseDOCX() error = %v", err)
		}
		wantHeadings := []Heading{{Offset: 0, Level: 2, Title: "Outlined"}, {Offset: 9, Level: 1, Title: "Styled"}}
		if !reflect.DeepEqual(pages[0].Headings, wantHeadings) {
			t.Errorf("headings = %v, want %v", pages[0].Headings, wantHeadings)
		}
	})
}

func TestDocxBasedOnCycle(t *testing.T) {
	// chain returns n styles S0 basedOn S1 … basedOn S(n-1), the last named
	// heading 1.
	chain := func(n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			id := "S" + strconv.Itoa(i)
			if i == n-1 {
				b.WriteString(`<w:style w:type="paragraph" w:styleId="` + id + `"><w:name w:val="heading 1"/></w:style>`)
				continue
			}
			b.WriteString(`<w:style w:type="paragraph" w:styleId="` + id + `"><w:name w:val="` + id + `"/>` +
				`<w:basedOn w:val="S` + strconv.Itoa(i+1) + `"/></w:style>`)
		}
		return b.String()
	}
	tests := []struct {
		name   string
		styles string
		style  string
		want   []Heading
	}{
		{
			name: "two styles based on each other",
			styles: `<w:style w:type="paragraph" w:styleId="A"><w:name w:val="A"/><w:basedOn w:val="B"/></w:style>` +
				`<w:style w:type="paragraph" w:styleId="B"><w:name w:val="B"/><w:basedOn w:val="A"/></w:style>`,
			style: "A",
		},
		{
			name:   "a style based on itself",
			styles: `<w:style w:type="paragraph" w:styleId="A"><w:name w:val="A"/><w:basedOn w:val="A"/></w:style>`,
			style:  "A",
		},
		{
			name:   "a heading 16 steps away is found",
			styles: chain(17),
			style:  "S0",
			want:   []Heading{{Offset: 0, Level: 1, Title: "Text"}},
		},
		{
			name:   "a heading 17 steps away is not",
			styles: chain(18),
			style:  "S0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := makeDOCXStyles(t, docxBody(docxPara(pStyle(tt.style), "Text")), docxStylesXML(tt.styles))
			pages, err := parseDOCX(data, 1000)
			if err != nil {
				t.Fatalf("parseDOCX() error = %v", err)
			}
			want := []Page{{Text: "Text", Headings: tt.want}}
			if !reflect.DeepEqual(pages, want) {
				t.Errorf("parseDOCX() = %q, want %q", pages, want)
			}
		})
	}
}

func TestDocxHeadingsCap(t *testing.T) {
	t.Run("paragraphs in order", func(t *testing.T) {
		var b strings.Builder
		for i := 0; i <= knowledge.MaxHeadings; i++ {
			b.WriteString(docxPara(outlineLvl("0"), "h"))
		}
		pages, err := parseDOCX(makeDOCX(t, docxBody(b.String())), 1<<20)
		if err != nil {
			t.Fatalf("parseDOCX() error = %v", err)
		}
		hs := pages[0].Headings
		if len(hs) != knowledge.MaxHeadings {
			t.Fatalf("got %d headings, want %d", len(hs), knowledge.MaxHeadings)
		}
		if last := hs[len(hs)-1]; last.Offset != 2*(knowledge.MaxHeadings-1) {
			t.Errorf("last heading = %v, want offset %d", last, 2*(knowledge.MaxHeadings-1))
		}
	})

	t.Run("a heading closing after its text box headings", func(t *testing.T) {
		// The outer heading closes after 2×MaxHeadings+1 nested ones, so
		// the list is compacted before it arrives, and it still comes first.
		var b strings.Builder
		b.WriteString(`<w:p><w:pPr>` + outlineLvl("0") + `</w:pPr><w:r><w:t>Outer</w:t><w:txbxContent>`)
		for i := 0; i <= 2*knowledge.MaxHeadings; i++ {
			b.WriteString(docxPara(outlineLvl("1"), "h"))
		}
		b.WriteString(`</w:txbxContent></w:r></w:p>`)
		pages, err := parseDOCX(makeDOCX(t, docxBody(b.String())), 4<<20)
		if err != nil {
			t.Fatalf("parseDOCX() error = %v", err)
		}
		hs := pages[0].Headings
		if len(hs) != knowledge.MaxHeadings {
			t.Fatalf("got %d headings, want %d", len(hs), knowledge.MaxHeadings)
		}
		if want := (Heading{Offset: 0, Level: 1, Title: "Outer"}); hs[0] != want {
			t.Errorf("first heading = %v, want %v", hs[0], want)
		}
		// "Outer", then each nested "h" on its own line.
		if last := hs[len(hs)-1]; last.Offset != len("Outer\n")+2*(knowledge.MaxHeadings-2) {
			t.Errorf("last heading = %v, want offset %d", last, len("Outer\n")+2*(knowledge.MaxHeadings-2))
		}
		checkHeadingOffsets(t, pages[0])
	})
}

func TestDocxHeadingsStrict(t *testing.T) {
	body := docxBodyNS(testWordStrictNS, docxPara(pStyle("berschrift1"), "Styled")+docxPara(outlineLvl("2"), "Outlined"))
	pages, err := parseDOCX(makeDOCXStyles(t, body, docxStylesXMLNS(testWordStrictNS, headingStyles)), 1000)
	if err != nil {
		t.Fatalf("parseDOCX() error = %v", err)
	}
	want := []Page{{
		Text:     "Styled\nOutlined",
		Headings: []Heading{{Offset: 0, Level: 1, Title: "Styled"}, {Offset: 7, Level: 3, Title: "Outlined"}},
	}}
	if !reflect.DeepEqual(pages, want) {
		t.Errorf("parseDOCX() = %q, want %q", pages, want)
	}
}

// TestDocxTextUnchanged checks that every DOCX fixture keeps its text, byte
// for byte, when each of its paragraphs is a heading.
func TestDocxTextUnchanged(t *testing.T) {
	type fixture struct {
		name     string
		document func(body string) string
		body     string
		want     string
	}
	var fixtures []fixture
	for _, tt := range docxTextTests {
		fixtures = append(fixtures, fixture{tt.name, docxBody, tt.body, tt.want})
	}
	for _, tt := range docxAltContentTests {
		fixtures = append(fixtures, fixture{tt.name, func(body string) string {
			return altContentDocument(tt.ns, tt.mc, body)
		}, tt.body, tt.want})
	}
	heading := strings.NewReplacer(`<w:p>`, `<w:p><w:pPr>`+pStyle("berschrift1")+`</w:pPr>`)
	for _, f := range fixtures {
		t.Run(f.name, func(t *testing.T) {
			for _, data := range [][]byte{
				makeDOCX(t, f.document(f.body)),
				makeDOCXStyles(t, f.document(heading.Replace(f.body)), docxStylesXML(headingStyles)),
			} {
				pages, err := parseDOCX(data, 1000)
				if err != nil {
					t.Fatalf("parseDOCX() error = %v", err)
				}
				if len(pages) != 1 || pages[0].Text != f.want {
					t.Fatalf("parseDOCX() = %q, want text %q", pages, f.want)
				}
				checkHeadingOffsets(t, pages[0])
			}
		})
	}
}

// checkHeadingOffsets fails t unless p's headings strictly increase and
// each starts a line of p's text.
func checkHeadingOffsets(t *testing.T, p Page) {
	t.Helper()
	prev := -1
	for _, h := range p.Headings {
		if h.Offset <= prev || h.Offset > len(p.Text) || h.Offset > 0 && p.Text[h.Offset-1] != '\n' {
			t.Errorf("heading %v is not at a line start after %d in %q", h, prev, p.Text)
		}
		if h.Level < 1 || h.Level > 6 || h.Title == "" || h.Title != strings.TrimSpace(h.Title) {
			t.Errorf("heading %v has a bad level or title", h)
		}
		prev = h.Offset
	}
}
