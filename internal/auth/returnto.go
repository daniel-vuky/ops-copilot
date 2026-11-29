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
//   - no escaped slash or backslash (%2F, %5C, any case) in the path;
//   - no "." or ".." segment, plain or percent-encoded;
//   - no bad percent-encoding;
//   - a path, decoded and compared case-insensitively, that is not and is
//     not under /api, /oauth, /.well-known, /hooks, /mcp or /healthz.
//
// The fragment is dropped and the result is rebuilt from the escaped path
// and the query. Anything else becomes "/".
func SPAReturnTarget(raw string) ReturnTarget {
	if !validTargetText(raw) {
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
	lower := strings.ToLower(escaped)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return RootTarget()
	}
	// Without %2F, the decoded segments match the escaped ones one to one.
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
