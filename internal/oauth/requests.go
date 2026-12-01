package oauth

import (
	"container/list"
	"sync"
	"time"
)

// Bounds of the pending authorization requests (ADR 0011 §4).
const (
	// maxPendingRequests is how many requests may be pending at once; when
	// full, the oldest is dropped.
	maxPendingRequests = 1000
	// requestTTL is how long a request stays pending.
	requestTTL = 10 * time.Minute
)

// Request is a pending authorization request: one that passed every check
// of ADR 0011 §5 and waits for the person's consent (ADR 0011 §4 and §6).
// It lives in memory only, so a restart ends it.
type Request struct {
	// ID is the request's random 32-byte id as a 43-character base64url
	// token, the request=<id> of the consent routes.
	ID          string
	ClientRowID int64
	// ClientName is the client_name registered, as the consent page shows
	// it (escaped, ADR 0011 §8). It may be "".
	ClientName string
	// RedirectURI is the redirect_uri as sent; a loopback URI keeps the
	// port the client sent (RFC 8252 §7.3).
	RedirectURI string
	// State is the state sent, at most 512 bytes; "" when none or an empty
	// one was sent, and then no answer echoes it.
	State string
	// Challenge is the S256 code_challenge: 43 base64url characters.
	Challenge string
	// Resource is PUBLIC_URL + "/mcp" and Scope is "docs:read", whether
	// sent or taken as the default (ADR 0011 §5).
	Resource  string
	Scope     string
	CreatedAt time.Time
}

// requestStore holds the pending requests of ADR 0011 §4: at most 1,000,
// each for 10 minutes, in insertion order so that the front is the oldest.
// Its zero value is ready to use; it is safe for concurrent use. Every
// request has the same lifetime, so insertion order is also expiry order.
type requestStore struct {
	mu    sync.Mutex
	byID  map[string]*list.Element // of Request
	order list.List                // of Request, oldest first
}

// add stores r, first dropping the requests expired at now and, when the
// store is full, the oldest.
func (s *requestStore) add(r Request, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byID == nil {
		s.byID = make(map[string]*list.Element)
	}
	for e := s.order.Front(); e != nil; e = s.order.Front() {
		if !expired(e.Value.(Request), now) && s.order.Len() < maxPendingRequests {
			break
		}
		s.remove(e)
	}
	s.byID[r.ID] = s.order.PushBack(r)
}

// get returns request id if it is pending at now. An expired request is
// dropped.
func (s *requestStore) get(id string, now time.Time) (Request, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookup(id, now, false)
}

// take returns request id if it is pending at now, and drops it, so that
// it is answered once.
func (s *requestStore) take(id string, now time.Time) (Request, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lookup(id, now, true)
}

// lookup finds request id; s.mu must be held. It drops the request when
// it has expired at now, or when consume is set.
func (s *requestStore) lookup(id string, now time.Time, consume bool) (Request, bool) {
	e, ok := s.byID[id]
	if !ok {
		return Request{}, false
	}
	r := e.Value.(Request)
	if expired(r, now) {
		s.remove(e)
		return Request{}, false
	}
	if consume {
		s.remove(e)
	}
	return r, true
}

// remove drops e; s.mu must be held.
func (s *requestStore) remove(e *list.Element) {
	delete(s.byID, e.Value.(Request).ID)
	s.order.Remove(e)
}

// expired reports whether r has lived its 10 minutes at now.
func expired(r Request, now time.Time) bool {
	return !now.Before(r.CreatedAt.Add(requestTTL))
}

// Request returns the pending request id, if it exists and has lived less
// than 10 minutes (ADR 0011 §4). It leaves the request pending, as the
// consent page needs when it is shown again. A missing or expired request
// is shown as "This request has expired" (PageExpired).
func (s *Service) Request(id string) (Request, bool) {
	return s.requests.get(id, s.clock.Now())
}

// TakeRequest returns the pending request id and ends it, so that Allow,
// Deny or any other answer consumes it once (ADR 0011 §7). A second call
// with the same id returns false.
func (s *Service) TakeRequest(id string) (Request, bool) {
	return s.requests.take(id, s.clock.Now())
}
