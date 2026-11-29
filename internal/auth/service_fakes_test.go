package auth_test

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// fakeClock is a clock.Clock that tests move by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// fakeTxState marks a context as inside a fake write transaction.
type fakeTxState struct {
	mu   sync.Mutex
	done bool
}

func (s *fakeTxState) Done() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

// fakeTx is a store.Transactor that counts its Write calls, records each
// call's deadline and runs fn in a context that carries a transaction.
type fakeTx struct {
	mu        sync.Mutex
	writes    int
	deadlines []time.Duration // time left on ctx at each Write; -1 when none
	err       error           // returned by Write without running fn
}

func (t *fakeTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	t.mu.Lock()
	t.writes++
	left := time.Duration(-1)
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	t.deadlines = append(t.deadlines, left)
	err := t.err
	t.mu.Unlock()
	if err != nil {
		return err
	}
	st := &fakeTxState{}
	defer func() {
		st.mu.Lock()
		st.done = true
		st.mu.Unlock()
	}()
	return fn(store.WithTx(ctx, st))
}

func (t *fakeTx) Writes() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.writes
}

func (t *fakeTx) Deadlines() []time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]time.Duration(nil), t.deadlines...)
}

// fakeSessions is an in-memory auth.SessionStore. Writes outside a Write
// fail with store.ErrNoWriteTx, as the SQLite adapter's do.
type fakeSessions struct {
	mu        sync.Mutex
	rows      map[string]auth.Session
	deleted   [][]byte
	createErr error
	readErr   error
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{rows: map[string]auth.Session{}}
}

func (s *fakeSessions) CreateSession(ctx context.Context, sess auth.Session) error {
	if !store.InWrite(ctx) {
		return store.ErrNoWriteTx
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.createErr != nil {
		return s.createErr
	}
	s.rows[string(sess.IDHash)] = sess
	return nil
}

func (s *fakeSessions) SessionByHash(_ context.Context, idHash []byte, now time.Time) (auth.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readErr != nil {
		return auth.Session{}, s.readErr
	}
	sess, ok := s.rows[string(idHash)]
	if !ok || !sess.ExpiresAt.After(now) {
		return auth.Session{}, auth.ErrSessionNotFound
	}
	return sess, nil
}

func (s *fakeSessions) DeleteSession(ctx context.Context, idHash []byte) error {
	if !store.InWrite(ctx) {
		return store.ErrNoWriteTx
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleted = append(s.deleted, bytes.Clone(idHash))
	delete(s.rows, string(idHash))
	return nil
}

func (s *fakeSessions) Put(sess auth.Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[string(sess.IDHash)] = sess
}

func (s *fakeSessions) All() []auth.Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]auth.Session, 0, len(s.rows))
	for _, v := range s.rows {
		out = append(out, v)
	}
	return out
}

func (s *fakeSessions) Has(raw string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.rows[string(auth.HashToken(raw))]
	return ok
}

// authCodeCall is one AuthCodeURL call.
type authCodeCall struct{ state, nonce, verifier string }

// exchangeCall is one Exchange call.
type exchangeCall struct {
	code, verifier, nonce string
	inWrite               bool
	deadlineLeft          time.Duration // -1 when ctx has no deadline
}

// fakeProvider is an auth.IdentityProvider that records its calls.
type fakeProvider struct {
	mu          sync.Mutex
	authURLErr  error
	identity    auth.Identity
	exchangeErr error
	authCalls   []authCodeCall
	exchanges   []exchangeCall

	// When block is set, Exchange sends on entered (buffered, so an
	// unexpected extra call never blocks there) and waits for block to
	// close, ctx to end or blockLimit to pass, whichever comes first; the
	// limit turns a regression into a failure instead of a hang.
	entered chan struct{}
	block   chan struct{}
}

func (p *fakeProvider) AuthCodeURL(_ context.Context, state, nonce, verifier string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.authCalls = append(p.authCalls, authCodeCall{state, nonce, verifier})
	if p.authURLErr != nil {
		return "", p.authURLErr
	}
	return "https://idp.example.test/auth?state=" + state, nil
}

func (p *fakeProvider) Exchange(ctx context.Context, code, verifier, nonce string) (auth.Identity, error) {
	left := time.Duration(-1)
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	p.mu.Lock()
	p.exchanges = append(p.exchanges, exchangeCall{code, verifier, nonce, store.InWrite(ctx), left})
	entered, block := p.entered, p.block
	id, err := p.identity, p.exchangeErr
	p.mu.Unlock()
	if block != nil {
		entered <- struct{}{}
		select {
		case <-block:
		case <-ctx.Done():
			return auth.Identity{}, ctx.Err()
		case <-time.After(blockLimit):
			return auth.Identity{}, errBlockedTooLong
		}
	}
	return id, err
}

func (p *fakeProvider) LastAuth() authCodeCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.authCalls[len(p.authCalls)-1]
}

func (p *fakeProvider) Exchanges() []exchangeCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]exchangeCall(nil), p.exchanges...)
}

var errFake = errors.New("fake failure")

// blockLimit bounds how long a blocking fake Exchange waits.
const blockLimit = 2 * time.Second

var errBlockedTooLong = errors.New("fake exchange blocked too long")
