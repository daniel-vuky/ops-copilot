package extractor

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

// cmapProgram wraps blocks in the PostScript every ToUnicode CMap starts
// and ends with, as producers write it.
func cmapProgram(blocks string) string {
	return "/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n" +
		"/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n" +
		"/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n" + blocks +
		"\nendcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n"
}

// cmapStream returns a stream object with dict entries and data, read back
// from a PDF as pdfValue does. It reports false if the PDF cannot be opened
// or the object cannot be resolved.
func cmapStream(dict, data string) (v pdf.Value, ok bool) {
	defer func() {
		if recover() != nil {
			v, ok = pdf.Value{}, false
		}
	}()
	pdfData := writePDF([]string{"<< /Type /Catalog /X 2 0 R >>", pdfStream(dict, data)})
	r, err := pdf.NewReader(bytes.NewReader(pdfData), int64(len(pdfData)))
	if err != nil {
		return pdf.Value{}, false
	}
	v = r.Trailer().Key("Root").Key("X")
	return v, v.Kind() == pdf.Stream
}

// cmapValue is cmapStream with a failed test if the stream cannot be read.
func cmapValue(t testing.TB, dict, data string) pdf.Value {
	t.Helper()
	v, ok := cmapStream(dict, data)
	if !ok {
		t.Fatal("cannot read the CMap stream back")
	}
	return v
}

// bfchars returns a beginbfchar block of the pairs.
func bfchars(pairs ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d beginbfchar\n", len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		fmt.Fprintf(&b, "%s %s\n", pairs[i], pairs[i+1])
	}
	b.WriteString("endbfchar\n")
	return b.String()
}

// bfcharEntries returns blocks of 100 bfchar entries, n entries in all,
// mapping 2-byte codes from 0 up to "A".
func bfcharEntries(n int) string {
	var b strings.Builder
	for i := 0; i < n; i += 100 {
		k := min(100, n-i)
		fmt.Fprintf(&b, "%d beginbfchar\n", k)
		for j := range k {
			fmt.Fprintf(&b, "<%04X> <0041>\n", (i+j)&0xFFFF)
		}
		b.WriteString("endbfchar\n")
	}
	return b.String()
}

// codespaces returns a begincodespacerange block of n copies of the range
// <00> <FF>.
func codespaces(n int) string {
	return fmt.Sprintf("%d begincodespacerange\n%s\nendcodespacerange\n", n, strings.Repeat("<00> <FF>\n", n))
}

// ucs returns the UTF-16BE hex string of s, as a CMap writes it.
func ucs(s string) string {
	var b strings.Builder
	b.WriteByte('<')
	for _, r := range s {
		if r > 0xFFFF {
			r -= 0x10000
			fmt.Fprintf(&b, "%04X%04X", 0xD800+(r>>10), 0xDC00+(r&0x3FF))
			continue
		}
		fmt.Fprintf(&b, "%04X", r)
	}
	b.WriteByte('>')
	return b.String()
}

// cmapLookup is one lookup of a code of n bytes and its expected text; ok
// false means unmapped.
type cmapLookup struct {
	code uint32
	n    int
	want string
	ok   bool
}

// mapped and unmapped build cmapLookups.
func mapped(code uint32, n int, want string) cmapLookup { return cmapLookup{code, n, want, true} }
func unmapped(code uint32, n int) cmapLookup            { return cmapLookup{code, n, "", false} }

// outcomeName names a cmapOutcome in test messages.
func outcomeName(o cmapOutcome) string {
	switch o {
	case cmapUsable:
		return "usable"
	case cmapUnusable:
		return "unusable"
	case cmapCapped:
		return "capped"
	}
	return fmt.Sprintf("cmapOutcome(%d)", int(o))
}

// checkLookups checks each lookup of cm.
func checkLookups(t *testing.T, cm *toUnicode, lookups []cmapLookup) {
	t.Helper()
	for _, l := range lookups {
		got, ok := cm.lookup(l.code, l.n)
		// Runes, not strings: a string conversion hides an invalid rune.
		if !slices.Equal(got, []rune(l.want)) || ok != l.ok {
			t.Errorf("lookup(%#x, %d) = %q, %v, want %q, %v", l.code, l.n, string(got), ok, l.want, l.ok)
		}
	}
}

func TestParseToUnicode(t *testing.T) {
	const space1 = "1 begincodespacerange\n<00> <FF>\nendcodespacerange\n"
	const space2 = "1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n"
	long32 := "<" + strings.Repeat("0041", 32) + ">"
	long33 := "<" + strings.Repeat("0041", 33) + ">"
	tests := []struct {
		name    string
		dict    string // stream dictionary entries
		data    string // whole stream; blocks is used when empty
		blocks  string // wrapped in cmapProgram
		entries int    // page budget; 0 means maxCMapEntries
		want    cmapOutcome
		used    int
		lookups []cmapLookup
	}{
		{
			name:    "Skia bfchar block",
			blocks:  space1 + bfchars("<03>", "<0020>", "<F9>", "<0053>"),
			want:    cmapUsable,
			used:    2,
			lookups: []cmapLookup{mapped(0x03, 1, " "), mapped(0xF9, 1, "S"), unmapped(0x04, 1), unmapped(0x03, 2)},
		},
		{
			name:   "bfrange string dst increments its last rune",
			blocks: space2 + "1 beginbfrange\n<0041> <0043> <0061>\nendbfrange\n",
			want:   cmapUsable,
			used:   1,
			lookups: []cmapLookup{
				mapped(0x41, 2, "a"), mapped(0x42, 2, "b"), mapped(0x43, 2, "c"),
				unmapped(0x40, 2), unmapped(0x44, 2), unmapped(0x42, 1),
			},
		},
		{
			name: "ligature dst",
			blocks: space2 + bfchars("<0001>", "<006600660069>") +
				"1 beginbfrange\n<0010> <0011> <00660066>\nendbfrange\n",
			want:    cmapUsable,
			used:    2,
			lookups: []cmapLookup{mapped(0x01, 2, "ffi"), mapped(0x10, 2, "ff"), mapped(0x11, 2, "fg")},
		},
		{
			name:   "array dst indexed by code minus lo",
			blocks: space2 + "1 beginbfrange\n<0001> <0004> [<0041> <00420043> 5]\nendbfrange\n",
			want:   cmapUsable,
			used:   4, // the range and its three elements
			lookups: []cmapLookup{
				mapped(0x01, 2, "A"), mapped(0x02, 2, "BC"),
				unmapped(0x03, 2), // not a string
				unmapped(0x04, 2), // past the array
				unmapped(0x05, 2), // past the range
			},
		},
		{
			name:   "array dst longer than its range",
			blocks: space2 + "1 beginbfrange\n<0001> <0002> [<0041> <0042> <0043>]\nendbfrange\n",
			want:   cmapUsable,
			used:   4,
			lookups: []cmapLookup{
				mapped(0x01, 2, "A"), mapped(0x02, 2, "B"), unmapped(0x03, 2),
			},
		},
		{
			name:    "surrogate pair dst",
			blocks:  space1 + bfchars("<01>", "<D83DDE00>"),
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{mapped(0x01, 1, "😀")},
		},
		{
			name:   "unpaired surrogates",
			blocks: space1 + bfchars("<01>", "<D83D0041>", "<02>", "<DE00>", "<03>", "<DE00D83D>", "<04>", "<D83D>"),
			want:   cmapUsable,
			used:   4,
			lookups: []cmapLookup{
				mapped(0x01, 1, "�A"), mapped(0x02, 1, "�"),
				mapped(0x03, 1, "��"), mapped(0x04, 1, "�"),
			},
		},
		{
			name:    "empty dst maps to no text",
			blocks:  space2 + bfchars("<0003>", "<>") + "1 beginbfrange\n<0010> <0012> <>\nendbfrange\n",
			want:    cmapUsable,
			used:    2,
			lookups: []cmapLookup{mapped(0x03, 2, ""), mapped(0x11, 2, ""), unmapped(0x04, 2)},
		},
		{
			name:    "only empty dsts is still usable",
			blocks:  space2 + bfchars("<0003>", "<>"),
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{mapped(0x03, 2, "")},
		},
		{
			name:    "bfchar dst decoding to U+0000 alone is dropped",
			blocks:  space1 + bfchars("<05>", "<0000>", "<06>", "<0041>", "<07>", "<00000041>"),
			want:    cmapUsable,
			used:    3,
			lookups: []cmapLookup{unmapped(0x05, 1), mapped(0x06, 1, "A"), mapped(0x07, 1, "\x00A")},
		},
		{
			name:    "bfrange U+0000 rule applies per code",
			blocks:  space2 + "1 beginbfrange\n<0000> <00FF> <0000>\nendbfrange\n",
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{unmapped(0x00, 2), mapped(0x41, 2, "A"), mapped(0x01, 2, "\x01")},
		},
		{
			name:    "array element decoding to U+0000 alone is unmapped",
			blocks:  space2 + "1 beginbfrange\n<0001> <0002> [<0000> <0042>]\nendbfrange\n",
			want:    cmapUsable,
			used:    3,
			lookups: []cmapLookup{unmapped(0x01, 2), mapped(0x02, 2, "B")},
		},
		{
			name:   "bfrange increment past U+10FFFF or into surrogates is U+FFFD",
			blocks: space1 + "2 beginbfrange\n<00> <02> " + ucs("\U0010FFFE") + "\n<10> <11> <D7FF>\nendbfrange\n",
			want:   cmapUsable,
			used:   2,
			lookups: []cmapLookup{
				mapped(0x00, 1, "\U0010FFFE"), mapped(0x01, 1, "\U0010FFFF"), mapped(0x02, 1, "�"),
				mapped(0x10, 1, "퟿"), mapped(0x11, 1, "�"),
			},
		},
		{
			name:    "4-byte codes",
			blocks:  bfchars("<01020304>", "<0041>") + "1 beginbfrange\n<FFFFFFF0> <FFFFFFFF> <0061>\nendbfrange\n",
			want:    cmapUsable,
			used:    2,
			lookups: []cmapLookup{mapped(0x01020304, 4, "A"), mapped(0xFFFFFFFF, 4, "p"), unmapped(0x01020304, 2)},
		},
		{
			name:    "codespace ranges dropped beside a valid block",
			blocks:  "3 begincodespacerange\n<00> <FFFF>\n<0000000000> <FFFFFFFFFF>\n<> <>\nendcodespacerange\n" + bfchars("<41>", "<0061>"),
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{mapped(0x41, 1, "a")},
		},
		{
			name: "src not 1 to 4 bytes is dropped",
			blocks: space1 + bfchars("<>", "<0058>", "<0102030405>", "<0059>", "<01>", "<0041>") +
				"2 beginbfrange\n<> <> <0058>\n<0000000000> <0000000005> <0059>\nendbfrange\n",
			want:    cmapUsable,
			used:    5,
			lookups: []cmapLookup{mapped(0x01, 1, "A"), unmapped(0x02030405, 4), unmapped(0x05, 4), unmapped(0x00, 1)},
		},
		{
			name:   "bfrange lo and hi of unequal length or lo above hi is dropped",
			blocks: space1 + "3 beginbfrange\n<01> <0002> <0058>\n<05> <03> <0058>\n<10> <11> <0061>\nendbfrange\n",
			want:   cmapUsable,
			used:   3,
			lookups: []cmapLookup{
				unmapped(0x01, 1), unmapped(0x01, 2), unmapped(0x04, 1), unmapped(0x05, 1),
				mapped(0x10, 1, "a"), mapped(0x11, 1, "b"),
			},
		},
		{
			name: "dst of odd byte length is dropped",
			blocks: space1 + bfchars("<01>", "<004100>", "<02>", "<0042>") +
				"1 beginbfrange\n<10> <11> <006100>\nendbfrange\n",
			want:    cmapUsable,
			used:    3,
			lookups: []cmapLookup{unmapped(0x01, 1), mapped(0x02, 1, "B"), unmapped(0x10, 1)},
		},
		{
			name: "dst longer than 32 UTF-16 units is dropped",
			blocks: space1 + bfchars("<01>", long33, "<02>", long32) +
				"2 beginbfrange\n<10> <11> " + long33 + "\n<20> <20> [" + long33 + " <0043>]\nendbfrange\n",
			want: cmapUsable,
			used: 6,
			lookups: []cmapLookup{
				unmapped(0x01, 1), mapped(0x02, 1, strings.Repeat("A", 32)), unmapped(0x10, 1), unmapped(0x20, 1),
			},
		},
		{
			name: "operand of the wrong kind is dropped",
			blocks: space1 + bfchars("<01>", "65", "/A", "<0058>", "<02>", "<0042>") +
				"3 beginbfrange\n<10> <11> /X\n<20> 33 <0058>\n(a) (b) <0061>\nendbfrange\n",
			want:    cmapUsable,
			used:    6,
			lookups: []cmapLookup{unmapped(0x01, 1), mapped(0x02, 1, "B"), unmapped(0x10, 1), unmapped(0x20, 1), mapped(0x61, 1, "a")},
		},
		{
			name:    "end without begin drops its block",
			blocks:  space1 + "<01> <0041>\nendbfchar\n<10> <11> <0061> endbfrange\n" + bfchars("<02>", "<0042>"),
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{unmapped(0x01, 1), unmapped(0x10, 1), mapped(0x02, 1, "B")},
		},
		{
			name:    "end of another kind does not close the block",
			blocks:  space1 + "1 beginbfchar\n<01> <0041>\nendbfrange\nendbfchar\n",
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{mapped(0x01, 1, "A")},
		},
		{
			name: "leftovers do not leak into the next block",
			blocks: space1 + "2 beginbfchar\n<01> <0041>\n<02>\nendbfchar\n" + bfchars("<03>", "<0043>") +
				"1 beginbfrange\n<10> <11> <0061> <20>\nendbfrange\n" + bfchars("<0062>", "<04>"),
			want: cmapUsable,
			used: 4,
			lookups: []cmapLookup{
				mapped(0x01, 1, "A"), unmapped(0x02, 1), mapped(0x03, 1, "C"),
				mapped(0x10, 1, "a"), unmapped(0x20, 1), unmapped(0x62, 1),
			},
		},
		{
			name:    "count bounds the entries taken from the bottom",
			blocks:  space1 + "1 beginbfchar\n<01> <0041>\n<02> <0042>\nendbfchar\n",
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{mapped(0x01, 1, "A"), unmapped(0x02, 1)},
		},
		{
			name:    "count below the operands is only an upper bound",
			blocks:  space1 + "5 beginbfchar\n<01> <0041>\nendbfchar\n",
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{mapped(0x01, 1, "A")},
		},
		{
			name:    "negative count takes nothing",
			blocks:  space1 + "-1 beginbfchar\n<01> <0041>\nendbfchar\n" + bfchars("<02>", "<0042>"),
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{unmapped(0x01, 1), mapped(0x02, 1, "B")},
		},
		{
			name:    "begin without a count takes every complete pair",
			blocks:  space1 + "beginbfchar\n<01> <0041>\n<02> <0042>\nendbfchar\n",
			want:    cmapUsable,
			used:    2,
			lookups: []cmapLookup{mapped(0x01, 1, "A"), mapped(0x02, 1, "B")},
		},
		{
			name: "first definition wins",
			blocks: space1 + bfchars("<01>", "<0041>", "<01>", "<0042>") +
				"2 beginbfrange\n<10> <1F> <0061>\n<14> <20> <0030>\nendbfrange\n",
			want: cmapUsable,
			used: 4,
			lookups: []cmapLookup{
				mapped(0x01, 1, "A"), mapped(0x14, 1, "e"), mapped(0x1F, 1, "p"), mapped(0x20, 1, "<"),
			},
		},
		{
			name:   "bfrange whose dst ends in U+FFFD keeps it for every code",
			blocks: space1 + "3 beginbfrange\n<10> <12> <D800>\n<20> <21> <0041DC00>\n<30> <31> <FFFD>\nendbfrange\n",
			want:   cmapUsable,
			used:   3,
			lookups: []cmapLookup{
				mapped(0x10, 1, "\uFFFD"), mapped(0x11, 1, "\uFFFD"), mapped(0x12, 1, "\uFFFD"),
				mapped(0x20, 1, "A\uFFFD"), mapped(0x21, 1, "A\uFFFD"),
				mapped(0x30, 1, "\uFFFD"), mapped(0x31, 1, "\uFFFD"),
			},
		},
		{
			name:   "overlapping ranges: the lower start wins, whatever the order",
			blocks: space1 + "2 beginbfrange\n<14> <20> <0030>\n<10> <1F> <0061>\nendbfrange\n",
			want:   cmapUsable,
			used:   2,
			lookups: []cmapLookup{
				mapped(0x10, 1, "a"), mapped(0x14, 1, "e"), mapped(0x1F, 1, "p"), mapped(0x20, 1, "<"),
			},
		},
		{
			name: "begin inside an open block abandons it",
			blocks: space1 + "1 beginbfchar\n<01> <0041>\n1 beginbfrange\n<10> <11> <0061>\nendbfrange\nendbfchar\n" +
				bfchars("<02>", "<0042>"),
			want:    cmapUsable,
			used:    2,
			lookups: []cmapLookup{unmapped(0x01, 1), mapped(0x10, 1, "a"), mapped(0x11, 1, "b"), mapped(0x02, 1, "B")},
		},
		{
			// The three pops take the pair and the dictionary begincmap
			// pushed: endbfchar finds the stack one below the block's depth
			// (k == -1) and reads nothing.
			name: "operands popped below the block depth",
			blocks: space1 + "1 beginbfchar\n<01> <0041>\npop pop pop\nendbfchar\n" +
				bfchars("<02>", "<0042>"),
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{unmapped(0x01, 1), mapped(0x02, 1, "B")},
		},
		{
			name:    "lookup with a length outside 1 to 4",
			data:    bfchars("<01>", "<0041>", "<00000001>", "<0042>"),
			want:    cmapUsable,
			used:    2,
			lookups: []cmapLookup{unmapped(0x01, 0), unmapped(0x01, -1), unmapped(0x01, 5), mapped(0x01, 1, "A"), mapped(0x01, 4, "B")},
		},
		{
			name: "a range inside another, then one overlapping both",
			blocks: space1 + "3 beginbfrange\n<10> <1F> <0061>\n<12> <13> <0030>\n<15> <25> <0041>\nendbfrange\n" +
				"2 beginbfrange\n<0010> <001F> <0061>\n<0010> <0011> <0030>\nendbfrange\n",
			want: cmapUsable,
			used: 5,
			lookups: []cmapLookup{
				mapped(0x12, 1, "c"), mapped(0x13, 1, "d"), mapped(0x1A, 1, "k"), mapped(0x1F, 1, "p"),
				mapped(0x20, 1, "L"), mapped(0x25, 1, "Q"), unmapped(0x26, 1),
				mapped(0x10, 2, "a"), mapped(0x11, 2, "b"),
			},
		},
		{
			name:    "bfchar wins over bfrange",
			blocks:  space1 + "1 beginbfrange\n<40> <42> <0061>\nendbfrange\n" + bfchars("<41>", "<0058>"),
			want:    cmapUsable,
			used:    2,
			lookups: []cmapLookup{mapped(0x40, 1, "a"), mapped(0x41, 1, "X"), mapped(0x42, 1, "c")},
		},
		{
			name:   "no mapping is unusable",
			blocks: space1,
			want:   cmapUnusable,
		},
		{
			// A Skia subset such as an Arabic one whose glyphs have no
			// Unicode: the font has a ToUnicode, it just maps nothing.
			name:    "only entries mapping to U+0000 is usable and empty",
			blocks:  space1 + bfchars("<01>", "<0000>", "<02>", "<004100>"),
			want:    cmapUsable,
			used:    2,
			lookups: []cmapLookup{unmapped(0x01, 1), unmapped(0x02, 1)},
		},
		{
			name:    "only array elements mapping to U+0000 is usable and empty",
			blocks:  space1 + "1 beginbfrange\n<01> <02> [<0000> <41>]\nendbfrange\n",
			want:    cmapUsable,
			used:    3,
			lookups: []cmapLookup{unmapped(0x01, 1), unmapped(0x02, 1)},
		},
		{
			name:   "every entry malformed is unusable",
			blocks: space1 + bfchars("<02>", "<004100>", "<03>", "<41>"),
			want:   cmapUnusable,
			used:   2,
		},
		{
			name:   "library panic is unusable",
			blocks: space1 + bfchars("<01>", "<0041>") + "5 begin\n",
			want:   cmapUnusable,
			used:   1,
		},
		{
			name: "undecodable stream is unusable",
			dict: "/Filter 5",
			data: cmapProgram(space1 + bfchars("<01>", "<0041>")),
			want: cmapUnusable,
		},
		{
			name: "empty stream is unusable",
			data: " ",
			want: cmapUnusable,
		},
		{
			name:    "65,536 entries are within the cap",
			blocks:  bfcharEntries(maxCMapEntries),
			want:    cmapUsable,
			used:    maxCMapEntries,
			lookups: []cmapLookup{mapped(0xFFFF, 2, "A")},
		},
		{
			name:   "65,537 entries pass the cap",
			blocks: bfcharEntries(maxCMapEntries + 1),
			want:   cmapCapped,
			used:   maxCMapEntries,
		},
		{
			name:    "array elements count: at the budget",
			blocks:  space1 + "1 beginbfrange\n<01> <09> [" + strings.Repeat("<0041> ", 9) + "]\nendbfrange\n",
			entries: 10,
			want:    cmapUsable,
			used:    10,
			lookups: []cmapLookup{mapped(0x09, 1, "A")},
		},
		{
			name:    "array elements count: past the budget",
			blocks:  space1 + "1 beginbfrange\n<01> <09> [" + strings.Repeat("<0041> ", 10) + "]\nendbfrange\n",
			entries: 10,
			want:    cmapCapped,
			used:    10,
		},
		{
			name:    "array elements of a dropped range count",
			blocks:  space1 + "1 beginbfrange\n<09> <01> [" + strings.Repeat("<0041> ", 10) + "]\nendbfrange\n",
			entries: 10,
			want:    cmapCapped,
			used:    10,
		},
		{
			name:    "page budget reached",
			blocks:  space1 + bfchars("<01>", "<0041>", "<02>", "<0042>", "<03>", "<0043>"),
			entries: 3,
			want:    cmapUsable,
			used:    3,
			lookups: []cmapLookup{mapped(0x03, 1, "C")},
		},
		{
			name:    "page budget passed",
			blocks:  space1 + bfchars("<01>", "<0041>", "<02>", "<0042>", "<03>", "<0043>", "<04>", "<0044>"),
			entries: 3,
			want:    cmapCapped,
			used:    3,
		},
		{
			name:    "dropped entries count",
			blocks:  space1 + bfchars("<01>", "<0000>", "<02>", "<004100>", "<03>", "<0043>", "<04>", "<0044>"),
			entries: 3,
			want:    cmapCapped,
			used:    3,
		},
		{
			name:    "1,024 codespace ranges are within the cap",
			blocks:  codespaces(maxCodespaceRanges) + bfchars("<01>", "<0041>"),
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{mapped(0x01, 1, "A")},
		},
		{
			name:   "1,025 codespace ranges pass the cap",
			blocks: codespaces(maxCodespaceRanges+1) + bfchars("<01>", "<0041>"),
			want:   cmapCapped,
		},
		{
			name:   "codespace ranges count across blocks",
			blocks: codespaces(maxCodespaceRanges) + codespaces(1) + bfchars("<01>", "<0041>"),
			want:   cmapCapped,
		},
		{
			name: "operand stack past three times the entry cap",
			data: bfchars("<01>", "<0041>") + strings.Repeat("0 ", maxCMapStack+1) + "endcmap\n",
			want: cmapCapped,
			used: 1,
		},
		{
			name:    "operand stack at three times the entry cap",
			data:    bfchars("<01>", "<0041>") + strings.Repeat("0 ", maxCMapStack) + "endcmap\n",
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{mapped(0x01, 1, "A")},
		},
		{
			name:    "no CMap wrapper",
			data:    bfchars("<01>", "<0041>"),
			want:    cmapUsable,
			used:    1,
			lookups: []cmapLookup{mapped(0x01, 1, "A")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := tt.data
			if data == "" {
				data = cmapProgram(tt.blocks)
			}
			entries := tt.entries
			if entries == 0 {
				entries = maxCMapEntries
			}
			cm, used, outcome := parseToUnicode(cmapValue(t, tt.dict, data), entries)
			if outcome != tt.want || used != tt.used {
				t.Fatalf("parseToUnicode() outcome, used = %s, %d, want %s, %d",
					outcomeName(outcome), used, outcomeName(tt.want), tt.used)
			}
			if (cm != nil) != (outcome == cmapUsable) {
				t.Fatalf("parseToUnicode() CMap = %v with outcome %s", cm, outcomeName(outcome))
			}
			if cm != nil {
				checkLookups(t, cm, tt.lookups)
			}
		})
	}
}

// TestParseToUnicodeNotAStream checks that a value that is not a stream is
// unusable and not interpreted, whatever budget is left; an array of
// valid CMap streams included.
func TestParseToUnicodeNotAStream(t *testing.T) {
	valid := pdfStream("", cmapProgram(bfchars("<01>", "<0041>")))
	for _, obj := range []string{"<< /Length 0 >>", "[3 0 R]", "null", "(beginbfchar)"} {
		for _, entries := range []int{maxCMapEntries, 0} {
			cm, used, outcome := parseToUnicode(pdfValueOrNull(t, obj, valid), entries)
			if cm != nil || used != 0 || outcome != cmapUnusable {
				t.Errorf("parseToUnicode(%s, %d) = %v, %d, %s, want nil, 0, unusable",
					obj, entries, cm, used, outcomeName(outcome))
			}
		}
	}
}

// pdfValueOrNull is pdfValue that allows object 2 to be null; extraObjs
// become objects 3, 4, and so on.
func pdfValueOrNull(t *testing.T, obj string, extraObjs ...string) pdf.Value {
	t.Helper()
	data := writePDF(append([]string{"<< /Type /Catalog /X 2 0 R >>", obj}, extraObjs...))
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("pdf.NewReader() error = %v", err)
	}
	return r.Trailer().Key("Root").Key("X")
}

// TestParseToUnicodeNoBudget checks that a CMap is not read when the page
// has no entries left: it counts as capped, so that the library never
// parses it either.
func TestParseToUnicodeNoBudget(t *testing.T) {
	v := cmapValue(t, "/Filter 5", "a stream that panics when read")
	for _, entries := range []int{0, -1} {
		cm, used, outcome := parseToUnicode(v, entries)
		if cm != nil || used != 0 || outcome != cmapCapped {
			t.Errorf("parseToUnicode(%d entries) = %v, %d, %s, want nil, 0, capped", entries, cm, used, outcomeName(outcome))
		}
	}
}

// TestParseToUnicodeFreshDict checks that a def into the findresource
// dictionary of one CMap is not seen by the next CMap parsed.
func TestParseToUnicodeFreshDict(t *testing.T) {
	poisoned := cmapProgram(bfchars("<01>", "<0041>")) + "/CIDInit /ProcSet findresource begin\n/beginbfchar 7 def\nend\n"
	clean := cmapProgram(bfchars("<02>", "<0042>"))
	for i, tt := range []struct {
		data string
		want cmapLookup
	}{
		{poisoned, mapped(0x01, 1, "A")},
		{clean, mapped(0x02, 1, "B")},
		{poisoned, mapped(0x01, 1, "A")},
		{clean, mapped(0x02, 1, "B")},
	} {
		cm, _, outcome := parseToUnicode(cmapValue(t, "", tt.data), maxCMapEntries)
		if outcome != cmapUsable {
			t.Fatalf("parse %d: outcome = %s, want usable", i, outcomeName(outcome))
		}
		checkLookups(t, cm, []cmapLookup{tt.want})
	}
}

func TestToUnicodeSplit(t *testing.T) {
	type split struct {
		raw     string
		n       int
		matched bool
	}
	tests := []struct {
		name   string
		blocks string
		splits []split
	}{
		{
			name:   "byte by byte, not by value",
			blocks: "1 begincodespacerange\n<8140> <9FFC>\nendcodespacerange\n",
			splits: []split{
				{"\x81\x40", 2, true}, {"\x9F\xFC\x81", 2, true},
				{"\x82\x30", 2, false}, // 0x8230 is between the bounds, 0x30 is not
				{"\x80\x40", 2, false},
			},
		},
		{
			name:   "mixed 1- and 2-byte ranges",
			blocks: "2 begincodespacerange\n<8140> <9FFC>\n<00> <80>\nendcodespacerange\n",
			splits: []split{
				{"\x41\x81\x40", 1, true}, {"\x80", 1, true}, {"\x81\x41", 2, true},
				{"\xA0\x41", 1, false}, {"\x90", 1, false}, {"\x81\x30", 1, false},
			},
		},
		{
			name:   "no match consumes the shortest length",
			blocks: "2 begincodespacerange\n<000000> <00FFFF>\n<0100> <01FF>\nendcodespacerange\n",
			splits: []split{
				{"\x00\x41\x42\x43", 3, true}, {"\x01\x41\x42", 2, true},
				{"\x02\x41\x42", 2, false}, {"\x00\x41", 2, false}, {"\x00", 1, false},
			},
		},
		{
			name:   "a tail shorter than the shortest length is consumed",
			blocks: "1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n",
			splits: []split{{"\x41", 1, false}, {"\x41\x42", 2, true}},
		},
		{
			name:   "4-byte range",
			blocks: "1 begincodespacerange\n<D8000000> <DBFFFFFF>\nendcodespacerange\n",
			splits: []split{{"\xD8\x00\x00\x41\x00", 4, true}, {"\xDC\x00\x00\x41", 4, false}},
		},
		{
			name:   "ranges written out of order",
			blocks: "3 begincodespacerange\n<E0> <FF>\n<00> <7F>\n<A0> <DF>\nendcodespacerange\n",
			splits: []split{{"\x41", 1, true}, {"\xA5", 1, true}, {"\xE1", 1, true}, {"\x90", 1, false}},
		},
		{
			name:   "lengths outside 1 to 4 are not declared",
			blocks: "2 begincodespacerange\n<0000000000> <FFFFFFFFFF>\n<00> <7F>\nendcodespacerange\n",
			splits: []split{{"\x41\x42", 1, true}, {"\x90\x42", 1, false}},
		},
		{
			name:   "no codespace splits two bytes",
			blocks: "",
			splits: []split{{"\x00\x41\x42", 2, true}, {"\x41", 1, false}, {"", 0, false}},
		},
		{
			name:   "empty raw",
			blocks: "1 begincodespacerange\n<00> <FF>\nendcodespacerange\n",
			splits: []split{{"", 0, false}, {"\x41", 1, true}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := cmapValue(t, "", cmapProgram(tt.blocks+bfchars("<01>", "<0041>")))
			cm, _, outcome := parseToUnicode(v, maxCMapEntries)
			if outcome != cmapUsable {
				t.Fatalf("parseToUnicode() outcome = %s, want usable", outcomeName(outcome))
			}
			for _, s := range tt.splits {
				n, matched := cm.split(s.raw)
				if n != s.n || matched != s.matched {
					t.Errorf("split(%q) = %d, %v, want %d, %v", s.raw, n, matched, s.n, s.matched)
				}
			}
		})
	}
}

func TestToUnicodeLookupByValue(t *testing.T) {
	tests := []struct {
		name   string
		blocks string
		code   uint32
		want   string
		ok     bool
	}{
		{"shorter source wins, defined second", bfchars("<0041>", "<0059>", "<41>", "<0058>"), 0x41, "X", true},
		{"shorter source wins, defined first", bfchars("<41>", "<0058>", "<0041>", "<0059>"), 0x41, "X", true},
		{"2-byte source only", bfchars("<0041>", "<0059>"), 0x41, "Y", true},
		{"4-byte source only", bfchars("<00000041>", "<0059>"), 0x41, "Y", true},
		{"shorter bfchar over longer bfrange", "1 beginbfrange\n<0040> <0042> <0061>\nendbfrange\n" + bfchars("<41>", "<0058>"), 0x41, "X", true},
		{"shorter bfrange over longer bfchar", "1 beginbfrange\n<40> <42> <0061>\nendbfrange\n" + bfchars("<0041>", "<0058>"), 0x41, "b", true},
		{"code too wide for the sources", bfchars("<41>", "<0058>"), 0x141, "", false},
		{"unmapped", bfchars("<41>", "<0058>"), 0x42, "", false},
		{"U+0000 in a shorter range falls through to a longer source", "1 beginbfrange\n<00> <FF> <0000>\nendbfrange\n" + bfchars("<0000>", "<0058>"), 0, "X", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cm, _, outcome := parseToUnicode(cmapValue(t, "", cmapProgram(tt.blocks)), maxCMapEntries)
			if outcome != cmapUsable {
				t.Fatalf("parseToUnicode() outcome = %s, want usable", outcomeName(outcome))
			}
			got, ok := cm.lookupByValue(tt.code)
			if !slices.Equal(got, []rune(tt.want)) || ok != tt.ok {
				t.Errorf("lookupByValue(%#x) = %q, %v, want %q, %v", tt.code, string(got), ok, tt.want, tt.ok)
			}
		})
	}
}

// TestToUnicodeLookupIsolated checks that a caller appending to a looked-up
// slice does not change the CMap.
func TestToUnicodeLookupIsolated(t *testing.T) {
	cm, _, _ := parseToUnicode(cmapValue(t, "", cmapProgram(bfchars("<01>", "<0041>", "<02>", "<0042>"))), maxCMapEntries)
	got, _ := cm.lookup(0x01, 1)
	_ = append(got, 'Z')
	checkLookups(t, cm, []cmapLookup{mapped(0x01, 1, "A"), mapped(0x02, 1, "B")})

	// A range's first code and a range ending in U+FFFD return the arena
	// run itself.
	blocks := "2 beginbfrange\n<10> <11> <0061>\n<20> <21> <0041DC00>\nendbfrange\n" + bfchars("<12>", "<0058>", "<22>", "<0059>")
	cm, _, _ = parseToUnicode(cmapValue(t, "", cmapProgram(blocks)), maxCMapEntries)
	for _, code := range []uint32{0x10, 0x20} {
		got, _ := cm.lookup(code, 1)
		_ = append(got, 'Z')
	}
	checkLookups(t, cm, []cmapLookup{
		mapped(0x10, 1, "a"), mapped(0x11, 1, "b"), mapped(0x12, 1, "X"),
		mapped(0x20, 1, "A\uFFFD"), mapped(0x22, 1, "Y"),
	})
}

func FuzzCMap(f *testing.F) {
	seeds := []string{
		"1 begincodespacerange\n<00> <FF>\nendcodespacerange\n" + bfchars("<03>", "<0020>", "<F9>", "<0053>"),
		"1 begincodespacerange\n<8140> <9FFC>\nendcodespacerange\n1 beginbfrange\n<8141> <8143> <0061>\nendbfrange\n",
		"1 beginbfrange\n<0001> <0004> [<0041> <00420043> 5]\nendbfrange\n",
		bfchars("<01>", "<D83DDE00>", "<02>", "<D83D0041>", "<03>", "<>", "<04>", "<0000>"),
		"1 beginbfrange\n<0000> <00FF> <0000>\nendbfrange\n",
		"<01> <0041> endbfchar 2 beginbfchar <01> <0041> <02> endbfchar",
		"5 begin\n",
		codespaces(3) + bfchars("<01>", "<0041>"),
	}
	for _, s := range seeds {
		f.Add(cmapProgram(s), 50)
		f.Add(s, 3)
	}
	f.Fuzz(func(t *testing.T, data string, entries int) {
		v, ok := cmapStream("", data)
		if !ok {
			t.Skip()
		}
		cm, used, outcome := parseToUnicode(v, entries)
		if used < 0 || used > max(entries, 0) || used > maxCMapEntries {
			t.Fatalf("parseToUnicode() used = %d with %d entries", used, entries)
		}
		if (cm != nil) != (outcome == cmapUsable) {
			t.Fatalf("parseToUnicode() CMap = %v with outcome %s", cm, outcomeName(outcome))
		}
		if cm == nil {
			return
		}
		raw := data[:min(len(data), 64)]
		for len(raw) > 0 {
			n, matched := cm.split(raw)
			if n < 1 || n > 4 || n > len(raw) {
				t.Fatalf("split(%q) = %d, %v", raw, n, matched)
			}
			code := uint32(0)
			for i := range n {
				code = code<<8 | uint32(raw[i])
			}
			checkRunes(t, cm, code, n)
			raw = raw[n:]
		}
	})
}

// checkRunes checks that the text of a code is valid and is not U+0000
// alone, through both lookups.
func checkRunes(t *testing.T, cm *toUnicode, code uint32, n int) {
	t.Helper()
	for _, l := range [][]rune{lookupRunes(cm.lookup(code, n)), lookupRunes(cm.lookupByValue(code))} {
		if len(l) == 1 && l[0] == 0 {
			t.Fatalf("code %#x maps to U+0000 alone", code)
		}
		for _, r := range l {
			if !utf8.ValidRune(r) {
				t.Fatalf("code %#x maps to invalid rune %#x", code, r)
			}
		}
		if len(l) > maxDstUnits {
			t.Fatalf("code %#x maps to %d runes", code, len(l))
		}
	}
}

// lookupRunes returns the runes of a lookup, nil if unmapped.
func lookupRunes(r []rune, ok bool) []rune {
	if !ok {
		return nil
	}
	return r
}
