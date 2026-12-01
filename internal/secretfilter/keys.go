package secretfilter

import "strings"

// The secret-key rule of ADR 0012 §11, as amended by ADR 0013 §2–§5: the
// value of a secret-named key, in the free-text forms key=value, key: value
// and "key": "value".

// secretStage takes the values of secret-named keys in free text. A key is a
// run of letters, digits, '_', '.' and '-' before '=', ':' or "=>" (or the
// escapes %3D and %3A), with blanks, closing brackets and a closing quote
// allowed between them (see keyBefore), or a quoted or bracketed key read
// whole (see wholeKeyBefore); blanks, real or escaped, may follow the
// separator (see skipValueBlanks). The value is read as valueReader.value
// says. The stage reads the text with the markers of earlier stages in it
// (see stage.markers), as a second pass would.
// Prefilter: one of the secret segments, "key", "sessid" (phpsessid), "pin"
// or "otp", in any case ("pass" covers password, passwd, pass and
// passphrase, "auth" covers authorization, and every other name of
// ADR 0013 §2 holds one of them: secrets, tokens, apikeys, keys).
var secretStage = stage{
	kind:     "secret",
	literals: []string{"pass", "pwd", "secret", "token", "credential", "auth", "cookie", "session", "sessid", "key", "pin", "otp"},
	fold:     true,
	find:     findSecretValues,
	markers:  true,
}

// secretSegments are the key segments that make a key secret-named
// (ADR 0012 §11), compared without ASCII case. author, authors and authored
// are not among them, so they never count.
var secretSegments = []string{
	"password", "passwd", "pwd", "secret", "token", "credential", "credentials",
	"authorization", "auth", "cookie", "session",
}

// secretWords are the single-word names of ADR 0013 §2 that make a key
// secret-named in any segment, compared without ASCII case. The list is
// fixed: a word that merely ends in token or secret does not count.
var secretWords = []string{
	"cookies", "secrets", "passwords", "passphrase", "tokens", "apitoken",
	"authtoken", "accesstoken", "refreshtoken", "idtoken", "bearertoken",
	"csrftoken", "sessiontoken", "sessionid", "jsessionid", "phpsessid",
	"clientsecret", "appsecret", "webhooksecret", "dbpassword", "adminpassword",
}

// lastWords are the names of ADR 0013 §2 that make a key secret-named as
// its last segment, where "key" counts too (ADR 0012 §11), compared without
// ASCII case. So apikey_id does not count, like api_key_id, and monkey,
// hotkey, bypass or spin never do.
var lastWords = []string{
	"key", "pass", "pin", "otp", "apikey", "apikeys", "accesskey", "secretkey",
	"privatekey", "accountkey", "subscriptionkey", "licensekey", "signingkey",
	"encryptionkey", "masterkey",
}

// keysPrefixes are the segments after which a last segment "keys" makes a
// key secret-named (ADR 0013 §2): api_keys and ssh_keys count, attribute
// lists such as allKeys or stringKeys do not.
var keysPrefixes = []string{
	"api", "access", "secret", "private", "ssh", "signing", "encryption",
	"license", "subscription", "account", "master",
}

// numberWords are the last segments, besides lastWords, the "keys" rule and
// most secretWords, under which a JSON number is replaced (ADR 0013 §6).
var numberWords = []string{"password", "passwd", "pwd", "passphrase", "secret", "token"}

// numberKept are the secretWords under which a JSON number stays
// (ADR 0013 §6): a count or an id, not a credential.
var numberKept = []string{"cookies", "tokens", "sessionid", "jsessionid", "phpsessid"}

// authSchemes are the HTTP authentication schemes of ADR 0013 §4. When a
// secret value starts with one of them, followed by blanks or "%20" (or by
// "+" when the key is a URL query parameter), the scheme stays and the
// credentials after it are the value: inside a quoted value, the rest of
// that value; after an unquoted scheme, the next value after blanks on the
// same line, quoted or not ("Authorization: Token abc" takes "abc",
// Authorization: Basic "abc" takes abc). A scheme followed only by a
// marker (credentials an earlier stage took, such as bearer or basic_auth)
// stays as it is; a scheme with no credentials is itself the value and is
// replaced (password=Basic).
var authSchemes = []string{
	"basic", "bearer", "digest", "negotiate", "ntlm", "token", "apikey",
	"sharedkey", "sharedkeylite", "sharedaccesssignature", "ssws", "aws4-hmac-sha256",
}

// keyClass is what the name rule says of a key (ADR 0012 §11, ADR 0013 §2,
// §3 and §6).
type keyClass struct {
	// secret: the key is secret-named, so its value is replaced.
	secret bool
	// cookie: its last segment is cookie or cookies (Set-Cookie,
	// request.headers.cookie), whose free-text value runs on (ADR 0013 §3).
	cookie bool
	// number: a JSON number under it is replaced too (ADR 0013 §6).
	number bool
}

// or returns the class of a key that either c or d describes: the rule
// reads some keys two ways, and a key is secret-named when either reading
// says so.
func (c keyClass) or(d keyClass) keyClass {
	return keyClass{secret: c.secret || d.secret, cookie: c.cookie || d.cookie, number: c.number || d.number}
}

// nameScan applies the name rule to the segments of a key, one at a time.
type nameScan struct {
	any        bool   // a segment is a secret segment or a secret word
	prev, last string // the last two segments
}

// opaqueSegment stands for a [REDACTED:<kind>] marker in a key read whole:
// one segment that is no word of the lists, so a key an earlier stage
// masked is not secret-named by the marker's kind ([REDACTED:github_token]).
const opaqueSegment = "]"

// add takes the next segment of the key; an empty one is no segment.
func (n *nameScan) add(seg string) {
	if seg == "" {
		return
	}
	n.any = n.any || oneOf(seg, secretSegments) || oneOf(seg, secretWords)
	n.prev, n.last = n.last, seg
}

// class returns what the rule says of the segments taken so far.
func (n *nameScan) class() keyClass {
	keys := strings.EqualFold(n.last, "keys") && oneOf(n.prev, keysPrefixes)
	last := oneOf(n.last, lastWords) || keys
	return keyClass{
		secret: n.any || last,
		cookie: strings.EqualFold(n.last, "cookie") || strings.EqualFold(n.last, "cookies"),
		number: last || oneOf(n.last, numberWords) ||
			oneOf(n.last, secretWords) && !oneOf(n.last, numberKept),
	}
}

// secretName reports whether key, a free-text key (see keyName), is
// secret-named (ADR 0012 §11 and ADR 0013 §2).
func secretName(key string) bool {
	return keyName(key).secret
}

// keyName applies the name rule to a free-text key: a run of key characters
// split into segments at camelCase, '_', '-' and '.' (ADR 0012 §11). A key
// is secret-named when a segment is a secret segment or one of
// secretWords, or its last segment is one of lastWords, or is "keys" after
// one of keysPrefixes (apiKey, x-api-key, AccountKey, x-licensekey,
// ssh_keys). Segments compare without ASCII case.
func keyName(key string) keyClass {
	var n nameScan
	start := 0
	for i := 0; i <= len(key); i++ {
		sep := i < len(key) && (key[i] == '_' || key[i] == '-' || key[i] == '.')
		if i < len(key) && !sep && !camelBreak(key, i) {
			continue
		}
		n.add(key[start:i])
		start = i
		if sep {
			start = i + 1
		}
	}
	return n.class()
}

// wholeKeyName applies the name rule to a key read whole: a JSON object key
// (ADR 0013 §2 and §6), or a quoted or bracketed key in free text
// (ADR 0013 §5). It splits segments at camelCase and at every byte that is
// not an ASCII letter or digit; a percent-escape (%XX) splits as one byte
// does. Brackets, '[' and ']' or their escapes %5B and %5D, also split, and
// a segment of digits only inside brackets is dropped, so user[password],
// password[], passwords[0], api_key[0] and user%5Bpassword%5D are
// secret-named. A [REDACTED:<kind>] marker is one segment that is no word
// of the lists (see opaqueSegment) and closes every bracket open before it
// ([token=[REDACTED:secret] pin 12 keeps the segment 12, as the raw key
// [token=abc] pin 12 does), and a run of letters and digits glued
// to it, before or after with no other byte between, is part of that
// segment: a match that started or ended inside a run (a Slack webhook in
// passwordhttps://hooks.slack.com/…) leaves the rest of the run glued to
// its marker, and a second pass must not read that rest as a word the
// first pass did not read.
//
// Each run is scanned once to its end, and each marker once, so the scan
// is linear in the key.
func wholeKeyName(key string) keyClass {
	var n nameScan
	depth := 0
	glued := false // the byte before is the end of a marker
	for i := 0; i < len(key); {
		c := key[i]
		if isAlnum(c) {
			e := i + 1
			for e < len(key) && isAlnum(key[e]) {
				e++
			}
			if !glued && markerLen(key[e:]) == 0 {
				addRun(&n, key[i:e], depth > 0)
			}
			glued = false
			i = e
			continue
		}
		glued = false
		w := 1 // the bytes this separator takes
		if c == '%' && i+2 < len(key) && isHex(key[i+1]) && isHex(key[i+2]) {
			w = 3
		}
		switch m := markerLen(key[i:]); {
		case m > 0:
			// The marker may stand for closing brackets (a value that took
			// them), so the brackets open before it count as closed: a
			// second pass, which reads the marker, reads the same depth.
			n.add(opaqueSegment)
			w, glued, depth = m, true, 0
		case c == '[' || percentEscape(key, i, "5b"):
			depth++
		case c == ']' || percentEscape(key, i, "5d"):
			depth = max(depth-1, 0)
		}
		i += w
	}
	return n.class()
}

// addRun adds the segments of run, a run of letters and digits, split at
// camelCase; inside brackets, a segment of digits only is dropped.
func addRun(n *nameScan, run string, bracketed bool) {
	start := 0
	for k := 1; k <= len(run); k++ {
		if k < len(run) && !camelBreak(run, k) {
			continue
		}
		if seg := run[start:k]; !bracketed || !allDigits(seg) {
			n.add(seg)
		}
		start = k
	}
}

// percentEscape reports whether s[i:] starts with '%' and the two hex
// digits lowerHex, in any case.
func percentEscape(s string, i int, lowerHex string) bool {
	return i+3 <= len(s) && s[i] == '%' && strings.EqualFold(s[i+1:i+3], lowerHex)
}

// allDigits reports whether seg, not empty, is made of ASCII digits only.
func allDigits(seg string) bool {
	for i := 0; i < len(seg); i++ {
		if !isDigit(seg[i]) {
			return false
		}
	}
	return true
}

// oneOf reports whether seg is one of words, ignoring ASCII case.
func oneOf(seg string, words []string) bool {
	for _, w := range words {
		if len(seg) == len(w) && strings.EqualFold(seg, w) {
			return true
		}
	}
	return false
}

// camelBreak reports whether a camelCase segment starts at key[i]: an
// upper-case letter after a lower-case letter or a digit (apiKey, v2Token),
// or an upper-case letter followed by a lower-case one after another
// upper-case letter (APIKey is API and Key).
func camelBreak(key string, i int) bool {
	if i == 0 || !isUpper(key[i]) {
		return false
	}
	p := key[i-1]
	if isLower(p) || isDigit(p) {
		return true
	}
	return isUpper(p) && i+1 < len(key) && isLower(key[i+1])
}

// findSecretValues returns the values of secret-named keys in s. It walks s
// forward: at each separator it reads the key backwards (keyBefore and
// wholeKeyBefore), and when the key is secret-named it reads the value
// forwards (valueReader). Whatever the key and its value, the walk then
// continues just after the separator (ADR 0013 §5), so
// "url=https://h/?token=abc" finds token, "credentials: {password: x}"
// finds password, and a key inside a quoted value is read too: when the
// quote taken as a value's closing quote opens the next value
// (pin="password="x", or a quote never closed before a value on a later
// line), that value is replaced as well. A span that overlaps or touches
// the previous one extends it, and a span inside it adds nothing. A value
// nested in a quoted value that runs on past its closing quote runs on to
// the next closing quote of the enclosing kind when the quoted value spans
// a line end, the nested value is quoted itself or the closing quote is not
// followed by a byte that ends a value, and is cut at the closing quote
// otherwise (see mergeInto).
//
// A second pass over the output changes nothing (ADR 0013 §5): where it
// would read a value that starts with a marker on past the marker's end (a
// nested value took the blank that ended the value around it, or a bracket
// value is followed by more text), the span runs on to that end (see
// valueReader.settle). An unquoted value nested in a cookie value ends
// where the cookie value ends, so a cookie line keeps the text after its
// backslash.
//
// The walk stays linear: each separator is visited once, each backward key
// scan stops at the previous non-key byte (see wholeKeyBefore for keys read
// whole), and every end a value can reach (an unquoted end, a cookie end, a
// line end, a matching bracket) is computed once per run or line and then
// looked up (ADR 0013 §5), however many keys share it. A quoted value is
// scanned to its closing quote. Its opening quote follows a separator or a
// blank, never a backslash, so it is no escaped quote inside an earlier
// value of the same kind of quote, and the scans of two such values never
// overlap; a value opened by an escaped quote ends at the next escaped
// quote of its kind, so the same holds for those.
func findSecretValues(s string, _ Options) []span {
	var out spanList
	r := newValueReader(s)
	for i := 0; i < len(s); {
		end := separatorEnd(s, i)
		if end < 0 {
			i++
			continue
		}
		ks, ke := keyBefore(s, i, true)
		c := keyName(s[ks:ke])
		query := isQueryKey(s, ks)
		if ws, we, ok := wholeKeyBefore(s, i); ok {
			c = c.or(wholeKeyName(s[ws:we]))
			query = query || isQueryKey(s, ws)
		}
		if c.secret {
			if v := r.secretValue(skipValueBlanks(s, end), query, c.cookie); v.ok {
				mergeInto(&out, v, r)
			}
		}
		i = end
	}
	return out.spans
}

// spanList holds the spans findSecretValues found, sorted and apart, and
// how a second pass reads past the last one (see valueSpan).
type spanList struct {
	spans        []span
	open, cookie bool
	quote        quoting // the opening quote of the last value, when quoted
	// lines says the last span holds a line end: its quoted value spans
	// lines, or a value nested in it ran on across one.
	lines bool
}

// mergeInto adds the span of v to l, merging it into the last span when it
// starts inside it or right at its end.
func mergeInto(l *spanList, v valueSpan, r *valueReader) {
	n := len(l.spans)
	if n == 0 || v.start > l.spans[n-1].end {
		// A new value. A second pass reads its marker as the start of the
		// same value, so an unquoted one runs on to where that pass ends it.
		if v.open {
			v.end = r.settle(v.end, v.cookie)
		}
		l.spans = append(l.spans, v.span)
		l.open, l.cookie, l.quote = v.open, v.cookie, v.quote
		l.lines = !v.open && holdsLineEnd(r.s[v.start:v.end])
		return
	}
	last := &l.spans[n-1]
	switch {
	case !l.open && l.quote.esc && v.end == last.end+1 && r.s[last.end] == '\\':
		// A value nested in a value opened by an escaped quote runs one
		// byte past it, onto the backslash that ends it (of the escaped
		// closing quote, or before a line end): the nested value holds
		// nothing past that backslash, so it is cut there whatever follows
		// (ADR 0013 §5), and the \" stays.
		return
	case !l.open && v.end > last.end && (l.lines || v.quote.q != 0 || !endsLikeAValue(r.s, last.end)):
		// A value inside a quoted value that runs on past its closing
		// quote, when the quoted value spans a line end (a quote never
		// closed, then a quote on a later line taken as the closing one),
		// the value is quoted itself, or the closing quote does not end
		// like a value (it may open a string of the nested value:
		// Cookie: a="b", ["x"]): the span runs on from the value's end to
		// the next closing quote of the enclosing kind, or the end of the
		// text, where a second pass, which reads the marker as the start
		// of the enclosing value, ends that value (ADR 0013 §5). The span
		// then ends at such a quote again, and each scan starts past the
		// end of the one before, so the scans stay linear. A value whose
		// opening quote is that closing quote starts after the span
		// (pin="password="x") and is a span of its own.
		e, _ := quotedEnd(r.s, v.end, l.quote.q, l.quote.esc)
		l.lines = l.lines || holdsLineEnd(r.s[last.end:e])
		v.end = e
	case !l.open && v.end > last.end:
		// An unquoted value (plain, cookie or bracket) inside a quoted
		// value that opens and closes on one line, and whose closing quote
		// ends like a value, ends at that quote (ADR 0013 §5), so the text
		// after it, the backslash of an escaped one included, stays: a
		// second pass reads the marker and the quote as the whole
		// enclosing value.
		return
	case l.cookie && v.open && v.start < last.end:
		// An unquoted value inside a cookie value ends with it, at its
		// backslash (ADR 0013 §3).
		v.end = min(v.end, last.end)
	}
	if v.end <= last.end {
		// A value inside the last one: its marker covers it already.
		return
	}
	// A value that goes on past the last one, or starts right at its end:
	// one marker covers both, and a second pass reads it as the start of
	// the last value, so an unquoted last value runs on to where that pass
	// ends it.
	last.end = v.end
	if l.open {
		last.end = r.settle(v.end, l.cookie)
	}
}

// valueSpan is the span of a secret value, and how a second pass reads on
// after it: open says the span ends an unquoted value (a second pass reads
// a marker there as the start of an unquoted value), cookie that it is a
// cookie value (ADR 0013 §3), quote how a quoted value opened.
type valueSpan struct {
	span
	ok, open, cookie bool
	quote            quoting
}

// quoting is how a value opens: q is its quote, a double or a single
// quote (0 when the value is unquoted), and esc says the quote is escaped
// (a backslash before it, ADR 0013 §5).
type quoting struct {
	q   byte
	esc bool
}

// isQueryKey reports whether the key at s[ks] follows '?' or '&', as a URL
// query parameter does.
func isQueryKey(s string, ks int) bool {
	return ks > 0 && (s[ks-1] == '?' || s[ks-1] == '&')
}

// endCache caches the result of a scan for the first stop byte at or after
// a position: every position in [from, end] has the same answer, end. So
// keys that share one value (a=b=c=…, a cookie line) do not rescan it. A
// cache with from > end is empty, as newValueReader makes it.
type endCache struct {
	stop      func(c byte) bool
	from, end int
}

// at returns the index of the first stop byte at or after s[j], or len(s).
func (c *endCache) at(s string, j int) int {
	if j < c.from || j > c.end {
		e := j
		for e < len(s) && !c.stop(s[e]) {
			e++
		}
		c.from, c.end = j, e
	}
	return c.end
}

// isUnquotedEnd reports whether c ends an unquoted value (ADR 0012 §11):
// whitespace, ',', ';', '&' or a quote.
func isUnquotedEnd(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\f', '\r', ',', ';', '&', '"', '\'':
		return true
	}
	return false
}

// isLineEnd reports whether c ends a line.
func isLineEnd(c byte) bool { return c == '\r' || c == '\n' }

// endsLikeAValue reports whether the closing quote of a quoted value that
// ends at s[end] (an escaped quote, \" or \', when s[end] is a backslash
// before a quote; otherwise a bare quote) is followed by a blank, a line
// end, the end of s or one of ',', ';', '&', ')', ']' and '}', as the
// closing quote of a value is (ADR 0013 §5).
func endsLikeAValue(s string, end int) bool {
	a := end + 1
	if s[end] == '\\' && a < len(s) && (s[a] == '"' || s[a] == '\'') {
		a++
	}
	if a >= len(s) {
		return true
	}
	switch s[a] {
	case ' ', '\t', '\n', '\f', '\r', ',', ';', '&', ')', ']', '}':
		return true
	}
	return false
}

// holdsLineEnd reports whether v holds a line end.
func holdsLineEnd(v string) bool { return strings.ContainsAny(v, "\r\n") }

// isCookieEnd reports whether c ends an unquoted cookie value
// (ADR 0013 §3): '\r', '\n' or a backslash, which a cookie value cannot
// hold (RFC 6265), so the escapes \r\n and \" of JSON text end it.
func isCookieEnd(c byte) bool { return c == '\r' || c == '\n' || c == '\\' }

// separatorEnd returns the index after the key separator at s[i] ('=',
// ':', "=>" (ADR 0013 §5) or the percent-escapes %3D and %3A), or -1 when
// there is none.
func separatorEnd(s string, i int) int {
	switch c := s[i]; {
	case c == '=' && i+1 < len(s) && s[i+1] == '>':
		return i + 2
	case c == '=' || c == ':':
		return i + 1
	case c == '%' && i+2 < len(s) && s[i+1] == '3' &&
		(s[i+2] == 'D' || s[i+2] == 'd' || s[i+2] == 'A' || s[i+2] == 'a'):
		return i + 3
	}
	return -1
}

// keyBefore returns the key that ends before the separator at s[i]: what
// keyEndBefore skips is skipped backwards (closing brackets only when
// brackets is set: the secret-key rule reads bracketed keys, while a
// connection string has none), then the run of key characters is the key.
// Its leading characters that are not letters or digits are dropped
// (--password), and so is an escape it starts with: the n, r or t of \n,
// \r or \t, the u and four hex digits of a \u escape, or the hex digits of
// a percent-escape (%22password, %3Apassword), as found in JSON text and
// URLs quoted inside text. An empty range means no key.
//
// Each backward scan stops at the previous separator (no key character,
// bracket, blank or quote is one; the hex digits of %3D and %3A are the
// only bytes of a separator it can read), so the walk of findSecretValues
// stays linear in s.
func keyBefore(s string, i int, brackets bool) (start, end int) {
	j := keyEndBefore(s, i, brackets)
	end, start = j, j
	for start > 0 && isKeyChar(s[start-1]) {
		start--
	}
	switch {
	case start > 0 && s[start-1] == '\\' && start+5 <= end && s[start] == 'u' && isHex4(s[start+1:start+5]):
		start += 5
	case start > 0 && s[start-1] == '\\' && start < end && (s[start] == 'n' || s[start] == 'r' || s[start] == 't'):
		start++
	case start > 0 && s[start-1] == '%' && start+2 <= end && isHex(s[start]) && isHex(s[start+1]):
		start += 2
	}
	for start < end && !isAlnum(s[start]) {
		start++
	}
	return start, end
}

// keyEndBefore returns where the plain key before the separator at s[i]
// ends. Skipped backwards, in any order (ADR 0013 §5):
//   - blanks;
//   - closing brackets, ] or %5D, but not the ']' that ends a marker, so
//     [REDACTED:secret]=x has no key;
//   - a bracket of digits and blanks only, or an empty one ([0], [], [ ]),
//     plain or percent-encoded;
//   - one closing quote: ", ', \", \', %22, %27, or a \u escape of " or '.
//
// So the key is the last run inside the brackets of a bracketed key, which
// reads a key whose brackets hold a separator ($cfg['db:password'],
// user%5Bdb%3Apassword%5D: password) or another bracket (x[a[password]]),
// keys that wholeKeyBefore does not read.
func keyEndBefore(s string, i int, brackets bool) int {
	j, quoted := i, false
	for {
		switch n := closingQuoteLen(s, j); {
		case j > 0 && (s[j-1] == ' ' || s[j-1] == '\t'):
			j--
		case brackets && j > 0 && s[j-1] == ']' && !markerEndsAt(s, j):
			j = digitBracketBefore(s, j-1)
		case brackets && j >= 3 && percentEscape(s, j-3, "5d"):
			j = digitBracketBefore(s, j-3)
		case !quoted && n > 0:
			j -= n
			quoted = true
		default:
			return j
		}
	}
}

// digitBracketBefore returns where the bracket that closes at s[j] opens,
// '[' or %5B, when it holds only digits and blanks (or nothing), and j
// otherwise.
func digitBracketBefore(s string, j int) int {
	k := j
	for k > 0 && (isDigit(s[k-1]) || s[k-1] == ' ' || s[k-1] == '\t') {
		k--
	}
	switch {
	case k > 0 && s[k-1] == '[':
		return k - 1
	case k >= 3 && percentEscape(s, k-3, "5b"):
		return k - 3
	}
	return j
}

// closingQuoteLen returns the length of the closing quote that ends at
// s[j-1] (", ', \", \', %22, %27, or a \u escape of " or '), or 0.
func closingQuoteLen(s string, j int) int {
	switch {
	case j > 0 && (s[j-1] == '"' || s[j-1] == '\''):
		if j > 1 && s[j-2] == '\\' {
			return 2
		}
		return 1
	case j >= 3 && s[j-3] == '%' && s[j-2] == '2' && (s[j-1] == '2' || s[j-1] == '7'):
		return 3
	case j >= 6 && s[j-6] == '\\' && s[j-5] == 'u' && s[j-4:j-1] == "002" && (s[j-1] == '2' || s[j-1] == '7'):
		return 6
	}
	return 0
}

// markerEndsAt reports whether a [REDACTED:<kind>] marker ends at s[j-1].
func markerEndsAt(s string, j int) bool {
	k := j - 1 // the ']'
	for k > 0 && (isLower(s[k-1]) || s[k-1] == '_') {
		k--
	}
	m := k - len(markerPrefix)
	return m >= 0 && s[m:k] == markerPrefix && markerLen(s[m:]) == j-m
}

// wholeKeyBefore returns the key, read whole, that ends before the
// separator at s[i], blanks skipped (ADR 0013 §5), and reports whether
// there is one:
//   - A quoted key: the text between a closing quote (", ', \" or \') and
//     the same quote before it ('DB Password', {\"password hint\":…}).
//     The text holds no line end, '=', ':', '%' or backslash.
//   - A bracketed key: a run of key characters, possibly empty, followed by
//     one or more brackets, [ and ] or their escapes %5B and %5D, whose
//     text holds no bracket, line end, '=', ':', %3D or %3A
//     (user[password], [password], $cfg['password'], api_key%5B0%5D), so
//     a [REDACTED:<kind>] marker is no bracket. When an earlier bracket
//     does not read so, the key starts at the first bracket that does.
//
// findSecretValues reads such a key with wholeKeyName as well as the run
// of key characters keyBefore gives (for a bracketed key, the last run
// inside its brackets); either reading may make it secret-named. A key
// whose text does not read so (a separator in its brackets, nested
// brackets) is read by keyBefore alone: user[db:password] by password.
//
// A key's text holds no key separator, so no value starts inside it, and
// what the secret stage replaces around it leaves a second pass the same
// key to read. Another stage may replace a part of it (an entropy run):
// the marker's ':' or ']' then makes a second pass read no key there, and
// a first pass that read a secret-named key there replaced its value
// already.
//
// The scans stay linear in s. A quoted key's scan stops at the first quote
// of its kind, so the scans of two closing quotes of one kind never
// overlap. A bracketed key's scan stops at a closing bracket that is not
// its own, and a separator right after a closing bracket cannot lie inside
// the brackets of another key, so the scans of two separators never
// overlap either.
func wholeKeyBefore(s string, i int) (start, end int, ok bool) {
	j := i
	for j > 0 && (s[j-1] == ' ' || s[j-1] == '\t') {
		j--
	}
	switch {
	case j > 0 && (s[j-1] == '"' || s[j-1] == '\''):
		return quotedKeyBefore(s, j)
	case j > 0 && s[j-1] == ']' || j >= 3 && percentEscape(s, j-3, "5d"):
		return bracketKeyBefore(s, j)
	}
	return 0, 0, false
}

// quotedKeyBefore returns the text of the quoted key whose closing quote
// ends at s[j-1]: an escaped quote when a backslash comes before it, the
// opening quote then being the same escaped quote.
func quotedKeyBefore(s string, j int) (start, end int, ok bool) {
	q := s[j-1]
	end = j - 1
	escaped := end > 0 && s[end-1] == '\\'
	if escaped {
		end--
	}
	for k := end - 1; k >= 0; k-- {
		switch c := s[k]; {
		case c == q && (!escaped || k > 0 && s[k-1] == '\\'):
			return k + 1, end, true
		case isLineEnd(c) || c == '=' || c == ':' || c == '%' || c == '\\':
			return 0, 0, false
		}
	}
	return 0, 0, false
}

// bracketKeyBefore returns the bracketed key whose last closing bracket
// ends at s[j-1] (see wholeKeyBefore).
func bracketKeyBefore(s string, j int) (start, end int, ok bool) {
	end = j
	for {
		k := j - 1 // the closing bracket
		if s[k] != ']' {
			if j < 3 || !percentEscape(s, j-3, "5d") {
				break
			}
			k = j - 3
		}
		k = openingBracket(s, k)
		if k < 0 {
			if j == end {
				return 0, 0, false
			}
			return j, end, true // the brackets after this one read
		}
		j = k
		if j == 0 {
			return j, end, true
		}
	}
	for j > 0 && isKeyChar(s[j-1]) {
		j--
	}
	return j, end, true
}

// openingBracket returns where the bracket that the closing bracket at s[k]
// closes opens, '[' or %5B, or -1 when a closing bracket, a line end, a key
// separator ('=', ':', %3D or %3A) or the start of s comes first.
func openingBracket(s string, k int) int {
	for k > 0 {
		switch c := s[k-1]; {
		case c == '[':
			return k - 1
		case k >= 3 && percentEscape(s, k-3, "5b"):
			return k - 3
		case c == ']' || isLineEnd(c) || c == '=' || c == ':' ||
			k >= 3 && (percentEscape(s, k-3, "5d") || percentEscape(s, k-3, "3d") || percentEscape(s, k-3, "3a")):
			return -1
		}
		k--
	}
	return -1
}

// valueReader reads secret values in one text, with the caches that keep
// the walk of findSecretValues linear (ADR 0013 §5).
type valueReader struct {
	s                     string
	unquoted, cookie, eol endCache
	brackets              bracketEnds
	// The caches of settle, apart so that its queries, which only go
	// forward, do not evict the ones of value.
	settleUnquoted, settleCookie, closers endCache
	// The caches of a redacted bracket value read on (see value). Such a
	// value holds no secret key, so their queries only go forward too.
	redactedUnquoted, redactedClosers endCache
}

func newValueReader(s string) *valueReader {
	return &valueReader{
		s:              s,
		unquoted:       endCache{stop: isUnquotedEnd, from: 1},
		cookie:         endCache{stop: isCookieEnd, from: 1},
		eol:            endCache{stop: isLineEnd, from: 1},
		settleUnquoted: endCache{stop: isUnquotedEnd, from: 1},
		settleCookie:   endCache{stop: isCookieEnd, from: 1},
		closers:        endCache{stop: isNotClosing, from: 1},

		redactedUnquoted: endCache{stop: isUnquotedEnd, from: 1},
		redactedClosers:  endCache{stop: isNotClosing, from: 1},
	}
}

// settle returns where a span of an unquoted value that ends at e must end
// so that a second pass over the output changes nothing (ADR 0013 §5). That
// pass reads the marker as the start of the value and goes on to the end of
// an unquoted value (of a cookie value when cookie is set); the span runs
// to that end, unless only closing brackets come before it (see
// redactedValue), as after a bracket value inside another ({password: {a}}).
func (r *valueReader) settle(e int, cookie bool) int {
	c := &r.settleUnquoted
	if cookie {
		c = &r.settleCookie
	}
	return readOn(r.s, e, c, &r.closers)
}

// readOn returns where a value that ends at e ends once read on to the end
// of an unquoted value (ends gives that end): that end, unless only closing
// brackets come before it (closers gives the first other byte), then e.
func readOn(s string, e int, ends, closers *endCache) int {
	stop := ends.at(s, e)
	if closers.at(s, e) >= stop {
		return e
	}
	return stop
}

// isNotClosing reports whether c is not a closing bracket.
func isNotClosing(c byte) bool { return c != '}' && c != ']' }

// secretValue reads the value of a secret-named key at s[j] and returns its
// span, if any. cookie says the key names a cookie header (ADR 0013 §3);
// query says the key is a URL query parameter, where '+' also follows a
// scheme.
//
// A value that gives no value (see noValue) gives no span. A value that
// starts with an authentication scheme gives the credentials after it, as
// authSchemes says (ADR 0013 §4).
func (r *valueReader) secretValue(j int, query, cookie bool) valueSpan {
	vs, ve, qt := r.value(j, cookie)
	val, quoted := r.s[vs:ve], qt.q != 0
	if noValue(val, quoted) {
		return valueSpan{}
	}
	whole := valueSpan{span: span{vs, ve}, ok: true, open: !quoted, cookie: cookie && !quoted, quote: qt}
	off, scheme := schemePrefix(val, query)
	switch {
	case !scheme:
		return whole
	case off < len(val):
		// The credentials are the rest of the value, quoted or not.
		if redactedValue(val[off:]) {
			return valueSpan{}
		}
		whole.start += off
		return whole
	case !quoted:
		// An unquoted scheme: the credentials are the next value after
		// blanks on the same line.
		if k := skipBlanks(r.s, ve); k > ve {
			cs, ce, cq := r.value(k, false)
			if c := r.s[cs:ce]; redactedValue(c) {
				return valueSpan{}
			} else if !noValue(c, cq.q != 0) {
				return valueSpan{span: span{cs, ce}, ok: true, open: cq.q == 0, quote: cq}
			}
		}
	}
	// A scheme with no credentials is itself the value.
	return whole
}

// noValue reports whether the value v gives no value (ADR 0013 §5): it is
// empty, it is already redacted (see redactedValue), or it is a lone
// backslash and unquoted (an escape cut off by the end of the text).
func noValue(v string, quoted bool) bool {
	return v == "" || redactedValue(v) || !quoted && v == `\`
}

// schemePrefix reports whether v starts with an authentication scheme that
// is all of v or is followed by one or more blanks or "%20" (or "+", which
// stands for a space only in a URL query, so only when query is set), and
// returns the offset after them. Outside a query, "token+abc" is one value.
func schemePrefix(v string, query bool) (off int, ok bool) {
	for _, sch := range authSchemes {
		if len(v) < len(sch) || !strings.EqualFold(v[:len(sch)], sch) {
			continue
		}
		off = len(sch)
		for off < len(v) {
			if v[off] == ' ' || v[off] == '\t' || query && v[off] == '+' {
				off++
			} else if off+3 <= len(v) && v[off] == '%' && v[off+1] == '2' && v[off+2] == '0' {
				off += 3
			} else {
				break
			}
		}
		if off == len(v) || off > len(sch) {
			return off, true
		}
	}
	return 0, false
}

// value reads a value in free text at s[j] (ADR 0012 §11, ADR 0013 §3 and
// §5) and returns its range [start, end) and how it opened (its quote, if
// any).
//
//   - A value opened by " or ' ends at the same quote, across lines
//     (ADR 0012 §11), and a backslash escapes the character after it, so
//     "a\"b" is a\"b. With no closing quote it runs to the end of the input.
//   - A value opened by an escaped quote (\" or \', JSON text quoted inside
//     text) ends at the same escaped quote, at a bare quote (the end of the
//     enclosing string) or at the end of the line (ADR 0013 §5); an escape
//     inside it is written \\ followed by the escaped character, so
//     \"a\\\"b\" is a\\\"b.
//   - When cookie is set, an unquoted value ends at '\r', '\n', a backslash
//     or the end of the input; ';', ',' and blanks do not end it.
//   - An unquoted value that starts with '{' or '[' (other than a marker)
//     runs to the bracket that matches that first one on the same line, or
//     to the end of the line (see bracketEnds), so [{"a":"b c"}] and
//     {{ a }} are one value each. It then goes on to the end of an unquoted
//     value ([k2]9xZ&n=1 up to '&'): here when it is already redacted, and
//     through settle otherwise. Closing brackets that are all that comes
//     before that end stay after the value, so in {password: {a}} the last
//     '}' closes the outer object (see readOn).
//   - Otherwise an unquoted value ends at whitespace, ',', ';', '&', a quote
//     or the end of the input.
func (r *valueReader) value(j int, cookie bool) (start, end int, qt quoting) {
	s := r.s
	if j >= len(s) {
		return j, j, quoting{}
	}
	switch c := s[j]; {
	case c == '"' || c == '\'':
		end, _ = quotedEnd(s, j+1, c, false)
		return j + 1, end, quoting{q: c}
	case c == '\\' && j+1 < len(s) && (s[j+1] == '"' || s[j+1] == '\''):
		end, _ = quotedEnd(s, j+2, s[j+1], true)
		return j + 2, end, quoting{q: s[j+1], esc: true}
	case cookie:
		end = r.cookie.at(s, j)
	case (c == '{' || c == '[') && markerLen(s[j:]) == 0:
		end = r.bracketEnd(j)
		if redactedValue(s[j:end]) {
			// The value goes on to the end of an unquoted value; text other
			// than closing brackets there makes it not redacted
			// ([[REDACTED:jwt]]x). For other bracket values, settle reads
			// on when the span is added.
			end = readOn(s, end, &r.redactedUnquoted, &r.redactedClosers)
		}
	default:
		end = r.unquoted.at(s, j)
	}
	return j, end, quoting{}
}

// bracketEnd returns the end of the bracket value opened at s[p]: the
// index after its matching bracket, or the end of the line.
func (r *valueReader) bracketEnd(p int) int {
	b := &r.brackets
	if p < b.start || p >= b.end {
		b.fill(r.s, p, r.eol.at(r.s, p))
	}
	if e, ok := b.lookup(p); ok {
		return e
	}
	return b.end
}

// bracketEnds holds the ends of the brackets of one line part [start, end),
// from one stack pass over it (ADR 0013 §5): for each '{' or '[' outside a
// string, the index after its matching '}' or ']', or the end of the line
// when it has none. A string is "…" or '…' with backslash escapes, or
// \"…\" and \'…\' as an escaped quoted value reads them (quotedEnd), cut at
// the end of the line: a bracket value ends there (ADR 0013 §7). The
// pass starts at the first bracket value of the line, outside any string,
// and reads strings only inside brackets, so every bracket it reaches
// outside a string ends as a scan from that bracket alone would end it. A
// bracket the pass saw inside a string runs to the end of the line, which
// covers whatever a scan from it would cover (it fails safe).
type bracketEnds struct {
	start, end int
	opens      []int32 // bracket positions, ascending
	ends       []int32 // ends[i] is the end of the bracket at opens[i]
	stack      []int32 // scratch: indexes into opens of unclosed brackets
}

// fill runs the stack pass over s[start:end], end being a line end.
func (b *bracketEnds) fill(s string, start, end int) {
	b.start, b.end = start, end
	n := strings.Count(s[start:end], "{") + strings.Count(s[start:end], "[")
	if cap(b.opens) < n {
		b.opens, b.ends, b.stack = make([]int32, 0, n), make([]int32, 0, n), make([]int32, 0, n)
	}
	b.opens, b.ends, b.stack = b.opens[:0], b.ends[:0], b.stack[:0]
	for i := start; i < end; {
		c := s[i]
		switch {
		case c == '{' || c == '[':
			b.stack = append(b.stack, pos32(len(b.opens)))
			b.opens = append(b.opens, pos32(i))
			b.ends = append(b.ends, pos32(end))
		case len(b.stack) == 0:
		case c == '}' || c == ']':
			if top := b.stack[len(b.stack)-1]; s[b.opens[top]] == opening(c) {
				b.ends[top] = pos32(i + 1)
				b.stack = b.stack[:len(b.stack)-1]
			}
		case c == '"' || c == '\'':
			_, i = quotedEnd(s[:end], i+1, c, false)
			continue
		case c == '\\' && i+1 < end && (s[i+1] == '"' || s[i+1] == '\''):
			_, i = quotedEnd(s[:end], i+2, s[i+1], true)
			continue
		}
		i++
	}
}

// lookup returns the end of the bracket at p, when the pass reached it
// outside a string.
func (b *bracketEnds) lookup(p int) (int, bool) {
	lo, hi := 0, len(b.opens)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if int(b.opens[m]) < p {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo < len(b.opens) && int(b.opens[lo]) == p {
		return int(b.ends[lo]), true
	}
	return 0, false
}

// pos32 narrows an index of the text the secret stage reads, so the pass
// keeps half the memory. That text is the input (at most MaxInput, 4 MiB)
// with the markers of earlier stages in it; each marker stands for at least
// one byte of input and is at most 30 bytes long
// ([REDACTED:azure_client_secret]), so the text is under 30 × MaxInput
// (120 MiB), far below 2^31.
func pos32(i int) int32 {
	return int32(i) //nolint:gosec // G115: i < 30 × MaxInput, far below 2^31
}

// opening returns the opening bracket of the closing bracket c.
func opening(c byte) byte {
	if c == '}' {
		return '{'
	}
	return '['
}

// resumeAt returns where a search goes on after a value s[vs:ve] that ends
// before next: at next, or, when the value holds a line end (a quoted value
// that ran across lines, ADR 0012 §11), at its first line end. The quote
// taken as the closing one may open a value on a later line when the first
// quote was never closed; the search then reads that value too (it fails
// safe). The rest of the value is read again, but values of one kind of
// quote never overlap (a later opening quote closes an earlier value), so
// the search stays linear. The azure_key stage uses it (findAzureKeys).
func resumeAt(s string, vs, ve, next int) int {
	if k := strings.IndexAny(s[vs:ve], "\r\n"); k >= 0 {
		return vs + k
	}
	return next
}

// quotedEnd scans a quoted value from s[i], just after its opening quote q,
// and returns where the value ends and the index after its closing quote.
// A backslash escapes the byte after it. A value opened by a bare quote
// ends at its closing quote, across lines (ADR 0012 §11), or at the end of
// s. escaped says the opening quote was escaped (\q, ADR 0013 §5): the text
// is then read as escapes of an enclosing string first (\\ is '\', \q is
// q), and the value ends at the first q so read that is not escaped in
// turn, at a bare q or at the end of the line. Each byte is read once.
func quotedEnd(s string, i int, q byte, escaped bool) (end, next int) {
	inEscape := false
	for i < len(s) {
		c, w := s[i], 1
		if escaped {
			if c == q || isLineEnd(c) {
				return i, i
			}
			if c == '\\' && i+1 < len(s) {
				if isLineEnd(s[i+1]) {
					return i, i
				}
				c, w = s[i+1], 2
			}
		}
		switch {
		case inEscape:
			inEscape = false
		case c == '\\':
			inEscape = true
		case c == q:
			return i, i + w
		}
		i += w
	}
	return len(s), len(s)
}

// unquotedEnd returns the end of the unquoted value at s[j]: the first
// whitespace, ',', ';', '&' or quote, or the end of s.
func unquotedEnd(s string, j int) int {
	for j < len(s) && !isUnquotedEnd(s[j]) {
		j++
	}
	return j
}

// skipValueBlanks returns where the value after a key separator at s[j]
// starts: past spaces and tabs, as skipBlanks, and past the escaped blanks
// of JSON text (\t, \u0009, \u0020), so that "Cookie:\tsid=…" in a JSON
// string starts its value at sid.
func skipValueBlanks(s string, j int) int {
	for j < len(s) {
		switch {
		case s[j] == ' ' || s[j] == '\t':
			j++
		case s[j] != '\\' || j+1 >= len(s):
			return j
		case s[j+1] == 't':
			j += 2
		case strings.HasPrefix(s[j+1:], "u0009") || strings.HasPrefix(s[j+1:], "u0020"):
			j += 6
		default:
			return j
		}
	}
	return j
}

// skipBlanks returns the index of the first byte at or after j that is not
// a space or a tab.
func skipBlanks(s string, j int) int {
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	return j
}

// markerPrefix starts every replacement marker, [REDACTED:<kind>].
const markerPrefix = "[REDACTED:"

// markerLen returns the length of the replacement marker,
// [REDACTED:<kind>], that v starts with, or 0 when it starts with none.
func markerLen(v string) int {
	if !strings.HasPrefix(v, markerPrefix) {
		return 0
	}
	for i := len(markerPrefix); i < len(v); i++ {
		switch c := v[i]; {
		case c == ']' && i > len(markerPrefix):
			return i + 1
		case c != '_' && !isLower(c):
			return 0
		}
	}
	return 0
}

// redactedValue reports whether the value v is already redacted
// (ADR 0013 §5): a run of markers, with at most one '{' or '[' before it
// and only closing brackets after it, as an earlier stage leaves an ODBC
// braced value (Pwd={…} becomes Pwd={[REDACTED:connection_string]}) and as
// a bracket value inside another reads on a second pass
// ({password: [REDACTED:secret]}). The text around the markers is then
// only brackets, so a second pass changes nothing.
func redactedValue(v string) bool {
	if v != "" && (v[0] == '{' || v[0] == '[') && markerLen(v) == 0 {
		v = v[1:]
	}
	n := 0
	for {
		m := markerLen(v[n:])
		if m == 0 {
			break
		}
		n += m
	}
	if n == 0 {
		return false
	}
	for i := n; i < len(v); i++ {
		if isNotClosing(v[i]) {
			return false
		}
	}
	return true
}

func isKeyChar(c byte) bool { return isAlnum(c) || c == '_' || c == '.' || c == '-' }
func isAlnum(c byte) bool   { return isLower(c) || isUpper(c) || isDigit(c) }
func isLower(c byte) bool   { return 'a' <= c && c <= 'z' }
func isUpper(c byte) bool   { return 'A' <= c && c <= 'Z' }
func isDigit(c byte) bool   { return '0' <= c && c <= '9' }
func isHex(c byte) bool     { return isDigit(c) || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }

func isHex4(s string) bool {
	return len(s) == 4 && isHex(s[0]) && isHex(s[1]) && isHex(s[2]) && isHex(s[3])
}
