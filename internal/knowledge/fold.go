package knowledge

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Bounds of the search fold and of a search query (ADR 0010 §3 and §4).
const (
	// MaxFoldedChunk is the most bytes of a chunk's folded text (ADR 0010
	// §3): NFKC can grow text up to 11 times in UTF-8 bytes.
	MaxFoldedChunk = 8192
	// MaxQueryBytes is the most bytes of a search input that are read; the
	// rest is cut at a UTF-8 boundary (ADR 0010 §4 step 1).
	MaxQueryBytes = 500
	// MaxFieldBytes is the most bytes of one folded query field; a longer
	// field is dropped (ADR 0010 §4 step 3).
	MaxFieldBytes = 256
	// MaxPhrases is the most phrases a query keeps (ADR 0010 §4).
	MaxPhrases = 32
)

// Fold returns s folded for search by the seven steps of ADR 0010 §3, in
// order, with no length cut. It applies to chunk text and section titles
// before they are stored; pages, headings and everything a document shows
// are never folded. The result is valid UTF-8 and never holds U+0002 or
// U+0003, which mark hits in snippets.
func Fold(s string) string {
	return spaceCJK(foldRunes(s))
}

// FoldChunk returns Fold(s) cut to at most MaxFoldedChunk bytes at a UTF-8
// boundary (ADR 0010 §3), for a chunk's folded text.
func FoldChunk(s string) string {
	return cutUTF8(Fold(s), MaxFoldedChunk)
}

// QueryPhrases turns a member's search input into FTS5 phrases by the steps
// of ADR 0010 §4: q is cut to MaxQueryBytes at a UTF-8 boundary and split at
// white space into fields; each field is folded by steps 1 to 6 of §3 and
// dropped when it is over MaxFieldBytes or holds no letter or number; its
// `"` become spaces; it gets the CJK spacing of §3 step 7 and is wrapped in
// double quotes. At most MaxPhrases phrases are returned, each with its
// quotes and no other `"`. No phrase means no query runs.
func QueryPhrases(q string) []string {
	var phrases []string
	for _, field := range strings.Fields(cutUTF8(q, MaxQueryBytes)) {
		if len(phrases) == MaxPhrases {
			break
		}
		f := foldRunes(field)
		if len(f) > MaxFieldBytes || !hasLetterOrNumber(f) {
			continue
		}
		f = strings.ReplaceAll(f, `"`, " ")
		phrases = append(phrases, `"`+spaceCJK(f)+`"`)
	}
	return phrases
}

// MatchExpr joins phrases from QueryPhrases with one space, so all of them
// must match (ADR 0010 §4). The result is bound as one query parameter.
func MatchExpr(phrases []string) string {
	return strings.Join(phrases, " ")
}

// foldRunes applies steps 1 to 6 of ADR 0010 §3: invalid UTF-8 becomes
// U+FFFD, then NFKC, then one pass over the runes.
//
// Private use (SU-24): Adobe's small caps U+F761–U+F77A and old-style
// figures U+F730–U+F739, which Chrome's "Save as PDF" writes, map to their
// ASCII letters and digits; every other private-use code point becomes a
// space, since unicode61 reads it as a letter and would glue words together.
func foldRunes(s string) string {
	s = norm.NFKC.String(strings.ToValidUTF8(s, "\uFFFD"))
	return strings.Map(func(r rune) rune {
		switch {
		case r >= '\uF761' && r <= '\uF77A':
			return 'a' + r - '\uF761'
		case r >= '\uF730' && r <= '\uF739':
			return '0' + r - '\uF730'
		case r == '\u0110':
			return 'D'
		case r == '\u0111':
			return 'd'
		case unicode.Is(unicode.Co, r):
			return ' '
		case (r < 0x20 && r != '\t' && r != '\n') || r == 0x7F:
			return ' '
		}
		return r
	}, s)
}

// spaceCJK applies step 7 of ADR 0010 §3: a space before and after every
// Han, Hiragana and Katakana code point, so unicode61 makes each a token.
func spaceCJK(s string) string {
	i := strings.IndexFunc(s, isCJK)
	if i < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	b.WriteString(s[:i])
	for _, r := range s[i:] {
		if isCJK(r) {
			b.WriteByte(' ')
			b.WriteRune(r)
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// isCJK reports whether r is a Han, Hiragana or Katakana code point.
func isCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana)
}

// hasLetterOrNumber reports whether s holds a Unicode letter or number.
func hasLetterOrNumber(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsNumber(r)
	}) >= 0
}

// cutUTF8 returns s cut to at most n bytes so that no character is split:
// when the last rune start within utf8.UTFMax-1 bytes before n begins a
// rune that n would cut, the cut moves back to it. Bytes of invalid UTF-8
// may be cut anywhere; the fold turns them into U+FFFD.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := n; i > 0 && i > n-utf8.UTFMax; i-- {
		if utf8.RuneStart(s[i]) {
			if i < n && !utf8.FullRuneInString(s[i:n]) {
				return s[:i]
			}
			return s[:n]
		}
	}
	return s[:n]
}
