package extractor

import (
	"bytes"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func init() {
	Register(string(knowledge.TypeMarkdown), parseMarkdown)
}

// parseMarkdown returns a Markdown file as one untitled page holding its
// bytes as they are, with its ATX headings (markdownHeadings, ADR 0010 §1);
// an empty file gives one empty page. A file that is not
// valid UTF-8 or holds a NUL byte cannot be parsed (ADR 0008 §4).
func parseMarkdown(data []byte, maxText int64) ([]Page, error) {
	if int64(len(data)) > maxText {
		return nil, knowledge.ErrTextTooLarge
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, knowledge.ErrUnparseable
	}
	text := string(data)
	return []Page{{Text: text, Headings: markdownHeadings(text)}}, nil
}
