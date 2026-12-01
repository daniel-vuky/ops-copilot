package extractor

import (
	"reflect"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func TestMarkdownHeadings(t *testing.T) {
	// A 2,000-byte title whose byte 1,000 is inside a two-byte character.
	long := "a" + strings.Repeat("é", 999) + "b"
	tests := []struct {
		name string
		text string
		want []Heading
	}{
		{"levels and closing run", "# A\ntext\n## B ##\n", []Heading{{0, 1, "A"}, {9, 2, "B"}}},
		{"three spaces of indent", "   ### C", []Heading{{0, 3, "C"}}},
		{"four spaces is code", "    # code", nil},
		{"tab indent is not a heading", "\t# code", nil},
		{"no space after the run", "#NoSpace", nil},
		{"run alone has an empty title", "#", nil},
		{"only a closing run", "# ##", nil},
		{"only white space", "##   \t", nil},
		{"tab after the run", "#\tTab", []Heading{{0, 1, "Tab"}}},
		{"level 6", "###### Six", []Heading{{0, 6, "Six"}}},
		{"seven is not a heading", "####### Seven", nil},
		{"closing run needs a space before it", "# A#", []Heading{{0, 1, "A#"}}},
		{"closing run must end the line", "# A ## b", []Heading{{0, 1, "A ## b"}}},
		{"escaped hash is not a closing run", `# A \#`, []Heading{{0, 1, `A \#`}}},
		{"surrounding white space trimmed", "#   A  \t", []Heading{{0, 1, "A"}}},
		{"fenced code is skipped", "```\n# no\n```\n# yes", []Heading{{13, 1, "yes"}}},
		{"fence with info string", "```go\n# no\n```\n# yes", []Heading{{15, 1, "yes"}}},
		{"indented fence", "   ~~~\n# no\n   ~~~\n# yes", []Heading{{19, 1, "yes"}}},
		{"shorter close does not close", "~~~~\n# no\n~~~\n# still no", nil},
		{"other character does not close", "~~~\n```\n# no", nil},
		{"close with text does not close", "```\n``` x\n# no", nil},
		{"longer close closes", "```\n# no\n`````\n# yes", []Heading{{15, 1, "yes"}}},
		{"two characters are not a fence", "``\n# yes", []Heading{{3, 1, "yes"}}},
		{"four spaces is not a fence", "    ```\n# yes", []Heading{{8, 1, "yes"}}},
		{"unclosed fence runs to the end", "# a\n```\n# b\n# c", []Heading{{0, 1, "a"}}},
		{"close with trailing spaces and tabs closes", "```\n# no\n``` \t\n# yes", []Heading{{15, 1, "yes"}}},
		{"backtick fence with a backtick after it does not open", "```x```\n# yes", []Heading{{8, 1, "yes"}}},
		{"tilde fence may hold backticks", "~~~x`y\n# no", nil},
		{"front matter lines with trailing white space", "--- \n# c\n---\t\n# T", []Heading{{14, 1, "T"}}},
		{"front matter is skipped", "---\n# c\n---\n# T", []Heading{{12, 1, "T"}}},
		{"no closing line, no front matter", "---\n# c\n", []Heading{{4, 1, "c"}}},
		{"front matter only on the first line", "x\n---\n# c\n---\n# T", []Heading{{6, 1, "c"}, {14, 1, "T"}}},
		{"BOM and CRLF", "\uFEFF# A\r\nx\r\n# B\r\n", []Heading{{3, 1, "A"}, {11, 1, "B"}}},
		{"BOM before front matter", "\uFEFF---\r\n# c\r\n---\r\n# T", []Heading{{18, 1, "T"}}},
		{"CRLF closing run", "## B ##\r\n", []Heading{{0, 2, "B"}}},
		{"empty text", "", nil},
		{"long title is cut at a character", "# " + long, []Heading{{0, 1, "a" + strings.Repeat("é", 499)}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := markdownHeadings(tt.text)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("markdownHeadings(%q) = %+v, want %+v", tt.text, got, tt.want)
			}
			for _, h := range got {
				lineStart := h.Offset == 0 || tt.text[h.Offset-1] == '\n' ||
					(h.Offset == len("\uFEFF") && strings.HasPrefix(tt.text, "\uFEFF"))
				if !lineStart {
					t.Errorf("offset %d is not a line start in %q", h.Offset, tt.text)
				}
			}
		})
	}
}

func TestParseMarkdownHeadingsCap(t *testing.T) {
	text := strings.Repeat("# h\n", knowledge.MaxHeadings+1)
	pages, err := parseMarkdown([]byte(text), int64(len(text)))
	if err != nil {
		t.Fatalf("parseMarkdown: %v", err)
	}
	if len(pages) != 1 || pages[0].Text != text {
		t.Fatalf("pages = %d, want one page holding the file", len(pages))
	}
	hs := pages[0].Headings
	if len(hs) != knowledge.MaxHeadings {
		t.Fatalf("got %d headings, want %d", len(hs), knowledge.MaxHeadings)
	}
	if last := hs[len(hs)-1]; last.Offset != 4*(knowledge.MaxHeadings-1) {
		t.Errorf("last heading at %d, want %d", last.Offset, 4*(knowledge.MaxHeadings-1))
	}
}
