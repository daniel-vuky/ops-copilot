package manifest

import (
	"bytes"
	"errors"
	"io"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// textBufSize is the size of a textReader's buffer.
const textBufSize = 32 << 10

// bom is the UTF-8 byte order mark.
var bom = []byte{0xef, 0xbb, 0xbf}

// textReader drops a leading UTF-8 BOM and checks that its input is UTF-8
// as it is read (ADR 0016 decision 4).
type textReader struct {
	r   io.Reader
	buf []byte
	// buf[start:valid] is checked and not yet returned; buf[valid:end] is
	// the start of a rune whose remaining bytes are not read yet.
	start, valid, end int
	bomDone           bool
	empty             int   // consecutive reads of r that gave 0, nil
	err               error // returned once buf[start:valid] is drained
}

// maxEmptyReads is how many consecutive 0, nil reads of r fail with
// io.ErrNoProgress, as in bufio.
const maxEmptyReads = 100

// newTextReader returns a reader of r without a leading UTF-8 BOM. It
// fails with a *stacks.ParseError of ReasonNotUTF8 at the first invalid
// UTF-8 sequence (a rune split across reads of r is valid; input ending
// inside a rune is not), after returning the bytes before it. r's own
// errors are passed through unchanged; 100 consecutive reads of r that
// give 0, nil fail with io.ErrNoProgress.
func newTextReader(r io.Reader) io.Reader {
	return &textReader{r: r, buf: make([]byte, textBufSize)}
}

func (t *textReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for t.start == t.valid {
		if t.err != nil {
			return 0, t.err
		}
		t.fill()
	}
	n := copy(p, t.buf[t.start:t.valid])
	t.start += n
	return n, nil
}

// fill reads once from r after the pending bytes and checks what it can.
func (t *textReader) fill() {
	m := copy(t.buf, t.buf[t.valid:t.end])
	t.start, t.valid, t.end = 0, 0, m
	n, err := t.r.Read(t.buf[m:])
	t.end += n
	if n == 0 && err == nil {
		if t.empty++; t.empty >= maxEmptyReads {
			t.err = io.ErrNoProgress
			return
		}
	} else {
		t.empty = 0
	}

	if !t.bomDone {
		head := t.buf[:t.end]
		switch {
		case bytes.HasPrefix(head, bom):
			t.start, t.valid = len(bom), len(bom)
			t.bomDone = true
		case err == nil && bytes.HasPrefix(bom, head):
			// Too few bytes yet to tell; t.valid stays 0 so the pending
			// bytes are kept for the next fill.
			return
		default:
			t.bomDone = true
		}
	}

	i := t.valid
	for i < t.end {
		if c := t.buf[i]; c < utf8.RuneSelf {
			i++
			continue
		}
		if !utf8.FullRune(t.buf[i:t.end]) {
			break
		}
		r, size := utf8.DecodeRune(t.buf[i:t.end])
		if r == utf8.RuneError && size == 1 {
			t.valid = i
			t.err = &stacks.ParseError{Reason: stacks.ReasonNotUTF8}
			return
		}
		i += size
	}
	t.valid = i

	if err != nil {
		if errors.Is(err, io.EOF) && t.valid < t.end {
			err = &stacks.ParseError{Reason: stacks.ReasonNotUTF8}
		}
		t.err = err
	}
}
