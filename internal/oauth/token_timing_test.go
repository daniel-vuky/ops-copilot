package oauth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// outerTx is a Transactor that counts the outermost Writes and moves the
// clock by wait before each of them, as a wait for the writer does. A
// nested Write passes through.
type outerTx struct {
	store.Transactor
	clock  *fakeClock
	wait   time.Duration
	writes int
}

func (x *outerTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	if !store.InWrite(ctx) {
		x.writes++
		x.clock.Advance(x.wait)
	}
	return x.Transactor.Write(ctx, fn)
}

// newTxEnv is newEnv with e.svc on an outerTx.
func newTxEnv(t *testing.T) (*env, *outerTx) {
	t.Helper()
	e := newEnv(t)
	tx := &outerTx{Transactor: e.db, clock: e.clock}
	e.svc = oauth.NewService(oauth.ServiceDeps{
		Repo: e.store, Tx: tx, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
		Logger:    slog.New(slog.DiscardHandler),
	})
	return e, tx
}

// connectionOf returns the connection the token of value belongs to.
func connectionOf(t *testing.T, e *env, value string) oauth.Connection {
	t.Helper()
	tok, ok := storedToken(t, e, value)
	if !ok {
		t.Fatalf("the token is gone")
	}
	conn, ok, err := e.store.ConnectionByID(t.Context(), tok.ConnectionID)
	if err != nil || !ok {
		t.Fatalf("ConnectionByID = %v, %v", ok, err)
	}
	return conn
}

// TestTimesOfTheTransaction: the times stored and expires_in come from a
// clock read inside the write transaction, not before the wait for the
// writer (ADR 0037 §2).
func TestTimesOfTheTransaction(t *testing.T) {
	const wait = 20 * time.Second

	t.Run("allow", func(t *testing.T) {
		e, tx := newTxEnv(t)
		id := registerPublic(t, e, "Test app", authRedirect)
		tx.wait = wait
		code := issueCode(t, e, id)
		c, _, err := e.store.CodeByHash(t.Context(), auth.HashToken(code))
		if err != nil {
			t.Fatal(err)
		}
		if at := e.clock.Now(); !c.CreatedAt.Equal(at) || !c.ExpiresAt.Equal(at.Add(10*time.Minute)) {
			t.Errorf("code times = %v, %v; want %v and 10 minutes later", c.CreatedAt, c.ExpiresAt, at)
		}
	})

	t.Run("exchange", func(t *testing.T) {
		e, tx := newTxEnv(t)
		id := registerPublic(t, e, "Test app", authRedirect)
		code := issueCode(t, e, id)
		tx.wait = wait
		resp, terr := e.svc.Token(t.Context(), exchangeForm(code), public(id))
		if terr != nil {
			t.Fatalf("Token = %+v", terr)
		}
		at := e.clock.Now()
		access, _ := storedToken(t, e, resp.AccessToken)
		if !access.CreatedAt.Equal(at) || !access.ExpiresAt.Equal(at.Add(time.Hour)) || resp.ExpiresIn != 3600 {
			t.Errorf("access token = %v to %v, expires_in %d; want an hour from %v",
				access.CreatedAt, access.ExpiresAt, resp.ExpiresIn, at)
		}
		c, _, err := e.store.CodeByHash(t.Context(), auth.HashToken(code))
		if err != nil || c.UsedAt == nil || !c.UsedAt.Equal(at) {
			t.Errorf("used_at = %v (%v), want %v", c.UsedAt, err, at)
		}
	})

	t.Run("refresh", func(t *testing.T) {
		e, tx := newTxEnv(t)
		id, first := connect(t, e)
		tx.wait = wait
		second := refresh(t, e.svc, id, first.RefreshToken)
		at := e.clock.Now()
		old, _ := storedToken(t, e, first.RefreshToken)
		if old.RotatedAt == nil || !old.RotatedAt.Equal(at) {
			t.Errorf("rotated_at = %v, want %v", old.RotatedAt, at)
		}
		access, _ := storedToken(t, e, second.AccessToken)
		if !access.ExpiresAt.Equal(at.Add(time.Hour)) || second.ExpiresIn != 3600 {
			t.Errorf("access token ends %v, expires_in %d; want an hour from %v", access.ExpiresAt, second.ExpiresIn, at)
		}
	})

	t.Run("revoke", func(t *testing.T) {
		e, tx := newTxEnv(t)
		id, first := connect(t, e)
		tx.wait = wait
		if terr := e.svc.Revoke(t.Context(), first.AccessToken, public(id)); terr != nil {
			t.Fatalf("Revoke = %+v", terr)
		}
		if n := e.count(t, "SELECT count(*) FROM oauth_connections WHERE revoked_at = ?",
			e.clock.Now().UnixMilli()); n != 1 {
			t.Errorf("connections revoked at the transaction's time = %d, want 1", n)
		}
	})

	t.Run("a pending request that expires during the wait", func(t *testing.T) {
		e, tx := newTxEnv(t)
		reqID := pendingRequest(t, e.svc, registerPublic(t, e, "Test app", authRedirect))
		e.clock.Advance(10*time.Minute - time.Second)
		tx.wait = wait
		wantPage(t, e.svc.Decide(t.Context(), reqID, ana, true), oauth.PageExpired)
		if n := e.count(t, "SELECT count(*) FROM oauth_codes"); n != 0 {
			t.Errorf("codes stored = %d, want 0", n)
		}
	})

	t.Run("a code that expires during the wait", func(t *testing.T) {
		e, tx := newTxEnv(t)
		id := registerPublic(t, e, "Test app", authRedirect)
		code := issueCode(t, e, id)
		e.clock.Advance(10*time.Minute - time.Second)
		tx.wait = wait
		_, terr := e.svc.Token(t.Context(), exchangeForm(code), public(id))
		wantTokenError(t, terr, "invalid_grant")
	})

	t.Run("a refresh token that expires during the wait", func(t *testing.T) {
		e, tx := newTxEnv(t)
		id, first := connect(t, e)
		e.clock.Advance(30*24*time.Hour - time.Second)
		tx.wait = wait
		_, terr := e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(id))
		wantTokenError(t, terr, "invalid_grant")
		wantRotated(t, e, first.RefreshToken, false)
	})
}

// TestRefreshRetryJudgedByArrival: whether a rotated token came within its
// 30 seconds is judged by when the request arrived, so a wait for the
// writer never turns a retry into a reuse; the pair itself is served only
// while it is held (ADR 0037 §2).
func TestRefreshRetryJudgedByArrival(t *testing.T) {
	tests := []struct {
		name            string
		rotateWait      time.Duration // the rotating refresh's own wait
		arrive, wait    time.Duration // after the rotation, after the arrival
		served, revoked bool
	}{
		{name: "in time", arrive: 25 * time.Second, served: true},
		{name: "in time, still held after the wait", arrive: 20 * time.Second, wait: 5 * time.Second, served: true},
		{name: "in time, gone after the wait", arrive: 25 * time.Second, wait: 10 * time.Second},
		{name: "last instant, gone after the wait", arrive: 30*time.Second - time.Millisecond, wait: time.Millisecond},
		{name: "in time after a rotation that waited", rotateWait: 20 * time.Second, arrive: 25 * time.Second, served: true},
		{name: "too late", arrive: 30 * time.Second, revoked: true},
		{name: "too late, after a wait", arrive: 30 * time.Second, wait: 5 * time.Second, revoked: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, tx := newTxEnv(t)
			id, first := connect(t, e)
			tx.wait = tt.rotateWait
			second := refresh(t, e.svc, id, first.RefreshToken)
			e.clock.Advance(tt.arrive)
			tx.wait = tt.wait

			resp, terr := e.svc.Token(t.Context(), refreshForm(first.RefreshToken), public(id))
			if tt.served {
				if terr != nil || resp.RefreshToken != second.RefreshToken || resp.AccessToken != second.AccessToken {
					t.Errorf("retry got another answer than the pair (error %+v)", terr)
				}
			} else {
				wantTokenError(t, terr, "invalid_grant")
			}
			if n := revokedConnections(t, e); (n == 1) != tt.revoked {
				t.Errorf("revoked connections = %d, want revoked %v", n, tt.revoked)
			}
			if n := e.count(t, "SELECT count(*) FROM oauth_connections WHERE revoked_at = ?",
				e.clock.Now().UnixMilli()); (n == 1) != tt.revoked {
				t.Errorf("connections revoked at the transaction's time = %d, want revoked %v", n, tt.revoked)
			}
			if _, ok := storedToken(t, e, second.RefreshToken); ok == tt.revoked {
				t.Errorf("the pair's refresh token is stored: %v, want %v", ok, !tt.revoked)
			}
		})
	}
}

// cleanUp moves the clock past the code's expiry and its 10 minutes, runs
// the cleanup job and checks that code is gone.
func cleanUp(t *testing.T, e *env, code string) {
	t.Helper()
	e.clock.Advance(21 * time.Minute)
	if err := e.svc.CleanupKind().Handler(t.Context(), jobs.Job{Kind: oauth.KindCleanup, Attempt: 1}); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, found, err := e.store.CodeByHash(t.Context(), auth.HashToken(code)); err != nil || found {
		t.Fatalf("CodeByHash after cleanup = %v, %v; want gone", found, err)
	}
}

// TestCodeReuseAfterCleanup: a code used again after its row was deleted
// still revokes the connection made from it, for the client it was issued
// to only (ADR 0037 §3).
func TestCodeReuseAfterCleanup(t *testing.T) {
	e, _ := newTxEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	code := issueCode(t, e, id)
	first, terr := e.svc.Token(t.Context(), exchangeForm(code), public(id))
	if terr != nil {
		t.Fatalf("Token = %+v", terr)
	}
	other := connectClient(t, e, id, public(id))
	stranger := registerPublic(t, e, "Stranger", authRedirect)
	cleanUp(t, e, code)
	refresh(t, e.svc, id, first.RefreshToken)

	_, terr = e.svc.Token(t.Context(), exchangeForm(code), public(stranger))
	wantTokenError(t, terr, "invalid_grant")
	if n := revokedConnections(t, e); n != 0 {
		t.Fatalf("another client revoked %d connections", n)
	}
	if n := oauth.GraceLen(e.svc); n != 1 {
		t.Fatalf("grace entries = %d, want 1", n)
	}

	_, terr = e.svc.Token(t.Context(), exchangeForm(code), public(id))
	wantTokenError(t, terr, "invalid_grant")
	conn, found, err := e.store.ConnectionByCode(t.Context(), auth.HashToken(code))
	if err != nil || !found || conn.RevokedAt == nil || !conn.RevokedAt.Equal(e.clock.Now()) {
		t.Errorf("connection = %+v (%v, %v), want it revoked now", conn, found, err)
	}
	if n := e.count(t, "SELECT count(*) FROM oauth_tokens WHERE connection_id = ?", conn.ID); n != 0 {
		t.Errorf("tokens = %d, want 0", n)
	}
	if n := oauth.GraceLen(e.svc); n != 0 {
		t.Errorf("grace entries = %d, want 0", n)
	}
	if c := connectionOf(t, e, other.RefreshToken); c.RevokedAt != nil {
		t.Errorf("another connection of the client was revoked")
	}
}

// TestUnknownTakesNoWriter: an unknown or foreign code or token is
// answered as before, without a write transaction (ADR 0037 §4). A good
// request opens one.
func TestUnknownTakesNoWriter(t *testing.T) {
	e, tx := newTxEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	oldCode := issueCode(t, e, id)
	if _, terr := e.svc.Token(t.Context(), exchangeForm(oldCode), public(id)); terr != nil {
		t.Fatalf("Token = %+v", terr)
	}
	cleanUp(t, e, oldCode)
	pair := connectClient(t, e, id, public(id))
	code := issueCode(t, e, id)
	stranger := registerPublic(t, e, "Stranger", authRedirect)
	unknown, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name string
		form url.Values
		as   string
	}{
		{"unknown code", exchangeForm(unknown), id},
		{"foreign code", exchangeForm(code), stranger},
		{"foreign code after cleanup", exchangeForm(oldCode), stranger},
		{"unknown refresh token", refreshForm(unknown), id},
		{"foreign refresh token", refreshForm(pair.RefreshToken), stranger},
		{"access token at refresh", refreshForm(pair.AccessToken), id},
	} {
		tx.writes = 0
		_, terr := e.svc.Token(t.Context(), tt.form, public(tt.as))
		wantTokenError(t, terr, "invalid_grant")
		if tx.writes != 0 {
			t.Errorf("%s: %d write transactions, want 0", tt.name, tx.writes)
		}
	}
	for name, token := range map[string]string{"unknown": unknown, "foreign": pair.RefreshToken} {
		tx.writes = 0
		if terr := e.svc.Revoke(t.Context(), token, public(stranger)); terr != nil {
			t.Errorf("revoke %s token = %+v, want success", name, terr)
		}
		if tx.writes != 0 {
			t.Errorf("revoke %s token: %d write transactions, want 0", name, tx.writes)
		}
	}
	if n := revokedConnections(t, e); n != 0 {
		t.Errorf("revoked connections = %d, want 0", n)
	}
	if codeUsed(t, e, code) {
		t.Errorf("a foreign exchange used the code")
	}

	tx.writes = 0
	if _, terr := e.svc.Token(t.Context(), exchangeForm(code), public(id)); terr != nil {
		t.Errorf("exchange = %+v", terr)
	}
	next := refresh(t, e.svc, id, pair.RefreshToken)
	if terr := e.svc.Revoke(t.Context(), next.RefreshToken, public(id)); terr != nil {
		t.Errorf("Revoke = %+v", terr)
	}
	if tx.writes != 3 {
		t.Errorf("a good exchange, refresh and revocation took %d write transactions, want 3", tx.writes)
	}
}

// faultRepo is a Repository whose read named fail fails outside a Write,
// as a reader connection can, or with inWrite inside one.
type faultRepo struct {
	oauth.Repository
	fail    string
	inWrite bool
}

func (r faultRepo) err(ctx context.Context, name string) error {
	if name == r.fail && store.InWrite(ctx) == r.inWrite {
		return errors.New("disk on fire")
	}
	return nil
}

func (r faultRepo) TokenByHash(ctx context.Context, hash []byte) (oauth.Token, bool, error) {
	if err := r.err(ctx, "token"); err != nil {
		return oauth.Token{}, false, err
	}
	return r.Repository.TokenByHash(ctx, hash)
}

func (r faultRepo) ConnectionByID(ctx context.Context, id int64) (oauth.Connection, bool, error) {
	if err := r.err(ctx, "connection"); err != nil {
		return oauth.Connection{}, false, err
	}
	return r.Repository.ConnectionByID(ctx, id)
}

func (r faultRepo) CodeByHash(ctx context.Context, hash []byte) (oauth.Code, bool, error) {
	if err := r.err(ctx, "code"); err != nil {
		return oauth.Code{}, false, err
	}
	return r.Repository.CodeByHash(ctx, hash)
}

func (r faultRepo) ConnectionByCode(ctx context.Context, hash []byte) (oauth.Connection, bool, error) {
	if err := r.err(ctx, "connection by code"); err != nil {
		return oauth.Connection{}, false, err
	}
	return r.Repository.ConnectionByCode(ctx, hash)
}

// claimingRepo is a Repository that reports every code and connection as
// client's outside a Write, so that the lookup lets client through and only
// the checks inside the transaction are left.
type claimingRepo struct {
	oauth.Repository
	client int64
}

func (r claimingRepo) CodeByHash(ctx context.Context, hash []byte) (oauth.Code, bool, error) {
	c, found, err := r.Repository.CodeByHash(ctx, hash)
	if !store.InWrite(ctx) {
		c.ClientRowID = r.client
	}
	return c, found, err
}

func (r claimingRepo) ConnectionByID(ctx context.Context, id int64) (oauth.Connection, bool, error) {
	c, found, err := r.Repository.ConnectionByID(ctx, id)
	if !store.InWrite(ctx) {
		c.ClientRowID = r.client
	}
	return c, found, err
}

func (r claimingRepo) ConnectionByCode(ctx context.Context, hash []byte) (oauth.Connection, bool, error) {
	c, found, err := r.Repository.ConnectionByCode(ctx, hash)
	if !store.InWrite(ctx) {
		c.ClientRowID = r.client
	}
	return c, found, err
}

// TestTransactionDecides: what the lookup found decides nothing; the write
// transaction checks the client again (ADR 0037 §4).
func TestTransactionDecides(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	oldCode := issueCode(t, e, id)
	if _, terr := e.svc.Token(t.Context(), exchangeForm(oldCode), public(id)); terr != nil {
		t.Fatalf("Token = %+v", terr)
	}
	cleanUp(t, e, oldCode)
	pair := connectClient(t, e, id, public(id))
	code := issueCode(t, e, id)
	stranger := registerPublic(t, e, "Stranger", authRedirect)
	tx := &outerTx{Transactor: e.db, clock: e.clock}
	svc := oauth.NewService(oauth.ServiceDeps{
		Repo: claimingRepo{e.store, e.client(t, stranger).RowID}, Tx: tx, Clock: e.clock, PublicURL: testPublicURL,
		Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
		Logger:    slog.New(slog.DiscardHandler),
	})

	for _, form := range []url.Values{exchangeForm(code), exchangeForm(oldCode), refreshForm(pair.RefreshToken)} {
		_, terr := svc.Token(t.Context(), form, public(stranger))
		wantTokenError(t, terr, "invalid_grant")
	}
	if terr := svc.Revoke(t.Context(), pair.RefreshToken, public(stranger)); terr != nil {
		t.Errorf("Revoke = %+v, want success", terr)
	}
	if tx.writes != 4 {
		t.Fatalf("write transactions = %d, want 4: the lookup answered", tx.writes)
	}
	if n := revokedConnections(t, e); n != 0 {
		t.Errorf("revoked connections = %d, want 0", n)
	}
	if codeUsed(t, e, code) {
		t.Errorf("a foreign exchange used the code")
	}
	wantRotated(t, e, pair.RefreshToken, false)
}

// TestLookupFailure: a read that fails, in the lookup or in the
// transaction after it, answers server_error, never "unknown" (ADR 0037
// §4), changes nothing and logs no code, token, client or person.
func TestLookupFailure(t *testing.T) {
	e := newEnv(t)
	id := registerPublic(t, e, "Test app", authRedirect)
	oldCode := issueCode(t, e, id)
	if _, terr := e.svc.Token(t.Context(), exchangeForm(oldCode), public(id)); terr != nil {
		t.Fatalf("Token = %+v", terr)
	}
	cleanUp(t, e, oldCode)
	pair := connectClient(t, e, id, public(id))
	code := issueCode(t, e, id)

	exchange := func(code string) func(*oauth.Service) *oauth.TokenError {
		return func(s *oauth.Service) *oauth.TokenError {
			_, terr := s.Token(t.Context(), exchangeForm(code), public(id))
			return terr
		}
	}
	refreshing := func(s *oauth.Service) *oauth.TokenError {
		_, terr := s.Token(t.Context(), refreshForm(pair.RefreshToken), public(id))
		return terr
	}
	revoking := func(s *oauth.Service) *oauth.TokenError {
		return s.Revoke(t.Context(), pair.RefreshToken, public(id))
	}
	for _, tt := range []struct {
		name, fail string
		call       func(*oauth.Service) *oauth.TokenError
	}{
		{"exchange", "code", exchange(code)},
		{"exchange after cleanup", "connection by code", exchange(oldCode)},
		{"refresh", "token", refreshing},
		{"refresh", "connection", refreshing},
		{"revoke", "token", revoking},
		{"revoke", "connection", revoking},
	} {
		for _, inWrite := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, %s, in Write %v", tt.name, tt.fail, inWrite), func(t *testing.T) {
				var logs bytes.Buffer
				svc := oauth.NewService(oauth.ServiceDeps{
					Repo: faultRepo{e.store, tt.fail, inWrite}, Tx: e.db, Clock: e.clock, PublicURL: testPublicURL,
					Allowlist: auth.NewAllowlist([]string{"ana@example.test"}, nil, nil),
					Logger:    slog.New(slog.NewTextHandler(&logs, nil)),
				})
				wantTokenError(t, tt.call(svc), "server_error")
				if !strings.Contains(logs.String(), "disk on fire") || !strings.Contains(logs.String(), "level=ERROR") {
					t.Errorf("logs %q do not record the store error at error level", logs.String())
				}
				for _, secret := range []string{code, oldCode, pair.RefreshToken, id, "ana@example.test"} {
					if strings.Contains(logs.String(), secret) {
						t.Errorf("logs hold a secret: %s", logs.String())
					}
				}
			})
		}
	}
	if n := revokedConnections(t, e); n != 0 {
		t.Errorf("revoked connections = %d, want 0", n)
	}
	if codeUsed(t, e, code) {
		t.Errorf("a failed exchange used the code")
	}
	wantRotated(t, e, pair.RefreshToken, false)
}
