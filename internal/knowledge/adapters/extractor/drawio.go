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

// stripTags removes HTML tags and comments from s in one pass, finding
// where each ends as the HTML tokenizer does, and writes a space for a
// block tag. In a tag, a quote opens a value only after an attribute name
// and '=', so a '>' inside it does not end the tag, while a stray quote,
// as in `class=a"b`, is ordinary. "<!-->" and "<!--->" are empty comments;
// any other comment ends at the first "-->" or "--!>", and one never
// closed runs to the end of s. "<?", "<!" other than "<!--", and "</" not
// followed by a letter start a bogus comment that ends at the first '>'.
// A '<' that starts none of these, as in "a < b", is kept; a tag or bogus
// comment that is never closed is kept as text from its '<', and scanning
// stops there.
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
		rest := s[i:]
		var end int
		switch {
		case strings.HasPrefix(rest, "<!--"):
			end = commentEnd(rest)
			if end < 0 {
				return b.String()
			}
		case isASCIILetter(rest[1]) || rest[1] == '/' && len(rest) > 2 && isASCIILetter(rest[2]):
			end = tagEnd(rest)
			if end >= 0 && blockTags[tagName(rest[1:end])] {
				b.WriteByte(' ')
			}
		default:
			end = strings.IndexByte(rest, '>')
		}
		if end < 0 {
			b.WriteString(rest)
			break
		}
		i += end
	}
	return b.String()
}

// commentEnd returns the index of the '>' that ends the comment at the
// start of s, which starts with "<!--", or -1 if it is never closed:
// the '>' of "<!-->" or "<!--->", else that of the first "-->" or "--!>"
// after the "<!--".
func commentEnd(s string) int {
	const open = len("<!--")
	switch {
	case strings.HasPrefix(s[open:], ">"):
		return open
	case strings.HasPrefix(s[open:], "->"):
		return open + 1
	}
	for i := open; i < len(s); i++ {
		if s[i] != '>' {
			continue
		}
		if i-2 >= open && s[i-2:i] == "--" || i-3 >= open && s[i-3:i] == "--!" {
			return i
		}
	}
	return -1
}

// tagState is a state of the HTML tokenizer inside a start or end tag.
// The "after attribute value (quoted)" and "self-closing start tag" states
// move on as "before attribute name" does, so they share it.
type tagState int

const (
	inTagName tagState = iota
	beforeAttrName
	inAttrName
	afterAttrName
	beforeAttrValue
	inQuotedValue
	inUnquotedValue
)

// tagEnd returns the index of the '>' that closes the start or end tag at
// the start of tag ("<" or "</" then a letter), or -1 if it is never
// closed. It follows the HTML tokenizer's tag and attribute states.
func tagEnd(tag string) int {
	start := 1
	if tag[1] == '/' {
		start = 2
	}
	state := inTagName
	var quote byte
	for i := start; i < len(tag); i++ {
		c := tag[i]
		if state == inQuotedValue {
			if c == quote {
				state = beforeAttrName
			}
			continue
		}
		if c == '>' {
			return i
		}
		switch state {
		case inTagName:
			if isHTMLSpace(c) || c == '/' {
				state = beforeAttrName
			}
		case beforeAttrName:
			if !isHTMLSpace(c) && c != '/' {
				state = inAttrName
			}
		case inAttrName:
			switch {
			case c == '=':
				state = beforeAttrValue
			case isHTMLSpace(c):
				state = afterAttrName
			case c == '/':
				state = beforeAttrName
			}
		case afterAttrName:
			switch {
			case c == '=':
				state = beforeAttrValue
			case c == '/':
				state = beforeAttrName
			case !isHTMLSpace(c):
				state = inAttrName
			}
		case beforeAttrValue:
			switch {
			case c == '"' || c == '\'':
				quote = c
				state = inQuotedValue
			case !isHTMLSpace(c):
				state = inUnquotedValue
			}
		case inUnquotedValue:
			if isHTMLSpace(c) {
				state = beforeAttrName
			}
		}
	}
	return -1
}

// isHTMLSpace reports whether c is white space between the parts of an
// HTML tag.
func isHTMLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// isASCIILetter reports whether c is an ASCII letter.
func isASCIILetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// startsTag reports whether c, after a '<', starts an HTML tag, comment or
// bogus comment.
func startsTag(c byte) bool {
	return c == '/' || c == '!' || c == '?' || isASCIILetter(c)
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
