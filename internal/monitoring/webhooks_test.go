package monitoring_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	monitoringsqlite "github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/sqlite"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var testNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const (
	testPublicURL = "https://ops.example.test"
	testAdmin     = "admin@example.test"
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

// env is a Service on a real database with the embedded migrations.
type env struct {
	svc   *monitoring.Service
	db    *platformsqlite.DB
	store *monitoringsqlite.Store
	clock *fakeClock
	logs  *syncBuffer
}

// newEnv opens a database in a temp dir and builds a loaded Service on it,
// with a fake clock at testNow and its log lines captured.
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
	e := &env{db: db, store: monitoringsqlite.NewStore(db), clock: &fakeClock{now: testNow}, logs: &syncBuffer{}}
	e.svc = e.newService()
	if err := e.svc.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	return e
}

// newService returns another Service on e's database and clock, not
// loaded.
func (e *env) newService() *monitoring.Service {
	return monitoring.NewService(monitoring.ServiceDeps{
		Repo:      e.store,
		Tx:        e.db,
		Clock:     e.clock,
		PublicURL: testPublicURL,
		Logger:    slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
}

// create creates or rotates src's URL with seen and returns the token.
func (e *env) create(t *testing.T, src monitoring.Source, seen string) string {
	t.Helper()
	url, err := e.svc.CreateOrRotate(t.Context(), src, seen, testAdmin)
	if err != nil {
		t.Fatalf("CreateOrRotate(%s, %q): %v", src, seen, err)
	}
	return tokenOf(t, url, src)
}

// status returns src's entry of Status.
func (e *env) status(t *testing.T, src monitoring.Source) monitoring.SourceStatus {
	t.Helper()
	all, err := e.svc.Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	for _, s := range all {
		if s.Source == src {
			return s
		}
	}
	t.Fatalf("Status has no %s", src)
	return monitoring.SourceStatus{}
}

// tokenOf checks that url is PUBLIC_URL + "/hooks/" + src + "/" + token
// (ADR 0012 §6) and returns the token.
func tokenOf(t *testing.T, url string, src monitoring.Source) string {
	t.Helper()
	prefix := testPublicURL + "/hooks/" + string(src) + "/"
	token, ok := strings.CutPrefix(url, prefix)
	if !ok {
		t.Fatalf("url does not start with %q", prefix)
	}
	if !auth.ValidToken(token) {
		t.Fatalf("token in url is not 43 base64url characters (len %d)", len(token))
	}
	return token
}

// authOK reports whether svc authenticates token for src, checking that a
// refusal carries no row id.
func authOK(t *testing.T, svc *monitoring.Service, src monitoring.Source, token string) bool {
	t.Helper()
	id, ok := svc.Authenticate(src, token)
	if !ok && id != 0 {
		t.Errorf("Authenticate(%s) refused with row id %d, want 0", src, id)
	}
	if ok && id <= 0 {
		t.Errorf("Authenticate(%s) accepted with row id %d, want a row id", src, id)
	}
	return ok
}

// accept authenticates token for src, fails the test if it is refused,
// stamps the request with Touch and returns the row id.
func (e *env) accept(t *testing.T, src monitoring.Source, token string) int64 {
	t.Helper()
	id, ok := e.svc.Authenticate(src, token)
	if !ok {
		t.Fatalf("Authenticate(%s) refused a current token", src)
	}
	e.svc.Touch(t.Context(), id)
	return id
}

// otherToken returns a valid token that was never issued.
func otherToken(t *testing.T) string {
	t.Helper()
	tok, err := auth.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestSourcesAndParse(t *testing.T) {
	t.Parallel()
	got := monitoring.Sources()
	want := []monitoring.Source{monitoring.SourceNewRelic, monitoring.SourceAzure}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Sources() = %v, want %v", got, want)
	}
	for _, tc := range []struct {
		in   string
		want monitoring.Source
		ok   bool
	}{
		{"newrelic", monitoring.SourceNewRelic, true},
		{"azure", monitoring.SourceAzure, true},
		{"Azure", "", false},
		{"github", "", false},
		{"", "", false},
	} {
		if got, ok := monitoring.ParseSource(tc.in); got != tc.want || ok != tc.ok {
			t.Errorf("ParseSource(%q) = %q, %v; want %q, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestNotSetSourceRefusesEveryToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	for _, src := range monitoring.Sources() {
		if authOK(t, e.svc, src, otherToken(t)) {
			t.Errorf("Authenticate(%s) = true with no token set", src)
		}
		st := e.status(t, src)
		if st.Set || st.Last4 != "" || st.LastAcceptedAt != nil || st.PathHint() != "" {
			t.Errorf("Status(%s) = %+v, hint %q; want not set", src, st, st.PathHint())
		}
	}
}

func TestCreateWebhookURL(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	token := e.create(t, monitoring.SourceNewRelic, "")

	if !authOK(t, e.svc, monitoring.SourceNewRelic, token) {
		t.Error("Authenticate(newrelic, new token) = false")
	}
	if authOK(t, e.svc, monitoring.SourceAzure, token) {
		t.Error("Authenticate(azure, newrelic token) = true; a token of the other source must fail")
	}
	if authOK(t, e.svc, monitoring.SourceNewRelic, otherToken(t)) {
		t.Error("Authenticate(newrelic, unknown token) = true")
	}

	st := e.status(t, monitoring.SourceNewRelic)
	last4 := token[len(token)-4:]
	if !st.Set || st.Last4 != last4 || st.LastAcceptedAt != nil {
		t.Errorf("Status(newrelic) = %+v, want set with last4 %q and no last accepted time", st, last4)
	}
	if want := "/hooks/newrelic/•••••" + last4; st.PathHint() != want {
		t.Errorf("PathHint() = %q, want %q", st.PathHint(), want)
	}
	if az := e.status(t, monitoring.SourceAzure); az.Set {
		t.Errorf("Status(azure) = %+v, want not set", az)
	}
}

func TestRotateRefusesOldTokenAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	old := e.create(t, monitoring.SourceAzure, "")
	e.clock.Advance(time.Hour)
	cur := e.create(t, monitoring.SourceAzure, old[len(old)-4:])

	if old == cur {
		t.Fatal("rotation returned the same token")
	}
	if authOK(t, e.svc, monitoring.SourceAzure, old) {
		t.Error("Authenticate(azure, replaced token) = true right after the rotation")
	}
	if !authOK(t, e.svc, monitoring.SourceAzure, cur) {
		t.Error("Authenticate(azure, new token) = false")
	}
	if st := e.status(t, monitoring.SourceAzure); st.Last4 != cur[len(cur)-4:] {
		t.Errorf("Status(azure).Last4 = %q, want the new token's", st.Last4)
	}
}

func TestCreateOrRotateStaleLast4(t *testing.T) {
	t.Parallel()

	t.Run("not set, last4 given", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		_, err := e.svc.CreateOrRotate(t.Context(), monitoring.SourceNewRelic, "abcd", testAdmin)
		if !errors.Is(err, monitoring.ErrStale) {
			t.Fatalf("CreateOrRotate = %v, want ErrStale", err)
		}
		if e.status(t, monitoring.SourceNewRelic).Set {
			t.Error("a stale create set a token")
		}
	})

	for _, seen := range []string{"", "zzzz"} {
		t.Run("set, last4 "+seen, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			token := e.create(t, monitoring.SourceNewRelic, "")
			if seen == token[len(token)-4:] {
				t.Skip("the random token ends in the stale value")
			}

			_, err := e.svc.CreateOrRotate(t.Context(), monitoring.SourceNewRelic, seen, testAdmin)
			if !errors.Is(err, monitoring.ErrStale) {
				t.Fatalf("CreateOrRotate = %v, want ErrStale", err)
			}
			if !authOK(t, e.svc, monitoring.SourceNewRelic, token) {
				t.Error("a stale rotation stopped the current token")
			}
			if st := e.status(t, monitoring.SourceNewRelic); st.Last4 != token[len(token)-4:] {
				t.Errorf("Status.Last4 = %q after a stale rotation, want unchanged", st.Last4)
			}
		})
	}
}

func TestUnknownSource(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	token := e.create(t, monitoring.SourceNewRelic, "")

	if _, err := e.svc.CreateOrRotate(t.Context(), "github", "", testAdmin); !errors.Is(err, monitoring.ErrUnknownSource) {
		t.Errorf("CreateOrRotate(github) = %v, want ErrUnknownSource", err)
	}
	if authOK(t, e.svc, "github", token) {
		t.Error("Authenticate(github) = true")
	}
	e.svc.Touch(t.Context(), 0) // a refused request's id: nothing to stamp
	e.svc.Touch(t.Context(), -1)
	if got := e.status(t, monitoring.SourceNewRelic).LastAcceptedAt; got != nil {
		t.Errorf("LastAcceptedAt = %v after touching no row, want none", got)
	}
}

func TestAuthenticateRefusesMalformedTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	token := e.create(t, monitoring.SourceNewRelic, "")

	if off := string(flip(token[0])) + token[1:]; !auth.ValidToken(off) {
		t.Fatal("the one-char-off token is not well formed")
	}
	for name, bad := range map[string]string{
		"empty":          "",
		"short":          token[:42],
		"long":           token + "A",
		"space":          token + " ",
		"path":           "../" + token,
		"padding":        token[:42] + "=",
		"standard b64":   strings.NewReplacer("-", "+", "_", "/").Replace(token[:42]) + "+",
		"upper case":     strings.ToUpper(token),
		"one char off":   string(flip(token[0])) + token[1:],
		"nul":            token[:42] + "\x00",
		"newrelic label": "newrelic",
	} {
		if authOK(t, e.svc, monitoring.SourceNewRelic, bad) {
			t.Errorf("Authenticate(%s) = true", name)
		}
	}
}

// flip returns a base64url character other than c. Changing the first
// character of a valid token keeps it valid (only the last character has
// unused bits), so the case tests a well-formed token that does not match.
func flip(c byte) byte {
	if c == 'A' {
		return 'B'
	}
	return 'A'
}

func TestLoadReadsCurrentTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	old := e.create(t, monitoring.SourceNewRelic, "")

	other := e.newService()
	if authOK(t, other, monitoring.SourceNewRelic, old) {
		t.Fatal("Authenticate = true before Load")
	}
	if err := other.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !authOK(t, other, monitoring.SourceNewRelic, old) {
		t.Fatal("Authenticate = false after Load")
	}

	cur := e.create(t, monitoring.SourceNewRelic, old[len(old)-4:])
	if err := other.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if authOK(t, other, monitoring.SourceNewRelic, old) {
		t.Error("Authenticate(replaced) = true after Load")
	}
	if !authOK(t, other, monitoring.SourceNewRelic, cur) {
		t.Error("Authenticate(current) = false after Load")
	}
	if authOK(t, other, monitoring.SourceAzure, cur) {
		t.Error("Authenticate(azure) = true with azure not set")
	}
}

func TestTouchStampsAtMostOncePerMinute(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id, _ := e.svc.Authenticate(monitoring.SourceAzure, otherToken(t))
	e.svc.Touch(t.Context(), id) // not set: refused with id 0, nothing to stamp
	token := e.create(t, monitoring.SourceAzure, "")

	lastAccepted := func() *time.Time {
		t.Helper()
		return e.status(t, monitoring.SourceAzure).LastAcceptedAt
	}

	e.accept(t, monitoring.SourceAzure, token)
	if got := lastAccepted(); got == nil || !got.Equal(testNow) {
		t.Fatalf("LastAcceptedAt = %v, want %v", got, testNow)
	}

	e.clock.Advance(59 * time.Second)
	e.accept(t, monitoring.SourceAzure, token)
	if got := lastAccepted(); got == nil || !got.Equal(testNow) {
		t.Errorf("LastAcceptedAt = %v within the minute, want unchanged %v", got, testNow)
	}

	e.clock.Advance(time.Second)
	e.accept(t, monitoring.SourceAzure, token)
	if got, want := lastAccepted(), testNow.Add(time.Minute); got == nil || !got.Equal(want) {
		t.Errorf("LastAcceptedAt = %v a minute later, want %v", got, want)
	}
	if e.status(t, monitoring.SourceNewRelic).LastAcceptedAt != nil {
		t.Error("touching azure's row stamped newrelic")
	}
}

func TestTouchAfterRotationStampsTheNewRow(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	old := e.create(t, monitoring.SourceNewRelic, "")
	oldID := e.accept(t, monitoring.SourceNewRelic, old)

	e.clock.Advance(10 * time.Second)
	cur := e.create(t, monitoring.SourceNewRelic, old[len(old)-4:])
	if got := e.status(t, monitoring.SourceNewRelic).LastAcceptedAt; got != nil {
		t.Fatalf("LastAcceptedAt of the new token = %v, want none", got)
	}

	// A request authenticated with the old token just before the rotation
	// touches the old row, which is replaced: neither row is stamped.
	e.clock.Advance(time.Minute)
	e.svc.Touch(t.Context(), oldID)
	if got := e.status(t, monitoring.SourceNewRelic).LastAcceptedAt; got != nil {
		t.Errorf("LastAcceptedAt of the new token = %v after touching the replaced row, want none", got)
	}

	// The throttle is keyed by row id, so the new row is stamped at once.
	curID := e.accept(t, monitoring.SourceNewRelic, cur)
	if curID == oldID {
		t.Fatalf("new token has the old row id %d", oldID)
	}
	if got, want := e.status(t, monitoring.SourceNewRelic).LastAcceptedAt, testNow.Add(70*time.Second); got == nil || !got.Equal(want) {
		t.Errorf("LastAcceptedAt = %v, want %v", got, want)
	}
}

func TestCreateOrRotateRefusedInsideAWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	var inner error
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		_, inner = e.svc.CreateOrRotate(ctx, monitoring.SourceNewRelic, "", testAdmin)
		return nil
	})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if inner == nil {
		t.Fatal("CreateOrRotate inside a Write = nil error, want a refusal")
	}
	if e.status(t, monitoring.SourceNewRelic).Set {
		t.Error("CreateOrRotate inside a Write set a token")
	}
}

// TestConcurrentRotationsKeepCurrentHashInMemory races rotations of one
// source, each with the last4 it just read, and checks that afterwards
// only the token of the current row authenticates (ADR 0012 §7). Run it
// with -race.
func TestConcurrentRotationsKeepCurrentHashInMemory(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.create(t, monitoring.SourceAzure, "")

	const workers, rounds = 8, 10
	var (
		mu     sync.Mutex
		issued []string
		wg     sync.WaitGroup
	)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				all, err := e.svc.Status(context.Background())
				if err != nil {
					t.Errorf("Status: %v", err)
					return
				}
				var seen string
				for _, s := range all {
					if s.Source == monitoring.SourceAzure {
						seen = s.Last4
					}
				}
				url, err := e.svc.CreateOrRotate(context.Background(), monitoring.SourceAzure, seen, testAdmin)
				if errors.Is(err, monitoring.ErrStale) {
					continue
				}
				if err != nil {
					t.Errorf("CreateOrRotate: %v", err)
					return
				}
				// tokenOf would call t.Fatalf, which must not run off the
				// test goroutine.
				tok, ok := strings.CutPrefix(url, testPublicURL+"/hooks/azure/")
				if !ok || !auth.ValidToken(tok) {
					t.Errorf("CreateOrRotate returned a malformed URL (len %d)", len(url))
					return
				}
				// Authenticate races the other rotations here.
				_, _ = e.svc.Authenticate(monitoring.SourceAzure, tok)
				mu.Lock()
				issued = append(issued, tok)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if len(issued) == 0 {
		t.Fatal("no rotation succeeded")
	}
	cur := e.status(t, monitoring.SourceAzure)
	accepted := 0
	for _, tok := range issued {
		if authOK(t, e.svc, monitoring.SourceAzure, tok) {
			accepted++
			if tok[len(tok)-4:] != cur.Last4 {
				t.Errorf("a replaced token authenticates (last4 %q, current %q)", tok[len(tok)-4:], cur.Last4)
			}
		}
	}
	if accepted != 1 {
		t.Errorf("%d issued tokens authenticate, want exactly 1 (the current row's)", accepted)
	}
	if n := countRows(t, e.db, "webhook_tokens WHERE source = 'azure'"); n != len(issued)+1 {
		t.Errorf("azure rows = %d, want %d (first create + successful rotations)", n, len(issued)+1)
	}
}

// gateTx is a store.Transactor that holds the first Write after arm, once
// it has committed and before it returns, until release is closed.
type gateTx struct {
	inner     store.Transactor
	armed     atomic.Bool
	committed chan struct{}
	release   chan struct{}
}

func (g *gateTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	err := g.inner.Write(ctx, fn)
	if g.armed.CompareAndSwap(true, false) {
		close(g.committed)
		<-g.release
	}
	return err
}

// TestRotationLockOrdersTheSwap checks, deterministically, that the
// per-source lock of ADR 0012 §7 makes a rotation's in-memory swap follow
// its commit before the next rotation of the source starts: rotation A is
// held after its commit, rotation B starts with the last4 that A
// committed, and once both are done only B's token authenticates. Without
// the lock, B commits and swaps first, then A swaps in its replaced hash.
func TestRotationLockOrdersTheSwap(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	g := &gateTx{inner: e.db, committed: make(chan struct{}), release: make(chan struct{})}
	svc := monitoring.NewService(monitoring.ServiceDeps{
		Repo:      e.store,
		Tx:        g,
		Clock:     e.clock,
		PublicURL: testPublicURL,
		Logger:    slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err := svc.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	u0, err := svc.CreateOrRotate(t.Context(), monitoring.SourceAzure, "", testAdmin)
	if err != nil {
		t.Fatalf("CreateOrRotate (create): %v", err)
	}
	t0 := tokenOf(t, u0, monitoring.SourceAzure)

	type result struct {
		url string
		err error
	}
	aDone, bDone := make(chan result, 1), make(chan result, 1)
	released := false
	release := func() {
		if !released {
			released = true
			close(g.release)
		}
	}
	t.Cleanup(release)

	g.armed.Store(true)
	go func() {
		u, err := svc.CreateOrRotate(context.Background(), monitoring.SourceAzure, t0[len(t0)-4:], testAdmin)
		aDone <- result{u, err}
	}()
	// A's row is committed and A has not swapped memory yet, unless A
	// failed before its Write: then report A's error instead of blocking.
	select {
	case <-g.committed:
	case a := <-aDone:
		t.Fatalf("rotation A returned before its Write committed: url %q, err %v", a.url, a.err)
	}

	var seen string
	all, err := svc.Status(t.Context())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	for _, s := range all {
		if s.Source == monitoring.SourceAzure {
			seen = s.Last4
		}
	}
	go func() {
		u, err := svc.CreateOrRotate(context.Background(), monitoring.SourceAzure, seen, testAdmin)
		bDone <- result{u, err}
	}()

	// With the lock, B waits for A; give it time to get past A if it can.
	var b result
	bFirst := false
	select {
	case b = <-bDone:
		bFirst = true
	case <-time.After(300 * time.Millisecond):
	}
	release()
	a := <-aDone
	if !bFirst {
		b = <-bDone
	}
	if a.err != nil || b.err != nil {
		t.Fatalf("rotations: A %v, B %v", a.err, b.err)
	}
	if bFirst {
		t.Error("rotation B returned while rotation A still held the source")
	}
	if authOK(t, svc, monitoring.SourceAzure, tokenOf(t, a.url, monitoring.SourceAzure)) {
		t.Error("the replaced token of rotation A authenticates")
	}
	if !authOK(t, svc, monitoring.SourceAzure, tokenOf(t, b.url, monitoring.SourceAzure)) {
		t.Error("the current token of rotation B is refused")
	}
}

// TestTouchInsideAWriteDoesNotStamp checks that Touch called inside a
// write transaction stamps nothing and logs that it skipped, and that the
// skipped call does not use up the minute: the next Touch outside a Write
// stamps at once.
func TestTouchInsideAWriteDoesNotStamp(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	token := e.create(t, monitoring.SourceAzure, "")
	id, ok := e.svc.Authenticate(monitoring.SourceAzure, token)
	if !ok {
		t.Fatal("Authenticate refused the current token")
	}

	if err := e.db.Write(t.Context(), func(ctx context.Context) error {
		e.svc.Touch(ctx, id)
		return nil
	}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := e.status(t, monitoring.SourceAzure).LastAcceptedAt; got != nil {
		t.Errorf("LastAcceptedAt = %v after Touch inside a Write, want none", got)
	}
	if logs := e.logs.String(); !strings.Contains(logs, "webhook last-use stamp skipped: called inside a write transaction") {
		t.Errorf("logs = %q, want the skipped-stamp line", logs)
	}

	e.svc.Touch(t.Context(), id)
	if got := e.status(t, monitoring.SourceAzure).LastAcceptedAt; got == nil || !got.Equal(testNow) {
		t.Errorf("LastAcceptedAt = %v after Touch outside a Write, want %v", got, testNow)
	}
}

func TestTokenNeverLogged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	first := e.create(t, monitoring.SourceNewRelic, "")
	e.accept(t, monitoring.SourceNewRelic, first)
	second := e.create(t, monitoring.SourceNewRelic, first[len(first)-4:])
	e.clock.Advance(time.Minute)
	e.accept(t, monitoring.SourceNewRelic, second)
	_, _ = e.svc.CreateOrRotate(t.Context(), monitoring.SourceNewRelic, "zzzz", testAdmin)

	// A service whose touch write fails logs the failure.
	failing := monitoring.NewService(monitoring.ServiceDeps{
		Repo:      failingMarkUsed{e.store},
		Tx:        e.db,
		Clock:     e.clock,
		PublicURL: testPublicURL,
		Logger:    slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err := failing.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	id, ok := failing.Authenticate(monitoring.SourceNewRelic, second)
	if !ok {
		t.Fatal("Authenticate(second) refused")
	}
	failing.Touch(t.Context(), id)

	logs := e.logs.String()
	if logs == "" {
		t.Error("no log line captured; the failed touch should log")
	}
	for _, tok := range []string{first, second} {
		if strings.Contains(logs, tok) {
			t.Errorf("logs contain a token: %q", logs)
		}
	}
}

// failingMarkUsed is a store whose MarkUsed always fails.
type failingMarkUsed struct {
	*monitoringsqlite.Store
}

func (failingMarkUsed) MarkUsed(context.Context, int64, time.Time, time.Time) error {
	return errors.New("test: mark used failed")
}

// flakyStore is a store whose Current and Replace fail while fail is set,
// so a rotation's Write fails and so does the read that follows it.
type flakyStore struct {
	*monitoringsqlite.Store
	fail *atomic.Bool
}

func (f flakyStore) Current(ctx context.Context, src monitoring.Source) (monitoring.Token, bool, error) {
	if f.fail.Load() {
		return monitoring.Token{}, false, errors.New("test: current failed")
	}
	return f.Store.Current(ctx, src)
}

func (f flakyStore) Replace(ctx context.Context, t monitoring.Token) (int64, error) {
	if f.fail.Load() {
		return 0, errors.New("test: replace failed")
	}
	return f.Store.Replace(ctx, t)
}

// unknownSource returns an env, a Service on a flakyStore of it, and the
// newrelic token old, after a rotation of old whose Write and reload both
// failed: the Service no longer knows newrelic's token, though the
// database still holds old as current. The store works again on return.
func unknownSource(t *testing.T) (*env, *monitoring.Service, string) {
	t.Helper()
	e := newEnv(t)
	fail := &atomic.Bool{}
	svc := monitoring.NewService(monitoring.ServiceDeps{
		Repo:      flakyStore{Store: e.store, fail: fail},
		Tx:        e.db,
		Clock:     e.clock,
		PublicURL: testPublicURL,
		Logger:    slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err := svc.Load(t.Context()); err != nil {
		t.Fatalf("Load: %v", err)
	}
	url, err := svc.CreateOrRotate(t.Context(), monitoring.SourceNewRelic, "", testAdmin)
	if err != nil {
		t.Fatalf("CreateOrRotate: %v", err)
	}
	old := tokenOf(t, url, monitoring.SourceNewRelic)
	if old[len(old)-4:] == "zzzz" {
		t.Skip("the random token ends in the stale value")
	}

	fail.Store(true)
	if _, err := svc.CreateOrRotate(t.Context(), monitoring.SourceNewRelic, old[len(old)-4:], testAdmin); err == nil {
		t.Fatal("CreateOrRotate with a failing store = nil error")
	}
	if authOK(t, svc, monitoring.SourceNewRelic, old) {
		t.Fatal("Authenticate(old) = true with the token unknown; want failing closed")
	}
	fail.Store(false)
	// Authenticate alone never reads the database, so it stays closed.
	if authOK(t, svc, monitoring.SourceNewRelic, old) {
		t.Fatal("Authenticate restored the token by itself")
	}
	return e, svc, old
}

// TestFailedRotationAndReloadRestoredByAdminCall checks that a source whose
// rotation and reload both failed refuses every token (failing closed), and
// that the next Status or CreateOrRotate restores the token the database
// still holds, while Authenticate never reads the database (ADR 0012 §7).
func TestFailedRotationAndReloadRestoredByAdminCall(t *testing.T) {
	t.Parallel()
	for name, restore := range map[string]func(t *testing.T, svc *monitoring.Service){
		"Status": func(t *testing.T, svc *monitoring.Service) {
			t.Helper()
			if _, err := svc.Status(t.Context()); err != nil {
				t.Fatalf("Status: %v", err)
			}
		},
		"stale CreateOrRotate": func(t *testing.T, svc *monitoring.Service) {
			t.Helper()
			_, err := svc.CreateOrRotate(t.Context(), monitoring.SourceNewRelic, "zzzz", testAdmin)
			if !errors.Is(err, monitoring.ErrStale) {
				t.Fatalf("CreateOrRotate = %v, want ErrStale", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, svc, old := unknownSource(t)

			restore(t, svc)
			if !authOK(t, svc, monitoring.SourceNewRelic, old) {
				t.Error("Authenticate(old) = false after the admin call; want the database's current token restored")
			}
			if st := e.status(t, monitoring.SourceNewRelic); st.Last4 != old[len(old)-4:] {
				t.Errorf("Status.Last4 = %q, want the old token's", st.Last4)
			}
			logs := e.logs.String()
			if !strings.Contains(logs, "webhook token restored") {
				t.Errorf("no restored log line: %q", logs)
			}
			if strings.Contains(logs, old) {
				t.Errorf("logs contain a token: %q", logs)
			}
		})
	}
}

// TestStatusInsideAWriteDoesNotRestore checks that Status called inside a
// write transaction leaves an unknown source alone, so a row that
// transaction then rolls back never reaches memory.
func TestStatusInsideAWriteDoesNotRestore(t *testing.T) {
	t.Parallel()
	e, svc, old := unknownSource(t)

	rolledBack := otherToken(t)
	errRollback := errors.New("test: roll back")
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		if _, err := e.store.Replace(ctx, monitoring.Token{
			Source:    monitoring.SourceNewRelic,
			Hash:      auth.HashToken(rolledBack),
			Last4:     rolledBack[len(rolledBack)-4:],
			CreatedAt: e.clock.Now(),
			CreatedBy: testAdmin,
		}); err != nil {
			return err
		}
		if _, err := svc.Status(ctx); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("Write = %v, want the rollback", err)
	}
	if authOK(t, svc, monitoring.SourceNewRelic, rolledBack) {
		t.Fatal("Authenticate(rolled-back token) = true; Status inside a Write loaded an uncommitted row")
	}

	// Outside the Write, Status restores the committed token.
	if _, err := svc.Status(t.Context()); err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !authOK(t, svc, monitoring.SourceNewRelic, old) {
		t.Error("Authenticate(old) = false after Status outside the Write")
	}
	if authOK(t, svc, monitoring.SourceNewRelic, rolledBack) {
		t.Error("Authenticate(rolled-back token) = true after Status")
	}
}

// TestRestoreIgnoresCancelledContext checks that a cancelled request does
// not stop the restore of an unknown source, nor log that it failed.
func TestRestoreIgnoresCancelledContext(t *testing.T) {
	t.Parallel()
	e, svc, old := unknownSource(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = svc.Status(ctx) // its own read may fail with ctx; the restore must not

	if !authOK(t, svc, monitoring.SourceNewRelic, old) {
		t.Error("Authenticate(old) = false after Status with a cancelled context")
	}
	logs := e.logs.String()
	if strings.Contains(logs, "still unknown") {
		t.Errorf("a cancelled request logged a failed restore: %q", logs)
	}
	if !strings.Contains(logs, "webhook token restored") {
		t.Errorf("no restored log line: %q", logs)
	}
}

// wantCalls checks that svc.Calls returns want.
func wantCalls(t *testing.T, svc *monitoring.Service, want ...monitoring.SourceCalls) {
	t.Helper()
	got, err := svc.Calls(t.Context())
	if err != nil {
		t.Fatalf("Calls: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Calls = %+v, want %+v", got, want)
	}
}

// TestCalls checks what every member may see of the webhooks (ADR 0031
// decision 10): whether each source is set and when its current token last
// accepted a call, New Relic first.
func TestCalls(t *testing.T) {
	t.Parallel()

	t.Run("not set, never called, called, rotated", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		newRelic := monitoring.SourceCalls{Source: monitoring.SourceNewRelic}
		azure := monitoring.SourceCalls{Source: monitoring.SourceAzure}
		wantCalls(t, e.svc, newRelic, azure)

		token := e.create(t, monitoring.SourceAzure, "")
		azure.Set = true
		wantCalls(t, e.svc, newRelic, azure)

		e.accept(t, monitoring.SourceAzure, token)
		at := testNow
		azure.LastAcceptedAt = &at
		wantCalls(t, e.svc, newRelic, azure)

		e.create(t, monitoring.SourceAzure, token[len(token)-4:])
		azure.LastAcceptedAt = nil
		wantCalls(t, e.svc, newRelic, azure)
	})

	// Status would reload the token here, under the source's lock and for
	// up to reloadTimeout; a member's poll must not.
	t.Run("unknown source is read but not restored", func(t *testing.T) {
		t.Parallel()
		_, svc, old := unknownSource(t)
		wantCalls(t, svc,
			monitoring.SourceCalls{Source: monitoring.SourceNewRelic, Set: true},
			monitoring.SourceCalls{Source: monitoring.SourceAzure})
		if authOK(t, svc, monitoring.SourceNewRelic, old) {
			t.Error("Authenticate(old) = true after Calls; Calls reloaded the token")
		}
	})

	t.Run("failed read", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		fail := &atomic.Bool{}
		fail.Store(true)
		svc := monitoring.NewService(monitoring.ServiceDeps{Repo: flakyStore{Store: e.store, fail: fail}, Tx: e.db})
		if got, err := svc.Calls(t.Context()); err == nil || got != nil {
			t.Errorf("Calls = %+v, %v; want nil and an error", got, err)
		}
	})
}

// TestCallsTakesNoSourceLock checks that Calls answers while a source's lock
// is held, as a rotation or a reload holds it, so a member's poll never waits
// for one. newrelic's token is unknown, the case in which Status takes the
// lock.
func TestCallsTakesNoSourceLock(t *testing.T) {
	t.Parallel()
	_, svc, _ := unknownSource(t)
	for _, src := range monitoring.Sources() {
		release := monitoring.HoldSource(svc, src)
		done := make(chan error, 1)
		go func() {
			_, err := svc.Calls(context.Background())
			done <- err
		}()
		select {
		case err := <-done:
			release()
			if err != nil {
				t.Errorf("Calls with the lock of %s held: %v", src, err)
			}
		case <-time.After(5 * time.Second):
			// Released, the blocked call ends, so no goroutine stays behind.
			release()
			err := <-done
			t.Errorf("Calls waited for the lock of %s (error once released: %v)", src, err)
		}
	}
}

// TestSourceCallsFields pins the fields of SourceCalls: it is shown to every
// member, so it never gains a path hint, a last 4 or a token (ADR 0031
// decisions 1 and 10).
func TestSourceCallsFields(t *testing.T) {
	t.Parallel()
	var got []string
	for _, f := range reflect.VisibleFields(reflect.TypeFor[monitoring.SourceCalls]()) {
		got = append(got, f.Name)
	}
	if want := []string{"Source", "Set", "LastAcceptedAt"}; !slices.Equal(got, want) {
		t.Errorf("SourceCalls fields = %v, want exactly %v", got, want)
	}
}

// countRows returns count(*) of from, a table name with an optional WHERE.
func countRows(t *testing.T, db *platformsqlite.DB, from string) int {
	t.Helper()
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), "SELECT count(*) FROM "+from).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
