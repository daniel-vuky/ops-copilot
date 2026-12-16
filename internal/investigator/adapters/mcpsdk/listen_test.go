package mcpsdk_test

import (
	"fmt"
	"net/netip"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigator/adapters/mcpsdk"
)

// TestListen checks that the endpoint listens on 127.0.0.1 only, on a port
// the kernel chose, and that its URL comes from the listener (ADR 0021
// decision 7).
func TestListen(t *testing.T) {
	t.Parallel()

	ln, err := mcpsdk.Listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	addr := mcpsdk.Addr(ln)
	if addr.Addr() != netip.MustParseAddr("127.0.0.1") || addr.Port() == 0 {
		t.Errorf("address = %v, want 127.0.0.1 with a port above 0", addr)
	}
	if want := fmt.Sprintf("http://127.0.0.1:%d/mcp", addr.Port()); mcpsdk.URL(ln) != want {
		t.Errorf("URL = %q, want %q", mcpsdk.URL(ln), want)
	}
}
