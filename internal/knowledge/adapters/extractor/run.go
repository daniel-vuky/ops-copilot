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

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// MaxPages is the most pages a file may have (ADR 0008 §4).
const MaxPages = 5000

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
type Page struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

// ParseFunc parses one file of its type into pages.
//
// data is the whole file, already bounded by Run to at most maxText bytes;
// a parser must not modify it. maxText is the text limit in bytes, titles
// included; a
// parser stops as soon as it knows the limit is passed, or that the file
// has more than MaxPages pages, and returns an error wrapping
// knowledge.ErrTextTooLarge or knowledge.ErrTooManyPages. Any other error
// means the file cannot be parsed. A parser bounds the decompression it
// controls to four times maxText (ADR 0008 §5). Run drops NUL characters,
// replaces invalid UTF-8 and checks both limits again on what is returned.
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
//   - 0 after writing {"pages":[{"title":…,"text":…}]} to stdout, without
//     HTML escaping;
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
func clean(pages []Page, maxText int64) ([]Page, error) {
	if len(pages) > MaxPages {
		return nil, knowledge.ErrTooManyPages
	}
	out := make([]Page, 0, len(pages))
	var size int64
	for _, p := range pages {
		p.Title = cleanText(p.Title)
		p.Text = cleanText(p.Text)
		size += int64(len(p.Title)) + int64(len(p.Text))
		if size > maxText {
			return nil, knowledge.ErrTextTooLarge
		}
		out = append(out, p)
	}
	return out, nil
}

// cleanText drops NUL characters from s and replaces each run of invalid
// UTF-8 with U+FFFD, so the JSON encoder writes s as it is measured.
func cleanText(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.ToValidUTF8(s, "\uFFFD")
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
