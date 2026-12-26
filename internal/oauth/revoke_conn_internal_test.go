package oauth

import (
	"context"
	"errors"
	"testing"
	"time"
)

// insert stores e with no expiry and no timer.
func (g *graceStore) insert(e graceEntry) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.insertLocked(e)
}

// graceFor returns a grace entry of connection conn under a key made from
// b and clientRowID.
func graceFor(b byte, clientRowID, conn int64) graceEntry {
	var k graceKey
	k.hash[0] = b
	k.clientRowID = clientRowID
	return graceEntry{key: k, connectionID: conn}
}

// graceKeys returns the keys held, and checks that both indexes agree.
func graceKeys(t *testing.T, g *graceStore) map[graceKey]int64 {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	got := make(map[graceKey]int64)
	for k, el := range g.byKey {
		e := el.Value.(*graceEntry)
		if e.key != k {
			t.Errorf("entry under %v has key %v", k, e.key)
		}
		if _, ok := g.byConn[e.connectionID][k]; !ok {
			t.Errorf("entry %v is missing from the connection index", k)
		}
		got[k] = e.connectionID
	}
	n := 0
	for conn, keys := range g.byConn {
		if len(keys) == 0 {
			t.Errorf("connection %d has an empty index", conn)
		}
		n += len(keys)
	}
	if n != len(got) || g.order.Len() != len(got) {
		t.Errorf("index sizes: byKey %d, byConn %d, order %d", len(got), n, g.order.Len())
	}
	return got
}

func TestGraceDropConnection(t *testing.T) {
	var g graceStore // the zero value is ready
	g.dropConnection(1)

	a, b, c := graceFor(1, 10, 1), graceFor(2, 10, 1), graceFor(3, 11, 2)
	// The same hash under another client is another entry.
	d := graceFor(1, 11, 2)
	for _, e := range []graceEntry{a, b, c, d} {
		g.insert(e)
	}
	if got := graceKeys(t, &g); len(got) != 4 {
		t.Fatalf("entries = %v, want 4", got)
	}

	g.dropConnection(1)
	got := graceKeys(t, &g)
	if len(got) != 2 || got[c.key] != 2 || got[d.key] != 2 {
		t.Errorf("entries after dropping connection 1 = %v, want c and d", got)
	}
	g.dropConnection(1)
	g.dropConnection(99)
	if got := graceKeys(t, &g); len(got) != 2 {
		t.Errorf("entries = %v, want 2", got)
	}
	g.dropConnection(2)
	if got := graceKeys(t, &g); len(got) != 0 {
		t.Errorf("entries = %v, want none", got)
	}
}

// TestGraceInsertReplaces: inserting a key again replaces its entry and
// moves it between connection indexes.
func TestGraceInsertReplaces(t *testing.T) {
	var g graceStore
	g.insert(graceFor(1, 10, 1))
	g.insert(graceFor(1, 10, 2))
	got := graceKeys(t, &g)
	if len(got) != 1 || got[graceFor(1, 10, 0).key] != 2 {
		t.Errorf("entries = %v, want one of connection 2", got)
	}
	g.dropConnection(1)
	if got := graceKeys(t, &g); len(got) != 1 {
		t.Errorf("dropping the old connection removed the replaced entry: %v", got)
	}
}

// revokeRepo is a Repository that records RevokeConnection.
type revokeRepo struct {
	Repository
	ids []int64
	ats []time.Time
	err error
}

func (r *revokeRepo) RevokeConnection(_ context.Context, id int64, at time.Time) error {
	r.ids = append(r.ids, id)
	r.ats = append(r.ats, at)
	return r.err
}

// directTx is a Transactor whose Write runs fn at once.
type directTx struct{ writes int }

func (d *directTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	d.writes++
	return fn(ctx)
}

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

func TestRevokeConnection(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, storeErr := range []error{nil, errors.New("disk on fire")} {
		repo := &revokeRepo{err: storeErr}
		tx := &directTx{}
		// The clock is elsewhere: the caller's time is the one written.
		s := NewService(ServiceDeps{Repo: repo, Tx: tx, Clock: fixedClock{now.Add(time.Hour)}})
		s.grace.insert(graceFor(1, 10, 7))
		s.grace.insert(graceFor(2, 10, 8))

		err := s.revokeConnection(t.Context(), 7, now)
		if !errors.Is(err, storeErr) || (storeErr == nil) != (err == nil) {
			t.Errorf("revokeConnection = %v, want %v", err, storeErr)
		}
		if tx.writes != 1 || len(repo.ids) != 1 || repo.ids[0] != 7 || !repo.ats[0].Equal(now) {
			t.Errorf("writes %d, RevokeConnection(%v, %v); want one write revoking 7 at %v",
				tx.writes, repo.ids, repo.ats, now)
		}
		// The grace entries of 7 go even when the store fails: a pair is
		// never served for a connection being revoked.
		got := graceKeys(t, &s.grace)
		if len(got) != 1 || got[graceFor(2, 10, 0).key] != 8 {
			t.Errorf("grace entries = %v, want only connection 8's", got)
		}
	}
}
