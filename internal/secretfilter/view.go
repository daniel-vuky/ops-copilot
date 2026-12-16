package secretfilter

import (
	"strings"
	"unicode/utf8"
)

// View is a filtered text that keeps where each match was, so a caller can
// show a part of it, named by positions of the input (ADR 0021 §9). It
// holds the input, so it is no more fit for a log than the input is.
type View struct {
	in string
	// pieces cover in, in order and without a gap, and starts holds where
	// each of them starts in it.
	pieces []piece
	starts []int
}

// Filter filters s as Text does and keeps where each match was, so that a
// part of the output can be taken without splitting a match (ADR 0021 §9,
// which amends ADR 0012 §10). As for Text, Options.Identifiers does not
// apply. Its errors are those of Text, and with an error the view is nil
// (ADR 0012 §12).
func Filter(s string, o Options) (*View, error) {
	return filterView(s, o, textStages)
}

// filterView is Filter with its stages as a parameter. It fails closed as
// run does.
func filterView(s string, o Options, stages []stage) (v *View, err error) {
	if len(s) > MaxInput {
		return nil, ErrInput
	}
	defer func() {
		if recover() != nil {
			v, err = nil, ErrInternal
		}
	}()
	ps := runStages(s, o, stages)
	starts := make([]int, len(ps))
	pos := 0
	for i, p := range ps {
		starts[i] = pos
		pos += rawLen(p)
	}
	if pos != len(s) {
		panic("secretfilter: pieces do not cover the input") // recovered above as ErrInternal
	}
	return &View{in: s, pieces: ps, starts: starts}, nil
}

// String and GoString keep a View out of formatted output (%v, %+v, %#v, a
// slog text handler), because it holds the input. They take a value, so they
// cover a *View and a View alike.
func (v View) String() string { return "secretfilter.View" }

// GoString is String for %#v.
func (v View) GoString() string { return v.String() }

// Slice returns the output for the bytes [start, end) of the input. A match
// that overlaps the range, however little, appears as its whole marker, so
// two slices that meet inside a secret both show the marker and neither
// shows a piece of it (ADR 0021 §9). An empty range gives no text, inside a
// match too.
//
// A range outside the input, with start after end, or with an edge that is
// not at a character boundary answers ErrInput. The ends of the input are
// boundaries; elsewhere a UTF-8 continuation byte never starts a character,
// also where the input is not valid UTF-8.
func (v *View) Slice(start, end int) (string, error) {
	inRange := 0 <= start && start <= end && end <= len(v.in)
	if !inRange || !v.boundary(start) || !v.boundary(end) {
		return "", ErrInput
	}
	if start == end {
		return "", nil
	}
	first, last := v.pieceAt(start), v.pieceAt(end-1)
	ps := append([]piece(nil), v.pieces[first:last+1]...)
	// The end is cut first: the range may lie in one piece.
	if p := &ps[len(ps)-1]; p.kind == "" {
		p.text = p.text[:end-v.starts[last]]
	}
	if p := &ps[0]; p.kind == "" {
		p.text = p.text[start-v.starts[first]:]
	}
	return join(ps), nil
}

// Masked reports whether the byte of the input at pos lies in a match
// (ADR 0021 §9). It is false for a position outside the input.
func (v *View) Masked(pos int) bool {
	return 0 <= pos && pos < len(v.in) && v.pieces[v.pieceAt(pos)].kind != ""
}

// boundary reports whether pos, from 0 to len(v.in), is at a character
// boundary of the input.
func (v *View) boundary(pos int) bool {
	return pos == 0 || pos == len(v.in) || utf8.RuneStart(v.in[pos])
}

// pieceAt returns the index of the piece that holds the byte of the input
// at pos, which must be inside it.
func (v *View) pieceAt(pos int) int {
	lo, hi := 0, len(v.starts) // the piece is in [lo, hi)
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if v.starts[mid] <= pos {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// maxMarkerLen is the length of the longest marker the filter writes.
var maxMarkerLen = longestMarker(textStages)

// longestMarker returns the length of the longest marker of stages.
func longestMarker(stages []stage) int {
	n := 0
	for i := range stages {
		n = max(n, pieceLen(piece{kind: stages[i].kind}))
	}
	return n
}

// Cut returns the first maxChars characters (runes) of the filtered text s,
// moved back to before a [REDACTED:<kind>] marker the cut would split, and
// whether it cut anything (ADR 0021 §2). A byte that is not valid UTF-8
// counts as one character. Text that starts like a marker but is none, for
// want of a ']' or longer than any marker, is cut like other text.
func Cut(s string, maxChars int) (string, bool) {
	if len(s) <= maxChars {
		return s, false // no more bytes than characters allowed
	}
	at, n := len(s), 0
	for i := range s {
		if n >= maxChars {
			at = i
			break
		}
		n++
	}
	if at == len(s) {
		return s, false
	}
	// A marker holds no '[' but its first byte, so only the last '[' before
	// the cut can start one that the cut splits.
	from := max(0, at-maxMarkerLen)
	if i := strings.LastIndexByte(s[from:at], '['); i >= 0 {
		start := from + i
		if start+markerLen(s[start:min(len(s), start+maxMarkerLen)]) > at {
			at = start
		}
	}
	return s[:at], true
}
