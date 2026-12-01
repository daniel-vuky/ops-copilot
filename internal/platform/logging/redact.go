package logging

import (
	"fmt"
	"log/slog"
	"strings"
)

const (
	// redactedMark replaces a webhook token, and everything after a hooks
	// path segment up to a terminator, in a log value (ADR 0012 §9).
	redactedMark = "[redacted]"
	// maxDecodeRounds bounds how many times percent-escapes are decoded to
	// find a hooks segment (ADR 0012 §9) or the word "hooks" in an access-log
	// path (ADR 0013 §8): "%25252F" needs three rounds.
	maxDecodeRounds = 8
	// minTokenRun is the length of a webhook token in base64url (ADR 0012
	// §6): the access log masks every run of at least this many base64url
	// characters in a decoded path, and of base64url characters or '%' in
	// the request target as received (stage 0, ADR 0013 §8).
	minTokenRun = 43
)

// hookRoutePatterns are the exact route patterns of the two hook routes
// (ADR 0012 §7). Only a value equal to one of them keeps its "{token}".
var hookRoutePatterns = [...]string{
	"POST /hooks/newrelic/{token}",
	"POST /hooks/azure/{token}",
}

// exemptHookTails are the already-redacted forms the access log writes after
// "/hooks/" (ADR 0013 §8). The redactor leaves one alone only when it runs, in
// the decoded text, to the end of the value or to a terminator.
var exemptHookTails = [...]string{
	redactedMark,
	"newrelic/" + redactedMark,
	"azure/" + redactedMark,
}

// redactHooks is the ReplaceAttr half of ADR 0012 §9 (whose ends ADR 0013 §9
// keeps) and ADR 0002 §14: it turns KindString and KindAny values into text
// and replaces everything after a hooks path segment, up to whitespace, '?',
// '#' or a quote, with "[redacted]", so a webhook token never reaches a log
// line. Other kinds
// (numbers, booleans, durations, times, groups) are returned as they are.
func redactHooks(_ []string, a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindString:
		if s := a.Value.String(); mayHoldHook(s) {
			a.Value = slog.StringValue(redactHookText(s))
		}
	case slog.KindAny:
		switch v := a.Value.Any().(type) {
		case nil, slog.Level, *slog.Source:
			// JSON null, the built-in level and the source location: no
			// text to redact, and the handler renders them itself.
		case []byte:
			a.Value = slog.StringValue(redactHookText(string(v)))
		default:
			a.Value = slog.StringValue(redactHookText(fmt.Sprint(v)))
		}
	default:
	}
	return a
}

// mayHoldHook is the cheap first check: only a value with a percent sign or
// with "hooks" in any ASCII case can hold a hooks segment.
func mayHoldHook(s string) bool {
	return strings.IndexByte(s, '%') >= 0 || indexFold(s, "hooks", 0) >= 0
}

// redactHookText returns s with every hooks segment's tail redacted. Percent-
// escapes are decoded only to find a match, repeatedly up to maxDecodeRounds;
// an escape that is not valid stays as it is. A value with no match is
// returned unchanged; a value with a match is returned decoded and redacted.
// A value that still decodes after maxDecodeRounds is replaced whole, since a
// hooks segment may hide behind further escapes.
func redactHookText(s string) string {
	if s == hookRoutePatterns[0] || s == hookRoutePatterns[1] {
		return s
	}
	if !mayHoldHook(s) {
		return s
	}
	decoded := s
	for round := 0; ; round++ {
		next, changed := decodeEscapes(decoded)
		if !changed {
			break
		}
		if round == maxDecodeRounds {
			return redactedMark
		}
		decoded = next
	}
	if out, changed := redactSegments(decoded); changed {
		return out
	}
	return s
}

// redactSegments replaces the tail of every hooks segment of d that is not an
// exempt form, and reports whether it replaced any.
func redactSegments(d string) (string, bool) {
	var b strings.Builder
	changed := false
	done := 0 // d[:done] is already written to b, or kept as is when !changed.
	for from := 0; ; {
		start := hookTailStart(d, from)
		if start < 0 {
			break
		}
		end := start
		for end < len(d) && !isHookTerminator(d[end]) {
			end++
		}
		from = end
		if tail := d[start:end]; tail == "" || isExemptHookTail(tail) {
			continue
		}
		if !changed {
			b.Grow(len(d))
			changed = true
		}
		b.WriteString(d[done:start])
		b.WriteString(redactedMark)
		done = end
	}
	if !changed {
		return d, false
	}
	b.WriteString(d[done:])
	return b.String(), true
}

// hookTailStart returns the index just after the next "hooks/" at or after
// from whose "hooks" is a whole path segment (any ASCII case), or -1. Any run
// of '\\' before that '/' is accepted, so JSON-escaped ("hooks\/") and
// re-quoted ("hooks\\/") slashes match too.
func hookTailStart(d string, from int) int {
	for {
		i := indexFold(d, "hooks", from)
		if i < 0 {
			return -1
		}
		after := i + len("hooks")
		if isSegmentStart(d, i) {
			j := after
			for j < len(d) && d[j] == '\\' {
				j++
			}
			if j < len(d) && d[j] == '/' {
				return j + 1
			}
		}
		from = i + 1
	}
}

// isSegmentStart reports whether a segment name can start at d[i]: at the
// start of d, after a byte that is not part of a segment name, or after an
// escape kept undecoded because it decodes to a tail terminator (decodeEscapes),
// as in "x%20hooks/".
func isSegmentStart(d string, i int) bool {
	if i == 0 || !isSegmentByte(d[i-1]) {
		return true
	}
	if i < 3 || d[i-3] != '%' {
		return false
	}
	hi, okHi := unhex(d[i-2])
	lo, okLo := unhex(d[i-1])
	return okHi && okLo && isHookTerminator(hi<<4|lo)
}

// isExemptHookTail reports whether tail, the text after "hooks/" up to a
// terminator, is one of the already-redacted forms of the access log. The
// '\\' bytes before a '/' (an escaped slash) are skipped for the comparison.
func isExemptHookTail(tail string) bool {
	tail = unescapeSlashes(tail)
	for _, e := range exemptHookTails {
		if tail == e {
			return true
		}
	}
	return false
}

// unescapeSlashes drops every run of '\\' that is followed by '/'. It reads
// each byte once: a run is scanned to its end, then dropped or written whole.
func unescapeSlashes(s string) string {
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '\\' {
			j++
		}
		if j == len(s) || s[j] != '/' {
			b.WriteString(s[i:j])
		}
		i = j
	}
	return b.String()
}

// isHookTerminator reports whether c ends a redacted hooks tail: whitespace,
// '?', '#' or a quote.
func isHookTerminator(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f', '?', '#', '"', '\'', '`':
		return true
	}
	return false
}

// isSegmentByte reports whether c can be part of a path segment name next to
// "hooks" (an unreserved URL character), so that "webhooks/" is not a hooks
// segment.
func isSegmentByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

// indexFold returns the index of the first match of word in s at or after
// from, ignoring ASCII case, or -1. word must be lower-case ASCII letters, so
// that setting the 0x20 bit of a byte of s folds only letters onto it.
func indexFold(s, word string, from int) int {
	for i := from; i+len(word) <= len(s); i++ {
		k := 0
		for k < len(word) && s[i+k]|0x20 == word[k] {
			k++
		}
		if k == len(word) {
			return i
		}
	}
	return -1
}

// HasHooksWord reports whether the request path p may name a webhook path
// in any form, so the access log must write it as "/hooks/[redacted]"
// (ADR 0013 §8): p, percent-decoded repeatedly up to the bound the
// redactor uses, holds "hooks" in any ASCII case as a whole word, delimited
// by the ends of p or by bytes that cannot be part of a path segment name.
// So "/HOOKS/x", "/hooks /x", "/a?hooks#/x" and "/%2568ooks/x" all match,
// while "/api/webhooks" and "/git-hooks" do not. A p that still decodes
// after the bound matches too, failing closed. It is linear in len(p).
func HasHooksWord(p string) bool {
	if !mayHoldHook(p) {
		return false
	}
	decoded := p
	for round := 0; ; round++ {
		next, changed := decodeAllEscapes(decoded)
		if !changed {
			break
		}
		if round == maxDecodeRounds {
			return true
		}
		decoded = next
	}
	for i := 0; i < len(decoded); {
		if !isSegmentByte(decoded[i]) {
			i++
			continue
		}
		j := i
		for j < len(decoded) && isSegmentByte(decoded[j]) {
			j++
		}
		if j-i == len("hooks") && indexFold(decoded[i:j], "hooks", 0) == 0 {
			return true
		}
		i = j
	}
	return false
}

// RedactTokenRuns returns the request path p as the access log may write it
// when p is not already written as a hooks path (ADR 0013 §8): every run of
// 43 or more base64url characters ([A-Za-z0-9_-]), a webhook token's length
// or more, anywhere in p or in any of its percent-decoded forms, is replaced
// with "[redacted]". Runs inside a segment count, so a token sent to a near
// miss of a hook URL ("/hooks./azure/<token>", "/hook/azure<token>",
// "/hook/azure/<token>.", "/hook/azure/%22<token>%22") never reaches the log;
// runs of 42 or fewer, "/api/webhooks" and "/docs/git-hooks" are kept.
//
// p is a path net/http has already decoded once, so '%' is not a run
// character here; the request target as received goes through
// RedactTargetTokenRuns instead. p is decoded repeatedly, as HasHooksWord
// decodes it, up to maxDecodeRounds. Runs are masked at every stage, p
// included, before the next decoding: a stray '%' before a token whose first
// characters are hex digits ("%<token>", "%2<token>", "%25<token>") would
// otherwise decode as an escape, eat one or two of its characters and leave
// a run of 41 or 42 that passes. So an escape before a masked run keeps its
// '%' ("%22<token>%22" is logged as `%[redacted]"`). A p that still decodes
// after the bound is replaced whole, failing closed. A p with no long run at
// any stage is returned as it is; otherwise the last stage is returned,
// decoded with its runs replaced, as the process redactor logs a matched
// value in its decoded form (ADR 0013 §9). The caller cuts the result to its
// logged length afterwards, so a token is never cut to a shorter run that
// would pass. It is linear in len(p): at most maxDecodeRounds+1 stages, each
// one masking scan and one decoding pass.
func RedactTokenRuns(p string) string {
	return redactTokenRuns(p, isBase64URLByte)
}

// RedactTargetTokenRuns is RedactTokenRuns for the path of the request target
// as received, before net/http decodes it: stage 0 of ADR 0013 §8. At that
// stage, and only there, '%' also counts as a run character. A stray '%' that
// net/http decodes together with a token's own hex digits
// ("/x/%ab%31<rest>", "/x/<20 characters>%AD<21 characters>") would
// otherwise shorten the run below 43 at every stage, and the decoded byte
// that is logged would give the eaten digits back. Since an escape of a
// base64url character is itself three run characters, a run at any decoded
// stage is a run at least as long in the target. A run is replaced whole,
// with the escapes and the stray '%' it holds, so no '%' and no token
// character is left on either side of "[redacted]" ("%22<token>%22" is
// logged as "[redacted]", "<token>%2Fy/z" as "[redacted]/z"). The later
// stages decode and mask as RedactTokenRuns does. It is linear in len(target).
func RedactTargetTokenRuns(target string) string {
	return redactTokenRuns(target, isTargetRunByte)
}

// redactTokenRuns masks the runs of p at stage 0 with first as the run
// bytes, then decodes and masks each later stage with base64url bytes only,
// as RedactTokenRuns documents.
func redactTokenRuns(p string, first func(byte) bool) string {
	cur := p
	masked := false
	isRun := first
	for round := 0; ; round++ {
		if out, changed := maskTokenRuns(cur, isRun); changed {
			cur, masked = out, true
		}
		isRun = isBase64URLByte
		next, changed := decodeAllEscapes(cur)
		if !changed {
			break
		}
		if round == maxDecodeRounds {
			return redactedMark
		}
		cur = next
	}
	if !masked {
		return p
	}
	return cur
}

// HasTargetTokenRun reports whether the path of the request target as
// received, read as it is with no decoding, holds a run of minTokenRun or
// more base64url characters or '%' (stage 0 of ADR 0013 §8; see
// RedactTargetTokenRuns). It reads each byte of target once.
func HasTargetTokenRun(target string) bool {
	n := 0
	for i := range len(target) {
		if !isTargetRunByte(target[i]) {
			n = 0
			continue
		}
		if n++; n >= minTokenRun {
			return true
		}
	}
	return false
}

// maskTokenRuns replaces every run of minTokenRun or more bytes of d for
// which isRun reports true with "[redacted]", and reports whether it
// replaced any (ADR 0013 §8). It reads each byte of d once.
func maskTokenRuns(d string, isRun func(byte) bool) (string, bool) {
	var b strings.Builder
	changed := false
	done := 0 // d[:done] is already written to b, or kept as is when !changed.
	for i := 0; i < len(d); {
		if !isRun(d[i]) {
			i++
			continue
		}
		j := i
		for j < len(d) && isRun(d[j]) {
			j++
		}
		if j-i >= minTokenRun {
			if !changed {
				b.Grow(len(d))
				changed = true
			}
			b.WriteString(d[done:i])
			b.WriteString(redactedMark)
			done = j
		}
		i = j
	}
	if !changed {
		return d, false
	}
	b.WriteString(d[done:])
	return b.String(), true
}

// isTargetRunByte reports whether c is a run character of the request target
// as received (ADR 0013 §8): a base64url character or '%'.
func isTargetRunByte(c byte) bool {
	return c == '%' || isBase64URLByte(c)
}

// isBase64URLByte reports whether c is a base64url character: the unreserved
// URL bytes of isSegmentByte except '.' and '~'.
func isBase64URLByte(c byte) bool {
	return isSegmentByte(c) && c != '.' && c != '~'
}

// decodeEscapes decodes every valid %XX escape of s once, leaving an invalid
// one as it is, and reports whether it decoded any. An escape that decodes to
// a tail terminator (isHookTerminator) is left as it is too, so that only a
// literal terminator ends a hooks tail: "/hooks/azure/%20<tok>" is one tail.
func decodeEscapes(s string) (string, bool) {
	return decodeEscapesKeeping(s, isHookTerminator)
}

// decodeAllEscapes decodes every valid %XX escape of s once, leaving an
// invalid one as it is, and reports whether it decoded any.
func decodeAllEscapes(s string) (string, bool) {
	return decodeEscapesKeeping(s, func(byte) bool { return false })
}

// decodeEscapesKeeping decodes every valid %XX escape of s once, except one
// that decodes to a byte keep reports, and reports whether it decoded any.
func decodeEscapesKeeping(s string, keep func(byte) bool) (string, bool) {
	i := strings.IndexByte(s, '%')
	if i < 0 {
		return s, false
	}
	var b strings.Builder
	changed := false
	done := 0
	for ; i >= 0 && i+2 < len(s); i = nextPercent(s, i+1) {
		hi, okHi := unhex(s[i+1])
		lo, okLo := unhex(s[i+2])
		if !okHi || !okLo || keep(hi<<4|lo) {
			continue
		}
		if !changed {
			b.Grow(len(s))
			changed = true
		}
		b.WriteString(s[done:i])
		b.WriteByte(hi<<4 | lo)
		done = i + 3
	}
	if !changed {
		return s, false
	}
	b.WriteString(s[done:])
	return b.String(), true
}

// nextPercent returns the index of the next '%' in s at or after from, or -1.
func nextPercent(s string, from int) int {
	if from >= len(s) {
		return -1
	}
	if j := strings.IndexByte(s[from:], '%'); j >= 0 {
		return from + j
	}
	return -1
}

// unhex returns the value of the hexadecimal digit c.
func unhex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
