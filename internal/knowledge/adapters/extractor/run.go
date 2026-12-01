// Package extractor is the extraction child of ADR 0008 §5: the body of
// "ops-copilot extract <type> <max text bytes>". It reads one file from
// stdin, parses it with the ParseFunc registered for its type, and writes
// its pages to stdout as one JSON object. It reads no configuration, opens
// no database and is given no path.
package extractor

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// Exit statuses of the child (ADR 0008 §5).
const (
	exitOK      = 0
	exitError   = 1
	exitUsage   = 2
	exitRefused = 3
)

// usage is printed to stderr for bad arguments or an unknown type.
const usage = "usage: ops-copilot extract <type> <max text bytes>"

// Page is one page of a file's text. Title is empty for a page without one.
// Headings are the page's headings in the order of their offsets, omitted
// from the output when there are none (ADR 0010 §1).
type Page struct {
	Title    string    `json:"title"`
	Text     string    `json:"text"`
	Headings []Heading `json:"headings,omitempty"`
}

// Heading is one heading of a page in the child's output (ADR 0010 §1).
// Offset is the byte offset in the page's text where the heading's line or
// paragraph starts; Level is 1 to 6; Title is the heading's text without
// surrounding white space.
type Heading struct {
	Offset int    `json:"offset"`
	Level  int    `json:"level"`
	Title  string `json:"title"`
}

// ParseFunc parses one file of its type into pages.
//
// data is the whole file, already bounded by Run to at most maxText bytes;
// a parser must not modify it. maxText is the text limit in bytes, titles
// included; a parser stops as soon as it knows the limit is passed, or that
// the file has more than knowledge.MaxPages pages, and returns an error
// wrapping knowledge.ErrTextTooLarge or knowledge.ErrTooManyPages. Any other error
// means the file cannot be parsed. A parser bounds the decompression it
// controls to four times maxText (ADR 0008 §5). Run drops NUL characters,
// replaces invalid UTF-8, keeps heading offsets valid, applies the heading
// limits and checks both limits again on what is returned (clean).
// A panic in a parser is recovered and the file refused as "cannot be
// parsed".
type ParseFunc func(data []byte, maxText int64) ([]Page, error)

var (
	registryMu sync.RWMutex
	registry   = map[string]ParseFunc{}
)

// Register makes fn the parser of typ. It is meant to be called from an
// init function, and panics when fn is nil or typ already has a parser.
func Register(typ string, fn ParseFunc) {
	registryMu.Lock()
	defer registryMu.Unlock()
	if fn == nil {
		panic("extractor: Register of a nil ParseFunc for " + strconv.Quote(typ))
	}
	if _, dup := registry[typ]; dup {
		panic("extractor: Register called twice for " + strconv.Quote(typ))
	}
	registry[typ] = fn
}

// lookup returns the parser of typ, if one is registered.
func lookup(typ string) (ParseFunc, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	fn, ok := registry[typ]
	return fn, ok
}

// output is the one JSON object the child writes on success.
type output struct {
	Pages []Page `json:"pages"`
}

// Run is the extraction child. args are "<type> <max text bytes>"; the
// limit is a positive decimal integer. It returns the exit status:
//   - 0 after writing {"pages":[{"title":…,"text":…,"headings":[…]}]} to
//     stdout, without HTML escaping; "headings" is left out of a page that
//     has none (ADR 0010 §1);
//   - 3 for a refused file, with exactly one of "cannot be parsed", "text
//     too large" or "too many pages" as a line on stderr;
//   - 2 for bad arguments or a type with no registered parser, with a usage
//     line on stderr;
//   - 1 when stdin cannot be read or stdout cannot be written.
//
// It reads at most max+1 bytes of stdin; a file larger than max is refused
// as "text too large". The reason is fixed text and never quotes the file.
func Run(stdin io.Reader, stdout, stderr io.Writer, args []string) int {
	if len(args) != 2 {
		_, _ = fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	maxText, ok := parseLimit(args[1])
	if !ok {
		_, _ = fmt.Fprintln(stderr, usage)
		return exitUsage
	}
	parse, ok := lookup(args[0])
	if !ok {
		_, _ = fmt.Fprintln(stderr, usage)
		return exitUsage
	}

	data, err := io.ReadAll(io.LimitReader(stdin, maxText+1))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "extract: cannot read the file")
		return exitError
	}
	if int64(len(data)) > maxText {
		return refuse(stderr, knowledge.ErrTextTooLarge)
	}

	pages, err := safeParse(parse, data, maxText)
	if err != nil {
		return refuse(stderr, err)
	}
	pages, err = clean(pages, maxText)
	if err != nil {
		return refuse(stderr, err)
	}

	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(output{Pages: pages}); err != nil {
		_, _ = fmt.Fprintln(stderr, "extract: cannot write the pages")
		return exitError
	}
	return exitOK
}

// safeParse calls parse and turns a panic into knowledge.ErrUnparseable.
// The recovered value is dropped: it may quote the file.
func safeParse(parse ParseFunc, data []byte, maxText int64) (pages []Page, err error) {
	defer func() {
		if recover() != nil {
			pages, err = nil, knowledge.ErrUnparseable
		}
	}()
	return parse(data, maxText)
}

// parseLimit parses the text limit: decimal digits only, positive, and
// below math.MaxInt64 so that the stdin bound max+1 does not overflow.
func parseLimit(s string) (int64, bool) {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 || n == math.MaxInt64 {
		return 0, false
	}
	return n, true
}

// clean returns pages with NUL characters dropped and invalid UTF-8
// replaced in every title and text, never nil, and checks the page and
// text limits on the result.
//
// It moves each heading's offset with the text, so that it still points at
// the same line (ADR 0010 §1). It drops a heading whose offset is outside
// the text, inside a character or not past the previous heading's, or
// whose level is below 1, and makes a deeper level than 6 a 6. It cleans,
// trims and cuts each title to knowledge.MaxHeadingTitle bytes, drops a
// heading whose title is then empty, and keeps at most
// knowledge.MaxHeadings headings in all. Heading titles do not count in
// the text limit. A page without headings is cleaned by cleanText alone.
func clean(pages []Page, maxText int64) ([]Page, error) {
	if len(pages) > knowledge.MaxPages {
		return nil, knowledge.ErrTooManyPages
	}
	out := make([]Page, 0, len(pages))
	var size int64
	room := knowledge.MaxHeadings
	for _, p := range pages {
		p.Title = cleanText(p.Title)
		if len(p.Headings) == 0 {
			p.Text = cleanText(p.Text)
		} else {
			hs := orderedHeadings(p.Headings, len(p.Text))
			offsets := make([]int, len(hs))
			for i, h := range hs {
				offsets[i] = h.Offset
			}
			p.Text, offsets = cleanTextOffsets(p.Text, offsets)
			p.Headings = cleanHeadings(hs, offsets, room)
			room -= len(p.Headings)
		}
		size += int64(len(p.Title)) + int64(len(p.Text))
		if size > maxText {
			return nil, knowledge.ErrTextTooLarge
		}
		out = append(out, p)
	}
	return out, nil
}

// orderedHeadings returns the headings of hs whose offset is between 0 and
// n and past the previous kept one's, in a new slice.
func orderedHeadings(hs []Heading, n int) []Heading {
	out := make([]Heading, 0, len(hs))
	prev := -1
	for _, h := range hs {
		if h.Offset > prev && h.Offset <= n {
			out = append(out, h)
			prev = h.Offset
		}
	}
	return out
}

// cleanHeadings returns at most room of hs, each at its offset in offsets
// (-1 for a dropped one), with the rules of clean. It returns nil when none
// is kept.
func cleanHeadings(hs []Heading, offsets []int, room int) []Heading {
	var out []Heading
	prev := -1
	for i, h := range hs {
		if len(out) >= room {
			break
		}
		off := offsets[i]
		if off <= prev || h.Level < 1 {
			continue
		}
		title := headingTitle(cleanText(h.Title))
		if title == "" {
			continue
		}
		out = append(out, Heading{Offset: off, Level: min(h.Level, maxHeadingLevel), Title: title})
		prev = off
	}
	return out
}

// cleanText drops NUL characters from s and replaces each run of invalid
// UTF-8 with U+FFFD, so the JSON encoder writes s as it is measured.
func cleanText(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.ToValidUTF8(s, "\uFFFD")
}

// cleanTextOffsets returns cleanText(s) and each byte offset of offsets
// moved to the same place in it. offsets must strictly increase and lie
// between 0 and len(s); it is not modified. The moved offsets never
// decrease, and two may become equal. An offset on a dropped NUL moves to
// what follows it; one inside a run of invalid UTF-8 moves to the start of
// its U+FFFD; one inside a valid character becomes -1.
func cleanTextOffsets(s string, offsets []int) (string, []int) {
	s, offsets = dropNUL(s, offsets)
	return replaceInvalid(s, offsets)
}

// dropNUL returns s without NUL bytes, and offsets, sorted and within s,
// each moved back by the NUL bytes before it.
func dropNUL(s string, offsets []int) (string, []int) {
	out := make([]int, len(offsets))
	if strings.IndexByte(s, 0) < 0 {
		copy(out, offsets)
		return s, out
	}
	var b strings.Builder
	b.Grow(len(s))
	j := 0
	for i := 0; i <= len(s); i++ {
		for ; j < len(offsets) && offsets[j] == i; j++ {
			out[j] = b.Len()
		}
		if i < len(s) && s[i] != 0 {
			b.WriteByte(s[i])
		}
	}
	return b.String(), out
}

// replaceInvalid returns s with each run of invalid UTF-8 replaced by one
// U+FFFD, as strings.ToValidUTF8 does, and offsets, which never decrease
// and lie within s, moved with it. An offset inside a valid character
// becomes -1.
func replaceInvalid(s string, offsets []int) (string, []int) {
	out := make([]int, len(offsets))
	if utf8.ValidString(s) {
		for i, off := range offsets {
			out[i] = -1
			if off == len(s) || utf8.RuneStart(s[off]) {
				out[i] = off
			}
		}
		return s, out
	}
	var b strings.Builder
	b.Grow(len(s) + utf8.UTFMax)
	j := 0
	invalid := false // the previous byte ended a run of invalid UTF-8
	runStart := 0    // where the current run's U+FFFD starts in b
	for i := 0; i < len(s); {
		width, valid := 1, true
		if s[i] >= utf8.RuneSelf {
			_, width = utf8.DecodeRuneInString(s[i:])
			valid = width > 1
		}
		at := b.Len()
		if !valid && invalid {
			at = runStart
		}
		for ; j < len(offsets) && offsets[j] < i+width; j++ {
			out[j] = -1
			if offsets[j] == i {
				out[j] = at
			}
		}
		switch {
		case valid:
			b.WriteString(s[i : i+width])
			invalid = false
		case !invalid:
			runStart = b.Len()
			b.WriteString("\uFFFD")
			invalid = true
		}
		i += width
	}
	for ; j < len(offsets); j++ {
		out[j] = b.Len() // offsets[j] == len(s)
	}
	return b.String(), out
}

// refuse writes the fixed reason for err as one line on stderr and returns
// the refused exit status. An error that is not a limit means the file
// cannot be parsed.
func refuse(stderr io.Writer, err error) int {
	reason := knowledge.ReasonUnparseable
	switch {
	case errors.Is(err, knowledge.ErrTextTooLarge):
		reason = knowledge.ReasonTextTooLarge
	case errors.Is(err, knowledge.ErrTooManyPages):
		reason = knowledge.ReasonTooManyPages
	}
	_, _ = fmt.Fprintln(stderr, reason)
	return exitRefused
}
