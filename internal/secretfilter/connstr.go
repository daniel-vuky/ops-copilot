package secretfilter

import (
	"regexp"
	"strings"
)

// The connection_string kind of ADR 0012 §11: the password of
// scheme://user:password@host URLs, and the value of Password= and Pwd= in
// key-value connection strings.

// connectionStringStage runs before the secret-key rule, so a password in a
// connection string is reported as connection_string, not secret. Like the
// secret-key rule, it reads the text with the markers of earlier stages in
// it (see stage.markers), as a second pass over the output reads it: a
// password that is already a marker, or a run of them, gives no value
// (ADR 0013 §5), and a ':' inside a marker, a later stage's included, is
// not the user:password separator (see connURLSpans), so a second pass
// changes nothing, but for the two classes doc.go names.
var connectionStringStage = stage{
	kind:     "connection_string",
	literals: []string{"://", `:\/\/`, "password", "pwd"},
	fold:     true,
	find:     findConnectionStrings,
	markers:  true,
}

// connURLRE matches scheme://user:password@ and captures the user and the
// password. The "//" may be written "\/\/" (JSON text). The user may be
// empty and may hold an unencoded '@' (an email); the password runs to the
// last '@' before the end of the authority ('/', '?', '#', whitespace or a
// quote) and may hold backslash escapes other than \/. Only the password is
// replaced.
var connURLRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*:(?://|\\/\\/)` +
	`([^\s:/?#"'\\]*):((?:[^\s/?#"'\\]|\\[^\s/"'])+)@`)

// findConnectionStrings returns the passwords of URLs and of key-value
// connection strings in s, merged in order.
func findConnectionStrings(s string, _ Options) []span {
	var urls []span
	if strings.Contains(s, "://") || strings.Contains(s, `:\/\/`) {
		urls = connURLSpans(s)
	}
	return mergeSpans(urls, connectionKVSpans(s))
}

// connURLSpans returns the passwords connURLRE finds in s. A ':' inside a
// marker ([REDACTED:<kind>], a user an earlier stage took) is not the
// user:password separator: the separator is the first ':' after the
// marker, and with none the URL has no password, so
// https://[REDACTED:github_token]@h gives none. A password that is empty or
// already redacted (see redactedValue) gives none either. In a password
// that holds a marker beside other text, the text around the markers is
// replaced and the markers stay (see freeSpans), so u:[REDACTED:secret]x@h
// loses x and keeps the marker: ADR 0013 §5 exempts only a value made
// wholly of markers.
//
// A marker of a later stage (secret or high_entropy) is read here only on
// a second pass, or when the input holds one. Where that stage's text held
// a byte that ends the user or the password ('/', for one), a first pass
// reads no URL and a second pass masks the password: the first class of
// input whose second pass changes the output (see doc.go).
func connURLSpans(s string) []span {
	var out []span
	for _, loc := range connURLRE.FindAllStringSubmatchIndex(s, -1) {
		start, end := loc[4], loc[5]
		for start > 0 {
			m := start - len(markerPrefix)
			n := 0
			if m >= 0 && s[m:start] == markerPrefix {
				n = markerLen(s[m:])
			}
			if n == 0 {
				break // a ':' of the text itself
			}
			start = -1
			if k := strings.IndexByte(s[m+n:end], ':'); k >= 0 {
				start = m + n + k + 1
			}
		}
		if start >= 0 && start < end && !redactedValue(s[start:end]) {
			out = freeSpans(out, s, start, end)
		}
	}
	return out
}

// freeSpans appends to out the spans of s[start:end] that lie outside the
// markers in it, so the markers stay as they are.
func freeSpans(out []span, s string, start, end int) []span {
	from := start
	for i := start; i < end; {
		n := 0
		if s[i] == '[' {
			n = markerLen(s[i:end])
		}
		if n == 0 {
			i++
			continue
		}
		if from < i {
			out = append(out, span{from, i})
		}
		i += n
		from = i
	}
	if from < end {
		out = append(out, span{from, end})
	}
	return out
}

// connectionKVSpans returns the values of Password= and Pwd= (any case,
// blanks allowed around '=', but not "=>", which separates a key the
// secret-key rule reads, ADR 0013 §5) in key-value connection strings: the
// key must follow a ';' or its value must be followed by one, as in
// "Server=h;Password=p;". Elsewhere, password=p is left to the secret-key
// rule. A value may be quoted with " or ' (a doubled quote stands for the
// quote), with an escaped quote (\" or \', JSON text quoted inside text,
// read as an escaped quoted value of ADR 0013 §5, see valueReader.value)
// or, for ODBC, braced ({p;w}, with }} for '}'); quotes and braces are
// kept. A value that is a lone backslash, in any form, or that is already
// redacted (see redactedValue) is not taken (ADR 0013 §5). An unquoted
// value ends as in ADR 0012 §11 (see unquotedEnd).
// The walk is linear: each '=' is read once, and the scan continues after
// each Password or Pwd value.
func connectionKVSpans(s string) []span {
	var out []span
	for i := 0; i < len(s); i++ {
		if s[i] != '=' || i+1 < len(s) && s[i+1] == '>' {
			continue // "=>" is the secret-key rule's (ADR 0013 §5)
		}
		ks, ke := keyBefore(s, i, false)
		if key := s[ks:ke]; !strings.EqualFold(key, "password") && !strings.EqualFold(key, "pwd") {
			continue
		}
		vs, ve, next := connValueAt(s, skipBlanks(s, i+1))
		if v := s[vs:ve]; v != "" && v != `\` && !redactedValue(v) && (semicolonBefore(s, ks) || semicolonAfter(s, next)) {
			out = append(out, span{vs, ve})
		}
		// Continue after the value either way, so no byte is scanned twice;
		// a password=… outside a connection string is the secret-key rule's,
		// and that rule takes its whole value.
		i = max(next, i+1) - 1
	}
	return out
}

// connValueAt reads a connection-string value at s[j] and returns its range
// and the index after it (after its closing quote or brace). A quoted or
// braced value ends at its closing quote or brace, or at the end of the
// line or of the input. A value opened by an escaped quote ends as in
// quotedEnd.
//
// A quoted value runs to its closing quote across lines (ADR 0012 §11), but
// this stage takes it only to its first line end: Password and Pwd are
// secret-named, so the secret-key rule, which runs next, takes the rest of
// the value to its closing quote (see valueReader.value). When the quote
// was never closed and the quote taken as the closing one opens a value on
// a later line, that rule reads that value too (see findSecretValues);
// taking the whole value here would hide its key from it. That rule reads
// no doubled quote, so where the two readings end the value at different
// quotes, a second pass reads the value with that rule's marker in it and
// may take it whole: the second class of input whose second pass changes
// the output (see doc.go, ADR 0013 §7).
func connValueAt(s string, j int) (start, end, next int) {
	if j >= len(s) {
		return j, j, j
	}
	if s[j] == '\\' && j+1 < len(s) && (s[j+1] == '"' || s[j+1] == '\'') {
		end, next = quotedEnd(s, j+2, s[j+1], true)
		return j + 2, end, next
	}
	closing := byte(0)
	switch s[j] {
	case '"', '\'':
		closing = s[j]
	case '{':
		closing = '}'
	default:
		end = unquotedEnd(s, j)
		return j, end, end
	}
	for k := j + 1; k < len(s); k++ {
		switch c := s[k]; {
		case isLineEnd(c):
			return j + 1, k, k
		case c != closing:
		case k+1 < len(s) && s[k+1] == closing:
			k++ // a doubled closing character stands for itself
		default:
			return j + 1, k, k + 1
		}
	}
	return j + 1, len(s), len(s)
}

// semicolonBefore reports whether a ';' comes before s[ks], blanks skipped.
func semicolonBefore(s string, ks int) bool {
	for ks > 0 && (s[ks-1] == ' ' || s[ks-1] == '\t') {
		ks--
	}
	return ks > 0 && s[ks-1] == ';'
}

// semicolonAfter reports whether a ';' comes at or after s[j], blanks
// skipped.
func semicolonAfter(s string, j int) bool {
	j = skipBlanks(s, j)
	return j < len(s) && s[j] == ';'
}

// mergeSpans merges two sorted span lists into one sorted list, joining
// spans that overlap so the result never overlaps.
func mergeSpans(a, b []span) []span {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make([]span, 0, len(a)+len(b))
	for len(a) > 0 || len(b) > 0 {
		var sp span
		if len(b) == 0 || len(a) > 0 && a[0].start <= b[0].start {
			sp, a = a[0], a[1:]
		} else {
			sp, b = b[0], b[1:]
		}
		if n := len(out); n > 0 && sp.start < out[n-1].end {
			out[n-1].end = max(out[n-1].end, sp.end)
			continue
		}
		out = append(out, sp)
	}
	return out
}
