package oauth_test

import (
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/oauth"
)

func TestMatchRedirect(t *testing.T) {
	tests := []struct {
		name       string
		registered []string
		sent       string
		want       bool
	}{
		{"exact https", []string{"https://a.example.test/cb"}, "https://a.example.test/cb", true},
		{"exact with query", []string{"https://a.example.test/cb?x=1"}, "https://a.example.test/cb?x=1", true},
		{"second of several", []string{"https://a.example.test/one", "https://a.example.test/two"},
			"https://a.example.test/two", true},
		{"exact loopback", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.1:1234/cb", true},

		{"127.0.0.1 other port", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.1:5678/cb", true},
		{"127.0.0.1 port added", []string{"http://127.0.0.1/cb"}, "http://127.0.0.1:5678/cb", true},
		{"127.0.0.1 port removed", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.1/cb", true},
		{"[::1] other port", []string{"http://[::1]:1234/cb"}, "http://[::1]:5678/cb", true},
		{"[::1] port added", []string{"http://[::1]/cb"}, "http://[::1]:5678/cb", true},
		{"localhost other port", []string{"http://localhost:1234/cb"}, "http://localhost:5678/cb", true},
		{"localhost no path", []string{"http://localhost:1234"}, "http://localhost:5678", true},
		{"loopback with query", []string{"http://127.0.0.1:1/cb?x=1"}, "http://127.0.0.1:2/cb?x=1", true},

		{"https mixed-case host as registered", []string{"https://APP.example.test/cb"}, "https://APP.example.test/cb", true},
		// Registered before ADR 0036 §2: the exact URI still matches, on no
		// other port.
		{"loopback with a space", []string{"http://127.0.0.1:1234/c b"}, "http://127.0.0.1:1234/c b", true},
		{"loopback with a space, other port", []string{"http://127.0.0.1:1234/c b"}, "http://127.0.0.1:5678/c b", false},

		{"empty sent", []string{"https://a.example.test/cb"}, "", false},
		{"nothing registered", nil, "https://a.example.test/cb", false},
		{"https path differs", []string{"https://a.example.test/cb"}, "https://a.example.test/cb2", false},
		{"https trailing slash", []string{"https://a.example.test/cb"}, "https://a.example.test/cb/", false},
		{"https query differs", []string{"https://a.example.test/cb?x=1"}, "https://a.example.test/cb?x=2", false},
		{"https query added", []string{"https://a.example.test/cb"}, "https://a.example.test/cb?x=1", false},
		{"https empty query added", []string{"https://a.example.test/cb"}, "https://a.example.test/cb?", false},
		{"https port differs", []string{"https://a.example.test:8443/cb"}, "https://a.example.test:9443/cb", false},
		{"https port added", []string{"https://a.example.test/cb"}, "https://a.example.test:443/cb", false},
		{"https host case", []string{"https://a.example.test/cb"}, "https://A.example.test/cb", false},
		{"https mixed-case host in lower case", []string{"https://APP.example.test/cb"}, "https://app.example.test/cb", false},
		{"https fragment", []string{"https://a.example.test/cb"}, "https://a.example.test/cb#x", false},
		{"https on localhost port differs", []string{"https://localhost:1234/cb"}, "https://localhost:5678/cb", false},

		{"loopback path differs", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.1:5678/other", false},
		{"loopback query differs", []string{"http://127.0.0.1:1234/cb?x=1"}, "http://127.0.0.1:5678/cb?x=2", false},
		{"loopback query added", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.1:5678/cb?x=1", false},
		{"loopback empty query added", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.1:5678/cb?", false},
		{"loopback path escaped", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.1:5678/c%62", false},
		{"loopback host differs", []string{"http://127.0.0.1:1234/cb"}, "http://localhost:1234/cb", false},
		{"loopback ipv6 vs ipv4", []string{"http://[::1]:1234/cb"}, "http://127.0.0.1:1234/cb", false},
		{"loopback scheme differs", []string{"http://127.0.0.1:1234/cb"}, "https://127.0.0.1:5678/cb", false},
		{"loopback scheme case", []string{"http://127.0.0.1:1234/cb"}, "HTTP://127.0.0.1:5678/cb", false},
		{"loopback fragment", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.1:5678/cb#x", false},
		{"loopback user info", []string{"http://127.0.0.1:1234/cb"}, "http://u@127.0.0.1:5678/cb", false},
		{"loopback bad port", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.1:12ab/cb", false},
		{"other loopback address", []string{"http://127.0.0.1:1234/cb"}, "http://127.0.0.2:1234/cb", false},
		{"non-loopback http", []string{"http://a.example.test:1/cb"}, "http://a.example.test:2/cb", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := oauth.MatchRedirect(tt.registered, tt.sent); got != tt.want {
				t.Errorf("MatchRedirect(%q, %q) = %v, want %v", tt.registered, tt.sent, got, tt.want)
			}
		})
	}
}

func TestRedirectDisplay(t *testing.T) {
	tests := []struct {
		uri          string
		wantHost     string
		wantLoopback bool
	}{
		{"https://a.example.test/cb?x=1", "a.example.test", false},
		{"https://a.example.test:8443/cb", "a.example.test:8443", false},
		{"https://192.0.2.1/cb", "192.0.2.1", false},
		{"http://127.0.0.1:33418/callback", "127.0.0.1:33418", true},
		{"http://127.0.0.1/cb", "127.0.0.1", true},
		{"http://[::1]:8080/cb", "[::1]:8080", true},
		{"http://[::1]/cb", "[::1]", true},
		{"http://localhost:1234", "localhost:1234", true},
		{"https://localhost/cb", "localhost", true},
		{"https://cIaude.Example.test/cb", "ciaude.example.test", false},
		{"https://LOCALHOST:8443/cb", "localhost:8443", true},
		{"https://127.0.0.2:1/cb", "127.0.0.2:1", true},
		{"https://127.255.255.254/cb", "127.255.255.254", true},
		{"https://128.0.0.1/cb", "128.0.0.1", false},
		{"https://126.255.255.255/cb", "126.255.255.255", false},
		{"https://[0:0:0:0:0:0:0:1]/cb", "[0:0:0:0:0:0:0:1]", true},
		{"https://[::ffff:127.0.0.1]/cb", "[::ffff:127.0.0.1]", true},
		{"https://[::FFFF:7F00:1]:8443/cb", "[::ffff:7f00:1]:8443", true},
		{"https://[2001:DB8::1]/cb", "[2001:db8::1]", false},
		{"https://127.0.0.1.example.test/cb", "127.0.0.1.example.test", false},
		// Registered before ADR 0036 §1.
		{"https://2130706433/cb", "2130706433", false},
		{"https://0X7F.1/cb", "0x7f.1", false},
		{"http://evil.localhost/cb", "evil.localhost", false},
		{"", "", false},
		{"/cb", "", false},
		{"https://a.example.test/%zz", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.uri, func(t *testing.T) {
			host, loopback := oauth.RedirectDisplay(tt.uri)
			if host != tt.wantHost || loopback != tt.wantLoopback {
				t.Errorf("RedirectDisplay(%q) = %q, %v, want %q, %v",
					tt.uri, host, loopback, tt.wantHost, tt.wantLoopback)
			}
		})
	}
}
