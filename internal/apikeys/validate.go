package apikeys

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// The fixed reasons of an InvalidError. Each names the field.
const (
	reasonName = "a key name must be 1 to 100 characters without control, format, line separator or " +
		"paragraph separator characters"
	reasonDays = "a key must expire in 1 to 365 days"
)

// ValidKeyShape reports whether s has the shape of an API key: KeyPrefix
// followed by exactly what auth.NewToken returns, 43 base64url characters
// that decode canonically to 32 bytes (ADR 0014 decision 4). It is the one
// place the key shape lives; the /mcp middleware routes a credential by
// it. It reads no database.
func ValidKeyShape(s string) bool {
	return strings.HasPrefix(s, KeyPrefix) && auth.ValidToken(s[len(KeyPrefix):])
}

// cleanName trims name and checks it by ADR 0014 decision 8 and ADR 0012
// §2: 1 to NameMax characters of valid UTF-8 without control (Cc), format
// (Cf), line separator (Zl) or paragraph separator (Zp) characters.
func cleanName(name string) (string, error) {
	n := strings.TrimSpace(name)
	if !plainText(n, NameMax) {
		return "", &InvalidError{Field: FieldName, Reason: reasonName}
	}
	return n, nil
}

// checkDays checks an expiry in days: 1 to MaxDays. 0 is what a missing
// expires_in_days decodes to, and is refused.
func checkDays(days int) error {
	if days < 1 || days > MaxDays {
		return &InvalidError{Field: FieldExpiresInDays, Reason: reasonDays}
	}
	return nil
}

// refusedInPlainText holds the Unicode categories a key name refuses
// (ADR 0012 §2): control (Cc), format (Cf), line separator (Zl, U+2028)
// and paragraph separator (Zp, U+2029).
var refusedInPlainText = []*unicode.RangeTable{unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp}

// plainText reports whether s is valid UTF-8 of 1 to maxChars characters
// without control, format, line separator or paragraph separator
// characters.
func plainText(s string, maxChars int) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxChars {
		return false
	}
	for _, r := range s {
		if unicode.IsOneOf(refusedInPlainText, r) {
			return false
		}
	}
	return true
}
