package extractor

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"strings"
	"unicode"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func init() {
	Register(string(knowledge.TypeDrawio), parseDrawio)
}

// errDrawio is the cause of a draw.io file that cannot be parsed.
var errDrawio = fmt.Errorf("%w: malformed draw.io file", knowledge.ErrUnparseable)

// parseDrawio returns a draw.io file as one page per <diagram>, titled with
// its name (ADR 0008 §4). A diagram's content is an inline <mxGraphModel>
// or, as draw.io saves it compressed, base64 of the raw deflate of the
// URL-encoded XML; the inflated diagram is bounded to four times maxText
// and one that passes it is "text too large" (ADR 0008 §5). The text of a
// page is its labels, one per line: the value of each mxCell and the label
// of each UserObject or object, with HTML tags stripped, entities decoded
// and white space collapsed. A file whose root is a bare <mxGraphModel> is
// one untitled page.
func parseDrawio(data []byte, maxText int64) ([]Page, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	root, err := firstStart(dec)
	if err != nil {
		return nil, err
	}
	budget := &textBudget{left: maxText}
	switch root.Name.Local {
	case "mxfile":
		return parseMxfile(dec, budget, maxText)
	case "mxGraphModel":
		pt := &pageText{budget: budget}
		if err := labelsUntilEnd(dec, pt); err != nil {
			return nil, err
		}
		return []Page{{Text: pt.String()}}, nil
	default:
		return nil, errDrawio
	}
}

// firstStart returns the first start element read from dec, skipping the
// declaration, comments and white space before it.
func firstStart(dec *xml.Decoder) (xml.StartElement, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return xml.StartElement{}, errDrawio
		}
		if se, ok := tok.(xml.StartElement); ok {
			return se, nil
		}
	}
}

// parseMxfile reads the diagrams of an <mxfile> whose start was just read
// from dec, up to its end.
func parseMxfile(dec *xml.Decoder, budget *textBudget, maxText int64) ([]Page, error) {
	pages := []Page{}
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, errDrawio
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != "diagram" {
				if err := dec.Skip(); err != nil {
					return nil, errDrawio
				}
				continue
			}
			if len(pages) == knowledge.MaxPages {
				return nil, knowledge.ErrTooManyPages
			}
			page, err := parseDiagram(dec, t, budget, maxText)
			if err != nil {
				return nil, err
			}
			pages = append(pages, page)
		case xml.EndElement:
			return pages, nil
		}
	}
}

// parseDiagram reads one <diagram> whose start was just read from dec, up
// to its end, and returns it as a page.
func parseDiagram(dec *xml.Decoder, start xml.StartElement, budget *textBudget, maxText int64) (Page, error) {
	title := attr(start, "name")
	if err := budget.take(len(title)); err != nil {
		return Page{}, err
	}
	pt := &pageText{budget: budget}
	var encoded strings.Builder
	inline := false
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return Page{}, errDrawio
		}
		switch t := tok.(type) {
		case xml.StartElement:
			inline = true
			depth++
			if err := pt.element(t); err != nil {
				return Page{}, err
			}
		case xml.EndElement:
			if depth == 0 {
				if !inline {
					if err := inflateDiagram(encoded.String(), pt, maxText); err != nil {
						return Page{}, err
					}
				}
				return Page{Title: title, Text: pt.String()}, nil
			}
			depth--
		case xml.CharData:
			if depth == 0 {
				encoded.Write(t)
			}
		}
	}
}

// inflateDiagram decodes a compressed diagram and adds its labels to pt.
// The inflated stream is bounded to four times maxText.
func inflateDiagram(encoded string, pt *pageText, maxText int64) error {
	encoded = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, encoded)
	if encoded == "" {
		return nil
	}
	zr := flate.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded)))
	defer func() { _ = zr.Close() }()
	br := newBoundedReader(zr, maxText)

	if err := inflatedLabels(br, pt); err != nil {
		if br.over() && !errors.Is(err, knowledge.ErrTextTooLarge) {
			return knowledge.ErrTextTooLarge
		}
		return err
	}
	return br.finish()
}

// inflatedLabels parses the inflated diagram read from r, URL-encoded or
// not, and adds its labels to pt.
func inflatedLabels(r io.Reader, pt *pageText) error {
	buf := bufio.NewReader(r)
	first, err := skipBOMAndSpace(buf)
	if err != nil {
		return errDrawio
	}
	var src io.Reader = buf
	if first != '<' {
		src = &percentDecoder{r: buf}
	}
	dec := xml.NewDecoder(src)
	root, err := firstStart(dec)
	if err != nil {
		return err
	}
	if err := pt.element(root); err != nil {
		return err
	}
	return labelsUntilEnd(dec, pt)
}

// utf8BOM is the byte order mark some tools write before XML.
const utf8BOM = "\xef\xbb\xbf"

// skipBOMAndSpace discards a UTF-8 byte order mark and XML white space at
// the start of buf and returns the first byte left, unread.
func skipBOMAndSpace(buf *bufio.Reader) (byte, error) {
	if head, _ := buf.Peek(len(utf8BOM)); string(head) == utf8BOM {
		if _, err := buf.Discard(len(utf8BOM)); err != nil {
			return 0, err
		}
	}
	for {
		head, err := buf.Peek(1)
		if err != nil {
			return 0, err
		}
		switch head[0] {
		case ' ', '\t', '\r', '\n':
			if _, err := buf.Discard(1); err != nil {
				return 0, err
			}
		default:
			return head[0], nil
		}
	}
}

// labelsUntilEnd reads dec up to the end of the element whose start was
// just read, adding the label of every element inside it to pt.
func labelsUntilEnd(dec *xml.Decoder, pt *pageText) error {
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return errDrawio
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if err := pt.element(t); err != nil {
				return err
			}
		case xml.EndElement:
			if depth == 0 {
				return nil
			}
			depth--
		}
	}
}

// attr returns the value of the attribute name of se without a namespace,
// or "".
func attr(se xml.StartElement, name string) string {
	for _, a := range se.Attr {
		if a.Name.Space == "" && a.Name.Local == name {
			return a.Value
		}
	}
	return ""
}

// textBudget counts the text bytes a file may still hold.
type textBudget struct{ left int64 }

// take spends n bytes and returns knowledge.ErrTextTooLarge once the budget
// is overspent.
func (b *textBudget) take(n int) error {
	b.left -= int64(n)
	if b.left < 0 {
		return knowledge.ErrTextTooLarge
	}
	return nil
}

// pageText collects the labels of one diagram page, one per line.
type pageText struct {
	b      strings.Builder
	budget *textBudget
}

// element adds the label of se, if it is an element that carries one.
func (p *pageText) element(se xml.StartElement) error {
	switch se.Name.Local {
	case "mxCell":
		return p.add(attr(se, "value"))
	case "UserObject", "object":
		return p.add(attr(se, "label"))
	}
	return nil
}

// add appends label, cleaned, as a line; an empty label is skipped. It
// returns knowledge.ErrTextTooLarge as soon as the cleaned label passes
// what is left of the budget.
func (p *pageText) add(label string) error {
	sep := 0
	if p.b.Len() > 0 {
		sep = 1
	}
	label, ok := cleanLabel(label, p.budget.left-int64(sep))
	if !ok {
		return knowledge.ErrTextTooLarge
	}
	if label == "" {
		return nil
	}
	if err := p.budget.take(sep + len(label)); err != nil {
		return err
	}
	if p.b.Len() > 0 {
		p.b.WriteByte('\n')
	}
	p.b.WriteString(label)
	return nil
}

func (p *pageText) String() string { return p.b.String() }

// cleanLabel strips HTML tags from a label, decodes its entities and
// collapses its white space, so a label fits on one line. It reports false
// as soon as the cleaned label would pass limit bytes.
func cleanLabel(s string, limit int64) (string, bool) {
	return collapseSpace(html.UnescapeString(stripTags(s)), limit)
}

// collapseSpace trims s and replaces each run of white space in it with
// one space, in one pass. It reports false as soon as the result would
// pass limit bytes.
func collapseSpace(s string, limit int64) (string, bool) {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
		if int64(b.Len()) > limit {
			return "", false
		}
	}
	return b.String(), true
}

// blockTags are the HTML elements whose tags separate words in a label.
var blockTags = map[string]bool{
	"br": true, "div": true, "p": true, "li": true, "ul": true, "ol": true,
	"tr": true, "td": true, "th": true, "table": true, "hr": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
}

// stripTags removes HTML tags and comments from s, writing a space for a
// block tag. A '>' inside a quoted attribute value does not end a tag. A
// '<' that does not start a tag, as in "a < b", is kept, and so is a tag
// that is never closed; a comment that is never closed runs to the end.
func stripTags(s string) string {
	if !strings.Contains(s, "<") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '<' || i+1 == len(s) || !startsTag(s[i+1]) {
			b.WriteByte(s[i])
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			end := strings.Index(s[i+len("<!--"):], "-->")
			if end < 0 {
				break
			}
			i += len("<!--") + end + len("-->") - 1
			continue
		}
		end := tagEnd(s[i:])
		if end < 0 {
			b.WriteString(s[i:])
			break
		}
		if blockTags[tagName(s[i+1:i+end])] {
			b.WriteByte(' ')
		}
		i += end
	}
	return b.String()
}

// tagEnd returns the index of the '>' that closes the tag at the start of
// tag, skipping single- and double-quoted attribute values, or -1.
func tagEnd(tag string) int {
	var quote byte
	for i := 1; i < len(tag); i++ {
		c := tag[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i
		}
	}
	return -1
}

// startsTag reports whether c, after a '<', starts an HTML tag.
func startsTag(c byte) bool {
	return c == '/' || c == '!' || c == '?' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

// tagName returns the lower-case name of the tag whose text between '<'
// and '>' is tag.
func tagName(tag string) string {
	tag = strings.TrimPrefix(tag, "/")
	end := strings.IndexFunc(tag, func(r rune) bool {
		return r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if end >= 0 {
		tag = tag[:end]
	}
	return strings.ToLower(tag)
}

// percentDecoder decodes the %XX escapes of encodeURIComponent while
// reading, so an inflated diagram is never held twice in memory.
type percentDecoder struct {
	r io.ByteReader
}

// errBadEscape is returned for a '%' not followed by two hex digits.
var errBadEscape = errors.New("bad URL escape")

func (d *percentDecoder) Read(p []byte) (int, error) {
	for n := range p {
		c, err := d.r.ReadByte()
		if err != nil {
			return n, err
		}
		if c == '%' {
			hi, err1 := d.r.ReadByte()
			lo, err2 := d.r.ReadByte()
			if err1 != nil || err2 != nil || !isHex(hi) || !isHex(lo) {
				return n, errBadEscape
			}
			c = unhex(hi)<<4 | unhex(lo)
		}
		p[n] = c
	}
	return len(p), nil
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c <= 'F':
		return c - 'A' + 10
	default:
		return c - 'a' + 10
	}
}
