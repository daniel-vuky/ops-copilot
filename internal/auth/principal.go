package auth

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxNameLen is the longest display name kept, in bytes.
const maxNameLen = 200

// Identity is a person as the identity provider reports them after a
// verified sign-in.
type Identity struct {
	Email         string
	EmailVerified bool
	// HostedDomain is the hd claim, empty for an account outside Google
	// Workspace.
	HostedDomain string
	Name         string
}

// Principal is the person a request acts for, with the role the allowlist
// gives them now.
type Principal struct {
	Email string
	Name  string
	// HostedDomain is the hd claim of the sign-in behind the credential,
	// empty for an account outside Google Workspace. A credential made from
	// it, such as an OAuth code, records it with the email (ADR 0007 §1,
	// ADR 0011 §7).
	HostedDomain string
	Role         Role
}

type principalKey struct{}

// WithPrincipal returns a copy of ctx that carries p.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom returns the Principal in ctx, and false when there is none.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// DisplayName returns the name to show for a person: name without invalid
// UTF-8, control characters or bidirectional formatting characters, trimmed
// of surrounding space and cut to 200 bytes on a rune boundary. When nothing
// is left it uses the local part of email (or all of email when it has no
// "@"), cut the same way.
func DisplayName(name, email string) string {
	if n := truncateRunes(strings.TrimSpace(stripUnsafe(name)), maxNameLen); n != "" {
		return n
	}
	local, _, _ := strings.Cut(email, "@")
	return truncateRunes(stripUnsafe(local), maxNameLen)
}

// stripUnsafe drops invalid UTF-8, control characters and the
// bidirectional formatting characters (such as U+202E RIGHT-TO-LEFT
// OVERRIDE) that can disguise text.
func stripUnsafe(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if (r == utf8.RuneError && size == 1) || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// truncateRunes cuts the valid UTF-8 string s to at most n bytes without
// splitting a rune.
func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
