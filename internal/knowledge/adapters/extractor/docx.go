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

// parseDOCX returns a DOCX file as one untitled page (ADR 0008 §4). Each
// paragraph (w:p) is a line; inside a run, w:t is text, w:tab a tab and
// w:br or w:cr a newline. word/document.xml is read through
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
func docxText(r io.Reader, maxText int64) (string, error) {
	dec := xml.NewDecoder(r)
	var (
		b          strings.Builder
		ns         string // the root's namespace, set at the root
		paragraphs int
		runDepth   int // open w:r elements
		textDepth  int // open w:t elements
	)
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
			case "r":
				runDepth++
			case "t":
				textDepth++
			case "tab":
				// A w:tab outside a run is a tab stop definition.
				if runDepth > 0 {
					b.WriteByte('\t')
				}
			case "br", "cr":
				if runDepth > 0 {
					b.WriteByte('\n')
				}
			}
		case xml.EndElement:
			if t.Name.Space != ns {
				continue
			}
			switch t.Name.Local {
			case "r":
				runDepth--
			case "t":
				textDepth--
			}
		case xml.CharData:
			if runDepth > 0 && textDepth > 0 {
				if int64(b.Len())+int64(len(t)) > maxText {
					return "", knowledge.ErrTextTooLarge
				}
				b.Write(t)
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
