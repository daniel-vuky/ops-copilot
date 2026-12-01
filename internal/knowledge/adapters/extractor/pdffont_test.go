package extractor

import (
	"bytes"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/ledongthuc/pdf"
)

// pdfValue returns object 2 of a PDF whose catalog (object 1) points to it
// as /X, so that it can be read like any other value of an opened file.
// extraObjs become objects 3, 4, and so on.
func pdfValue(t *testing.T, obj string, extraObjs ...string) pdf.Value {
	t.Helper()
	objs := append([]string{"<< /Type /Catalog /X 2 0 R >>", obj}, extraObjs...)
	data := writePDF(objs)
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("pdf.NewReader() error = %v", err)
	}
	v := r.Trailer().Key("Root").Key("X")
	if v.IsNull() {
		t.Fatal("object 2 is null")
	}
	return v
}

// fontValue returns the font dictionary fontDict as pdfValue does; its
// references to extraObjs start at 3 0 R.
func fontValue(t *testing.T, fontDict string, extraObjs ...string) pdf.Value {
	t.Helper()
	return pdfValue(t, fontDict, extraObjs...)
}

// measured is the result of fontWidths.measure.
type measured struct {
	sum           float64
	codes, spaces int
}

func measure(fw *fontWidths, raw string) measured {
	sum, codes, spaces := fw.measure(raw)
	return measured{sum, codes, spaces}
}

// numbers returns n copies of s separated by spaces.
func numbers(n int, s string) string {
	return strings.TrimSuffix(strings.Repeat(s+" ", n), " ")
}

func TestFontWidthsSimple(t *testing.T) {
	const widths = `/FirstChar 32 /LastChar 34 /Widths [250 500 600]`
	tests := []struct {
		name  string
		font  string
		extra []string
		raw   string
		want  measured
	}{
		{
			name: "codes in range",
			font: `<< /Type /Font /Subtype /TrueType ` + widths + ` >>`,
			raw:  " !\"",
			want: measured{1350, 3, 1},
		},
		{
			name:  "code outside the range uses MissingWidth",
			font:  `<< /Type /Font /Subtype /TrueType ` + widths + ` /FontDescriptor 3 0 R >>`,
			extra: []string{`<< /Type /FontDescriptor /MissingWidth 400 >>`},
			raw:   "A",
			want:  measured{400, 1, 0},
		},
		{
			name: "code outside the range without MissingWidth is 0",
			font: `<< /Type /Font /Subtype /TrueType ` + widths + ` >>`,
			raw:  "A ",
			want: measured{250, 2, 1},
		},
		{
			name: "LastChar ends the range before the array does",
			font: `<< /Type /Font /Subtype /Type1 /FirstChar 32 /LastChar 32 /Widths [250 500] >>`,
			raw:  " !",
			want: measured{250, 2, 1},
		},
		{
			name: "array ends the range before LastChar does",
			font: `<< /Type /Font /Subtype /Type1 /FirstChar 32 /LastChar 40 /Widths [250] >>`,
			raw:  " !",
			want: measured{250, 2, 1},
		},
		{
			name:  "real widths and indirect entries",
			font:  `<< /Type /Font /Subtype /Type1 /FirstChar 65 /LastChar 66 /Widths [250.5 3 0 R] >>`,
			extra: []string{"500"},
			raw:   "AB",
			want:  measured{750.5, 2, 0},
		},
		{
			name: "empty string",
			font: `<< /Type /Font /Subtype /TrueType ` + widths + ` >>`,
			raw:  "",
			want: measured{0, 0, 0},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fw := parseFontWidths(fontValue(t, tt.font, tt.extra...), nil)
			if fw == nil {
				t.Fatal("parseFontWidths() = nil, want widths")
			}
			if got := measure(fw, tt.raw); got != tt.want {
				t.Errorf("measure(%q) = %+v, want %+v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestFontWidthsSimpleUnknown(t *testing.T) {
	tests := map[string]string{
		"no Widths":          `<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>`,
		"Widths not array":   `<< /Type /Font /Subtype /Type1 /FirstChar 32 /LastChar 32 /Widths 250 >>`,
		"Type3":              `<< /Type /Font /Subtype /Type3 /FirstChar 32 /LastChar 32 /Widths [250] >>`,
		"not a dictionary":   `[1 2 3]`,
		"width not a number": `<< /Type /Font /Subtype /Type1 /FirstChar 32 /LastChar 33 /Widths [250 /x] >>`,
		"width too large":    `<< /Type /Font /Subtype /Type1 /FirstChar 32 /LastChar 32 /Widths [1000001] >>`,
		"width too negative": `<< /Type /Font /Subtype /Type1 /FirstChar 32 /LastChar 32 /Widths [-1000001.5] >>`,
		"MissingWidth too large": `<< /Type /Font /Subtype /Type1 /FirstChar 32 /LastChar 32 /Widths [250] ` +
			`/FontDescriptor << /MissingWidth 2000000 >> >>`,
		"MissingWidth not a number": `<< /Type /Font /Subtype /Type1 /FirstChar 32 /LastChar 32 /Widths [250] ` +
			`/FontDescriptor << /MissingWidth /x >> >>`,
	}
	for name, font := range tests {
		t.Run(name, func(t *testing.T) {
			if fw := parseFontWidths(fontValue(t, font), nil); fw != nil {
				t.Errorf("parseFontWidths() = %+v, want nil", fw)
			}
		})
	}
}

// TestFontWidthsSimpleCap checks that at most 256 /Widths entries are
// read. A code past 255 cannot occur in a simple font, so the slice length
// is asserted instead of a measure.
func TestFontWidthsSimpleCap(t *testing.T) {
	tests := []struct {
		name string
		font string
		want int
	}{
		{"300 entries from 0", `/FirstChar 0 /LastChar 299 /Widths [` + numbers(300, "500") + `]`, 256},
		{"256 entries from 0", `/FirstChar 0 /LastChar 255 /Widths [` + numbers(256, "500") + `]`, 256},
		{"largest width", `/FirstChar 0 /LastChar 1 /Widths [1000000 -1000000]`, 2},
		{"FirstChar past 255", `/FirstChar 256 /LastChar 300 /Widths [500]`, 0},
		{"negative FirstChar", `/FirstChar -2 /LastChar 1 /Widths [100 200 300 400]`, 2},
		{"LastChar before FirstChar", `/FirstChar 40 /LastChar 30 /Widths [500]`, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fw := parseFontWidths(fontValue(t, `<< /Type /Font /Subtype /Type1 `+tt.font+` >>`), nil)
			if fw == nil {
				t.Fatal("parseFontWidths() = nil, want widths")
			}
			if len(fw.simple) != tt.want || fw.size != tt.want {
				t.Errorf("len(simple), size = %d, %d, want %d", len(fw.simple), fw.size, tt.want)
			}
		})
	}

	// A negative FirstChar keeps only the entries of codes 0 and up.
	fw := parseFontWidths(fontValue(t, `<< /Type /Font /Subtype /Type1 /FirstChar -2 /LastChar 1 /Widths [100 200 300 400] >>`), nil)
	if got, want := measure(fw, "\x00\x01\x02"), (measured{700, 3, 0}); got != want {
		t.Errorf("measure() = %+v, want %+v", got, want)
	}
}

// bigReal is 1e306 written out in full, a real the library reads: a
// FontMatrix scale of it times 1000 is not finite.
var bigReal = "1" + strings.Repeat("0", 306) + ".0"

func TestFontWidthsType3(t *testing.T) {
	// type3 returns a Type3 font with matrix and entries.
	type3 := func(matrix, entries string) string {
		return `<< /Type /Font /Subtype /Type3 /FontMatrix ` + matrix + ` ` + entries + ` >>`
	}
	tests := []struct {
		name string
		font string
		raw  string
		want measured
	}{
		{
			// 1/2048 × 1000: 2048 units are one em, 528 are 257.8125.
			name: "Skia matrix",
			font: type3(`[.00048828125 0 0 -.00048828125 0 0]`, `/FirstChar 0 /LastChar 3 /Widths [2048 0 0 528]`),
			raw:  "\x00\x03\x01",
			want: measured{1000 + 257.8125, 3, 0},
		},
		{
			name: "MissingWidth scaled",
			font: type3(`[.25 0 0 .25 0 0]`, `/FirstChar 65 /LastChar 66 /Widths [2 4] /FontDescriptor << /MissingWidth 1.5 >>`),
			raw:  "ABC",
			want: measured{500 + 1000 + 375, 3, 0},
		},
		{
			name: "no MissingWidth is 0",
			font: type3(`[.25 0 0 .25 0 0]`, `/FirstChar 65 /LastChar 65 /Widths [2]`),
			raw:  "AB",
			want: measured{500, 2, 0},
		},
		{
			name: "largest scaled width",
			font: type3(`[1 0 0 1 0 0]`, `/FirstChar 32 /LastChar 32 /Widths [1000]`),
			raw:  " ",
			want: measured{1e6, 1, 1},
		},
		{
			// c, d, e and f do not move a glyph along the baseline.
			name: "shear, flip and translation ignored",
			font: type3(`[.001 0 .5 -2 10 20]`, `/FirstChar 65 /LastChar 65 /Widths [500]`),
			raw:  "A",
			want: measured{500, 1, 0},
		},
		{
			name: "indirect FontMatrix",
			font: `<< /Type /Font /Subtype /Type3 /FontMatrix 3 0 R /FirstChar 65 /LastChar 65 /Widths [500] >>`,
			raw:  "A",
			want: measured{500, 1, 0},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fw := parseFontWidths(fontValue(t, tt.font, `[.001 0 0 .001 0 0]`), nil)
			if fw == nil {
				t.Fatal("parseFontWidths() = nil, want widths")
			}
			if got := measure(fw, tt.raw); got != tt.want {
				t.Errorf("measure(%q) = %+v, want %+v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestFontWidthsType3Unknown(t *testing.T) {
	const widths = `/FirstChar 32 /LastChar 32 /Widths [250]`
	tests := map[string]string{
		"no FontMatrix":                   ``,
		"FontMatrix not an array":         `/FontMatrix 5`,
		"FontMatrix of five numbers":      `/FontMatrix [.001 0 0 .001 0]`,
		"FontMatrix of seven numbers":     `/FontMatrix [.001 0 0 .001 0 0 0]`,
		"FontMatrix element not a number": `/FontMatrix [.001 0 0 /x 0 0]`,
		"a = 0":                           `/FontMatrix [0 0 0 .001 0 0]`,
		"negative a":                      `/FontMatrix [-.001 0 0 .001 0 0]`,
		"b not 0":                         `/FontMatrix [.001 .0001 0 .001 0 0]`,
		"a × 1000 not finite":             `/FontMatrix [` + bigReal + ` 0 0 1 0 0]`,
	}
	for name, matrix := range tests {
		t.Run(name, func(t *testing.T) {
			font := `<< /Type /Font /Subtype /Type3 ` + matrix + ` ` + widths + ` >>`
			if fw := parseFontWidths(fontValue(t, font), nil); fw != nil {
				t.Errorf("parseFontWidths() = %+v, want nil", fw)
			}
		})
	}

	scaled := map[string]string{
		"scaled width past 1e6":        `/FirstChar 32 /LastChar 32 /Widths [1000.5]`,
		"scaled MissingWidth past 1e6": widths + ` /FontDescriptor << /MissingWidth 1001 >>`,
	}
	for name, entries := range scaled {
		t.Run(name, func(t *testing.T) {
			font := `<< /Type /Font /Subtype /Type3 /FontMatrix [1 0 0 1 0 0] ` + entries + ` >>`
			if fw := parseFontWidths(fontValue(t, font), nil); fw != nil {
				t.Errorf("parseFontWidths() = %+v, want nil", fw)
			}
		})
	}

	// A real too large for the library to read panics while the matrix is
	// resolved: the widths are unknown and the page goes on.
	t.Run("FontMatrix element too large to read", func(t *testing.T) {
		font := fontValue(t, `<< /Type /Font /Subtype /Type3 /FontMatrix 3 0 R `+widths+` >>`,
			`[1`+strings.Repeat("0", 400)+`.0 0 0 1 0 0]`)
		if fw := readFontWidths(font, nil); fw != nil {
			t.Errorf("readFontWidths() = %+v, want nil", fw)
		}
	})
}

// type0 returns a Type0 Identity-H font whose descendant (object 3) has the
// entries desc.
func type0(t *testing.T, desc string) *fontWidths {
	t.Helper()
	return parseFontWidths(fontValue(t,
		`<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /DescendantFonts [3 0 R] >>`,
		`<< /Type /Font /Subtype /CIDFontType2 /BaseFont /X `+desc+` >>`,
	), nil)
}

func TestFontWidthsType0(t *testing.T) {
	tests := []struct {
		name string
		desc string
		raw  string
		want measured
	}{
		{
			name: "both W forms and DW",
			desc: `/W [1 [500 600] 10 20 700] /DW 900`,
			raw:  "\x00\x01\x00\x02\x00\x0f\x00\x30",
			want: measured{500 + 600 + 700 + 900, 4, 0},
		},
		{
			name: "later entry wins on overlap",
			desc: `/W [1 [500] 1 1 800]`,
			raw:  "\x00\x01",
			want: measured{800, 1, 0},
		},
		{
			name: "later entry wins inside an earlier range",
			desc: `/W [0 10 100 5 [500 600] 7 7 700]`,
			raw:  "\x00\x04\x00\x05\x00\x06\x00\x07\x00\x08",
			want: measured{100 + 500 + 600 + 700 + 100, 5, 0},
		},
		{
			name: "earlier entry kept where the later one does not reach",
			desc: `/W [5 [500 600 700] 0 5 100]`,
			raw:  "\x00\x05\x00\x06\x00\x07",
			want: measured{100 + 600 + 700, 3, 0},
		},
		{
			name: "unsorted ranges",
			desc: `/W [100 [300] 1 [200]]`,
			raw:  "\x00\x01\x00\x64\x00\x02",
			want: measured{200 + 300 + 1000, 3, 0},
		},
		{
			name: "odd trailing byte ignored",
			desc: `/W [1 [500]]`,
			raw:  "\x00\x01\x00",
			want: measured{500, 1, 0},
		},
		{
			name: "space byte is not a space code",
			desc: `/W [32 [250]]`,
			raw:  "\x00\x20",
			want: measured{250, 1, 0},
		},
		{
			name: "DW absent defaults to 1000",
			desc: `/W [1 [500]]`,
			raw:  "\x00\x02",
			want: measured{1000, 1, 0},
		},
		{
			name: "no W",
			desc: `/DW 300`,
			raw:  "\xff\xff",
			want: measured{300, 1, 0},
		},
		{
			name: "ranges clamped to 0 to 65535",
			desc: `/W [-5 2 400 65534 70000 600 -1 [1 2 3]]`,
			raw:  "\x00\x00\x00\x01\x00\x02\x00\x03\xff\xfe\xff\xff",
			want: measured{2 + 3 + 400 + 1000 + 600 + 600, 6, 0},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fw := type0(t, tt.desc)
			if fw == nil {
				t.Fatal("parseFontWidths() = nil, want widths")
			}
			if got := measure(fw, tt.raw); got != tt.want {
				t.Errorf("measure(%q) = %+v, want %+v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestFontWidthsType0Unknown(t *testing.T) {
	const desc = `<< /Type /Font /Subtype /CIDFontType2 /W [1 [500]] >>`
	tests := []struct {
		name  string
		font  string
		extra []string
	}{
		{
			name:  "Identity-V",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /Identity-V /DescendantFonts [3 0 R] >>`,
			extra: []string{desc},
		},
		{
			name:  "other CMap name",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /UniGB-UCS2-H /DescendantFonts [3 0 R] >>`,
			extra: []string{desc},
		},
		{
			name:  "embedded CMap",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding 4 0 R /DescendantFonts [3 0 R] >>`,
			extra: []string{desc, pdfStream("/Type /CMap", "")},
		},
		{
			name: "no descendant",
			font: `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H >>`,
		},
		{
			name:  "W code not a number",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [3 0 R] >>`,
			extra: []string{`<< /Type /Font /Subtype /CIDFontType2 /W [/a [500]] >>`},
		},
		{
			name:  "W truncated",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [3 0 R] >>`,
			extra: []string{`<< /Type /Font /Subtype /CIDFontType2 /W [1 [500] 2 3] >>`},
		},
		{
			name:  "W range width not a number",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [3 0 R] >>`,
			extra: []string{`<< /Type /Font /Subtype /CIDFontType2 /W [1 2 /x] >>`},
		},
		{
			name:  "W code without widths",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [3 0 R] >>`,
			extra: []string{`<< /Type /Font /Subtype /CIDFontType2 /W [1 [500] 2] >>`},
		},
		{
			name:  "W last code not a number",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [3 0 R] >>`,
			extra: []string{`<< /Type /Font /Subtype /CIDFontType2 /W [1 /x 3] >>`},
		},
		{
			name:  "W array width not a number",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [3 0 R] >>`,
			extra: []string{`<< /Type /Font /Subtype /CIDFontType2 /W [1 [500 /x]] >>`},
		},
		{
			name:  "W width too large",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [3 0 R] >>`,
			extra: []string{`<< /Type /Font /Subtype /CIDFontType2 /W [1 2 10000000] >>`},
		},
		{
			name:  "DW too large",
			font:  `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [3 0 R] >>`,
			extra: []string{`<< /Type /Font /Subtype /CIDFontType2 /DW 1000001 >>`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if fw := parseFontWidths(fontValue(t, tt.font, tt.extra...), nil); fw != nil {
				t.Errorf("parseFontWidths() = %+v, want nil", fw)
			}
		})
	}
}

func TestFontWidthsType0Caps(t *testing.T) {
	tests := []struct {
		name string
		w    string
		nil  bool
	}{
		{"65536 ranges", numbers(maxWidthData, "0 0 500"), false},
		{"65537 ranges", numbers(maxWidthData+1, "0 0 500"), true},
		{"1 range of 65535 widths", "0 [" + numbers(maxWidthData-1, "500") + "]", false},
		{"1 range of 65536 widths", "0 [" + numbers(maxWidthData, "500") + "]", true},
		{"1 range of 65537 widths", "0 [" + numbers(maxWidthData+1, "500") + "]", true},
		{"2 ranges of 65534 widths", "0 [" + numbers(maxWidthData-3, "500") + "] 0 [500]", false},
		{"2 ranges of 65535 widths", "0 [" + numbers(maxWidthData-2, "500") + "] 0 [500]", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fw := type0(t, "/W ["+tt.w+"]")
			if (fw == nil) != tt.nil {
				t.Fatalf("parseFontWidths() nil = %t, want %t", fw == nil, tt.nil)
			}
			if fw != nil && fw.size != maxWidthData {
				t.Errorf("size = %d, want %d", fw.size, maxWidthData)
			}
		})
	}
}

func TestResolveSpansScratch(t *testing.T) {
	sc := new(spanScratch)
	first := []cidSpan{{0, 10, 1}, {5, 6, 2}}
	if got, want := resolveSpans(first, sc), []cidSpan{{0, 4, 1}, {5, 6, 2}, {7, 10, 1}}; !slices.Equal(got, want) {
		t.Errorf("resolveSpans(%v) = %v, want %v", first, got, want)
	}
	// The second call reuses the tables of the first: no code it painted
	// may leak into this result.
	second := []cidSpan{{3, 4, 7}, {0, 1, 8}}
	if got, want := resolveSpans(second, sc), []cidSpan{{0, 1, 8}, {3, 4, 7}}; !slices.Equal(got, want) {
		t.Errorf("resolveSpans(%v) = %v, want %v", second, got, want)
	}
	// With the tables kept, the only allocation is the one-span result.
	same := []cidSpan{{0, 10, 1}, {0, 10, 2}}
	if allocs := testing.AllocsPerRun(10, func() { resolveSpans(same, sc) }); allocs > 1 {
		t.Errorf("resolveSpans() with kept tables allocates %v times, want at most 1", allocs)
	}
}

func TestPageFontsShareSpanScratch(t *testing.T) {
	desc := `<< /Type /Font /Subtype /CIDFontType2 /BaseFont /X /W [5 [600] 1 [500]] >>`
	font := `<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /DescendantFonts [5 0 R] >>`
	pf := newPageFonts(pdfValue(t, "<< /Font << /F1 3 0 R /F2 4 0 R >> >>", font, font, desc))
	for _, name := range []string{"F1", "F2"} {
		f := pf.get(name)
		if f.widths == nil {
			t.Fatalf("get(%q) widths = nil, want widths", name)
		}
		if got, want := measure(f.widths, "\x00\x01\x00\x05"), (measured{1100, 2, 0}); got != want {
			t.Errorf("get(%q) measure = %+v, want %+v", name, got, want)
		}
	}
	if len(pf.spans.owner) != maxCID+1 {
		t.Errorf("page span tables hold %d codes, want %d", len(pf.spans.owner), maxCID+1)
	}
}

func TestPageResources(t *testing.T) {
	const font = `<< /Type /Font /Subtype /Type1 /BaseFont /Found >>`
	// chain returns a page whose Resources sit on its n-th ancestor.
	chain := func(n int) pdf.Value {
		objs := make([]string, 0, n+1)
		for i := range n {
			objs = append(objs, fmt.Sprintf("<< /Type /Pages /Parent %d 0 R >>", i+4)) // object i+3
		}
		page := "<< /Type /Page /Parent 3 0 R >>"
		if n == 0 {
			page = "<< /Type /Page /Resources << /Font << /F1 3 0 R >> >> >>"
		} else {
			objs[n-1] = fmt.Sprintf("<< /Type /Pages /Resources << /Font << /F1 %d 0 R >> >> >>", n+3)
		}
		return pdfValue(t, page, append(objs, font)...)
	}
	found := func(res pdf.Value) bool {
		return res.Key("Font").Key("F1").Key("BaseFont").Name() == "Found"
	}

	t.Run("on the page", func(t *testing.T) {
		if !found(pageResources(chain(0))) {
			t.Error("Resources not found")
		}
	})
	t.Run("inherited from the parent", func(t *testing.T) {
		if !found(pageResources(chain(1))) {
			t.Error("Resources not found")
		}
	})
	t.Run("on the 64th ancestor", func(t *testing.T) {
		if !found(pageResources(chain(maxPageTreeDepth))) {
			t.Error("Resources not found")
		}
	})
	t.Run("on the 65th ancestor", func(t *testing.T) {
		if res := pageResources(chain(maxPageTreeDepth + 1)); !res.IsNull() {
			t.Errorf("pageResources() = %v, want null", res)
		}
	})
	t.Run("nearest wins", func(t *testing.T) {
		page := pdfValue(t, "<< /Type /Page /Parent 3 0 R /Resources << /Font << /F1 4 0 R >> >> >>",
			"<< /Type /Pages /Resources << /Font << /F1 5 0 R >> >> >>",
			font,
			`<< /Type /Font /Subtype /Type1 /BaseFont /Parent >>`,
		)
		if !found(pageResources(page)) {
			t.Error("the page's own Resources not used")
		}
	})
	t.Run("Parent cycle without Resources", func(t *testing.T) {
		page := pdfValue(t, "<< /Type /Page /Parent 3 0 R >>", "<< /Type /Pages /Parent 2 0 R >>")
		if res := pageResources(page); !res.IsNull() {
			t.Errorf("pageResources() = %v, want null", res)
		}
	})
	t.Run("no Resources", func(t *testing.T) {
		if res := pageResources(pdfValue(t, "<< /Type /Page >>")); !res.IsNull() {
			t.Errorf("pageResources() = %v, want null", res)
		}
	})
}

// fontsPage returns the Resources of a page whose /Font dictionary maps
// each name to object 3, a WinAnsi font with widths for codes 32 to 34.
func fontsPage(t *testing.T, names ...string) pdf.Value {
	t.Helper()
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "/%s 3 0 R ", n)
	}
	return pdfValue(t, "<< /Font << "+b.String()+">> >>",
		`<< /Type /Font /Subtype /Type1 /Encoding /WinAnsiEncoding /FirstChar 32 /LastChar 34 /Widths [250 500 600] >>`)
}

func TestPageFonts(t *testing.T) {
	t.Run("known font", func(t *testing.T) {
		pf := newPageFonts(fontsPage(t, "F1"))
		f := pf.get("F1")
		if f.widths == nil {
			t.Fatal("widths = nil, want widths")
		}
		if got := f.enc.Decode("caf\xe9"); got != "café" {
			t.Errorf("Decode() = %q, want %q", got, "café")
		}
		if got, want := measure(f.widths, " !"), (measured{750, 2, 1}); got != want {
			t.Errorf("measure() = %+v, want %+v", got, want)
		}
	})
	t.Run("same name twice", func(t *testing.T) {
		pf := newPageFonts(fontsPage(t, "F1"))
		if a, b := pf.get("F1"), pf.get("F1"); a != b {
			t.Errorf("get() = %p then %p, want the same font", a, b)
		}
	})
	t.Run("missing name", func(t *testing.T) {
		pf := newPageFonts(fontsPage(t, "F1"))
		f := pf.get("F9")
		if f == nil {
			t.Fatal("get() = nil")
		}
		if f != missingFont || f.widths != nil {
			t.Errorf("get() = %+v, want the missing font", f)
		}
		if got := f.enc.Decode("caf\xe9"); got != "café" {
			t.Errorf("Decode() = %q, want %q", got, "café")
		}
		if _, ok := pf.fonts["F9"]; ok {
			t.Error("missing name was cached")
		}
	})
	t.Run("name whose entry resolves to null", func(t *testing.T) {
		// F2 refers to an object the file does not have, so its entry is
		// null: it is cached as missing and resolved once. F9 is no entry
		// at all and is still never cached.
		pf := newPageFonts(pdfValue(t, "<< /Font << /F1 3 0 R /F2 99 0 R >> >>",
			`<< /Type /Font /Subtype /Type1 /Encoding /WinAnsiEncoding >>`))
		if f := pf.get("F2"); f != missingFont {
			t.Errorf("get(F2) = %+v, want the missing font", f)
		}
		if f, ok := pf.fonts["F2"]; !ok || f != missingFont {
			t.Errorf("fonts[F2] = %+v, %v, want the missing font, cached", f, ok)
		}
		if f := pf.get("F9"); f != missingFont {
			t.Errorf("get(F9) = %+v, want the missing font", f)
		}
		if _, ok := pf.fonts["F9"]; ok {
			t.Error("a name not in /Font was cached")
		}
	})
	t.Run("no Resources", func(t *testing.T) {
		if f := newPageFonts(pdf.Value{}).get("F1"); f != missingFont {
			t.Errorf("get() = %+v, want the missing font", f)
		}
	})
	t.Run("257 fonts", func(t *testing.T) {
		names := make([]string, maxWidthFonts+1)
		for i := range names {
			names[i] = fmt.Sprintf("F%d", i)
		}
		pf := newPageFonts(fontsPage(t, names...))
		for _, n := range names[:maxWidthFonts] {
			if pf.get(n).widths == nil {
				t.Fatalf("get(%q).widths = nil, want widths", n)
			}
		}
		last := pf.get(names[maxWidthFonts])
		if last == missingFont || last.widths != nil {
			t.Errorf("font %d = %+v, want a font with unknown widths", maxWidthFonts+1, last)
		}
		if got := last.enc.Decode("caf\xe9"); got != "café" {
			t.Errorf("Decode() = %q, want %q", got, "café")
		}
	})
	t.Run("page width data cap", func(t *testing.T) {
		// Each font holds 1 range and n widths.
		const desc = `<< /Type /Font /Subtype /CIDFontType2 /W [0 [%s]] >>`
		tests := []struct {
			name   string
			n      int
			wantF2 bool
		}{
			{"exactly 65536 page units kept", 1<<15 - 1, true},
			{"65538 page units", 1 << 15, false},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				res := pdfValue(t, "<< /Font << /F1 3 0 R /F2 4 0 R >> >>",
					`<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [5 0 R] >>`,
					`<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [6 0 R] >>`,
					fmt.Sprintf(desc, numbers(tt.n, "500")),
					fmt.Sprintf(desc, numbers(tt.n, "600")),
				)
				pf := newPageFonts(res)
				if pf.get("F1").widths == nil {
					t.Error("F1 widths = nil, want widths")
				}
				if got := pf.get("F2").widths != nil; got != tt.wantF2 {
					t.Errorf("F2 widths known = %t, want %t", got, tt.wantF2)
				}
			})
		}
	})
	t.Run("entry not a dictionary", func(t *testing.T) {
		res := pdfValue(t, "<< /Font << /F1 3 0 R /F2 (x) >> >>",
			`<< /Type /Font /Subtype /Type1 /Encoding /WinAnsiEncoding >>`)
		pf := newPageFonts(res)
		if f := pf.get("F2"); f != missingFont {
			t.Errorf("get() = %+v, want the missing font", f)
		}
		if f, ok := pf.fonts["F2"]; !ok || f != missingFont {
			t.Errorf("fonts[F2] = %+v, %t, want the missing font cached", f, ok)
		}
	})
}

// TestPageFontsDamagedWidths checks that a width object the library cannot
// read gives unknown widths and a working decoder, while a damaged
// encoding still fails the page. Object 4 is not a valid object, so
// resolving it panics in the library.
func TestPageFontsDamagedWidths(t *testing.T) {
	const garbage = "<zz>"
	tests := map[string]string{
		"Widths":         `<< /Type /Font /Subtype /Type1 /Encoding /WinAnsiEncoding /FirstChar 32 /LastChar 32 /Widths 4 0 R >>`,
		"FontDescriptor": `<< /Type /Font /Subtype /Type1 /Encoding /WinAnsiEncoding /FirstChar 32 /LastChar 32 /Widths [250] /FontDescriptor 4 0 R >>`,
		"W":              `<< /Type /Font /Subtype /Type0 /Encoding /Identity-H /DescendantFonts [<< /W 4 0 R >>] >>`,
	}
	for name, font := range tests {
		t.Run(name, func(t *testing.T) {
			pf := newPageFonts(pdfValue(t, "<< /Font << /F1 3 0 R >> >>", font, garbage))
			f := pf.get("F1")
			if f == missingFont || f.widths != nil {
				t.Fatalf("get() = %+v, want a font with unknown widths", f)
			}
			if name != "W" {
				if got := f.enc.Decode("caf\xe9"); got != "café" {
					t.Errorf("Decode() = %q, want %q", got, "café")
				}
			}
			if pf.widthFonts != 1 {
				t.Errorf("widthFonts = %d, want 1", pf.widthFonts)
			}
		})
	}

	t.Run("Encoding", func(t *testing.T) {
		pf := newPageFonts(pdfValue(t, "<< /Font << /F1 3 0 R >> >>",
			`<< /Type /Font /Subtype /Type1 /Encoding 4 0 R >>`, garbage))
		defer func() {
			if recover() == nil {
				t.Error("get() did not panic, want the decoder's panic to fail the page")
			}
		}()
		pf.get("F1")
	})
}

// TestPageFontsCMapBudget checks the per-page ToUnicode budget: every
// entry a CMap reads is charged, whatever its outcome, and once the page has
// none left a font's ToUnicode is not read at all.
func TestPageFontsCMapBudget(t *testing.T) {
	type0 := func(toUnicode string) string {
		return `<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /ToUnicode ` + toUnicode +
			` /DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /X >>] >>`
	}
	cmap := func(blocks string) string {
		return pdfStream("", cmapProgram("1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n"+blocks))
	}
	// full maps each of the maxCMapEntries two-byte codes to A.
	full := cmap(bfcharEntries(maxCMapEntries))
	// small maps the code 0007 to A, as our reader would decode it.
	small := cmap(bfchars("<0007>", "<0041>"))

	t.Run("five fonts of 65,536 entries", func(t *testing.T) {
		// F1 to F4 use full (object 8); F5 uses small (object 9).
		pf := newPageFonts(pdfValue(t, "<< /Font << /F1 3 0 R /F2 4 0 R /F3 5 0 R /F4 6 0 R /F5 7 0 R >> >>",
			type0("8 0 R"), type0("8 0 R"), type0("8 0 R"), type0("8 0 R"), type0("9 0 R"), full, small))
		for _, name := range []string{"F1", "F2", "F3", "F4"} {
			if got := pf.get(name).enc.Decode("\x00\x07"); got != "A" {
				t.Errorf("get(%q) Decode() = %q, want %q", name, got, "A")
			}
		}
		if pf.cmapLeft != 0 {
			t.Errorf("cmapLeft = %d, want 0", pf.cmapLeft)
		}
		if got := pf.get("F5").enc.Decode("\x00\x07"); got != "\uFFFD" {
			t.Errorf("get(F5) Decode() = %q, want %q", got, "\uFFFD")
		}
		if pf.cmapLeft != 0 {
			t.Errorf("cmapLeft after F5 = %d, want 0", pf.cmapLeft)
		}
	})
	t.Run("fewer entries left than the next CMap holds", func(t *testing.T) {
		// F1 to F3 use full (object 8), F4 a CMap of 60,000 entries (object
		// 9): 5,536 entries are left for F5's 10,000 (object 10).
		pf := newPageFonts(pdfValue(t, "<< /Font << /F1 3 0 R /F2 4 0 R /F3 5 0 R /F4 6 0 R /F5 7 0 R >> >>",
			type0("8 0 R"), type0("8 0 R"), type0("8 0 R"), type0("9 0 R"), type0("10 0 R"),
			full, cmap(bfcharEntries(60000)), cmap(bfcharEntries(10000))))
		for _, name := range []string{"F1", "F2", "F3", "F4"} {
			if got := pf.get(name).enc.Decode("\x00\x07"); got != "A" {
				t.Errorf("get(%q) Decode() = %q, want %q", name, got, "A")
			}
		}
		if want := maxPageCMapEntries - 3*maxCMapEntries - 60000; pf.cmapLeft != want {
			t.Errorf("cmapLeft = %d, want %d", pf.cmapLeft, want)
		}
		if got := pf.get("F5").enc.Decode("\x00\x07"); got != "\uFFFD" {
			t.Errorf("get(F5) Decode() = %q, want %q", got, "\uFFFD")
		}
		if pf.cmapLeft != 0 {
			t.Errorf("cmapLeft after F5 = %d, want 0", pf.cmapLeft)
		}
	})

	// dropped holds 1,000 entries whose dst has an odd length: none is
	// kept, so the CMap is unusable.
	dropped := strings.ReplaceAll(bfcharEntries(1000), "<0041>", "<41>")
	tests := []struct {
		name      string
		toUnicode string
		extra     []string
		want      int
	}{
		{"usable", "4 0 R", []string{cmap(bfcharEntries(1000))}, maxPageCMapEntries - 1000},
		{"unusable", "4 0 R", []string{cmap(dropped)}, maxPageCMapEntries - 1000},
		{"capped", "4 0 R", []string{cmap(bfcharEntries(maxCMapEntries + 1))}, maxPageCMapEntries - maxCMapEntries},
		{"not a stream", "<< >>", nil, maxPageCMapEntries},
	}
	for _, tt := range tests {
		t.Run(tt.name+" CMap charged", func(t *testing.T) {
			pf := newPageFonts(pdfValue(t, "<< /Font << /F1 3 0 R >> >>", append([]string{type0(tt.toUnicode)}, tt.extra...)...))
			pf.get("F1")
			pf.get("F1")
			if pf.cmapLeft != tt.want {
				t.Errorf("cmapLeft = %d, want %d", pf.cmapLeft, tt.want)
			}
		})
	}
}

// TestPageFontsToUnicodeStreamCap checks that a page parses the ToUnicode
// streams of its first maxToUnicodeFonts fonts only: a later font's
// ToUnicode counts as capped, is not read and charges nothing, so an
// Identity-H font reads U+FFFD.
func TestPageFontsToUnicodeStreamCap(t *testing.T) {
	var names strings.Builder
	for i := range maxToUnicodeFonts + 1 {
		fmt.Fprintf(&names, "/F%d 3 0 R ", i)
	}
	// Every name is font 3, an Identity-H font whose ToUnicode, object 4,
	// maps 0007 to A in one entry.
	pf := newPageFonts(pdfValue(t, "<< /Font << "+names.String()+">> >>",
		`<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /ToUnicode 4 0 R `+
			`/DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /X >>] >>`,
		pdfStream("", cmapProgram(twoByteSpace+bfchars("<0007>", "<0041>")))))
	for i := range maxToUnicodeFonts {
		if got := pf.get(fmt.Sprintf("F%d", i)).enc.Decode("\x00\x07"); got != "A" {
			t.Fatalf("get(F%d) Decode() = %q, want %q", i, got, "A")
		}
	}
	if want := maxPageCMapEntries - maxToUnicodeFonts; pf.cmapLeft != want {
		t.Errorf("cmapLeft = %d, want %d", pf.cmapLeft, want)
	}
	last := fmt.Sprintf("F%d", maxToUnicodeFonts)
	if got := pf.get(last).enc.Decode("\x00\x07"); got != "\uFFFD" {
		t.Errorf("get(%s) Decode() = %q, want %q", last, got, "\uFFFD")
	}
	if want := maxPageCMapEntries - maxToUnicodeFonts; pf.cmapLeft != want {
		t.Errorf("cmapLeft after %s = %d, want %d", last, pf.cmapLeft, want)
	}
}

// TestPageFontsUnresolvableToUnicode checks that a /ToUnicode object that
// cannot be resolved charges nothing to the page: no stream is counted and
// no entry is spent, and the Identity-H font reads U+FFFD.
func TestPageFontsUnresolvableToUnicode(t *testing.T) {
	pf := newPageFonts(pdfValue(t, "<< /Font << /F1 3 0 R >> >>",
		`<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /ToUnicode 4 0 R `+
			`/DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /X >>] >>`,
		unparseableObject))
	if got := pf.get("F1").enc.Decode("\x00\x07"); got != "\uFFFD" {
		t.Errorf("get(F1) Decode() = %q, want %q", got, "\uFFFD")
	}
	if pf.cmapFonts != 0 {
		t.Errorf("cmapFonts = %d, want 0", pf.cmapFonts)
	}
	if pf.cmapLeft != maxPageCMapEntries {
		t.Errorf("cmapLeft = %d, want %d", pf.cmapLeft, maxPageCMapEntries)
	}
}

// hostileCMap makes the library's uncapped readCmap allocate hundreds of
// megabytes: it sizes its bfchar slice by the count. Our reader finds it
// unusable.
const hostileCMap = "3000000 beginbfchar endbfchar"

// TestPageFontsHostileToUnicode checks that the library never reads a
// ToUnicode stream our reader finds unusable, for the fonts whose library
// decoder would read it: no /Encoding, or /Identity-H.
func TestPageFontsHostileToUnicode(t *testing.T) {
	tests := []struct {
		name string
		font string
		raw  string
		want string
	}{
		{
			name: "Type0 Identity-H",
			font: `<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /ToUnicode 4 0 R ` +
				`/DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /X >>] >>`,
			raw:  "\x00\x41",
			want: "\uFFFD",
		},
		{
			name: "TrueType with no Encoding",
			font: `<< /Type /Font /Subtype /TrueType /BaseFont /X /ToUnicode 4 0 R >>`,
			raw:  "AB",
			want: "\uFFFD\uFFFD",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := pdfValue(t, "<< /Font << /F1 3 0 R >> >>", tt.font, pdfStream("", hostileCMap))
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			got := newPageFonts(res).get("F1").enc.Decode(tt.raw)
			runtime.ReadMemStats(&after)
			if got != tt.want {
				t.Errorf("Decode(%q) = %q, want %q", tt.raw, got, tt.want)
			}
			if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 16<<20 {
				t.Errorf("get() allocated %d bytes, want at most 16 MiB", alloc)
			}
		})
	}
}

// unparseableObject is the body of an indirect object the library cannot
// parse: resolving it panics.
const unparseableObject = "<zz>"

// checkUnparseableToUnicode checks a one-page PDF where F1, a healthy font,
// shows hello, then F2, the font dictionary font whose /ToUnicode is {1},
// an object that cannot be parsed, shows the two codes raw, then F1 shows
// world: the page keeps hello and world, and F2 reads U+FFFD for each code
// instead of failing the page.
func checkUnparseableToUnicode(t *testing.T, font, raw string) {
	t.Helper()
	data := makePDFWith(map[string][]string{
		"F1": helveticaFont,
		"F2": {font, unparseableObject},
	}, `BT /F1 10 Tf 72 700 Td (hello) Tj /F2 10 Tf 0 -12 Td `+raw+` Tj /F1 10 Tf 0 -12 Td (world) Tj ET`)
	pages, err := parsePDF(data, 100000)
	if err != nil {
		t.Fatalf("parsePDF() error = %v", err)
	}
	if want := []Page{{Text: "hello\n��\nworld"}}; !reflect.DeepEqual(pages, want) {
		t.Errorf("parsePDF() = %q, want %q", pages, want)
	}
}

// TestToUnicodeUnparseableObjectIdentityH checks that an Identity-H font
// whose /ToUnicode object cannot be parsed decodes through an empty CMap,
// so the library never resolves the object while building its decoder.
func TestToUnicodeUnparseableObjectIdentityH(t *testing.T) {
	checkUnparseableToUnicode(t,
		`<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /ToUnicode {1} `+
			`/DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /X >>] >>`,
		`<00410042>`)
}

// TestToUnicodeUnparseableObjectNoEncoding is
// TestToUnicodeUnparseableObjectIdentityH for a simple font with no
// /Encoding, whose library decoder reads /ToUnicode too.
func TestToUnicodeUnparseableObjectNoEncoding(t *testing.T) {
	checkUnparseableToUnicode(t,
		`<< /Type /Font /Subtype /TrueType /BaseFont /X /ToUnicode {1} >>`,
		`(AB)`)
}

// TestCMapDecoderAllocs checks that a string decoded through a bfrange, or
// a run of codes taking the library fallback, allocates a fixed number of
// times, not once per code.
func TestCMapDecoderAllocs(t *testing.T) {
	// F1 maps the printable ASCII codes through one bfrange; F2 maps only
	// 7F, so every other byte reads through WinAnsi.
	res := pdfValue(t, "<< /Font << /F1 3 0 R /F2 4 0 R >> >>",
		`<< /Type /Font /Subtype /Type1 /BaseFont /X /Encoding /WinAnsiEncoding /ToUnicode 5 0 R >>`,
		`<< /Type /Font /Subtype /Type1 /BaseFont /X /Encoding /WinAnsiEncoding /ToUnicode 6 0 R >>`,
		pdfStream("", cmapProgram(oneByteSpace+"1 beginbfrange\n<20> <7E> <0020>\nendbfrange\n")),
		pdfStream("", cmapProgram(oneByteSpace+bfchars("<7F>", "<0041>"))),
	)
	pf := newPageFonts(res)
	raw := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 4)
	tests := []struct {
		name string
		font string
		max  float64
	}{
		{"bfrange", "F1", 1},          // the builder
		{"library fallback", "F2", 3}, // the builder, and one library Decode
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enc := pf.get(tt.font).enc
			if got := enc.Decode(raw); got != raw {
				t.Fatalf("Decode() = %q, want %q", got, raw)
			}
			if allocs := testing.AllocsPerRun(10, func() { enc.Decode(raw) }); allocs > tt.max {
				t.Errorf("Decode() of %d codes allocates %v times, want at most %v", len(raw), allocs, tt.max)
			}
		})
	}
}

func TestMissingFontDecode(t *testing.T) {
	tests := map[string]string{
		"":         "",
		"plain":    "plain",
		"caf\xe9":  "café",
		"\x00\xff": "\x00ÿ",
	}
	for raw, want := range tests {
		if got := missingFont.enc.Decode(raw); got != want {
			t.Errorf("Decode(%q) = %q, want %q", raw, got, want)
		}
	}
}
