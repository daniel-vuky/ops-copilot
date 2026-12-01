package projects

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// Bounds of ADR 0012 §2.
const (
	// MaxNameChars is the most characters of a project name.
	MaxNameChars = 100
	// MaxNewRelicAppChars is the most characters of a New Relic app name.
	MaxNewRelicAppChars = 255
	// MaxResourceGroupChars is the most characters of an Azure resource
	// group.
	MaxResourceGroupChars = 90
	// MaxRepositoryBytes is the most bytes of a repository.
	MaxRepositoryBytes = 255
	// MaxEntries is the most entries of each list of one project, counted
	// after duplicates are collapsed.
	MaxEntries = 50
)

// The fixed reasons of an InvalidError. Each names the field.
const (
	reasonName = "a project name must be 1 to 100 characters without control, format, line separator or " +
		"paragraph separator characters"
	reasonReserved    = `the project name "Unassigned" is reserved`
	reasonNewRelicApp = "a New Relic app name must be 1 to 255 characters without control, format, line " +
		"separator or paragraph separator characters"
	reasonNewRelicApps  = "a project has at most 50 New Relic apps"
	reasonResourceGroup = "an Azure resource group must be 1 to 90 letters, digits, _, -, ., ( or ), not ending in ."
	reasonGroups        = "a project has at most 50 Azure resource groups"
	reasonRepository    = "a repository must be two or more /-separated segments of A-Z, a-z, 0-9, ., _ or -, " +
		"none of them . or .., at most 255 bytes"
	reasonRepositories = "a project has at most 50 repositories"
	reasonEmail        = "a report recipient must be a valid email"
	reasonNotAllowed   = "a report recipient must be an allowlisted email"
	reasonRecipients   = "a project has at most 50 report recipients"
)

// cleanCore trims c's values, checks them by ADR 0012 §2, and collapses
// duplicate New Relic apps and resource groups ignoring ASCII case, keeping
// the first of each. The lists it returns are never nil. The first entry
// that breaks a rule, in the order name, New Relic apps, resource groups,
// fails with *InvalidError.
func cleanCore(c Core) (Core, error) {
	name := strings.TrimSpace(c.Name)
	if !plainText(name, MaxNameChars) {
		return Core{}, NewInvalidError(FieldName, name, reasonName)
	}
	if asciiFold(name) == asciiFold(UnassignedName) {
		return Core{}, NewInvalidError(FieldName, name, reasonReserved)
	}
	apps, err := cleanList(c.NewRelicApps, FieldNewRelicApps, asciiFold, reasonNewRelicApps, func(v string) (string, error) {
		if !plainText(v, MaxNewRelicAppChars) {
			return "", NewInvalidError(FieldNewRelicApps, v, reasonNewRelicApp)
		}
		return v, nil
	})
	if err != nil {
		return Core{}, err
	}
	groups, err := cleanList(c.ResourceGroups, FieldResourceGroups, asciiFold, reasonGroups, func(v string) (string, error) {
		if !validResourceGroup(v) {
			return "", NewInvalidError(FieldResourceGroups, v, reasonResourceGroup)
		}
		return v, nil
	})
	if err != nil {
		return Core{}, err
	}
	return Core{Name: name, NewRelicApps: apps, ResourceGroups: groups}, nil
}

// cleanRepositories trims, checks and collapses repositories by ADR 0012
// §2. Repositories compare exactly, so only identical values collapse.
func cleanRepositories(in []string) ([]string, error) {
	return cleanList(in, FieldRepositories, exact, reasonRepositories, func(v string) (string, error) {
		if !validRepository(v) {
			return "", NewInvalidError(FieldRepositories, v, reasonRepository)
		}
		return v, nil
	})
}

// cleanRecipients trims each recipient, normalises it with
// auth.NormalizeEmail and checks it with receives, the mail-recipient
// check of ADR 0012 §3; equal normalised emails collapse. A nil receives
// admits no one.
func cleanRecipients(in []string, receives func(string) bool) ([]string, error) {
	return cleanList(in, FieldRecipients, exact, reasonRecipients, func(v string) (string, error) {
		email, ok := auth.NormalizeEmail(v)
		if !ok {
			return "", NewInvalidError(FieldRecipients, v, reasonEmail)
		}
		if receives == nil || !receives(email) {
			return "", NewInvalidError(FieldRecipients, v, reasonNotAllowed)
		}
		return email, nil
	})
}

// cleanList trims each value of in, passes it through check, which returns
// the value to keep or an error, and drops a value whose fold equals that
// of a value already kept. It returns a non-nil list, or the first error.
// More than MaxEntries values after collapsing fail with *InvalidError
// for field with an empty Entry and tooMany.
func cleanList(in []string, field string, fold func(string) string, tooMany string,
	check func(string) (string, error),
) ([]string, error) {
	out := make([]string, 0, min(len(in), MaxEntries))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		v, err := check(strings.TrimSpace(raw))
		if err != nil {
			return nil, err
		}
		key := fold(v)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, v)
		if len(out) > MaxEntries {
			return nil, NewInvalidError(field, "", tooMany)
		}
	}
	return out, nil
}

// asciiFold lowers the ASCII letters of s and leaves every other byte as
// it is: the fold of SQLite's NOCASE collation, which the unique indexes of
// New Relic apps and resource groups use (ADR 0004 §2, ADR 0012 §1).
func asciiFold(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// exact is the identity fold.
func exact(s string) string { return s }

// refusedInPlainText holds the Unicode categories a project name or New
// Relic app name refuses (ADR 0012 §2): control (Cc), format (Cf), line
// separator (Zl, U+2028) and paragraph separator (Zp, U+2029).
var refusedInPlainText = []*unicode.RangeTable{unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp}

// plainText reports whether s is valid UTF-8 of 1 to maxChars characters
// without control (Cc), format (Cf), line separator (Zl) or paragraph
// separator (Zp) characters (ADR 0012 §2).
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

// validResourceGroup reports whether s is 1 to 90 characters of Unicode
// letters and digits, _, -, ., ( and ), not ending in "." (ADR 0012 §2).
func validResourceGroup(s string) bool {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxResourceGroupChars ||
		strings.HasSuffix(s, ".") {
		return false
	}
	for _, r := range s {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r):
		case r == '_', r == '-', r == '.', r == '(', r == ')':
		default:
			return false
		}
	}
	return true
}

// validRepository reports whether s is two or more "/"-separated segments
// of [A-Za-z0-9._-], none of them "." or "..", in at most 255 bytes (ADR
// 0012 §2).
func validRepository(s string) bool {
	if len(s) > MaxRepositoryBytes {
		return false
	}
	segments := strings.Split(s, "/")
	if len(segments) < 2 {
		return false
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for i := range len(seg) {
			c := seg[i]
			ok := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
				c == '.' || c == '_' || c == '-'
			if !ok {
				return false
			}
		}
	}
	return true
}
