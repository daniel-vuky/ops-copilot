package extractor

import (
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/ledongthuc/pdf"
)

// Bounds on the font data read for one PDF page, so that a crafted font
// table costs bounded time and memory. The caps bound the entries read and
// kept, not the library's cost of re-parsing an indirect object each time
// it is accessed; that cost is bounded by the extraction child's time and
// memory limits (ADR 0008 §5).
const (
	// maxWidthFonts is the number of fonts per page whose width data is
	// parsed; later fonts have unknown widths but still decode.
	maxWidthFonts = 256
	// maxSimpleWidths is the number of /Widths entries read for a simple
	// font, one per single-byte code.
	maxSimpleWidths = 256
	// maxWidthData caps the width data of one font and of all the fonts of
	// a page, counted as ranges plus widths: each /W entry is a range, each
	// number in a "c [w…]" array and each /Widths entry a width. A font
	// past it, or that would bring its page past it, has unknown widths.
	maxWidthData = 65536
	// maxGlyphWidth bounds the magnitude of a width, in thousandths of an
	// em, so that sums of widths stay finite. A font with a larger width
	// has unknown widths.
	maxGlyphWidth = 1e6
	// maxCID is the largest two-byte code.
	maxCID = 0xFFFF
	// defaultCIDWidth is the width of a code not in /W when the
	// descendant has no /DW (PDF 32000 §9.7.4.3).
	defaultCIDWidth = 1000
	// maxPageCMapEntries is the number of ToUnicode entries read for all
	// the fonts of a page (spec A1).
	maxPageCMapEntries = 4 * maxCMapEntries
	// maxToUnicodeFonts is the number of fonts per page whose ToUnicode
	// stream is parsed, like maxWidthFonts: a CMap that reads no entry
	// still costs its stream. A later font's ToUnicode counts as capped.
	maxToUnicodeFonts = 256
)

// pageResources returns the /Resources dictionary of page, or of its
// nearest /Parent that has one, looking at most maxPageTreeDepth levels up.
// It returns a null Value if there is none. The library's Page.Resources is
// not used: it follows /Parent with no bound, so a cycle never ends.
func pageResources(page pdf.Value) pdf.Value {
	node := page
	for range maxPageTreeDepth + 1 {
		if res := node.Key("Resources"); res.Kind() == pdf.Dict {
			return res
		}
		node = node.Key("Parent")
		if node.IsNull() {
			break
		}
	}
	return pdf.Value{}
}

// pdfFont is a font of a page: its decoder, and its widths or nil when
// they are unknown.
type pdfFont struct {
	enc    pdf.TextEncoding
	widths *fontWidths
}

// latin1Encoding decodes each byte as the rune of the same value, like the
// library's fallback for a font it cannot decode but as valid UTF-8.
type latin1Encoding struct{}

// Decode implements pdf.TextEncoding.
func (latin1Encoding) Decode(raw string) string {
	ascii := true
	for i := range len(raw) {
		if raw[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return raw
	}
	r := make([]rune, len(raw))
	for i := range len(raw) {
		r[i] = rune(raw[i])
	}
	return string(r)
}

// missingFont is the font of a name missing from a page's /Font, and of
// text shown before any font is set. It is shared: never change it.
var missingFont = &pdfFont{enc: latin1Encoding{}}

// pageFonts is the font cache of one page.
type pageFonts struct {
	dict       pdf.Value // the page's /Font dictionary
	fonts      map[string]*pdfFont
	widthFonts int // fonts whose width data was parsed
	widthData  int // ranges plus widths kept for the page
	// spans holds the code tables of resolveSpans, allocated on the page's
	// first unsorted /W and reused by its other fonts.
	spans spanScratch
	// keys holds the names of the /Font dictionary, read on the first
	// name that resolves to null.
	keys map[string]bool
	// cmapLeft is the number of ToUnicode entries the page may still read.
	cmapLeft int
	// cmapFonts is the number of ToUnicode streams the page parsed.
	cmapFonts int
}

// newPageFonts returns the font cache of a page whose /Resources is
// resources.
func newPageFonts(resources pdf.Value) *pageFonts {
	return &pageFonts{
		dict:     resources.Key("Font"),
		fonts:    make(map[string]*pdfFont),
		cmapLeft: maxPageCMapEntries,
	}
}

// get returns the font the page names name; it is never nil. A name the
// page's /Font does not hold gives missingFont and is not cached; an entry
// that is not a dictionary, or that resolves to null, gives missingFont
// too, cached under its name, so it is resolved once.
// Every other name is cached with its decoder (see decoder), so a ToUnicode
// CMap is parsed once per page; a panic from the library's decoder
// propagates and fails the page. Width data is parsed for the first
// maxWidthFonts fonts only and kept while the page stays within
// maxWidthData; other fonts, and fonts whose width data cannot be read,
// have unknown widths.
func (pf *pageFonts) get(name string) *pdfFont {
	if f, ok := pf.fonts[name]; ok {
		return f
	}
	v := pf.dict.Key(name)
	if v.IsNull() {
		if pf.hasKey(name) {
			pf.fonts[name] = missingFont
		}
		return missingFont
	}
	if v.Kind() != pdf.Dict {
		pf.fonts[name] = missingFont
		return missingFont
	}
	f := &pdfFont{enc: pf.decoder(v)}
	if pf.widthFonts < maxWidthFonts {
		pf.widthFonts++
		if w := readFontWidths(v, &pf.spans); w != nil && w.size <= maxWidthData-pf.widthData {
			pf.widthData += w.size
			f.widths = w
		}
	}
	pf.fonts[name] = f
	return f
}

// decoder returns the decoder of font (spec A1). A font whose /ToUnicode
// is a CMap stream is read by parseToUnicode, with the entries the page has
// left, and every entry it reads is charged to the page. A usable CMap, an
// empty one whose entries all map to U+0000 included, decodes the font
// through a cmapDecoder: such a Type3 font reads U+FFFD, not its
// /Differences bytes. The library never reads a ToUnicode stream, since
// its reader has no caps: a capped CMap, one not read because the page has
// no entries left or already parsed maxToUnicodeFonts streams, and an
// unusable one on a font whose library decoder would read it (see
// libReadsToUnicode) decode through an empty CMap, so every code takes the
// cmapDecoder's fallback. So does a font whose /ToUnicode object cannot be
// resolved when its library decoder would read it, since the library would
// resolve the object again and fail the page on it. Any other font keeps
// the library's decoder, as before.
func (pf *pageFonts) decoder(font pdf.Value) pdf.TextEncoding {
	cm, outcome, stream := pf.readToUnicode(font)
	switch {
	case outcome == cmapUsable:
		return newCMapDecoder(font, cm)
	case outcome == cmapCapped,
		(stream || outcome == cmapResolveFailed) && libReadsToUnicode(font):
		return newCMapDecoder(font, &toUnicode{})
	}
	lib := pdf.Font{V: font}
	return lib.Encoder()
}

// libReadsToUnicode reports whether the library's decoder of font parses
// its /ToUnicode: it does when /Encoding is absent or /Identity-H.
func libReadsToUnicode(font pdf.Value) bool {
	enc := font.Key("Encoding")
	return enc.IsNull() || enc.Kind() == pdf.Name && enc.Name() == "Identity-H"
}

// readToUnicode parses the /ToUnicode of font, if it is a stream, and
// charges the entries read to the page; stream reports whether it is one. A
// font with no /ToUnicode stream is unusable and charges nothing. Past the
// page's first maxToUnicodeFonts streams, a stream is not read and counts
// as capped. A panic while resolving /ToUnicode gives cmapResolveFailed and
// not a stream, and charges nothing: decoder then keeps the library away
// from the object. parseToUnicode recovers its own panics, so no other
// panic reaches here. The recovered value is dropped, since library panics
// quote file bytes.
func (pf *pageFonts) readToUnicode(font pdf.Value) (cm *toUnicode, outcome cmapOutcome, stream bool) {
	defer func() {
		if recover() != nil {
			cm, outcome, stream = nil, cmapResolveFailed, false
		}
	}()
	v := font.Key("ToUnicode")
	if v.Kind() != pdf.Stream {
		return nil, cmapUnusable, false
	}
	if pf.cmapFonts == maxToUnicodeFonts {
		return nil, cmapCapped, true
	}
	pf.cmapFonts++
	cm, used, outcome := parseToUnicode(v, pf.cmapLeft)
	pf.cmapLeft -= used
	return cm, outcome, true
}

// codeRule is how a font splits a string into the codes its ToUnicode CMap
// maps (spec A1: code splitting is the font's).
type codeRule int

const (
	// oneByte: a simple font (any Subtype but Type0, Type3 included); one
	// byte per code, looked up by value.
	oneByte codeRule = iota
	// twoBytes: a Type0 font with /Encoding /Identity-H; two bytes per
	// code, looked up by value, as measure splits them.
	twoBytes
	// codespace: any other Type0 font; codes are split by the CMap's
	// codespace ranges and looked up with their length.
	codespace
)

// cmapDecoder decodes a font's strings through its ToUnicode CMap. A code
// the CMap does not map reads through the library's decoder of its byte
// when the font is simple and its /Encoding is /WinAnsiEncoding,
// /MacRomanEncoding or a dictionary, which never read /ToUnicode; any
// other code reads as U+FFFD. A control character other than tab, LF and
// CR, mapped or from the fallback, reads as U+FFFD.
type cmapDecoder struct {
	cm   *toUnicode
	rule codeRule
	// font is the font whose library decoder is the fallback, or null when
	// the fallback is U+FFFD.
	font pdf.Value
	// lib is the library's decoder of font, built on the first code the
	// CMap does not map.
	lib pdf.TextEncoding
}

// newCMapDecoder returns the decoder of font through cm. With an empty cm
// every code takes the fallback.
func newCMapDecoder(font pdf.Value, cm *toUnicode) *cmapDecoder {
	d := &cmapDecoder{cm: cm, rule: oneByte}
	switch font.Key("Subtype").Name() {
	case "Type0":
		d.rule = codespace
		if font.Key("Encoding").Name() == "Identity-H" {
			d.rule = twoBytes
		}
	case "Type3":
		// The library would return each /gN glyph's byte as a rune.
	default:
		switch enc := font.Key("Encoding"); enc.Kind() {
		case pdf.Dict:
			d.font = font
		case pdf.Name:
			if n := enc.Name(); n == "WinAnsiEncoding" || n == "MacRomanEncoding" {
				d.font = font
			}
		}
	}
	return d
}

// Decode implements pdf.TextEncoding. For an Identity-H font a trailing
// odd byte reads as U+FFFD, as the library reads it; measure ignores it.
// Consecutive codes taking the library fallback are decoded by one call.
func (d *cmapDecoder) Decode(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	pending := -1 // start of the codes waiting for the library fallback
	for i := 0; i < len(raw); {
		run, shift, n, mapped := d.next(raw[i:])
		if !mapped && !d.font.IsNull() {
			if pending < 0 {
				pending = i
			}
			i += n
			continue
		}
		if pending >= 0 {
			d.fallback(&b, raw[pending:i])
			pending = -1
		}
		if mapped {
			for j, r := range run {
				if j == len(run)-1 && shift != 0 {
					r = shiftRune(r, shift)
				}
				writeText(&b, r)
			}
		} else {
			b.WriteRune(unicode.ReplacementChar)
		}
		i += n
	}
	if pending >= 0 {
		d.fallback(&b, raw[pending:])
	}
	return b.String()
}

// next splits the next code of rest, which is not empty, by the font's
// rule and looks it up as find does. n is the code's length in bytes, at
// least 1.
func (d *cmapDecoder) next(rest string) (run []rune, shift uint32, n int, mapped bool) {
	switch d.rule {
	case twoBytes:
		if len(rest) < 2 {
			return nil, 0, len(rest), false
		}
		run, shift, mapped = d.cm.findByValue(beUint32(rest[:2]))
		return run, shift, 2, mapped
	case codespace:
		n, ok := d.cm.split(rest)
		if !ok {
			return nil, 0, n, false
		}
		run, shift, mapped = d.cm.find(beUint32(rest[:n]), n)
		return run, shift, n, mapped
	}
	run, shift, mapped = d.cm.findByValue(uint32(rest[0]))
	return run, shift, 1, mapped
}

// fallback writes the library's decoding of codes, one byte each, which
// the CMap does not map; d.font must not be null.
func (d *cmapDecoder) fallback(b *strings.Builder, codes string) {
	if d.lib == nil {
		lib := pdf.Font{V: d.font}
		d.lib = lib.Encoder()
	}
	for _, r := range d.lib.Decode(codes) {
		writeText(b, r)
	}
}

// writeText writes r to b, or U+FFFD for a control character other than
// tab, LF and CR: neither a CMap nor the library fallback may put one in
// the text.
func writeText(b *strings.Builder, r rune) {
	if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
		r = unicode.ReplacementChar
	}
	b.WriteRune(r)
}

// hasKey reports whether name is a key of the page's /Font dictionary.
// The keys are read once per page, so the set is bounded by the
// dictionary.
func (pf *pageFonts) hasKey(name string) bool {
	if pf.keys == nil {
		keys := pf.dict.Keys()
		pf.keys = make(map[string]bool, len(keys))
		for _, k := range keys {
			pf.keys[k] = true
		}
	}
	return pf.keys[name]
}

// readFontWidths is parseFontWidths with a panic from the library, such as
// one from a damaged /Widths or /FontDescriptor object, read as unknown
// widths: the page loses spacing, not its text. The recovered value is
// dropped, since library panics quote file bytes. sc is passed on to
// resolveSpans.
func readFontWidths(font pdf.Value, sc *spanScratch) (fw *fontWidths) {
	defer func() {
		if recover() != nil {
			fw = nil
		}
	}()
	return parseFontWidths(font, sc)
}

// fontWidths are the glyph widths of a font, in thousandths of an em,
// read once from the font dictionary. Every width is finite and at most
// maxGlyphWidth in magnitude.
type fontWidths struct {
	cid    bool      // codes are two bytes (Type0, Identity-H)
	first  int       // simple: the code of simple[0]
	simple []float64 // simple: widths of codes first to first+len-1
	spans  []cidSpan // cid: sorted by code, disjoint
	dflt   float64   // width of any other code: /MissingWidth or /DW
	size   int       // ranges plus widths, charged to the page
}

// cidSpan gives the codes first to last the width w.
type cidSpan struct {
	first, last int
	w           float64
}

// parseFontWidths reads the widths of font, or returns nil when they are
// unknown. A simple font (neither Type0 nor Type3) reads /FirstChar,
// /LastChar and at most maxSimpleWidths /Widths entries; other codes have
// /FontDescriptor /MissingWidth, default 0. A Type3 font reads them the
// same way, scaled from glyph space by its /FontMatrix; see type3Scale. A
// font with no /Widths has unknown widths. A Type0 font with /Encoding
// /Identity-H reads its first descendant's /W and /DW; see parseCIDWidths.
// Any other font has unknown widths, and so has a font with a width that is
// not a number or is larger than maxGlyphWidth once scaled. Font.Width and
// Font.Widths are never called: they re-read the dictionary for every
// code. sc is passed on to resolveSpans.
func parseFontWidths(font pdf.Value, sc *spanScratch) *fontWidths {
	switch font.Key("Subtype").Name() {
	case "Type3":
		scale, ok := type3Scale(font.Key("FontMatrix"))
		if !ok {
			return nil
		}
		return parseSimpleWidths(font, scale)
	case "Type0":
		if font.Key("Encoding").Name() != "Identity-H" {
			return nil
		}
		desc := font.Key("DescendantFonts").Index(0)
		if desc.Kind() != pdf.Dict {
			return nil
		}
		return parseCIDWidths(desc, sc)
	}
	return parseSimpleWidths(font, 1)
}

// type3Scale returns the factor from a Type3 font's glyph-space widths to
// thousandths of an em: a × 1000, where m = [a b c d e f] is its
// /FontMatrix (spec A2). It reports false, so the widths are unknown,
// unless m is an array of six finite numbers with b = 0 and a > 0, and the
// factor is finite. c to f do not move a glyph along the baseline. Skia's
// [1/2048 0 0 -1/2048 0 0] gives 1000/2048.
func type3Scale(m pdf.Value) (float64, bool) {
	if m.Kind() != pdf.Array || m.Len() != 6 {
		return 0, false
	}
	var n [6]float64
	for i := range n {
		f, ok := finite(m.Index(i))
		if !ok {
			return 0, false
		}
		n[i] = f
	}
	scale := n[0] * 1000
	if n[0] <= 0 || n[1] != 0 || !isFinite(scale) {
		return 0, false
	}
	return scale, true
}

// parseSimpleWidths reads the widths of a simple or Type3 font for the
// codes 0 to 255 that /FirstChar, /LastChar and /Widths all cover, each
// /Widths entry and /MissingWidth multiplied by scale.
func parseSimpleWidths(font pdf.Value, scale float64) *fontWidths {
	arr := font.Key("Widths")
	if arr.Kind() != pdf.Array {
		return nil
	}
	dflt, ok := defaultWidth(font.Key("FontDescriptor").Key("MissingWidth"), 0, scale)
	if !ok {
		return nil
	}
	fw := &fontWidths{dflt: dflt}
	first, last := font.Key("FirstChar").Int64(), font.Key("LastChar").Int64()
	n := int64(arr.Len())
	if first > maxSimpleWidths-1 || first <= -n { // no entry for codes 0 to 255
		return fw
	}
	lo := max(first, 0)
	hi := min(last, maxSimpleWidths-1, first+n-1)
	if lo > hi {
		return fw
	}
	fw.first = int(lo)
	fw.simple = make([]float64, hi-lo+1)
	for i := range fw.simple {
		if fw.simple[i], ok = scaledWidth(arr.Index(int(lo-first)+i), scale); !ok {
			return nil
		}
	}
	fw.size = len(fw.simple)
	return fw
}

// parseCIDWidths reads the widths of a Type0 descendant font desc. Both
// forms of /W are read: "c [w1 w2 …]" and "cfirst clast w". Each entry is
// clamped to codes 0 to maxCID, and the later entry wins where entries
// overlap. Codes no entry covers have /DW, default defaultCIDWidth. A /W
// past maxWidthData, or that is not well formed, gives unknown widths. sc is
// passed on to resolveSpans.
func parseCIDWidths(desc pdf.Value, sc *spanScratch) *fontWidths {
	dflt, ok := defaultWidth(desc.Key("DW"), defaultCIDWidth, 1)
	if !ok {
		return nil
	}
	fw := &fontWidths{cid: true, dflt: dflt}
	arr := desc.Key("W")
	n := arr.Len()
	var spans []cidSpan
	size := 0 // ranges plus widths
	for i := 0; i < n; {
		if size == maxWidthData {
			return nil
		}
		size++
		c, ok := cidCode(arr.Index(i))
		if !ok {
			return nil
		}
		next := arr.Index(i + 1)
		if next.Kind() == pdf.Array {
			m := next.Len()
			if m > maxWidthData-size {
				return nil
			}
			size += m
			for j := range m {
				w, ok := glyphWidth(next.Index(j))
				if !ok {
					return nil
				}
				if code := c + int64(j); code >= 0 && code <= maxCID {
					spans = append(spans, cidSpan{int(code), int(code), w})
				}
			}
			i += 2
			continue
		}
		last, ok := cidCode(next)
		if !ok {
			return nil
		}
		w, ok := glyphWidth(arr.Index(i + 2))
		if !ok {
			return nil
		}
		if lo, hi := max(c, 0), min(last, maxCID); lo <= hi {
			spans = append(spans, cidSpan{int(lo), int(hi), w})
		}
		i += 3
	}
	fw.spans = resolveSpans(spans, sc)
	fw.size = size
	return fw
}

// cidCode returns v as a code, truncated if it is a real; a code far out of
// range is pulled in to just outside 0 to maxCID so that it cannot
// overflow.
func cidCode(v pdf.Value) (int64, bool) {
	f, ok := finite(v)
	if !ok {
		return 0, false
	}
	return int64(math.Trunc(min(max(f, -1-maxCID), 2*maxCID+2))), true
}

// spanScratch holds the two code-space tables resolveSpans paints with, so
// that the fonts of a page allocate them once. The zero value is ready to
// use; it is not safe for concurrent use.
type spanScratch struct {
	owner []int // span index + 1 of each code; 0 is unpainted
	next  []int // next unpainted code at or after c
}

// tables returns the tables of sc, allocated on first use, with no code
// painted.
func (sc *spanScratch) tables() (owner, next []int) {
	const codes = maxCID + 1
	if sc.owner == nil {
		sc.owner, sc.next = make([]int, codes), make([]int, codes+1)
	} else {
		clear(sc.owner)
	}
	for c := range sc.next {
		sc.next[c] = c
	}
	return sc.owner, sc.next
}

// resolveSpans returns spans sorted by code and disjoint, where a later
// span wins over an earlier one on the codes they share. Sorted, disjoint
// input is returned as is. Otherwise the spans are painted from last to
// first over the code space, skipping painted codes, so the work is linear
// in the codes and the spans. The tables are taken from sc, or allocated
// for this call when sc is nil.
func resolveSpans(spans []cidSpan, sc *spanScratch) []cidSpan {
	sorted := true
	for i := 1; i < len(spans); i++ {
		if spans[i].first <= spans[i-1].last {
			sorted = false
			break
		}
	}
	if sorted {
		return spans
	}
	if sc == nil {
		sc = new(spanScratch)
	}
	const codes = maxCID + 1
	owner, next := sc.tables()
	find := func(c int) int {
		for next[c] != c {
			next[c] = next[next[c]]
			c = next[c]
		}
		return c
	}
	for i := len(spans) - 1; i >= 0; i-- {
		s := spans[i]
		for c := find(s.first); c <= s.last; c = find(c + 1) {
			owner[c] = i + 1
			next[c] = c + 1
		}
	}
	var out []cidSpan
	for c := 0; c < codes; {
		o := owner[c]
		if o == 0 {
			c++
			continue
		}
		start := c
		for c < codes && owner[c] == o {
			c++
		}
		out = append(out, cidSpan{start, c - 1, spans[o-1].w})
	}
	return out
}

// measure returns the sum of the widths of the codes in raw, in thousandths
// of an em, the number of codes and the number of single-byte codes 32.
// Type0 codes are two bytes, a trailing odd byte is ignored, and none is a
// single-byte 32. fw must not be nil. The sum is finite, since every width
// is at most maxGlyphWidth in magnitude.
func (fw *fontWidths) measure(raw string) (sumW0 float64, codes, spaces int) {
	if fw.cid {
		for i := 0; i+1 < len(raw); i += 2 {
			sumW0 += fw.cidWidth(int(raw[i])<<8 | int(raw[i+1]))
			codes++
		}
		return sumW0, codes, 0
	}
	for i := range len(raw) {
		c := int(raw[i])
		if j := c - fw.first; j >= 0 && j < len(fw.simple) {
			sumW0 += fw.simple[j]
		} else {
			sumW0 += fw.dflt
		}
		if c == ' ' {
			spaces++
		}
	}
	return sumW0, len(raw), spaces
}

// cidWidth returns the width of the two-byte code c.
func (fw *fontWidths) cidWidth(c int) float64 {
	i := sort.Search(len(fw.spans), func(i int) bool { return fw.spans[i].last >= c })
	if i < len(fw.spans) && fw.spans[i].first <= c {
		return fw.spans[i].w
	}
	return fw.dflt
}

// glyphWidth returns v as a width if it is a finite integer or real of at
// most maxGlyphWidth in magnitude.
func glyphWidth(v pdf.Value) (float64, bool) {
	return scaledWidth(v, 1)
}

// scaledWidth returns v × scale as a width if v is a finite integer or real
// and the product is finite and at most maxGlyphWidth in magnitude.
func scaledWidth(v pdf.Value, scale float64) (float64, bool) {
	f, ok := finite(v)
	if !ok {
		return 0, false
	}
	f *= scale
	if !isFinite(f) || math.Abs(f) > maxGlyphWidth {
		return 0, false
	}
	return f, true
}

// defaultWidth returns the width v × scale, or dflt if v is null. It
// reports false if v is present but not a valid width once scaled.
func defaultWidth(v pdf.Value, dflt, scale float64) (float64, bool) {
	if v.IsNull() {
		return dflt, true
	}
	return scaledWidth(v, scale)
}

// finite returns v as a number if it is a finite integer or real.
func finite(v pdf.Value) (float64, bool) {
	if k := v.Kind(); k != pdf.Integer && k != pdf.Real {
		return 0, false
	}
	f := v.Float64()
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}
