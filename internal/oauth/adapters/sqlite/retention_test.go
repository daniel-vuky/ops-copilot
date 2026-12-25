package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testBefore is the "before" of the retention tests.
var testBefore = testNow.Add(-30 * 24 * time.Hour)

// deleteFunc is the shape of the retention deletes (ADR 0032 decision 1).
type deleteFunc func(ctx context.Context, before time.Time, limit int) (int, error)

// runDelete runs fn in its own Write. The Write commits even when fn
// fails, so a test sees what fn deleted before its error.
func runDelete(t *testing.T, db *platformsqlite.DB, fn deleteFunc, before time.Time, limit int) (int, error) {
	t.Helper()
	var (
		n     int
		fnErr error
	)
	err := db.Write(t.Context(), func(ctx context.Context) error {
		n, fnErr = fn(ctx, before, limit)
		return nil
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	return n, fnErr
}

// assertDeletes runs fn in its own Write and checks its count.
func assertDeletes(t *testing.T, db *platformsqlite.DB, fn deleteFunc, before time.Time, limit, want int) {
	t.Helper()
	if n, err := runDelete(t, db, fn, before, limit); err != nil || n != want {
		t.Errorf("delete with limit %d = %d, %v, want %d", limit, n, err, want)
	}
}

// assertRefusals checks that fn fails outside a Write, without a before
// and with a limit below 1.
func assertRefusals(t *testing.T, db *platformsqlite.DB, fn deleteFunc, before time.Time) {
	t.Helper()
	if n, err := fn(t.Context(), before, 10); !errors.Is(err, store.ErrNoWriteTx) || n != 0 {
		t.Errorf("outside a Write = %d, %v, want ErrNoWriteTx", n, err)
	}
	if n, err := runDelete(t, db, fn, time.Time{}, 10); err == nil || n != 0 {
		t.Errorf("zero before = %d, %v, want an error", n, err)
	}
	// SQLite reads a negative LIMIT as no limit at all.
	for _, limit := range []int{0, -1} {
		if n, err := runDelete(t, db, fn, before, limit); err == nil || n != 0 {
			t.Errorf("limit %d = %d, %v, want an error", limit, n, err)
		}
	}
}

// assertPlan checks that every part is in the plan of query and that the
// plan never scans table and never sorts.
func assertPlan(t *testing.T, db *platformsqlite.DB, query, table string, parts ...string) {
	t.Helper()
	rows, err := db.Reader().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, testBefore, 500)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var lines []string
	for rows.Next() {
		var (
			id, parent, unused int64
			detail             string
		)
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain: %v", err)
	}
	plan := strings.Join(lines, "\n")
	t.Logf("plan:\n%s", plan)
	for _, part := range parts {
		if !strings.Contains(plan, part) {
			t.Errorf("plan lacks %q:\n%s", part, plan)
		}
	}
	if strings.Contains(plan, "SCAN "+table) {
		t.Errorf("plan scans %s:\n%s", table, plan)
	}
	if strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("plan sorts:\n%s", plan)
	}
}

// endedConnection creates a connection of client that expires at expires
// and, unless revoked is nil, was revoked at *revoked.
func endedConnection(t *testing.T, db *platformsqlite.DB, st *Store, client int64, name string,
	expires time.Time, revoked *time.Time,
) int64 {
	t.Helper()
	c := newConnection(newCode(name, client, testBefore.Add(-60*24*time.Hour)))
	c.ExpiresAt = expires
	id := createConnection(t, db, st, c)
	if revoked != nil {
		mustWrite(t, db, func(ctx context.Context) error { return st.RevokeConnection(ctx, id, *revoked) })
	}
	return id
}

// assertConnectionStays checks whether connection id is still stored.
func assertConnectionStays(t *testing.T, st *Store, name string, id int64, want bool) {
	t.Helper()
	if _, ok, err := st.ConnectionByID(t.Context(), id); ok != want || err != nil {
		t.Errorf("connection %q present = %v, %v, want %v", name, ok, err, want)
	}
}

// expiringToken stores a token of conn that expires at expires.
func expiringToken(t *testing.T, db *platformsqlite.DB, st *Store, name string, conn int64, kind oauth.TokenKind,
	expires time.Time,
) {
	t.Helper()
	tok := newToken(name, conn, kind)
	tok.CreatedAt = testBefore.Add(-60 * 24 * time.Hour)
	tok.ExpiresAt = expires
	insertToken(t, db, st, tok)
}

// assertTokenStays checks whether the token named name is still stored.
func assertTokenStays(t *testing.T, st *Store, name string, want bool) {
	t.Helper()
	if _, ok, err := st.TokenByHash(t.Context(), auth.HashToken("token:"+name)); ok != want || err != nil {
		t.Errorf("token %q present = %v, %v, want %v", name, ok, err, want)
	}
}

func TestDeleteEndedConnectionsBoundary(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	older, live := testBefore.Add(-time.Millisecond), testNow.Add(time.Hour)
	conns := []struct {
		name    string
		expires time.Time
		revoked *time.Time
		stays   bool
		id      int64
	}{
		{name: "expired 1 ms older", expires: older},
		{name: "expired at before", expires: testBefore, stays: true},
		{name: "revoked 1 ms older", expires: live, revoked: ptr(older)},
		{name: "revoked at before", expires: live, revoked: ptr(testBefore), stays: true},
		{name: "expired and revoked", expires: older, revoked: ptr(older)},
		{name: "live", expires: live, stays: true},
	}
	for i := range conns {
		c := &conns[i]
		c.id = endedConnection(t, db, st, client, c.name, c.expires, c.revoked)
	}

	assertDeletes(t, db, st.DeleteEndedConnections, testBefore, 500, 3)

	for _, c := range conns {
		assertConnectionStays(t, st, c.name, c.id, c.stays)
	}
}

func TestDeleteEndedConnectionsLimit(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	older, live := testBefore.Add(-time.Hour), testNow.Add(time.Hour)
	endedConnection(t, db, st, client, "expired", older, nil)
	endedConnection(t, db, st, client, "revoked", live, ptr(older))
	endedConnection(t, db, st, client, "both", older, ptr(older))

	for _, want := range []int{2, 1, 0} {
		assertDeletes(t, db, st.DeleteEndedConnections, testBefore, 2, want)
	}
}

// TestDeleteEndedConnectionsCascade checks what goes with a connection:
// its tokens, even unexpired ones, uncounted; its client stays.
func TestDeleteEndedConnectionsCascade(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	live := testNow.Add(time.Hour)
	ended := endedConnection(t, db, st, client, "ended", testBefore.Add(-time.Hour), nil)
	kept := endedConnection(t, db, st, client, "kept", live, nil)
	expiringToken(t, db, st, "ended-access", ended, oauth.KindAccess, live)
	expiringToken(t, db, st, "ended-refresh", ended, oauth.KindRefresh, live)
	expiringToken(t, db, st, "kept-refresh", kept, oauth.KindRefresh, live)

	assertDeletes(t, db, st.DeleteEndedConnections, testBefore, 500, 1)

	assertConnectionStays(t, st, "ended", ended, false)
	assertConnectionStays(t, st, "kept", kept, true)
	assertTokenStays(t, st, "ended-access", false)
	assertTokenStays(t, st, "ended-refresh", false)
	assertTokenStays(t, st, "kept-refresh", true)
	if _, ok, err := st.ClientByRowID(t.Context(), client); !ok || err != nil {
		t.Errorf("client present = %v, %v, want true", ok, err)
	}
}

func TestDeleteEndedConnectionsRefusals(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	id := endedConnection(t, db, st, client, "expired", testBefore.Add(-time.Hour), nil)
	assertRefusals(t, db, st.DeleteEndedConnections, testBefore)
	assertConnectionStays(t, st, "expired", id, true)
}

func TestDeleteEndedConnectionsPlan(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	assertPlan(t, db, deleteEndedConnections, "oauth_connections",
		"MULTI-INDEX OR", "oauth_connections_expiry (expires_at<?)", "oauth_connections_revoked (revoked_at<?)")
}

func TestDeleteExpiredTokensBoundary(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	f := newFixture(t, db, st, "a")
	for _, kind := range []oauth.TokenKind{oauth.KindAccess, oauth.KindRefresh} {
		expiringToken(t, db, st, string(kind)+" older", f.conn, kind, testBefore.Add(-time.Millisecond))
		expiringToken(t, db, st, string(kind)+" at before", f.conn, kind, testBefore)
		expiringToken(t, db, st, string(kind)+" live", f.conn, kind, testNow.Add(time.Hour))
	}

	assertDeletes(t, db, st.DeleteExpiredTokens, testBefore, 500, 2)

	for _, kind := range []oauth.TokenKind{oauth.KindAccess, oauth.KindRefresh} {
		assertTokenStays(t, st, string(kind)+" older", false)
		assertTokenStays(t, st, string(kind)+" at before", true)
		assertTokenStays(t, st, string(kind)+" live", true)
	}
}

// TestDeleteExpiredTokensKeepsRotated checks that a rotated refresh token
// stays until its own expiry, so its reuse still revokes the connection
// (ADR 0011 §12), and that a dead access token goes while its connection
// is live.
func TestDeleteExpiredTokensKeepsRotated(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	f := newFixture(t, db, st, "a") // its connection is live at testNow
	live := testNow.Add(time.Hour)
	expiringToken(t, db, st, "rotated", f.conn, oauth.KindRefresh, live)
	expiringToken(t, db, st, "access", f.conn, oauth.KindAccess, live)
	expiringToken(t, db, st, "old-access", f.conn, oauth.KindAccess, testBefore.Add(-20*24*time.Hour))
	mustWrite(t, db, func(ctx context.Context) error {
		ok, err := st.RotateRefresh(ctx, auth.HashToken("token:rotated"), testBefore.Add(-24*time.Hour))
		if err == nil && !ok {
			t.Error("RotateRefresh changed nothing")
		}
		return err
	})

	assertDeletes(t, db, st.DeleteExpiredTokens, testBefore, 500, 1)

	assertTokenStays(t, st, "rotated", true)
	assertTokenStays(t, st, "access", true)
	assertTokenStays(t, st, "old-access", false)
	assertConnectionStays(t, st, "a", f.conn, true)
}

func TestDeleteExpiredTokensLimit(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	f := newFixture(t, db, st, "a")
	expiringToken(t, db, st, "newest", f.conn, oauth.KindAccess, testBefore.Add(-time.Hour))
	expiringToken(t, db, st, "oldest", f.conn, oauth.KindAccess, testBefore.Add(-3*time.Hour))
	expiringToken(t, db, st, "middle", f.conn, oauth.KindRefresh, testBefore.Add(-2*time.Hour))

	assertDeletes(t, db, st.DeleteExpiredTokens, testBefore, 2, 2)
	assertTokenStays(t, st, "oldest", false)
	assertTokenStays(t, st, "middle", false)
	assertTokenStays(t, st, "newest", true)
	assertDeletes(t, db, st.DeleteExpiredTokens, testBefore, 2, 1)
	assertDeletes(t, db, st.DeleteExpiredTokens, testBefore, 2, 0)
}

func TestDeleteExpiredTokensRefusals(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	f := newFixture(t, db, st, "a")
	expiringToken(t, db, st, "expired", f.conn, oauth.KindAccess, testBefore.Add(-time.Hour))
	assertRefusals(t, db, st.DeleteExpiredTokens, testBefore)
	assertTokenStays(t, st, "expired", true)
}

func TestDeleteExpiredTokensPlan(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	assertPlan(t, db, deleteExpiredTokens, "oauth_tokens", "oauth_tokens_expiry (expires_at<?)")
}
