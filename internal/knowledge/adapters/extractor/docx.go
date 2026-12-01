package extractor

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func init() {
	Register(string(knowledge.TypeDOCX), parseDOCX)
}

// docxDocument is the zip entry that holds a DOCX file's body.
const docxDocument = "word/document.xml"

// docxStyles is the zip entry that holds a DOCX file's styles.
const docxStyles = "word/styles.xml"

// maxBasedOn is how many w:basedOn steps a style's level is looked for
// (ADR 0010 §1).
const maxBasedOn = 16

// maxDocxStyles is how many paragraph styles of word/styles.xml are read; a
// file with more is treated as having no styles (ADR 0010 §1).
const maxDocxStyles = 10000

// bodyText is the outline level of a w:outlineLvl of 9: body text, which
// gives no heading and stops the lookup of a paragraph's level (ADR 0010
// §1).
const bodyText = -1

// docxTitleCap is the most bytes of a paragraph's own text kept for its
// heading title: enough for headingTitle to cut it to
// knowledge.MaxHeadingTitle bytes as it would the whole text.
const docxTitleCap = knowledge.MaxHeadingTitle + utf8.UTFMax

// The WordprocessingML namespaces of the w: elements: transitional, which
// Word writes by default, and Strict (ISO/IEC 29500 Strict).
const (
	wordNS       = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	wordStrictNS = "http://purl.oclc.org/ooxml/wordprocessingml/main"
)

// markupCompatNS is the namespace of mc:AlternateContent, mc:Choice and
// mc:Fallback, the same in transitional and Strict documents.
const markupCompatNS = "http://schemas.openxmlformats.org/markup-compatibility/2006"

// altFrame is an open mc:AlternateContent element.
type altFrame struct {
	depth       int  // element depth of the mc:AlternateContent
	choiceTaken bool // a Choice of this element was read
	wroteText   bool // w:t text was written inside this element
}

// parseDOCX returns a DOCX file as one untitled page (ADR 0008 §4). Each
// paragraph (w:p) is a line; inside a run, w:t is text, w:tab a tab and
// w:br or w:cr a newline. A paragraph nested in another one, as in a text
// box, is a line too, and the text of the outer paragraph after it starts
// a new line. Each mc:AlternateContent is read once: its
// first mc:Choice, and its mc:Fallback only when that Choice wrote no w:t
// text (a Choice that is only a w16se:symEx emoji, say); later Choices are
// skipped and Requires is not evaluated. word/document.xml is read through
// io.LimitReader(4×maxText+1) and an entry that inflates past four times
// the text limit is "text too large", even when its text is small (ADR
// 0008 §5). A file that is not a zip archive, has no word/document.xml,
// has a root other than w:document (transitional or Strict namespace) or
// holds malformed XML cannot be parsed.
//
// The page's headings are its heading paragraphs (ADR 0010 §1), each at the
// byte offset where its paragraph starts in the text, which they do not
// change. A paragraph's level comes from its own w:outlineLvl, else from
// its style (readDocxStyles); a w:outlineLvl of 9, body text, makes it no
// heading. Its title is its own text, trimmed and cut as
// headingTitle does; a nested paragraph's text is not part of it. A heading
// with an empty title is left out, levels above 6 become 6, and at most
// knowledge.MaxHeadings are kept, the first ones in the text.
func parseDOCX(data []byte, maxText int64) ([]Page, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("%w: not a zip archive", knowledge.ErrUnparseable)
	}
	var entry, stylesEntry *zip.File
	for _, f := range zr.File {
		switch {
		case f.Name == docxDocument && entry == nil:
			entry = f
		case f.Name == docxStyles && stylesEntry == nil:
			stylesEntry = f
		}
	}
	if entry == nil {
		return nil, fmt.Errorf("%w: no %s", knowledge.ErrUnparseable, docxDocument)
	}
	styles := readDocxStyles(stylesEntry, maxText)
	rc, err := entry.Open()
	if err != nil {
		return nil, fmt.Errorf("%w: cannot open %s", knowledge.ErrUnparseable, docxDocument)
	}
	defer func() { _ = rc.Close() }()

	br := newBoundedReader(rc, maxText)
	text, headings, err := docxText(br, maxText, styles)
	if err != nil {
		if br.over() && !errors.Is(err, knowledge.ErrTextTooLarge) {
			return nil, knowledge.ErrTextTooLarge
		}
		return nil, err
	}
	if err := br.finish(); err != nil {
		return nil, err
	}
	return []Page{{Text: text, Headings: headings}}, nil
}

// openPara is an open w:p of docxText.
type openPara struct {
	depth   int    // element depth of the w:p
	start   int    // byte offset in the text where its text starts
	inPPr   bool   // its own w:pPr is open
	style   string // its w:pStyle
	outline int    // its outlineLevel, 0 for none
	title   []byte // its own text, without leading white space, at most docxTitleCap bytes
}

// addTitle appends s, text of the paragraph's own, to its title.
func (p *openPara) addTitle(s []byte) {
	if len(p.title) == 0 {
		s = bytes.TrimLeftFunc(s, unicode.IsSpace)
	}
	if room := docxTitleCap - len(p.title); len(s) > room {
		s = s[:room]
	}
	p.title = append(p.title, s...)
}

// docxText returns the text of the WordprocessingML document read from r,
// and knowledge.ErrTextTooLarge as soon as it would pass maxText bytes. The
// root must be w:document in the transitional or the Strict namespace; the
// w: elements are matched in the root's namespace.
//
// A frame is kept for each open mc:AlternateContent (they nest). An mc:Choice
// or mc:Fallback counts only as a direct child of one; elsewhere it is an
// ordinary element and is read. Of a frame's children, the first Choice is
// read and every later one skipped; the Fallback is skipped when w:t text was
// written inside the frame, and read otherwise. Writing w:t text marks the
// innermost frame, and a closing frame passes its mark to its parent, so text
// of a nested AlternateContent also marks the Choices that contain it.
// Skipped subtrees are still read from r, so they count against its bound.
//
// It also returns the headings of the text, sorted by offset (see
// parseDOCX), with levels from styles where a paragraph has no w:outlineLvl
// of its own. Only w:pStyle and w:outlineLvl that are children of the
// paragraph's own w:pPr count, so the old properties of a tracked change
// (w:pPrChange) do not. Text, tabs and breaks go to the title of the
// innermost open paragraph; the newline that a nested paragraph leaves
// before the outer one's next text does not.
func docxText(r io.Reader, maxText int64, styles docxStyleSet) (string, []Heading, error) {
	dec := xml.NewDecoder(r)
	var (
		b          strings.Builder
		ns         string // the root's namespace, set at the root
		depth      int    // open elements, skipped ones excluded
		frames     []altFrame
		paragraphs int
		paras      []openPara // open w:p elements, innermost last
		paraBreak  bool       // a nested w:p closed: the outer one's next text starts a line
		runDepth   int        // open w:r elements
		textDepth  int        // open w:t elements
		headings   []Heading
	)
	// breakLine writes the newline a closed nested paragraph left before
	// the outer paragraph's next text.
	breakLine := func() {
		if paraBreak {
			b.WriteByte('\n')
			paraBreak = false
		}
	}
	// addTitle adds s to the title of the innermost open paragraph.
	addTitle := func(s []byte) {
		if n := len(paras); n > 0 {
			paras[n-1].addTitle(s)
		}
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", nil, fmt.Errorf("%w: malformed %s", knowledge.ErrUnparseable, docxDocument)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if ns == "" {
				if t.Name.Local != "document" || t.Name.Space != wordNS && t.Name.Space != wordStrictNS {
					return "", nil, fmt.Errorf("%w: %s is not a WordprocessingML document", knowledge.ErrUnparseable, docxDocument)
				}
				ns = t.Name.Space
				depth++
				continue
			}
			if t.Name.Space == markupCompatNS && skipAlternate(t.Name.Local, depth, frames) {
				if err := dec.Skip(); err != nil {
					return "", nil, fmt.Errorf("%w: malformed %s", knowledge.ErrUnparseable, docxDocument)
				}
				continue
			}
			depth++
			if t.Name.Space == markupCompatNS && t.Name.Local == "AlternateContent" {
				frames = append(frames, altFrame{depth: depth})
				continue
			}
			if t.Name.Space != ns {
				continue
			}
			var top *openPara
			if n := len(paras); n > 0 {
				top = &paras[n-1]
			}
			switch t.Name.Local {
			case "p":
				if paragraphs > 0 {
					b.WriteByte('\n')
				}
				paragraphs++
				paras = append(paras, openPara{depth: depth, start: b.Len()})
				paraBreak = false
			case "pPr":
				if top != nil && depth == top.depth+1 {
					top.inPPr = true
				}
			case "pStyle":
				if top != nil && top.inPPr && depth == top.depth+2 {
					top.style = wordAttr(t, ns, "val")
				}
			case "outlineLvl":
				if top != nil && top.inPPr && depth == top.depth+2 {
					top.outline = outlineLevel(wordAttr(t, ns, "val"))
				}
			case "r":
				runDepth++
			case "t":
				textDepth++
			case "tab":
				// A w:tab outside a run is a tab stop definition.
				if runDepth > 0 {
					breakLine()
					b.WriteByte('\t')
					addTitle([]byte{'\t'})
				}
			case "br", "cr":
				if runDepth > 0 {
					breakLine()
					b.WriteByte('\n')
					addTitle([]byte{'\n'})
				}
			}
		case xml.EndElement:
			if n := len(frames); n > 0 && frames[n-1].depth == depth {
				// The decoder matches end tags, so this closes the
				// mc:AlternateContent of the top frame.
				if n > 1 && frames[n-1].wroteText {
					frames[n-2].wroteText = true
				}
				frames = frames[:n-1]
			}
			depth--
			if t.Name.Space != ns {
				continue
			}
			switch t.Name.Local {
			case "p":
				// The decoder matches end tags, so this closes the
				// innermost open w:p.
				p := paras[len(paras)-1]
				paras = paras[:len(paras)-1]
				paraBreak = len(paras) > 0
				headings = addDocxHeading(headings, p, styles)
			case "pPr":
				// depth is already one less than the closing element's, so
				// a w:pPr child of the paragraph closes at its depth.
				if n := len(paras); n > 0 && depth == paras[n-1].depth {
					paras[n-1].inPPr = false
				}
			case "r":
				runDepth--
			case "t":
				textDepth--
			}
		case xml.CharData:
			if runDepth > 0 && textDepth > 0 && len(t) > 0 {
				breakLine()
				if int64(b.Len())+int64(len(t)) > maxText {
					return "", nil, knowledge.ErrTextTooLarge
				}
				b.Write(t)
				addTitle(t)
				if n := len(frames); n > 0 {
					frames[n-1].wroteText = true
				}
			}
		}
		if int64(b.Len()) > maxText {
			return "", nil, knowledge.ErrTextTooLarge
		}
	}
	if ns == "" {
		return "", nil, fmt.Errorf("%w: empty %s", knowledge.ErrUnparseable, docxDocument)
	}
	return b.String(), sortHeadings(headings), nil
}

// addDocxHeading appends the heading of the closed paragraph p to hs, when
// p is one. A paragraph closes after the paragraphs nested in it, so hs is
// not sorted; it is sorted and cut to knowledge.MaxHeadings whenever it
// reaches twice that, which keeps the first ones in the text and bounds
// memory.
func addDocxHeading(hs []Heading, p openPara, styles docxStyleSet) []Heading {
	level := p.outline
	if level == 0 {
		level = styles.level(p.style)
	}
	if level <= 0 {
		return hs
	}
	title := headingTitle(string(p.title))
	if title == "" {
		return hs
	}
	hs = append(hs, Heading{Offset: p.start, Level: min(level, maxHeadingLevel), Title: title})
	if len(hs) >= 2*knowledge.MaxHeadings {
		hs = sortHeadings(hs)
	}
	return hs
}

// sortHeadings sorts hs by offset and cuts it to knowledge.MaxHeadings.
// Paragraph offsets are distinct, so the order is total.
func sortHeadings(hs []Heading) []Heading {
	slices.SortFunc(hs, func(a, b Heading) int { return a.Offset - b.Offset })
	if len(hs) > knowledge.MaxHeadings {
		clear(hs[knowledge.MaxHeadings:])
		hs = hs[:knowledge.MaxHeadings]
	}
	return hs
}

// wordAttr returns the value of the attribute local in namespace ns of
// start, or "" when it has none.
func wordAttr(start xml.StartElement, ns, local string) string {
	for _, a := range start.Attr {
		if a.Name.Space == ns && a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// outlineLevel returns the heading level of a w:outlineLvl value: 0 to 8
// give 1 to 9, 9 gives bodyText, and anything else 0 for none.
func outlineLevel(val string) int {
	n, err := strconv.Atoi(val)
	switch {
	case err != nil || n < 0 || n > 9:
		return 0
	case n == 9:
		return bodyText
	}
	return n + 1
}

// styleNameLevel returns the heading level a style's w:name gives,
// compared without case: Title is 1, "heading 1" to "heading 9" are 1 to
// 9, and any other name 0 (ADR 0010 §1).
func styleNameLevel(name string) int {
	const prefix = "heading "
	switch {
	case strings.EqualFold(name, "Title"):
		return 1
	case len(name) == len(prefix)+1 && strings.EqualFold(name[:len(prefix)], prefix) &&
		name[len(prefix)] >= '1' && name[len(prefix)] <= '9':
		return int(name[len(prefix)] - '0')
	}
	return 0
}

// docxStyle is what a paragraph style of word/styles.xml says about levels.
type docxStyle struct {
	nameLevel    int    // from w:name, 0 for none
	outlineLevel int    // from w:pPr/w:outlineLvl (outlineLevel), 0 for none
	basedOn      string // the w:basedOn style id, "" for none
}

// docxStyleSet is the heading level of each paragraph style of a DOCX file,
// 0 for a style that gives none. The zero value has no styles.
type docxStyleSet struct {
	levels    map[string]int
	defaultID string // the default paragraph style
}

// level returns the heading level of the paragraph style id. A paragraph
// without a style, or with one that styles.xml does not define, has the
// default paragraph style, as in Word.
func (s docxStyleSet) level(id string) int {
	if lvl, ok := s.levels[id]; ok {
		return lvl
	}
	return s.levels[s.defaultID]
}

// readDocxStyles returns the paragraph style levels of word/styles.xml,
// read through the same decompression bound as word/document.xml (ADR 0008
// §5). When f is nil, cannot be read, inflates past the bound, holds
// malformed XML or a root other than w:styles, or has more than
// maxDocxStyles paragraph styles, it returns no styles and
// the file does not fail: only paragraph w:outlineLvl then makes headings
// (ADR 0010 §1).
func readDocxStyles(f *zip.File, maxText int64) docxStyleSet {
	if f == nil {
		return docxStyleSet{}
	}
	rc, err := f.Open()
	if err != nil {
		return docxStyleSet{}
	}
	defer func() { _ = rc.Close() }()
	br := newBoundedReader(rc, maxText)
	styles, defaultID, err := parseDocxStyles(br)
	if err != nil || br.finish() != nil {
		return docxStyleSet{}
	}
	levels := make(map[string]int, len(styles))
	for id := range styles {
		levels[id] = resolveStyleLevel(styles, id)
	}
	return docxStyleSet{levels: levels, defaultID: defaultID}
}

// resolveStyleLevel returns the level of style id: its name's, else its
// w:outlineLvl's, else its w:basedOn style's, followed at most maxBasedOn
// steps and never twice to the same style. A w:outlineLvl of 9 met on the
// way is body text: the style gives no heading and basedOn is not followed,
// so Word's "TOC Heading" (based on Heading 1, w:outlineLvl 9) is none.
func resolveStyleLevel(styles map[string]docxStyle, id string) int {
	var seen []string
	for range maxBasedOn + 1 {
		s, ok := styles[id]
		if !ok || slices.Contains(seen, id) {
			return 0
		}
		if s.nameLevel > 0 {
			return s.nameLevel
		}
		if s.outlineLevel == bodyText {
			return 0
		}
		if s.outlineLevel > 0 {
			return s.outlineLevel
		}
		seen = append(seen, id)
		id = s.basedOn
	}
	return 0
}

// parseDocxStyles returns the paragraph styles of word/styles.xml by id,
// and the id of the default paragraph style. The root must be w:styles in
// the transitional or the Strict namespace; only its w:style children of
// w:type paragraph (the default type) count, the first of each id. More
// than maxDocxStyles paragraph styles, duplicates included, is an error.
func parseDocxStyles(r io.Reader) (map[string]docxStyle, string, error) {
	dec := xml.NewDecoder(r)
	var (
		ns        string
		depth     int
		cur       *docxStyle // the open paragraph style, nil outside one
		curID     string
		isDefault bool
		inPPr     bool
		defaultID string
		count     int // paragraph styles read
	)
	styles := map[string]docxStyle{}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth == 1 {
				if t.Name.Local != "styles" || t.Name.Space != wordNS && t.Name.Space != wordStrictNS {
					return nil, "", errors.New("not a styles part")
				}
				ns = t.Name.Space
				continue
			}
			if t.Name.Space != ns {
				continue
			}
			switch {
			case depth == 2 && t.Name.Local == "style":
				if typ := wordAttr(t, ns, "type"); typ == "" || typ == "paragraph" {
					if count++; count > maxDocxStyles {
						return nil, "", errors.New("too many styles")
					}
					cur = &docxStyle{}
					curID = wordAttr(t, ns, "styleId")
					switch wordAttr(t, ns, "default") {
					case "1", "true", "on":
						isDefault = true
					}
				}
			case cur == nil:
			case depth == 3 && t.Name.Local == "name":
				cur.nameLevel = styleNameLevel(wordAttr(t, ns, "val"))
			case depth == 3 && t.Name.Local == "basedOn":
				cur.basedOn = wordAttr(t, ns, "val")
			case depth == 3 && t.Name.Local == "pPr":
				inPPr = true
			case depth == 4 && inPPr && t.Name.Local == "outlineLvl":
				cur.outlineLevel = outlineLevel(wordAttr(t, ns, "val"))
			}
		case xml.EndElement:
			switch {
			case depth == 3:
				inPPr = false
			case depth == 2 && cur != nil:
				if _, dup := styles[curID]; curID != "" && !dup {
					styles[curID] = *cur
					if isDefault && defaultID == "" {
						defaultID = curID
					}
				}
				cur, curID, isDefault = nil, "", false
			}
			depth--
		}
	}
	if ns == "" {
		return nil, "", errors.New("empty styles part")
	}
	return styles, defaultID, nil
}

// skipAlternate reports whether the mc: element local, opening at element
// depth depth+1, is to be skipped, and marks the top frame's Choice as taken
// when it reads one. Only a direct child of the innermost open
// mc:AlternateContent is a Choice or Fallback; any other is read.
func skipAlternate(local string, depth int, frames []altFrame) bool {
	n := len(frames)
	if n == 0 || frames[n-1].depth != depth {
		return false
	}
	top := &frames[n-1]
	switch local {
	case "Choice":
		if top.choiceTaken {
			return true
		}
		top.choiceTaken = true
	case "Fallback":
		// Schema order (Choices, then the Fallback) is assumed: a Fallback
		// before the Choices is read, and so is the first Choice after it.
		return top.wroteText
	}
	return false
}
