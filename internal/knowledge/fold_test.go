package knowledge_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

func TestFold(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		// Step 1.
		{"invalid UTF-8", "a\xffb", "a\uFFFDb"},
		// Step 2.
		{"NFKC ligature", "\uFB01", "fi"},
		{"NFKC full width", "\uFF21", "A"},
		// Step 3: Adobe small caps and old-style figures.
		{"small caps and figures", "\uF761\uF762\uF730", "ab0"},
		{"small caps ends", "\uF761\uF77A\uF730\uF739", "az09"},
		// Step 4: NFKC keeps ư and ờ; FTS removes them later.
		{"D stroke", "Đường đi", "Dường di"},
		// Step 5.
		{"other private use is space", "word\uF0B7glued", "word glued"},
		{"private use next to Adobe ranges", "a\uF760\uF77B\uF72F\uF73Ab", "a    b"},
		{"supplementary private use", "a\U000F0000b\U00100000c", "a b c"},
		// Step 6.
		{"controls", "a\x00b\x02c\x03d\x7Fe\tf\ng", "a b c d e\tf\ng"},
		{"carriage return", "a\r\nb", "a \nb"},
		{"C1 control kept", "a\u0085b", "a\u0085b"},
		// Step 7.
		{"Han", "中文", " 中  文 "},
		{"Hiragana", "あ", " あ "},
		{"Katakana", "ア", " ア "},
		{"Hangul unchanged", "한", "한"},
		{"mixed", "a中b", "a 中 b"},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := knowledge.Fold(tt.in); got != tt.want {
				t.Errorf("Fold(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestFoldKangxi(t *testing.T) {
	t.Parallel()

	// U+2F42 KANGXI RADICAL SCRIPT, which Chrome's /ToUnicode writes for 文.
	got := knowledge.Fold("\u2F42")
	if !strings.Contains(got, " 文 ") {
		t.Errorf("Fold(U+2F42) = %q, want it to contain %q", got, " 文 ")
	}
}

func TestFoldNeverHoldsSnippetMarks(t *testing.T) {
	t.Parallel()

	got := knowledge.Fold("a\u0002b\u0003c")
	if strings.ContainsAny(got, "\u0002\u0003") {
		t.Errorf("Fold kept a snippet mark: %q", got)
	}
}

func TestFoldChunk(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		wantLen int
	}{
		{"short unchanged", "abc", 3},
		{"9,000 bytes of é", strings.Repeat("é", 4500), knowledge.MaxFoldedChunk},
		// "a" then é: the byte at 8,192 starts no rune, so the cut goes back one.
		{"cut inside a rune", "a" + strings.Repeat("é", 4500), knowledge.MaxFoldedChunk - 1},
		// NFKC grows U+FDFA from 3 to 33 bytes; the fold runs before the cut,
		// which lands inside a two-byte Arabic letter.
		{"grown by NFKC", strings.Repeat("\uFDFA", 500), knowledge.MaxFoldedChunk - 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := knowledge.FoldChunk(tt.in)
			if len(got) != tt.wantLen {
				t.Errorf("len(FoldChunk) = %d, want %d", len(got), tt.wantLen)
			}
			if len(got) > knowledge.MaxFoldedChunk {
				t.Errorf("len(FoldChunk) = %d, over %d", len(got), knowledge.MaxFoldedChunk)
			}
			if !utf8.ValidString(got) {
				t.Errorf("FoldChunk returned invalid UTF-8")
			}
			if !strings.HasPrefix(knowledge.Fold(tt.in), got) {
				t.Errorf("FoldChunk is not a prefix of Fold")
			}
		})
	}
}

func TestQueryPhrases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"two words", "payment  gateway", []string{`"payment"`, `"gateway"`}},
		{"Han run", "中文", []string{`" 中  文 "`}},
		{"empty", "", nil},
		{"no letter or number", "-- !!", nil},
		{"number only", "404", []string{`"404"`}},
		{"tabs and new lines", "a\tb\nc", []string{`"a"`, `"b"`, `"c"`}},
		{"Kangxi folded", "\u2F42", []string{`" 文 "`}},
		{"small caps folded", "\uF761\uF762", []string{`"ab"`}},
		{"D stroke folded", "đường", []string{`"dường"`}},
		{"quote inside", `a"b`, []string{`"a b"`}},
		{"full-width quotes", "\uFF02x\uFF02", []string{`" x "`}},
		{"NUL inside", "a\x00b", []string{`"a b"`}},
		{"invalid UTF-8 alone", "\xff", nil},
		{"private use alone", "\uF0B7", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := knowledge.QueryPhrases(tt.in)
			if len(got) != len(tt.want) || (len(got) > 0 && !slices.Equal(got, tt.want)) {
				t.Errorf("QueryPhrases(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// hostileQueries are inputs that try to break or widen an FTS5 query, with
// the phrases each must give. They also seed FuzzQueryPhrases and FuzzFold.
var hostileQueries = []struct {
	in   string
	want []string
}{
	{`a"b`, []string{`"a b"`}},
	{`NEAR(a b)`, []string{`"NEAR(a"`, `"b)"`}},
	{`col:x`, []string{`"col:x"`}},
	{`x*`, []string{`"x*"`}},
	{`^x`, []string{`"^x"`}},
	// U+FF02 FULLWIDTH QUOTATION MARK, which NFKC turns into `"`.
	{"\uFF02x\uFF02", []string{`" x "`}},
	{"a\x00b", []string{`"a b"`}},
	{"\"\xff\"", nil},
	// U+02B9 MODIFIER LETTER PRIME, a letter to Go.
	{"\"\u02B9x\"", []string{"\" \u02B9x \""}},
	{`"" OR "`, []string{`"OR"`}},
	{`a AND b NOT c`, []string{`"a"`, `"AND"`, `"b"`, `"NOT"`, `"c"`}},
	{"\"\uFF02\"", nil},
	{"a\u0002b\u0003c", []string{`"a b c"`}},
}

func TestQueryPhrasesHostile(t *testing.T) {
	t.Parallel()

	for _, tt := range hostileQueries {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got := knowledge.QueryPhrases(tt.in)
			if len(got) != len(tt.want) || (len(got) > 0 && !slices.Equal(got, tt.want)) {
				t.Errorf("QueryPhrases(%q) = %q, want %q", tt.in, got, tt.want)
			}
			checkPhrases(t, tt.in, got)
		})
	}
}

// checkPhrases reports a phrase list that could break or widen a query: more
// than MaxPhrases phrases, or a phrase that is not quoted, holds another
// quote or NUL, or is not valid UTF-8.
func checkPhrases(t *testing.T, in string, phrases []string) {
	t.Helper()

	if len(phrases) > knowledge.MaxPhrases {
		t.Errorf("QueryPhrases(%q): %d phrases, over %d", in, len(phrases), knowledge.MaxPhrases)
	}
	for _, p := range phrases {
		if len(p) < 2 || p[0] != '"' || p[len(p)-1] != '"' {
			t.Errorf("QueryPhrases(%q): phrase %q is not quoted", in, p)
			continue
		}
		if strings.Contains(p[1:len(p)-1], `"`) {
			t.Errorf("QueryPhrases(%q): phrase %q holds a quote", in, p)
		}
		if strings.Contains(p, "\x00") {
			t.Errorf("QueryPhrases(%q): phrase %q holds NUL", in, p)
		}
		if !utf8.ValidString(p) {
			t.Errorf("QueryPhrases(%q): phrase %q is not valid UTF-8", in, p)
		}
	}
}

func FuzzQueryPhrases(f *testing.F) {
	for _, tt := range hostileQueries {
		f.Add(tt.in)
	}
	f.Add("中文 payment " + strings.Repeat("é", 300))
	f.Fuzz(func(t *testing.T, q string) {
		checkPhrases(t, q, knowledge.QueryPhrases(q))
	})
}

func FuzzFold(f *testing.F) {
	for _, tt := range hostileQueries {
		f.Add(tt.in)
	}
	f.Add("\u2F42\uF761\uF730Đ\uF0B7\x7F")
	f.Add(strings.Repeat("\uFDFA", 300))
	f.Fuzz(func(t *testing.T, s string) {
		folded := knowledge.Fold(s)
		if !utf8.ValidString(folded) {
			t.Errorf("Fold(%q) is not valid UTF-8", s)
		}
		if strings.ContainsAny(folded, "\u0002\u0003") {
			t.Errorf("Fold(%q) = %q holds a snippet mark", s, folded)
		}
		chunk := knowledge.FoldChunk(s)
		if len(chunk) > knowledge.MaxFoldedChunk {
			t.Errorf("len(FoldChunk(%q)) = %d, over %d", s, len(chunk), knowledge.MaxFoldedChunk)
		}
		if !utf8.ValidString(chunk) {
			t.Errorf("FoldChunk(%q) is not valid UTF-8", s)
		}
		if !strings.HasPrefix(folded, chunk) {
			t.Errorf("FoldChunk(%q) is not a prefix of Fold", s)
		}
	})
}

func TestQueryPhrasesLimits(t *testing.T) {
	t.Parallel()

	t.Run("at most 32 phrases", func(t *testing.T) {
		t.Parallel()
		words := make([]string, 40)
		for i := range words {
			words[i] = "w" + strconv.Itoa(i)
		}
		got := knowledge.QueryPhrases(strings.Join(words, " "))
		if len(got) != knowledge.MaxPhrases {
			t.Fatalf("len(QueryPhrases) = %d, want %d", len(got), knowledge.MaxPhrases)
		}
		for i, p := range got {
			if want := `"w` + strconv.Itoa(i) + `"`; p != want {
				t.Errorf("phrase %d = %q, want %q", i, p, want)
			}
		}
	})

	t.Run("field over 256 bytes dropped", func(t *testing.T) {
		t.Parallel()
		b256 := strings.Repeat("b", knowledge.MaxFieldBytes)
		fields := []struct {
			in   string
			want []string
		}{
			{"ok " + strings.Repeat("a", 300), []string{`"ok"`}},
			{b256, []string{`"` + b256 + `"`}},
			{b256 + "b", nil},
		}
		for _, f := range fields {
			got := knowledge.QueryPhrases(f.in)
			if len(got) != len(f.want) || (len(got) > 0 && !slices.Equal(got, f.want)) {
				t.Errorf("QueryPhrases(%d bytes) = %q, want %q", len(f.in), got, f.want)
			}
		}
	})

	t.Run("field measured after folding", func(t *testing.T) {
		t.Parallel()
		// 99 bytes as typed, 1,089 once NFKC grows each U+FDFA to 33 bytes.
		in := "ok " + strings.Repeat("\uFDFA", 33)
		want := []string{`"ok"`}
		if got := knowledge.QueryPhrases(in); !slices.Equal(got, want) {
			t.Errorf("QueryPhrases = %q, want %q", got, want)
		}
	})

	t.Run("input cut keeps a whole character before invalid bytes", func(t *testing.T) {
		t.Parallel()
		// The c run ends at byte 499; bytes 500 on are stray continuation
		// bytes, so byte 500 starts no rune but the c before it is whole.
		in := strings.Repeat("a", 200) + " " + strings.Repeat("b", 200) + " " + strings.Repeat("c", 98) + strings.Repeat("\x80", 100)
		want := []string{`"` + strings.Repeat("a", 200) + `"`, `"` + strings.Repeat("b", 200) + `"`, `"` + strings.Repeat("c", 98) + `"`}
		if got := knowledge.QueryPhrases(in); !slices.Equal(got, want) {
			t.Errorf("QueryPhrases = %q, want %q", got, want)
		}
	})

	t.Run("input cut to 500 bytes at a rune boundary", func(t *testing.T) {
		t.Parallel()
		// "bc " is 3 bytes and each a-word with its space 100, so the é run
		// starts at byte 403. Byte 499 starts the 49th é, which crosses byte
		// 500 and is cut; the z word lies past the cut.
		a := strings.Repeat("a", 99)
		in := "bc " + strings.Repeat(a+" ", 4) + strings.Repeat("é", 60) + " " + strings.Repeat("z", 76)
		if len(in) != 600 {
			t.Fatalf("test input is %d bytes, want 600", len(in))
		}
		want := []string{`"bc"`, `"` + a + `"`, `"` + a + `"`, `"` + a + `"`, `"` + a + `"`, `"` + strings.Repeat("é", 48) + `"`}
		if got := knowledge.QueryPhrases(in); !slices.Equal(got, want) {
			t.Errorf("QueryPhrases = %q, want %q", got, want)
		}
	})
}

func TestMatchExpr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		phrases []string
		want    string
	}{
		{"none", nil, ""},
		{"one", []string{`"a"`}, `"a"`},
		{"two", []string{`"a"`, `" 中  文 "`}, `"a" " 中  文 "`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := knowledge.MatchExpr(tt.phrases); got != tt.want {
				t.Errorf("MatchExpr(%q) = %q, want %q", tt.phrases, got, tt.want)
			}
		})
	}
}

func TestSearchConstants(t *testing.T) {
	t.Parallel()

	got := []int{knowledge.MaxFoldedChunk, knowledge.MaxQueryBytes, knowledge.MaxFieldBytes, knowledge.MaxPhrases}
	want := []int{8192, 500, 256, 32}
	if !slices.Equal(got, want) {
		t.Errorf("constants = %v, want %v", got, want)
	}
}
