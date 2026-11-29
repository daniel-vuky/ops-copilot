package httpserver

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestClientIP(t *testing.T) {
	t.Parallel()

	const header = "CF-Connecting-IP"
	tests := []struct {
		name       string
		remoteAddr string
		trusted    string   // trusted header name; empty means none
		values     []string // instances of header on the request
		want       netip.Addr
	}{
		{name: "peer without header name", remoteAddr: "192.0.2.10:4321", want: netip.MustParseAddr("192.0.2.10")},
		{name: "no header name ignores a spoofed header", remoteAddr: "192.0.2.10:4321", values: []string{"198.51.100.7"}, want: netip.MustParseAddr("192.0.2.10")},
		{name: "IPv6 peer", remoteAddr: "[2001:db8::1]:443", want: netip.MustParseAddr("2001:db8::1")},
		{name: "IPv4-mapped peer is unmapped", remoteAddr: "[::ffff:192.0.2.10]:4321", want: netip.MustParseAddr("192.0.2.10")},
		{name: "one valid header value", remoteAddr: "192.0.2.10:4321", trusted: header, values: []string{"  198.51.100.7 "}, want: netip.MustParseAddr("198.51.100.7")},
		{name: "one valid IPv6 header value", remoteAddr: "192.0.2.10:4321", trusted: header, values: []string{"2001:db8::7"}, want: netip.MustParseAddr("2001:db8::7")},
		{name: "header name is case-insensitive", remoteAddr: "192.0.2.10:4321", trusted: "cf-connecting-ip", values: []string{"198.51.100.7"}, want: netip.MustParseAddr("198.51.100.7")},
		{name: "IPv4-mapped header value is unmapped", remoteAddr: "192.0.2.10:4321", trusted: header, values: []string{"::ffff:198.51.100.7"}, want: netip.MustParseAddr("198.51.100.7")},
		{name: "two header instances use the peer", remoteAddr: "192.0.2.10:4321", trusted: header, values: []string{"198.51.100.7", "198.51.100.8"}, want: netip.MustParseAddr("192.0.2.10")},
		{name: "missing header uses the peer", remoteAddr: "192.0.2.10:4321", trusted: header, want: netip.MustParseAddr("192.0.2.10")},
		{name: "empty header value uses the peer", remoteAddr: "192.0.2.10:4321", trusted: header, values: []string{""}, want: netip.MustParseAddr("192.0.2.10")},
		{name: "zone in header uses the peer", remoteAddr: "192.0.2.10:4321", trusted: header, values: []string{"fe80::1%eth0"}, want: netip.MustParseAddr("192.0.2.10")},
		{name: "garbage header uses the peer", remoteAddr: "192.0.2.10:4321", trusted: header, values: []string{"not-an-ip"}, want: netip.MustParseAddr("192.0.2.10")},
		{name: "address list in header uses the peer", remoteAddr: "192.0.2.10:4321", trusted: header, values: []string{"198.51.100.7, 198.51.100.8"}, want: netip.MustParseAddr("192.0.2.10")},
		{name: "header with port uses the peer", remoteAddr: "192.0.2.10:4321", trusted: header, values: []string{"198.51.100.7:80"}, want: netip.MustParseAddr("192.0.2.10")},
		{name: "valid header wins over a bad peer", remoteAddr: "garbage", trusted: header, values: []string{"198.51.100.7"}, want: netip.MustParseAddr("198.51.100.7")},
		{name: "bad RemoteAddr is zero", remoteAddr: "garbage", want: netip.Addr{}},
		{name: "RemoteAddr without port is zero", remoteAddr: "192.0.2.10", want: netip.Addr{}},
		{name: "bad RemoteAddr and bad header is zero", remoteAddr: "", trusted: header, values: []string{"nope"}, want: netip.Addr{}},
		{name: "peer zone is dropped", remoteAddr: "[fe80::1%en0]:80", want: netip.MustParseAddr("fe80::1")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remoteAddr
			for _, v := range tt.values {
				req.Header.Add(header, v)
			}
			if got := ClientIP(req, tt.trusted); got != tt.want {
				t.Errorf("ClientIP = %v, want %v", got, tt.want)
			}
		})
	}
}
