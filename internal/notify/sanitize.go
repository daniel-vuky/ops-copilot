package notify

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// ErrSanitize is the only error Sanitize and PublicHost return. Its text is
// fixed and never quotes the input.
var ErrSanitize = errors.New("notify: sanitiser failed")

const (
	// MaxSanitizeField is the largest field Sanitize accepts, in bytes.
	MaxSanitizeField = 16 << 10
	// LinkRemoved replaces a token that holds a link not kept.
	LinkRemoved = "[link removed]"
)

// Punctuation set aside around a token before the keep test (ADR 0017
// §14). All are ASCII, so slicing at them keeps UTF-8 whole.
const (
	leadPunct  = `(<[{"'`
	trailPunct = `.,;:!?)>]}"'`
)

// linkSchemes are the schemes that make a token a link wherever they appear
// in it, matched on the token with A–Z folded (ADR 0017 §14). Each holds a
// colon.
var linkSchemes = []string{
	"http:", "https:", "mailto:", "tel:", "sms:", "callto:", "sip:", "sips:",
	"skype:", "facetime:", "ftp:", "file:", "data:", "blob:", "javascript:",
	"vbscript:", "xmpp:", "geo:", "magnet:", "news:", "webcal:", "intent:",
}

// Sanitize returns field s safe to put in a notification for publicURL
// (ADR 0017 §14). In order: NFKC; deletion of every format (Cf), variation
// selector and other default-ignorable character; the cut to maxBytes
// (cutBytes, 0 means no cut); C0 and C1 controls other than LF, U+2028 and
// U+2029 become a space, and LF too when oneLine; then every token, split
// at Unicode white space, that holds a link becomes LinkRemoved with its
// surrounding punctuation kept, unless the token without that punctuation
// is publicURL alone, with "/", or with a valid link path. The white space
// between tokens is kept as it is. The result may be longer than maxBytes
// after replacement; it is not cut again.
//
// It fails with ErrSanitize and no output when s is over MaxSanitizeField
// or not valid UTF-8, or when publicURL is not the canonical origin
// "https://host[:port]" that config produces. A panic is reported as
// ErrSanitize too, so the sanitiser fails closed.
func Sanitize(s, publicURL string, oneLine bool, maxBytes int) (out string, err error) {
	defer func() {
		if recover() != nil {
			out, err = "", ErrSanitize
		}
	}()
	if _, ok := parseOrigin(publicURL); !ok {
		return "", ErrSanitize
	}
	if len(s) > MaxSanitizeField || !utf8.ValidString(s) {
		return "", ErrSanitize
	}
	s = deleteIgnorable(norm.NFKC.String(s))
	s = cutBytes(s, maxBytes)
	s = replaceControls(s, oneLine)
	return replaceLinks(s, publicURL), nil
}

// PublicHost returns the host of the canonical origin publicURL, without
// port or brackets: "ops.example.com" for "https://ops.example.com:8443",
// "::1" for "https://[::1]". It returns ErrSanitize when publicURL is not
// canonical.
func PublicHost(publicURL string) (string, error) {
	host, ok := parseOrigin(publicURL)
	if !ok {
		return "", ErrSanitize
	}
	return host, nil
}

// cutBytes cuts s at a rune boundary to at most n bytes, ending in "..."
// when cut; the "..." counts towards n. n <= 0 means no cut. When n is
// under 4 nothing of s fits beside the dots, and the result is n dots.
func cutBytes(s string, n int) string {
	const dots = "..."
	if n <= 0 || len(s) <= n {
		return s
	}
	if n <= len(dots) {
		return dots[:n]
	}
	keep := n - len(dots)
	for keep > 0 && !utf8.RuneStart(s[keep]) {
		keep--
	}
	return s[:keep] + dots
}

// parseOrigin returns the host of publicURL when it is in the canonical
// form config gives PUBLIC_URL: "https://" then a lower-case host name of
// ASCII letters, digits, dots and hyphens that starts and ends with a
// letter or digit, or a bracketed lower-case IPv6 literal without zone;
// then an optional port from 1 to 65535 with no leading zero, never 443.
// Nothing may follow: no path, "/", query, fragment or user info.
func parseOrigin(publicURL string) (string, bool) {
	rest, ok := strings.CutPrefix(publicURL, "https://")
	if !ok || rest == "" {
		return "", false
	}
	var host, port string
	hasPort := false
	if rest[0] == '[' {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return "", false
		}
		host = rest[1:end]
		if after := rest[end+1:]; after != "" {
			if port, hasPort = strings.CutPrefix(after, ":"); !hasPort {
				return "", false
			}
		}
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() || addr.Zone() != "" || strings.ContainsAny(host, "ABCDEF") {
			return "", false
		}
	} else {
		host, port, hasPort = strings.Cut(rest, ":")
		if !validOriginHost(host) {
			return "", false
		}
	}
	if hasPort && !validOriginPort(port) {
		return "", false
	}
	return host, true
}

// validOriginHost reports whether h is a lower-case ASCII host name of
// letters, digits, dots and hyphens that starts and ends with a letter or
// digit, as config's hostnamePattern is.
func validOriginHost(h string) bool {
	if h == "" || !isLowerAlnum(h[0]) || !isLowerAlnum(h[len(h)-1]) {
		return false
	}
	for i := 0; i < len(h); i++ {
		if c := h[i]; !isLowerAlnum(c) && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

// validOriginPort reports whether p is a canonical port: 1 to 65535 in
// digits with no leading zero, and not the https default 443, which config
// drops.
func validOriginPort(p string) bool {
	if p == "" || len(p) > 5 || p[0] == '0' || p == "443" {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < '0' || p[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(p)
	return err == nil && n <= 65535
}

func isLowerAlnum(c byte) bool {
	return ('a' <= c && c <= 'z') || ('0' <= c && c <= '9')
}

// deleteIgnorable deletes every character in Cf, Variation_Selector or
// Other_Default_Ignorable_Code_Point (zero-width spaces and joiners, the
// soft hyphen, bidi controls, variation selectors, Hangul fillers).
func deleteIgnorable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return -1
		}
		return r
	}, s)
}

// replaceControls turns C0 and C1 controls other than LF, and U+2028 and
// U+2029, into a space; LF too when oneLine.
func replaceControls(s string, oneLine bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			if oneLine {
				return ' '
			}
			return r
		case unicode.IsControl(r), r == '\u2028', r == '\u2029':
			return ' '
		}
		return r
	}, s)
}

// replaceLinks is the token stage of Sanitize: it splits s into tokens at
// Unicode white space, keeps the white space as it is, and replaces each
// token that is a link and not kept for origin. It reads s once.
func replaceLinks(s, origin string) string {
	var b strings.Builder
	b.Grow(len(s))
	for s != "" {
		i := strings.IndexFunc(s, notSpace)
		if i < 0 {
			i = len(s)
		}
		b.WriteString(s[:i])
		s = s[i:]
		j := strings.IndexFunc(s, unicode.IsSpace)
		if j < 0 {
			j = len(s)
		}
		writeToken(&b, s[:j], origin)
		s = s[j:]
	}
	return b.String()
}

func notSpace(r rune) bool { return !unicode.IsSpace(r) }

// writeToken writes tok, or its punctuation around LinkRemoved when tok is
// a link that is not kept. Detection reads the whole token; the keep test
// reads it without the punctuation set aside.
func writeToken(b *strings.Builder, tok, origin string) {
	lead, core, trail := splitPunct(tok)
	if !isLink(tok) || keepLink(core, origin) {
		b.WriteString(tok)
		return
	}
	b.WriteString(lead)
	b.WriteString(LinkRemoved)
	b.WriteString(trail)
}

// splitPunct sets aside the leading and trailing punctuation of tok.
func splitPunct(tok string) (lead, core, trail string) {
	i := 0
	for i < len(tok) && strings.IndexByte(leadPunct, tok[i]) >= 0 {
		i++
	}
	j := len(tok)
	for j > i && strings.IndexByte(trailPunct, tok[j-1]) >= 0 {
		j--
	}
	return tok[:i], tok[i:j], tok[j:]
}

// keepLink reports whether core is origin alone, origin plus "/", or origin
// plus a valid link path, the scheme and host compared ignoring ASCII case.
// It compares strings and never parses a URL.
func keepLink(core, origin string) bool {
	if len(core) < len(origin) || !asciiEqualFold(core[:len(origin)], origin) {
		return false
	}
	rest := core[len(origin):]
	return rest == "" || rest == "/" || ValidLinkPath(rest)
}

// asciiEqualFold reports whether a and b are equal with A–Z folded to a–z.
// strings.EqualFold is not used: it folds non-ASCII letters (U+212A KELVIN
// SIGN to "k").
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// isLink reports whether tok contains, anywhere in it, one of the link
// forms of ADR 0017 §14: "://" or `\\`, a scheme of linkSchemes, "www"
// before a dot, a dotted name, an IPv4 literal, or "[" then hex digits and
// ":". The fifth form of the ADR, "@" followed by a dotted name, holds a
// dotted name, so the dotted-name test covers it.
func isLink(tok string) bool {
	if strings.Contains(tok, `\\`) {
		return true
	}
	// "://" and every scheme hold a colon; most tokens have none.
	if strings.IndexByte(tok, ':') >= 0 {
		lower := asciiLower(tok)
		if strings.Contains(lower, "://") {
			return true
		}
		for _, scheme := range linkSchemes {
			if strings.Contains(lower, scheme) {
				return true
			}
		}
	}
	return scanLink(tok)
}

// asciiLower folds A–Z to a–z and leaves every other byte alone.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		b[i] = lowerASCII(c)
	}
	return string(b)
}

// scanLink reads tok once and reports whether it contains "www" (any ASCII
// case) before a dot, a dotted name, an IPv4 literal or the start of an
// IPv6 literal. A dot is any of isDot.
//
// A dotted name is two or more labels of letters, marks, digits and "-"
// whose last label is 2–63 letters and marks or starts with "xn--". Read
// as text a token contains, that is a label character, a dot, then two
// letters or marks: those form a dotted name whose last label is the two
// letters, whatever follows them; "xn--" starts with two letters.
//
// An IPv4 literal is four dot-separated groups of digits; an IPv6 literal
// starts with "[" then zero or more hex digits and ":". The look-ahead
// after "[" stops at the first byte that is not a hex digit, so it reads
// each byte at most once more and the scan stays linear.
func scanLink(tok string) bool {
	var (
		prev     rune // the rune before r, or 0 at the start
		ws       int  // w or W runes just before r
		letters  = -1 // letters and marks since a dot after a label char; -1 when none
		groups   int  // digit groups in the current IPv4 chain
		chainDot bool // prev is a dot that follows a digit
	)
	for i, r := range tok {
		switch {
		case isDot(r):
			if ws >= 3 {
				return true
			}
			letters = -1
			if isLabelChar(prev) {
				letters = 0
			}
			chainDot = unicode.IsDigit(prev)
		case unicode.IsLetter(r) || unicode.IsMark(r):
			if letters >= 0 {
				if letters++; letters >= 2 {
					return true
				}
			}
		default:
			letters = -1
		}

		if r == 'w' || r == 'W' {
			ws++
		} else {
			ws = 0
		}

		if unicode.IsDigit(r) {
			switch {
			case unicode.IsDigit(prev):
			case isDot(prev) && chainDot:
				if groups++; groups >= 4 {
					return true
				}
			default:
				groups = 1
			}
		} else if !isDot(r) {
			groups = 0
		}

		if r == '[' {
			j := i + 1
			for j < len(tok) && isHex(tok[j]) {
				j++
			}
			if j < len(tok) && tok[j] == ':' {
				return true
			}
		}
		prev = r
	}
	return false
}

// isDot reports whether r is one of the dots of ADR 0017 §14.
func isDot(r rune) bool {
	switch r {
	case '.', '\u2024', '\u3002', '\ufe52', '\uff0e', '\uff61':
		return true
	}
	return false
}

// isLabelChar reports whether r may be part of a label: a letter, a mark, a
// digit or "-".
func isLabelChar(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || r == '-'
}

func isHex(c byte) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}
