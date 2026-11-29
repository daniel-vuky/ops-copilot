package httpapi

import (
	"container/list"
	"net/netip"
	"sync"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
)

// The callback limits of ADR 0007 §2.
const (
	// callbackLimit is how many callbacks one client address may make in a
	// window.
	callbackLimit = 10
	// callbackWindow is the length of a window.
	callbackWindow = time.Minute
	// maxTrackedAddrs is how many addresses the limiter remembers; the least
	// recently seen is dropped first.
	maxTrackedAddrs = 10_000
	// ipv6Bucket is the prefix length an IPv6 address is counted under.
	ipv6Bucket = 64
)

// limiter counts requests per client address in fixed windows, in memory.
// IPv6 addresses count per /64, and the zero netip.Addr (an address that
// could not be read) is one shared bucket. It is safe for concurrent use.
//
// Fixed windows can admit up to twice the limit (20) within 60 s across a
// window boundary. That is accepted: the 4-slot exchange cap of the service
// bounds the load either way.
type limiter struct {
	limit   int
	window  time.Duration
	maxKeys int
	clock   clock.Clock

	mu      sync.Mutex
	buckets map[netip.Addr]*list.Element
	// order holds *bucket values, most recently seen first.
	order *list.List
}

// bucket is one address's count in its current window.
type bucket struct {
	key   netip.Addr
	start time.Time
	count int
}

// newLimiter returns a limiter of limit requests per window for each of at
// most maxKeys addresses.
func newLimiter(limit int, window time.Duration, maxKeys int, c clock.Clock) *limiter {
	return &limiter{
		limit:   limit,
		window:  window,
		maxKeys: maxKeys,
		clock:   c,
		buckets: make(map[netip.Addr]*list.Element),
		order:   list.New(),
	}
}

// allow counts one request from ip and reports whether it is within the
// limit.
func (l *limiter) allow(ip netip.Addr) bool {
	key := bucketKey(ip)
	now := l.clock.Now()

	l.mu.Lock()
	defer l.mu.Unlock()

	if el, ok := l.buckets[key]; ok {
		l.order.MoveToFront(el)
		b := el.Value.(*bucket)
		if l.due(now, b.start) {
			b.start, b.count = now, 0
		}
		if b.count >= l.limit {
			return false
		}
		b.count++
		return true
	}

	if l.order.Len() >= l.maxKeys {
		if last := l.order.Back(); last != nil {
			l.order.Remove(last)
			delete(l.buckets, last.Value.(*bucket).key)
		}
	}
	l.buckets[key] = l.order.PushFront(&bucket{key: key, start: now, count: 1})
	return true
}

// len returns how many addresses the limiter tracks.
func (l *limiter) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.order.Len()
}

// due reports whether a window that started at start is over at now. A now
// before start (the wall clock stepped back) counts as over, so a clock
// change cannot hold an address's window open.
func (l *limiter) due(now, start time.Time) bool {
	return now.Sub(start) >= l.window || now.Before(start)
}

// bucketKey returns the key ip is counted under: the address itself for
// IPv4, its /64 for IPv6, and the zero netip.Addr for an unknown address.
func bucketKey(ip netip.Addr) netip.Addr {
	if !ip.IsValid() {
		return netip.Addr{}
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip
	}
	p, err := ip.Prefix(ipv6Bucket)
	if err != nil {
		return netip.Addr{}
	}
	return p.Addr()
}
