package extractor

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func init() {
	Register(string(knowledge.TypeDOCX), parseDOCX)
}

// docxDocument is the zip entry that holds a DOCX file's body.
const docxDocument = "word/document.xml"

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
func parseDOCX(data []byte, maxText int64) ([]Page, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("%w: not a zip archive", knowledge.ErrUnparseable)
	}
	var entry *zip.File
	for _, f := range zr.File {
		if f.Name == docxDocument {
			entry = f
			break
		}
	}
	if entry == nil {
		return nil, fmt.Errorf("%w: no %s", knowledge.ErrUnparseable, docxDocument)
	}
	rc, err := entry.Open()
	if err != nil {
		return nil, fmt.Errorf("%w: cannot open %s", knowledge.ErrUnparseable, docxDocument)
	}
	defer func() { _ = rc.Close() }()

	br := newBoundedReader(rc, maxText)
	text, err := docxText(br, maxText)
	if err != nil {
		if br.over() && !errors.Is(err, knowledge.ErrTextTooLarge) {
			return nil, knowledge.ErrTextTooLarge
		}
		return nil, err
	}
	if err := br.finish(); err != nil {
		return nil, err
	}
	return []Page{{Text: text}}, nil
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
func docxText(r io.Reader, maxText int64) (string, error) {
	dec := xml.NewDecoder(r)
	var (
		b          strings.Builder
		ns         string // the root's namespace, set at the root
		depth      int    // open elements, skipped ones excluded
		frames     []altFrame
		paragraphs int
		paraDepth  int  // open w:p elements
		paraBreak  bool // a nested w:p closed: the outer one's next text starts a line
		runDepth   int  // open w:r elements
		textDepth  int  // open w:t elements
	)
	// breakLine writes the newline a closed nested paragraph left before
	// the outer paragraph's next text.
	breakLine := func() {
		if paraBreak {
			b.WriteByte('\n')
			paraBreak = false
		}
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%w: malformed %s", knowledge.ErrUnparseable, docxDocument)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if ns == "" {
				if t.Name.Local != "document" || t.Name.Space != wordNS && t.Name.Space != wordStrictNS {
					return "", fmt.Errorf("%w: %s is not a WordprocessingML document", knowledge.ErrUnparseable, docxDocument)
				}
				ns = t.Name.Space
				depth++
				continue
			}
			if t.Name.Space == markupCompatNS && skipAlternate(t.Name.Local, depth, frames) {
				if err := dec.Skip(); err != nil {
					return "", fmt.Errorf("%w: malformed %s", knowledge.ErrUnparseable, docxDocument)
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
			switch t.Name.Local {
			case "p":
				if paragraphs > 0 {
					b.WriteByte('\n')
				}
				paragraphs++
				paraDepth++
				paraBreak = false
			case "r":
				runDepth++
			case "t":
				textDepth++
			case "tab":
				// A w:tab outside a run is a tab stop definition.
				if runDepth > 0 {
					breakLine()
					b.WriteByte('\t')
				}
			case "br", "cr":
				if runDepth > 0 {
					breakLine()
					b.WriteByte('\n')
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
				paraDepth--
				paraBreak = paraDepth > 0
			case "r":
				runDepth--
			case "t":
				textDepth--
			}
		case xml.CharData:
			if runDepth > 0 && textDepth > 0 && len(t) > 0 {
				breakLine()
				if int64(b.Len())+int64(len(t)) > maxText {
					return "", knowledge.ErrTextTooLarge
				}
				b.Write(t)
				if n := len(frames); n > 0 {
					frames[n-1].wroteText = true
				}
			}
		}
		if int64(b.Len()) > maxText {
			return "", knowledge.ErrTextTooLarge
		}
	}
	if ns == "" {
		return "", fmt.Errorf("%w: empty %s", knowledge.ErrUnparseable, docxDocument)
	}
	return b.String(), nil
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
