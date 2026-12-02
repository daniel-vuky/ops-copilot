package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/blobfs"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/httpapi"
	knowsqlite "github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// The people of these tests. Only example domains appear here.
const (
	anaEmail = "ana@example.test"
	anaName  = "Ana Example"
	bobEmail = "bob@example.test"

	sessionCookie = "__Host-oc_session"
	csrfHeader    = "X-CSRF-Token"
	displayTZ     = "Asia/Ho_Chi_Minh"

	mib = 1 << 20
)

// docNow is the time of every upload, on a whole second.
var docNow = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// fixedClock is a clock.Clock that always returns t.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

// directTx is a store.Transactor that runs fn directly, for the in-memory
// session store.
type directTx struct{}

func (directTx) Write(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}

// memSessions is an in-memory auth.SessionStore.
type memSessions struct {
	mu   sync.Mutex
	rows map[string]auth.Session
}

func (m *memSessions) CreateSession(_ context.Context, s auth.Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[string(s.IDHash)] = s
	return nil
}

func (m *memSessions) SessionByHash(_ context.Context, idHash []byte, now time.Time) (auth.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.rows[string(idHash)]
	if !ok || !now.Before(s.ExpiresAt) {
		return auth.Session{}, auth.ErrSessionNotFound
	}
	return s, nil
}

func (m *memSessions) DeleteSession(_ context.Context, idHash []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, string(idHash))
	return nil
}

// noProvider is an auth.IdentityProvider these tests never reach.
type noProvider struct{}

func (noProvider) AuthCodeURL(context.Context, string, string, string) (string, error) {
	return "", errors.New("no provider")
}

func (noProvider) Exchange(context.Context, string, string, string) (auth.Identity, error) {
	return auth.Identity{}, errors.New("no provider")
}

// noExtractor is the service's Extractor: the scheduler never runs here, so
// it fails the test if called.
type noExtractor struct{ t *testing.T }

func (n noExtractor) Extract(context.Context, knowledge.Type, io.Reader, int64) ([]knowledge.Page, error) {
	n.t.Error("Extract called")
	return nil, errors.New("not here")
}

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

// countingBlobs is a knowledge.BlobStore that counts the calls of Stage.
type countingBlobs struct {
	knowledge.BlobStore
	stages atomic.Int64
}

func (c *countingBlobs) Stage(r io.Reader, limit int64) (knowledge.Staged, error) {
	c.stages.Add(1)
	return c.BlobStore.Stage(r, limit)
}

// env is the document routes on the real service, on a temporary store and
// upload folder, behind the real /api guard and router.
type env struct {
	t        *testing.T
	dir      string
	db       *platformsqlite.DB
	repo     *knowsqlite.Documents
	sessions *memSessions
	router   *httpserver.Router
	logs     *logBuffer
	maxFile  int64
	svc      *knowledge.Service
	blobs    *countingBlobs
	logger   *slog.Logger
	api      http.Handler // the /api tree behind the guard, without the body policy
}

func newEnv(t *testing.T, maxFile, maxTotal int64) *env {
	t.Helper()
	dir := t.TempDir()
	discard := slog.New(slog.DiscardHandler)
	db, err := platformsqlite.Open(t.Context(), platformsqlite.Options{Dir: dir, Logger: discard})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	disk, err := blobfs.New(dir)
	if err != nil {
		t.Fatalf("blobfs.New: %v", err)
	}
	blobs := &countingBlobs{BlobStore: disk}
	sched := jobs.New(platformsqlite.NewJobStore(db), db, jobs.Options{Clock: fixedClock{docNow}, Logger: discard})
	repo := knowsqlite.NewDocuments(db)
	svc := knowledge.NewService(knowledge.ServiceDeps{
		Repo:          repo,
		Blobs:         blobs,
		Extractor:     noExtractor{t},
		Jobs:          sched,
		Tx:            db,
		Clock:         fixedClock{docNow},
		MaxFileBytes:  maxFile,
		MaxTotalBytes: maxTotal,
		Logger:        discard,
	})
	if err := sched.Register(svc.ExtractKind()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := sched.Recover(t.Context()); err != nil {
		t.Fatalf("Recover: %v", err)
	}

	sealer, err := auth.NewLoginSealer()
	if err != nil {
		t.Fatalf("NewLoginSealer: %v", err)
	}
	sessions := &memSessions{rows: map[string]auth.Session{}}
	authSvc := auth.NewService(auth.ServiceDeps{
		Sessions:  sessions,
		Provider:  noProvider{},
		Tx:        directTx{},
		Clock:     clock.System{},
		Allowlist: auth.NewAllowlist([]string{anaEmail, bobEmail}, nil, nil),
		Sealer:    sealer,
	})
	logs := &logBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	signIn := authhttp.New(authSvc, authhttp.Options{Logger: logger})
	httpapi.Register(signIn, svc, displayTZ)
	return &env{
		t:        t,
		dir:      dir,
		db:       db,
		repo:     repo,
		sessions: sessions,
		router:   httpserver.NewRouter(logger, nil, nil, signIn.API(), nil),
		logs:     logs,
		maxFile:  maxFile,
		svc:      svc,
		blobs:    blobs,
		logger:   logger,
		api:      signIn.API(),
	}
}

// session stores a session for email, valid for an hour, and returns its
// cookie value.
func (e *env) session(email, name string) string {
	e.t.Helper()
	id, err := auth.NewToken()
	if err != nil {
		e.t.Fatalf("NewToken: %v", err)
	}
	now := time.Now()
	if err := e.sessions.CreateSession(context.Background(), auth.Session{
		IDHash: auth.HashToken(id), Email: email, Name: name, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		e.t.Fatalf("CreateSession: %v", err)
	}
	return id
}

// client is a signed-in person: their session cookie and CSRF token.
type client struct {
	e       *env
	session string
	csrf    string
}

func (e *env) signedIn(email, name string) *client {
	s := e.session(email, name)
	return &client{e: e, session: s, csrf: auth.CSRFToken(s)}
}

// result is a response with its body read.
type result struct {
	status int
	header http.Header
	body   []byte
}

// serve sends req through the router.
func (e *env) serve(req *http.Request) result {
	e.t.Helper()
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	res := rec.Result()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatalf("read body: %v", err)
	}
	return result{status: res.StatusCode, header: res.Header, body: body}
}

// request builds method target with body and contentType, signed in as c
// (no cookie when c is nil) and with c's CSRF token unless noCSRF.
func (c *client) request(method, target string, body io.Reader, contentType string) *http.Request {
	req := httptest.NewRequest(method, target, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c != nil {
		req.Header.Add("Cookie", sessionCookie+"="+c.session)
		req.Header.Set(csrfHeader, c.csrf)
	}
	return req
}

// part is one part of a multipart body.
type part struct {
	field    string
	filename string // "" means no filename parameter
	content  []byte
}

// multipartBody returns a multipart/form-data body holding parts, and its
// Content-Type. The Content-Disposition is written by hand, so a filename
// that is not valid UTF-8 is sent as is.
func multipartBody(t *testing.T, parts ...part) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		cd := `form-data; name="` + p.field + `"`
		if p.filename != "" {
			cd += `; filename="` + p.filename + `"`
		}
		w, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {cd},
			"Content-Type":        {"application/octet-stream"},
		})
		if err != nil {
			t.Fatalf("CreatePart: %v", err)
		}
		if _, err := w.Write(p.content); err != nil {
			t.Fatalf("write part: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return &buf, mw.FormDataContentType()
}

// send uploads (POST) or replaces (PUT) with one file part as c.
func (c *client) send(method, target, filename string, content []byte) result {
	c.e.t.Helper()
	body, ct := multipartBody(c.e.t, part{field: "file", filename: filename, content: content})
	return c.e.serve(c.request(method, target, body, ct))
}

func (c *client) upload(filename string, content []byte) result {
	c.e.t.Helper()
	return c.send(http.MethodPost, "/api/documents", filename, content)
}

// docJSON is the Document JSON of the routes, with failure_reason kept as
// raw JSON so a test can tell an absent field from an empty one.
type docJSON struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	Type           string  `json:"type"`
	SizeBytes      int64   `json:"size_bytes"`
	State          string  `json:"state"`
	FailureReason  *string `json:"failure_reason"`
	UploadedAt     string  `json:"uploaded_at"`
	UploadedBy     string  `json:"uploaded_by"`
	UploadedByName string  `json:"uploaded_by_name"`
	ChunkCount     int64   `json:"chunk_count"`
}

// decodeDoc decodes a Document JSON, refusing unknown fields.
func decodeDoc(t *testing.T, body []byte) docJSON {
	t.Helper()
	var d docJSON
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		t.Fatalf("document body %s: %v", body, err)
	}
	return d
}

// listBody is the JSON of GET /api/documents.
type listBody struct {
	Documents []docJSON `json:"documents"`
	Usage     struct {
		UsedBytes    int64 `json:"used_bytes"`
		LimitBytes   int64 `json:"limit_bytes"`
		MaxFileBytes int64 `json:"max_file_bytes"`
	} `json:"usage"`
	DisplayTZ string `json:"display_tz"`
}

func (c *client) list() listBody {
	c.e.t.Helper()
	res := c.e.serve(c.request(http.MethodGet, "/api/documents", nil, ""))
	if res.status != http.StatusOK {
		c.e.t.Fatalf("GET /api/documents: status %d, body %s; want 200", res.status, res.body)
	}
	var l listBody
	dec := json.NewDecoder(bytes.NewReader(res.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		c.e.t.Fatalf("GET /api/documents: body %s: %v", res.body, err)
	}
	return l
}

// wantError fails unless res is the error envelope with status and code,
// and returns its message.
func wantError(t *testing.T, what string, res result, status int, code string) string {
	t.Helper()
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(res.body, &env); err != nil {
		t.Fatalf("%s: body %q is not the error envelope: %v", what, res.body, err)
	}
	if res.status != status || env.Error.Code != code {
		t.Errorf("%s: status %d, code %q (body %s); want %d %s", what, res.status, env.Error.Code, res.body, status, code)
	}
	return env.Error.Message
}

// tmpEntries returns the names in the upload folder's temporary directory.
func (e *env) tmpEntries() []string {
	e.t.Helper()
	entries, err := os.ReadDir(filepath.Join(e.dir, "uploads", ".tmp"))
	if err != nil {
		e.t.Fatalf("read .tmp: %v", err)
	}
	var names []string
	for _, en := range entries {
		names = append(names, en.Name())
	}
	return names
}

// wantNothingStored fails if a temporary file was left behind or a document was
// recorded.
func (e *env) wantNothingStored(c *client, what string) {
	e.t.Helper()
	if names := e.tmpEntries(); len(names) > 0 {
		e.t.Errorf("%s: temporary files left: %v", what, names)
	}
	if l := c.list(); len(l.Documents) != 0 {
		e.t.Errorf("%s: documents = %+v, want none", what, l.Documents)
	}
}

func TestListEmpty(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)

	res := e.serve(ana.request(http.MethodGet, "/api/documents", nil, ""))
	if res.status != http.StatusOK {
		t.Fatalf("status %d, body %s; want 200", res.status, res.body)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", got)
	}
	want := `{"documents":[],"usage":{"used_bytes":0,"limit_bytes":10485760,"max_file_bytes":2097152},` +
		`"display_tz":"Asia/Ho_Chi_Minh"}`
	if string(res.body) != want {
		t.Errorf("body %s, want %s", res.body, want)
	}
}

func TestUploadReplaceDelete(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	bob := e.signedIn(bobEmail, "")

	first := []byte("# Runbook\n\nRestart the worker.\n")
	res := ana.upload("Runbook.MD", first)
	if res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s; want 201", res.status, res.body)
	}
	if ct := res.header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("POST: Content-Type %q", ct)
	}
	got := decodeDoc(t, res.body)
	want := docJSON{
		ID: 1, Name: "Runbook.MD", Type: "markdown", SizeBytes: int64(len(first)), State: "extracting",
		UploadedAt: "2026-11-30T09:00:00Z", UploadedBy: anaEmail, UploadedByName: anaName,
	}
	if got != want {
		t.Errorf("POST: document %+v, want %+v", got, want)
	}
	if strings.Contains(string(res.body), "failure_reason") {
		t.Errorf("POST: body %s carries failure_reason for a document that has not failed", res.body)
	}

	l := ana.list()
	if len(l.Documents) != 1 || l.Documents[0] != want {
		t.Errorf("GET: documents %+v, want [%+v]", l.Documents, want)
	}
	if l.Usage.UsedBytes != int64(len(first)) || l.Usage.LimitBytes != 10*mib || l.Usage.MaxFileBytes != 2*mib {
		t.Errorf("GET: usage %+v", l.Usage)
	}
	if l.DisplayTZ != displayTZ {
		t.Errorf("GET: display_tz %q, want %q", l.DisplayTZ, displayTZ)
	}

	// Bob replaces it: the document keeps its number and takes his name.
	second := []byte("%PDF-1.7 not really a pdf")
	res = bob.send(http.MethodPut, "/api/documents/1/file", "runbook.pdf", second)
	if res.status != http.StatusOK {
		t.Fatalf("PUT: status %d, body %s; want 200", res.status, res.body)
	}
	got = decodeDoc(t, res.body)
	want = docJSON{
		ID: 1, Name: "runbook.pdf", Type: "pdf", SizeBytes: int64(len(second)), State: "extracting",
		UploadedAt: "2026-11-30T09:00:00Z", UploadedBy: bobEmail, UploadedByName: "bob",
	}
	if got != want {
		t.Errorf("PUT: document %+v, want %+v", got, want)
	}

	res = e.serve(ana.request(http.MethodDelete, "/api/documents/1", nil, ""))
	if res.status != http.StatusNoContent || len(res.body) != 0 {
		t.Fatalf("DELETE: status %d, body %s; want 204 and no body", res.status, res.body)
	}
	if l := ana.list(); len(l.Documents) != 0 || l.Usage.UsedBytes != 0 {
		t.Errorf("GET after DELETE: %+v, want no document and nothing used", l)
	}
}

// markFailed fails the extraction of document id as the job would, with
// "cannot be parsed".
func (e *env) markFailed(id int64) {
	e.t.Helper()
	ctx := e.t.Context()
	d, err := e.repo.Get(ctx, id)
	if err != nil {
		e.t.Fatalf("Get: %v", err)
	}
	if err := e.db.Write(ctx, func(ctx context.Context) error {
		ok, err := e.repo.MarkFailed(ctx, d.ID, d.JobID, d.Hash, knowledge.ReasonUnparseable)
		if err == nil && !ok {
			err = errors.New("not marked failed")
		}
		return err
	}); err != nil {
		e.t.Fatalf("MarkFailed: %v", err)
	}
}

func TestFailureReasonOnlyWhenFailed(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	if res := ana.upload("a.pdf", []byte("garbage")); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	e.markFailed(1)
	l := ana.list()
	if len(l.Documents) != 1 {
		t.Fatalf("documents %+v, want one", l.Documents)
	}
	doc := l.Documents[0]
	if doc.State != "failed" || doc.FailureReason == nil || *doc.FailureReason != "cannot be parsed" {
		t.Errorf("document %+v, want failed with %q", doc, "cannot be parsed")
	}
}

func TestBadRequests(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)

	noFile, noFileCT := multipartBody(t, part{field: "other", filename: "a.md", content: []byte("x")})
	noName, noNameCT := multipartBody(t, part{field: "file", content: []byte("x")})
	badName, badNameCT := multipartBody(t, part{field: "file", filename: "r\xffport.md", content: []byte("x")})
	ctlName, ctlNameCT := multipartBody(t, part{field: "file", filename: "\x01\x02.md", content: []byte("x")})
	full, fullCT := multipartBody(t, part{field: "file", filename: "a.md", content: bytes.Repeat([]byte("x"), 4096)})
	// Cut short in the middle of the file part: no closing boundary.
	aborted := full.Bytes()[:full.Len()/2]
	// A boundary the body never uses.
	_, otherCT := multipartBody(t)

	for _, tc := range []struct {
		name string
		body io.Reader
		ct   string
	}{
		{"not multipart", strings.NewReader(`{"name":"a.md"}`), "application/json"},
		{"no content type", strings.NewReader("x"), ""},
		{"empty multipart", strings.NewReader(""), otherCT},
		{"no file part", noFile, noFileCT},
		{"no file name", noName, noNameCT},
		{"name not UTF-8", badName, badNameCT},
		{"name empty once cleaned", ctlName, ctlNameCT},
		{"aborted body", bytes.NewReader(aborted), fullCT},
		{"wrong boundary", strings.NewReader(full.String()), otherCT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := e.serve(ana.request(http.MethodPost, "/api/documents", tc.body, tc.ct))
			wantError(t, "POST", res, http.StatusBadRequest, "bad_request")
			e.wantNothingStored(ana, tc.name)
		})
	}

	// A replacement reads the same way.
	if res := ana.upload("a.md", []byte("first")); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	res := e.serve(ana.request(http.MethodPut, "/api/documents/1/file", bytes.NewReader(aborted), fullCT))
	wantError(t, "PUT aborted", res, http.StatusBadRequest, "bad_request")
	if names := e.tmpEntries(); len(names) > 0 {
		t.Errorf("PUT aborted: temporary files left: %v", names)
	}
}

func TestUnsupportedType(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	res := ana.upload("notes.txt", []byte("plain text"))
	wantError(t, "POST .txt", res, http.StatusUnsupportedMediaType, "unsupported_type")
	e.wantNothingStored(ana, ".txt")
}

// failingReader fails the test when the handler reads the body.
type failingReader struct{ t *testing.T }

func (f failingReader) Read([]byte) (int, error) {
	f.t.Error("the body was read")
	return 0, io.ErrUnexpectedEOF
}

func TestDeclaredLengthRefusedBeforeReading(t *testing.T) {
	const maxFile = 64 << 10
	e := newEnv(t, maxFile, 100<<10)
	ana := e.signedIn(anaEmail, anaName)
	_, ct := multipartBody(t)

	for _, method := range []string{http.MethodPost, http.MethodPut} {
		target := "/api/documents"
		if method == http.MethodPut {
			target = "/api/documents/1/file"
		}
		req := ana.request(method, target, failingReader{t}, ct)
		req.ContentLength = maxFile + mib + 1
		msg := wantError(t, method+" over the file bound", e.serve(req), http.StatusRequestEntityTooLarge, "too_large")
		if msg != "larger than the 0.0625 MB limit for one file" {
			t.Errorf("%s: message %q", method, msg)
		}
	}

	// The declared length may pass the file bound's slack but not the
	// room the library has left: quota_exceeded before the file is read.
	if res := ana.upload("a.md", bytes.Repeat([]byte("a"), 60<<10)); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	body, ct := multipartBody(t, part{field: "file", filename: "b.md", content: []byte("b")})
	req := ana.request(http.MethodPost, "/api/documents", body, ct)
	req.ContentLength = mib + 50<<10
	msg := wantError(t, "POST over the room left", e.serve(req), http.StatusRequestEntityTooLarge, "quota_exceeded")
	// 100 KiB is 0.09765625 MB, written like the file limit and the client.
	if want := "would take the library over its 0.09765625 MB limit"; msg != want {
		t.Errorf("POST over the room left: message %q, want %q", msg, want)
	}
	if names := e.tmpEntries(); len(names) > 0 {
		t.Errorf("temporary files left: %v", names)
	}
}

// headerLineParts returns a "pad" part and a "file" part whose body puts
// byte bound, the first byte past a bound of that many bytes, inside the
// name of the file part's Content-Disposition header: the line cut there
// has no colon.
func headerLineParts(t *testing.T, bound int64) []part {
	t.Helper()
	file := part{field: "file", filename: "a.md", content: []byte("a")}
	// lineAt returns where the file part's Content-Disposition line starts.
	lineAt := func(b []byte) int64 {
		at := bytes.Index(b, []byte(`name="file"`))
		return int64(bytes.LastIndex(b[:at], []byte("\r\n"))) + 2
	}
	const cut = int64(len("Content")) // the bound falls after "Content"
	body, _ := multipartBody(t, part{field: "pad"}, file)
	parts := []part{{field: "pad", content: bytes.Repeat([]byte("p"), int(bound-lineAt(body.Bytes())-cut))}, file}
	body, _ = multipartBody(t, parts...)
	b := body.Bytes()
	if start := lineAt(b); start+cut != bound || !bytes.HasPrefix(b[start:], []byte("Content-Disposition: ")) {
		t.Fatalf("byte %d is not inside the file part's Content-Disposition name", bound)
	}
	return parts
}

func TestBodyOverTheBound(t *testing.T) {
	const maxFile = 64 << 10
	e := newEnv(t, maxFile, 100*mib)
	ana := e.signedIn(anaEmail, anaName)

	for _, tc := range []struct {
		name  string
		parts []part
	}{
		// The bound is passed while a part before the file is skipped.
		{"before the file part", []part{
			{field: "pad", content: bytes.Repeat([]byte("p"), maxFile+mib+1)},
			{field: "file", filename: "a.md", content: []byte("a")},
		}},
		// The file is within its limit, but the body passes the bound
		// while the file is read.
		{"in the file part", []part{
			{field: "pad", content: bytes.Repeat([]byte("p"), mib)},
			{field: "file", filename: "a.md", content: bytes.Repeat([]byte("a"), maxFile)},
		}},
		// The pad part runs up to the bound, so the bound falls inside the
		// file part's header line, where the multipart parser hides the
		// failure as a malformed header.
		{"in the file part's header line", headerLineParts(t, maxFile+knowledge.BodySlack)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, ct := multipartBody(t, tc.parts...)
			// No declared length, as for a chunked body.
			req := ana.request(http.MethodPost, "/api/documents", io.MultiReader(body), ct)
			req.ContentLength = -1
			wantError(t, "POST", e.serve(req), http.StatusRequestEntityTooLarge, "too_large")
			e.wantNothingStored(ana, tc.name)
		})
	}

	// A file over its limit is refused while it is read.
	res := ana.upload("big.md", bytes.Repeat([]byte("b"), maxFile+1))
	wantError(t, "POST over the file limit", res, http.StatusRequestEntityTooLarge, "too_large")
	e.wantNothingStored(ana, "file over its limit")
}

func TestDuplicate(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	content := []byte("# Same bytes\n")
	if res := ana.upload("one.md", content); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	if res := ana.upload("two.md", []byte("other")); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	msg := wantError(t, "POST duplicate", ana.upload("again.md", content), http.StatusConflict, "duplicate")
	if msg != "already in the library as doc 1" {
		t.Errorf("POST duplicate: message %q, want %q", msg, "already in the library as doc 1")
	}
	res := ana.send(http.MethodPut, "/api/documents/2/file", "again.md", content)
	msg = wantError(t, "PUT duplicate", res, http.StatusConflict, "duplicate")
	if msg != "already in the library as doc 1" {
		t.Errorf("PUT duplicate: message %q", msg)
	}
}

// A duplicate of a failed document points to Replace on it, which retries
// its extraction (ADR 0008 §2 and §3).
func TestDuplicateOfFailedDocument(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	content := []byte("not really a PDF")
	if res := ana.upload("one.pdf", content); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	if res := ana.upload("two.md", []byte("other")); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	e.markFailed(1)

	const want = "already in the library as doc 1; use Replace on doc 1 to try again"
	msg := wantError(t, "POST duplicate", ana.upload("again.pdf", content), http.StatusConflict, "duplicate")
	if msg != want {
		t.Errorf("POST duplicate: message %q, want %q", msg, want)
	}
	res := ana.send(http.MethodPut, "/api/documents/2/file", "again.pdf", content)
	msg = wantError(t, "PUT duplicate", res, http.StatusConflict, "duplicate")
	if msg != want {
		t.Errorf("PUT duplicate: message %q, want %q", msg, want)
	}

	// The retry the message points to works.
	res = ana.send(http.MethodPut, "/api/documents/1/file", "one.pdf", content)
	if res.status != http.StatusOK {
		t.Fatalf("PUT retry: status %d, body %s", res.status, res.body)
	}
	if got := decodeDoc(t, res.body); got.ID != 1 || got.State != "extracting" {
		t.Errorf("PUT retry: document %+v, want doc 1 extracting", got)
	}
}

// The first "file" part is the file: a part before it is skipped, and any
// part after it, another "file" part included, is ignored.
func TestFilePartChoice(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	for _, tc := range []struct {
		name     string
		parts    []part
		wantName string
		wantSize int64
	}{
		{"other part before the file", []part{
			{field: "note", content: []byte("not the file")},
			{field: "file", filename: "a.md", content: []byte("aaa")},
		}, "a.md", 3},
		{"first file part wins", []part{
			{field: "file", filename: "b.md", content: []byte("bbbb")},
			{field: "file", filename: "c.md", content: []byte("ccccc")},
		}, "b.md", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, ct := multipartBody(t, tc.parts...)
			res := e.serve(ana.request(http.MethodPost, "/api/documents", body, ct))
			if res.status != http.StatusCreated {
				t.Fatalf("POST: status %d, body %s", res.status, res.body)
			}
			got := decodeDoc(t, res.body)
			if got.Name != tc.wantName || got.SizeBytes != tc.wantSize {
				t.Errorf("document %+v, want %s of %d bytes", got, tc.wantName, tc.wantSize)
			}
		})
	}
	l := ana.list()
	if len(l.Documents) != 2 {
		t.Errorf("documents %+v, want the two first file parts only", l.Documents)
	}
}

func TestNotFound(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	if res := ana.upload("a.md", []byte("a")); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	if res := e.serve(ana.request(http.MethodDelete, "/api/documents/1", nil, "")); res.status != http.StatusNoContent {
		t.Fatalf("DELETE: status %d, body %s", res.status, res.body)
	}
	for _, id := range []string{"1", "2", "0", "-1", "01", "x", "99999999999999999999"} {
		res := e.serve(ana.request(http.MethodDelete, "/api/documents/"+id, nil, ""))
		wantError(t, "DELETE "+id, res, http.StatusNotFound, "not_found")
		res = ana.send(http.MethodPut, "/api/documents/"+id+"/file", "b.md", []byte("b"))
		wantError(t, "PUT "+id, res, http.StatusNotFound, "not_found")
	}
	if names := e.tmpEntries(); len(names) > 0 {
		t.Errorf("temporary files left: %v", names)
	}
}

func TestGuard(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	if res := ana.upload("a.md", []byte("a")); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}

	routes := []struct{ method, target string }{
		{http.MethodGet, "/api/documents"},
		{http.MethodPost, "/api/documents"},
		{http.MethodPut, "/api/documents/1/file"},
		{http.MethodDelete, "/api/documents/1"},
		{http.MethodGet, "/api/documents/search?q=a"},
		{http.MethodGet, "/api/documents/1"},
		{http.MethodGet, "/api/documents/1/text"},
	}
	for _, r := range routes {
		body, ct := multipartBody(t, part{field: "file", filename: "b.md", content: []byte("b")})
		var anon *client
		res := e.serve(anon.request(r.method, r.target, body, ct))
		wantError(t, r.method+" "+r.target+" without a session", res, http.StatusUnauthorized, "unauthenticated")

		if r.method == http.MethodGet {
			continue
		}
		body, ct = multipartBody(t, part{field: "file", filename: "b.md", content: []byte("b")})
		req := ana.request(r.method, r.target, body, ct)
		req.Header.Del(csrfHeader)
		wantError(t, r.method+" "+r.target+" without the token", e.serve(req), http.StatusForbidden, "csrf")
	}
	if l := ana.list(); len(l.Documents) != 1 || l.Documents[0].Name != "a.md" {
		t.Errorf("documents %+v, want a.md alone, unchanged", l.Documents)
	}

	res := e.serve(ana.request(http.MethodPatch, "/api/documents/1", nil, ""))
	wantError(t, "PATCH", res, http.StatusMethodNotAllowed, "method_not_allowed")
}

func TestUploadFolderFaultIsInternal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	tmp := filepath.Join(e.dir, "uploads", ".tmp")
	if err := os.Chmod(tmp, 0o500); err != nil { //nolint:gosec // G302: a directory mode, read-only on purpose
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(tmp, 0o700) }) //nolint:gosec // G302: the directory's own mode, restored

	res := ana.upload("a.md", []byte("a"))
	if msg := wantError(t, "POST", res, http.StatusInternalServerError, "internal"); msg != "internal error" {
		t.Errorf("message %q, want %q", msg, "internal error")
	}
	if strings.Contains(string(res.body), e.dir) {
		t.Errorf("body %s names the upload folder", res.body)
	}
	logs := e.logs.String()
	if !strings.Contains(logs, `"msg":"document request failed"`) || !strings.Contains(logs, `"op":"upload"`) {
		t.Errorf("no fault line in the log: %s", logs)
	}
	if !strings.Contains(logs, `"request_id"`) {
		t.Errorf("the fault line has no request id: %s", logs)
	}
}

// rawWait bounds every read and write of a rawConn: far longer than any
// answer of these tests takes.
const rawWait = 20 * time.Second

// stalledMessage is the message of a body that passed its read deadline.
const stalledMessage = "the upload took too long or stopped arriving; try again"

// listen serves e's routes on a real TCP server, with the /api tree behind
// limits as the binary wires it (ADR 0009 §1), and returns its address.
func (e *env) listen(limits httpserver.BodyLimits) string {
	e.t.Helper()
	srv := httptest.NewServer(httpserver.NewRouter(e.logger, nil, nil, limits.Wrap(e.api), nil))
	e.t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// productionLimits is the body policy of the binary for e's library.
func (e *env) productionLimits() httpserver.BodyLimits {
	return httpserver.BodyLimits{
		DrainLimit: e.svc.MaxBodyBytes(),
		Base:       httpserver.DefaultBodyBase,
		MinRate:    httpserver.DefaultBodyMinRate,
		MaxDrains:  httpserver.DefaultMaxDrains,
	}
}

// rawConn is one client connection that writes a whole request before it
// reads the answer, as a browser may while it uploads. Go's client reads
// while it writes, so it would get an answer even when net/http closes the
// connection on an unread body.
type rawConn struct {
	t    *testing.T
	conn net.Conn
	br   *bufio.Reader
}

func dialRaw(t *testing.T, addr string) *rawConn {
	t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &rawConn{t: t, conn: conn, br: bufio.NewReader(conn)}
}

// wire returns req as written on the wire.
func wire(t *testing.T, req *http.Request) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := req.Write(&buf); err != nil {
		t.Fatalf("write request: %v", err)
	}
	return buf.Bytes()
}

// write writes b whole, failing the test when the server stops reading.
func (c *rawConn) write(b []byte) {
	c.t.Helper()
	if err := c.conn.SetWriteDeadline(time.Now().Add(rawWait)); err != nil {
		c.t.Fatalf("set write deadline: %v", err)
	}
	if _, err := c.conn.Write(b); err != nil {
		c.t.Fatalf("write %d bytes: %v", len(b), err)
	}
}

// read reads one answer with its body.
func (c *rawConn) read() result {
	c.t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(rawWait)); err != nil {
		c.t.Fatalf("set read deadline: %v", err)
	}
	res, err := http.ReadResponse(c.br, nil)
	if err != nil {
		c.t.Fatalf("read answer: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatalf("read answer body: %v", err)
	}
	return result{status: res.StatusCode, header: res.Header, body: body}
}

// roundTrip writes req whole, then reads its answer.
func (c *rawConn) roundTrip(req *http.Request) result {
	c.t.Helper()
	c.write(wire(c.t, req))
	return c.read()
}

// wantKept fails unless the connection still serves a request after res:
// the refused body was read to its end, so net/http kept the connection.
func (c *rawConn) wantKept(what string, res result, next *http.Request, status int) {
	c.t.Helper()
	if v := res.header.Get("Connection"); v != "" {
		c.t.Errorf("%s: Connection %q, want the connection kept", what, v)
	}
	if got := c.roundTrip(next); got.status != status {
		c.t.Errorf("%s: next request on the connection: status %d, body %s; want %d", what, got.status, got.body, status)
	}
}

// A replacement of a deleted document is refused before its body is read;
// a client that streams its whole 3 MiB body before reading still gets the
// JSON 404, and the connection survives (ADR 0009 §3).
func TestReplaceOfDeletedDocumentWhileStreaming(t *testing.T) {
	e := newEnv(t, 4*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	if res := ana.upload("a.md", []byte("a")); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	if res := e.serve(ana.request(http.MethodDelete, "/api/documents/1", nil, "")); res.status != http.StatusNoContent {
		t.Fatalf("DELETE: status %d, body %s", res.status, res.body)
	}

	c := dialRaw(t, e.listen(e.productionLimits()))
	body, ct := multipartBody(t, part{field: "file", filename: "b.md", content: bytes.Repeat([]byte("b"), 3*mib)})
	res := c.roundTrip(ana.request(http.MethodPut, "/api/documents/1/file", body, ct))
	if msg := wantError(t, "PUT", res, http.StatusNotFound, "not_found"); msg != "document not found" {
		t.Errorf("PUT: message %q, want %q", msg, "document not found")
	}
	c.wantKept("PUT", res, ana.request(http.MethodGet, "/api/documents", nil, ""), http.StatusOK)
	e.wantNothingStored(ana, "PUT of a deleted document")
}

// The guard's refusals of a 5 MiB upload reach a client that sends its
// whole body before reading, and the connection survives (ADR 0009 §1).
func TestGuardRefusalWhileStreaming(t *testing.T) {
	e := newEnv(t, 8*mib, 20*mib)
	addr := e.listen(e.productionLimits())
	ana := e.signedIn(anaEmail, anaName)

	expiredID, err := auth.NewToken()
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	created := time.Now().Add(-2 * time.Hour)
	if err := e.sessions.CreateSession(t.Context(), auth.Session{
		IDHash: auth.HashToken(expiredID), Email: anaEmail, Name: anaName,
		CreatedAt: created, ExpiresAt: created.Add(time.Hour),
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	expired := &client{e: e, session: expiredID, csrf: auth.CSRFToken(expiredID)}
	staleCSRF := &client{e: e, session: ana.session, csrf: auth.CSRFToken("another session")}

	for _, tc := range []struct {
		name   string
		c      *client
		status int
		code   string
		next   int // status of a GET on the same connection afterwards
	}{
		{"expired session", expired, http.StatusUnauthorized, "unauthenticated", http.StatusUnauthorized},
		{"stale CSRF token", staleCSRF, http.StatusForbidden, "csrf", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := dialRaw(t, addr)
			body, ct := multipartBody(t, part{field: "file", filename: "a.md", content: bytes.Repeat([]byte("a"), 5*mib)})
			res := c.roundTrip(tc.c.request(http.MethodPost, "/api/documents", body, ct))
			wantError(t, "POST", res, tc.status, tc.code)
			c.wantKept("POST", res, tc.c.request(http.MethodGet, "/api/documents", nil, ""), tc.next)
		})
	}
	e.wantNothingStored(ana, "refused uploads")
}

// An upload whose body stops arriving ends at its read deadline with 400
// bad_request and the timeout message, whether it stalls before the file
// part or inside it, and its temporary file is removed (ADR 0009 §2).
func TestStalledUpload(t *testing.T) {
	const base = 200 * time.Millisecond
	e := newEnv(t, 2*mib, 10*mib)
	limits := e.productionLimits()
	// The deadline is Base alone for these small bodies.
	limits.Base, limits.MinRate = base, 1<<40
	addr := e.listen(limits)
	ana := e.signedIn(anaEmail, anaName)

	body, ct := multipartBody(t, part{field: "file", filename: "a.md", content: bytes.Repeat([]byte("a"), 64<<10)})
	full := wire(t, ana.request(http.MethodPost, "/api/documents", body, ct))
	bodyAt := bytes.Index(full, []byte("\r\n\r\n")) + 4
	sent := full[bodyAt:]
	boundaryEnd := bytes.Index(sent, []byte("\r\n")) + 2
	headersEnd := bytes.Index(sent, []byte("\r\n\r\n")) + 4
	if boundaryEnd+10 >= headersEnd || headersEnd+32<<10 >= len(sent) {
		t.Fatalf("multipart layout: boundary line ends at %d, headers at %d, body %d bytes", boundaryEnd, headersEnd, len(sent))
	}
	for _, tc := range []struct {
		name   string
		sent   int   // bytes of the body sent before the stall
		stages int64 // calls of Stage the upload makes
	}{
		// NextPart is reading the first boundary line.
		{"in the boundary line", 10, 0},
		// NextPart is reading the file part's headers.
		{"in the part headers", boundaryEnd + 10, 0},
		// The file part is being staged.
		{"inside the file part", headersEnd + 32<<10, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := dialRaw(t, addr)
			stagesBefore := e.blobs.stages.Load()
			start := time.Now()
			c.write(full[:bodyAt+tc.sent])
			res := c.read()
			if elapsed := time.Since(start); elapsed < base {
				t.Errorf("answered after %v, before the %v deadline", elapsed, base)
			}
			if msg := wantError(t, "POST", res, http.StatusBadRequest, "bad_request"); msg != stalledMessage {
				t.Errorf("message %q, want %q", msg, stalledMessage)
			}
			if got := e.blobs.stages.Load() - stagesBefore; got != tc.stages {
				t.Errorf("Stage called %d times, want %d", got, tc.stages)
			}
			e.wantNothingStored(ana, tc.name)
		})
	}
	if logs := e.logs.String(); strings.Contains(logs, "document request failed") {
		t.Errorf("a stalled upload was logged as a fault: %s", logs)
	}
}

// positionMessage is the message of a text read whose start is not in the
// document.
const positionMessage = "That position is not in this document."

// extracted records pages as the extracted text of document id, as the
// doc.extract job does, and leaves it extracted.
func (e *env) extracted(id int64, pages ...knowledge.Page) {
	e.t.Helper()
	ctx := e.t.Context()
	d, err := e.repo.Get(ctx, id)
	if err != nil {
		e.t.Fatalf("Get: %v", err)
	}
	var size int64
	for _, p := range pages {
		size += int64(len(p.Title) + len(p.Text))
	}
	if err := e.db.Write(ctx, func(ctx context.Context) error {
		ok, err := e.repo.MarkExtracted(ctx, d.ID, d.JobID, d.Hash, pages, knowledge.StateExtracted, size)
		if err == nil && !ok {
			err = errors.New("not marked extracted")
		}
		return err
	}); err != nil {
		e.t.Fatalf("MarkExtracted: %v", err)
	}
}

// indexed records pages as the text of document id and indexes them with
// the doc.extract handler, which goes on from the extracted state (ADR
// 0010 §5). It returns the document's chunk count.
func (e *env) indexed(id int64, pages ...knowledge.Page) int64 {
	e.t.Helper()
	e.extracted(id, pages...)
	ctx := e.t.Context()
	d, err := e.repo.Get(ctx, id)
	if err != nil {
		e.t.Fatalf("Get: %v", err)
	}
	payload, err := json.Marshal(map[string]any{"document_id": d.ID, "hash": d.Hash})
	if err != nil {
		e.t.Fatalf("payload: %v", err)
	}
	job := jobs.Job{ID: d.JobID, Kind: knowledge.KindExtract, Payload: payload, Attempt: 1, MaxAttempts: 3}
	if err := e.svc.ExtractKind().Handler(ctx, job); err != nil {
		e.t.Fatalf("doc.extract: %v", err)
	}
	if d, err = e.repo.Get(ctx, id); err != nil || d.State != knowledge.StateIndexed || d.ChunkCount < 1 {
		e.t.Fatalf("after doc.extract: %+v, %v; want indexed with chunks", d, err)
	}
	return d.ChunkCount
}

// get sends GET target as c and returns the answer.
func (c *client) get(target string) result {
	c.e.t.Helper()
	return c.e.serve(c.request(http.MethodGet, target, nil, ""))
}

// decodeStrict decodes body into v, refusing unknown fields.
func decodeStrict(t *testing.T, what string, body []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: body %s: %v", what, body, err)
	}
}

// hitsBody is the JSON of GET /api/documents/search.
type hitsBody struct {
	Hits []struct {
		DocumentID int64  `json:"document_id"`
		Name       string `json:"name"`
		Type       string `json:"type"`
		Page       int    `json:"page"`
		Section    string `json:"section"`
		Start      int    `json:"start"`
		End        int    `json:"end"`
		Snippet    []struct {
			Text string `json:"text"`
			Mark bool   `json:"mark"`
		} `json:"snippet"`
		Score float64 `json:"score"`
	} `json:"hits"`
}

func TestSearchRoute(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	for _, name := range []string{"gateway.md", "other.md"} {
		if res := ana.upload(name, []byte(name)); res.status != http.StatusCreated {
			t.Fatalf("POST %s: status %d, body %s", name, res.status, res.body)
		}
	}
	text := "# Gateway\n\nThe gateway timeout is 30 s.\n"
	e.indexed(1, knowledge.Page{
		Number: 1, Text: text,
		Headings: []knowledge.Heading{{Offset: 0, Level: 1, Title: "Gateway"}},
	})
	e.indexed(2, knowledge.Page{Number: 1, Text: "Nothing to see here.\n"})

	res := ana.get("/api/documents/search?q=GATEWAY")
	if res.status != http.StatusOK {
		t.Fatalf("status %d, body %s; want 200", res.status, res.body)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", got)
	}
	if ct := res.header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type %q", ct)
	}
	var body hitsBody
	decodeStrict(t, "search", res.body, &body)
	if len(body.Hits) != 1 {
		t.Fatalf("hits %+v, want one", body.Hits)
	}
	h := body.Hits[0]
	if h.DocumentID != 1 || h.Name != "gateway.md" || h.Type != "markdown" || h.Page != 1 ||
		h.Section != "Gateway" || h.Start != 0 || h.End != len(text) {
		t.Errorf("hit %+v", h)
	}
	if h.Score <= 0 {
		t.Errorf("score %v, want above 0 (higher is better)", h.Score)
	}
	var joined strings.Builder
	marks := 0
	for _, s := range h.Snippet {
		joined.WriteString(s.Text)
		if s.Mark {
			marks++
			if !strings.EqualFold(s.Text, "gateway") {
				t.Errorf("marked segment %q, want gateway", s.Text)
			}
		}
	}
	if marks != 2 || !strings.Contains(joined.String(), "timeout is 30 s") {
		t.Errorf("snippet %+v: %d marked segments, want 2, and the chunk's text", h.Snippet, marks)
	}
	for _, key := range []string{`"document_id":1,`, `"snippet":[{"text":`, `"mark":true}`, `"section":"Gateway"`} {
		if !strings.Contains(string(res.body), key) {
			t.Errorf("body %s lacks %s", res.body, key)
		}
	}

	// Every term must match; a term in no chunk gives no hit.
	res = ana.get("/api/documents/search?q=gateway+absent")
	if res.status != http.StatusOK || string(res.body) != `{"hits":[]}` {
		t.Errorf("two terms: status %d, body %s; want 200 {\"hits\":[]}", res.status, res.body)
	}
}

func TestSearchRouteBlank(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	if res := ana.upload("a.md", []byte("a")); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	e.indexed(1, knowledge.Page{Number: 1, Text: "search text\n"})

	// "search" is never read as a document number.
	for _, target := range []string{
		"/api/documents/search", "/api/documents/search?q=", "/api/documents/search?q=%20%20",
		`/api/documents/search?q=%22%22+--+*`, "/api/documents/search?x=search",
	} {
		res := ana.get(target)
		if res.status != http.StatusOK || string(res.body) != `{"hits":[]}` {
			t.Errorf("GET %s: status %d, body %s; want 200 {\"hits\":[]}", target, res.status, res.body)
		}
	}
	// Search syntax in the input cannot cause an error (ADR 0010 §4).
	for _, q := range []string{`search"`, "search AND NOT", "search*", "NEAR(search", "col:search"} {
		res := ana.get("/api/documents/search?q=" + url.QueryEscape(q))
		if res.status != http.StatusOK {
			t.Errorf("q=%q: status %d, body %s; want 200", q, res.status, res.body)
		}
	}
	res := ana.get("/api/documents/search/text")
	wantError(t, "GET /api/documents/search/text", res, http.StatusNotFound, "not_found")
}

// detailBody is the JSON of GET /api/documents/{id}.
type detailBody struct {
	Document struct {
		docJSON
		DeletedAt *string `json:"deleted_at"`
	} `json:"document"`
	DisplayTZ string `json:"display_tz"`
}

func TestDocumentRoute(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	for _, name := range []string{"live.md", "gone.md"} {
		if res := ana.upload(name, []byte(name)); res.status != http.StatusCreated {
			t.Fatalf("POST %s: status %d, body %s", name, res.status, res.body)
		}
	}
	chunks := e.indexed(1, knowledge.Page{Number: 1, Text: "Live text.\n"})
	if res := e.serve(ana.request(http.MethodDelete, "/api/documents/2", nil, "")); res.status != http.StatusNoContent {
		t.Fatalf("DELETE: status %d, body %s", res.status, res.body)
	}

	res := ana.get("/api/documents/1")
	if res.status != http.StatusOK {
		t.Fatalf("live: status %d, body %s; want 200", res.status, res.body)
	}
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", got)
	}
	var live detailBody
	decodeStrict(t, "live", res.body, &live)
	want := docJSON{
		ID: 1, Name: "live.md", Type: "markdown", SizeBytes: int64(len("live.md")), State: "indexed",
		UploadedAt: "2026-11-30T09:00:00Z", UploadedBy: anaEmail, UploadedByName: anaName, ChunkCount: chunks,
	}
	if live.Document.docJSON != want || live.DisplayTZ != displayTZ {
		t.Errorf("live: %+v, display_tz %q; want %+v, %q", live.Document.docJSON, live.DisplayTZ, want, displayTZ)
	}
	if strings.Contains(string(res.body), "deleted_at") {
		t.Errorf("live: body %s carries deleted_at", res.body)
	}

	res = ana.get("/api/documents/2")
	if res.status != http.StatusOK {
		t.Fatalf("deleted: status %d, body %s; want 200", res.status, res.body)
	}
	var gone detailBody
	decodeStrict(t, "deleted", res.body, &gone)
	if gone.Document.ID != 2 || gone.Document.Name != "gone.md" || gone.Document.DeletedAt == nil ||
		*gone.Document.DeletedAt != "2026-11-30T09:00:00Z" {
		t.Errorf("deleted: %+v, deleted_at %v; want doc 2 deleted at 2026-11-30T09:00:00Z",
			gone.Document.docJSON, gone.Document.DeletedAt)
	}

	// A deleted document that was indexed has no chunks left (ADR 0010 §5).
	if res := ana.upload("indexed.md", []byte("indexed.md")); res.status != http.StatusCreated {
		t.Fatalf("POST indexed.md: status %d, body %s", res.status, res.body)
	}
	if n := e.indexed(3, knowledge.Page{Number: 1, Text: "Indexed text.\n"}); n < 1 {
		t.Fatalf("chunk count %d, want at least 1", n)
	}
	if res := e.serve(ana.request(http.MethodDelete, "/api/documents/3", nil, "")); res.status != http.StatusNoContent {
		t.Fatalf("DELETE 3: status %d, body %s", res.status, res.body)
	}
	res = ana.get("/api/documents/3")
	var was detailBody
	decodeStrict(t, "deleted indexed", res.body, &was)
	if res.status != http.StatusOK || was.Document.DeletedAt == nil || was.Document.ChunkCount != 0 {
		t.Errorf("deleted indexed: status %d, body %s; want deleted_at set and chunk_count 0", res.status, res.body)
	}

	for _, id := range []string{"4", "abc", "0", "-1", "01", "99999999999999999999"} {
		res := ana.get("/api/documents/" + id)
		wantError(t, "GET /api/documents/"+id, res, http.StatusNotFound, "not_found")
	}
}

// textBody is the JSON of GET /api/documents/{id}/text.
type textBody struct {
	Parts []struct {
		Page   int    `json:"page"`
		Title  string `json:"title"`
		Offset int    `json:"offset"`
		Text   string `json:"text"`
	} `json:"parts"`
	Next *struct {
		Page   int `json:"page"`
		Offset int `json:"offset"`
	} `json:"next"`
}

func TestTextRoute(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	for _, name := range []string{"map.drawio", "gone.md", "waiting.md"} {
		if res := ana.upload(name, []byte(name)); res.status != http.StatusCreated {
			t.Fatalf("POST %s: status %d, body %s", name, res.status, res.body)
		}
	}
	// Page 2 had no text, so it is not stored.
	e.indexed(1,
		knowledge.Page{Number: 1, Title: "Overview", Text: "abc"},
		knowledge.Page{Number: 3, Title: "Network", Text: "déf"},
	)
	e.extracted(2, knowledge.Page{Number: 1, Text: "gone"})
	if res := e.serve(ana.request(http.MethodDelete, "/api/documents/2", nil, "")); res.status != http.StatusNoContent {
		t.Fatalf("DELETE: status %d, body %s", res.status, res.body)
	}

	for _, tc := range []struct{ target, want string }{
		{"/api/documents/1/text",
			`{"parts":[{"page":1,"title":"Overview","offset":0,"text":"abc"},` +
				`{"page":3,"title":"Network","offset":0,"text":"déf"}],"next":null}`},
		{"/api/documents/1/text?offset=0",
			`{"parts":[{"page":1,"title":"Overview","offset":0,"text":"abc"},` +
				`{"page":3,"title":"Network","offset":0,"text":"déf"}],"next":null}`},
		{"/api/documents/1/text?page=1&offset=3",
			`{"parts":[{"page":3,"title":"Network","offset":0,"text":"déf"}],"next":null}`},
		{"/api/documents/1/text?page=3",
			`{"parts":[{"page":3,"title":"Network","offset":0,"text":"déf"}],"next":null}`},
		{"/api/documents/1/text?page=3&offset=1",
			`{"parts":[{"page":3,"title":"Network","offset":1,"text":"éf"}],"next":null}`},
		{"/api/documents/1/text?page=3&offset=4", `{"parts":[],"next":null}`},
		// A deleted document, and one not yet extracted, hold no text.
		{"/api/documents/2/text", `{"parts":[],"next":null}`},
		{"/api/documents/2/text?page=1", `{"parts":[],"next":null}`},
		{"/api/documents/3/text", `{"parts":[],"next":null}`},
	} {
		res := ana.get(tc.target)
		if res.status != http.StatusOK || string(res.body) != tc.want {
			t.Errorf("GET %s: status %d, body %s; want 200 %s", tc.target, res.status, res.body, tc.want)
		}
	}
	res := ana.get("/api/documents/1/text")
	if got := res.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control %q, want no-store", got)
	}

	for _, q := range []string{
		"page=2",                    // not stored
		"page=4",                    // past the last page
		"page=3&offset=2",           // inside é
		"page=3&offset=5",           // past the end
		"page=1&offset=-1",          // negative
		"page=0",                    // an explicit page below 1
		"page=-1",                   // likewise
		"page=0&offset=0",           // likewise, even at offset 0
		"offset=1",                  // an offset without a page
		"page=x",                    // not a number
		"page=1&offset=x",           // likewise
		"page=",                     // empty
		"page=1&offset=",            // likewise
		"page=1.5",                  // not an integer
		"page=99999999999999999999", // out of range
		"page=01",                   // not canonical
		"page=%2B1",                 // likewise
		"page=1&offset=-0",          // likewise
		"page=1&offset=00",          // likewise
		"offset=00",                 // likewise, without a page
	} {
		res := ana.get("/api/documents/1/text?" + q)
		if msg := wantError(t, "text?"+q, res, http.StatusBadRequest, "bad_request"); msg != positionMessage {
			t.Errorf("text?%s: message %q, want %q", q, msg, positionMessage)
		}
	}
	// An explicit page below 1 is refused even for a document without text.
	res = ana.get("/api/documents/3/text?page=0")
	wantError(t, "waiting text?page=0", res, http.StatusBadRequest, "bad_request")

	for _, id := range []string{"4", "abc", "0", "01"} {
		res := ana.get("/api/documents/" + id + "/text")
		wantError(t, "GET /api/documents/"+id+"/text", res, http.StatusNotFound, "not_found")
	}
	if logs := e.logs.String(); strings.Contains(logs, "document request failed") {
		t.Errorf("a refused read was logged as a fault: %s", logs)
	}
}

// The server caps a read at 1 MiB (ADR 0010 §7): a 3 MiB page comes in
// parts of at most 1,048,576 bytes, each cut at a UTF-8 boundary.
func TestTextRouteCapsAt1MiB(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	if res := ana.upload("big.md", []byte("big")); res.status != http.StatusCreated {
		t.Fatalf("POST: status %d, body %s", res.status, res.body)
	}
	// "é" is 2 bytes and 1 MiB is even, so an odd lead puts the cap
	// inside a character.
	text := "x" + strings.Repeat("é", 3*mib/2)
	e.extracted(1, knowledge.Page{Number: 1, Text: text})

	var got strings.Builder
	target := "/api/documents/1/text"
	for reads := 0; ; reads++ {
		if reads > 4 {
			t.Fatalf("more than 4 reads of a 3 MiB page")
		}
		res := ana.get(target)
		if res.status != http.StatusOK {
			t.Fatalf("GET %s: status %d", target, res.status)
		}
		var body textBody
		decodeStrict(t, target, res.body, &body)
		if len(body.Parts) != 1 {
			t.Fatalf("GET %s: %d parts, want 1", target, len(body.Parts))
		}
		p := body.Parts[0]
		if len(p.Text) > knowledge.MaxTextPart {
			t.Errorf("GET %s: part of %d bytes, want at most %d", target, len(p.Text), knowledge.MaxTextPart)
		}
		if body.Next != nil && len(p.Text) < knowledge.MaxTextPart-1 {
			t.Errorf("GET %s: part of %d bytes before the end, want at least %d",
				target, len(p.Text), knowledge.MaxTextPart-1)
		}
		if !utf8.ValidString(p.Text) {
			t.Errorf("GET %s: part cut inside a character", target)
		}
		if p.Offset != got.Len() {
			t.Errorf("GET %s: offset %d, want %d", target, p.Offset, got.Len())
		}
		got.WriteString(p.Text)
		if body.Next == nil {
			break
		}
		if body.Next.Page != 1 || body.Next.Offset != got.Len() {
			t.Errorf("next %+v, want page 1 offset %d", *body.Next, got.Len())
		}
		target = fmt.Sprintf("/api/documents/1/text?page=%d&offset=%d", body.Next.Page, body.Next.Offset)
	}
	if got.String() != text {
		t.Errorf("the parts joined are %d bytes, not the page's %d", got.Len(), len(text))
	}
}

func TestListHasChunkCount(t *testing.T) {
	e := newEnv(t, 2*mib, 10*mib)
	ana := e.signedIn(anaEmail, anaName)
	for _, name := range []string{"a.md", "b.md"} {
		if res := ana.upload(name, []byte(name)); res.status != http.StatusCreated {
			t.Fatalf("POST %s: status %d, body %s", name, res.status, res.body)
		}
	}
	chunks := e.indexed(1, knowledge.Page{Number: 1, Text: strings.Repeat("word ", 2000)})
	if chunks < 2 {
		t.Fatalf("chunk count %d, want a page of 10,000 bytes in several chunks", chunks)
	}

	counts := map[int64]int64{}
	for _, d := range ana.list().Documents {
		counts[d.ID] = d.ChunkCount
	}
	if want := map[int64]int64{1: chunks, 2: 0}; !maps.Equal(counts, want) {
		t.Errorf("chunk counts %v, want %v", counts, want)
	}
	res := ana.get("/api/documents")
	if !strings.Contains(string(res.body), fmt.Sprintf(`"chunk_count":%d`, chunks)) ||
		!strings.Contains(string(res.body), `"chunk_count":0`) {
		t.Errorf("body %s lacks chunk_count", res.body)
	}
}
