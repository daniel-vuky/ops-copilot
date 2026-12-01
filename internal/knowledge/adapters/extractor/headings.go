package extractor

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// maxHeadingLevel is the deepest heading level the child sends; deeper
// levels become it (ADR 0010 §1).
const maxHeadingLevel = knowledge.MaxHeadingLevel

// byteOrderMark is U+FEFF in UTF-8. A Markdown file that starts with it is
// read as if it were absent (ADR 0010 §1).
const byteOrderMark = "\uFEFF"

// markdownHeadings returns the ATX headings of a Markdown text, in order
// and at most knowledge.MaxHeadings of them (ADR 0010 §1):
//   - a heading is a line of up to 3 spaces, 1 to 6 '#', then a space, a
//     tab or the end of the line; its title is the rest of the line without
//     a closing run of '#' that follows a space or tab, trimmed and cut to
//     knowledge.MaxHeadingTitle bytes; a heading with an empty title is
//     left out;
//   - lines inside a fenced code block are not headings; an unclosed fence
//     runs to the end of the text;
//   - front matter, from a first line "---" to the next "---" line, is
//     skipped; without that closing line there is none;
//   - a leading byte-order mark and the '\r' of CRLF line ends are read as
//     if absent.
//
// Offset is the byte index in text where the heading's line starts.
// Trailing spaces and tabs are ignored on a closing fence and on a front
// matter line, as on a heading line.
func markdownHeadings(text string) []Heading {
	pos := 0
	if strings.HasPrefix(text, byteOrderMark) {
		pos = len(byteOrderMark)
	}
	pos = skipFrontMatter(text, pos)

	var hs []Heading
	var fenceChar byte
	var fenceLen int // 0 when no fence is open
	for pos < len(text) && len(hs) < knowledge.MaxHeadings {
		line, next := nextLine(text, pos)
		switch {
		case fenceLen > 0:
			if closesFence(line, fenceChar, fenceLen) {
				fenceLen = 0
			}
		default:
			if c, n, ok := opensFence(line); ok {
				fenceChar, fenceLen = c, n
			} else if level, title, ok := atxHeading(line); ok {
				if title = headingTitle(title); title != "" {
					hs = append(hs, Heading{Offset: pos, Level: level, Title: title})
				}
			}
		}
		pos = next
	}
	return hs
}

// nextLine returns the line of text that starts at pos, without its "\n"
// or "\r\n", and the start of the next line.
func nextLine(text string, pos int) (line string, next int) {
	end := strings.IndexByte(text[pos:], '\n')
	if end < 0 {
		line, next = text[pos:], len(text)
	} else {
		line, next = text[pos:pos+end], pos+end+1
	}
	return strings.TrimSuffix(line, "\r"), next
}

// skipFrontMatter returns the start of the line after the front matter
// that begins at pos, or pos when there is none.
func skipFrontMatter(text string, pos int) int {
	line, next := nextLine(text, pos)
	if !isFrontMatterLine(line) {
		return pos
	}
	for p := next; p < len(text); {
		line, p = nextLine(text, p)
		if isFrontMatterLine(line) {
			return p
		}
	}
	return pos
}

// isFrontMatterLine reports whether line opens or closes front matter.
func isFrontMatterLine(line string) bool {
	return strings.TrimRight(line, " \t") == "---"
}

// cutIndent returns line without up to 3 leading spaces, and false when it
// has 4 or more.
func cutIndent(line string) (string, bool) {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
		if n > 3 {
			return "", false
		}
	}
	return line[n:], true
}

// runOf returns the number of leading c bytes in s.
func runOf(s string, c byte) int {
	n := 0
	for n < len(s) && s[n] == c {
		n++
	}
	return n
}

// opensFence reports whether line opens a fenced code block: up to 3
// spaces, then at least three backticks or tildes. A backtick fence does
// not open when the rest of its line holds another backtick (ADR 0010 §1).
// It returns the fence's character and the length of its run.
func opensFence(line string) (byte, int, bool) {
	rest, ok := cutIndent(line)
	if !ok || rest == "" || (rest[0] != '`' && rest[0] != '~') {
		return 0, 0, false
	}
	c := rest[0]
	n := runOf(rest, c)
	if n < 3 || (c == '`' && strings.IndexByte(rest[n:], '`') >= 0) {
		return 0, 0, false
	}
	return c, n, true
}

// closesFence reports whether line closes a fence of n c characters: up to
// 3 spaces, at least n c characters, followed only by spaces or tabs.
func closesFence(line string, c byte, n int) bool {
	rest, ok := cutIndent(line)
	if !ok {
		return false
	}
	m := runOf(rest, c)
	return m >= n && strings.TrimRight(rest[m:], " \t") == ""
}

// atxHeading returns the level and the raw title of an ATX heading line.
func atxHeading(line string) (int, string, bool) {
	rest, ok := cutIndent(line)
	if !ok {
		return 0, "", false
	}
	level := runOf(rest, '#')
	if level < 1 || level > maxHeadingLevel {
		return 0, "", false
	}
	title := rest[level:]
	if title != "" && title[0] != ' ' && title[0] != '\t' {
		return 0, "", false
	}
	title = strings.TrimRight(title, " \t")
	// A closing run of '#' counts only after a space or tab. title starts
	// with one when it is not empty, so a run never takes all of it.
	if end := len(title) - len(strings.TrimRight(title, "#")); end > 0 {
		if j := len(title) - end; j > 0 && (title[j-1] == ' ' || title[j-1] == '\t') {
			title = title[:j]
		}
	}
	return level, title, true
}

// headingTitle returns title without surrounding white space and cut to
// knowledge.MaxHeadingTitle bytes at a UTF-8 boundary (ADR 0010 §1).
func headingTitle(title string) string {
	title = cutUTF8(strings.TrimSpace(title), knowledge.MaxHeadingTitle)
	return strings.TrimRightFunc(title, unicode.IsSpace)
}

// cutUTF8 returns s cut to at most n bytes so that no character is split:
// the cut moves back over at most utf8.UTFMax-1 continuation bytes.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := n; i > 0 && i > n-utf8.UTFMax; i-- {
		if utf8.RuneStart(s[i]) {
			return s[:i]
		}
	}
	return s[:n]
}
