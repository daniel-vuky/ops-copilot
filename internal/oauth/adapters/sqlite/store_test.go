package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// testNow is the "now" of these tests, on a whole millisecond so it
// survives the round trip through Unix ms.
var testNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const (
	testResource = "https://ops.example.test/mcp"
	testScope    = "docs:read"
	testRedirect = "http://127.0.0.1:33418/callback"
)

// openStore opens a database with the embedded migrations in a temp dir
// and returns it with a store on it.
func openStore(t *testing.T) (*platformsqlite.DB, *Store) {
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
	return db, NewStore(db)
}

// write runs fn in its own Write and returns the Write's error.
func write(t *testing.T, db *platformsqlite.DB, fn func(ctx context.Context) error) error {
	t.Helper()
	return db.Write(t.Context(), fn)
}

// mustWrite runs fn in its own Write and fails the test on error.
func mustWrite(t *testing.T, db *platformsqlite.DB, fn func(ctx context.Context) error) {
	t.Helper()
	if err := write(t, db, fn); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// count returns the number of rows of table.
func count(t *testing.T, db *platformsqlite.DB, table string) int {
	t.Helper()
	var n int
	if err := db.Reader().QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// execSQL runs one raw statement in its own Write.
func execSQL(t *testing.T, db *platformsqlite.DB, query string, args ...any) error {
	t.Helper()
	return write(t, db, func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, query, args...)
		return err
	})
}

// clientIDFor returns a valid client_id derived from name: 32 bytes as
// base64url, 43 characters.
func clientIDFor(name string) string {
	sum := sha256.Sum256([]byte("client:" + name))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// challengeFor returns a valid S256 code_challenge derived from name.
func challengeFor(name string) string {
	sum := sha256.Sum256([]byte("verifier:" + name))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func ptr(t time.Time) *time.Time { return &t }

// publicClient returns a public client named name, created at.
func publicClient(name string, at time.Time) oauth.Client {
	return oauth.Client{
		ClientID:     clientIDFor(name),
		AuthMethod:   oauth.AuthNone,
		Name:         name,
		RedirectURIs: []string{testRedirect},
		CreatedAt:    at,
	}
}

// confidentialClient returns a client_secret_basic client named name.
func confidentialClient(name string, at time.Time) oauth.Client {
	c := publicClient(name, at)
	c.AuthMethod = oauth.AuthSecretBasic
	c.SecretHash = auth.HashToken("secret:" + name)
	c.RedirectURIs = []string{"https://app.example.test/cb", "http://localhost/cb"}
	return c
}

// insertClient inserts c with cap 500 and returns its row id.
func insertClient(t *testing.T, db *platformsqlite.DB, st *Store, c oauth.Client) int64 {
	t.Helper()
	insertClientCap(t, db, st, c, 500)
	got, ok, err := st.ClientByID(t.Context(), c.ClientID)
	if err != nil || !ok {
		t.Fatalf("ClientByID after insert = %v, %v", ok, err)
	}
	return got.RowID
}

// insertClientCap inserts c with the cap limit and returns evicted.
func insertClientCap(t *testing.T, db *platformsqlite.DB, st *Store, c oauth.Client, limit int) bool {
	t.Helper()
	var evicted bool
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		evicted, err = st.InsertClient(ctx, c, limit)
		return err
	})
	return evicted
}

// newCode returns an unused code named name of client clientRow, created
// at and expiring 10 minutes later.
func newCode(name string, clientRow int64, at time.Time) oauth.Code {
	return oauth.Code{
		Hash:         auth.HashToken("code:" + name),
		ClientRowID:  clientRow,
		RedirectURI:  testRedirect,
		Challenge:    challengeFor(name),
		Resource:     testResource,
		Scope:        testScope,
		Email:        "ana@example.test",
		HostedDomain: "example.test",
		CreatedAt:    at,
		ExpiresAt:    at.Add(10 * time.Minute),
	}
}

func insertCode(t *testing.T, db *platformsqlite.DB, st *Store, c oauth.Code) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error { return st.InsertCode(ctx, c) })
}

// newConnection returns a live connection made from code.
func newConnection(code oauth.Code) oauth.Connection {
	return oauth.Connection{
		ClientRowID:  code.ClientRowID,
		CodeHash:     code.Hash,
		RedirectURI:  code.RedirectURI,
		Email:        code.Email,
		HostedDomain: code.HostedDomain,
		Resource:     code.Resource,
		Scope:        code.Scope,
		CreatedAt:    code.CreatedAt,
		ExpiresAt:    code.CreatedAt.Add(30 * 24 * time.Hour),
	}
}

func createConnection(t *testing.T, db *platformsqlite.DB, st *Store, c oauth.Connection) int64 {
	t.Helper()
	var id int64
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		id, err = st.CreateConnection(ctx, c)
		return err
	})
	return id
}

// newToken returns a token named name of connection conn.
func newToken(name string, conn int64, kind oauth.TokenKind) oauth.Token {
	return oauth.Token{
		Hash:         auth.HashToken("token:" + name),
		ConnectionID: conn,
		Kind:         kind,
		CreatedAt:    testNow,
		ExpiresAt:    testNow.Add(time.Hour),
	}
}

func insertToken(t *testing.T, db *platformsqlite.DB, st *Store, tok oauth.Token) {
	t.Helper()
	mustWrite(t, db, func(ctx context.Context) error { return st.InsertToken(ctx, tok) })
}

// fixture is a client with one code and the connection made from it.
type fixture struct {
	client int64
	code   oauth.Code
	conn   int64
}

func newFixture(t *testing.T, db *platformsqlite.DB, st *Store, name string) fixture {
	t.Helper()
	client := insertClient(t, db, st, publicClient(name, testNow))
	code := newCode(name, client, testNow)
	insertCode(t, db, st, code)
	return fixture{client: client, code: code, conn: createConnection(t, db, st, newConnection(code))}
}

func assertTime(t *testing.T, field string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) || got.Location() != time.UTC {
		t.Errorf("%s = %v, want %v in UTC", field, got, want)
	}
}

func assertTimePtr(t *testing.T, field string, got, want *time.Time) {
	t.Helper()
	switch {
	case got == nil && want == nil:
	case got == nil || want == nil:
		t.Errorf("%s = %v, want %v", field, got, want)
	default:
		assertTime(t, field, *got, *want)
	}
}

func assertClient(t *testing.T, got, want oauth.Client) {
	t.Helper()
	if got.ClientID != want.ClientID || got.AuthMethod != want.AuthMethod || got.Name != want.Name {
		t.Errorf("client = %q %q %q, want %q %q %q",
			got.ClientID, got.AuthMethod, got.Name, want.ClientID, want.AuthMethod, want.Name)
	}
	if !bytes.Equal(got.SecretHash, want.SecretHash) || (got.SecretHash == nil) != (want.SecretHash == nil) {
		t.Errorf("SecretHash = %x, want %x", got.SecretHash, want.SecretHash)
	}
	if !slices.Equal(got.RedirectURIs, want.RedirectURIs) {
		t.Errorf("RedirectURIs = %q, want %q", got.RedirectURIs, want.RedirectURIs)
	}
	assertTime(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTimePtr(t, "CompletedAt", got.CompletedAt, want.CompletedAt)
}

func assertCode(t *testing.T, got, want oauth.Code) {
	t.Helper()
	if !bytes.Equal(got.Hash, want.Hash) || got.ClientRowID != want.ClientRowID {
		t.Errorf("code = %x of %d, want %x of %d", got.Hash, got.ClientRowID, want.Hash, want.ClientRowID)
	}
	if got.RedirectURI != want.RedirectURI || got.Challenge != want.Challenge || got.Resource != want.Resource ||
		got.Scope != want.Scope || got.Email != want.Email || got.HostedDomain != want.HostedDomain {
		t.Errorf("code = %+v, want %+v", got, want)
	}
	assertTime(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTime(t, "ExpiresAt", got.ExpiresAt, want.ExpiresAt)
	assertTimePtr(t, "UsedAt", got.UsedAt, want.UsedAt)
}

func assertConnection(t *testing.T, got, want oauth.Connection) {
	t.Helper()
	if got.ID != want.ID || got.ClientRowID != want.ClientRowID || !bytes.Equal(got.CodeHash, want.CodeHash) {
		t.Errorf("connection = %d of %d from %x, want %d of %d from %x",
			got.ID, got.ClientRowID, got.CodeHash, want.ID, want.ClientRowID, want.CodeHash)
	}
	if got.RedirectURI != want.RedirectURI || got.Email != want.Email || got.HostedDomain != want.HostedDomain ||
		got.Resource != want.Resource || got.Scope != want.Scope {
		t.Errorf("connection = %+v, want %+v", got, want)
	}
	assertTime(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTime(t, "ExpiresAt", got.ExpiresAt, want.ExpiresAt)
	assertTimePtr(t, "RevokedAt", got.RevokedAt, want.RevokedAt)
	assertTimePtr(t, "LastUsedAt", got.LastUsedAt, want.LastUsedAt)
}

func assertToken(t *testing.T, got, want oauth.Token) {
	t.Helper()
	if !bytes.Equal(got.Hash, want.Hash) || got.ConnectionID != want.ConnectionID || got.Kind != want.Kind {
		t.Errorf("token = %x of %d %q, want %x of %d %q",
			got.Hash, got.ConnectionID, got.Kind, want.Hash, want.ConnectionID, want.Kind)
	}
	assertTime(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTime(t, "ExpiresAt", got.ExpiresAt, want.ExpiresAt)
	assertTimePtr(t, "RotatedAt", got.RotatedAt, want.RotatedAt)
}

func TestClientRoundTrip(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)

	for _, want := range []oauth.Client{publicClient("cli", testNow), confidentialClient("web", testNow.Add(time.Second))} {
		row := insertClient(t, db, st, want)

		got, ok, err := st.ClientByID(t.Context(), want.ClientID)
		if err != nil || !ok {
			t.Fatalf("ClientByID(%s) = %v, %v", want.Name, ok, err)
		}
		assertClient(t, got, want)
		if got.RowID != row || row <= 0 {
			t.Errorf("RowID = %d, want %d (> 0)", got.RowID, row)
		}

		got, ok, err = st.ClientByRowID(t.Context(), row)
		if err != nil || !ok {
			t.Fatalf("ClientByRowID(%d) = %v, %v", row, ok, err)
		}
		assertClient(t, got, want)
	}

	if _, ok, err := st.ClientByID(t.Context(), clientIDFor("nobody")); ok || err != nil {
		t.Errorf("ClientByID of an unknown id = %v, %v, want false, nil", ok, err)
	}
	if _, ok, err := st.ClientByRowID(t.Context(), 999); ok || err != nil {
		t.Errorf("ClientByRowID of an unknown id = %v, %v, want false, nil", ok, err)
	}

	var isNull bool
	err := db.Reader().QueryRowContext(t.Context(),
		"SELECT secret_hash IS NULL FROM oauth_clients WHERE client_id = ?", clientIDFor("cli")).Scan(&isNull)
	if err != nil || !isNull {
		t.Errorf("public client secret_hash IS NULL = %v, %v, want true", isNull, err)
	}
}

func TestClientRowIDNotReused(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	first := insertClient(t, db, st, publicClient("a", testNow))
	if err := execSQL(t, db, "DELETE FROM oauth_clients WHERE id = ?", first); err != nil {
		t.Fatal(err)
	}
	if second := insertClient(t, db, st, publicClient("b", testNow)); second == first {
		t.Errorf("row id %d reused after delete", second)
	}
}

func TestInsertClientCap(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	const capN = 3
	at := func(i int) time.Time { return testNow.Add(time.Duration(i) * time.Minute) }

	// The oldest client is completed: the cap never evicts it.
	done := insertClient(t, db, st, publicClient("done", at(0)))
	mustWrite(t, db, func(ctx context.Context) error { return st.MarkCompleted(ctx, done, at(0)) })

	// Two incomplete clients created at the same instant, then one later:
	// three incomplete, the cap reached without eviction.
	for i, name := range []string{"b", "c", "d"} {
		ts := at(1)
		if i == 2 {
			ts = at(2)
		}
		if evicted := insertClientCap(t, db, st, publicClient(name, ts), capN); evicted {
			t.Errorf("insert %s evicted a client below the cap", name)
		}
	}
	// b has a code and a connection with a token: eviction cascades.
	b, _, _ := st.ClientByID(t.Context(), clientIDFor("b"))
	code := newCode("b", b.RowID, at(1))
	insertCode(t, db, st, code)
	conn := createConnection(t, db, st, newConnection(code))
	insertToken(t, db, st, newToken("b", conn, oauth.KindAccess))

	tests := []struct {
		insert string
		gone   string // the client evicted, the oldest incomplete
	}{
		{"e", "b"}, // b and c tie on created_at; b has the lower row id
		{"f", "c"},
		{"g", "d"},
		{"h", "e"},
	}
	for i, tt := range tests {
		if evicted := insertClientCap(t, db, st, publicClient(tt.insert, at(3+i)), capN); !evicted {
			t.Errorf("insert %s: evicted = false, want true", tt.insert)
		}
		if _, ok, _ := st.ClientByID(t.Context(), clientIDFor(tt.gone)); ok {
			t.Errorf("insert %s: client %s kept, want it evicted", tt.insert, tt.gone)
		}
		if _, ok, _ := st.ClientByID(t.Context(), clientIDFor(tt.insert)); !ok {
			t.Errorf("insert %s: new client missing", tt.insert)
		}
	}
	if _, ok, _ := st.ClientByID(t.Context(), clientIDFor("done")); !ok {
		t.Error("completed client evicted")
	}
	if n := count(t, db, "oauth_clients"); n != capN+1 {
		t.Errorf("clients = %d, want %d (cap incomplete + 1 completed)", n, capN+1)
	}
	for _, table := range []string{"oauth_codes", "oauth_connections", "oauth_tokens"} {
		if n := count(t, db, table); n != 0 {
			t.Errorf("%s = %d after the client's eviction, want 0", table, n)
		}
	}
}

func TestInsertClientCapOverfull(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	for i := range 5 {
		insertClientCap(t, db, st, publicClient(fmt.Sprint(i), testNow.Add(time.Duration(i)*time.Second)), 10)
	}
	// With a cap lowered to 2, the new client leaves 2 incomplete clients:
	// the four oldest go.
	if evicted := insertClientCap(t, db, st, publicClient("new", testNow.Add(time.Hour)), 2); !evicted {
		t.Error("evicted = false, want true")
	}
	var names []string
	rows, err := db.Reader().QueryContext(t.Context(), "SELECT name FROM oauth_clients ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"4", "new"}; !slices.Equal(names, want) {
		t.Errorf("clients = %q, want %q", names, want)
	}
}

func TestInsertClientRefused(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	insertClient(t, db, st, publicClient("taken", testNow))

	with := func(f func(c *oauth.Client)) oauth.Client {
		c := publicClient("x", testNow)
		f(&c)
		return c
	}
	uris := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("https://app.example.test/cb%d", i)
		}
		return out
	}
	tests := []struct {
		name  string
		c     oauth.Client
		limit int
		want  string
	}{
		{"cap 0", publicClient("x", testNow), 0, "maxIncomplete"},
		{"zero CreatedAt", with(func(c *oauth.Client) { c.CreatedAt = time.Time{} }), 500, "CreatedAt"},
		{"completed client", with(func(c *oauth.Client) { c.CompletedAt = ptr(testNow) }), 500, "must not be completed"},
		{"long redirect URI", with(func(c *oauth.Client) {
			c.RedirectURIs = []string{"https://app.example.test/" + strings.Repeat("a", 2048-24)}
		}), 500, "2048"},
		{"42-char client id", with(func(c *oauth.Client) { c.ClientID = c.ClientID[:42] }), 500,
			"CHECK constraint failed: length(client_id) = 43"},
		{"non-base64url client id", with(func(c *oauth.Client) { c.ClientID = c.ClientID[:42] + "=" }), 500,
			"CHECK constraint failed: length(client_id) = 43"},
		{"used client id", publicClient("taken", testNow), 500, "UNIQUE constraint failed: oauth_clients.client_id"},
		{"unknown method", with(func(c *oauth.Client) { c.AuthMethod = "private_key_jwt" }), 500,
			"CHECK constraint failed: auth_method IN"},
		{"public with a secret", with(func(c *oauth.Client) { c.SecretHash = auth.HashToken("s") }), 500,
			"CHECK constraint failed: (auth_method = 'none') = (secret_hash IS NULL)"},
		{"confidential without a secret", with(func(c *oauth.Client) { c.AuthMethod = oauth.AuthSecretPost }), 500,
			"CHECK constraint failed: (auth_method = 'none') = (secret_hash IS NULL)"},
		{"31-byte secret hash", with(func(c *oauth.Client) {
			c.AuthMethod = oauth.AuthSecretBasic
			c.SecretHash = bytes.Repeat([]byte{1}, 31)
		}), 500, "CHECK constraint failed: secret_hash IS NULL OR length(secret_hash) = 32"},
		{"101-character name", with(func(c *oauth.Client) { c.Name = strings.Repeat("é", 101) }), 500,
			"CHECK constraint failed: length(name) <= 100"},
		{"no redirect URI", with(func(c *oauth.Client) { c.RedirectURIs = []string{} }), 500,
			"CHECK constraint failed: json_valid(redirect_uris)"},
		{"nil redirect URIs", with(func(c *oauth.Client) { c.RedirectURIs = nil }), 500,
			"CHECK constraint failed: json_valid(redirect_uris)"},
		{"11 redirect URIs", with(func(c *oauth.Client) { c.RedirectURIs = uris(11) }), 500,
			"CHECK constraint failed: json_valid(redirect_uris)"},
	}
	for _, tt := range tests {
		err := write(t, db, func(ctx context.Context) error {
			_, err := st.InsertClient(ctx, tt.c, tt.limit)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: InsertClient = %v, want an error containing %q", tt.name, err, tt.want)
		}
	}
	if n := count(t, db, "oauth_clients"); n != 1 {
		t.Errorf("clients = %d, want 1", n)
	}

	// The limits themselves are accepted.
	ok := with(func(c *oauth.Client) {
		c.ClientID = clientIDFor("limits")
		c.Name = strings.Repeat("é", 100)
		c.RedirectURIs = append(uris(9), "https://app.example.test/"+strings.Repeat("a", 2048-25))
	})
	insertClient(t, db, st, ok)
	got, _, err := st.ClientByID(t.Context(), ok.ClientID)
	if err != nil {
		t.Fatal(err)
	}
	assertClient(t, got, ok)
}

func TestMarkCompleted(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	row := insertClient(t, db, st, publicClient("a", testNow))
	other := insertClient(t, db, st, publicClient("b", testNow))

	for _, at := range []time.Time{testNow.Add(time.Minute), testNow.Add(time.Hour)} {
		mustWrite(t, db, func(ctx context.Context) error { return st.MarkCompleted(ctx, row, at) })
	}
	got, _, err := st.ClientByRowID(t.Context(), row)
	if err != nil {
		t.Fatal(err)
	}
	assertTimePtr(t, "CompletedAt", got.CompletedAt, ptr(testNow.Add(time.Minute)))

	got, _, err = st.ClientByRowID(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	assertTimePtr(t, "other CompletedAt", got.CompletedAt, nil)

	mustWrite(t, db, func(ctx context.Context) error { return st.MarkCompleted(ctx, 999, testNow) })
}

func TestCodeRoundTripAndUse(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	want := newCode("a", client, testNow)
	gmail := newCode("gmail", client, testNow)
	gmail.HostedDomain = ""

	// Inside one Write, the read sees the uncommitted code.
	mustWrite(t, db, func(ctx context.Context) error {
		if err := st.InsertCode(ctx, want); err != nil {
			return err
		}
		got, ok, err := st.CodeByHash(ctx, want.Hash)
		if err != nil || !ok {
			return fmt.Errorf("CodeByHash in Write = %v, %w", ok, err)
		}
		assertCode(t, got, want)
		return st.InsertCode(ctx, gmail)
	})

	got, ok, err := st.CodeByHash(t.Context(), gmail.Hash)
	if err != nil || !ok {
		t.Fatalf("CodeByHash = %v, %v", ok, err)
	}
	assertCode(t, got, gmail)
	var isNull bool
	if err := db.Reader().QueryRowContext(t.Context(),
		"SELECT hosted_domain IS NULL FROM oauth_codes WHERE code_hash = ?", gmail.Hash).Scan(&isNull); err != nil || !isNull {
		t.Errorf("hosted_domain IS NULL = %v, %v, want true for an empty HostedDomain", isNull, err)
	}

	use := func(hash []byte, at time.Time) bool {
		t.Helper()
		var used bool
		mustWrite(t, db, func(ctx context.Context) error {
			var err error
			used, err = st.UseCode(ctx, hash, at)
			return err
		})
		return used
	}
	if !use(want.Hash, testNow.Add(time.Minute)) {
		t.Error("first UseCode = false, want true")
	}
	if use(want.Hash, testNow.Add(2*time.Minute)) {
		t.Error("second UseCode = true, want false")
	}
	if use(auth.HashToken("code:unknown"), testNow) {
		t.Error("UseCode of an unknown code = true, want false")
	}
	got, _, err = st.CodeByHash(t.Context(), want.Hash)
	if err != nil {
		t.Fatal(err)
	}
	want.UsedAt = ptr(testNow.Add(time.Minute))
	assertCode(t, got, want)

	if _, ok, err := st.CodeByHash(t.Context(), auth.HashToken("code:unknown")); ok || err != nil {
		t.Errorf("CodeByHash of an unknown code = %v, %v, want false, nil", ok, err)
	}
}

func TestInsertCodeRefused(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	insertCode(t, db, st, newCode("taken", client, testNow))

	with := func(f func(c *oauth.Code)) oauth.Code {
		c := newCode("x", client, testNow)
		f(&c)
		return c
	}
	tests := []struct {
		name string
		c    oauth.Code
		want string
	}{
		{"zero CreatedAt", with(func(c *oauth.Code) { c.CreatedAt = time.Time{} }), "CreatedAt"},
		{"zero ExpiresAt", with(func(c *oauth.Code) { c.ExpiresAt = time.Time{} }), "ExpiresAt"},
		{"used hash", newCode("taken", client, testNow), "UNIQUE constraint failed: oauth_codes.code_hash"},
		{"31-byte hash", with(func(c *oauth.Code) { c.Hash = c.Hash[:31] }), "CHECK constraint failed: length(code_hash) = 32"},
		{"unknown client", with(func(c *oauth.Code) { c.ClientRowID = 999 }), "FOREIGN KEY constraint failed"},
		{"empty redirect", with(func(c *oauth.Code) { c.RedirectURI = "" }), "CHECK constraint failed: length(CAST(redirect_uri AS BLOB))"},
		{"long redirect", with(func(c *oauth.Code) { c.RedirectURI = "https://a.test/" + strings.Repeat("a", 2048) }),
			"CHECK constraint failed: length(CAST(redirect_uri AS BLOB))"},
		{"42-char challenge", with(func(c *oauth.Code) { c.Challenge = c.Challenge[:42] }), "CHECK constraint failed: length(code_challenge) = 43"},
		{"padded challenge", with(func(c *oauth.Code) { c.Challenge = c.Challenge[:42] + "=" }), "CHECK constraint failed: length(code_challenge) = 43"},
		{"empty resource", with(func(c *oauth.Code) { c.Resource = "" }), "CHECK constraint failed: length(CAST(resource AS BLOB))"},
		{"other scope", with(func(c *oauth.Code) { c.Scope = "docs:write" }), "CHECK constraint failed: scope = 'docs:read'"},
		{"short email", with(func(c *oauth.Code) { c.Email = "a@" }), "CHECK constraint failed: length(email) BETWEEN 3 AND 254"},
		{"long hosted domain", with(func(c *oauth.Code) { c.HostedDomain = strings.Repeat("d", 254) }),
			"CHECK constraint failed: hosted_domain IS NULL OR length(hosted_domain) BETWEEN 1 AND 253"},
		{"expiry at creation", with(func(c *oauth.Code) { c.ExpiresAt = c.CreatedAt }), "CHECK constraint failed: expires_at > created_at"},
	}
	for _, tt := range tests {
		err := write(t, db, func(ctx context.Context) error { return st.InsertCode(ctx, tt.c) })
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: InsertCode = %v, want an error containing %q", tt.name, err, tt.want)
		}
	}
	if n := count(t, db, "oauth_codes"); n != 1 {
		t.Errorf("codes = %d, want 1", n)
	}
}

func TestConnectionRoundTrip(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	code := newCode("a", client, testNow)
	insertCode(t, db, st, code)

	want := newConnection(code)
	want.HostedDomain = ""
	want.LastUsedAt = ptr(testNow.Add(time.Minute))
	mustWrite(t, db, func(ctx context.Context) error {
		id, err := st.CreateConnection(ctx, want)
		if err != nil {
			return err
		}
		want.ID = id
		got, ok, err := st.ConnectionByID(ctx, id)
		if err != nil || !ok {
			return fmt.Errorf("ConnectionByID in Write = %v, %w", ok, err)
		}
		assertConnection(t, got, want)
		return nil
	})
	if want.ID <= 0 {
		t.Fatalf("id = %d, want > 0", want.ID)
	}

	got, ok, err := st.ConnectionByID(t.Context(), want.ID)
	if err != nil || !ok {
		t.Fatalf("ConnectionByID = %v, %v", ok, err)
	}
	assertConnection(t, got, want)
	got, ok, err = st.ConnectionByCode(t.Context(), code.Hash)
	if err != nil || !ok {
		t.Fatalf("ConnectionByCode = %v, %v", ok, err)
	}
	assertConnection(t, got, want)

	if _, ok, err := st.ConnectionByID(t.Context(), want.ID+1); ok || err != nil {
		t.Errorf("ConnectionByID of an unknown id = %v, %v, want false, nil", ok, err)
	}
	if _, ok, err := st.ConnectionByCode(t.Context(), auth.HashToken("code:unknown")); ok || err != nil {
		t.Errorf("ConnectionByCode of an unknown code = %v, %v, want false, nil", ok, err)
	}

	// One connection per code.
	err = write(t, db, func(ctx context.Context) error {
		_, err := st.CreateConnection(ctx, newConnection(code))
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "UNIQUE constraint failed: oauth_connections.code_hash") {
		t.Errorf("second connection from one code = %v, want a UNIQUE constraint error", err)
	}
}

func TestCreateConnectionRefused(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	code := newCode("a", client, testNow)

	with := func(f func(c *oauth.Connection)) oauth.Connection {
		c := newConnection(code)
		f(&c)
		return c
	}
	tests := []struct {
		name string
		c    oauth.Connection
		want string
	}{
		{"zero CreatedAt", with(func(c *oauth.Connection) { c.CreatedAt = time.Time{} }), "CreatedAt"},
		{"zero ExpiresAt", with(func(c *oauth.Connection) { c.ExpiresAt = time.Time{} }), "ExpiresAt"},
		{"unknown client", with(func(c *oauth.Connection) { c.ClientRowID = 999 }), "FOREIGN KEY constraint failed"},
		{"33-byte code hash", with(func(c *oauth.Connection) { c.CodeHash = append(c.CodeHash, 0) }),
			"CHECK constraint failed: length(code_hash) = 32"},
		{"other scope", with(func(c *oauth.Connection) { c.Scope = "" }), "CHECK constraint failed: scope = 'docs:read'"},
		{"short email", with(func(c *oauth.Connection) { c.Email = "" }), "CHECK constraint failed: length(email) BETWEEN 3 AND 254"},
		{"expiry before creation", with(func(c *oauth.Connection) { c.ExpiresAt = c.CreatedAt.Add(-time.Millisecond) }),
			"CHECK constraint failed: expires_at > created_at"},
	}
	for _, tt := range tests {
		err := write(t, db, func(ctx context.Context) error {
			_, err := st.CreateConnection(ctx, tt.c)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: CreateConnection = %v, want an error containing %q", tt.name, err, tt.want)
		}
	}

	// code_hash is not a foreign key: a connection may name a code that is
	// not stored (ADR 0011 §3).
	createConnection(t, db, st, newConnection(code))
	if n := count(t, db, "oauth_codes"); n != 0 {
		t.Errorf("codes = %d, want 0", n)
	}
}

func TestTokenRoundTripAndRotate(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	f := newFixture(t, db, st, "a")
	access := newToken("access", f.conn, oauth.KindAccess)
	refresh := newToken("refresh", f.conn, oauth.KindRefresh)
	refresh.ExpiresAt = testNow.Add(30 * 24 * time.Hour)

	mustWrite(t, db, func(ctx context.Context) error {
		for _, tok := range []oauth.Token{access, refresh} {
			if err := st.InsertToken(ctx, tok); err != nil {
				return err
			}
			got, ok, err := st.TokenByHash(ctx, tok.Hash)
			if err != nil || !ok {
				return fmt.Errorf("TokenByHash in Write = %v, %w", ok, err)
			}
			assertToken(t, got, tok)
		}
		return nil
	})

	rotate := func(hash []byte, at time.Time) bool {
		t.Helper()
		var done bool
		mustWrite(t, db, func(ctx context.Context) error {
			var err error
			done, err = st.RotateRefresh(ctx, hash, at)
			return err
		})
		return done
	}
	if !rotate(refresh.Hash, testNow.Add(time.Minute)) {
		t.Error("first RotateRefresh = false, want true")
	}
	if rotate(refresh.Hash, testNow.Add(2*time.Minute)) {
		t.Error("second RotateRefresh = true, want false")
	}
	if rotate(access.Hash, testNow.Add(time.Minute)) {
		t.Error("RotateRefresh of an access token = true, want false")
	}
	if rotate(auth.HashToken("token:unknown"), testNow) {
		t.Error("RotateRefresh of an unknown token = true, want false")
	}

	refresh.RotatedAt = ptr(testNow.Add(time.Minute))
	for _, want := range []oauth.Token{access, refresh} {
		got, ok, err := st.TokenByHash(t.Context(), want.Hash)
		if err != nil || !ok {
			t.Fatalf("TokenByHash = %v, %v", ok, err)
		}
		assertToken(t, got, want)
	}
	if _, ok, err := st.TokenByHash(t.Context(), auth.HashToken("token:unknown")); ok || err != nil {
		t.Errorf("TokenByHash of an unknown token = %v, %v, want false, nil", ok, err)
	}
}

func TestInsertTokenRefused(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	f := newFixture(t, db, st, "a")
	insertToken(t, db, st, newToken("taken", f.conn, oauth.KindAccess))

	with := func(edit func(tok *oauth.Token)) oauth.Token {
		tok := newToken("x", f.conn, oauth.KindAccess)
		edit(&tok)
		return tok
	}
	tests := []struct {
		name string
		tok  oauth.Token
		want string
	}{
		{"zero CreatedAt", with(func(tok *oauth.Token) { tok.CreatedAt = time.Time{} }), "CreatedAt"},
		{"zero ExpiresAt", with(func(tok *oauth.Token) { tok.ExpiresAt = time.Time{} }), "ExpiresAt"},
		{"used hash", newToken("taken", f.conn, oauth.KindRefresh), "UNIQUE constraint failed: oauth_tokens.token_hash"},
		{"31-byte hash", with(func(tok *oauth.Token) { tok.Hash = tok.Hash[:31] }), "CHECK constraint failed: length(token_hash) = 32"},
		{"unknown connection", with(func(tok *oauth.Token) { tok.ConnectionID = 999 }), "FOREIGN KEY constraint failed"},
		{"unknown kind", with(func(tok *oauth.Token) { tok.Kind = "id" }), "CHECK constraint failed: kind IN"},
		{"rotated access token", with(func(tok *oauth.Token) { tok.RotatedAt = ptr(testNow) }),
			"CHECK constraint failed: kind = 'refresh' OR rotated_at IS NULL"},
		{"expiry at creation", with(func(tok *oauth.Token) { tok.ExpiresAt = tok.CreatedAt }), "CHECK constraint failed: expires_at > created_at"},
	}
	for _, tt := range tests {
		err := write(t, db, func(ctx context.Context) error { return st.InsertToken(ctx, tt.tok) })
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: InsertToken = %v, want an error containing %q", tt.name, err, tt.want)
		}
	}
	if n := count(t, db, "oauth_tokens"); n != 1 {
		t.Errorf("tokens = %d, want 1", n)
	}
}

func TestDeleteAccessTokens(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	a, b := newFixture(t, db, st, "a"), newFixture(t, db, st, "b")
	for _, tok := range []oauth.Token{
		newToken("a-access-1", a.conn, oauth.KindAccess),
		newToken("a-access-2", a.conn, oauth.KindAccess),
		newToken("a-refresh", a.conn, oauth.KindRefresh),
		newToken("b-access", b.conn, oauth.KindAccess),
	} {
		insertToken(t, db, st, tok)
	}

	mustWrite(t, db, func(ctx context.Context) error { return st.DeleteAccessTokens(ctx, a.conn) })

	for name, want := range map[string]bool{"a-access-1": false, "a-access-2": false, "a-refresh": true, "b-access": true} {
		if _, ok, err := st.TokenByHash(t.Context(), auth.HashToken("token:"+name)); ok != want || err != nil {
			t.Errorf("token %s present = %v, %v, want %v", name, ok, err, want)
		}
	}
}

func TestRevokeConnection(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	a, b := newFixture(t, db, st, "a"), newFixture(t, db, st, "b")
	for _, tok := range []oauth.Token{
		newToken("a-access", a.conn, oauth.KindAccess),
		newToken("a-refresh", a.conn, oauth.KindRefresh),
		newToken("b-access", b.conn, oauth.KindAccess),
		newToken("b-refresh", b.conn, oauth.KindRefresh),
	} {
		insertToken(t, db, st, tok)
	}

	revoke := func(id int64, at time.Time) {
		t.Helper()
		mustWrite(t, db, func(ctx context.Context) error { return st.RevokeConnection(ctx, id, at) })
	}
	revoke(a.conn, testNow.Add(time.Minute))

	got, _, err := st.ConnectionByID(t.Context(), a.conn)
	if err != nil {
		t.Fatal(err)
	}
	assertTimePtr(t, "RevokedAt", got.RevokedAt, ptr(testNow.Add(time.Minute)))
	got, _, err = st.ConnectionByID(t.Context(), b.conn)
	if err != nil {
		t.Fatal(err)
	}
	assertTimePtr(t, "other RevokedAt", got.RevokedAt, nil)
	for name, want := range map[string]bool{"a-access": false, "a-refresh": false, "b-access": true, "b-refresh": true} {
		if _, ok, err := st.TokenByHash(t.Context(), auth.HashToken("token:"+name)); ok != want || err != nil {
			t.Errorf("token %s present = %v, %v, want %v", name, ok, err, want)
		}
	}

	// A second revocation keeps the first time and still deletes tokens
	// written since.
	insertToken(t, db, st, newToken("a-late", a.conn, oauth.KindAccess))
	revoke(a.conn, testNow.Add(time.Hour))
	got, _, err = st.ConnectionByID(t.Context(), a.conn)
	if err != nil {
		t.Fatal(err)
	}
	assertTimePtr(t, "RevokedAt after a second revocation", got.RevokedAt, ptr(testNow.Add(time.Minute)))
	if _, ok, _ := st.TokenByHash(t.Context(), auth.HashToken("token:a-late")); ok {
		t.Error("token written after the revocation kept by the second revocation")
	}

	revoke(999, testNow)
	if n := count(t, db, "oauth_connections"); n != 2 {
		t.Errorf("connections = %d, want 2 (revocation keeps the row)", n)
	}
}

func TestDeleteStaleClients(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	before := testNow

	old := newFixture(t, db, st, "old") // created at testNow, then moved back
	if err := execSQL(t, db, "UPDATE oauth_clients SET created_at = ? WHERE id = ?",
		before.Add(-time.Millisecond), old.client); err != nil {
		t.Fatal(err)
	}
	insertToken(t, db, st, newToken("old", old.conn, oauth.KindAccess))
	atBound := insertClient(t, db, st, publicClient("at-bound", before))
	newer := insertClient(t, db, st, publicClient("newer", before.Add(time.Minute)))
	done := insertClient(t, db, st, publicClient("done", before.Add(-48*time.Hour)))
	mustWrite(t, db, func(ctx context.Context) error { return st.MarkCompleted(ctx, done, before) })

	var n int
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		n, err = st.DeleteStaleClients(ctx, before)
		return err
	})
	if n != 1 {
		t.Errorf("DeleteStaleClients = %d, want 1", n)
	}
	for row, want := range map[int64]bool{old.client: false, atBound: true, newer: true, done: true} {
		if _, ok, err := st.ClientByRowID(t.Context(), row); ok != want || err != nil {
			t.Errorf("client %d present = %v, %v, want %v", row, ok, err, want)
		}
	}
	for _, table := range []string{"oauth_codes", "oauth_connections", "oauth_tokens"} {
		if n := count(t, db, table); n != 0 {
			t.Errorf("%s = %d after the client's deletion, want 0", table, n)
		}
	}
}

func TestDeleteExpiredCodes(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	before := testNow.Add(20 * time.Minute)
	expired := newCode("expired", client, testNow) // expires at testNow+10m
	atBound := newCode("at-bound", client, testNow)
	atBound.ExpiresAt = before
	live := newCode("live", client, testNow)
	live.ExpiresAt = before.Add(time.Minute)
	for _, c := range []oauth.Code{expired, atBound, live} {
		insertCode(t, db, st, c)
	}

	var n int
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		n, err = st.DeleteExpiredCodes(ctx, before)
		return err
	})
	if n != 1 {
		t.Errorf("DeleteExpiredCodes = %d, want 1", n)
	}
	for _, tt := range []struct {
		c    oauth.Code
		want bool
	}{{expired, false}, {atBound, true}, {live, true}} {
		if _, ok, err := st.CodeByHash(t.Context(), tt.c.Hash); ok != tt.want || err != nil {
			t.Errorf("code present = %v, %v, want %v", ok, err, tt.want)
		}
	}
}

// TestCleanupKeepsConnections checks that deleting an expired code leaves
// the connection made from it and its tokens (ADR 0011 §3).
func TestCleanupKeepsConnections(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	f := newFixture(t, db, st, "a")
	insertToken(t, db, st, newToken("a", f.conn, oauth.KindRefresh))

	var n int
	mustWrite(t, db, func(ctx context.Context) error {
		var err error
		n, err = st.DeleteExpiredCodes(ctx, f.code.ExpiresAt.Add(time.Hour))
		return err
	})
	if n != 1 {
		t.Fatalf("DeleteExpiredCodes = %d, want 1", n)
	}
	if _, ok, _ := st.CodeByHash(t.Context(), f.code.Hash); ok {
		t.Error("expired code kept")
	}
	got, ok, err := st.ConnectionByCode(t.Context(), f.code.Hash)
	if err != nil || !ok || got.ID != f.conn {
		t.Errorf("ConnectionByCode after the code's deletion = %d, %v, %v, want %d", got.ID, ok, err, f.conn)
	}
	if _, ok, err := st.TokenByHash(t.Context(), auth.HashToken("token:a")); !ok || err != nil {
		t.Errorf("token after the code's deletion = %v, %v, want kept", ok, err)
	}
}

func TestClientDeleteCascades(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	a, b := newFixture(t, db, st, "a"), newFixture(t, db, st, "b")
	insertToken(t, db, st, newToken("a", a.conn, oauth.KindAccess))
	insertToken(t, db, st, newToken("b", b.conn, oauth.KindAccess))

	if err := execSQL(t, db, "DELETE FROM oauth_clients WHERE id = ?", a.client); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"oauth_clients", "oauth_codes", "oauth_connections", "oauth_tokens"} {
		if n := count(t, db, table); n != 1 {
			t.Errorf("%s = %d, want 1 (b's row only)", table, n)
		}
	}
	if _, ok, _ := st.ConnectionByID(t.Context(), b.conn); !ok {
		t.Error("b's connection deleted")
	}
}

// TestSchemaForeignKeys checks every foreign key of the OAuth tables
// cascades on delete and leads an index, and that code_hash is no foreign
// key (ADR 0011 §3).
func TestSchemaForeignKeys(t *testing.T) {
	t.Parallel()
	db, _ := openStore(t)
	ctx := t.Context()

	wantFKs := map[string][]string{
		"oauth_clients":     nil,
		"oauth_codes":       {"client_row_id->oauth_clients.id"},
		"oauth_connections": {"client_row_id->oauth_clients.id"},
		"oauth_tokens":      {"connection_id->oauth_connections.id"},
	}
	for table, want := range wantFKs {
		rows, err := db.Reader().QueryContext(ctx,
			"SELECT \"from\", \"table\", \"to\", on_delete FROM pragma_foreign_key_list(?)", table)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var from, parent, to, onDelete string
			if err := rows.Scan(&from, &parent, &to, &onDelete); err != nil {
				t.Fatal(err)
			}
			got = append(got, from+"->"+parent+"."+to)
			if onDelete != "CASCADE" {
				t.Errorf("%s.%s ON DELETE %s, want CASCADE", table, from, onDelete)
			}
			var indexed bool
			err := db.Reader().QueryRowContext(ctx, `SELECT count(*) > 0 FROM pragma_index_list(?) AS l
				JOIN pragma_index_info(l.name) AS i WHERE i.seqno = 0 AND i.name = ?`, table, from).Scan(&indexed)
			if err != nil {
				t.Fatal(err)
			}
			if !indexed {
				t.Errorf("%s.%s has no index", table, from)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		if !slices.Equal(got, want) {
			t.Errorf("%s foreign keys = %q, want %q", table, got, want)
		}
	}

	for _, idx := range []struct{ name, sql string }{
		{"oauth_clients_incomplete", "WHERE completed_at IS NULL"},
		{"oauth_codes_expiry", "(expires_at)"},
		{"oauth_connections_email", "(email)"},
	} {
		var sqlText string
		err := db.Reader().QueryRowContext(ctx,
			"SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", idx.name).Scan(&sqlText)
		if err != nil || !strings.Contains(sqlText, idx.sql) {
			t.Errorf("index %s = %q, %v, want it to contain %q", idx.name, sqlText, err, idx.sql)
		}
	}
}

func TestWritesOutsideWriteFail(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	f := newFixture(t, db, st, "a")
	ctx := t.Context()

	writes := map[string]func() error{
		"InsertClient": func() error {
			_, err := st.InsertClient(ctx, publicClient("b", testNow), 500)
			return err
		},
		"InsertCode": func() error { return st.InsertCode(ctx, newCode("b", f.client, testNow)) },
		"UseCode": func() error {
			_, err := st.UseCode(ctx, f.code.Hash, testNow)
			return err
		},
		"CreateConnection": func() error {
			_, err := st.CreateConnection(ctx, newConnection(newCode("b", f.client, testNow)))
			return err
		},
		"RevokeConnection": func() error { return st.RevokeConnection(ctx, f.conn, testNow) },
		"SetConnectionLastUsed": func() error {
			return st.SetConnectionLastUsed(ctx, f.conn, testNow, testNow.Add(-time.Minute))
		},
		"InsertToken":        func() error { return st.InsertToken(ctx, newToken("b", f.conn, oauth.KindAccess)) },
		"RotateRefresh":      func() error { _, err := st.RotateRefresh(ctx, f.code.Hash, testNow); return err },
		"DeleteAccessTokens": func() error { return st.DeleteAccessTokens(ctx, f.conn) },
		"MarkCompleted":      func() error { return st.MarkCompleted(ctx, f.client, testNow) },
		"DeleteStaleClients": func() error {
			_, err := st.DeleteStaleClients(ctx, testNow.Add(time.Hour))
			return err
		},
		"DeleteExpiredCodes": func() error {
			_, err := st.DeleteExpiredCodes(ctx, testNow.Add(time.Hour))
			return err
		},
	}
	for name, fn := range writes {
		if err := fn(); !errors.Is(err, store.ErrNoWriteTx) {
			t.Errorf("%s outside Write = %v, want ErrNoWriteTx", name, err)
		}
	}
	for table, want := range map[string]int{"oauth_clients": 1, "oauth_codes": 1, "oauth_connections": 1, "oauth_tokens": 0} {
		if n := count(t, db, table); n != want {
			t.Errorf("%s = %d, want %d", table, n, want)
		}
	}
	got, _, err := st.CodeByHash(ctx, f.code.Hash)
	if err != nil || got.UsedAt != nil {
		t.Errorf("code after UseCode outside Write: UsedAt = %v, %v, want nil", got.UsedAt, err)
	}
}

func TestZeroTimesRefused(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	f := newFixture(t, db, st, "a")
	var zero time.Time

	calls := map[string]func(ctx context.Context) error{
		"UseCode": func(ctx context.Context) error {
			_, err := st.UseCode(ctx, f.code.Hash, zero)
			return err
		},
		"RevokeConnection": func(ctx context.Context) error { return st.RevokeConnection(ctx, f.conn, zero) },
		"SetConnectionLastUsed": func(ctx context.Context) error {
			return st.SetConnectionLastUsed(ctx, f.conn, zero, zero)
		},
		"RotateRefresh": func(ctx context.Context) error {
			_, err := st.RotateRefresh(ctx, f.code.Hash, zero)
			return err
		},
		"MarkCompleted": func(ctx context.Context) error { return st.MarkCompleted(ctx, f.client, zero) },
		"DeleteStaleClients": func(ctx context.Context) error {
			_, err := st.DeleteStaleClients(ctx, zero)
			return err
		},
		"DeleteExpiredCodes": func(ctx context.Context) error {
			_, err := st.DeleteExpiredCodes(ctx, zero)
			return err
		},
	}
	for name, fn := range calls {
		if err := write(t, db, fn); err == nil {
			t.Errorf("%s with a zero time = nil, want an error", name)
		}
	}
	got, _, err := st.CodeByHash(t.Context(), f.code.Hash)
	if err != nil || got.UsedAt != nil {
		t.Errorf("UsedAt = %v, %v, want nil", got.UsedAt, err)
	}
}

// TestNULRefused checks that every TEXT column bounded by length() refuses
// an embedded NUL. SQLite's length() of TEXT stops at the first NUL, so
// each value here has a valid prefix and an over-long tail that the length
// bound alone would let through.
func TestNULRefused(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	client := insertClient(t, db, st, publicClient("a", testNow))
	tail := "\x00" + strings.Repeat("x", 3000)
	// Each case uses its own name, so a case that wrongly succeeds cannot
	// make a later one fail on a UNIQUE constraint instead.
	seq := 0
	next := func() string { seq++; return fmt.Sprint("nul-", seq) }

	withClient := func(edit func(c *oauth.Client)) func(ctx context.Context) error {
		c := publicClient(next(), testNow)
		edit(&c)
		return func(ctx context.Context) error { _, err := st.InsertClient(ctx, c, 500); return err }
	}
	withCode := func(edit func(c *oauth.Code)) func(ctx context.Context) error {
		c := newCode(next(), client, testNow)
		edit(&c)
		return func(ctx context.Context) error { return st.InsertCode(ctx, c) }
	}
	withConn := func(edit func(c *oauth.Connection)) func(ctx context.Context) error {
		c := newConnection(newCode(next(), client, testNow))
		edit(&c)
		return func(ctx context.Context) error { _, err := st.CreateConnection(ctx, c); return err }
	}
	tests := []struct {
		name  string
		write func(ctx context.Context) error
		want  string
	}{
		{"client client_id", withClient(func(c *oauth.Client) { c.ClientID += tail }), "instr(client_id, char(0)) = 0"},
		{"client name", withClient(func(c *oauth.Client) { c.Name = "a" + tail }), "instr(name, char(0)) = 0"},
		{"code redirect_uri", withCode(func(c *oauth.Code) { c.RedirectURI = testRedirect + "\x00" }), "instr(redirect_uri, char(0)) = 0"},
		{"code code_challenge", withCode(func(c *oauth.Code) { c.Challenge += tail }), "instr(code_challenge, char(0)) = 0"},
		{"code resource", withCode(func(c *oauth.Code) { c.Resource = testResource + "\x00" }), "instr(resource, char(0)) = 0"},
		{"code email", withCode(func(c *oauth.Code) { c.Email += tail }), "instr(email, char(0)) = 0"},
		{"code hosted_domain", withCode(func(c *oauth.Code) { c.HostedDomain += tail }), "instr(hosted_domain, char(0)) = 0"},
		{"connection redirect_uri", withConn(func(c *oauth.Connection) { c.RedirectURI = testRedirect + "\x00" }),
			"instr(redirect_uri, char(0)) = 0"},
		{"connection resource", withConn(func(c *oauth.Connection) { c.Resource = testResource + "\x00" }),
			"instr(resource, char(0)) = 0"},
		{"connection email", withConn(func(c *oauth.Connection) { c.Email += tail }), "instr(email, char(0)) = 0"},
		{"connection hosted_domain", withConn(func(c *oauth.Connection) { c.HostedDomain += tail }),
			"instr(hosted_domain, char(0)) = 0"},
	}
	for _, tt := range tests {
		if err := write(t, db, tt.write); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s with a NUL: %v, want a CHECK error containing %q", tt.name, err, tt.want)
		}
	}
	for table, want := range map[string]int{"oauth_clients": 1, "oauth_codes": 0, "oauth_connections": 0} {
		if n := count(t, db, table); n != want {
			t.Errorf("%s = %d, want %d", table, n, want)
		}
	}
}

// connectionOf creates a client named name with redirect, a code of email
// created at, and the connection made from it, expiring at expires, and
// returns the connection's id.
func connectionOf(t *testing.T, db *platformsqlite.DB, st *Store, name, redirect, email string,
	at, expires time.Time) int64 {
	t.Helper()
	c := publicClient(name, at)
	c.RedirectURIs = []string{redirect}
	client := insertClient(t, db, st, c)
	code := newCode(name, client, at)
	code.RedirectURI = redirect
	code.Email = email
	insertCode(t, db, st, code)
	conn := newConnection(code)
	conn.ExpiresAt = expires
	return createConnection(t, db, st, conn)
}

// TestListConnections: only live connections are listed (not revoked, not
// expired at now), the newest first, for one person or for everyone, with
// the client's name and the redirect URI's host and loopback flag (ADR
// 0014 decision 9).
func TestListConnections(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	const (
		ana = "ana@example.test"
		bo  = "bo@example.test"
	)
	month := 30 * 24 * time.Hour
	anaLoop := connectionOf(t, db, st, "Claude Code", "http://127.0.0.1:33418/callback", ana,
		testNow.Add(-2*time.Hour), testNow.Add(month))
	boWeb := connectionOf(t, db, st, "claude.ai", "https://claude.example.test/api/callback", bo,
		testNow.Add(-time.Hour), testNow.Add(month))
	revoked := connectionOf(t, db, st, "revoked", "https://r.example.test/cb", ana,
		testNow.Add(-3*time.Hour), testNow.Add(month))
	mustWrite(t, db, func(ctx context.Context) error { return st.RevokeConnection(ctx, revoked, testNow) })
	connectionOf(t, db, st, "expired now", "https://e.example.test/cb", ana,
		testNow.Add(-month), testNow)
	connectionOf(t, db, st, "expired", "https://f.example.test/cb", bo,
		testNow.Add(-month-time.Hour), testNow.Add(-time.Hour))
	used := testNow.Add(-time.Minute)
	mustWrite(t, db, func(ctx context.Context) error {
		return st.SetConnectionLastUsed(ctx, boWeb, used, used.Add(-time.Minute))
	})

	wantAna := oauth.ConnectionView{
		ID: anaLoop, App: "Claude Code", RedirectHost: "127.0.0.1:33418", Loopback: true, Email: ana,
		CreatedAt: testNow.Add(-2 * time.Hour), ExpiresAt: testNow.Add(month),
	}
	wantBo := oauth.ConnectionView{
		ID: boWeb, App: "claude.ai", RedirectHost: "claude.example.test", Email: bo,
		CreatedAt: testNow.Add(-time.Hour), ExpiresAt: testNow.Add(month), LastUsedAt: &used,
	}
	tests := []struct {
		name  string
		email string
		want  []oauth.ConnectionView
	}{
		{"own", ana, []oauth.ConnectionView{wantAna}},
		{"other person", bo, []oauth.ConnectionView{wantBo}},
		{"everyone, newest first", "", []oauth.ConnectionView{wantBo, wantAna}},
		{"nobody", "cy@example.test", nil},
	}
	for _, tt := range tests {
		got, err := st.ListConnections(t.Context(), tt.email, testNow)
		if err != nil {
			t.Fatalf("%s: ListConnections: %v", tt.name, err)
		}
		if len(got) != len(tt.want) {
			t.Fatalf("%s: ListConnections = %+v, want %+v", tt.name, got, tt.want)
		}
		for i := range got {
			assertView(t, got[i], tt.want[i])
		}
	}
}

func assertView(t *testing.T, got, want oauth.ConnectionView) {
	t.Helper()
	if got.ID != want.ID || got.App != want.App || got.RedirectHost != want.RedirectHost ||
		got.Loopback != want.Loopback || got.Email != want.Email {
		t.Errorf("view = %+v, want %+v", got, want)
	}
	assertTime(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTime(t, "ExpiresAt", got.ExpiresAt, want.ExpiresAt)
	assertTimePtr(t, "LastUsedAt", got.LastUsedAt, want.LastUsedAt)
}

// TestSetConnectionLastUsed: the stamp is written only when the stored one
// is unset or not after notAfter, which keeps the once-a-minute bound of
// store.LastUsed across restarts, and never on a revoked connection (ADR
// 0014 decision 5).
func TestSetConnectionLastUsed(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	a, b := newFixture(t, db, st, "a"), newFixture(t, db, st, "b")
	set := func(id int64, at time.Time) {
		t.Helper()
		mustWrite(t, db, func(ctx context.Context) error {
			return st.SetConnectionLastUsed(ctx, id, at, at.Add(-time.Minute))
		})
	}
	lastUsed := func(id int64) *time.Time {
		t.Helper()
		c, ok, err := st.ConnectionByID(t.Context(), id)
		if err != nil || !ok {
			t.Fatalf("ConnectionByID(%d) = %v, %v", id, ok, err)
		}
		return c.LastUsedAt
	}

	set(a.conn, testNow)
	assertTimePtr(t, "first stamp", lastUsed(a.conn), ptr(testNow))
	set(a.conn, testNow.Add(59*time.Second))
	assertTimePtr(t, "stamp within the minute", lastUsed(a.conn), ptr(testNow))
	set(a.conn, testNow.Add(time.Minute))
	assertTimePtr(t, "stamp a minute later", lastUsed(a.conn), ptr(testNow.Add(time.Minute)))
	assertTimePtr(t, "other connection", lastUsed(b.conn), nil)

	mustWrite(t, db, func(ctx context.Context) error { return st.RevokeConnection(ctx, b.conn, testNow) })
	set(b.conn, testNow.Add(time.Hour))
	assertTimePtr(t, "revoked connection", lastUsed(b.conn), nil)

	set(999, testNow) // an unknown id changes nothing and is not an error
}

// TestListConnectionsTiebreak: connections made at the same time are
// listed by id, the higher first.
func TestListConnectionsTiebreak(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	month := 30 * 24 * time.Hour
	first := connectionOf(t, db, st, "first", "https://a.example.test/cb", "ana@example.test", testNow, testNow.Add(month))
	second := connectionOf(t, db, st, "second", "https://b.example.test/cb", "ana@example.test", testNow, testNow.Add(month))
	for _, email := range []string{"ana@example.test", ""} {
		got, err := st.ListConnections(t.Context(), email, testNow)
		if err != nil {
			t.Fatalf("ListConnections(%q): %v", email, err)
		}
		if len(got) != 2 || got[0].ID != second || got[1].ID != first {
			t.Errorf("ListConnections(%q) ids = %+v, want %d then %d", email, got, second, first)
		}
	}
}
