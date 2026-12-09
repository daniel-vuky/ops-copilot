package stacks

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Normalize returns name as packages of e are compared and stored (ADR
// 0016 decision 6), for file entries and hand entries alike: Packagist
// names are ASCII lower-cased; PyPI names follow PEP 503 (ASCII lower
// case, and every run of '-', '_' and '.' becomes one '-'); npm, Go and
// Other names are kept as given.
func Normalize(e Ecosystem, name string) string {
	switch e {
	case Packagist:
		return asciiLower(name)
	case PyPI:
		return pep503(name)
	}
	return name
}

// NormalizeVersion returns v as versions of e are stored (ADR 0016
// decision 6): Go and Packagist versions lose one leading 'v' before a
// digit; other versions are kept as given.
func NormalizeVersion(e Ecosystem, v string) string {
	if (e == Go || e == Packagist) && len(v) >= 2 && v[0] == 'v' && isDigit(v[1]) {
		return v[1:]
	}
	return v
}

// CheckEntry reports whether p may be stored as an entry of an uploaded
// file (ADR 0016 decision 6): its name 1 to MaxNameBytes and its version
// at most MaxVersionBytes of printable ASCII without spaces (0x21-0x7E),
// and an empty version only when guessed (decision 2). p's name and
// version are taken as already normalised; its ecosystem is not judged.
func CheckEntry(p Package) bool {
	if len(p.Name) == 0 || len(p.Name) > MaxNameBytes || !printableASCII(p.Name) {
		return false
	}
	if len(p.Version) > MaxVersionBytes || !printableASCII(p.Version) {
		return false
	}
	return p.Version != "" || p.Guessed
}

// The fixed reasons of an InvalidEntryError (ADR 0016 decision 12). They
// never quote the entry.
const (
	reasonEcosystem    = "the ecosystem must be npm, Packagist, Go, PyPI or Other"
	reasonNameRequired = "the package name is required"
	reasonVerRequired  = "the version is required"
	reasonNameASCII    = "the package name must be at most 512 bytes of printable ASCII without spaces"
	reasonVerASCII     = "the version must be at most 128 bytes of printable ASCII without spaces"
	reasonNameText     = "the package name must be at most 512 bytes of text without control or format characters"
	reasonVerText      = "the version must be at most 128 bytes of text without control or format characters"
)

// cleanHandEntry returns the hand entry of ecosystem, name and version as
// it is stored (ADR 0016 decision 12): the ecosystem spelled exactly; name
// and version trimmed, both required, then normalised and checked. It
// returns *InvalidEntryError for an entry that breaks a rule.
func cleanHandEntry(ecosystem, name, version string) (Package, error) {
	e, ok := ParseEcosystem(ecosystem)
	if !ok {
		return Package{}, &InvalidEntryError{Reason: reasonEcosystem}
	}
	name = strings.TrimSpace(name)
	version = strings.TrimSpace(version)
	if name == "" {
		return Package{}, &InvalidEntryError{Reason: reasonNameRequired}
	}
	if version == "" {
		return Package{}, &InvalidEntryError{Reason: reasonVerRequired}
	}
	name = Normalize(e, name)
	version = NormalizeVersion(e, version)

	if e == Other {
		if len(name) > MaxNameBytes || !plainText(name) {
			return Package{}, &InvalidEntryError{Reason: reasonNameText}
		}
		if len(version) > MaxVersionBytes || !plainText(version) {
			return Package{}, &InvalidEntryError{Reason: reasonVerText}
		}
		return Package{Ecosystem: e, Name: name, Version: version}, nil
	}
	if len(name) > MaxNameBytes || !printableASCII(name) {
		return Package{}, &InvalidEntryError{Reason: reasonNameASCII}
	}
	if len(version) > MaxVersionBytes || !printableASCII(version) {
		return Package{}, &InvalidEntryError{Reason: reasonVerASCII}
	}
	return Package{Ecosystem: e, Name: name, Version: version}, nil
}

// printableASCII reports whether every byte of s is in 0x21-0x7E.
func printableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// plainText reports whether s is valid UTF-8 without characters of the
// categories Cc, Cf, Zl and Zp (ADR 0016 decision 12): no control,
// format (such as U+202E), line or paragraph separator characters.
func plainText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

// asciiLower returns s with ASCII letters lower-cased; other bytes are
// kept.
func asciiLower(s string) string {
	i := strings.IndexFunc(s, func(r rune) bool { return 'A' <= r && r <= 'Z' })
	if i < 0 {
		return s
	}
	b := []byte(s)
	for j := i; j < len(b); j++ {
		if 'A' <= b[j] && b[j] <= 'Z' {
			b[j] += 'a' - 'A'
		}
	}
	return string(b)
}

// pep503 returns the PEP 503 form of a PyPI name: ASCII lower case, with
// every run of '-', '_' and '.' replaced by one '-'.
func pep503(name string) string {
	if pep503Normal(name) {
		return name
	}
	var b strings.Builder
	b.Grow(len(name))
	inRun := false
	for i := range len(name) {
		c := name[i]
		if c == '-' || c == '_' || c == '.' {
			if !inRun {
				b.WriteByte('-')
			}
			inRun = true
			continue
		}
		inRun = false
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// pep503Normal reports whether name is already in PEP 503 form, so pep503
// can return it without a copy.
func pep503Normal(name string) bool {
	for i := range len(name) {
		switch c := name[i]; {
		case 'A' <= c && c <= 'Z', c == '_', c == '.':
			return false
		case c == '-' && i > 0 && name[i-1] == '-':
			return false
		}
	}
	return true
}

func isDigit(c byte) bool {
	return '0' <= c && c <= '9'
}
