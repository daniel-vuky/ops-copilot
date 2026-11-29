package auth

import "strings"

// Length limits of the email grammar, in bytes.
const (
	maxEmailLen  = 254 // RFC 5321 §4.5.3.1.3 path limit less the angle brackets
	maxLocalLen  = 64  // RFC 5321 §4.5.3.1.1
	maxDomainLen = 253 // RFC 1035 §2.3.4, written without the trailing dot
	maxLabelLen  = 63  // RFC 1035 §2.3.4
)

// atext are the bytes allowed in an atom of the local part: the RFC 5322
// atext characters, with lower-case letters only since the email is folded
// first.
const atext = "abcdefghijklmnopqrstuvwxyz0123456789!#$%&'*+-/=?^_`{|}~"

// NormalizeEmail returns s folded to lower case when it is an email of this
// grammar, and false otherwise. It is the one definition of an email in this
// module (ADR 0007 §1); config uses it for ALLOWED_EMAILS and ADMIN_EMAILS.
//
//	email  = local "@" domain       ; at most 254 bytes, ASCII only
//	local  = atom *( "." atom )     ; RFC 5322 dot-atom, at most 64 bytes
//	atom   = 1*atext
//	domain = see NormalizeDomain
//
// Any non-ASCII byte is refused before folding, and only A–Z are folded, so
// U+212A KELVIN SIGN never becomes "k". Surrounding space, quoted local
// parts, display names ("A <a@example.com>") and address literals are
// refused.
func NormalizeEmail(s string) (string, bool) {
	if s == "" || len(s) > maxEmailLen || !isASCII(s) {
		return "", false
	}
	s = asciiLower(s)
	local, domain, ok := strings.Cut(s, "@")
	if !ok || !validLocal(local) {
		return "", false
	}
	// A second "@" lands in domain, which NormalizeDomain refuses.
	if _, ok := NormalizeDomain(domain); !ok {
		return "", false
	}
	return s, true
}

// NormalizeDomain returns s folded to lower case when it is a host name of
// this grammar, and false otherwise. Config uses it for ALLOWED_DOMAINS, and
// NormalizeEmail for the domain of an email.
//
//	domain = label 1*( "." label )  ; at most 253 bytes, ASCII only
//	label  = [a-z0-9] [ *61[a-z0-9-] [a-z0-9] ]
//
// The last label must not be all digits, so an IPv4 address or a numeric
// top-level domain is refused. A leading, trailing or doubled dot leaves an
// empty label and is refused. Internationalised names must be given in
// punycode.
func NormalizeDomain(s string) (string, bool) {
	if s == "" || len(s) > maxDomainLen || !isASCII(s) {
		return "", false
	}
	s = asciiLower(s)
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return "", false
	}
	for _, l := range labels {
		if !validLabel(l) {
			return "", false
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "", false
	}
	return s, true
}

// validLocal reports whether local is a dot-atom of at most 64 bytes.
func validLocal(local string) bool {
	if len(local) > maxLocalLen {
		return false
	}
	for atom := range strings.SplitSeq(local, ".") {
		if atom == "" || strings.Trim(atom, atext) != "" {
			return false
		}
	}
	return true
}

// validLabel reports whether l is 1 to 63 lower-case letters, digits and
// hyphens that starts and ends with a letter or digit.
func validLabel(l string) bool {
	if l == "" || len(l) > maxLabelLen || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	for i := 0; i < len(l); i++ {
		c := l[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// isASCII reports whether every byte of s is below 0x80.
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// asciiLower folds A–Z to a–z and leaves every other byte alone.
// strings.ToLower is not used: it maps some non-ASCII letters to ASCII ones.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
