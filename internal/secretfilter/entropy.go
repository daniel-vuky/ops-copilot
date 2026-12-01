package secretfilter

import (
	"math"
	"strings"
)

// The high_entropy kind of ADR 0012 §11: long runs that look random.

// The entropy rule's limits (ADR 0012 §11), in bytes and in bits per
// character.
const (
	minEntropyLen    = 32
	hexEntropyMin    = 3.0
	otherEntropyMin  = 4.3
	commitSHALen     = 40 // exempt in tool output (ADR 0012 §10)
	maxBase64Padding = 2
)

// highEntropyStage runs last, on all the text no other stage replaced. It
// has no prefilter: every piece is scanned once.
var highEntropyStage = stage{
	kind: "high_entropy",
	find: findHighEntropy,
}

// findHighEntropy returns the high-entropy candidates of s (ADR 0012 §11,
// with the candidate rules of ADR 0013 §1).
//
//   - A run is a maximal run of [A-Za-z0-9+/=_~-]; any other byte, '.'
//     included, ends it, so host names and dotted class names are scored
//     label by label.
//   - A run that starts just after an escape (\n, \r, \t, \uXXXX or a
//     percent-escape, as leftEdge in formats.go) starts after the escape,
//     so "\n<hex>" is scored as the hex alone (ADR 0013 §1).
//   - '=' belongs to a candidate only as trailing padding: a run is split
//     after each sequence of '=' that another run character follows, each
//     part keeping its trailing '=' (ADR 0013 §1), so x=<value> scores
//     <value>.
//   - A part holding '/' is one candidate when it is standard base64
//     ([A-Za-z0-9+/]+ with up to two '='); otherwise it is split at '/', so
//     each URL path segment is scored on its own. A standard-base64 part
//     that does not score is split at '/' too (ADR 0013 §1), so a hex token
//     in a letter-and-digit path (/reset/<32 hex>) is replaced.
//
// Each candidate is scored by isHighEntropy. The scan reads each byte a
// fixed number of times.
func findHighEntropy(s string, o Options) []span {
	var out []span
	var counts [256]int32
	for i := 0; i < len(s); {
		if !isRunChar(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && isRunChar(s[j]) {
			j++
		}
		start := runStart(s, i, j)
		// Split at interior '=': each part keeps its trailing padding. This
		// split is what lets the 40-hex exemption of ADR 0012 §10 and the hex
		// threshold of §11 apply to key=<hex> (ADR 0013 §1): without it the
		// candidate would be "key=<hex>", which is not hexadecimal. A token
		// built as <part>=<part> is so scored part by part (ADR 0013 §7).
		for a := start; a < j; {
			b := a
			for b < j && s[b] != '=' {
				b++
			}
			for b < j && s[b] == '=' {
				b++
			}
			out = appendCandidates(out, s, a, b, o, &counts)
			a = b
		}
		i = j
	}
	return out
}

// runStart returns where the run s[i:j] starts once an escape before it is
// dropped: the n, r or t of \n, \r or \t, the u and four hex digits of
// \uXXXX, or the two hex digits of a percent-escape (ADR 0013 §1).
func runStart(s string, i, j int) int {
	if i == 0 {
		return i
	}
	switch {
	case s[i-1] == '\\' && i+5 <= j && s[i] == 'u' && isHex4(s[i+1:i+5]):
		return i + 5
	case s[i-1] == '\\' && (s[i] == 'n' || s[i] == 'r' || s[i] == 't'):
		return i + 1
	case s[i-1] == '%' && i+2 <= j && isHex(s[i]) && isHex(s[i+1]):
		return i + 2
	}
	return i
}

// appendCandidates scores the part s[a:b] of a run: whole when it holds no
// '/' or is standard base64, and otherwise, or when such a part does not
// score, each '/'-separated segment (ADR 0012 §11, ADR 0013 §1).
func appendCandidates(out []span, s string, a, b int, o Options, counts *[256]int32) []span {
	part := s[a:b]
	slash := strings.IndexByte(part, '/') >= 0
	if !slash || isStdBase64(part) {
		if isHighEntropy(part, o, counts) {
			return append(out, span{a, b})
		}
		if !slash {
			return out
		}
	}
	n := len(out)
	for x := a; x < b; {
		y := x
		for y < b && s[y] != '/' {
			y++
		}
		if isHighEntropy(s[x:y], o, counts) {
			out = append(out, span{x, y})
		}
		x = y + 1
	}
	if len(out) > n {
		out = scoreStretches(out, n, s, a, b, o, counts)
	}
	return out
}

// scoreStretches settles the segments out[n:] that the part s[a:b] gave
// when split at '/': a second pass reads each stretch of the part between
// them, its slashes included, as a part of its own, so it scores the
// stretch whole when it is standard base64 (a segment that held the only
// '_' or '-' of the part may be gone). Each such stretch that scores is
// replaced now, so a second pass changes nothing. The stretch's own
// segments scored already and did not, so nothing else in it can score.
func scoreStretches(out []span, n int, s string, a, b int, o Options, counts *[256]int32) []span {
	segs := append([]span(nil), out[n:]...)
	out = out[:n]
	from := a
	for _, sg := range append(segs, span{b, b}) {
		if st := s[from:sg.start]; isStdBase64(st) && isHighEntropy(st, o, counts) {
			out = append(out, span{from, sg.start})
		}
		if sg.start < sg.end {
			out = append(out, sg)
		}
		from = sg.end
	}
	return out
}

// isHighEntropy reports whether candidate c is redacted (ADR 0012 §10–§11):
// at least 32 bytes with a letter and a digit, and a Shannon entropy of at
// least 3.0 bits per character when it is all hexadecimal, or 4.3
// otherwise. With o.ToolOutput, a 40-character hexadecimal string (a commit
// SHA) is exempt. The length counts trailing '=' padding (it is part of the
// candidate); the rest of the tests do not (ADR 0013 §1). counts is scratch space, all
// zero on entry and on return.
func isHighEntropy(c string, o Options, counts *[256]int32) bool {
	if len(c) < minEntropyLen {
		return false
	}
	// Padding is not content: the hex test, the commit-SHA test and the
	// entropy are taken without the trailing '='. The span still covers it.
	c = strings.TrimRight(c, "=")
	letter, digit, hex := false, false, true
	for i := 0; i < len(c); i++ {
		b := c[i]
		letter = letter || isLower(b) || isUpper(b)
		digit = digit || isDigit(b)
		hex = hex && isHex(b)
	}
	if !letter || !digit {
		return false
	}
	if hex && o.ToolOutput && len(c) == commitSHALen {
		return false
	}
	threshold := otherEntropyMin
	if hex {
		threshold = hexEntropyMin
	}
	return shannon(c, counts) >= threshold
}

// shannon returns the Shannon entropy of c in bits per byte. counts must be
// all zero; it is left all zero.
func shannon(c string, counts *[256]int32) float64 {
	for i := 0; i < len(c); i++ {
		counts[c[i]]++
	}
	n := float64(len(c))
	h := 0.0
	for i := 0; i < len(c); i++ {
		if k := counts[c[i]]; k > 0 {
			p := float64(k) / n
			h -= p * math.Log2(p)
			counts[c[i]] = 0
		}
	}
	return h
}

// isStdBase64 reports whether part is standard base64: [A-Za-z0-9+/]+
// followed by at most two '='.
func isStdBase64(part string) bool {
	n := len(part)
	for n > 0 && part[n-1] == '=' {
		n--
	}
	if n == 0 || len(part)-n > maxBase64Padding {
		return false
	}
	for i := 0; i < n; i++ {
		if b := part[i]; !isAlnum(b) && b != '+' && b != '/' {
			return false
		}
	}
	return true
}

// isRunChar reports whether c belongs to a candidate run: [A-Za-z0-9+/=_~-].
func isRunChar(c byte) bool {
	return isAlnum(c) || c == '+' || c == '/' || c == '=' || c == '_' || c == '~' || c == '-'
}
