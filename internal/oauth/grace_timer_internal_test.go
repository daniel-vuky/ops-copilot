package oauth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// TestGraceLeavesMemory: an entry is dropped 30 seconds after its put
// with no other call (ADR 0037 §1).
func TestGraceLeavesMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g graceStore
		first := pairEntry(1, 101, 10, 1)
		g.put(first, time.Now())
		held := g.byKey[first.key].Value.(*graceEntry)
		time.Sleep(10 * time.Second)
		g.put(pairEntry(2, 102, 10, 1), time.Now())

		time.Sleep(20*time.Second - time.Millisecond)
		synctest.Wait()
		if got := graceKeys(t, &g); len(got) != 2 {
			t.Fatalf("entries just before 30 s = %v, want 2", got)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		got := graceKeys(t, &g)
		if _, ok := got[pairEntry(2, 0, 10, 0).key]; len(got) != 1 || !ok {
			t.Errorf("entries at 30 s = %v, want the second only", got)
		}
		if held.pair != (gracePair{}) {
			t.Errorf("the dropped entry still holds its pair")
		}
		checkPairIndex(t, &g)
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := graceKeys(t, &g); len(got) != 0 {
			t.Errorf("entries at 40 s = %v, want none", got)
		}
		checkPairIndex(t, &g)
	})
}

// TestGraceTimerKeepsNewerEntry: the timer of a replaced entry never drops
// the entry that took its key.
func TestGraceTimerKeepsNewerEntry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g graceStore
		old := pairEntry(1, 101, 10, 1)
		g.put(old, time.Now())
		stale := g.byKey[old.key]
		time.Sleep(10 * time.Second)
		g.put(pairEntry(1, 102, 10, 2), time.Now())

		g.expire(stale) // a timer that fired before it could be stopped
		if got := graceKeys(t, &g); len(got) != 1 || got[old.key] != 2 {
			t.Fatalf("entries = %v, want connection 2's", got)
		}
		checkPairIndex(t, &g)

		time.Sleep(20 * time.Second)
		synctest.Wait()
		if got := graceKeys(t, &g); len(got) != 1 {
			t.Errorf("the first entry's timer dropped the second")
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if got := graceKeys(t, &g); len(got) != 0 {
			t.Errorf("entries = %v, want none", got)
		}
	})
}

// TestGraceDropStopsTimer: an entry dropped early leaves no timer armed, and
// holds no pair that the timer could keep reachable.
func TestGraceDropStopsTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g graceStore
		e := pairEntry(1, 101, 10, 1)
		g.put(e, time.Now())
		held := g.byKey[e.key].Value.(*graceEntry)
		g.dropConnection(1)
		if held.timer.Stop() {
			t.Errorf("the timer was still armed")
		}
		if held.pair != (gracePair{}) {
			t.Errorf("the dropped entry still holds its pair")
		}
	})
}

// TestLockRefresh: the wait for a refresh lock ends with the context (ADR
// 0037 §5).
func TestLockRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var g graceStore // the zero value is ready
		var h [32]byte
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		for range 50 { // a free lock is not taken by chance
			if _, err := g.lockRefresh(ended, h); !errors.Is(err, context.Canceled) {
				t.Fatalf("lock with an ended context = %v, want canceled", err)
			}
		}

		unlock, err := g.lockRefresh(t.Context(), h)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		waited := make(chan error, 1)
		go func() {
			_, err := g.lockRefresh(ctx, h)
			waited <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-waited; !errors.Is(err, context.Canceled) {
			t.Errorf("waiter = %v, want canceled", err)
		}
		unlock()
		unlock, err = g.lockRefresh(t.Context(), h)
		if err != nil {
			t.Fatalf("lock after unlock = %v", err)
		}
		unlock()
	})
}

// refreshRepo is a Repository of one public client with one live
// connection and one refresh token.
type refreshRepo struct {
	Repository
	client  Client
	conn    Connection
	tok     Token
	rotated int
}

func (r *refreshRepo) ClientByID(context.Context, string) (Client, bool, error) {
	return r.client, true, nil
}

func (r *refreshRepo) TokenByHash(context.Context, []byte) (Token, bool, error) {
	return r.tok, true, nil
}

func (r *refreshRepo) ConnectionByID(context.Context, int64) (Connection, bool, error) {
	return r.conn, true, nil
}

func (r *refreshRepo) RotateRefresh(context.Context, []byte, time.Time) (bool, error) {
	r.rotated++
	return true, nil
}

func (r *refreshRepo) DeleteAccessTokens(context.Context, int64) error { return nil }
func (r *refreshRepo) InsertToken(context.Context, Token) error        { return nil }

// TestRefreshGivesUpWaiting: a refresh whose request ends while it waits
// for the lock changes nothing, answers server_error, logs at debug and
// does not keep the lock (ADR 0037 §5).
func TestRefreshGivesUpWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		token, err := auth.NewToken()
		if err != nil {
			t.Fatal(err)
		}
		repo := &refreshRepo{
			client: Client{RowID: 1, AuthMethod: AuthNone},
			conn:   Connection{ID: 7, ClientRowID: 1, Email: "ana@example.test", ExpiresAt: now.Add(time.Hour)},
			tok:    Token{ConnectionID: 7, Kind: KindRefresh, ExpiresAt: now.Add(time.Hour)},
		}
		tx := &directTx{}
		var logs bytes.Buffer
		s := NewService(ServiceDeps{
			Repo: repo, Tx: tx, Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
			Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		})
		form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}}
		creds := ClientCredentials{ID: token} // any well-formed id
		unlock, err := s.grace.lockRefresh(t.Context(), [32]byte(auth.HashToken(token)))
		if err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		answered := make(chan *TokenError, 1)
		go func() {
			_, terr := s.Token(ctx, form, creds)
			answered <- terr
		}()
		synctest.Wait()
		cancel()
		if terr := <-answered; terr == nil || terr.Code != "server_error" {
			t.Errorf("answer = %+v, want server_error", terr)
		}
		if tx.writes != 0 || repo.rotated != 0 {
			t.Errorf("writes %d, rotations %d; want none", tx.writes, repo.rotated)
		}
		if l := logs.String(); !strings.Contains(l, "level=DEBUG") || strings.Contains(l, "level=ERROR") {
			t.Errorf("logs %q, want one debug line", l)
		}

		unlock()
		if _, terr := s.Token(t.Context(), form, creds); terr != nil {
			t.Errorf("refresh after it = %+v", terr)
		}
		if repo.rotated != 1 {
			t.Errorf("rotations = %d, want 1", repo.rotated)
		}
	})
}
