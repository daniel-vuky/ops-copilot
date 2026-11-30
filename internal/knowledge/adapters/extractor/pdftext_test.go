package extractor

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// makePDFWith returns a PDF with one page per content stream, like
// makePDF, whose pages have the fonts in fonts under their names. Each
// font is one or more objects: the font dictionary first, then the objects
// it refers to as {1}, {2} and so on.
func makePDFWith(fonts map[string][]string, contents ...string) []byte {
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", ""}
	var res strings.Builder
	for _, name := range slices.Sorted(maps.Keys(fonts)) {
		font := fonts[name]
		first := len(objs) + 1
		for _, obj := range font {
			for i := len(font) - 1; i >= 1; i-- {
				obj = strings.ReplaceAll(obj, fmt.Sprintf("{%d}", i), fmt.Sprintf("%d 0 R", first+i))
			}
			objs = append(objs, obj)
		}
		fmt.Fprintf(&res, "/%s %d 0 R ", name, first)
	}
	kids := make([]string, 0, len(contents))
	for _, c := range contents {
		page := len(objs) + 1
		kids = append(kids, fmt.Sprintf("%d 0 R", page))
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] "+
				"/Resources << /Font << %s>> >> /Contents %d 0 R >>", res.String(), page+1),
			pdfStream("", c),
		)
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(contents))
	return writePDF(objs)
}

// toUnicodeCMap returns a ToUnicode CMap with two-byte codes that maps
// each code to its destination; pairs alternate "<code>" and "<dst>".
func toUnicodeCMap(pairs ...string) string {
	var b strings.Builder
	b.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n" +
		"/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n" +
		"1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	fmt.Fprintf(&b, "%d beginbfchar\n", len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		fmt.Fprintf(&b, "%s %s\n", pairs[i], pairs[i+1])
	}
	b.WriteString("endbfchar\nendcmap\nCMapName currentdict /CMap defineresource pop\nend\nend")
	return b.String()
}

// Fonts of the text-walk fixtures, as makePDFWith takes them.
var (
	// helveticaFont has no /Widths, like a standard 14 font written by
	// ReportLab or FPDF.
	helveticaFont = []string{"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>"}
	// widthsFont has /Widths: the space (code 32) is a quarter of an em
	// wide and every code from 33 to 126 half an em, so at 10 points a
	// letter advances 5 and a space 2.5.
	widthsFont = []string{"<< /Type /Font /Subtype /Type1 /BaseFont /Times-Roman /Encoding /WinAnsiEncoding " +
		"/FirstChar 32 /LastChar 126 /Widths [250 " + numbers(94, "500") + "] >>"}
	// macRomanFont is widthsFont with /MacRomanEncoding, where the code
	// \351 is È instead of é.
	macRomanFont = []string{"<< /Type /Font /Subtype /Type1 /BaseFont /Times-Roman /Encoding /MacRomanEncoding " +
		"/FirstChar 32 /LastChar 126 /Widths [250 " + numbers(94, "500") + "] >>"}
	// wordFont is a Type0 Identity-H font with a ToUnicode CMap, as Word
	// and Chrome write: 0001 W, 0002 o, 0003 r, 0004 d, 0005 n, 0006 e,
	// 0007 x, 0008 t, 0009 space, 000A s, 0020 s. /W gives the codes 1 to
	// 8 half an em, in both of its forms; 0009, 000A and 0020 are not in
	// /W and take /DW, a quarter of an em.
	wordFont = []string{
		"<< /Type /Font /Subtype /Type0 /BaseFont /Calibri /Encoding /Identity-H /ToUnicode {1} " +
			"/DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /Calibri " +
			"/CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> " +
			"/DW 250 /W [1 [500 500 500 500] 5 8 500] >>] >>",
		pdfStream("", toUnicodeCMap(
			"<0001>", "<0057>", "<0002>", "<006F>", "<0003>", "<0072>", "<0004>", "<0064>",
			"<0005>", "<006E>", "<0006>", "<0065>", "<0007>", "<0078>", "<0008>", "<0074>",
			"<0009>", "<0020>", "<000A>", "<0073>", "<0020>", "<0073>",
		)),
	}
	// gapFont is a Type0 Identity-H font whose code 0003 is a glyph a
	// quarter of an em wide with an empty ToUnicode destination, like an
	// unmapped space glyph: 0001 a, 0002 b, each half an em.
	gapFont = []string{
		"<< /Type /Font /Subtype /Type0 /BaseFont /Gap /Encoding /Identity-H /ToUnicode {1} " +
			"/DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /Gap " +
			"/CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> " +
			"/W [1 [500 500 250]] >>] >>",
		pdfStream("", toUnicodeCMap("<0001>", "<0061>", "<0002>", "<0062>", "<0003>", "<>")),
	}
	// gapFontNoWidths is gapFont with no /Encoding: the library still
	// decodes it through its ToUnicode CMap, but only Identity-H fonts have
	// known widths.
	gapFontNoWidths = []string{
		strings.Replace(gapFont[0], "/Encoding /Identity-H ", "", 1),
		gapFont[1],
	}
)

// pdfTextTest is a one-page fixture: its content stream and the page text
// parsePDF must return.
type pdfTextTest struct {
	name, content, want string
}

// runPDFTextTests checks each test on a one-page PDF with fonts.
func runPDFTextTests(t *testing.T, fonts map[string][]string, tests []pdfTextTest) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pages, err := parsePDF(makePDFWith(fonts, tt.content), 100000)
			if err != nil {
				t.Fatalf("parsePDF() error = %v, want %q", err, tt.want)
			}
			if want := []Page{{Text: tt.want}}; !reflect.DeepEqual(pages, want) {
				t.Errorf("parsePDF() = %q, want %q", pages, want)
			}
		})
	}
}

// pdfLaTeXTests use widthsFont as F1. LaTeX writes a word gap as a TJ
// adjustment of about -333 and kerning as small ones; a line is a Td.
var pdfLaTeXTests = []pdfTextTest{
	{
		name:    "scale 1",
		content: `BT /F1 10 Tf 72 700 Td [(W)80(ord)-333(next)] TJ 0 -12 Td (line two) Tj ET`,
		want:    "Word next\nline two",
	},
	{
		// The size lives in Tm: the em is still 10 user units.
		name:    "Tm scaled by 10",
		content: `BT /F1 1 Tf 10 0 0 10 72 700 Tm [(W)80(ord)-333(next)] TJ 0 -1.2 Td (line two) Tj ET`,
		want:    "Word next\nline two",
	},
	{
		name:    "Tm scaled by 0.1",
		content: `BT /F1 100 Tf .1 0 0 .1 72 700 Tm [(W)80(ord)-333(next)] TJ 0 -120 Td (line two) Tj ET`,
		want:    "Word next\nline two",
	},
	{
		// The CTM doubles everything: the em is 20 and the line step 24.
		name:    "cm scaled by 2",
		content: `2 0 0 2 0 0 cm BT /F1 10 Tf 36 350 Td [(W)80(ord)-333(next)] TJ 0 -12 Td (line two) Tj ET`,
		want:    "Word next\nline two",
	},
	{
		// "one" ends at 87 and "two" starts at 90: a gap of 0.3 em. "two"
		// ends at 105, where "s" starts: no gap.
		name:    "Tm per word with widths",
		content: `BT /F1 10 Tf 1 0 0 1 72 700 Tm (one) Tj 1 0 0 1 90 700 Tm (two) Tj 1 0 0 1 105 700 Tm (s) Tj ET`,
		want:    "one twos",
	},
	{
		// 1500 moves back 1.5 em: more than one em behind is a new word.
		name:    "TJ moving back more than one em",
		content: `BT /F1 10 Tf 72 700 Td [(ab) 1500 (cd)] TJ ET`,
		want:    "ab cd",
	},
	{
		name:    "TJ moving back less than one em",
		content: `BT /F1 10 Tf 72 700 Td [(ab) 900 (cd)] TJ ET`,
		want:    "abcd",
	},
	{
		// "ab" ends at 82; "cd" starts at 66, 1.6 em behind it.
		name:    "Td more than one em behind the previous end",
		content: `BT /F1 10 Tf 72 700 Td (ab) Tj -6 0 Td (cd) Tj ET`,
		want:    "ab cd",
	},
	{
		// "cd" starts at 73, 0.9 em behind the end of "ab".
		name:    "Td less than one em behind the previous end",
		content: `BT /F1 10 Tf 72 700 Td (ab) Tj 1 0 Td (cd) Tj ET`,
		want:    "abcd",
	},
}

func TestParsePDFLaTeXStyle(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": widthsFont}, pdfLaTeXTests)
}

// pdfNoWidthsTests use helveticaFont as F1, which has no widths: a run's
// end is unknown, so runs are joined by TJ adjustments and baselines.
var pdfNoWidthsTests = []pdfTextTest{
	{
		name:    "a word split across two Tj",
		content: `BT /F1 12 Tf 72 700 Td (Hel) Tj (lo) Tj ET`,
		want:    "Hello",
	},
	{
		name:    "TJ with kerning and a word gap",
		content: `BT /F1 10 Tf 72 700 Td [(W)80(ord)-333(next)] TJ ET`,
		want:    "Word next",
	},
	{
		// "next" starts on the baseline of "lo" after a Td: rule 4.
		name:    "a word placed by Td on the same line",
		content: `BT /F1 12 Tf 72 700 Td (Hel) Tj (lo) Tj 100 0 Td (next) Tj ET`,
		want:    "Hello next",
	},
	{
		name:    "a word placed by Td on the next line",
		content: `BT /F1 12 Tf 72 700 Td (Hel) Tj (lo) Tj 0 -14 Td (next) Tj ET`,
		want:    "Hello\nnext",
	},
	{
		name:    "Tm per word on one baseline",
		content: `BT /F1 10 Tf 1 0 0 1 72 700 Tm (one) Tj 1 0 0 1 100 700 Tm (two) Tj 1 0 0 1 130 700 Tm (three) Tj ET`,
		want:    "one two three",
	},
	{
		// An empty string has a known advance of zero in any font.
		name:    "an empty string inside a TJ",
		content: `BT /F1 12 Tf 72 700 Td [(Hel)()(lo)] TJ ET`,
		want:    "Hello",
	},
	{
		name:    "an empty Tj between two halves of a word",
		content: `BT /F1 12 Tf 72 700 Td (Hel) Tj () Tj (lo) Tj ET`,
		want:    "Hello",
	},
	{
		// "up" starts on the baseline of "abc" but runs up the page: rule
		// 4 sees the other direction.
		name:    "a rotated run after a run of unknown width",
		content: `BT /F1 10 Tf 72 700 Td (abc) Tj 0 1 -1 0 72 700 Tm (up) Tj ET`,
		want:    "abc\nup",
	},
}

func TestParsePDFNoWidths(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": helveticaFont}, pdfNoWidthsTests)
}

// wordPrefix flips the page like Word and Chrome do and starts a line at
// 72, 100 from the top in 11-point wordFont: user space is then upright
// with the line at 72, 692, the em is 11 and "Word" advances 22.
const wordPrefix = `1 0 0 -1 0 792 cm BT 1 0 0 -1 72 100 Tm /F1 11 Tf `

// pdfWordStyleTests use wordFont as F1.
var pdfWordStyleTests = []pdfTextTest{
	{
		// "Wo" advances 11, and the Td puts "rd" exactly there.
		name:    "a word split across two Tj at the exact advance after a Td",
		content: wordPrefix + `<00010002> Tj 11 0 Td <00030004> Tj ET`,
		want:    "Word",
	},
	{
		// "next" starts at 25.3: 3.3 past the end of "Word", 0.3 em.
		name:    "a gap of 0.3 em after a Td",
		content: wordPrefix + `<0001000200030004> Tj 25.3 0 Td <0005000600070008> Tj ET`,
		want:    "Word next",
	},
	{
		// In the flipped space y = 114 is 14 below the first line.
		name:    "the next line placed by Tm",
		content: wordPrefix + `<0001000200030004> Tj 1 0 0 -1 72 114 Tm <0005000600070008> Tj ET`,
		want:    "Word\nnext",
	},
	{
		// The space glyph ends the first run, so the -200 gap adds no
		// second space.
		name:    "TJ with a real space glyph and Tw",
		content: wordPrefix + `5 Tw [<00010002000300040009> -200 <0005000600070008>] TJ ET`,
		want:    "Word next",
	},
	{
		// Tw applies to the single-byte code 32 only, never to a two-byte
		// code, even one whose low byte is 32: "Words" with 0020 as its
		// "s" advances 24.75 and "next" starts 3.3 past it. With 5 Tw
		// applied to 0020 "Words" would end at 29.75, past that start.
		name:    "Tw does not widen a two-byte code",
		content: wordPrefix + `5 Tw <00010002000300040020> Tj 28.05 0 Td <0005000600070008> Tj ET`,
		want:    "Words next",
	},
	{
		// "s" (000A) is not in /W and takes /DW 250: "Words" advances
		// 24.75 and "next" starts 3.3 past it. With the default /DW of
		// 1000 "Words" would end at 33, past the start of "next".
		name:    "a code not in /W takes /DW",
		content: wordPrefix + `<0001000200030004000A> Tj 28.05 0 Td <0005000600070008> Tj ET`,
		want:    "Words next",
	},
}

func TestParsePDFWordStyle(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": wordFont}, pdfWordStyleTests)
}

// pdfDeepQ sets F1, saves the state once, sets F2, then nests 300 more
// q (past the cap of 256) and closes them: F2 must be back, and the last
// Q brings F1 back.
var pdfDeepQ = `/F1 10 Tf q /F2 10 Tf ` + strings.Repeat("q ", 300) + strings.Repeat("Q ", 300) +
	`BT 72 700 Td (caf\351) Tj ET Q BT 72 680 Td (caf\351) Tj ET`

// pdfTextStateTests use widthsFont as F1, macRomanFont as F2, gapFont as
// F3 and gapFontNoWidths as F4. At 10 points a letter of F1 advances 5
// and a space 2.5.
var pdfTextStateTests = []pdfTextTest{
	{
		name:    "' moves to the next line",
		content: `BT /F1 10 Tf 12 TL 72 700 Td (one) Tj (two) ' ET`,
		want:    "one\ntwo",
	},
	{
		// " sets Tw to 0, then Tc to 3: "two" advances 3 x (5 + 3) = 24,
		// so "s" at 24 0 Td continues it. Tw and Tc swapped would advance
		// 15 and leave a gap of 0.9 em.
		name:    `" sets Tw, then Tc, and moves to the next line`,
		content: `BT /F1 10 Tf 12 TL 72 700 Td (one) Tj 0 3 (two) " 24 0 Td (s) Tj ET`,
		want:    "one\ntwos",
	},
	{
		// The aw operand is a name, so " sets neither Tw nor Tc but still
		// shows "two" on the next line: with Tc still 2 "two" advances
		// 3 x (5 + 2) = 21, where "s" starts. Tc set to 0 would end "two"
		// at 15 and leave a gap of 0.6 em.
		name:    `" with a spacing operand that is not a number keeps Tw and Tc`,
		content: `BT /F1 10 Tf 2 Tc 12 TL 72 700 Td (one) Tj /x 0 (two) " 21 0 Td (s) Tj ET`,
		want:    "one\ntwos",
	},
	{
		// At 50 Tz "ab" advances 5, so "cd" at 7 is 0.2 em past it; the em
		// stays 10. Unscaled, "ab" would end at 10, past the start of "cd".
		name:    "Tz scales the advance",
		content: `BT /F1 10 Tf 50 Tz 72 700 Td (ab) Tj 7 0 Td (cd) Tj ET`,
		want:    "ab cd",
	},
	{
		name:    "Q restores the font",
		content: `BT /F1 10 Tf 72 700 Td q /F2 8 Tf Q (caf\351) Tj ET`,
		want:    "café",
	},
	{
		name:    "Q on an empty stack is ignored",
		content: `Q BT /F1 10 Tf 72 700 Td (a) Tj ET`,
		want:    "a",
	},
	{
		name:    "q nested past the cap",
		content: pdfDeepQ,
		want:    "cafÈ\ncafé",
	},
	{
		// The rise is not part of the position, so the superscript stays
		// on the line although it is 0.6 em up.
		name:    "Ts superscript after a Td on the same line",
		content: `BT /F1 10 Tf 72 700 Td (x) Tj 5 0 Td 6 Ts (2) Tj ET`,
		want:    "x2",
	},
	{
		// 0003 decodes to nothing; its advance of 0.25 em is a gap.
		name:    "an empty-text run between two words",
		content: `BT /F3 10 Tf 72 700 Td [<0001> <0003> <0002>] TJ ET`,
		want:    "a b",
	},
	{
		// "a" ends at 77, where the Td puts the empty run; the empty run
		// moves the position on to 79.5, so "b" starts 0.25 em past "a".
		name:    "an empty-text run after a Td moves the position",
		content: `BT /F3 10 Tf 72 700 Td <0001> Tj 5 0 Td <0003> Tj <0002> Tj ET`,
		want:    "a b",
	},
	{
		// The empty run's width is unknown, so the displacement is: "b" is
		// joined by its baseline alone (rule 4).
		name:    "an empty-text run of unknown width",
		content: `BT /F4 10 Tf 72 700 Td [<0001> <0003> <0002>] TJ ET`,
		want:    "a b",
	},
	{
		// "up" starts where "abc" ends, but runs up the page.
		name:    "rotated text after horizontal text",
		content: `BT /F1 10 Tf 72 700 Td (abc) Tj 0 1 -1 0 87 700 Tm (up) Tj ET`,
		want:    "abc\nup",
	},
	{
		// With 2 Tc "ab" advances 14, where "cd" starts.
		name:    "Tc widens the advance",
		content: `BT /F1 10 Tf 2 Tc 72 700 Td (ab) Tj 14 0 Td (cd) Tj ET`,
		want:    "abcd",
	},
	{
		// With 4 Tw "a b" advances 5 + 6.5 + 5 = 16.5, where "c" starts.
		name:    "Tw widens the space of a justified line",
		content: `BT /F1 10 Tf 4 Tw 72 700 Td (a b) Tj 16.5 0 Td (c) Tj ET`,
		want:    "a bc",
	},
	{
		// "one " advances 21.5 and "two" starts 0.5 em later, but "one "
		// already ends in a space.
		name:    "no second space after a justified space",
		content: `BT /F1 10 Tf 4 Tw 72 700 Td (one ) Tj 26.5 0 Td (two) Tj ET`,
		want:    "one two",
	},
	{
		// "ab" ends at 82 and "cd" starts at 83 at scale 1: 0.1 em, no
		// space. At scale 2 "cd" would be at 166, 1400: another line.
		name:    "Q restores the CTM",
		content: `BT /F1 10 Tf 72 700 Td (ab) Tj ET q 2 0 0 2 0 0 cm Q BT /F1 10 Tf 83 700 Td (cd) Tj ET`,
		want:    "abcd",
	},
}

// trackedFont is a Type0 Identity-H font whose codes are the Unicode code
// points of the ASCII letters and the space, mapped by a ToUnicode CMap as
// Chrome's Skia writes them: each letter is half an em wide (/DW) and the
// space a quarter. At 10 points a letter advances 5 and a space 2.5.
var trackedFont = func() []string {
	var pairs []string
	for _, r := range " ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz" {
		code := fmt.Sprintf("<%04X>", r)
		pairs = append(pairs, code, code)
	}
	return []string{
		"<< /Type /Font /Subtype /Type0 /BaseFont /Tracked /Encoding /Identity-H /ToUnicode {1} " +
			"/DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /Tracked " +
			"/CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> " +
			"/DW 500 /W [32 [250]] >>] >>",
		pdfStream("", toUnicodeCMap(pairs...)),
	}
}()

// trackedRuns returns text in trackedFont at 10 points the way Chrome
// writes CSS letter-spacing: one Tj per glyph, each placed by a Td that
// adds 2 (0.2 em) to the glyph's advance, spaces included.
func trackedRuns(text string) string {
	var b strings.Builder
	for _, r := range text {
		step := 7.0
		if r == ' ' {
			step = 4.5
		}
		fmt.Fprintf(&b, "<%04X> Tj %g 0 Td ", r, step)
	}
	return b.String()
}

// hexRun returns text as one Tj in trackedFont.
func hexRun(text string) string {
	var b strings.Builder
	b.WriteString("<")
	for _, r := range text {
		fmt.Fprintf(&b, "%04X", r)
	}
	b.WriteString("> Tj ")
	return b.String()
}

// pdfTrackingTests use widthsFont as F1 and trackedFont as F7. Between two
// single-glyph runs a word space needs a gap of more than trackingEm (0.5
// em), so letter-spaced text stays one word; longer runs keep wordGapEm.
var pdfTrackingTests = []pdfTextTest{
	{
		// Chrome's letter-spacing: 0.2 em between glyphs, real space glyphs
		// between words; "percent" is one run with no tracking.
		name:    "one Td per glyph with 0.2 em tracking",
		content: `BT /F7 10 Tf 72 700 Td ` + trackedRuns("TRACKING FIFTEEN ") + hexRun("percent") + `ET`,
		want:    "TRACKING FIFTEEN percent",
	},
	{
		name:    "TJ with 0.2 em tracking",
		content: `BT /F1 10 Tf 72 700 Td [(H)-200(E)-200(Y)] TJ ET`,
		want:    "HEY",
	},
	{
		name:    "a TJ gap of 0.6 em between single glyphs",
		content: `BT /F1 10 Tf 72 700 Td [(A)-600(B)] TJ ET`,
		want:    "A B",
	},
	{
		// "A" ends at 77 and "B" starts at 83: 0.6 em.
		name:    "a Td gap of 0.6 em between single glyphs",
		content: `BT /F1 10 Tf 72 700 Td (A) Tj 11 0 Td (B) Tj ET`,
		want:    "A B",
	},
	{
		// Guard: runs of more than one glyph keep wordGapEm.
		name:    "a TJ gap of 0.2 em between longer runs",
		content: `BT /F1 10 Tf 72 700 Td [(ab)-200(cd)] TJ ET`,
		want:    "ab cd",
	},
}

func TestParsePDFLetterSpacing(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": widthsFont, "F7": trackedFont}, pdfTrackingTests)
}

func TestParsePDFTextState(t *testing.T) {
	fonts := map[string][]string{"F1": widthsFont, "F2": macRomanFont, "F3": gapFont, "F4": gapFontNoWidths}
	runPDFTextTests(t, fonts, pdfTextStateTests)
}

// pdfLenientTests use helveticaFont as F1. An operator uses its last
// operands and is skipped when they are too few or of the wrong type.
var pdfLenientTests = []pdfTextTest{
	{name: "extra operands", content: `BT /F1 10 Tf 1 2 3 72 700 Td (a) Tj ET`, want: "a"},
	{name: "too few operands", content: `BT /F1 10 Tf 700 Td (b) Tj ET`, want: "b"},
	{name: "1e400 is an unknown operator", content: `BT /F1 10 Tf 72 700 Td 1e400 (c) Tj ET`, want: "c"},
	{name: "Tf with one operand", content: `BT /F1 Tf 72 700 Td (d) Tj ET`, want: "d"},
	{
		name:    `" with only its string`,
		content: `BT /F1 10 Tf 12 TL 72 700 Td (one) Tj (two) " ET`,
		want:    "one\ntwo",
	},
	{
		name:    `" with spacing operands that are not numbers`,
		content: `BT /F1 10 Tf 12 TL 72 700 Td (one) Tj /x /y (two) " ET`,
		want:    "one\ntwo",
	},
}

func TestParsePDFLenientOperands(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": helveticaFont}, pdfLenientTests)
}

// pdfNonFinite scales the CTM twice by 1e199, a real written out in full
// (an integer that long fails in the lexer): the product is infinite.
var pdfNonFinite = func() string {
	big := "1" + strings.Repeat("0", 199) + ".0"
	scale := big + " 0 0 " + big + " 0 0 cm "
	return `BT /F1 10 Tf 72 700 Td (x) Tj ET ` + scale + scale + `BT /F1 10 Tf 72 680 Td (y) Tj ET`
}()

func TestParsePDFNonFinite(t *testing.T) {
	for name, font := range map[string][]string{"no widths": helveticaFont, "widths": widthsFont} {
		t.Run(name, func(t *testing.T) {
			pages, err := parsePDF(makePDFWith(map[string][]string{"F1": font}, pdfNonFinite), 100000)
			if err != nil {
				t.Fatalf("parsePDF() error = %v", err)
			}
			if len(pages) != 1 || pages[0].Text != "x y" && pages[0].Text != "x\ny" {
				t.Errorf("parsePDF() = %q, want %q or %q", pages, "x y", "x\ny")
			}
		})
	}
}

// pdfDegenerateEmTests use helveticaFont as F1. A run whose geometry is
// unknown has no em; rule 2 then takes the em of the other run, or, when
// neither has one, any displacement but zero as a space.
var pdfDegenerateEmTests = []pdfTextTest{
	{
		// "a" is shown at 1e300 points under a Tm scaled by 1e10, so its
		// em is infinite; "b" at 1e-10 points has an em of 1, and the -600
		// moves it 0.6 em past "a", past trackingEm for two single glyphs.
		name: "a gap after a run with an infinite em",
		content: `BT /F1 1` + strings.Repeat("0", 300) + `.0 Tf 10000000000 0 0 10000000000 72 700 Tm (a) Tj ` +
			`/F1 .0000000001 Tf [-600 (b)] TJ ET`,
		want: "a b",
	},
	{
		// Tm has no y axis, so neither run has an em; -500 moves "b" 5
		// along the line.
		name:    "a gap between runs with no em",
		content: `BT /F1 10 Tf 1 0 0 0 72 700 Tm [(a) -500 (b)] TJ ET`,
		want:    "a b",
	},
	{
		name:    "no gap between runs with no em",
		content: `BT /F1 10 Tf 1 0 0 0 72 700 Tm [(a) (b)] TJ ET`,
		want:    "ab",
	},
}

func TestParsePDFDegenerateEm(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": helveticaFont}, pdfDegenerateEmTests)
}

// Content streams of TestParsePDFContentsArray. Each ends with a newline,
// as most producers write them; TestParsePDFContentsArrayNoSeparator has
// streams that end with no white space.
const (
	pdfContentsOne = "BT /F1 10 Tf 72 700 Td (one) Tj ET\n"
	pdfContentsTwo = "BT /F1 10 Tf 72 680 Td (two) Tj ET\n"
)

func TestParsePDFContentsArray(t *testing.T) {
	data := writePDF([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 4 0 R >> >> /Contents [5 0 R 6 0 R] >>",
		helveticaFont[0],
		pdfStream("", pdfContentsOne),
		pdfStream("", pdfContentsTwo),
	})
	pages, err := parsePDF(data, 100000)
	if err != nil {
		t.Fatalf("parsePDF() error = %v", err)
	}
	if want := []Page{{Text: "one\ntwo"}}; !reflect.DeepEqual(pages, want) {
		t.Errorf("parsePDF() = %q, want %q", pages, want)
	}
}

// contentsPDF returns a three-page PDF whose pages have widthsFont as F1
// and macRomanFont as F2. Page 1 shows "a" and page 3 shows "c"; page 2's
// /Contents is contents, in which {1}, {2} and so on refer to streams, in
// order.
func contentsPDF(contents string, streams ...string) []byte {
	objs := make([]string, len(streams))
	for i, s := range streams {
		objs[i] = pdfStream("", s)
	}
	return contentsPDFObjects(contents, objs...)
}

// contentsPDFObjects is contentsPDF with whole objects, such as streams
// with a filter, in place of the data of unfiltered streams.
func contentsPDFObjects(contents string, streams ...string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 5 0 R 7 0 R] /Count 3 >>",
		"<< /Type /Page /Parent 2 0 R /Resources 9 0 R /Contents 4 0 R >>",
		pdfStream("", `BT /F1 10 Tf 72 700 Td (a) Tj ET`),
		"<< /Type /Page /Parent 2 0 R /Resources 9 0 R /Contents 6 0 R >>",
		"", // page 2's /Contents, filled in below
		"<< /Type /Page /Parent 2 0 R /Resources 9 0 R /Contents 8 0 R >>",
		pdfStream("", `BT /F1 10 Tf 72 700 Td (c) Tj ET`),
		"<< /Font << /F1 10 0 R /F2 11 0 R >> >>",
		widthsFont[0],
		macRomanFont[0],
	}
	for i := len(streams); i >= 1; i-- {
		contents = strings.ReplaceAll(contents, fmt.Sprintf("{%d}", i), fmt.Sprintf("%d 0 R", len(objs)+i))
	}
	objs[5] = contents
	objs = append(objs, streams...)
	return writePDF(objs)
}

// checkContentsPDF checks that data, from contentsPDF, reads as pages and
// that its page 2 failed as wantFailed says.
func checkContentsPDF(t *testing.T, data []byte, want []Page, wantFailed bool) {
	t.Helper()
	pages, err := parsePDF(data, 100000)
	if err != nil {
		t.Fatalf("parsePDF() error = %v, want %q", err, want)
	}
	if !reflect.DeepEqual(pages, want) {
		t.Errorf("parsePDF() = %q, want %q", pages, want)
	}
	text, failed, err := readPage(pdfPages(t, data)[1], &textBudget{left: 100000})
	if err != nil || failed != wantFailed || text != want[1].Text {
		t.Errorf("readPage(page 2) = %q, %v, %v, want %q, %v, nil", text, failed, err, want[1].Text, wantFailed)
	}
}

// TestParsePDFContentsArrayNoSeparator checks that the streams of a
// /Contents array are read one at a time: a stream that ends with no white
// space does not run into the next one.
func TestParsePDFContentsArrayNoSeparator(t *testing.T) {
	tests := []struct {
		name     string
		one, two string
		want     string
	}{
		{
			name: "a text object across the two streams",
			one:  `BT /F1 10 Tf 72 700 Td (one) Tj`,
			two:  `ET BT /F1 10 Tf 72 680 Td (two) Tj ET`,
			want: "one\ntwo",
		},
		{
			// "one" ends at 87; BT resets the line matrix, so "two" starts
			// at 90, a word gap further on the same line.
			name: "ET at the end of one stream, BT at the start of the next",
			one:  `BT /F1 10 Tf 72 700 Td (one) Tj ET`,
			two:  `BT /F1 10 Tf 90 700 Td (two) Tj ET`,
			want: "one two",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := contentsPDF("[{1} {2}]", tt.one, tt.two)
			checkContentsPDF(t, data, []Page{{Text: "a"}, {Text: tt.want}, {Text: "c"}}, false)
		})
	}
}

// TestParsePDFContentsArrayState checks that the text state and the CTM
// set in one stream of a /Contents array hold in the next.
func TestParsePDFContentsArrayState(t *testing.T) {
	tests := []struct {
		name     string
		one, two string
		want     string
	}{
		{
			// \351 is È in F2's MacRomanEncoding, and é with no font.
			name: "the font",
			one:  `BT /F2 10 Tf 72 700 Td`,
			two:  `(caf\351) Tj ET`,
			want: "cafÈ",
		},
		{
			// The CTM doubles everything: "ab" ends at 46 in text space,
			// where "cd" starts. Without the CTM "cd" would be far below.
			name: "the CTM",
			one:  `2 0 0 2 0 0 cm BT /F1 10 Tf 36 350 Td (ab) Tj ET`,
			two:  `BT /F1 10 Tf 46 350 Td (cd) Tj ET`,
			want: "abcd",
		},
		{
			// The Q of the second stream restores the CTM saved by the q
			// of the first: "cd" is placed in the doubled space again,
			// not 200 units lower.
			name: "the q stack",
			one:  `2 0 0 2 0 0 cm BT /F1 10 Tf 36 350 Td (ab) Tj ET q 1 0 0 1 0 -100 cm`,
			two:  `Q BT /F1 10 Tf 46 350 Td (cd) Tj ET`,
			want: "abcd",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The first stream ends with a newline, so that only the
			// state carried between the streams is checked.
			data := contentsPDF("[{1} {2}]", tt.one+"\n", tt.two)
			checkContentsPDF(t, data, []Page{{Text: "a"}, {Text: tt.want}, {Text: "c"}}, false)
		})
	}
}

// TestParsePDFContentsArrayElements checks the kinds and the number of the
// elements of a /Contents array. A null element is skipped. Any other
// element that is not a stream fails the page when its turn comes, keeping
// the text read before it. An array longer than maxContentStreams fails
// the page before any element is read.
func TestParsePDFContentsArrayElements(t *testing.T) {
	const b, x = `BT /F1 10 Tf 72 700 Td (b) Tj ET`, `BT /F1 10 Tf 72 680 Td (x) Tj ET`
	tests := []struct {
		name       string
		contents   string
		want       string
		wantFailed bool
	}{
		{name: "null elements", contents: "[null {1} null]", want: "b"},
		{name: "a number", contents: "[{1} 5 {2}]", want: "b", wantFailed: true},
		{name: "a nested array", contents: "[{1} [{2}] {2}]", want: "b", wantFailed: true},
		{name: "a dictionary", contents: "[{1} << /A 1 >> {2}]", want: "b", wantFailed: true},
		{name: "a name", contents: "[{1} /X {2}]", want: "b", wantFailed: true},
		{name: "an empty array", contents: "[]", want: ""},
		{
			name:     "maxContentStreams elements",
			contents: "[{1}" + strings.Repeat(" null", maxContentStreams-1) + "]",
			want:     "b",
		},
		{
			name:       "one element past maxContentStreams",
			contents:   "[{1}" + strings.Repeat(" null", maxContentStreams) + "]",
			want:       "",
			wantFailed: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := contentsPDF(tt.contents, b, x)
			checkContentsPDF(t, data, []Page{{Text: "a"}, {Text: tt.want}, {Text: "c"}}, tt.wantFailed)
		})
	}
}

// TestParsePDFContentsArrayReaders checks that each stream of a /Contents
// array is opened when its turn comes: a stream that cannot be decoded
// fails the page after the text of the streams before it, and the streams
// after it are not read. A reference to a missing object reads as null and
// is skipped.
func TestParsePDFContentsArrayReaders(t *testing.T) {
	b := pdfStream("", `BT /F1 10 Tf 72 700 Td (b) Tj ET`)
	x := pdfStream("", `BT /F1 10 Tf 72 680 Td (x) Tj ET`)
	tests := []struct {
		name       string
		contents   string
		middle     string
		want       string
		wantFailed bool
	}{
		{
			name:       "a damaged Flate stream",
			contents:   "[{1} {2} {3}]",
			middle:     pdfStream("/Filter /FlateDecode", "not zlib data"),
			want:       "b",
			wantFailed: true,
		},
		{
			name:       "a filter the library does not support",
			contents:   "[{1} {2} {3}]",
			middle:     pdfStream("/Filter /JBIG2Decode", "not an image"),
			want:       "b",
			wantFailed: true,
		},
		{
			// Object 99 does not exist; {2} is still written, unused.
			name:     "a reference to a missing object",
			contents: "[{1} 99 0 R {3}]",
			middle:   pdfStream("", `BT /F1 10 Tf 72 690 Td (unused) Tj ET`),
			want:     "b\nx",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := contentsPDFObjects(tt.contents, b, tt.middle, x)
			checkContentsPDF(t, data, []Page{{Text: "a"}, {Text: tt.want}, {Text: "c"}}, tt.wantFailed)
		})
	}
}

// TestParsePDFContentsArraySplit characterises the limitations of reading
// a /Contents array one stream at a time: operands left at the end of one
// stream are dropped, so the operator that takes them in the next stream
// is skipped and the old font or position stays, and so is a TJ whose
// array is closed in the next stream; T* and " still run. A split inside
// a token fails the page (a string) or loses the token (a name).
func TestParsePDFContentsArraySplit(t *testing.T) {
	tests := []struct {
		name       string
		one, two   string
		want       string
		wantFailed bool
	}{
		{
			// Td has no operands left: "y" follows "x" on its line.
			name: "Td operands in the first stream",
			one:  `BT /F1 10 Tf 72 700 Td (x) Tj 0 -20`,
			two:  `Td (y) Tj ET`,
			want: "xy",
		},
		{
			// The first stream's array ends with it; the stray ] of the
			// second reads as null, which TJ does not show.
			name: "a TJ array closed in the second stream",
			one:  `BT /F1 10 Tf 72 700 Td (x) Tj [ (a) 10`,
			two:  `(b) ] TJ (y) Tj ET`,
			want: "xy",
		},
		{
			// Tf is skipped, so F2 stays: \351 is È in its MacRoman, é in F1.
			name: "Tf operands in the first stream",
			one:  `BT /F2 10 Tf 72 700 Td (x) Tj /F1 10`,
			two:  `Tf (\351) Tj ET`,
			want: "xÈ",
		},
		{
			name: "T* takes no operands and still runs",
			one:  `BT /F1 10 Tf 12 TL 72 700 Td (x) Tj 1 2`,
			two:  `T* (y) Tj ET`,
			want: "x\ny",
		},
		{
			// The spacing operands are dropped; the string is shown.
			name: `" with its spacing in the first stream`,
			one:  `BT /F1 10 Tf 12 TL 72 700 Td (x) Tj 1 2`,
			two:  `(y) " ET`,
			want: "x\ny",
		},
		{
			// The name is cut into /F and 1: Tf finds no name and is
			// skipped.
			name: "a name split across the streams",
			one:  `BT /F2 10 Tf 72 700 Td (x) Tj /F`,
			two:  `1 10 Tf (\351) Tj ET`,
			want: "xÈ",
		},
		{
			// The first stream ends inside a string: the library fails
			// the page there, keeping "x".
			name:       "a string split across the streams",
			one:        `BT /F1 10 Tf 72 700 Td (x) Tj (ab`,
			two:        `cd) Tj (y) Tj ET`,
			want:       "x",
			wantFailed: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The first stream ends with a newline, so that the split, not a
			// missing separator, is what is checked.
			data := contentsPDF("[{1} {2}]", tt.one+"\n", tt.two)
			checkContentsPDF(t, data, []Page{{Text: "a"}, {Text: tt.want}, {Text: "c"}}, tt.wantFailed)
		})
	}
}

// pdfMissingFontTests use helveticaFont as F1. Text shown before any Tf,
// or in a font the page does not have, decodes each byte as Latin-1.
var pdfMissingFontTests = []pdfTextTest{
	{name: "text before any Tf", content: `BT 72 700 Td (caf\351) Tj ET`, want: "café"},
	{name: "a font missing from the page", content: `BT /F9 12 Tf 72 700 Td (x) Tj ET`, want: "x"},
}

func TestParsePDFMissingFont(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": helveticaFont}, pdfMissingFontTests)

	t.Run("a /Parent cycle with no Resources", func(t *testing.T) {
		// The page's parent 2 and node 5 are each other's parents and
		// neither has Resources: F1 is missing.
		data := writePDF([]string{
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 /Parent 5 0 R >>",
			"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
			pdfStream("", `BT /F1 10 Tf 72 700 Td (caf\351) Tj ET`),
			"<< /Type /Pages /Kids [] /Count 0 /Parent 2 0 R >>",
		})
		pages, err := parsePDF(data, 100000)
		if err != nil {
			t.Fatalf("parsePDF() error = %v", err)
		}
		if want := []Page{{Text: "café"}}; !reflect.DeepEqual(pages, want) {
			t.Errorf("parsePDF() = %q, want %q", pages, want)
		}
	})
}

// TestParsePDFDamagedStream checks a real page failure: the Adler-32 of
// the second page's Flate stream is wrong, so the stream fails at its end,
// after its text was shown.
func TestParsePDFDamagedStream(t *testing.T) {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	_, _ = zw.Write([]byte(`BT /F1 10 Tf 72 700 Td (partial) Tj ET`)) // writes to a bytes.Buffer do not fail
	_ = zw.Close()
	z := buf.Bytes()
	for i := len(z) - 4; i < len(z); i++ {
		z[i] ^= 0xFF
	}
	data := writePDF([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 5 0 R 7 0 R] /Count 3 >>",
		"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 9 0 R >> >> /Contents 4 0 R >>",
		pdfStream("", `BT /F1 10 Tf 72 700 Td (a) Tj ET`),
		"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 9 0 R >> >> /Contents 6 0 R >>",
		pdfStream("/Filter /FlateDecode", string(z)),
		"<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 9 0 R >> >> /Contents 8 0 R >>",
		pdfStream("", `BT /F1 10 Tf 72 700 Td (c) Tj ET`),
		helveticaFont[0],
	})
	pages, err := parsePDF(data, 100000)
	if err != nil {
		t.Fatalf("parsePDF() error = %v", err)
	}
	if want := []Page{{Text: "a"}, {Text: "partial"}, {Text: "c"}}; !reflect.DeepEqual(pages, want) {
		t.Errorf("parsePDF() = %q, want %q", pages, want)
	}
}

// withToUnicode returns a font for makePDFWith: the font dictionary dict,
// which must start with "<<", given a /ToUnicode CMap holding blocks.
func withToUnicode(dict, blocks string) []string {
	return []string{
		strings.Replace(dict, "<<", "<< /ToUnicode {1}", 1),
		pdfStream("", cmapProgram(blocks)),
	}
}

// Codespace blocks of the ToUnicode fixtures.
const (
	oneByteSpace = "1 begincodespacerange\n<00> <FF>\nendcodespacerange\n"
	twoByteSpace = "1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n"
)

// cappedSpace is a codespace block of 1,025 two-byte ranges, one past
// maxCodespaceRanges: a CMap that holds it is capped, but the library would
// read it, and decode its entries, with no cap.
var cappedSpace = fmt.Sprintf("%d begincodespacerange\n%s\nendcodespacerange\n",
	maxCodespaceRanges+1, strings.Repeat("<0000> <FFFF>\n", maxCodespaceRanges+1))

// skiaCharProcs is the /CharProcs of the Skia fixtures: every glyph draws
// the same empty procedure, object {2}. The library never reads it.
func skiaCharProcs(first, last int) string {
	var b strings.Builder
	b.WriteString("/CharProcs << /g0 {2} ")
	for g := first; g <= last; g++ {
		fmt.Fprintf(&b, "/g%d {2} ", g)
	}
	b.WriteString(">>")
	return b.String()
}

// Skia (Chrome "Save as PDF") fonts. Glyph space has 2048 units per em and
// is flipped by /FontMatrix; /Differences names each glyph /gN, which the
// library cannot decode, so only the ToUnicode CMap gives the text.
var (
	// skiaFont has the codes 03 space (528 units), and 04 S, 05 y, 06 s,
	// 07 t, 08 e, 09 m, 0A f, 0B o, 0C n, 0D h, 0E a, 0F d, 10 i, 11 g,
	// each 1024 units (half an em). Codes 00 to 02 are .notdef. At 12
	// points a letter advances 6 and the space 3.09375.
	skiaFont = skiaLetterFont("Systemfonhadig")
	// skiaSpaceFont is a real Skia font holding only a space glyph, code 03.
	skiaSpaceFont = append(withToUnicode(
		"<< /Type /Font /Subtype /Type3 /FontMatrix [.00048828125 0 0 -.00048828125 0 0] "+
			"/FontBBox [0 0 0 0] /FirstChar 0 /LastChar 3 /Widths [2048 0 0 528] "+
			"/Encoding << /Type /Encoding /Differences [0 /g0 /g0 /g0 /g3] >> "+
			skiaCharProcs(3, 3)+" /Resources << >> >>",
		oneByteSpace+bfchars("<03>", "<0020>"),
	), pdfStream("", ""))
)

// skiaLetterFont returns a Skia font like skiaFont whose codes 04 on are
// the runes of letters, which must be distinct, in order: the code 03 is a
// space of 528 units and each letter is 1024 units (half an em).
func skiaLetterFont(letters string) []string {
	var names, widths strings.Builder
	pairs := []string{"<03>", "<0020>"}
	code := 4
	for _, r := range letters {
		fmt.Fprintf(&names, " /g%d", code)
		widths.WriteString(" 1024")
		pairs = append(pairs, fmt.Sprintf("<%02X>", code), ucs(string(r)))
		code++
	}
	last := code - 1
	dict := "<< /Type /Font /Subtype /Type3 /FontMatrix [.00048828125 0 0 -.00048828125 0 0] " +
		fmt.Sprintf("/FontBBox [0 0 0 0] /FirstChar 0 /LastChar %d /Widths [2048 0 0 528", last) + widths.String() + "] " +
		"/Encoding << /Type /Encoding /Differences [0 /g0 /g0 /g0 /g3" + names.String() + "] >> " +
		skiaCharProcs(3, last) + " /Resources << >> >>"
	return append(withToUnicode(dict, oneByteSpace+bfchars(pairs...)), pdfStream("", ""))
}

// pdfSkiaPage is a heading as Chrome writes it with skiaFont as F1 and
// skiaSpaceFont as F2: a flipped page, one BT … ET per run, each placed by
// its own Tm. "System" is split across two runs, the second placed exactly
// where the first ends ("Sys" advances 18), so the two halves join only if
// the Type3 widths are known. "tem font" advances 45.09375 and is followed
// by F2's space, which advances 3.09375.
const pdfSkiaPage = `1 0 0 -1 0 792 cm ` +
	`BT 1 0 0 -1 72 100 Tm /F1 12 Tf <040506> Tj ET ` +
	`BT 1 0 0 -1 90 100 Tm /F1 12 Tf <07080903 0A0B0C07> Tj ET ` +
	`BT 1 0 0 -1 135.09375 100 Tm /F2 12 Tf <03> Tj ET ` +
	`BT 1 0 0 -1 138.1875 100 Tm /F1 12 Tf <0D080E0F100C11> Tj ET`

var pdfSkiaTests = []pdfTextTest{
	{name: "Chrome heading in Type3 fonts", content: pdfSkiaPage, want: "System font heading"},
}

func TestParsePDFSkiaType3(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": skiaFont, "F2": skiaSpaceFont}, pdfSkiaTests)
}

// skiaTableLetters are the letters of the table fixtures, in skiaTableFont's
// code order from 04.
const skiaTableLetters = "api-gtewydrm"

// skiaTableFont is a Skia font holding skiaTableLetters: at 12 points each
// letter advances 6.
var skiaTableFont = skiaLetterFont(skiaTableLetters)

// skiaGlyphs returns text in skiaTableFont as Chrome writes system-ui
// glyphs: one Tj per glyph, each after the first placed by a Td of the
// previous glyph's advance (6).
func skiaGlyphs(text string) string {
	var b strings.Builder
	for i, r := range text {
		if i > 0 {
			b.WriteString("6 0 Td ")
		}
		fmt.Fprintf(&b, "<%02X> Tj ", 4+strings.IndexRune(skiaTableLetters, r))
	}
	return b.String()
}

// skiaTableRow is the row "api-gateway | degraded | team-a" of a table in
// system-ui as Chrome writes it, for its flipped page: cell writes each
// cell's text at its x, starting at 72. A letter advances 6 and the cells
// are 0.44 em (5.28) apart: "api-gateway" ends at 138 and "degraded" at
// 191.28.
func skiaTableRow(cell func(x float64, text string) string) string {
	return cell(72, "api-gateway") + cell(143.28, "degraded") + cell(196.56, "team-a")
}

// skiaFlip is the CTM Chrome sets first on every page.
const skiaFlip = `1 0 0 -1 0 792 cm `

// pdfSkiaTableTests use skiaTableFont as F1. trackingEm applies only between
// two single-glyph runs of one text object, so cells written as separate
// BT … ET are words while letter-spaced text inside one BT stays joined.
var pdfSkiaTableTests = []pdfTextTest{
	{
		// The shape of a real Chrome table: one BT per cell, one Tj per glyph.
		name: "one BT per cell",
		content: skiaFlip + skiaTableRow(func(x float64, text string) string {
			return fmt.Sprintf("BT /F1 12 Tf 1 0 0 -1 %g 100 Tm %sET ", x, skiaGlyphs(text))
		}),
		want: "api-gateway degraded team-a",
	},
	{
		name: "one BT per glyph",
		content: skiaFlip + skiaTableRow(func(x float64, text string) string {
			var b strings.Builder
			for i, r := range text {
				fmt.Fprintf(&b, "BT /F1 12 Tf 1 0 0 -1 %g 100 Tm %sET ", x+6*float64(i), skiaGlyphs(string(r)))
			}
			return b.String()
		}),
		want: "api-gateway degraded team-a",
	},
	{
		// Guard: the same cells inside one text object, each placed by its
		// Tm, read as one letter-spaced word (a known limitation).
		name: "cells inside one BT",
		content: skiaFlip + "BT /F1 12 Tf " + skiaTableRow(func(x float64, text string) string {
			return fmt.Sprintf("1 0 0 -1 %g 100 Tm %s", x, skiaGlyphs(text))
		}) + "ET",
		want: "api-gatewaydegradedteam-a",
	},
}

func TestParsePDFSkiaTable(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": skiaTableFont}, pdfSkiaTableTests)
}

// type3NamedFont is a Type3 font with no ToUnicode whose /Differences uses
// real glyph names, which the library decodes. Glyph space has 100 units
// per em: the space is 25 units and every code from 33 to 126 50, so at 10
// points a letter advances 5.
var type3NamedFont = []string{
	"<< /Type /Font /Subtype /Type3 /FontMatrix [.01 0 0 .01 0 0] /FontBBox [0 0 100 100] " +
		"/FirstChar 32 /LastChar 126 /Widths [25 " + numbers(94, "50") + "] " +
		"/Encoding << /Type /Encoding /Differences [32 /space 72 /H 100 /d 101 /e 108 /l 111 /o 114 /r 119 /w] >> " +
		"/CharProcs << /space {1} /H {1} /d {1} /e {1} /l {1} /o {1} /r {1} /w {1} >> /Resources << >> >>",
	pdfStream("", ""),
}

// pdfType3WidthsTests use type3NamedFont as F1. Each run is placed by a Td,
// so it joins the previous one by the previous one's end: "Hel" ends at 87,
// where "lo" starts; "lo" ends at 97, 0.3 em before "world".
var pdfType3WidthsTests = []pdfTextTest{
	{
		name:    "words joined by Type3 widths",
		content: `BT /F1 10 Tf 72 700 Td (Hel) Tj 15 0 Td (lo) Tj 13 0 Td (world) Tj ET`,
		want:    "Hello world",
	},
}

func TestParsePDFType3Widths(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": type3NamedFont}, pdfType3WidthsTests)
}

// Fonts of the ToUnicode decoding fixtures.
var (
	// winAnsiTUFont is a WinAnsi Helvetica whose ToUnicode maps A to B.
	winAnsiTUFont = withToUnicode(helveticaFont[0], oneByteSpace+bfchars("<41>", "<0042>"))
	// wideTUFont is a WinAnsi Helvetica whose ToUnicode declares two-byte
	// codes and maps 0048 (H) to X.
	wideTUFont = withToUnicode(helveticaFont[0], twoByteSpace+bfchars("<0048>", "<0058>"))
	// macRomanTUFont is a MacRoman Times whose ToUnicode maps A to Z.
	macRomanTUFont = withToUnicode(
		"<< /Type /Font /Subtype /Type1 /BaseFont /Times-Roman /Encoding /MacRomanEncoding >>",
		oneByteSpace+bfchars("<41>", "<005A>"))
	// diffTUFont is a Type1 font whose /Differences names code 67 eacute and
	// whose ToUnicode maps A to Z.
	diffTUFont = withToUnicode(
		"<< /Type /Font /Subtype /Type1 /BaseFont /X /Encoding << /Type /Encoding /Differences [67 /eacute] >> >>",
		oneByteSpace+bfchars("<41>", "<005A>"))
	// type3TUFont is a Skia-style Type3 font with glyphs /g1 (A) and /g2
	// (B) whose ToUnicode maps B only.
	type3TUFont = append(withToUnicode(
		"<< /Type /Font /Subtype /Type3 /FontMatrix [.001 0 0 .001 0 0] /FontBBox [0 0 0 0] "+
			"/FirstChar 65 /LastChar 66 /Widths [500 500] "+
			"/Encoding << /Type /Encoding /Differences [65 /g1 /g2] >> /CharProcs << /g1 {2} /g2 {2} >> /Resources << >> >>",
		oneByteSpace+bfchars("<42>", "<0042>")), pdfStream("", ""))
	// noEncodingTUFont is a TrueType font with no /Encoding whose ToUnicode
	// declares two-byte codes and maps 0041 to Z.
	noEncodingTUFont = withToUnicode(
		"<< /Type /Font /Subtype /TrueType /BaseFont /X >>", twoByteSpace+bfchars("<0041>", "<005A>"))
	// standardTUFont is a Type1 font with /StandardEncoding, an encoding
	// name the library does not know, whose ToUnicode maps A to Z.
	standardTUFont = withToUnicode(
		"<< /Type /Font /Subtype /Type1 /BaseFont /X /Encoding /StandardEncoding >>",
		oneByteSpace+bfchars("<41>", "<005A>"))
	// cappedType0Font is an Identity-H font whose ToUnicode passes the
	// codespace cap; the library would decode 0001 as a.
	cappedType0Font = withToUnicode(
		"<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H "+
			"/DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /X >>] >>",
		cappedSpace+bfchars("<0001>", "<0061>"))
	// cappedWinAnsiFont is a WinAnsi Helvetica whose ToUnicode passes the
	// codespace cap and maps A to Z.
	cappedWinAnsiFont = withToUnicode(helveticaFont[0], cappedSpace+bfchars("<41>", "<005A>"))
	// cappedIdentityFont is a TrueType (simple) font with /Encoding
	// /Identity-H whose ToUnicode passes the codespace cap; the library would
	// read the CMap and decode 0041 as a.
	cappedIdentityFont = withToUnicode(
		"<< /Type /Font /Subtype /TrueType /BaseFont /X /Encoding /Identity-H >>",
		cappedSpace+bfchars("<0041>", "<0061>"))
)

// More fonts of the ToUnicode fixtures.
var (
	// controlTUFont is a WinAnsi Helvetica whose ToUnicode maps A and B to
	// control characters.
	controlTUFont = withToUnicode(helveticaFont[0], oneByteSpace+bfchars("<41>", "<0001>", "<42>", "<001B>"))
	// damagedTUFont is a WinAnsi Helvetica whose ToUnicode stream cannot be
	// read.
	damagedTUFont = []string{
		strings.Replace(helveticaFont[0], "<<", "<< /ToUnicode {1}", 1),
		pdfStream("/Filter /FlateDecode", "not zlib data"),
	}
	// garbageTUFont is a WinAnsi Helvetica whose ToUnicode object cannot be
	// parsed.
	garbageTUFont = []string{strings.Replace(helveticaFont[0], "<<", "<< /ToUnicode {1}", 1), "<zz>"}
	// skiaNoUnicodeFont is a Skia Type3 font as Chrome writes an Arabic
	// fallback subset: its one glyph, code E0, has no Unicode, so its
	// ToUnicode maps it to U+0000 alone. The library's /Differences
	// decoder would read E0 as à.
	skiaNoUnicodeFont = append(withToUnicode(
		"<< /Type /Font /Subtype /Type3 /FontMatrix [.00048828125 0 0 -.00048828125 0 0] "+
			"/FontBBox [0 0 0 0] /FirstChar 224 /LastChar 224 /Widths [1269] "+
			"/Encoding << /Type /Encoding /Differences [0 /g0 /g0 /g0 /g0 224 /g303] >> "+
			"/CharProcs << /g0 {2} /g303 {2} >> /Resources << >> >>",
		oneByteSpace+bfchars("<E0>", "<0000>"),
	), pdfStream("", ""))
)

// toUnicodeFonts are the fonts of pdfToUnicodeTests.
var toUnicodeFonts = map[string][]string{
	"F1": winAnsiTUFont, "F2": wideTUFont, "F3": macRomanTUFont, "F4": diffTUFont,
	"F5": type3TUFont, "F6": wordFont, "F7": noEncodingTUFont, "F8": standardTUFont,
	"F9": cappedType0Font, "F10": cappedWinAnsiFont, "F11": cappedIdentityFont,
	"F12": controlTUFont, "F13": damagedTUFont, "F14": garbageTUFont, "F15": skiaNoUnicodeFont,
}

// pdfToUnicodeTests use toUnicodeFonts. A font's ToUnicode CMap comes
// first; a code it does not map reads through the font's encoding when
// that is WinAnsi, MacRoman or /Differences, and as U+FFFD otherwise. The
// octal \200 is € in WinAnsiEncoding and \351 is È in MacRomanEncoding.
var pdfToUnicodeTests = []pdfTextTest{
	{name: "ToUnicode beats the encoding", content: `BT /F1 10 Tf 72 700 Td (A) Tj ET`, want: "B"},
	{
		name:    "an unmapped byte of a WinAnsi font reads through WinAnsi",
		content: `BT /F1 10 Tf 72 700 Td (A\200) Tj ET`,
		want:    "B€",
	},
	{
		// The font splits one byte per code and looks 48 up by value.
		name:    "a simple font whose ToUnicode declares two-byte codes",
		content: `BT /F2 10 Tf 72 700 Td (Hello) Tj ET`,
		want:    "Xello",
	},
	{
		name:    "an unmapped byte of a MacRoman font reads through MacRoman",
		content: `BT /F3 10 Tf 72 700 Td (A\351) Tj ET`,
		want:    "ZÈ",
	},
	{
		// 43 is named eacute; 09 and 01 are not named, so the library
		// returns them as they are: a tab is kept, 01 is not text.
		name:    "an unmapped byte of a Differences font reads through Differences",
		content: `BT /F4 10 Tf 72 700 Td <41430901> Tj ET`,
		want:    "Zé\t�",
	},
	{name: "an unmapped code of a Type3 font", content: `BT /F5 10 Tf 72 700 Td (AB) Tj ET`, want: "�B"},
	{name: "an unmapped code of a Type0 font", content: `BT /F6 10 Tf 72 700 Td <0001FFFF> Tj ET`, want: "W�"},
	{name: "an Identity-H string with a trailing odd byte", content: `BT /F6 10 Tf 72 700 Td <000100> Tj ET`, want: "W�"},
	{name: "an unmapped code of a font with no encoding", content: `BT /F7 10 Tf 72 700 Td (AB) Tj ET`, want: "Z�"},
	{name: "an unmapped code of a font with another encoding name", content: `BT /F8 10 Tf 72 700 Td (AB) Tj ET`, want: "Z�"},
	{name: "a capped ToUnicode on a Type0 font", content: `BT /F9 10 Tf 72 700 Td <0001> Tj ET`, want: "�"},
	{name: "a capped ToUnicode on a WinAnsi font", content: `BT /F10 10 Tf 72 700 Td (A\200) Tj ET`, want: "A€"},
	{
		name:    "a capped ToUnicode on a simple font with Identity-H",
		content: `BT /F11 10 Tf 72 700 Td <0041> Tj ET`,
		want:    "��",
	},
	{name: "mapped control characters", content: `BT /F12 10 Tf 72 700 Td (AB) Tj ET`, want: "��"},
	{name: "a ToUnicode stream that cannot be read", content: `BT /F13 10 Tf 72 700 Td (Hello) Tj ET`, want: "Hello"},
	{name: "a ToUnicode object that cannot be parsed", content: `BT /F14 10 Tf 72 700 Td (Hello) Tj ET`, want: "Hello"},
	{name: "a ToUnicode mapping only to U+0000", content: `BT /F15 10 Tf 72 700 Td <E0> Tj ET`, want: "\uFFFD"},
}

func TestParsePDFToUnicode(t *testing.T) {
	runPDFTextTests(t, toUnicodeFonts, pdfToUnicodeTests)
}

func TestParsePDFToUnicodeSimpleWideCodespace(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": wideTUFont}, []pdfTextTest{
		{name: "odd-length string", content: `BT /F1 12 Tf 72 700 Td (Hello) Tj ET`, want: "Xello"},
	})
}

func TestParsePDFToUnicodeBeatsEncoding(t *testing.T) {
	runPDFTextTests(t, map[string][]string{"F1": winAnsiTUFont}, []pdfTextTest{
		{name: "WinAnsi A mapped to B", content: `BT /F1 12 Tf 72 700 Td (A) Tj ET`, want: "B"},
	})
}

// FuzzPDFWalk runs the text walk on content streams inside a valid PDF
// whose pages have every fixture font: no panic may escape parsePDF, and
// its only errors are "cannot be parsed" and "text too large".
func FuzzPDFWalk(f *testing.F) {
	for _, tests := range [][]pdfTextTest{
		pdfLaTeXTests, pdfNoWidthsTests, pdfWordStyleTests, pdfTextStateTests,
		pdfLenientTests, pdfMissingFontTests, pdfDegenerateEmTests, pdfTrackingTests,
	} {
		for _, tt := range tests {
			f.Add(tt.content)
		}
	}
	for _, s := range []string{pdfNonFinite, pdfContentsOne + pdfContentsTwo, pdfPageOne, pdfPageTwo, pdfImageOnly} {
		f.Add(s)
	}
	// The ToUnicode and Type3 fixtures name their fonts S, T, U and V here.
	for _, seed := range []struct {
		tests []pdfTextTest
		from  string
		to    string
	}{
		{pdfSkiaTests, "/F", "/S"}, {pdfType3WidthsTests, "/F", "/T"}, {pdfToUnicodeTests, "/F", "/U"},
		{pdfSkiaTableTests, "/F", "/V"},
	} {
		for _, tt := range seed.tests {
			f.Add(strings.ReplaceAll(tt.content, seed.from, seed.to))
		}
	}
	fonts := map[string][]string{
		"F1": widthsFont, "F2": macRomanFont, "F3": gapFont, "F4": gapFontNoWidths,
		"F5": wordFont, "F6": helveticaFont, "F7": trackedFont,
		"S1": skiaFont, "S2": skiaSpaceFont, "T1": type3NamedFont, "V1": skiaTableFont,
	}
	for name, font := range toUnicodeFonts {
		fonts["U"+strings.TrimPrefix(name, "F")] = font
	}
	f.Fuzz(func(t *testing.T, content string) {
		pages, err := parsePDF(makePDFWith(fonts, content), 1<<16)
		if err != nil && !errors.Is(err, knowledge.ErrUnparseable) && !errors.Is(err, knowledge.ErrTextTooLarge) {
			t.Errorf("parsePDF() = %q, %v, want no error, ErrUnparseable or ErrTextTooLarge", pages, err)
		}
	})
}
