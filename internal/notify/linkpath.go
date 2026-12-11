package notify

import (
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// linkPathChars are the bytes a link path may hold (ADR 0017 decision 16).
const linkPathChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/-_."

// ValidLinkPath reports whether p is a link path of ADR 0017 decision 16:
// it starts with "/", holds only ASCII letters, digits, "/", "-", "_" and
// ".", has no "//" and no "." or ".." segment, and is at most 200 bytes.
// "" is false; callers treat an empty path as "no link".
func ValidLinkPath(p string) bool {
	if p == "" || p[0] != '/' || len(p) > MaxLinkPathBytes ||
		strings.Trim(p, linkPathChars) != "" || strings.Contains(p, "//") {
		return false
	}
	for seg := range strings.SplitSeq(p[1:], "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// ValidAddress reports whether email has the address syntax of
// ALLOWED_EMAILS (ADR 0007 §1) and is already in its normalised form, so it
// holds no control character, space, comma, quote or angle bracket and is
// safe in a header (ADR 0017 decision 15).
func ValidAddress(email string) bool {
	norm, ok := auth.NormalizeEmail(email)
	return ok && norm == email
}
