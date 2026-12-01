package httpapi

import "time"

// The callback limits of ADR 0007 §2, enforced by an httpserver.RateLimiter
// (ADR 0011 §1).
//
// Fixed windows can admit up to twice the limit (20) within 60 s across a
// window boundary. That is accepted: the 4-slot exchange cap of the service
// bounds the load either way.
const (
	// callbackLimit is how many callbacks one client address may make in a
	// window.
	callbackLimit = 10
	// callbackWindow is the length of a window.
	callbackWindow = time.Minute
	// maxTrackedAddrs is how many addresses the limiter remembers; the least
	// recently seen is dropped first.
	maxTrackedAddrs = 10_000
)
