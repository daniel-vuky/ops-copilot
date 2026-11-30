package extractor

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// encodeURIComponent escapes s as JavaScript's encodeURIComponent does
// for the characters these fixtures use.
func encodeURIComponent(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// compressDiagram encodes a diagram the way draw.io does: base64 of the
// raw deflate of the URL-encoded XML.
func compressDiagram(t *testing.T, xml string) string {
	t.Helper()
	return compressRaw(t, encodeURIComponent(xml))
}

// compressRaw returns base64 of the raw deflate of s.
func compressRaw(t *testing.T, s string) string {
	t.Helper()
	var buf bytes.Buffer
	fw, err := flate.NewWriter(&buf, flate.BestCompression)
	if err != nil {
		t.Fatalf("flate.NewWriter: %v", err)
	}
	if _, err := fw.Write([]byte(s)); err != nil {
		t.Fatalf("flate Write: %v", err)
	}
	if err := fw.Close(); err != nil {
		t.Fatalf("flate Close: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// overviewModel and detailModel are two diagram pages with HTML labels, a
// UserObject label, an object label and cells without labels.
const (
	overviewModel = `<mxGraphModel><root><mxCell id="0"/><mxCell id="1" parent="0"/>` +
		`<mxCell id="2" value="&lt;b&gt;Web&lt;/b&gt;&amp;nbsp;server" style="html=1;" vertex="1" parent="1"/>` +
		`<mxCell id="3" value="&lt;div&gt;Primary&lt;/div&gt;&lt;div&gt;database&lt;br&gt;(SQLite)&lt;/div&gt;" vertex="1" parent="1"/>` +
		`<mxCell id="4" value="" edge="1" parent="1" source="2" target="3"/>` +
		`</root></mxGraphModel>`
	detailModel = `<mxGraphModel><root><mxCell id="0"/>` +
		`<UserObject label="Queue &amp;lt;jobs&amp;gt;" id="5"><mxCell vertex="1" parent="0"/></UserObject>` +
		`<object label="Worker &amp;amp; pool" id="6"><mxCell vertex="1" parent="0"/></object>` +
		`<mxCell id="7" value="a &lt; b" vertex="1" parent="0"/>` +
		`</root></mxGraphModel>`
)

// twoPages is what parseDrawio returns for overviewModel and detailModel.
var twoPages = []Page{
	{Title: "Overview", Text: "Web server\nPrimary database (SQLite)"},
	{Title: "Detail & more", Text: "Queue <jobs>\nWorker & pool\na < b"},
}

// mxfile wraps diagrams in an mxfile element.
func mxfile(diagrams ...string) string {
	return `<mxfile host="Electron" version="24.0.0">` + strings.Join(diagrams, "") + `</mxfile>`
}

func TestParseDrawio(t *testing.T) {
	tests := []struct {
		name string
		file func(t *testing.T) string
		want []Page
	}{
		{
			name: "inline pages",
			file: func(*testing.T) string {
				return mxfile(
					`<diagram name="Overview" id="a">`+overviewModel+`</diagram>`,
					`<diagram name="Detail &amp; more" id="b">`+detailModel+`</diagram>`,
				)
			},
			want: twoPages,
		},
		{
			name: "compressed pages",
			file: func(t *testing.T) string {
				return mxfile(
					`<diagram name="Overview" id="a">`+compressDiagram(t, overviewModel)+`</diagram>`,
					`<diagram name="Detail &amp; more" id="b">`+"\n  "+compressDiagram(t, detailModel)+"\n</diagram>",
				)
			},
			want: twoPages,
		},
		{
			name: "compressed without URL encoding",
			file: func(t *testing.T) string {
				return mxfile(`<diagram name="Overview">` + compressRaw(t, overviewModel) + `</diagram>`)
			},
			want: twoPages[:1],
		},
		{
			name: "not URL-encoded after a BOM and white space",
			file: func(t *testing.T) string {
				m := "\xef\xbb\xbf\n  <mxGraphModel><root><mxCell value=\"100%\"/>" +
					`<mxCell value="&lt;span title=&quot;a&gt;b&quot;&gt;x&lt;/span&gt;"/></root></mxGraphModel>`
				return mxfile(`<diagram name="Load">` + compressRaw(t, m) + `</diagram>`)
			},
			want: []Page{{Title: "Load", Text: "100%\nx"}},
		},
		{
			name: "an empty diagram is an empty page",
			file: func(*testing.T) string { return mxfile(`<diagram name="Blank" id="c"></diagram>`) },
			want: []Page{{Title: "Blank"}},
		},
		{
			name: "a bare graph model is one untitled page",
			file: func(*testing.T) string { return overviewModel },
			want: []Page{{Text: "Web server\nPrimary database (SQLite)"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pages, err := parseDrawio([]byte(tt.file(t)), 100000)
			if err != nil {
				t.Fatalf("parseDrawio() error = %v", err)
			}
			if !reflect.DeepEqual(pages, tt.want) {
				t.Errorf("parseDrawio() = %q, want %q", pages, tt.want)
			}
		})
	}
}

func TestParseDrawioDecompressionBound(t *testing.T) {
	const maxText = 1000
	// model returns a URL-encoded graph model of exactly size bytes whose
	// only label is small.
	model := func(size int) string {
		head := encodeURIComponent(`<mxGraphModel><root><mxCell value="small"/></root>`)
		tail := encodeURIComponent(`</mxGraphModel>`)
		pad := size - len(head) - len(tail)
		return head + strings.Repeat("%20", pad/3) + strings.Repeat(" ", pad%3) + tail
	}

	t.Run("a diagram of exactly four times the limit is read", func(t *testing.T) {
		m := model(4 * maxText)
		if len(m) != 4*maxText {
			t.Fatalf("fixture is %d bytes, want %d", len(m), 4*maxText)
		}
		file := mxfile(`<diagram name="P">` + compressRaw(t, m) + `</diagram>`)
		pages, err := parseDrawio([]byte(file), maxText)
		if err != nil {
			t.Fatalf("parseDrawio() error = %v", err)
		}
		if want := []Page{{Title: "P", Text: "small"}}; !reflect.DeepEqual(pages, want) {
			t.Errorf("parseDrawio() = %q, want %q", pages, want)
		}
	})

	t.Run("one byte more is text too large", func(t *testing.T) {
		file := mxfile(`<diagram name="P">` + compressRaw(t, model(4*maxText+1)) + `</diagram>`)
		_, err := parseDrawio([]byte(file), maxText)
		if !errors.Is(err, knowledge.ErrTextTooLarge) {
			t.Errorf("parseDrawio() error = %v, want ErrTextTooLarge", err)
		}
	})

	t.Run("padding after the graph model counts", func(t *testing.T) {
		m := encodeURIComponent(`<mxGraphModel><mxCell value="small"/></mxGraphModel>`) +
			strings.Repeat("%20", 2*maxText)
		file := mxfile(`<diagram name="P">` + compressRaw(t, m) + `</diagram>`)
		_, err := parseDrawio([]byte(file), maxText)
		if !errors.Is(err, knowledge.ErrTextTooLarge) {
			t.Errorf("parseDrawio() error = %v, want ErrTextTooLarge", err)
		}
	})

	t.Run("a deflate bomb is text too large", func(t *testing.T) {
		file := mxfile(`<diagram name="P">` + compressRaw(t, model(16<<20)) + `</diagram>`)
		if len(file) > maxText*100 {
			t.Fatalf("fixture is %d bytes, want a small file", len(file))
		}
		_, err := parseDrawio([]byte(file), maxText)
		if !errors.Is(err, knowledge.ErrTextTooLarge) {
			t.Errorf("parseDrawio() error = %v, want ErrTextTooLarge", err)
		}
	})
}

// stripTagsTests are the stripTags cases, also the seeds of FuzzStripTags.
var stripTagsTests = []struct {
	in, want string
}{
	{in: `<span title="a>b">x</span>`, want: "x"},
	{in: `<span title='a>b'>x</span>`, want: "x"},
	{in: `a<!-- hidden <b>bold</b> -->b`, want: "ab"},
	{in: `a<!-- never closed`, want: "a"},
	{in: `keep <b>bold</b> and a < b`, want: "keep bold and a < b"},
	{in: `<div>one</div><div>two</div>`, want: " one  two "},
	{in: `<span title="never closed>x`, want: `<span title="never closed>x`},
	// Empty comments and the "--!>" comment end.
	{in: `a<!-->b`, want: "ab"},
	{in: `a<!--->b`, want: "ab"},
	{in: `a<!-- x --!>b`, want: "ab"},
	// A quote opens a value only after an attribute name and '='.
	{in: `<span class=a"b>text</span>`, want: "text"},
	{in: `<span ">text</span>`, want: "text"},
	{in: `<b title="x>y">text</b>`, want: "text"},
	{in: `<a ="x>y">z`, want: `y">z`},
	{in: `<a b=c="d>e">f`, want: `e">f`},
	// Every attribute state, '/' and self-closing included.
	{in: `<a b = "x>y">z`, want: "z"},
	{in: `<a b "x>y">z`, want: `y">z`},
	{in: `<a b=c d="x>y">z`, want: "z"},
	{in: `<a b="c"d="x>y">z`, want: "z"},
	{in: `<a/b="x>y">z`, want: "z"},
	{in: `<a b/="x>y">z`, want: `y">z`},
	{in: `<a href=x/>y`, want: "y"},
	// Block tags: self-closing, end tags with attributes, upper case.
	{in: `a<br/>b`, want: "a b"},
	{in: `a</p class="x>y">b`, want: "a b"},
	{in: `A<BR>B`, want: "A B"},
	{in: `a</>b`, want: "ab"},
	// Comment ends, and "<!---!>" and "<!--!>", which do not end one.
	{in: `a<!---->b`, want: "ab"},
	{in: `a<!----!>b`, want: "ab"},
	{in: `a<!---!>b`, want: "a"},
	{in: `a<!--!>b`, want: "a"},
	// Bogus comments end at the first '>', quotes or not.
	{in: `</ x>y`, want: "y"},
	{in: `<!DOCTYPE "x>y`, want: "y"},
	// Unclosed bogus comments are kept as text, like an unclosed tag.
	{in: `a<!DOCTYPE x`, want: `a<!DOCTYPE x`},
	{in: `a<?x`, want: `a<?x`},
	{in: `a</ x`, want: `a</ x`},
	// Prose with '<' and quotes is kept whole.
	{in: `a < b and 5" screen`, want: `a < b and 5" screen`},
}

func TestStripTags(t *testing.T) {
	for _, tt := range stripTagsTests {
		if got := stripTags(tt.in); got != tt.want {
			t.Errorf("stripTags(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func FuzzStripTags(f *testing.F) {
	for _, tt := range stripTagsTests {
		f.Add(tt.in)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got := stripTags(in)
		if !strings.Contains(in, "<") && got != in {
			t.Errorf("stripTags(%q) = %q, want the input unchanged", in, got)
		}
		if len(got) > len(in) {
			t.Errorf("stripTags(%q) = %q, longer than its input", in, got)
		}
		if utf8.ValidString(in) && !utf8.ValidString(got) {
			t.Errorf("stripTags(%q) = %q, not valid UTF-8", in, got)
		}
	})
}

func TestCollapseSpace(t *testing.T) {
	tests := []struct {
		in    string
		limit int64
		want  string
		ok    bool
	}{
		{in: "  a \t\n b\u00a0 c  ", limit: 100, want: "a b c", ok: true},
		{in: "   ", limit: 0, want: "", ok: true},
		{in: "a  b", limit: 3, want: "a b", ok: true},
		{in: "a  bc", limit: 3, want: "", ok: false},
		{in: "x", limit: -1, want: "", ok: false},
	}
	for _, tt := range tests {
		got, ok := collapseSpace(tt.in, tt.limit)
		if got != tt.want || ok != tt.ok {
			t.Errorf("collapseSpace(%q, %d) = %q, %v, want %q, %v", tt.in, tt.limit, got, ok, tt.want, tt.ok)
		}
	}
}

func TestParseDrawioPageLimit(t *testing.T) {
	file := func(n int) []byte {
		var b strings.Builder
		b.WriteString(`<mxfile>`)
		for i := range n {
			fmt.Fprintf(&b, `<diagram name="p%d"/>`, i+1)
		}
		b.WriteString(`</mxfile>`)
		return []byte(b.String())
	}

	pages, err := parseDrawio(file(knowledge.MaxPages), 1<<20)
	if err != nil {
		t.Fatalf("parseDrawio(%d diagrams) error = %v", knowledge.MaxPages, err)
	}
	if len(pages) != knowledge.MaxPages {
		t.Errorf("parseDrawio(%d diagrams) gave %d pages", knowledge.MaxPages, len(pages))
	}

	_, err = parseDrawio(file(knowledge.MaxPages+1), 1<<20)
	if !errors.Is(err, knowledge.ErrTooManyPages) {
		t.Errorf("parseDrawio(%d diagrams) error = %v, want ErrTooManyPages", knowledge.MaxPages+1, err)
	}

	code, stdout, stderr := runWith(bytes.NewReader(file(knowledge.MaxPages+1)), "drawio", "1048576")
	checkRefused(t, code, stdout, stderr, "too many pages")
}

func TestParseDrawioRefused(t *testing.T) {
	tests := []struct {
		name string
		file func(t *testing.T) string
		max  int64
		want error
	}{
		{name: "empty input", file: func(*testing.T) string { return "" }, want: knowledge.ErrUnparseable},
		{name: "garbage", file: func(*testing.T) string { return "not a diagram" }, want: knowledge.ErrUnparseable},
		{name: "other root element", file: func(*testing.T) string { return `<svg></svg>` }, want: knowledge.ErrUnparseable},
		{name: "unclosed mxfile", file: func(*testing.T) string { return `<mxfile><diagram name="a">` }, want: knowledge.ErrUnparseable},
		{
			name: "invalid base64",
			file: func(*testing.T) string { return mxfile(`<diagram name="a">!!!not base64!!!</diagram>`) },
			want: knowledge.ErrUnparseable,
		},
		{
			name: "base64 that is not deflate",
			file: func(*testing.T) string {
				return mxfile(`<diagram name="a">` + base64.StdEncoding.EncodeToString([]byte("\xff\xff\xff\xff")) + `</diagram>`)
			},
			want: knowledge.ErrUnparseable,
		},
		{
			name: "bad URL encoding",
			file: func(t *testing.T) string {
				return mxfile(`<diagram name="a">` + compressRaw(t, "%3CmxGraphModel%ZZ") + `</diagram>`)
			},
			want: knowledge.ErrUnparseable,
		},
		{
			name: "compressed XML that is not well formed",
			file: func(t *testing.T) string {
				return mxfile(`<diagram name="a">` + compressDiagram(t, `<mxGraphModel><root>`) + `</diagram>`)
			},
			want: knowledge.ErrUnparseable,
		},
		{
			name: "labels over the limit",
			file: func(*testing.T) string {
				return mxfile(`<diagram name="a"><mxGraphModel><root><mxCell value="` +
					strings.Repeat("x", 200) + `"/></root></mxGraphModel></diagram>`)
			},
			max:  100,
			want: knowledge.ErrTextTooLarge,
		},
		{
			name: "titles count toward the limit",
			file: func(*testing.T) string { return mxfile(`<diagram name="` + strings.Repeat("t", 101) + `"/>`) },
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
			pages, err := parseDrawio([]byte(tt.file(t)), maxText)
			if !errors.Is(err, tt.want) {
				t.Errorf("parseDrawio() = %q, %v, want error %v", pages, err, tt.want)
			}
		})
	}
}

func TestRunDrawio(t *testing.T) {
	file := mxfile(`<diagram name="Overview">` + compressDiagram(t, overviewModel) + `</diagram>`)
	code, stdout, stderr := runWith(strings.NewReader(file), "drawio", "100000")
	if code != 0 {
		t.Fatalf("Run() = %d, want 0 (stderr %q)", code, stderr)
	}
	want := `{"pages":[{"title":"Overview","text":"Web server\nPrimary database (SQLite)"}]}` + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}

	code, stdout, stderr = runWith(strings.NewReader(""), "drawio", "100000")
	checkRefused(t, code, stdout, stderr, "cannot be parsed")
}
