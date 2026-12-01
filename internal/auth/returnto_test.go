package auth_test

import (
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

func TestSPAReturnTarget(t *testing.T) {
	t.Parallel()

	long := "/" + strings.Repeat("a", 2047) // 2,048 bytes
	tests := []struct{ name, in, want string }{
		// Accepted.
		{"root", "/", "/"},
		{"plain path", "/alerts", "/alerts"},
		{"nested path", "/projects/42/alerts", "/projects/42/alerts"},
		{"query kept", "/a?x=1", "/a?x=1"},
		{"fragment dropped", "/a#f", "/a"},
		{"query kept fragment dropped", "/a?x=1#f", "/a?x=1"},
		{"empty query dropped", "/a?", "/a"},
		{"escaped space kept", "/a%20b", "/a%20b"},
		{"dot inside a segment", "/a.b/..c/d..", "/a.b/..c/d.."},
		{"api look-alike", "/apis", "/apis"},
		{"oauth look-alike", "/oauthx", "/oauthx"},
		{"query with a reserved path", "/a?next=/api/x", "/a?next=/api/x"},
		{"2048 bytes", long, long},

		// Refused: not a same-origin relative path.
		{"empty", "", "/"},
		{"relative", "alerts", "/"},
		{"scheme-relative", "//evil.example", "/"},
		{"triple slash", "///evil.example", "/"},
		{"backslash", `/\evil.example`, "/"},
		{"backslash later", `/a\b`, "/"},
		{"absolute URL", "https://x", "/"},
		{"javascript scheme", "javascript:alert(1)", "/"},
		{"user info", "//u@evil.example/", "/"},
		{"double slash inside", "/a//b", "/"},
		{"double slash in query", "/a?u=//evil.example", "/"},

		// Refused: escaped slash or backslash, any case.
		{"escaped slashes", "/%2F%2Fevil", "/"},
		{"escaped slash lower case", "/a%2fb", "/"},
		{"escaped backslash", "/%5C", "/"},
		{"escaped backslash lower case", "/%5cevil", "/"},
		{"escaped slash after a quote", "/a\"%2fb", "/"},
		{"escaped slash after a quote before api", "/\"%2Fapi/x", "/"},
		{"escaped slash after a pipe", "/a|%2fb", "/"},
		{"escaped backslash after a caret", "/a^%5cb", "/"},
		{"escaped slash in query kept", "/a?next=%2Fb", "/a?next=%2Fb"},
		{"escaped slash in fragment dropped", "/a#%2Fb", "/a"},

		// Refused: dot segments, plain or encoded.
		{"dot-dot", "/x/../oauth/y", "/"},
		{"dot-dot at end", "/x/..", "/"},
		{"dot", "/./a", "/"},
		{"dot at end", "/a/.", "/"},
		{"encoded dot-dot", "/%2E%2E/oauth/x", "/"},
		{"encoded dot-dot lower case", "/%2e%2e/oauth/x", "/"},
		{"mixed dot-dot", "/.%2e/x", "/"},
		{"encoded dot", "/%2e/a", "/"},

		// Refused: control characters and bytes outside printable ASCII.
		{"NUL", "/a\x00b", "/"},
		{"newline", "/a\nb", "/"},
		{"carriage return", "/a\rLocation: x", "/"},
		{"tab", "/a\tb", "/"},
		{"DEL", "/a\x7fb", "/"},
		{"space", "/a b", "/"},
		{"non-ASCII", "/caf\u00e9", "/"},
		{"control in fragment", "/a#\x00", "/"},
		{"encoded NUL", "/a%00b", "/"},
		{"encoded CR LF", "/a%0d%0aSet-Cookie:x", "/"},
		{"encoded tab", "/a%09b", "/"},
		{"encoded DEL", "/a%7fb", "/"},
		{"encoded non-ASCII kept", "/caf%C3%A9", "/caf%C3%A9"},

		// Refused: bad escapes.
		{"bad escape", "/a%zz", "/"},
		{"truncated escape", "/a%2", "/"},

		// Refused: too long.
		{"2049 bytes", long + "a", "/"},

		// Refused: reserved prefixes (ADR 0001 §2).
		{"api", "/api", "/"},
		{"api slash", "/api/", "/"},
		{"api path", "/api/x", "/"},
		{"api upper case", "/API/x", "/"},
		{"api encoded", "/%61pi/x", "/"},
		{"oauth bare", "/oauth", "/"},
		{"oauth path", "/oauth/x", "/"},
		{"oauth authorize", "/oauth/authorize?client_id=x", "/"},
		{"well-known bare", "/.well-known", "/"},
		{"well-known path", "/.well-known/x", "/"},
		{"hooks bare", "/hooks", "/"},
		{"hooks path", "/hooks/x", "/"},
		{"mcp", "/mcp", "/"},
		{"mcp path", "/mcp/x", "/"},
		{"healthz", "/healthz", "/"},
		{"healthz query", "/healthz?x=1", "/"},
	}
	for _, tt := range tests {
		if got := auth.SPAReturnTarget(tt.in).String(); got != tt.want {
			t.Errorf("%s: SPAReturnTarget(%q) = %q, want %q", tt.name, tt.in, got, tt.want)
		}
	}
}

func TestRootTarget(t *testing.T) {
	t.Parallel()

	if got := auth.RootTarget().String(); got != "/" {
		t.Errorf("RootTarget() = %q, want /", got)
	}
	var zero auth.ReturnTarget
	if got := zero.String(); got != "/" {
		t.Errorf("zero ReturnTarget = %q, want /", got)
	}
}

func TestConsentTarget(t *testing.T) {
	t.Parallel()

	id := strings.Repeat("A", 42) + "Q"
	if !auth.ValidToken(id) {
		t.Fatalf("test id %q is not a token", id)
	}
	if got, want := auth.ConsentTarget(id).String(), "/oauth/consent?request="+id; got != want {
		t.Errorf("ConsentTarget(valid) = %q, want %q", got, want)
	}
	// The SPA rule refuses this target; the typed constructor builds it
	// without loosening that rule (ADR 0007 §7).
	if got := auth.SPAReturnTarget("/oauth/consent?request=" + id).String(); got != "/" {
		t.Errorf("SPAReturnTarget(consent target) = %q, want /", got)
	}

	for _, bad := range []string{
		"",
		"short",
		id + "A",
		id[:42],
		strings.Repeat("A", 42) + "B", // non-canonical last character
		id[:42] + "+",
		id[:42] + "&",
		id[:41] + "&x",
		id[:40] + "%2F",
		"../" + id[3:],
		id[:42] + " ",
	} {
		if got := auth.ConsentTarget(bad).String(); got != "/" {
			t.Errorf("ConsentTarget(%q) = %q, want /", bad, got)
		}
	}
}
