package investigations

import "strconv"

// MaxDocRefs is how many distinct documents DocRefs returns at most (ADR
// 0027 decision 4).
const MaxDocRefs = 50

// maxRefDigits is the most digits a cited document number may have (ADR
// 0027 decision 7). A number of 15 digits always fits an int64, and a
// JavaScript number exactly.
const maxRefDigits = 15

// DocRefs returns the numbers of the documents texts cite, distinct, in
// order of first appearance across texts, at most MaxDocRefs of them. It
// is the server half of the citation rule of ADR 0027 decision 7: "doc" or
// "Doc", one space, then 1 to 15 digits not starting with 0, with no ASCII
// letter, digit or "_" right before or after.
//
// It reads each text whole, backtick spans included, so it may name a
// document the screen shows as mono text. The SPA's tokeniser applies the
// same rule; testdata/citations.json is the table both are tested on.
func DocRefs(texts ...string) []int64 {
	var refs []int64
	seen := make(map[int64]bool)
	for _, text := range texts {
		for i := 0; i < len(text); {
			ref, size := citationAt(text, i)
			if size == 0 {
				i++
				continue
			}
			i += size
			if seen[ref] {
				continue
			}
			seen[ref] = true
			refs = append(refs, ref)
			if len(refs) == MaxDocRefs {
				return refs
			}
		}
	}
	return refs
}

// citationAt returns the document number of the citation that starts at
// byte i of s, and the citation's length, or 0 and 0 when none does.
func citationAt(s string, i int) (ref int64, size int) {
	const word = "doc " // its first letter may be a capital
	if s[i] != 'd' && s[i] != 'D' {
		return 0, 0
	}
	start := i + len(word)
	if start >= len(s) || s[i+1:start] != word[1:] || s[start] == '0' {
		return 0, 0
	}
	if i > 0 && isWordByte(s[i-1]) {
		return 0, 0
	}
	end := start
	for end < len(s) && end-start < maxRefDigits && isDigit(s[end]) {
		end++
	}
	// A 16th digit is a word byte, so a longer number is refused here.
	if end == start || (end < len(s) && isWordByte(s[end])) {
		return 0, 0
	}
	ref, err := strconv.ParseInt(s[start:end], 10, 64)
	if err != nil {
		return 0, 0 // cannot happen: 1 to 15 digits fit an int64
	}
	return ref, end - i
}

// isDigit reports whether b is an ASCII digit.
func isDigit(b byte) bool { return '0' <= b && b <= '9' }

// isWordByte reports whether b is an ASCII letter, digit or "_". A byte of
// a non-ASCII character is not.
func isWordByte(b byte) bool {
	return isDigit(b) || b == '_' || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z')
}
