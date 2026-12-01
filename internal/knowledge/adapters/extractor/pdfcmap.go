package extractor

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"sync"
	"unicode"
	"unicode/utf16"

	"github.com/ledongthuc/pdf"
)

// Bounds on a ToUnicode CMap, so that a crafted one costs bounded time and
// memory (spec A1).
const (
	// maxCMapEntries is the number of entries read from one CMap: one
	// bfchar, one bfrange and each element of an array dst count as one.
	maxCMapEntries = 65536
	// maxCodespaceRanges is the number of codespace ranges read from one
	// CMap.
	maxCodespaceRanges = 1024
	// maxCMapStack is the operand stack depth past which a CMap is
	// abandoned, checked at each operator.
	maxCMapStack = 3 * maxCMapEntries
	// maxDstUnits is the longest dst string kept, in UTF-16 units.
	maxDstUnits = 32
	// maxCodeLen is the longest code, in bytes.
	maxCodeLen = 4
	// surrogateMin and surrogateMax bound the UTF-16 surrogates, which
	// are not runes.
	surrogateMin, surrogateMax = 0xD800, 0xDFFF
)

// cmapOutcome is why a ToUnicode CMap is usable or not.
type cmapOutcome int

const (
	// cmapUnusable: no usable mapping and no well-formed entry dropped for
	// U+0000, a stream the library cannot read, or a library panic while
	// interpreting it.
	cmapUnusable cmapOutcome = iota
	// cmapUsable: at least one mapping, or only well-formed entries
	// mapping to U+0000 (a Skia subset whose glyphs have no Unicode): the
	// CMap is then empty and every code reads U+FFFD or the font's
	// fallback.
	cmapUsable
	// cmapCapped: a cap was passed; the CMap must not be handed to the
	// library either, which would parse it with no cap.
	cmapCapped
	// cmapResolveFailed: the /ToUnicode object cannot be resolved, such as
	// one that cannot be parsed. Only readToUnicode reports it, never
	// parseToUnicode.
	cmapResolveFailed
)

// cmapCap is the type of errCMapCapped.
type cmapCap struct{}

// errCMapCapped is the value cmapParser panics with when a cap is passed.
// parseToUnicode recovers it and reports cmapCapped.
var errCMapCapped = cmapCap{}

// toUnicode is a parsed ToUnicode CMap. Codes are keyed by value and by
// source length; the text of every entry is a run of the one arena slice.
// It is read-only once parseToUnicode returns it.
type toUnicode struct {
	arena  []rune
	chars  []cmapChar  // sorted by (n, code), unique
	ranges []cmapRange // sorted by (n, lo), disjoint per n
	space  [maxCodeLen][]codeSpace
	// shortest is the shortest codespace length, 0 when none is declared.
	shortest int
}

// cmapChar maps one code of n bytes to arena[off : off+cnt].
type cmapChar struct {
	code uint32
	off  uint32
	n    uint8
	cnt  uint8
}

// cmapRange maps the codes lo to hi of n bytes to arena[off : off+cnt],
// with c − base added to the last rune for code c, unless that rune is
// U+FFFD, which every code keeps as is. base is the range's first code as
// written; lo may be above it once overlaps are cut.
type cmapRange struct {
	lo, hi, base uint32
	off          uint32
	n            uint8
	cnt          uint8
}

// codeSpace is a codespace range of n bytes: a code matches when each of
// its bytes is within the bounds at its position (PDF 32000 §9.7.6.2).
type codeSpace struct {
	lo, hi [maxCodeLen]byte
}

// lookup returns the text of the code of n bytes (1 to 4) whose
// big-endian value is code, and whether it is mapped. A code mapped to no
// text returns an empty slice and true. bfchar entries win over bfrange
// entries. Callers must not modify the returned slice. It is find with the
// shift applied, in a new slice when there is one.
func (cm *toUnicode) lookup(code uint32, n int) ([]rune, bool) {
	return shifted(cm.find(code, n))
}

// find returns the text of the code of n bytes whose big-endian value is
// code as an arena run and a shift: the text is the run with shift added to
// its last rune (see shiftRune). It reports whether the code is mapped. The
// shift is zero for a bfchar entry, for the first code of a bfrange, and
// for a bfrange whose dst ends in U+FFFD (an unpaired surrogate or a
// written U+FFFD), which keeps it for every code. A bfrange whose dst is
// U+0000 alone leaves its first code unmapped; its later codes are shifted
// past U+0000. find does not allocate. Callers must not modify the run.
func (cm *toUnicode) find(code uint32, n int) (run []rune, shift uint32, ok bool) {
	if n < 1 || n > maxCodeLen {
		return nil, 0, false
	}
	key := uint8(n)
	if i, ok := slices.BinarySearchFunc(cm.chars, cmapChar{code: code, n: key}, compareChars); ok {
		c := cm.chars[i]
		return cm.arena[c.off : c.off+uint32(c.cnt) : c.off+uint32(c.cnt)], 0, true
	}
	i, ok := slices.BinarySearchFunc(cm.ranges, cmapRange{lo: code, n: key}, compareRanges)
	if !ok {
		i--
	}
	if i < 0 {
		return nil, 0, false
	}
	r := cm.ranges[i]
	if r.n != key || code < r.lo || code > r.hi {
		return nil, 0, false
	}
	end := r.off + uint32(r.cnt)
	dst := cm.arena[r.off:end:end]
	switch {
	case r.cnt == 0:
		return dst, 0, true
	case code == r.base && len(dst) == 1 && dst[0] == 0:
		return nil, 0, false
	case code == r.base || dst[len(dst)-1] == unicode.ReplacementChar:
		return dst, 0, true
	}
	return dst, code - r.base, true
}

// shiftRune returns r + shift; a result in the surrogate range or past
// U+10FFFF is U+FFFD.
func shiftRune(r rune, shift uint32) rune {
	last := int64(r) + int64(shift)
	if last > unicode.MaxRune || last >= surrogateMin && last <= surrogateMax {
		return unicode.ReplacementChar
	}
	return rune(last) // #nosec G115 -- at most unicode.MaxRune
}

// shifted returns the text find described: run itself when shift is zero,
// else a copy with shift added to its last rune.
func shifted(run []rune, shift uint32, ok bool) ([]rune, bool) {
	if !ok || shift == 0 {
		return run, ok
	}
	text := slices.Clone(run)
	text[len(text)-1] = shiftRune(text[len(text)-1], shift)
	return text, true
}

// lookupByValue returns the text of code whatever the length of its
// source in the CMap; when sources of several lengths map it, the shortest
// wins. It is findByValue with the shift applied.
func (cm *toUnicode) lookupByValue(code uint32) ([]rune, bool) {
	return shifted(cm.findByValue(code))
}

// findByValue is find for code whatever the length of its source in the
// CMap; when sources of several lengths map it, the shortest wins. It is
// how simple fonts and Identity-H fonts, whose codes the font splits, look
// their codes up.
func (cm *toUnicode) findByValue(code uint32) (run []rune, shift uint32, ok bool) {
	for n := 1; n <= maxCodeLen; n++ {
		if n < maxCodeLen && code >= 1<<(8*n) {
			continue
		}
		if run, shift, ok := cm.find(code, n); ok {
			return run, shift, true
		}
	}
	return nil, 0, false
}

// split returns the length of the next code of raw for a Type0 font whose
// codes the CMap's codespace splits, and whether a codespace range matched
// it. It tries lengths 1 to 4, matching byte by byte. When none matches,
// it consumes the shortest declared length, or what is left of raw if that
// is shorter, and reports false. A CMap with no codespace splits two
// bytes. An empty raw returns 0 and false.
func (cm *toUnicode) split(raw string) (n int, matched bool) {
	if raw == "" {
		return 0, false
	}
	if cm.shortest == 0 {
		if len(raw) < 2 {
			return len(raw), false
		}
		return 2, true
	}
	for n := 1; n <= maxCodeLen && n <= len(raw); n++ {
		for _, s := range cm.space[n-1] {
			if s.lo[0] > raw[0] {
				break // sorted by lo: no later range matches
			}
			if s.matches(raw[:n]) {
				return n, true
			}
		}
	}
	return min(cm.shortest, len(raw)), false
}

// matches reports whether each byte of code is within the bounds of s at
// its position; len(code) is the length of s.
func (s codeSpace) matches(code string) bool {
	for i := range len(code) {
		if code[i] < s.lo[i] || code[i] > s.hi[i] {
			return false
		}
	}
	return true
}

// cmapBlock is the kind of an open begin… block.
type cmapBlock int

const (
	noBlock cmapBlock = iota
	codespaceBlock
	bfcharBlock
	bfrangeBlock
)

// cmapParser reads one CMap through pdf.Interpret.
type cmapParser struct {
	cm     *toUnicode
	limit  int // entries this CMap may read
	used   int // entries read, dropped ones included
	spaces int // codespace ranges read, dropped ones included
	// zeros is true once a well-formed bfchar or array element was dropped
	// for mapping to U+0000 alone.
	zeros bool
	dict  pdf.Value

	block cmapBlock
	depth int // stack depth at the block's begin…
	bound int // the begin… count, or -1 when none was given
	ops   []pdf.Value
}

// parseToUnicode reads the ToUnicode CMap stream, with entries the entries
// its page has left (spec A1). It returns the CMap when usable, the entries
// it read, and its outcome. A CMap whose only well-formed entries map to
// U+0000 alone is usable and empty. used counts every entry read whatever
// the outcome, dropped ones and those of a capped or unusable CMap
// included, and is never more than entries or maxCMapEntries. With no entries left
// the stream is not read and counts as capped. A value that is not a
// stream is unusable, whatever is left. A panic from the library while
// interpreting makes the CMap unusable; the recovered value is dropped,
// since library panics quote file bytes. The caps bound what this reader
// keeps and the operators it runs; the work pdf.Interpret does between
// operators (decompression, a flood of operands, nested arrays and
// dictionaries) is bounded by the extraction child's time and memory
// limits (ADR 0008 §5), not by them.
func parseToUnicode(stream pdf.Value, entries int) (cm *toUnicode, used int, outcome cmapOutcome) {
	if stream.Kind() != pdf.Stream {
		return nil, 0, cmapUnusable
	}
	if entries <= 0 {
		return nil, 0, cmapCapped
	}
	p := &cmapParser{cm: &toUnicode{}, limit: min(entries, maxCMapEntries), bound: -1}
	defer func() {
		if r := recover(); r != nil {
			cm, used, outcome = nil, p.used, cmapUnusable
			if r == errCMapCapped {
				outcome = cmapCapped
			}
		}
	}()
	pdf.Interpret(stream, p.do)
	if !p.cm.finish() && !p.zeros {
		return nil, p.used, cmapUnusable
	}
	return p.cm, p.used, cmapUsable
}

// do runs one operator of the CMap program.
func (p *cmapParser) do(stk *pdf.Stack, op string) {
	if stk.Len() > maxCMapStack {
		panic(errCMapCapped)
	}
	switch op {
	case "findresource":
		stk.Pop() // category
		stk.Pop() // key
		stk.Push(p.scratchDict())
	case "begincmap":
		stk.Push(p.scratchDict())
	case "endcmap":
		stk.Pop()
	case "defineresource":
		stk.Pop() // category
		value := stk.Pop()
		stk.Pop() // key
		stk.Push(value)
	case "begincodespacerange":
		p.begin(stk, codespaceBlock)
	case "beginbfchar":
		p.begin(stk, bfcharBlock)
	case "beginbfrange":
		p.begin(stk, bfrangeBlock)
	case "endcodespacerange":
		p.end(stk, codespaceBlock, 2, p.addCodespace)
	case "endbfchar":
		p.end(stk, bfcharBlock, 2, p.addChar)
	case "endbfrange":
		p.end(stk, bfrangeBlock, 3, p.addRange)
	}
}

// scratchDict returns the dictionary findresource and begincmap push, as
// the library's readCmap does: begin needs a dictionary, and a def after
// it writes there. It is made once per CMap, so that nothing a CMap defines
// is seen by another.
func (p *cmapParser) scratchDict() pdf.Value {
	if p.dict.Kind() != pdf.Dict {
		p.dict = newScratchDict()
	}
	return p.dict
}

// scratchReader is a reader of a PDF whose catalog is an empty dictionary.
// The library has no way to make a dictionary value, and it parses an
// indirect object again at each access, so each Key("Root") is a new,
// empty map.
var scratchReader = sync.OnceValue(func() *pdf.Reader {
	const body = "<< >>"
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	off := b.Len()
	fmt.Fprintf(&b, "1 0 obj\n%s\nendobj\n", body)
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 2\n0000000000 65535 f \n%010d 00000 n \n", off)
	fmt.Fprintf(&b, "trailer\n<< /Size 2 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	r, err := pdf.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if err != nil {
		return nil
	}
	return r
})

// newScratchDict returns a new, empty dictionary value, or null if it
// cannot be made (begin then fails the CMap).
func newScratchDict() pdf.Value {
	r := scratchReader()
	if r == nil {
		return pdf.Value{}
	}
	if v := r.Trailer().Key("Root"); v.Kind() == pdf.Dict && len(v.Keys()) == 0 {
		return v
	}
	return pdf.Value{}
}

// begin opens a block of kind. An integer on top of the stack is its
// count, an upper bound on the entries taken; a block opened inside
// another abandons the other.
func (p *cmapParser) begin(stk *pdf.Stack, kind cmapBlock) {
	p.bound = -1
	if stk.Len() > 0 {
		if v := stk.Pop(); v.Kind() == pdf.Integer {
			p.bound = int(min(max(v.Int64(), 0), maxCMapStack))
		} else {
			stk.Push(v)
		}
	}
	p.block, p.depth = kind, stk.Len()
}

// end closes a block of kind: the operands above the depth at its begin…
// are taken in complete groups of size from the bottom, at most the
// block's count of them, and handed to add; the rest are dropped. An end
// with no begin of its kind is ignored.
func (p *cmapParser) end(stk *pdf.Stack, kind cmapBlock, size int, add func(ops []pdf.Value)) {
	if p.block != kind {
		return
	}
	p.block = noBlock
	k := stk.Len() - p.depth
	if k <= 0 {
		return
	}
	p.ops = slices.Grow(p.ops[:0], k)[:k]
	for i := k - 1; i >= 0; i-- {
		p.ops[i] = stk.Pop()
	}
	groups := k / size
	if p.bound >= 0 {
		groups = min(groups, p.bound)
	}
	for g := range groups {
		add(p.ops[g*size : (g+1)*size])
	}
	clear(p.ops)
}

// charge counts k entries read, or panics with errCMapCapped when they
// pass the limit; used then stops at the limit.
func (p *cmapParser) charge(k int) {
	if k > p.limit-p.used {
		p.used = p.limit
		panic(errCMapCapped)
	}
	p.used += k
}

// addCodespace adds the codespace range lo, hi; a pair whose strings are
// not of one length from 1 to 4 is dropped.
func (p *cmapParser) addCodespace(ops []pdf.Value) {
	if p.spaces == maxCodespaceRanges {
		panic(errCMapCapped)
	}
	p.spaces++
	lo, okLo := codeString(ops[0])
	hi, okHi := codeString(ops[1])
	if !okLo || !okHi || len(lo) != len(hi) {
		return
	}
	var s codeSpace
	copy(s.lo[:], lo)
	copy(s.hi[:], hi)
	n := len(lo)
	p.cm.space[n-1] = append(p.cm.space[n-1], s)
}

// addChar adds the bfchar src, dst.
func (p *cmapParser) addChar(ops []pdf.Value) {
	p.charge(1)
	src, ok := codeString(ops[0])
	if !ok || ops[1].Kind() != pdf.String {
		return
	}
	p.addCode(beUint32(src), len(src), ops[1].RawString())
}

// addCode adds the code of n bytes mapped to the UTF-16BE string dst,
// unless dst is not valid or decodes to U+0000 alone.
func (p *cmapParser) addCode(code uint32, n int, dst string) {
	off, cnt, ok := p.cm.appendUTF16(dst)
	if !ok {
		return
	}
	if cnt == 1 && p.cm.arena[off] == 0 {
		p.cm.arena = p.cm.arena[:off]
		p.zeros = true
		return
	}
	p.cm.chars = append(p.cm.chars, cmapChar{code: code, off: off, n: uint8(n), cnt: cnt}) // #nosec G115 -- n is 1 to 4
}

// addRange adds the bfrange lo, hi, dst. Each element of an array dst
// counts as an entry, read or not; the element for code c is at c − lo.
func (p *cmapParser) addRange(ops []pdf.Value) {
	dst := ops[2]
	p.charge(1)
	if dst.Kind() == pdf.Array {
		p.charge(dst.Len())
	}
	lo, okLo := codeString(ops[0])
	hi, okHi := codeString(ops[1])
	if !okLo || !okHi || len(lo) != len(hi) {
		return
	}
	n := len(lo)
	first, last := beUint32(lo), beUint32(hi)
	if first > last {
		return
	}
	switch dst.Kind() {
	case pdf.String:
		off, cnt, ok := p.cm.appendUTF16(dst.RawString())
		if !ok {
			return
		}
		r := cmapRange{lo: first, hi: last, base: first, off: off, n: uint8(n), cnt: cnt} // #nosec G115 -- n is 1 to 4
		p.cm.ranges = append(p.cm.ranges, r)
	case pdf.Array:
		m := min(int64(dst.Len()), int64(last-first)+1)
		for i := range m {
			if v := dst.Index(int(i)); v.Kind() == pdf.String {
				p.addCode(first+uint32(i), n, v.RawString())
			}
		}
	}
}

// codeString returns v as a code: a string of 1 to 4 bytes.
func codeString(v pdf.Value) (string, bool) {
	if v.Kind() != pdf.String {
		return "", false
	}
	s := v.RawString()
	return s, len(s) >= 1 && len(s) <= maxCodeLen
}

// beUint32 returns the big-endian value of s, at most 4 bytes.
func beUint32(s string) uint32 {
	var v uint32
	for i := range len(s) {
		v = v<<8 | uint32(s[i])
	}
	return v
}

// appendUTF16 decodes the UTF-16BE string s onto the arena and returns
// where its runes start and how many there are. An unpaired surrogate is
// U+FFFD. It reports false, leaving the arena as it was, if s has an odd
// length or more than maxDstUnits units.
func (cm *toUnicode) appendUTF16(s string) (off uint32, cnt uint8, ok bool) {
	if len(s)%2 != 0 || len(s) > 2*maxDstUnits {
		return 0, 0, false
	}
	start := len(cm.arena)
	for i := 0; i < len(s); i += 2 {
		u := rune(s[i])<<8 | rune(s[i+1])
		if utf16.IsSurrogate(u) {
			r := unicode.ReplacementChar
			if i+3 < len(s) {
				if pair := utf16.DecodeRune(u, rune(s[i+2])<<8|rune(s[i+3])); pair != unicode.ReplacementChar {
					r = pair
					i += 2
				}
			}
			u = r
		}
		cm.arena = append(cm.arena, u)
	}
	// The arena holds at most maxCMapEntries × maxDstUnits runes, and one
	// dst at most maxDstUnits.
	return uint32(start), uint8(len(cm.arena) - start), true // #nosec G115 -- bounded as said above
}

// finish sorts the entries and codespace ranges for lookup and reports
// whether the CMap maps anything. Of two bfchar entries for the same code
// and length, the first defined is kept. Each element of an array-dst
// bfrange is stored as a bfchar entry, so it too wins over a string-dst
// range covering its code. Overlapping ranges of one length are cut so
// that the one with the lower start keeps the codes they share (the first
// defined on equal starts).
func (cm *toUnicode) finish() bool {
	slices.SortStableFunc(cm.chars, compareChars)
	cm.chars = slices.CompactFunc(cm.chars, func(a, b cmapChar) bool { return compareChars(a, b) == 0 })
	slices.SortStableFunc(cm.ranges, compareRanges)
	kept := cm.ranges[:0]
	for _, r := range cm.ranges {
		if len(kept) > 0 {
			prev := kept[len(kept)-1]
			if prev.n == r.n {
				if r.hi <= prev.hi {
					continue
				}
				r.lo = max(r.lo, prev.hi+1) // prev.hi < r.hi, so no overflow
			}
		}
		kept = append(kept, r)
	}
	cm.ranges = slices.Clip(kept)
	for n := range cm.space {
		slices.SortFunc(cm.space[n], func(a, b codeSpace) int { return bytes.Compare(a.lo[:], b.lo[:]) })
		if len(cm.space[n]) > 0 && cm.shortest == 0 {
			cm.shortest = n + 1
		}
	}
	return len(cm.chars) > 0 || len(cm.ranges) > 0
}

// compareChars orders bfchar entries by length, then code.
func compareChars(a, b cmapChar) int {
	return cmp.Or(cmp.Compare(a.n, b.n), cmp.Compare(a.code, b.code))
}

// compareRanges orders ranges by length, then start.
func compareRanges(a, b cmapRange) int {
	return cmp.Or(cmp.Compare(a.n, b.n), cmp.Compare(a.lo, b.lo))
}
