package httpserver

import (
	"container/list"
	"fmt"
	"net/netip"
	"sync"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
)

// ipv6Bucket is the prefix length an IPv6 address is counted under (ADR 0007
// §2, ADR 0011 §16).
const ipv6Bucket = 64

// RateLimiter is the bounded per-IP limiter of ADR 0007 §2, shared by web
// sign-in and the OAuth server (ADR 0011 §1 and §16). It counts requests per
// client address in fixed windows, in memory. IPv6 addresses count per /64,
// and the zero netip.Addr (an address that could not be read) is one shared
// bucket. It remembers at most maxKeys addresses and drops the least recently
// seen first. It is safe for concurrent use.
//
// Fixed windows can admit up to twice the limit within one window length
// across a window boundary. That is accepted: each user bounds the load it
// guards in its own way.
type RateLimiter struct {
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

// NewRateLimiter returns a limiter of limit requests per window for each of
// at most maxKeys addresses, timed by c. It panics when limit, window or
// maxKeys is not positive, or c is nil.
func NewRateLimiter(limit int, window time.Duration, maxKeys int, c clock.Clock) *RateLimiter {
	if limit <= 0 || window <= 0 || maxKeys <= 0 || c == nil {
		panic(fmt.Sprintf("httpserver: invalid RateLimiter: limit %d, window %v, maxKeys %d, clock set %v",
			limit, window, maxKeys, c != nil))
	}
	return &RateLimiter{
		limit:   limit,
		window:  window,
		maxKeys: maxKeys,
		clock:   c,
		buckets: make(map[netip.Addr]*list.Element),
		order:   list.New(),
	}
}

// Allow counts one request from ip and reports whether it is within the
// limit.
func (l *RateLimiter) Allow(ip netip.Addr) bool {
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

// len returns how many addresses the limiter tracks, for tests.
func (l *RateLimiter) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.order.Len()
}

// due reports whether a window that started at start is over at now. A now
// before start (the wall clock stepped back) counts as over, so a clock
// change cannot hold an address's window open.
func (l *RateLimiter) due(now, start time.Time) bool {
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
