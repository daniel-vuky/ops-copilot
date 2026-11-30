package extractor

import (
	"errors"
	"math"
	"unicode"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

// Thresholds for joining two runs of text, in ems of the larger of the
// two runs.
const (
	// wordGapEm is the gap along a line past which two runs are two
	// words. Kerning stays below it; a space glyph (about a quarter of an
	// em) and LaTeX's -333 word adjustment are above it. Tracking between
	// single glyphs is handled by trackingEm.
	wordGapEm = 0.15
	// trackingEm replaces wordGapEm between two runs that are each one
	// glyph and are in the same text object, as letter-spaced text is
	// written (Chrome places each glyph with its own Td, or a TJ number
	// between glyphs): tracking up to half an em stays inside the word.
	// Such text has real space glyphs between its words. Runs of separate
	// text objects keep wordGapEm: Chrome writes each table cell, and may
	// write each glyph, as its own BT … ET.
	trackingEm = 0.5
	// baselineEm is how far a run may start off the previous run's
	// baseline and still be on its line.
	baselineEm = 0.5
	// backwardEm is how far a run may start behind the previous run's end
	// and still continue it, as an overprinted accent or a tight kern
	// does; further back is a new word.
	backwardEm = 1.0
)

// sameDirCos is the cosine of 1°: two runs whose directions are further
// apart are on different lines.
var sameDirCos = math.Cos(math.Pi / 180)

// maxStateDepth caps the q stack of a page; a q past it is counted, not
// saved, and the Q that matches it restores nothing.
const maxStateDepth = 256

// affine is the matrix [a b 0; c d 0; e f 1] of PDF 32000 §8.3.3, stored
// as [a b c d e f]: it maps the point (x, y) to (a x + c y + e, b x + d y + f).
type affine [6]float64

// identity is the identity matrix.
var identity = affine{1, 0, 0, 1, 0, 0}

// translate returns the matrix that moves a point by (tx, ty).
func translate(tx, ty float64) affine { return affine{1, 0, 0, 1, tx, ty} }

// times returns m × n, the matrix that applies m, then n.
func (m affine) times(n affine) affine {
	return affine{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

// point returns the image of (x, y) under m.
func (m affine) point(x, y float64) vec {
	return vec{x*m[0] + y*m[2] + m[4], x*m[1] + y*m[3] + m[5]}
}

// vec is a point or a vector of user space.
type vec struct{ x, y float64 }

func (v vec) sub(w vec) vec       { return vec{v.x - w.x, v.y - w.y} }
func (v vec) dot(w vec) float64   { return v.x*w.x + v.y*w.y }
func (v vec) cross(w vec) float64 { return v.x*w.y - v.y*w.x }
func (v vec) length() float64     { return math.Hypot(v.x, v.y) }
func (v vec) finite() bool        { return isFinite(v.x) && isFinite(v.y) }

// isFinite reports whether f is neither infinite nor NaN.
func isFinite(f float64) bool { return !math.IsInf(f, 0) && !math.IsNaN(f) }

// sign returns -1 for a negative f and 1 otherwise.
func sign(f float64) float64 {
	if f < 0 {
		return -1
	}
	return 1
}

// textState is the part of the graphics state that q and Q save and
// restore for text (PDF 32000 §9.3).
type textState struct {
	font      *pdfFont
	size      float64 // Tfs
	charSpace float64 // Tc
	wordSpace float64 // Tw
	scale     float64 // Th, Tz / 100
	leading   float64 // TL
	rise      float64 // Ts, tracked but not used for positions
}

// savedState is one frame of the q stack.
type savedState struct {
	ctm  affine
	text textState
}

// runGeom is where a run sits in user space. Its position is taken through
// Tm × CTM without the rise, its direction and em through the text
// rendering matrix.
type runGeom struct {
	ok      bool    // origin, dir and em are finite, and dir and em not zero
	startOK bool    // ok, and origin is exact along the baseline
	endOK   bool    // startOK, and end is known
	origin  vec     // start of the run, on its baseline
	end     vec     // end of the run, after its advance
	dir     vec     // unit vector along the baseline
	em      float64 // length of the text rendering matrix's y axis
}

// textWalker walks the content stream of one page and writes its text,
// joining runs with a space, a newline or nothing.
type textWalker struct {
	w     *pageWriter
	fonts *pageFonts
	args  []pdf.Value // operands of the current operator, bottom first

	ctm      affine
	ts       textState
	stack    []savedState
	overflow int // q operators past maxStateDepth not yet matched by Q
	tm, tlm  affine
	// tmExact is false once a run of unknown width was shown since the
	// last line move: tm is then on the right baseline but not at the
	// right place along it.
	tmExact bool

	wrote       bool    // a run with text was written
	endsInSpace bool    // the text written so far ends in white space
	prev        runGeom // the last run with text
	disp        float64 // displacement since prev's end, along its direction
	dispKnown   bool
	lineBreak   bool // a T*, ' or " since prev
	// prevGlyph is true when the last run shown was one glyph: its text is
	// a single rune that is not a breaking space. A run of codes with no
	// text since makes it false.
	prevGlyph bool
	// newObject is true when a BT came since the last run with text, so
	// the next run is in another text object than prev.
	newObject bool
}

// maxContentStreams caps the elements of a page's /Contents array.
const maxContentStreams = 4096

// errContents is the value walkPage panics with when a page's /Contents
// array is longer than maxContentStreams or holds an element that is
// neither a stream nor null. readPage recovers it and fails the page.
var errContents = errors.New("malformed /Contents array")

// walkPage writes the text of page p to w. It interprets the page's
// /Contents, keeping the text state and the CTM, and joins the runs of
// text by their positions and the displacement between them; see write.
//
// A /Contents array is interpreted one stream at a time, in order, with
// the walker's state carried from one stream to the next, so that a
// stream ending with no white space does not run into the next one and
// only one stream's reader is open at a time. A null element is skipped.
// An element of any other kind fails the page when its turn comes,
// keeping the text read before it; an array longer than maxContentStreams
// fails the page before any element is read. The operands left at the end
// of a stream are dropped (see parsePDF's limitations).
//
// Library panics, errContents and the budget's errBudget propagate to
// readPage.
func walkPage(p pdf.Page, w *pageWriter) {
	t := &textWalker{
		w:       w,
		fonts:   newPageFonts(pageResources(p.V)),
		ctm:     identity,
		ts:      textState{font: missingFont, scale: 1},
		tm:      identity,
		tlm:     identity,
		tmExact: true,
	}
	contents := p.V.Key("Contents")
	if contents.Kind() != pdf.Array {
		pdf.Interpret(contents, t.do)
		return
	}
	n := contents.Len()
	if n > maxContentStreams {
		panic(errContents)
	}
	for i := range n {
		switch s := contents.Index(i); s.Kind() {
		case pdf.Null:
			// skipped, as a missing object reads
		case pdf.Stream:
			pdf.Interpret(s, t.do)
		default:
			panic(errContents)
		}
	}
}

// do pops every operand of op, so none is left for the next operator, and
// applies op.
func (t *textWalker) do(stk *pdf.Stack, op string) {
	n := stk.Len()
	if cap(t.args) < n {
		t.args = make([]pdf.Value, n)
	}
	t.args = t.args[:n]
	for i := n - 1; i >= 0; i-- {
		t.args[i] = stk.Pop()
	}
	t.apply(op)
	clear(t.args)
}

// numbers fills dst with the last len(dst) operands. It reports false,
// so the operator is skipped, when there are fewer or one of them is not a
// finite number.
func (t *textWalker) numbers(dst []float64) bool {
	if len(t.args) < len(dst) {
		return false
	}
	ops := t.args[len(t.args)-len(dst):]
	for i := range dst {
		f, ok := finite(ops[i])
		if !ok {
			return false
		}
		dst[i] = f
	}
	return true
}

// operand returns the operand i places from the top of the stack (0 is the
// top), or a null Value.
func (t *textWalker) operand(i int) pdf.Value {
	if i >= len(t.args) {
		return pdf.Value{}
	}
	return t.args[len(t.args)-1-i]
}

// apply applies op to the state with the operands in t.args: q, Q and cm
// (PDF 32000 §8.4.4), the text state operators (§9.3) and the text object,
// positioning and showing operators (§9.4). Every other operator is
// ignored.
func (t *textWalker) apply(op string) {
	var n [6]float64
	switch op {
	case "q":
		if len(t.stack) < maxStateDepth {
			t.stack = append(t.stack, savedState{t.ctm, t.ts})
		} else {
			t.overflow++
		}
	case "Q":
		switch {
		case t.overflow > 0:
			t.overflow--
		case len(t.stack) > 0:
			s := t.stack[len(t.stack)-1]
			t.stack = t.stack[:len(t.stack)-1]
			t.ctm, t.ts = s.ctm, s.text
		}
	case "cm":
		if t.numbers(n[:6]) {
			t.ctm = affine(n).times(t.ctm)
		}
	case "BT":
		t.setTm(identity)
		t.newObject = true
	case "Tf":
		name, size := t.operand(1), t.operand(0)
		if f, ok := finite(size); ok && name.Kind() == pdf.Name {
			t.ts.font, t.ts.size = t.fonts.get(name.Name()), f
		}
	case "Tc":
		if t.numbers(n[:1]) {
			t.ts.charSpace = n[0]
		}
	case "Tw":
		if t.numbers(n[:1]) {
			t.ts.wordSpace = n[0]
		}
	case "Tz":
		if t.numbers(n[:1]) {
			t.ts.scale = n[0] / 100
		}
	case "TL":
		if t.numbers(n[:1]) {
			t.ts.leading = n[0]
		}
	case "Ts":
		if t.numbers(n[:1]) {
			t.ts.rise = n[0]
		}
	case "Td":
		if t.numbers(n[:2]) {
			t.setTm(translate(n[0], n[1]).times(t.tlm))
		}
	case "TD":
		if t.numbers(n[:2]) {
			t.ts.leading = -n[1]
			t.setTm(translate(n[0], n[1]).times(t.tlm))
		}
	case "Tm":
		if t.numbers(n[:6]) {
			t.setTm(affine(n))
		}
	case "T*":
		t.nextLine()
	case "Tj":
		if s := t.operand(0); s.Kind() == pdf.String {
			t.show(s.RawString())
		}
	case "TJ":
		if a := t.operand(0); a.Kind() == pdf.Array {
			t.showArray(a)
		}
	case "'":
		if s := t.operand(0); s.Kind() == pdf.String {
			t.nextLine()
			t.show(s.RawString())
		}
	case `"`:
		// The string is shown even when the spacing operands are missing
		// or not numbers; Tw and Tc are set only when both are.
		if s := t.operand(0); s.Kind() == pdf.String {
			aw, okW := finite(t.operand(2))
			ac, okC := finite(t.operand(1))
			if okW && okC {
				t.ts.wordSpace, t.ts.charSpace = aw, ac
			}
			t.nextLine()
			t.show(s.RawString())
		}
	}
}

// setTm sets the text matrix and the text line matrix to m, as BT, Td, TD
// and Tm do. The displacement since the last run is then unknown, and the
// next run is placed by its position.
func (t *textWalker) setTm(m affine) {
	t.tm, t.tlm, t.tmExact = m, m, true
	t.dispKnown = false
}

// nextLine moves to the start of the next line, as T* does, and marks a
// line break for the next run.
func (t *textWalker) nextLine() {
	t.tlm = translate(0, -t.ts.leading).times(t.tlm)
	t.tm, t.tmExact = t.tlm, true
	t.lineBreak = true
}

// showArray shows the strings of a TJ array. A number n moves the text
// position by -n/1000 of the font size and adds that length, in user
// space along the run direction, to the displacement.
func (t *textWalker) showArray(a pdf.Value) {
	for i := range a.Len() {
		v := a.Index(i)
		switch v.Kind() {
		case pdf.String:
			t.show(v.RawString())
		case pdf.Integer, pdf.Real:
			n, ok := finite(v)
			if !ok {
				continue
			}
			tx := -n / 1000 * t.ts.size * t.ts.scale
			t.addDisp(t.along(tx))
			t.tm = translate(tx, 0).times(t.tm)
		}
	}
}

// along returns the length in user space, along the run direction, of a
// move by tx along the x axis of text space.
func (t *textWalker) along(tx float64) float64 {
	pos := t.tm.times(t.ctm)
	return tx * math.Hypot(pos[0], pos[1]) * sign(t.ts.size*t.ts.scale)
}

// addDisp adds d to a known displacement; a non-finite sum makes it
// unknown.
func (t *textWalker) addDisp(d float64) {
	if !t.dispKnown {
		return
	}
	t.disp += d
	if !isFinite(t.disp) {
		t.dispKnown = false
	}
}

// show shows the string raw in the current font: it writes the decoded
// text, if any, and moves the text position by the run's advance. A run of
// unknown width leaves the position along the baseline unknown. A run
// whose text is empty writes nothing and adds its advance to the
// displacement, which becomes unknown if the advance is.
func (t *textWalker) show(raw string) {
	f := t.ts.font
	text := decodeRun(f.enc, raw)
	g := t.geometry()
	adv, advOK := t.advance(f, raw)
	if advOK && g.startOK {
		g.end = t.tm.times(t.ctm).point(adv, 0)
		g.endOK = g.end.finite()
	}
	if text == "" {
		if advOK {
			t.addDisp(t.along(adv))
		} else {
			t.dispKnown = false
		}
		if raw != "" {
			t.prevGlyph = false
		}
	} else {
		t.write(text, g)
	}
	if advOK {
		t.tm = translate(adv, 0).times(t.tm)
	} else {
		t.tmExact = false
	}
}

// geometry returns where a run shown now starts. The text rendering
// matrix is [Tfs×Th 0 0 Tfs 0 Ts] × Tm × CTM: its x axis is the run
// direction and the length of its y axis the em. The origin is taken
// through Tm × CTM, without the rise.
func (t *textWalker) geometry() runGeom {
	pos := t.tm.times(t.ctm)
	hs := t.ts.size * t.ts.scale
	x := vec{hs * pos[0], hs * pos[1]}
	y := vec{t.ts.size * pos[2], t.ts.size * pos[3]}
	g := runGeom{origin: vec{pos[4], pos[5]}, em: y.length()}
	xl := x.length()
	if xl > 0 && isFinite(xl) && g.em > 0 && isFinite(g.em) && g.origin.finite() {
		g.ok, g.dir = true, vec{x.x / xl, x.y / xl}
		g.startOK = t.tmExact
	}
	return g
}

// advance returns the advance of raw in text space, Σ (w0/1000 × Tfs + Tc
// + Tw if the code is the single byte 32) × Th, and whether it is known.
// An empty string advances zero in any font.
func (t *textWalker) advance(f *pdfFont, raw string) (float64, bool) {
	if raw == "" {
		return 0, true
	}
	if f.widths == nil {
		return 0, false
	}
	sum, codes, spaces := f.widths.measure(raw)
	adv := (sum/1000*t.ts.size + float64(codes)*t.ts.charSpace + float64(spaces)*t.ts.wordSpace) * t.ts.scale
	return adv, isFinite(adv)
}

// write writes the text of a run at g, after the separator that joins it
// to the previous run. No separator comes before the first run of the
// page, and no space next to text that already ends or starts with white
// space.
func (t *textWalker) write(text string, g runGeom) {
	glyph := isGlyph(text)
	if t.wrote {
		gapEm := wordGapEm
		if glyph && t.prevGlyph && !t.newObject {
			gapEm = trackingEm
		}
		sep := t.separator(g, gapEm)
		if sep == " " && (t.endsInSpace || startsWithSpace(text)) {
			sep = ""
		}
		if sep != "" {
			t.w.write(sep)
		}
	}
	t.w.write(text)
	t.wrote = true
	t.prevGlyph = glyph
	t.newObject = false
	t.endsInSpace = endsWithSpace(text)
	t.lineBreak = false
	t.prev = g
	t.disp, t.dispKnown = 0, true
}

// separator returns what joins the previous run to a run at g, by these
// rules in order:
//
//  1. A line operator since the previous run: a newline.
//  2. The displacement since the previous run's end is known: a space if
//     it is more than gapEm forwards or backwardEm backwards, else
//     nothing. The em is taken from the runs whose geometry is known; if
//     neither is, any displacement but zero is a space.
//  3. Both the previous end and the new start are known: a newline if the
//     directions differ by more than 1° or the start is more than
//     baselineEm off the previous baseline; else a space if the start is
//     more than gapEm past the previous end or backwardEm behind it, else
//     nothing.
//  4. Otherwise: a newline if the previous baseline and the new start are
//     both known and the start is off that baseline or in another
//     direction, else a space.
//
// gapEm is wordGapEm, or trackingEm between two single-glyph runs of one
// text object.
func (t *textWalker) separator(g runGeom, gapEm float64) string {
	p := t.prev
	em := knownEm(p, g)
	switch {
	case t.lineBreak:
		return "\n"
	case t.dispKnown:
		if math.IsNaN(em) {
			if t.disp == 0 {
				return ""
			}
			return " "
		}
		if t.disp > gapEm*em || t.disp < -backwardEm*em {
			return " "
		}
		return ""
	case p.endOK && g.startOK:
		off := math.Abs(p.dir.cross(g.origin.sub(p.origin)))
		gap := p.dir.dot(g.origin.sub(p.end))
		switch {
		case !isFinite(off) || !isFinite(gap):
			return " "
		case p.dir.dot(g.dir) < sameDirCos || off > baselineEm*em:
			return "\n"
		case gap > gapEm*em || gap < -backwardEm*em:
			return " "
		}
		return ""
	case p.ok && g.ok:
		off := math.Abs(p.dir.cross(g.origin.sub(p.origin)))
		if isFinite(off) && (p.dir.dot(g.dir) < sameDirCos || off > baselineEm*em) {
			return "\n"
		}
	}
	return " "
}

// knownEm returns the larger em of the runs among p and g whose geometry
// is known, or NaN if neither is: a run of unknown geometry may have an
// infinite or zero em, which would hide a real gap.
func knownEm(p, g runGeom) float64 {
	switch {
	case p.ok && g.ok:
		return max(p.em, g.em)
	case p.ok:
		return p.em
	case g.ok:
		return g.em
	}
	return math.NaN()
}

// decodeRun returns raw decoded by enc as valid UTF-8: each byte that is
// not part of a valid sequence becomes U+FFFD, as the library's own text
// functions do.
func decodeRun(enc pdf.TextEncoding, raw string) string {
	text := enc.Decode(raw)
	if utf8.ValidString(text) {
		return text
	}
	r := make([]rune, 0, len(text))
	for _, c := range text {
		r = append(r, c)
	}
	return string(r)
}

// isBreakSpace reports whether r is white space that separates words. The
// no-break spaces count as text.
func isBreakSpace(r rune) bool {
	return unicode.IsSpace(r) && r != '\u00a0' && r != '\u2007' && r != '\u202f'
}

// isGlyph reports whether s is one rune that is not a breaking space, as
// the text of a single glyph is.
func isGlyph(s string) bool {
	r, n := utf8.DecodeRuneInString(s)
	return n > 0 && n == len(s) && !isBreakSpace(r)
}

func startsWithSpace(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return isBreakSpace(r)
}

func endsWithSpace(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return isBreakSpace(r)
}
