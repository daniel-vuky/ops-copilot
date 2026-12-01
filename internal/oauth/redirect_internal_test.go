package oauth

import (
	"net/url"
	"testing"
)

func TestClientRedirectKeepsQuery(t *testing.T) {
	params := url.Values{"code": {"c0de"}, "state": {"s t&a=te"}, "iss": {"https://ops.example.test"}}
	enc := params.Encode()
	tests := []struct {
		name string
		base string
		want string
	}{
		{"no query", "https://a.example.test/cb", "https://a.example.test/cb?" + enc},
		{"query kept as sent", "https://a.example.test/cb?x=1&a=2", "https://a.example.test/cb?x=1&a=2&" + enc},
		{"escaped query kept", "https://a.example.test/cb?x=%2F%20y", "https://a.example.test/cb?x=%2F%20y&" + enc},
		{"empty query", "https://a.example.test/cb?", "https://a.example.test/cb?" + enc},
		{"query ending in &", "https://a.example.test/cb?x=1&", "https://a.example.test/cb?x=1&" + enc},
		{"loopback port", "http://127.0.0.1:5678/cb", "http://127.0.0.1:5678/cb?" + enc},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := clientRedirect(tt.base, params); got != tt.want {
				t.Errorf("clientRedirect(%q) = %q, want %q", tt.base, got, tt.want)
			}
		})
	}
}
