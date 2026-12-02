package apikeys_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
	apikeyssqlite "github.com/daniel-vuky/ops-copilot/internal/apikeys/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/auth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var testNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

// The people of these tests. dee is admitted only through ALLOWED_DOMAINS
// with the hosted domain corp.example.test.
var (
	amy   = auth.Principal{Email: "amy@example.test", Name: "Amy", Role: auth.RoleMember}
	bob   = auth.Principal{Email: "bob@example.test", Name: "Bob", Role: auth.RoleMember}
	admin = auth.Principal{Email: "admin@example.test", Name: "Admin", Role: auth.RoleAdmin}
	dee   = auth.Principal{Email: "dee@corp.example.test", Name: "Dee", HostedDomain: "corp.example.test", Role: auth.RoleMember}
)

func testAllowlist() auth.Allowlist {
	return auth.NewAllowlist(
		[]string{amy.Email, bob.Email, admin.Email},
		[]string{"corp.example.test"},
		[]string{admin.Email},
	)
}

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

// syncBuffer is a bytes.Buffer safe for the concurrent writes of a logger.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// spyRepo wraps a Repository: it counts the calls that read by hash and
// the last-used writes, and checks that CountLive and Get run inside a
// Write.
type spyRepo struct {
	apikeys.Repository
	byHash      atomic.Int64
	counts      atomic.Int64
	countOutTx  atomic.Int64
	gets        atomic.Int64
	getOutTx    atomic.Int64
	markUsed    atomic.Int64
	failAll     error
	failMarkUse error
}

func (s *spyRepo) CountLive(ctx context.Context, owner string, now time.Time) (int, error) {
	s.counts.Add(1)
	if !store.InWrite(ctx) {
		s.countOutTx.Add(1)
	}
	if s.failAll != nil {
		return 0, s.failAll
	}
	return s.Repository.CountLive(ctx, owner, now)
}

func (s *spyRepo) LiveByHash(ctx context.Context, hash []byte, now time.Time) (apikeys.Key, bool, error) {
	s.byHash.Add(1)
	if s.failAll != nil {
		return apikeys.Key{}, false, s.failAll
	}
	return s.Repository.LiveByHash(ctx, hash, now)
}

func (s *spyRepo) List(ctx context.Context, owner string, now time.Time) ([]apikeys.Key, error) {
	if s.failAll != nil {
		return nil, s.failAll
	}
	return s.Repository.List(ctx, owner, now)
}

func (s *spyRepo) Get(ctx context.Context, id int64) (apikeys.Key, bool, error) {
	s.gets.Add(1)
	if !store.InWrite(ctx) {
		s.getOutTx.Add(1)
	}
	if s.failAll != nil {
		return apikeys.Key{}, false, s.failAll
	}
	return s.Repository.Get(ctx, id)
}

func (s *spyRepo) MarkUsed(ctx context.Context, id int64, at, notAfter time.Time) error {
	s.markUsed.Add(1)
	if s.failMarkUse != nil {
		return s.failMarkUse
	}
	return s.Repository.MarkUsed(ctx, id, at, notAfter)
}

// env is a Service on a real database with the embedded migrations.
type env struct {
	svc   *apikeys.Service
	db    *platformsqlite.DB
	spy   *spyRepo
	clock *fakeClock
	logs  *syncBuffer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        t.TempDir(),
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	e := &env{
		db:    db,
		spy:   &spyRepo{Repository: apikeyssqlite.NewStore(db)},
		clock: &fakeClock{now: testNow},
		logs:  &syncBuffer{},
	}
	e.svc = e.newService(testAllowlist())
	return e
}

// newService returns another Service on e's repository and clock, with
// allow as its allowlist.
func (e *env) newService(allow auth.Allowlist) *apikeys.Service {
	return apikeys.NewService(apikeys.ServiceDeps{
		Repo:      e.spy,
		Tx:        e.db,
		Clock:     e.clock,
		Allowlist: allow,
		Logger:    slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
}

// create creates a key for p and fails the test on error.
func (e *env) create(t *testing.T, p auth.Principal, name string, days int) (apikeys.Key, string) {
	t.Helper()
	k, key, err := e.svc.Create(t.Context(), p, name, days)
	if err != nil {
		t.Fatalf("Create(%s, %q, %d): %v", p.Email, name, days, err)
	}
	return k, key
}

// list returns p's list and fails the test on error.
func (e *env) list(t *testing.T, p auth.Principal) []apikeys.Key {
	t.Helper()
	keys, err := e.svc.List(t.Context(), p)
	if err != nil {
		t.Fatalf("List(%s): %v", p.Email, err)
	}
	return keys
}

// row is the stored state of one key that the API never shows.
type row struct {
	revokedAt, lastUsedAt *int64
}

func (e *env) row(t *testing.T, id int64) row {
	t.Helper()
	var r row
	err := e.db.Reader().QueryRowContext(t.Context(),
		"SELECT revoked_at, last_used_at FROM api_keys WHERE id = ?", id).Scan(&r.revokedAt, &r.lastUsedAt)
	if err != nil {
		t.Fatalf("read row %d: %v", id, err)
	}
	return r
}

func (e *env) count(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.db.Reader().QueryRowContext(t.Context(), "SELECT count(*) FROM api_keys").Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func ids(keys []apikeys.Key) []int64 {
	out := make([]int64, 0, len(keys))
	for _, k := range keys {
		out = append(out, k.ID)
	}
	return out
}

// validToken returns a fresh token, which never names a stored key.
func validToken(t *testing.T) string {
	t.Helper()
	tok, err := auth.NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	return tok
}

func TestCreateReturnsTheKeyOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, key := e.create(t, dee, "  laptop  ", 30)

	if len(key) != 46 || !strings.HasPrefix(key, apikeys.KeyPrefix) || !auth.ValidToken(key[3:]) {
		t.Fatalf("key = %q, want oc_ + 43 base64url characters", key)
	}
	if !apikeys.ValidKeyShape(key) {
		t.Errorf("ValidKeyShape(%q) = false", key)
	}
	want := apikeys.Key{
		ID:           k.ID,
		Name:         "laptop",
		Owner:        dee.Email,
		HostedDomain: dee.HostedDomain,
		Prefix:       key[:7],
		Scope:        "docs:read",
		CreatedAt:    testNow,
		ExpiresAt:    testNow.Add(30 * day),
	}
	if k.ID <= 0 || k.LastUsedAt != nil || k.Name != want.Name || k.Owner != want.Owner ||
		k.HostedDomain != want.HostedDomain || k.Prefix != want.Prefix || k.Scope != want.Scope ||
		!k.CreatedAt.Equal(want.CreatedAt) || !k.ExpiresAt.Equal(want.ExpiresAt) {
		t.Errorf("Create key = %+v, want %+v", k, want)
	}
	if len(k.Prefix) != 7 || !strings.HasPrefix(k.Prefix, "oc_") {
		t.Errorf("Prefix = %q, want oc_ + 4", k.Prefix)
	}

	// The row holds only the hash of the full key and its prefix.
	var (
		hash                           []byte
		prefix, name, owner, hd, scope string
	)
	err := e.db.Reader().QueryRowContext(t.Context(),
		"SELECT key_hash, prefix, name, owner, hosted_domain, scope FROM api_keys WHERE id = ?", k.ID).
		Scan(&hash, &prefix, &name, &owner, &hd, &scope)
	if err != nil {
		t.Fatalf("read row: %v", err)
	}
	if !bytes.Equal(hash, auth.HashToken(key)) {
		t.Error("key_hash is not the SHA-256 of the full 46-character key")
	}
	for col, v := range map[string]string{"prefix": prefix, "name": name, "owner": owner, "hosted_domain": hd, "scope": scope} {
		if strings.Contains(v, key[3:]) || strings.Contains(v, key[7:]) {
			t.Errorf("column %s = %q holds the key", col, v)
		}
	}
	if prefix != key[:7] {
		t.Errorf("stored prefix = %q, want %q", prefix, key[:7])
	}

	// The list shows the same key.
	got := e.list(t, dee)
	if len(got) != 1 || got[0].ID != k.ID || got[0].Prefix != k.Prefix || !got[0].ExpiresAt.Equal(k.ExpiresAt) {
		t.Errorf("List = %+v, want the created key", got)
	}

	// Two keys differ.
	_, key2 := e.create(t, dee, "second", 1)
	if key2 == key {
		t.Error("two keys are equal")
	}
}

func TestCreateStoresNoHostedDomainForAnEmailAccount(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, _ := e.create(t, amy, "k", 1)
	var hd *string
	if err := e.db.Reader().QueryRowContext(t.Context(),
		"SELECT hosted_domain FROM api_keys WHERE id = ?", k.ID).Scan(&hd); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if hd != nil {
		t.Errorf("hosted_domain = %q, want NULL", *hd)
	}
	if k.HostedDomain != "" {
		t.Errorf("HostedDomain = %q, want empty", k.HostedDomain)
	}
}

func TestCreateRefusesInvalidInput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		key   string
		days  int
		field string
	}{
		{"days 0 (missing)", "k", 0, apikeys.FieldExpiresInDays},
		{"days negative", "k", -1, apikeys.FieldExpiresInDays},
		{"days 366", "k", 366, apikeys.FieldExpiresInDays},
		{"empty name", "", 30, apikeys.FieldName},
		{"blank name", " \t ", 30, apikeys.FieldName},
		{"101 characters", strings.Repeat("é", 101), 30, apikeys.FieldName},
		{"control (Cc)", "a\tb", 30, apikeys.FieldName},
		{"NUL (Cc)", "a\x00b", 30, apikeys.FieldName},
		{"format (Cf)", "a\u200bb", 30, apikeys.FieldName},
		{"bidi override (Cf)", "a\u202eb", 30, apikeys.FieldName},
		{"line separator (Zl)", "a\u2028b", 30, apikeys.FieldName},
		{"paragraph separator (Zp)", "a\u2029b", 30, apikeys.FieldName},
		{"invalid UTF-8", "a\xffb", 30, apikeys.FieldName},
		{"name checked first", "", 0, apikeys.FieldName},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			_, key, err := e.svc.Create(t.Context(), amy, tt.key, tt.days)
			var inv *apikeys.InvalidError
			if !errors.As(err, &inv) {
				t.Fatalf("Create err = %v, want *InvalidError", err)
			}
			if inv.Field != tt.field || inv.Reason == "" {
				t.Errorf("InvalidError = %+v, want field %q with a reason", inv, tt.field)
			}
			if key != "" {
				t.Errorf("key = %q, want none", key)
			}
			if n := e.count(t); n != 0 {
				t.Errorf("rows = %d, want 0", n)
			}
			if e.spy.counts.Load() != 0 {
				t.Error("invalid input reached the repository")
			}
		})
	}
}

func TestCreateAcceptsTheBounds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, key string
		days      int
		wantName  string
	}{
		{"one character, one day", "a", 1, "a"},
		{"100 characters, 365 days", strings.Repeat("é", 100), 365, strings.Repeat("é", 100)},
		{"trimmed", "  ci key\n", 90, "ci key"},
		{"inner space kept", "my  key", 90, "my  key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			k, _ := e.create(t, amy, tt.key, tt.days)
			if k.Name != tt.wantName {
				t.Errorf("Name = %q, want %q", k.Name, tt.wantName)
			}
			if want := testNow.Add(time.Duration(tt.days) * day); !k.ExpiresAt.Equal(want) {
				t.Errorf("ExpiresAt = %v, want %v", k.ExpiresAt, want)
			}
		})
	}
}

func TestCreateCapsLiveKeys(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var first apikeys.Key
	for i := range apikeys.MaxLive {
		k, _ := e.create(t, amy, "k", 30)
		if i == 0 {
			first = k
		}
	}
	// Another person's keys are counted apart.
	e.create(t, bob, "k", 30)

	_, key, err := e.svc.Create(t.Context(), amy, "k", 30)
	if !errors.Is(err, apikeys.ErrTooMany) {
		t.Fatalf("21st Create err = %v, want ErrTooMany", err)
	}
	if key != "" {
		t.Errorf("21st key = %q, want none", key)
	}
	if n := e.count(t); n != apikeys.MaxLive+1 {
		t.Errorf("rows = %d, want %d", n, apikeys.MaxLive+1)
	}
	if out := e.spy.countOutTx.Load(); out != 0 {
		t.Errorf("CountLive ran outside a Write %d times", out)
	}
	if e.spy.counts.Load() == 0 {
		t.Error("CountLive never ran")
	}

	// A revoked key does not count.
	if err := e.svc.Revoke(t.Context(), amy, first.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	e.create(t, amy, "after revoke", 1)
	if _, _, err := e.svc.Create(t.Context(), amy, "k", 30); !errors.Is(err, apikeys.ErrTooMany) {
		t.Fatalf("Create after refilling err = %v, want ErrTooMany", err)
	}

	// An expired key does not count: the one-day key expires.
	e.clock.Advance(day)
	e.create(t, amy, "after expiry", 30)
}

func TestListOwnOrEveryone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a1, _ := e.create(t, amy, "a1", 30)
	e.clock.Advance(time.Second)
	b1, _ := e.create(t, bob, "b1", 30)
	e.clock.Advance(time.Second)
	a2, _ := e.create(t, amy, "a2", 30)
	e.clock.Advance(time.Second)
	revoked, _ := e.create(t, amy, "revoked", 30)
	e.clock.Advance(time.Second)
	expiring, _ := e.create(t, bob, "expiring", 1)
	if err := e.svc.Revoke(t.Context(), amy, revoked.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if got := ids(e.list(t, bob)); !slices.Equal(got, []int64{expiring.ID, b1.ID}) {
		t.Fatalf("bob's list before expiry = %v, want [%d %d]", got, expiring.ID, b1.ID)
	}
	e.clock.Advance(day) // the one-day key expires exactly now

	if got, want := ids(e.list(t, amy)), []int64{a2.ID, a1.ID}; !slices.Equal(got, want) {
		t.Errorf("amy's list = %v, want %v (own, live, newest first)", got, want)
	}
	if got, want := ids(e.list(t, bob)), []int64{b1.ID}; !slices.Equal(got, want) {
		t.Errorf("bob's list = %v, want %v", got, want)
	}
	if got, want := ids(e.list(t, admin)), []int64{a2.ID, b1.ID, a1.ID}; !slices.Equal(got, want) {
		t.Errorf("admin's list = %v, want %v (everyone's, live, newest first)", got, want)
	}
	if got := e.list(t, dee); got == nil || len(got) != 0 {
		t.Errorf("dee's list = %#v, want empty and not nil", got)
	}
}

func TestRevoke(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	bobs, _ := e.create(t, bob, "bob's", 30)
	amys, _ := e.create(t, amy, "amy's", 30)

	// A member cannot revoke another person's key, nor learn it exists.
	if err := e.svc.Revoke(t.Context(), amy, bobs.ID); !errors.Is(err, apikeys.ErrNotFound) {
		t.Fatalf("member revokes another's key: err = %v, want ErrNotFound", err)
	}
	if err := e.svc.Revoke(t.Context(), amy, bobs.ID+1000); !errors.Is(err, apikeys.ErrNotFound) {
		t.Fatalf("unknown id: err = %v, want ErrNotFound", err)
	}
	if err := e.svc.Revoke(t.Context(), admin, bobs.ID+1000); !errors.Is(err, apikeys.ErrNotFound) {
		t.Fatalf("admin, unknown id: err = %v, want ErrNotFound", err)
	}
	if r := e.row(t, bobs.ID); r.revokedAt != nil {
		t.Fatal("bob's key revoked by amy")
	}

	// The owner revokes their own; twice is fine and changes nothing.
	if err := e.svc.Revoke(t.Context(), amy, amys.ID); err != nil {
		t.Fatalf("owner revokes: %v", err)
	}
	first := e.row(t, amys.ID).revokedAt
	if first == nil || *first != testNow.UnixMilli() {
		t.Fatalf("revoked_at = %v, want %d", first, testNow.UnixMilli())
	}
	e.clock.Advance(time.Minute)
	if err := e.svc.Revoke(t.Context(), amy, amys.ID); err != nil {
		t.Fatalf("owner revokes again: %v", err)
	}
	if again := e.row(t, amys.ID).revokedAt; again == nil || *again != *first {
		t.Errorf("revoked_at after a second revoke = %v, want unchanged %d", again, *first)
	}

	// An admin revokes anyone's.
	if err := e.svc.Revoke(t.Context(), admin, bobs.ID); err != nil {
		t.Fatalf("admin revokes bob's: %v", err)
	}
	if r := e.row(t, bobs.ID); r.revokedAt == nil {
		t.Error("admin's revoke did not revoke")
	}
	// A member still gets 404 for another's revoked key.
	if err := e.svc.Revoke(t.Context(), amy, bobs.ID); !errors.Is(err, apikeys.ErrNotFound) {
		t.Errorf("member revokes another's revoked key: err = %v, want ErrNotFound", err)
	}

	// The owner check read the key inside the Write that revokes it (ADR
	// 0014 decision 8), on every revoke above.
	if n, out := e.spy.gets.Load(), e.spy.getOutTx.Load(); n == 0 || out != 0 {
		t.Errorf("Get called %d times, %d outside a Write; want every call inside one", n, out)
	}
}

func TestRevokeExpiredKeyChangesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, _ := e.create(t, amy, "short", 1)
	e.clock.Advance(day)
	if err := e.svc.Revoke(t.Context(), amy, k.ID); err != nil {
		t.Fatalf("revoke an expired key: %v", err)
	}
	if r := e.row(t, k.ID); r.revokedAt != nil {
		t.Errorf("revoked_at = %d on an expired key, want NULL", *r.revokedAt)
	}
	if err := e.svc.Revoke(t.Context(), admin, k.ID); err != nil {
		t.Fatalf("admin revokes an expired key: %v", err)
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	amyKey, amyRaw := e.create(t, amy, "amy", 30)
	_, adminRaw := e.create(t, admin, "admin", 30)
	deeKey, deeRaw := e.create(t, dee, "dee", 30)

	tests := []struct {
		name string
		key  string
		want auth.Principal
		id   int64
	}{
		{"member", amyRaw, auth.Principal{Email: amy.Email, Role: auth.RoleMember}, amyKey.ID},
		{"admin", adminRaw, auth.Principal{Email: admin.Email, Role: auth.RoleAdmin}, 0},
		{"admitted through ALLOWED_DOMAINS with its hosted domain", deeRaw,
			auth.Principal{Email: dee.Email, HostedDomain: dee.HostedDomain, Role: auth.RoleMember}, deeKey.ID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, id, err := e.svc.Check(t.Context(), tt.key)
			if err != nil {
				t.Fatalf("Check: %v", err)
			}
			if p != tt.want {
				t.Errorf("Principal = %+v, want %+v", p, tt.want)
			}
			if id <= 0 || (tt.id != 0 && id != tt.id) {
				t.Errorf("id = %d, want %d", id, tt.id)
			}
		})
	}
}

func TestCheckRefusesWrongShapeWithoutARead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, raw := e.create(t, amy, "amy", 30)
	tok := raw[3:]
	last := tok[len(tok)-1]
	// A last character whose unused low bits are set decodes, but not
	// canonically: 'A' has none, so 'B' (one bit) is not canonical.
	noncanon := tok[:len(tok)-1] + "B"
	if last == 'B' {
		noncanon = tok[:len(tok)-1] + "C"
	}

	for _, key := range []string{
		"",
		"oc_",
		tok,                    // an access token's shape
		"OC_" + tok,            // prefix case matters
		"oc-" + tok,            // wrong separator
		raw + "A",              // too long
		raw[:len(raw)-1],       // too short
		"oc_" + noncanon,       // not canonical base64url
		"oc_" + tok[:42] + "=", // not base64url
		" " + raw,              // surrounding space
	} {
		_, id, err := e.svc.Check(t.Context(), key)
		if !errors.Is(err, apikeys.ErrRefused) {
			t.Errorf("Check(%q) err = %v, want ErrRefused", key, err)
		}
		if id != 0 {
			t.Errorf("Check(%q) id = %d, want 0", key, id)
		}
	}
	if n := e.spy.byHash.Load(); n != 0 {
		t.Errorf("repository read %d times for wrongly shaped keys, want 0", n)
	}
}

func TestCheckRefusesDeadKeys(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, revokedRaw := e.create(t, amy, "revoked", 30)
	revoked := e.list(t, amy)[0]
	if err := e.svc.Revoke(t.Context(), amy, revoked.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	_, expiringRaw := e.create(t, amy, "expiring", 1)
	_, bobRaw := e.create(t, bob, "bob", 30)

	refused := func(t *testing.T, svc *apikeys.Service, key, what string) {
		t.Helper()
		p, id, err := svc.Check(t.Context(), key)
		if !errors.Is(err, apikeys.ErrRefused) {
			t.Errorf("%s: err = %v, want ErrRefused", what, err)
		}
		if id != 0 || p != (auth.Principal{}) {
			t.Errorf("%s: got %+v, %d; want zero values", what, p, id)
		}
		if err != nil && strings.Contains(err.Error(), key[3:]) {
			t.Errorf("%s: error text holds the key", what)
		}
	}

	refused(t, e.svc, "oc_"+validToken(t), "unknown key")
	refused(t, e.svc, revokedRaw, "revoked key")

	// One millisecond before expiry the key is live; at expiry it is not.
	e.clock.Advance(day - time.Millisecond)
	if _, _, err := e.svc.Check(t.Context(), expiringRaw); err != nil {
		t.Fatalf("key 1 ms before expiry: %v", err)
	}
	e.clock.Advance(time.Millisecond)
	refused(t, e.svc, expiringRaw, "expired key")

	// bob is removed from the allowlist: his key is refused at once.
	without := e.newService(auth.NewAllowlist([]string{amy.Email}, nil, nil))
	refused(t, without, bobRaw, "owner removed from the allowlist")
	if _, _, err := e.svc.Check(t.Context(), bobRaw); err != nil {
		t.Errorf("bob's key with bob allowed: %v", err)
	}
}

func TestCheckUsesTheStoredHostedDomain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	// dee signed in without the hd claim: ALLOWED_DOMAINS does not admit
	// the key, though it admits dee with the claim (ADR 0007 §1).
	noHD := dee
	noHD.HostedDomain = ""
	_, raw := e.create(t, noHD, "no hd", 30)
	if _, _, err := e.svc.Check(t.Context(), raw); !errors.Is(err, apikeys.ErrRefused) {
		t.Errorf("key without hosted domain: err = %v, want ErrRefused", err)
	}
}

func TestCheckStoreFailureIsNotARefusal(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, raw := e.create(t, amy, "amy", 30)
	e.spy.failAll = errors.New("disk on fire")
	_, id, err := e.svc.Check(t.Context(), raw)
	if err == nil || errors.Is(err, apikeys.ErrRefused) {
		t.Fatalf("Check with a failing store: err = %v, want an error that is not ErrRefused", err)
	}
	if !strings.Contains(err.Error(), "disk on fire") {
		t.Errorf("err = %v, want the store error wrapped", err)
	}
	if strings.Contains(err.Error(), raw[3:]) {
		t.Error("error text holds the key")
	}
	if id != 0 {
		t.Errorf("id = %d, want 0", id)
	}
}

func TestStoreFailuresAreWrapped(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, _ := e.create(t, amy, "amy", 30)
	boom := errors.New("boom")
	e.spy.failAll = boom
	if _, err := e.svc.List(t.Context(), amy); !errors.Is(err, boom) {
		t.Errorf("List err = %v, want boom", err)
	}
	if err := e.svc.Revoke(t.Context(), amy, k.ID); !errors.Is(err, boom) || errors.Is(err, apikeys.ErrNotFound) {
		t.Errorf("Revoke err = %v, want boom", err)
	}
	if _, key, err := e.svc.Create(t.Context(), amy, "k", 1); !errors.Is(err, boom) || key != "" {
		t.Errorf("Create = %q, %v; want no key and boom", key, err)
	}
}

func TestTouchStampsAtMostOncePerMinute(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, raw := e.create(t, amy, "amy", 30)
	other, _ := e.create(t, amy, "other", 30)
	_, id, err := e.svc.Check(t.Context(), raw)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if id != k.ID {
		t.Fatalf("id = %d, want %d", id, k.ID)
	}

	lastUsed := func() *time.Time {
		t.Helper()
		for _, got := range e.list(t, amy) {
			if got.ID == k.ID {
				return got.LastUsedAt
			}
		}
		t.Fatal("key not listed")
		return nil
	}

	e.svc.Touch(t.Context(), 0) // a refused request: nothing to stamp
	e.svc.Touch(t.Context(), -1)
	if got := lastUsed(); got != nil {
		t.Fatalf("LastUsedAt = %v before any touch, want nil", got)
	}

	if n := e.spy.markUsed.Load(); n != 0 {
		t.Fatalf("MarkUsed called %d times for refused requests, want 0", n)
	}

	e.svc.Touch(t.Context(), id)
	if got := lastUsed(); got == nil || !got.Equal(testNow) {
		t.Fatalf("LastUsedAt = %v, want %v", got, testNow)
	}
	e.clock.Advance(59 * time.Second)
	e.svc.Touch(t.Context(), id)
	if got := lastUsed(); got == nil || !got.Equal(testNow) {
		t.Errorf("LastUsedAt = %v within the minute, want unchanged %v", got, testNow)
	}
	// The throttle is in memory: the second touch inside the minute does
	// not take the writer at all (ADR 0001 §3), not merely change nothing.
	if n := e.spy.markUsed.Load(); n != 1 {
		t.Errorf("MarkUsed called %d times after two touches inside the minute, want 1", n)
	}
	e.clock.Advance(time.Second)
	e.svc.Touch(t.Context(), id)
	if got, want := lastUsed(), testNow.Add(time.Minute); got == nil || !got.Equal(want) {
		t.Errorf("LastUsedAt = %v a minute later, want %v", got, want)
	}
	if n := e.spy.markUsed.Load(); n != 2 {
		t.Errorf("MarkUsed called %d times after the minute, want 2", n)
	}
	if r := e.row(t, other.ID); r.lastUsedAt != nil {
		t.Error("touching one key stamped another")
	}
}

func TestTouchInsideAWriteDoesNotStamp(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, _ := e.create(t, amy, "amy", 30)
	if err := e.db.Write(t.Context(), func(ctx context.Context) error {
		e.svc.Touch(ctx, k.ID)
		return nil
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if r := e.row(t, k.ID); r.lastUsedAt != nil {
		t.Errorf("last_used_at = %d after Touch inside a Write, want NULL", *r.lastUsedAt)
	}
	if logs := e.logs.String(); !strings.Contains(logs, "API key last-use stamp skipped: called inside a write transaction") {
		t.Errorf("logs = %q, want the skipped-stamp line", logs)
	}
	// The skipped call did not use up the minute.
	e.svc.Touch(t.Context(), k.ID)
	if r := e.row(t, k.ID); r.lastUsedAt == nil || *r.lastUsedAt != testNow.UnixMilli() {
		t.Errorf("last_used_at = %v after Touch outside a Write, want %d", r.lastUsedAt, testNow.UnixMilli())
	}
}

func TestTouchFailureIsLoggedAndRetried(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, raw := e.create(t, amy, "amy", 30)
	e.spy.failMarkUse = errors.New("stamp failed")
	e.svc.Touch(t.Context(), k.ID)
	logs := e.logs.String()
	if !strings.Contains(logs, "API key last-use stamp failed") {
		t.Errorf("logs = %q, want the failed-stamp line", logs)
	}
	if strings.Contains(logs, raw[3:]) {
		t.Error("a log line holds the key")
	}
	e.spy.failMarkUse = nil
	e.svc.Touch(t.Context(), k.ID)
	if r := e.row(t, k.ID); r.lastUsedAt == nil {
		t.Error("the stamp after a failed one did not write")
	}
}

// TestTouchWriterBusyWaitsAMinute checks that a stamp refused for a busy
// writer counts as done for the minute: the key's next requests inside it
// do not each wait for the writer again, and the key is stamped a minute
// later.
func TestTouchWriterBusyWaitsAMinute(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, raw := e.create(t, amy, "amy", 30)
	e.spy.failMarkUse = fmt.Errorf("store: waiting for the writer: %w after 2s", store.ErrWriterBusy)
	e.svc.Touch(t.Context(), k.ID)
	logs := e.logs.String()
	if !strings.Contains(logs, "API key last-use stamp skipped: writer busy") {
		t.Errorf("logs = %q, want the busy-writer line", logs)
	}
	if strings.Contains(logs, "API key last-use stamp failed") {
		t.Errorf("logs = %q, want no failed-stamp line for a busy writer", logs)
	}
	if strings.Contains(logs, raw[3:]) {
		t.Error("a log line holds the key")
	}

	e.spy.failMarkUse = nil
	e.clock.Advance(59 * time.Second)
	e.svc.Touch(t.Context(), k.ID)
	if n := e.spy.markUsed.Load(); n != 1 {
		t.Errorf("MarkUsed called %d times inside the minute after a busy writer, want 1", n)
	}
	if r := e.row(t, k.ID); r.lastUsedAt != nil {
		t.Errorf("last_used_at = %d inside the minute after a busy writer, want NULL", *r.lastUsedAt)
	}

	e.clock.Advance(time.Second)
	e.svc.Touch(t.Context(), k.ID)
	if n := e.spy.markUsed.Load(); n != 2 {
		t.Errorf("MarkUsed called %d times a minute after a busy writer, want 2", n)
	}
	want := testNow.Add(time.Minute).UnixMilli()
	if r := e.row(t, k.ID); r.lastUsedAt == nil {
		t.Errorf("last_used_at = NULL a minute after a busy writer, want %d", want)
	} else if *r.lastUsedAt != want {
		t.Errorf("last_used_at = %d a minute after a busy writer, want %d", *r.lastUsedAt, want)
	}
}

func TestValidKeyShape(t *testing.T) {
	t.Parallel()
	tok := validToken(t)
	tests := []struct {
		s    string
		want bool
	}{
		{"oc_" + tok, true},
		{tok, false},
		{"oc_", false},
		{"", false},
		{"OC_" + tok, false},
		{"oc_" + tok + "A", false},
		{"oc_" + tok[:42], false},
		{"oc_" + tok[:42] + "+", false},
		{"oc_" + tok[:42] + "/", false},
	}
	for _, tt := range tests {
		if got := apikeys.ValidKeyShape(tt.s); got != tt.want {
			t.Errorf("ValidKeyShape(%q) = %v, want %v", tt.s, got, tt.want)
		}
	}
}

// TestTouchThrottlesEachKeyApart checks that the once-a-minute throttle is
// per key ("apikey:<id>"): stamping one key does not hold back another
// within the same minute.
func TestTouchThrottlesEachKeyApart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, _ := e.create(t, amy, "one", 30)
	other, _ := e.create(t, amy, "other", 30)
	e.svc.Touch(t.Context(), k.ID)
	e.clock.Advance(10 * time.Second)
	e.svc.Touch(t.Context(), other.ID)
	if r := e.row(t, k.ID); r.lastUsedAt == nil || *r.lastUsedAt != testNow.UnixMilli() {
		t.Errorf("first key last_used_at = %v, want %d", r.lastUsedAt, testNow.UnixMilli())
	}
	want := testNow.Add(10 * time.Second).UnixMilli()
	if r := e.row(t, other.ID); r.lastUsedAt == nil || *r.lastUsedAt != want {
		t.Errorf("second key last_used_at = %v within the first key's minute, want %d", r.lastUsedAt, want)
	}
}

// TestTouchWithACancelledContextStamps checks that the stamp does not
// depend on the request's context: the middleware calls Touch after the
// answer is flushed, when the client may already be gone (ADR 0014
// decision 5).
func TestTouchWithACancelledContextStamps(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	k, _ := e.create(t, amy, "amy", 30)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	e.svc.Touch(ctx, k.ID)
	if r := e.row(t, k.ID); r.lastUsedAt == nil || *r.lastUsedAt != testNow.UnixMilli() {
		t.Errorf("last_used_at = %v after Touch with a cancelled context, want %d", r.lastUsedAt, testNow.UnixMilli())
	}
}

// TestListWithoutAnEmailFailsClosed checks that a member principal with
// no email lists nothing, rather than everyone's keys ("" is the
// repository's "everyone").
func TestListWithoutAnEmailFailsClosed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.create(t, amy, "amy", 30)
	e.create(t, bob, "bob", 30)
	for _, p := range []auth.Principal{
		{Role: auth.RoleMember},
		{},
	} {
		got := e.list(t, p)
		if got == nil || len(got) != 0 {
			t.Errorf("List(%+v) = %+v, want empty and not nil", p, got)
		}
	}
	if got := e.list(t, admin); len(got) != 2 {
		t.Errorf("admin's list = %d keys, want 2", len(got))
	}
}
