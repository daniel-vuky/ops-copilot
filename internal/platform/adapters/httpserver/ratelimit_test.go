package httpserver

import (
	"net/netip"
	"sync"
	"testing"
	"time"
)

type stepClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *stepClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestLimiter(maxKeys int) (*RateLimiter, *stepClock) {
	clk := &stepClock{now: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
	return NewRateLimiter(10, time.Minute, maxKeys, clk), clk
}

func allowN(l *RateLimiter, ip netip.Addr, n int) int {
	allowed := 0
	for range n {
		if l.Allow(ip) {
			allowed++
		}
	}
	return allowed
}

func TestRateLimiterTenPerMinute(t *testing.T) {
	t.Parallel()
	l, clk := newTestLimiter(100)
	ip := netip.MustParseAddr("192.0.2.1")

	if got := allowN(l, ip, 11); got != 10 {
		t.Fatalf("allowed %d of 11, want 10", got)
	}
	clk.Add(59 * time.Second)
	if l.Allow(ip) {
		t.Error("allowed within the same minute")
	}
	clk.Add(time.Second)
	if got := allowN(l, ip, 11); got != 10 {
		t.Errorf("after a minute allowed %d of 11, want 10", got)
	}
	if !l.Allow(netip.MustParseAddr("192.0.2.2")) {
		t.Error("another address was limited")
	}
}

func TestRateLimiterClockBackwardsIsDue(t *testing.T) {
	t.Parallel()
	l, clk := newTestLimiter(100)
	ip := netip.MustParseAddr("192.0.2.1")

	allowN(l, ip, 10)
	clk.Add(-time.Second)
	if !l.Allow(ip) {
		t.Error("a clock stepped back kept the bucket full")
	}
}

func TestRateLimiterIPv6PerSlash64(t *testing.T) {
	t.Parallel()
	l, _ := newTestLimiter(100)

	allowN(l, netip.MustParseAddr("2001:db8:1:2::1"), 10)
	if l.Allow(netip.MustParseAddr("2001:db8:1:2:ffff::9")) {
		t.Error("another address in the same /64 was not limited")
	}
	if !l.Allow(netip.MustParseAddr("2001:db8:1:3::1")) {
		t.Error("an address in another /64 was limited")
	}
}

func TestRateLimiterUnknownAddressSharesOneBucket(t *testing.T) {
	t.Parallel()
	l, _ := newTestLimiter(100)

	if got := allowN(l, netip.Addr{}, 11); got != 10 {
		t.Errorf("unknown address allowed %d of 11, want 10", got)
	}
	if !l.Allow(netip.MustParseAddr("192.0.2.1")) {
		t.Error("a known address shares the unknown bucket")
	}
}

func TestRateLimiterDropsLeastRecentlySeen(t *testing.T) {
	t.Parallel()
	l, _ := newTestLimiter(2)
	a := netip.MustParseAddr("192.0.2.1")
	b := netip.MustParseAddr("192.0.2.2")
	c := netip.MustParseAddr("192.0.2.3")

	allowN(l, a, 10)
	allowN(l, b, 10)
	l.Allow(a) // a is now the most recently seen, b the least.
	l.Allow(c) // drops b.

	if n := l.len(); n != 2 {
		t.Errorf("tracked %d addresses, want 2", n)
	}
	if l.Allow(a) {
		t.Error("a was dropped instead of b")
	}
	if !l.Allow(b) {
		t.Error("b was kept although least recently seen")
	}
}

func TestNewRateLimiterPanics(t *testing.T) {
	t.Parallel()

	clk := &stepClock{}
	tests := []struct {
		name    string
		limit   int
		window  time.Duration
		maxKeys int
		clock   *stepClock
		panics  bool
	}{
		{name: "valid", limit: 1, window: time.Second, maxKeys: 1, clock: clk},
		{name: "zero limit", limit: 0, window: time.Second, maxKeys: 1, clock: clk, panics: true},
		{name: "zero window", limit: 1, window: 0, maxKeys: 1, clock: clk, panics: true},
		{name: "zero maxKeys", limit: 1, window: time.Second, maxKeys: 0, clock: clk, panics: true},
		{name: "nil clock", limit: 1, window: time.Second, maxKeys: 1, panics: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				if got := recover() != nil; got != tt.panics {
					t.Errorf("NewRateLimiter panicked = %v, want %v", got, tt.panics)
				}
			}()
			if tt.clock == nil {
				NewRateLimiter(tt.limit, tt.window, tt.maxKeys, nil)
				return
			}
			NewRateLimiter(tt.limit, tt.window, tt.maxKeys, tt.clock)
		})
	}
}
