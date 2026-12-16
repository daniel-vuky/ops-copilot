package mcpsdk

import (
	"context"
	"fmt"
	"net"
	"net/netip"
)

// endpointPath is the one path the endpoint serves.
const endpointPath = "/mcp"

// loopback is the one address the endpoint listens on.
var loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// Listen opens the endpoint's listener on 127.0.0.1, on a free port the
// kernel picks (ADR 0021 decision 7). No setting changes either, so the
// endpoint cannot be exposed by mistake. The caller closes it.
func Listen(ctx context.Context) (net.Listener, error) {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp4", netip.AddrPortFrom(loopback, 0).String())
	if err != nil {
		return nil, fmt.Errorf("mcpsdk: listen for the investigator: %w", err)
	}
	return ln, nil
}

// Addr returns the address of ln, a listener of Listen, for Options.Addr
// (ADR 0021 decision 8). It is the zero AddrPort for a listener that has no
// IP address, which NewHandler refuses.
func Addr(ln net.Listener) netip.AddrPort {
	addr, err := netip.ParseAddrPort(ln.Addr().String())
	if err != nil {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
}

// URL returns the endpoint's URL on ln, http://127.0.0.1:<port>/mcp (ADR 0021
// decision 7).
func URL(ln net.Listener) string {
	return origin(Addr(ln)) + endpointPath
}

// origin returns the origin of the endpoint at addr.
func origin(addr netip.AddrPort) string { return "http://" + addr.String() }
