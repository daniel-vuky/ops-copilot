package oauth

import (
	"container/list"
	"context"
	"crypto/sha256"
	"sync"
	"time"
)

// Bounds of the grace pairs and the refresh locks (ADR 0011 §12).
const (
	// graceTTL is how long a refresh's new pair is held for a retry of
	// that refresh, and how long after its rotation a refresh token may be
	// presented again without revoking its connection.
	graceTTL = 30 * time.Second
	// graceCap is the most grace entries held; when full, the oldest is
	// dropped.
	graceCap = 10_000
	// refreshLockShards is the number of locks refreshes are serialised by.
	refreshLockShards = 256
)

// graceKey names a grace entry: the SHA-256 of the rotated refresh token
// and the row id of the client that rotated it (ADR 0011 §12). Row ids
// are never reused (AUTOINCREMENT), so a key never names a later client.
type graceKey struct {
	hash        [sha256.Size]byte
	clientRowID int64
}

// gracePair is the pair a refresh issued, as the retry of that refresh
// gets it back. The token values live only here, in memory, for 30
// seconds: the store keeps their hashes only.
type gracePair struct {
	access string
	// refresh is the new refresh token, and refreshHash its SHA-256: when
	// that token rotates in turn, the entry is dropped.
	refresh      string
	refreshHash  [sha256.Size]byte
	accessExpiry time.Time
}

// graceEntry is the pair a refresh issued, held in memory for 30 seconds
// under the old token's key so that a retry of that refresh gets the same
// pair (ADR 0011 §12). connectionID is the connection the pair belongs to,
// so revoking it drops the entry (ADR 0011 §3).
type graceEntry struct {
	key          graceKey
	connectionID int64
	pair         gracePair
	// expiresAt is 30 seconds after the rotation that made the entry.
	expiresAt time.Time
	// timer drops the entry 30 seconds after its put (ADR 0037 §1); nil for
	// an entry stored by insert.
	timer *time.Timer
}

// graceStore holds the grace entries of ADR 0011 §12, indexed by key, by
// connection and by the refresh token of their pair, in insertion order
// so that the front is the oldest. It also holds the 256 locks that
// serialise refreshes, since a lock covers the entry its refresh writes.
//
// Its zero value is ready to use; it is safe for concurrent use. It is in
// memory only, so a restart drops every entry (ADR 0011 Consequences). A
// timer per entry drops it on time, also when nothing else happens (ADR
// 0037 §1); timers hold no resource, so nothing stops them at shutdown.
// Its size is bounded: at most graceCap entries, and a fixed array of
// locks whatever tokens are presented.
type graceStore struct {
	// locks serialise refreshes of one token: refreshLock picks one by the
	// token's hash (ADR 0011 §12). Each is a channel of capacity 1, held
	// while it is full, so that a wait for it can end with a context (ADR
	// 0037 §5). locksOnce makes them on first use.
	locksOnce sync.Once
	locks     [refreshLockShards]chan struct{}

	mu     sync.Mutex
	byKey  map[graceKey]*list.Element      // of *graceEntry
	byConn map[int64]map[graceKey]struct{} // connection id -> its keys
	// byPair maps the SHA-256 of an entry's new refresh token to the
	// entry's key.
	byPair map[[sha256.Size]byte]graceKey
	order  list.List // of *graceEntry, oldest first
}

// refreshLock returns the lock that serialises refreshes of the refresh
// token whose SHA-256 is hash: one of 256, chosen by its first byte,
// which is uniform for a SHA-256.
func (g *graceStore) refreshLock(hash [sha256.Size]byte) chan struct{} {
	g.locksOnce.Do(func() {
		for i := range g.locks {
			g.locks[i] = make(chan struct{}, 1)
		}
	})
	return g.locks[hash[0]]
}

// lockRefresh takes the lock of hash (refreshLock) and returns the function
// that releases it, to be called once. When ctx ends first, or has ended
// already, it takes nothing and returns ctx's error (ADR 0037 §5).
func (g *graceStore) lockRefresh(ctx context.Context, hash [sha256.Size]byte) (unlock func(), err error) {
	// select picks at random when both cases are ready.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lock := g.refreshLock(hash)
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// put stores e after the rotation of e.key.hash at now, as ADR 0011 §12
// asks:
//   - the entry whose pair's refresh token is e.key.hash is dropped, since
//     that token has just rotated;
//   - entries expired at now are dropped, and e expires 30 seconds after
//     now, by its timer when nothing drops it earlier (ADR 0037 §1);
//   - when more than graceCap entries remain, the oldest are dropped.
func (g *graceStore) put(e graceEntry, now time.Time) {
	e.expiresAt = now.Add(graceTTL)
	g.mu.Lock()
	defer g.mu.Unlock()
	if k, ok := g.byPair[e.key.hash]; ok {
		g.remove(g.byKey[k])
	}
	for el := g.order.Front(); el != nil; el = g.order.Front() {
		if now.Before(el.Value.(*graceEntry).expiresAt) {
			break
		}
		g.remove(el)
	}
	el := g.insertLocked(e)
	el.Value.(*graceEntry).timer = time.AfterFunc(graceTTL, func() { g.expire(el) })
	for g.order.Len() > graceCap {
		g.remove(g.order.Front())
	}
}

// expire drops el, whose timer fired, if it is still held: an entry that
// has since taken its key is another element and stays.
func (g *graceStore) expire(el *list.Element) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byKey[el.Value.(*graceEntry).key] == el {
		g.remove(el)
	}
}

// get returns the entry of key if it is unexpired at now. An expired
// entry is dropped.
func (g *graceStore) get(key graceKey, now time.Time) (graceEntry, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	el, ok := g.byKey[key]
	if !ok {
		return graceEntry{}, false
	}
	e := el.Value.(*graceEntry)
	if !now.Before(e.expiresAt) {
		g.remove(el)
		return graceEntry{}, false
	}
	return *e, true
}

// insert stores e as it is, replacing an entry under the same key. It
// neither expires nor caps, and arms no timer; put does.
func (g *graceStore) insert(e graceEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.insertLocked(e)
}

// insertLocked is insert with g.mu held. It returns the entry's element.
func (g *graceStore) insertLocked(e graceEntry) *list.Element {
	if g.byKey == nil {
		g.byKey = make(map[graceKey]*list.Element)
		g.byConn = make(map[int64]map[graceKey]struct{})
		g.byPair = make(map[[sha256.Size]byte]graceKey)
	}
	if el, ok := g.byKey[e.key]; ok {
		g.remove(el)
	}
	el := g.order.PushBack(&e)
	g.byKey[e.key] = el
	keys := g.byConn[e.connectionID]
	if keys == nil {
		keys = make(map[graceKey]struct{})
		g.byConn[e.connectionID] = keys
	}
	keys[e.key] = struct{}{}
	g.byPair[e.pair.refreshHash] = e.key
	return el
}

// dropConnection drops every entry of connection id, as revoking it
// requires (ADR 0011 §3 and §12). An id without entries is a no-op.
func (g *graceStore) dropConnection(id int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k := range g.byConn[id] {
		g.remove(g.byKey[k])
	}
}

// remove unlinks el, which must be held, from the order and every index,
// stops its timer and empties its pair, which the stopped timer can keep
// reachable for a while. g.mu must be held.
func (g *graceStore) remove(el *list.Element) {
	e := g.order.Remove(el).(*graceEntry)
	if e.timer != nil {
		e.timer.Stop()
	}
	delete(g.byKey, e.key)
	if keys := g.byConn[e.connectionID]; keys != nil {
		delete(keys, e.key)
		if len(keys) == 0 {
			delete(g.byConn, e.connectionID)
		}
	}
	if k, ok := g.byPair[e.pair.refreshHash]; ok && k == e.key {
		delete(g.byPair, e.pair.refreshHash)
	}
	e.pair = gracePair{}
}
