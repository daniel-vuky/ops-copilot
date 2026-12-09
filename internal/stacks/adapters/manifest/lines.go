package manifest

import (
	"bufio"
	"errors"
	"io"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// lineReader reads the lines of a line-based stack file (pnpm-lock.yaml,
// yarn.lock, go.mod, requirements.txt) and counts them. A physical line
// longer than stacks.MaxLineBytes, without its line ending, refuses the
// file with ReasonLineTooLong and its line number (ADR 0016 decision 8),
// before more than its first stacks.MaxLineBytes+2 bytes are held.
type lineReader struct {
	br   *bufio.Reader
	n    int  // the number of the last line returned
	done bool // the end of input was reached
}

// newLineReader returns a lineReader of r. Its buffer holds one line of
// the limit and its "\r\n".
func newLineReader(r io.Reader) *lineReader {
	return &lineReader{br: bufio.NewReaderSize(r, stacks.MaxLineBytes+2)}
}

// next returns the next line without its "\n" and one "\r" before it
// (newTextReader leaves CRLF in place), or ok false at the end of input.
// A line too long is a *stacks.ParseError; any other error is the
// reader's, unchanged.
func (l *lineReader) next() (line string, ok bool, err error) {
	if l.done {
		return "", false, nil
	}
	b, err := l.br.ReadSlice('\n')
	switch {
	case err == nil:
		b = b[:len(b)-1]
	case errors.Is(err, bufio.ErrBufferFull):
		l.n++
		return "", false, l.tooLong()
	case errors.Is(err, io.EOF):
		l.done = true
		if len(b) == 0 {
			return "", false, nil
		}
	default:
		return "", false, err
	}
	l.n++
	if len(b) > 0 && b[len(b)-1] == '\r' {
		b = b[:len(b)-1]
	}
	if len(b) > stacks.MaxLineBytes {
		return "", false, l.tooLong()
	}
	return string(b), true, nil
}

// number returns the 1-based number of the last line next returned.
func (l *lineReader) number() int {
	return l.n
}

// tooLong returns the refusal of the current line.
func (l *lineReader) tooLong() error {
	return &stacks.ParseError{Reason: stacks.ReasonLineTooLong, Line: l.n}
}

// commentOrBlank reports whether line holds only blanks, or blanks and a
// comment starting with '#'.
func commentOrBlank(line string) bool {
	s := strings.TrimLeft(line, " \t")
	return s == "" || s[0] == '#'
}

// indent returns the number of spaces line starts with.
func indent(line string) int {
	i := 0
	for i < len(line) && line[i] == ' ' {
		i++
	}
	return i
}

// lineError returns the refusal reason on line.
func lineError(reason string, line int) error {
	return &stacks.ParseError{Reason: reason, Line: line}
}
