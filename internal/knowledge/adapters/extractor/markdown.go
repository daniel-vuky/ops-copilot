package extractor

import (
	"bytes"
	"fmt"
	"io"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func init() {
	Register(string(knowledge.TypeMarkdown), parseMarkdown)
}

// parseMarkdown returns a Markdown file as one untitled page holding its
// bytes as they are; an empty file gives one empty page. A file that is not
// valid UTF-8 or holds a NUL byte cannot be parsed (ADR 0008 §4).
func parseMarkdown(r io.Reader, maxText int64) ([]Page, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxText+1))
	if err != nil {
		return nil, fmt.Errorf("extractor: read markdown: %w", err)
	}
	if int64(len(data)) > maxText {
		return nil, knowledge.ErrTextTooLarge
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, knowledge.ErrUnparseable
	}
	return []Page{{Text: string(data)}}, nil
}
