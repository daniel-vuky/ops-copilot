package auth

import (
	"net/url"
	"strings"
)

// maxReturnTargetLen is the longest return target kept, in bytes. It keeps
// a pending login cookie well under MaxSealedLen.
const maxReturnTargetLen = 2048

// reservedPrefixes are the paths of ADR 0001 §2 that are not the UI. A
// target equal to one of them, or under one of them, is refused.
var reservedPrefixes = []string{"/api", "/oauth", "/.well-known", "/hooks", "/mcp", "/healthz"}

// ReturnTarget is a path on this origin that a sign-in may send the browser
// back to. Its field is unexported, so a target can only come from a
// constructor of this package; the zero value is "/".
type ReturnTarget struct {
	target string
}

// RootTarget returns the target "/".
func RootTarget() ReturnTarget {
	return ReturnTarget{target: "/"}
}

// SPAReturnTarget turns a target supplied by the browser into a
// ReturnTarget (ADR 0007 §7). It keeps raw only when raw is a same-origin
// relative path of at most 2,048 bytes made of printable ASCII, with:
//
//   - no scheme, host or user info, and a path that starts with "/";
//   - no "//" in the path or query, and no "\" anywhere;
//   - no escaped slash or backslash (%2F, %5C, any case) in the path as
//     sent, before the query and fragment;
//   - no "." or ".." segment, plain or percent-encoded;
//   - no control character (below 0x20, or 0x7F) in the decoded path;
//   - no bad percent-encoding;
//   - a path, decoded and compared case-insensitively, that is not and is
//     not under /api, /oauth, /.well-known, /hooks, /mcp or /healthz.
//
// The fragment is dropped and the result is rebuilt from the escaped path
// and the query. Anything else becomes "/".
func SPAReturnTarget(raw string) ReturnTarget {
	if !validTargetText(raw) || escapedSeparator(raw) {
		return RootTarget()
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Opaque != "" || u.User != nil || u.Host != "" {
		return RootTarget()
	}
	escaped := u.EscapedPath()
	if !strings.HasPrefix(escaped, "/") || strings.Contains(escaped, "//") ||
		strings.Contains(u.RawQuery, "//") {
		return RootTarget()
	}
	if hasControl(u.Path) {
		return RootTarget()
	}
	// The path as sent has no %2F, so every "/" in the decoded path was a
	// "/" in the raw text, and each decoded segment is one raw segment.
	for seg := range strings.SplitSeq(u.Path, "/") {
		if seg == "." || seg == ".." {
			return RootTarget()
		}
	}
	if reservedPath(u.Path) {
		return RootTarget()
	}
	target := escaped
	if u.RawQuery != "" {
		target += "?" + u.RawQuery
	}
	if len(target) > maxReturnTargetLen {
		return RootTarget()
	}
	return ReturnTarget{target: target}
}

// consentPath is the consent page an OAuth authorization request resumes
// at after a sign-in (ADR 0011 §6).
const consentPath = "/oauth/consent"

// ConsentTarget returns the server-built target of the OAuth sign-in
// detour, /oauth/consent?request=<requestID> (ADR 0011 §6, ADR 0007 §7). It
// is built here, never from a target the browser supplied, and only for a
// requestID of the form NewToken returns; any other id gives RootTarget.
// SPAReturnTarget still refuses every /oauth path.
func ConsentTarget(requestID string) ReturnTarget {
	if !ValidToken(requestID) {
		return RootTarget()
	}
	return ReturnTarget{target: consentPath + "?" + url.Values{"request": {requestID}}.Encode()}
}

// String returns the target, or "/" for the zero value.
func (t ReturnTarget) String() string {
	if t.target == "" {
		return "/"
	}
	return t.target
}

// validTargetText reports whether raw starts with "/", is at most 2,048
// bytes, holds only printable ASCII other than the space (0x21–0x7E), and has
// no backslash.
func validTargetText(raw string) bool {
	if raw == "" || raw[0] != '/' || len(raw) > maxReturnTargetLen {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c < '!' || c > '~' || c == '\\' {
			return false
		}
	}
	return true
}

// escapedSeparator reports whether the path of raw, as sent (before any "?"
// or "#"), holds %2F or %5C in any case. It reads the raw text because
// EscapedPath re-encodes the decoded path when the raw one holds a byte Go
// escapes (such as `"` or "|"), which would turn "%2F" back into "/".
func escapedSeparator(raw string) bool {
	path, _, _ := strings.Cut(raw, "#")
	path, _, _ = strings.Cut(path, "?")
	path = asciiLower(path)
	return strings.Contains(path, "%2f") || strings.Contains(path, "%5c")
}

// hasControl reports whether s holds a byte below 0x20 or the byte 0x7F.
func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}

// reservedPath reports whether the decoded path p is, or is under, a
// reserved prefix, ignoring ASCII case.
func reservedPath(p string) bool {
	p = asciiLower(p)
	for _, prefix := range reservedPrefixes {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}
