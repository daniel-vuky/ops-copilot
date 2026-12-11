package notify_test

import (
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

func TestValidLinkPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want bool
	}{
		{"/settings", true},
		{"/investigations/12", true},
		{"/projects/3/cves", true},
		{"/a-b_c.d", true},
		{"/" + strings.Repeat("a", notify.MaxLinkPathBytes-1), true},
		{"", false},
		{"settings", false},
		{"//x", false},
		{"/a//b", false},
		{"/./x", false},
		{"/../x", false},
		{"/a/..", false},
		{"/a/.", false},
		{"/a?b", false},
		{"/a#b", false},
		{"/a%2e", false},
		{"/a\\b", false},
		{"/a b", false},
		{"/é", false},
		{"/" + strings.Repeat("a", notify.MaxLinkPathBytes), false},
	}
	for _, tt := range tests {
		if got := notify.ValidLinkPath(tt.in); got != tt.want {
			t.Errorf("ValidLinkPath(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestValidAddress(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want bool
	}{
		{"a@example.com", true},
		{"a.b+c@ops.example.org", true},
		{"A@example.com", false},
		{"a@example.com\r\nBcc: x@y.z", false},
		{"a b@example.com", false},
		{`"a"@example.com`, false},
		{"<a@example.com>", false},
		{"a@example.com,b@example.com", false},
		{"", false},
		{"a@localhost", false},
	}
	for _, tt := range tests {
		if got := notify.ValidAddress(tt.in); got != tt.want {
			t.Errorf("ValidAddress(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
