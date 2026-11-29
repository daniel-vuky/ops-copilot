package httpserver

import (
	"net/http"
	"net/netip"
	"strings"
)

// ClientIP returns the address a request is counted against, for rate limits
// (ADR 0002 §7).
//
// With an empty trustedHeader it is the peer address from r.RemoteAddr, and no
// header is read. With a header name (TRUSTED_IP_HEADER, set by the proxy in
// front) it is the header's address when the request carries exactly one
// instance of that header and its trimmed value parses as an IP address
// without a zone; otherwise it falls back to the peer address.
//
// The result is always unmapped (::ffff:192.0.2.1 becomes 192.0.2.1) and the
// peer's zone, if any, is dropped. An unparsable RemoteAddr gives the zero
// netip.Addr, which callers treat as unknown. Callers bucket IPv6 addresses by
// /64 themselves.
func ClientIP(r *http.Request, trustedHeader string) netip.Addr {
	if trustedHeader != "" {
		if values := r.Header.Values(trustedHeader); len(values) == 1 {
			addr, err := netip.ParseAddr(strings.TrimSpace(values[0]))
			if err == nil && addr.Zone() == "" {
				return addr.Unmap()
			}
		}
	}
	return peerIP(r.RemoteAddr)
}

// peerIP parses the "host:port" form of http.Request.RemoteAddr. It returns
// the zero netip.Addr when remoteAddr does not parse.
func peerIP(remoteAddr string) netip.Addr {
	ap, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().WithZone("").Unmap()
}
