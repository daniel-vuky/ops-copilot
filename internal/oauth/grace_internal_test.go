package oauth

import (
	"crypto/sha256"
	"encoding/binary"
	"testing"
	"time"
)

var graceNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// pairEntry returns an entry under the key of old and clientRowID, for
// connection conn, whose pair's refresh token hash is made from next.
func pairEntry(old, next uint32, clientRowID, conn int64) graceEntry {
	var k graceKey
	binary.BigEndian.PutUint32(k.hash[:], old)
	k.clientRowID = clientRowID
	var p [sha256.Size]byte
	binary.BigEndian.PutUint32(p[:], next)
	return graceEntry{key: k, connectionID: conn, pair: gracePair{refreshHash: p}}
}

// checkPairIndex checks that byPair indexes exactly the held entries.
func checkPairIndex(t *testing.T, g *graceStore) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.byPair) != len(g.byKey) {
		t.Errorf("byPair has %d entries, byKey %d", len(g.byPair), len(g.byKey))
	}
	for h, k := range g.byPair {
		el, ok := g.byKey[k]
		if !ok || el.Value.(*graceEntry).pair.refreshHash != h {
			t.Errorf("byPair entry %v does not name a held entry", k)
		}
	}
}

// TestGracePutExpires: an entry is served until 30 seconds after its put,
// and a later put drops the expired ones.
func TestGracePutExpires(t *testing.T) {
	var g graceStore
	a := pairEntry(1, 101, 10, 1)
	g.put(a, graceNow)

	got, ok := g.get(a.key, graceNow.Add(graceTTL-time.Millisecond))
	if !ok || got.connectionID != 1 || !got.expiresAt.Equal(graceNow.Add(graceTTL)) {
		t.Fatalf("get just before expiry = %+v, %v; want the entry", got, ok)
	}
	if _, ok := g.get(pairEntry(1, 0, 11, 0).key, graceNow); ok {
		t.Errorf("get under another client found the entry")
	}

	b := pairEntry(2, 102, 10, 2)
	g.put(b, graceNow.Add(graceTTL)) // a expires at this instant
	if got := graceKeys(t, &g); len(got) != 1 || got[b.key] != 2 {
		t.Errorf("entries after a later put = %v, want only b", got)
	}
	checkPairIndex(t, &g)

	if _, ok := g.get(b.key, graceNow.Add(2*graceTTL)); ok {
		t.Errorf("get at expiry found the entry")
	}
	if got := graceKeys(t, &g); len(got) != 0 {
		t.Errorf("an expired get left %v", got)
	}
	checkPairIndex(t, &g)
}

// TestGracePutDropsRotatedPair: putting the entry for the rotation of a
// pair's refresh token drops the entry that held that pair (ADR 0011
// §12).
func TestGracePutDropsRotatedPair(t *testing.T) {
	var g graceStore
	first := pairEntry(1, 2, 10, 1)  // token 1 rotated into pair 2
	other := pairEntry(7, 8, 10, 3)  // unrelated
	second := pairEntry(2, 3, 10, 1) // token 2 rotated into pair 3
	g.put(first, graceNow)
	g.put(other, graceNow)
	g.put(second, graceNow.Add(time.Second))

	got := graceKeys(t, &g)
	if len(got) != 2 || got[second.key] != 1 || got[other.key] != 3 {
		t.Errorf("entries = %v, want second and other", got)
	}
	checkPairIndex(t, &g)
}

// TestGraceCap: at 10,000 entries a put drops the oldest (ADR 0011 §12).
func TestGraceCap(t *testing.T) {
	var g graceStore
	for i := range graceCap {
		g.put(pairEntry(uint32(i), uint32(graceCap+i), 10, int64(i%7)), graceNow)
	}
	if n := g.order.Len(); n != graceCap {
		t.Fatalf("entries = %d, want %d", n, graceCap)
	}
	g.put(pairEntry(1<<31, 1<<30, 10, 99), graceNow)
	got := graceKeys(t, &g)
	if len(got) != graceCap {
		t.Errorf("entries = %d, want %d", len(got), graceCap)
	}
	if _, ok := got[pairEntry(0, 0, 10, 0).key]; ok {
		t.Errorf("the oldest entry was kept")
	}
	for _, i := range []uint32{1, graceCap - 1} {
		if _, ok := got[pairEntry(i, 0, 10, 0).key]; !ok {
			t.Errorf("entry %d was dropped", i)
		}
	}
	if _, ok := got[pairEntry(1<<31, 0, 10, 0).key]; !ok {
		t.Errorf("the new entry was not kept")
	}
	checkPairIndex(t, &g)
}

// TestGraceDropConnectionKeepsPairIndex: dropping a connection's entries
// also drops them from the pair index.
func TestGraceDropConnectionKeepsPairIndex(t *testing.T) {
	var g graceStore
	g.put(pairEntry(1, 2, 10, 1), graceNow)
	g.put(pairEntry(5, 6, 10, 2), graceNow)
	g.dropConnection(1)
	checkPairIndex(t, &g)
	// Token 2's rotation finds no entry to drop, and keeps connection 2's.
	g.put(pairEntry(2, 3, 10, 1), graceNow)
	if got := graceKeys(t, &g); len(got) != 2 {
		t.Errorf("entries = %v, want 2", got)
	}
	checkPairIndex(t, &g)
}

// TestRefreshLockShards: the locks are a fixed 256, picked by the token
// hash's first byte, so the same token always gets the same lock and no
// token adds memory (ADR 0011 §12).
func TestRefreshLockShards(t *testing.T) {
	var g graceStore
	if n := len(g.locks); n != 256 {
		t.Fatalf("locks = %d, want 256", n)
	}
	seen := make(map[any]struct{})
	for i := range 256 {
		var h [sha256.Size]byte
		h[0] = byte(i)
		h[1] = 0xff
		l := g.refreshLock(h)
		h[1] = 0x00
		if g.refreshLock(h) != l {
			t.Errorf("hashes with first byte %d got different locks", i)
		}
		seen[l] = struct{}{}
	}
	if len(seen) != 256 {
		t.Errorf("distinct locks = %d, want 256", len(seen))
	}
}
