package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
	"github.com/daniel-vuky/ops-copilot/internal/apikeys/adapters/httpapi"
	apikeyssqlite "github.com/daniel-vuky/ops-copilot/internal/apikeys/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	authsqlite "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// testNow is the start time of every test, on a whole second.
var testNow = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

// testClock is a clock.Clock a test moves forward.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// The people of these tests. Only example domains appear here.
var (
	admin  = auth.Principal{Email: "ops@example.com", Name: "Ops Example", Role: auth.RoleAdmin}
	member = auth.Principal{Email: "mia@example.org", Name: "Mia Example", Role: auth.RoleMember}
	other  = auth.Principal{Email: "bao@example.net", Name: "Bao Example", Role: auth.RoleMember}
)

// testTZ is the DISPLAY_TZ these tests register.
const testTZ = "Asia/Ho_Chi_Minh"

// keysPath is the list and create route.
const keysPath = "/api/keys"

// revokePath is the revoke route of id.
func revokePath(id int64) string { return fmt.Sprintf("/api/keys/%d/revoke", id) }

// apiMux is the APIMux of the handler tests: a plain mux, with the
// Principal put in the context by env.serve as the /api guard would.
type apiMux struct{ mux *http.ServeMux }

func (m apiMux) HandleAPI(pattern string, h http.Handler) { m.mux.Handle(pattern, h) }

// The routes mount on the real sign-in adapter, behind its guard.
var _ httpapi.APIMux = (*authhttp.Handlers)(nil)

// logBuffer is a bytes.Buffer safe for concurrent writes.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// env is the key routes on the real service and a real database.
type env struct {
	t      *testing.T
	db     *platformsqlite.DB
	clock  *testClock
	svc    *apikeys.Service
	mux    *http.ServeMux
	logs   *logBuffer
	logger *slog.Logger
}

// openDB opens a migrated database in a temporary folder.
func openDB(t *testing.T) *platformsqlite.DB {
	t.Helper()
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{
		Dir:        t.TempDir(),
		Migrations: platformsqlite.EmbeddedMigrations(),
		Logger:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	// Close is idempotent, so a test may close db early to make the store
	// fail.
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return db
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := openDB(t)
	logs := &logBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	clk := &testClock{now: testNow}
	svc := apikeys.NewService(apikeys.ServiceDeps{
		Repo:      apikeyssqlite.NewStore(db),
		Tx:        db,
		Clock:     clk,
		Allowlist: auth.NewAllowlist([]string{admin.Email, member.Email, other.Email}, nil, []string{admin.Email}),
		Logger:    logger,
	})
	mux := http.NewServeMux()
	httpapi.Register(apiMux{mux}, svc, testTZ)
	return &env{t: t, db: db, clock: clk, svc: svc, mux: mux, logs: logs, logger: logger}
}

// result is a response with its body read.
type result struct {
	status int
	header http.Header
	body   []byte
}

// serve sends req as p (no Principal when p is nil) with the test logger
// in the context, as the request logger middleware would.
func (e *env) serve(p *auth.Principal, req *http.Request) result {
	e.t.Helper()
	ctx := logging.WithLogger(req.Context(), e.logger)
	if p != nil {
		ctx = auth.WithPrincipal(ctx, *p)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req.WithContext(ctx))
	return readResult(e.t, rec)
}

func readResult(t *testing.T, rec *httptest.ResponseRecorder) result {
	t.Helper()
	res := rec.Result()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return result{status: res.StatusCode, header: res.Header, body: body}
}

// do sends method target with body (none when "") as p.
func (e *env) do(p *auth.Principal, method, target, body string) result {
	e.t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	return e.serve(p, httptest.NewRequest(method, target, r))
}

// createBody is the JSON of a create request.
func createBody(name string, days int) string {
	b, _ := json.Marshal(map[string]any{"name": name, "expires_in_days": days})
	return string(b)
}

// keyJSON is one key of the answers, as the SPA reads it.
type keyJSON struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Owner      string  `json:"owner"`
	Prefix     string  `json:"prefix"`
	Scope      string  `json:"scope"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
	ExpiresAt  string  `json:"expires_at"`
	Key        string  `json:"key"`
}

// listJSON is the answer of GET /api/keys.
type listJSON struct {
	Keys      []keyJSON `json:"keys"`
	DisplayTZ string    `json:"display_tz"`
}

// create posts a key as p and fails unless it is 201.
func (e *env) create(p auth.Principal, name string, days int) keyJSON {
	e.t.Helper()
	res := e.do(&p, http.MethodPost, keysPath, createBody(name, days))
	if res.status != http.StatusCreated {
		e.t.Fatalf("POST %s: status %d, body %s", keysPath, res.status, res.body)
	}
	return decode[keyJSON](e.t, res)
}

// list answers GET /api/keys as p and fails unless it is 200.
func (e *env) list(p auth.Principal) listJSON {
	e.t.Helper()
	res := e.do(&p, http.MethodGet, keysPath, "")
	if res.status != http.StatusOK {
		e.t.Fatalf("GET %s: status %d, body %s", keysPath, res.status, res.body)
	}
	return decode[listJSON](e.t, res)
}

func decode[T any](t *testing.T, res result) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(res.body, &v); err != nil {
		t.Fatalf("decode %s: %v", res.body, err)
	}
	return v
}

// errBody is the JSON error envelope of ADR 0007 §6.
type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// wantError fails unless res is status with code in the bare envelope,
// and returns the message.
func wantError(t *testing.T, res result, status int, code string) string {
	t.Helper()
	if res.status != status {
		t.Fatalf("status = %d, want %d; body %s", res.status, status, res.body)
	}
	var raw map[string]map[string]any
	if err := json.Unmarshal(res.body, &raw); err != nil {
		t.Fatalf("decode %s: %v", res.body, err)
	}
	if len(raw) != 1 || len(raw["error"]) != 2 {
		t.Errorf("envelope = %s, want only error.code and error.message", res.body)
	}
	b := decode[errBody](t, res)
	if b.Error.Code != code {
		t.Errorf("code = %q, want %q; body %s", b.Error.Code, code, res.body)
	}
	if b.Error.Message == "" {
		t.Error("message is empty")
	}
	return b.Error.Message
}

// members returns the member names of the JSON object raw, sorted.
func members(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// itemMembers are the members of one listed key, sorted (ADR 0014
// decision 8).
var itemMembers = []string{"created_at", "expires_at", "id", "last_used_at", "name", "owner", "prefix", "scope"}

func TestListShape(t *testing.T) {
	e := newEnv(t)
	first := e.create(member, "laptop", 30)
	e.clock.advance(time.Second)
	second := e.create(member, "ci runner", 365)

	res := e.do(&member, http.MethodGet, keysPath, "")
	if res.status != http.StatusOK {
		t.Fatalf("status %d, body %s", res.status, res.body)
	}
	if ct := res.header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(res.body, &top); err != nil {
		t.Fatal(err)
	}
	if got := members(t, res.body); !slices.Equal(got, []string{"display_tz", "keys"}) {
		t.Errorf("answer members = %v, want display_tz and keys", got)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(top["keys"], &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("keys = %s, want 2", top["keys"])
	}
	for _, it := range items {
		if got := members(t, it); !slices.Equal(got, itemMembers) {
			t.Errorf("item members = %v, want %v", got, itemMembers)
		}
		if !bytes.Contains(it, []byte(`"last_used_at":null`)) {
			t.Errorf("item %s: last_used_at is not null", it)
		}
	}

	l := decode[listJSON](t, res)
	if l.DisplayTZ != testTZ {
		t.Errorf("display_tz = %q, want %q", l.DisplayTZ, testTZ)
	}
	want := []keyJSON{
		{
			ID: second.ID, Name: "ci runner", Owner: member.Email, Prefix: second.Prefix, Scope: "docs:read",
			CreatedAt: "2026-12-01T09:30:01Z", ExpiresAt: "2027-12-01T09:30:01Z",
		},
		{
			ID: first.ID, Name: "laptop", Owner: member.Email, Prefix: first.Prefix, Scope: "docs:read",
			CreatedAt: "2026-12-01T09:30:00Z", ExpiresAt: "2026-12-31T09:30:00Z",
		},
	}
	if !slices.EqualFunc(l.Keys, want, equalKey) {
		t.Errorf("keys = %+v, want %+v (newest first)", l.Keys, want)
	}
}

func equalKey(a, b keyJSON) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Owner == b.Owner && a.Prefix == b.Prefix &&
		a.Scope == b.Scope && a.CreatedAt == b.CreatedAt && a.ExpiresAt == b.ExpiresAt &&
		a.Key == b.Key && (a.LastUsedAt == nil) == (b.LastUsedAt == nil) &&
		(a.LastUsedAt == nil || *a.LastUsedAt == *b.LastUsedAt)
}

func TestListNeverNull(t *testing.T) {
	e := newEnv(t)
	res := e.do(&member, http.MethodGet, keysPath, "")
	if res.status != http.StatusOK {
		t.Errorf("status = %d, want 200", res.status)
	}
	if string(res.body) != `{"keys":[],"display_tz":"`+testTZ+`"}` {
		t.Errorf("body = %s", res.body)
	}
}

func TestListLastUsedInUTC(t *testing.T) {
	e := newEnv(t)
	k := e.create(member, "laptop", 30)
	e.clock.advance(90 * time.Second)
	e.svc.Touch(t.Context(), k.ID)
	got := e.list(member).Keys
	if len(got) != 1 || got[0].LastUsedAt == nil || *got[0].LastUsedAt != "2026-12-01T09:31:30Z" {
		t.Errorf("keys = %+v, want last_used_at 2026-12-01T09:31:30Z", got)
	}
}

func TestListOwnOrEveryone(t *testing.T) {
	e := newEnv(t)
	mine := e.create(member, "mine", 30)
	theirs := e.create(other, "theirs", 30)
	revoked := e.create(member, "revoked", 30)
	e.create(member, "short", 1)
	if res := e.do(&member, http.MethodPost, revokePath(revoked.ID), ""); res.status != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", res.status, res.body)
	}
	e.clock.advance(24 * time.Hour) // "short" expires

	ids := func(l listJSON) []int64 {
		var out []int64
		for _, k := range l.Keys {
			out = append(out, k.ID)
		}
		return out
	}
	if got := ids(e.list(member)); !slices.Equal(got, []int64{mine.ID}) {
		t.Errorf("member sees %v, want only %d", got, mine.ID)
	}
	if got := ids(e.list(admin)); !slices.Equal(got, []int64{theirs.ID, mine.ID}) {
		t.Errorf("admin sees %v, want %d and %d", got, theirs.ID, mine.ID)
	}
	for _, k := range e.list(admin).Keys {
		if k.ID == theirs.ID && k.Owner != other.Email {
			t.Errorf("owner = %q, want %q", k.Owner, other.Email)
		}
	}
}

// createMembers are the members of the create answer, sorted: the listed
// key's and the key itself (ADR 0014 decision 8).
var createMembers = []string{
	"created_at", "expires_at", "id", "key", "last_used_at", "name", "owner", "prefix", "scope",
}

func TestCreateShape(t *testing.T) {
	e := newEnv(t)
	res := e.do(&member, http.MethodPost, keysPath, `{"name":"  laptop  ","expires_in_days":90}`)
	if res.status != http.StatusCreated {
		t.Fatalf("status %d, body %s", res.status, res.body)
	}
	if cc := res.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if ct := res.header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if got := members(t, res.body); !slices.Equal(got, createMembers) {
		t.Errorf("members = %v, want %v", got, createMembers)
	}
	if !bytes.Contains(res.body, []byte(`"last_used_at":null`)) {
		t.Errorf("last_used_at is not null: %s", res.body)
	}
	k := decode[keyJSON](t, res)
	if !apikeys.ValidKeyShape(k.Key) || len(k.Key) != 46 {
		t.Errorf("key %q is not oc_ and 43 base64url characters", k.Key)
	}
	want := keyJSON{
		ID: k.ID, Name: "laptop", Owner: member.Email, Prefix: k.Key[:7], Scope: "docs:read",
		CreatedAt: "2026-12-01T09:30:00Z", ExpiresAt: "2027-03-01T09:30:00Z", Key: k.Key,
	}
	if !equalKey(k, want) {
		t.Errorf("answer = %+v, want %+v", k, want)
	}
	if k.ID <= 0 {
		t.Errorf("id = %d", k.ID)
	}

	// The key itself is never listed, and the key works.
	listed := e.do(&member, http.MethodGet, keysPath, "")
	if bytes.Contains(listed.body, []byte(k.Key)) || bytes.Contains(listed.body, []byte(`"key"`)) {
		t.Errorf("list holds the key: %s", listed.body)
	}
	if p, id, err := e.svc.Check(t.Context(), k.Key); err != nil || id != k.ID || p.Email != member.Email {
		t.Errorf("Check = %+v, %d, %v", p, id, err)
	}
	if strings.Contains(e.logs.String(), k.Key) || strings.Contains(e.logs.String(), k.Key[7:]) {
		t.Errorf("logs hold the key: %s", e.logs.String())
	}
}

// TestMaxBodyBytesIs4KiB pins the create body bound of ADR 0014 decision
// 8; the other body tests are relative to it.
func TestMaxBodyBytesIs4KiB(t *testing.T) {
	if httpapi.MaxBodyBytes != 4<<10 {
		t.Errorf("MaxBodyBytes = %d, want %d (4 KiB, ADR 0014 decision 8)", httpapi.MaxBodyBytes, 4<<10)
	}
}

func TestCreateBodyOverLimitTooLarge(t *testing.T) {
	e := newEnv(t)
	body := createBody("laptop", 30)
	body += strings.Repeat(" ", httpapi.MaxBodyBytes+1-len(body))
	for _, chunked := range []bool{false, true} {
		t.Run(fmt.Sprintf("chunked=%v", chunked), func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, keysPath, strings.NewReader(body))
			if chunked {
				req.ContentLength = -1
			}
			wantError(t, e.serve(&member, req), http.StatusRequestEntityTooLarge, "too_large")
		})
	}
	if l := e.list(member); len(l.Keys) != 0 {
		t.Errorf("keys = %+v, want none", l.Keys)
	}
}

func TestCreateBodyAtLimitAccepted(t *testing.T) {
	e := newEnv(t)
	body := createBody("laptop", 30)
	body += strings.Repeat(" ", httpapi.MaxBodyBytes-len(body))
	req := httptest.NewRequest(http.MethodPost, keysPath, strings.NewReader(body))
	req.ContentLength = -1
	if res := e.serve(&member, req); res.status != http.StatusCreated {
		t.Errorf("status = %d; body %s", res.status, res.body)
	}
}

func TestCreateMalformedBodies(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct{ name, body string }{
		{"empty", ""},
		{"not json", "name=x&expires_in_days=30"},
		{"array", "[]"},
		{"string", `"x"`},
		{"null", "null"},
		{"trailing", createBody("a", 30) + "{}"},
		{"truncated", `{"name":"a"`},
		{"unknown field", `{"name":"a","expires_in_days":30,"scope":"docs:read"}`},
		{"missing name", `{"expires_in_days":30}`},
		{"null name", `{"name":null,"expires_in_days":30}`},
		{"missing days", `{"name":"a"}`},
		{"null days", `{"name":"a","expires_in_days":null}`},
		{"name not string", `{"name":7,"expires_in_days":30}`},
		{"days as string", `{"name":"a","expires_in_days":"30"}`},
		{"days fraction", `{"name":"a","expires_in_days":1.5}`},
		{"days exponent", `{"name":"a","expires_in_days":3e1}`},
		{"days past int", `{"name":"a","expires_in_days":99999999999999999999}`},
		{"name in other case", `{"Name":"a","expires_in_days":30}`},
		{"days in other case", `{"name":"a","Expires_In_Days":30}`},
		{"duplicate name", `{"name":"a","expires_in_days":30,"name":"b"}`},
		{"duplicate escaped", `{"name":"a","expires_in_days":30,"n` + jsonEscape("0061") + `me":"b"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantError(t, e.do(&member, http.MethodPost, keysPath, tc.body), http.StatusBadRequest, "bad_request")
		})
	}
	if l := e.list(member); len(l.Keys) != 0 {
		t.Errorf("keys = %+v, want none", l.Keys)
	}
}

func TestCreateInvalidNameOrExpiry(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		name, keyName string
		days          int
		about         string
	}{
		{"empty name", "", 30, "name"},
		{"blank name", "   ", 30, "name"},
		{"long name", strings.Repeat("é", 101), 30, "name"},
		{"control", "lap\u0007top", 30, "name"},
		{"format", "lap\u200btop", 30, "name"},
		{"line separator", "lap\u2028top", 30, "name"},
		{"paragraph separator", "lap\u2029top", 30, "name"},
		{"zero days", "laptop", 0, "expire"},
		{"negative days", "laptop", -1, "expire"},
		{"366 days", "laptop", 366, "expire"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := wantError(t, e.do(&member, http.MethodPost, keysPath, createBody(tc.keyName, tc.days)),
				http.StatusBadRequest, "bad_request")
			if !strings.Contains(msg, tc.about) {
				t.Errorf("message %q does not mention %q", msg, tc.about)
			}
		})
	}
	if l := e.list(member); len(l.Keys) != 0 {
		t.Errorf("keys = %+v, want none", l.Keys)
	}
	if logs := e.logs.String(); strings.Contains(logs, "lap") {
		t.Errorf("logs hold input: %s", logs)
	}
	// The bounds themselves are accepted.
	e.create(member, strings.Repeat("é", 100), 1)
	e.create(member, "x", 365)
}

func TestCreateTwentyFirstKeyDuplicate(t *testing.T) {
	e := newEnv(t)
	var first keyJSON
	for i := range apikeys.MaxLive {
		k := e.create(member, fmt.Sprintf("key %d", i), 30)
		if i == 0 {
			first = k
		}
	}
	msg := wantError(t, e.do(&member, http.MethodPost, keysPath, createBody("one more", 30)),
		http.StatusConflict, "duplicate")
	if !strings.Contains(msg, "20") || !strings.Contains(msg, "revoke") {
		t.Errorf("message %q does not say the cap and what to do", msg)
	}
	if strings.Contains(msg, "apikeys:") {
		t.Errorf("message %q is the domain error text", msg)
	}
	// Another person is not limited by member's keys.
	e.create(other, "theirs", 30)
	// After a revoke, the next key fits.
	if res := e.do(&member, http.MethodPost, revokePath(first.ID), ""); res.status != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", res.status, res.body)
	}
	e.create(member, "one more", 30)
}

func TestRevokeForeignOrUnknownNotFoundByteEqual(t *testing.T) {
	e := newEnv(t)
	theirs := e.create(other, "theirs", 30)
	foreign := e.do(&member, http.MethodPost, revokePath(theirs.ID), "")
	unknown := e.do(&member, http.MethodPost, revokePath(theirs.ID+100), "")
	wantError(t, foreign, http.StatusNotFound, "not_found")
	wantError(t, unknown, http.StatusNotFound, "not_found")
	if !bytes.Equal(foreign.body, unknown.body) {
		t.Errorf("another's id answered %s, an unknown id %s; want byte-equal", foreign.body, unknown.body)
	}
	if !equalHeaders(foreign.header, unknown.header) {
		t.Errorf("headers differ: %v and %v", foreign.header, unknown.header)
	}
	if l := e.list(other); len(l.Keys) != 1 {
		t.Errorf("the key of another person was revoked: %+v", l.Keys)
	}
	// An admin unknown id is 404 too.
	wantError(t, e.do(&admin, http.MethodPost, revokePath(theirs.ID+100), ""), http.StatusNotFound, "not_found")
}

func equalHeaders(a, b http.Header) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			return false
		}
	}
	return true
}

func TestRevokeMalformedIDNotFound(t *testing.T) {
	e := newEnv(t)
	k := e.create(member, "laptop", 30)
	unknown := e.do(&member, http.MethodPost, revokePath(k.ID+100), "")
	for _, id := range []string{"0", "-1", "+1", "01", "1.0", "abc", "0x1", "99999999999999999999", "%201"} {
		t.Run(id, func(t *testing.T) {
			res := e.do(&member, http.MethodPost, "/api/keys/"+id+"/revoke", "")
			wantError(t, res, http.StatusNotFound, "not_found")
			if !bytes.Equal(res.body, unknown.body) {
				t.Errorf("body %s, want %s", res.body, unknown.body)
			}
		})
	}
	if l := e.list(member); len(l.Keys) != 1 {
		t.Errorf("keys = %+v, want the key still live", l.Keys)
	}
}

func TestRevokeTwice(t *testing.T) {
	e := newEnv(t)
	k := e.create(member, "laptop", 30)
	for i := range 2 {
		res := e.do(&member, http.MethodPost, revokePath(k.ID), "")
		if res.status != http.StatusNoContent || len(res.body) != 0 {
			t.Errorf("revoke %d: status %d, body %q; want 204 and no body", i+1, res.status, res.body)
		}
	}
	if l := e.list(member); len(l.Keys) != 0 {
		t.Errorf("keys = %+v, want none", l.Keys)
	}
	if _, _, err := e.svc.Check(t.Context(), k.Key); !errors.Is(err, apikeys.ErrRefused) {
		t.Errorf("Check of the revoked key = %v, want ErrRefused", err)
	}
}

func TestRevokeExpiredNoContent(t *testing.T) {
	e := newEnv(t)
	k := e.create(member, "short", 1)
	e.clock.advance(48 * time.Hour)
	if res := e.do(&member, http.MethodPost, revokePath(k.ID), ""); res.status != http.StatusNoContent {
		t.Errorf("status %d, body %s; want 204", res.status, res.body)
	}
}

func TestAdminRevokesAnyone(t *testing.T) {
	e := newEnv(t)
	k := e.create(member, "laptop", 30)
	if res := e.do(&admin, http.MethodPost, revokePath(k.ID), ""); res.status != http.StatusNoContent {
		t.Fatalf("status %d, body %s", res.status, res.body)
	}
	if l := e.list(member); len(l.Keys) != 0 {
		t.Errorf("keys = %+v, want none", l.Keys)
	}
}

func TestRevokeIgnoresBody(t *testing.T) {
	e := newEnv(t)
	k := e.create(member, "laptop", 30)
	res := e.do(&member, http.MethodPost, revokePath(k.ID), `{"anything":true}`)
	if res.status != http.StatusNoContent {
		t.Errorf("status %d, body %s; want 204", res.status, res.body)
	}
}

// stalledReader fails as a body read past the read deadline of ADR 0009 §2
// does.
type stalledReader struct{}

func (stalledReader) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

func TestCreateStalledBody(t *testing.T) {
	e := newEnv(t)
	req := httptest.NewRequest(http.MethodPost, keysPath, stalledReader{})
	req.ContentLength = -1
	msg := wantError(t, e.serve(&member, req), http.StatusBadRequest, "bad_request")
	if !strings.Contains(msg, "too long") {
		t.Errorf("message = %q", msg)
	}
}

func TestNoPrincipalInternal(t *testing.T) {
	e := newEnv(t)
	k := e.create(member, "laptop", 30)
	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, keysPath, ""},
		{http.MethodPost, keysPath, createBody("x", 30)},
		{http.MethodPost, revokePath(k.ID), ""},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			wantError(t, e.do(nil, tc.method, tc.target, tc.body), http.StatusInternalServerError, "internal")
		})
	}
	if l := e.list(member); len(l.Keys) != 1 {
		t.Errorf("keys = %+v, want the one key", l.Keys)
	}
}

func TestStoreFaultInternal(t *testing.T) {
	e := newEnv(t)
	if err := e.db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, tc := range []struct{ method, target, body, op string }{
		{http.MethodGet, keysPath, "", "list"},
		{http.MethodPost, keysPath, createBody("marker", 30), "create"},
		{http.MethodPost, revokePath(1), "", "revoke"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			if msg := wantError(t, e.do(&member, tc.method, tc.target, tc.body),
				http.StatusInternalServerError, "internal"); msg != "internal error" {
				t.Errorf("message = %q", msg)
			}
		})
	}
	logs := e.logs.String()
	for _, op := range []string{"list", "create", "revoke"} {
		if !strings.Contains(logs, `"op":"`+op+`"`) {
			t.Errorf("no fault line for %s: %s", op, logs)
		}
	}
	if !strings.Contains(logs, `"msg":"API key request failed"`) {
		t.Errorf("logs = %s", logs)
	}
	if strings.Contains(logs, "marker") {
		t.Errorf("logs hold input: %s", logs)
	}
}

func TestRegisterPanicsWithoutService(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Register(nil service) did not panic")
		}
	}()
	httpapi.Register(apiMux{http.NewServeMux()}, nil, testTZ)
}

// guardEnv is the key routes behind the real /api guard, on real
// sessions, as cmd/ops-copilot mounts them.
type guardEnv struct {
	t        *testing.T
	db       *platformsqlite.DB
	svc      *apikeys.Service
	sessions *authsqlite.SessionStore
	router   *httpserver.Router
}

func newGuardEnv(t *testing.T) *guardEnv {
	t.Helper()
	db := openDB(t)
	logger := slog.New(slog.DiscardHandler)
	allow := auth.NewAllowlist([]string{admin.Email, member.Email}, nil, []string{admin.Email})
	sealer, err := auth.NewLoginSealer()
	if err != nil {
		t.Fatalf("NewLoginSealer: %v", err)
	}
	sessions := authsqlite.NewSessionStore(db)
	authSvc := auth.NewService(auth.ServiceDeps{
		Sessions: sessions, Provider: noProvider{}, Tx: db, Clock: clock.System{}, Allowlist: allow, Sealer: sealer,
	})
	svc := apikeys.NewService(apikeys.ServiceDeps{
		Repo: apikeyssqlite.NewStore(db), Tx: db, Allowlist: allow, Logger: logger,
	})
	signIn := authhttp.New(authSvc, authhttp.Options{Logger: logger})
	httpapi.Register(signIn, svc, testTZ)
	return &guardEnv{
		t: t, db: db, svc: svc, sessions: sessions,
		router: httpserver.NewRouter(logger, nil, nil, signIn.API(), nil),
	}
}

// noProvider is an auth.IdentityProvider these tests never reach.
type noProvider struct{}

func (noProvider) AuthCodeURL(context.Context, string, string, string) (string, error) {
	return "", fmt.Errorf("no provider in this test")
}

func (noProvider) Exchange(context.Context, string, string, string) (auth.Identity, error) {
	return auth.Identity{}, fmt.Errorf("no provider in this test")
}

// session stores a session for email valid for an hour and returns its
// cookie value.
func (g *guardEnv) session(email string) string {
	g.t.Helper()
	id, err := auth.NewToken()
	if err != nil {
		g.t.Fatal(err)
	}
	now := time.Now()
	if err := g.db.Write(g.t.Context(), func(ctx context.Context) error {
		return g.sessions.CreateSession(ctx, auth.Session{
			IDHash: auth.HashToken(id), Email: email, Name: "Example", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		})
	}); err != nil {
		g.t.Fatalf("CreateSession: %v", err)
	}
	return id
}

func (g *guardEnv) serve(req *http.Request) result {
	g.t.Helper()
	rec := httptest.NewRecorder()
	g.router.ServeHTTP(rec, req)
	return readResult(g.t, rec)
}

// TestGuardRefusesAPIKeys: /api/* never accepts a key (ADR 0014 decision
// 8). With no session, a request carrying a real live key, its 43-character
// part, or a synthetic key, in Authorization: Bearer, in x-api-key, in both,
// or as the session cookie value is 401 unauthenticated on every route
// registered here, and changes nothing.
func TestGuardRefusesAPIKeys(t *testing.T) {
	g := newGuardEnv(t)
	k, key, err := g.svc.Create(t.Context(), auth.Principal{Email: member.Email, Role: auth.RoleMember}, "laptop", 30)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	synthetic := apikeys.KeyPrefix + strings.Repeat("A", 42) + "E"
	routes := []struct{ method, target, body string }{
		{http.MethodGet, keysPath, ""},
		{http.MethodPost, keysPath, createBody("smuggled", 30)},
		{http.MethodPost, revokePath(k.ID), ""},
	}
	headers := []struct {
		name string
		set  func(h http.Header, v string)
	}{
		{"bearer", func(h http.Header, v string) { h.Set("Authorization", "Bearer "+v) }},
		{"x-api-key", func(h http.Header, v string) { h.Set("x-api-key", v) }},
		{"both", func(h http.Header, v string) {
			h.Set("Authorization", "Bearer "+v)
			h.Set("X-Api-Key", v)
		}},
		{"session cookie", func(h http.Header, v string) { h.Set("Cookie", "__Host-oc_session="+v) }},
	}
	for _, r := range routes {
		for _, hd := range headers {
			for _, v := range []string{key, key[len(apikeys.KeyPrefix):], synthetic} {
				var body io.Reader
				if r.body != "" {
					body = strings.NewReader(r.body)
				}
				req := httptest.NewRequest(r.method, r.target, body)
				hd.set(req.Header, v)
				// A CSRF token for a session that is not there changes nothing.
				req.Header.Set("X-CSRF-Token", auth.CSRFToken(v))
				res := g.serve(req)
				if res.status != http.StatusUnauthorized {
					t.Errorf("%s %s with %s: status %d, body %s; want 401", r.method, r.target, hd.name, res.status, res.body)
					continue
				}
				var b errBody
				if err := json.Unmarshal(res.body, &b); err != nil || b.Error.Code != "unauthenticated" {
					t.Errorf("%s %s with %s: body %s, want unauthenticated", r.method, r.target, hd.name, res.body)
				}
			}
		}
	}
	// Nothing was created or revoked.
	keys, err := g.svc.List(t.Context(), auth.Principal{Email: admin.Email, Role: auth.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].ID != k.ID {
		t.Errorf("keys = %+v, want the one key still live", keys)
	}

	// With a session, the same routes serve (the guard, then this package).
	s := g.session(member.Email)
	signed := func(method, target, body string) result {
		var rb io.Reader
		if body != "" {
			rb = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, rb)
		req.Header.Add("Cookie", "__Host-oc_session="+s)
		req.Header.Set("X-CSRF-Token", auth.CSRFToken(s))
		return g.serve(req)
	}
	if res := signed(http.MethodGet, keysPath, ""); res.status != http.StatusOK {
		t.Errorf("GET with a session: %d %s", res.status, res.body)
	}
	if res := signed(http.MethodPost, keysPath, createBody("second", 30)); res.status != http.StatusCreated {
		t.Errorf("POST with a session: %d %s", res.status, res.body)
	} else if cc := res.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	if res := signed(http.MethodPost, revokePath(k.ID), ""); res.status != http.StatusNoContent {
		t.Errorf("revoke with a session: %d %s", res.status, res.body)
	}
	if res := signed(http.MethodGet, revokePath(k.ID), ""); res.status != http.StatusMethodNotAllowed {
		t.Errorf("GET revoke: %d %s, want 405", res.status, res.body)
	}
}

// jsonEscape returns the JSON string escape of the UTF-16 code unit hex
// (four hex digits): a backslash, "u" and hex. It is built here, not
// written in the source, so no tool turns it into the character.
func jsonEscape(hex string) string { return string(rune(0x5c)) + "u" + hex }

// nameBody is a create body whose name is the JSON string content s,
// written as is (escapes included) and expiring in 30 days.
func nameBody(s string) string {
	return `{"name":"` + s + `","expires_in_days":30}`
}

// TestCreateRefusesInvalidText: a body that is not valid UTF-8, or that
// escapes a UTF-16 surrogate without its pair, is refused with 400
// bad_request. encoding/json would turn either into U+FFFD before the
// domain's UTF-8 check could see it, and store a name nobody typed.
// U+FFFD itself (raw or escaped), a surrogate pair in either case and an
// escaped backslash before "ud800" are text and accepted.
func TestCreateRefusesInvalidText(t *testing.T) {
	e := newEnv(t)
	hi, lo := jsonEscape("d800"), jsonEscape("dc00")
	for _, tc := range []struct{ name, body string }{
		{"invalid bytes in name", nameBody("a\xff\xfeb")},
		{"invalid bytes outside strings", nameBody("a") + "\xff"},
		{"lone high surrogate", nameBody("a" + hi + "b")},
		{"lone low surrogate", nameBody("a" + lo + "b")},
		{"high surrogate at end", nameBody("a" + jsonEscape("D800"))},
		{"high then non-low", nameBody("a" + hi + jsonEscape("0041"))},
		{"two highs", nameBody("a" + hi + hi)},
		{"low then high", nameBody("a" + lo + hi)},
		{"lone last high surrogate", nameBody("a" + jsonEscape("dbff") + "b")},
		{"lone last low surrogate", nameBody("a" + jsonEscape("dfff") + "b")},
		{"surrogate in member name", `{"name":"a","expires_in_days":30,"` + hi + `":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := wantError(t, e.do(&member, http.MethodPost, keysPath, tc.body), http.StatusBadRequest, "bad_request")
			if msg != "the request body holds text that is not valid Unicode" {
				t.Errorf("message = %q, want the invalid-text message", msg)
			}
		})
	}
	if l := e.list(member); len(l.Keys) != 0 {
		t.Errorf("keys = %+v, want none", l.Keys)
	}

	const replacement = "a\xef\xbf\xbdb" // U+FFFD between a and b
	const emoji = "a\U0001F600b"
	bs := string(rune(0x5c))
	for _, tc := range []struct{ name, body, want string }{
		{"replacement character", nameBody(replacement), replacement},
		{"escaped replacement character", nameBody("a" + jsonEscape("fffd") + "b"), replacement},
		{"surrogate pair", nameBody("a" + jsonEscape("d83d") + jsonEscape("de00") + "b"), emoji},
		{"upper-case pair", nameBody("a" + jsonEscape("D83D") + jsonEscape("DE00") + "b"), emoji},
		{"escaped backslash", nameBody("a" + bs + hi + "b"), "a" + bs + "ud800b"},
		{"escaped backslash pair", nameBody("a" + bs + bs + "b"), "a" + bs + "b"},
		{"first pair", nameBody("a" + jsonEscape("d800") + jsonEscape("dc00") + "b"), "a\U00010000b"},
		{"last pair", nameBody("a" + jsonEscape("dbff") + jsonEscape("dfff") + "b"), "a\U0010FFFFb"},
		{"below the surrogates", nameBody("a" + jsonEscape("d7ff") + "b"), "a\xed\x9f\xbfb"},
		{"above the surrogates", nameBody("a" + jsonEscape("e000") + "b"), "a\xee\x80\x80b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := e.do(&member, http.MethodPost, keysPath, tc.body)
			if res.status != http.StatusCreated {
				t.Fatalf("status %d, body %s; want 201", res.status, res.body)
			}
			if got := decode[keyJSON](t, res).Name; got != tc.want {
				t.Errorf("name = %q, want %q", got, tc.want)
			}
		})
	}
}
