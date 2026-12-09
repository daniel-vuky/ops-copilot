package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
	projectssqlite "github.com/daniel-vuky/ops-copilot/internal/projects/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
	"github.com/daniel-vuky/ops-copilot/internal/stacks/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/stacks/adapters/manifest"
	stackssqlite "github.com/daniel-vuky/ops-copilot/internal/stacks/adapters/sqlite"
)

// testNow is the time of every write, on a whole second.
var testNow = time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

// testTZ is the DISPLAY_TZ the routes return.
const testTZ = "Asia/Ho_Chi_Minh"

// mib is 2^20 bytes, the MB of STACK_MAX_FILE_MB.
const mib = 1 << 20

// fixedClock is a clock.Clock that always returns t.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

// member is a signed-in member, not an admin: every stack route is open to
// any member (ADR 0016 decision 14).
var member = auth.Principal{Email: "mia@example.org", Name: "Mia Example", Role: auth.RoleMember}

// apiMux is the APIMux of these tests: a plain mux, with the Principal put
// in the context by env.serve as the /api guard would.
type apiMux struct{ mux *http.ServeMux }

func (m apiMux) HandleAPI(pattern string, h http.Handler) { m.mux.Handle(pattern, h) }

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

// env is the stack routes on the real service, the SQLite store, the real
// parsers (unless a test gives its own) and a real database.
type env struct {
	t      *testing.T
	db     *platformsqlite.DB
	projs  *projects.Service
	svc    *stacks.Service
	mux    *http.ServeMux
	logs   *logBuffer
	logger *slog.Logger
}

// options change the service of newEnv.
type options struct {
	parser   stacks.Parser
	maxFile  int64
	slotWait time.Duration
}

func newEnv(t *testing.T, o options) *env {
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
	logs := &logBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	projs := projects.NewService(projects.ServiceDeps{
		Repo:         projectssqlite.NewStore(db),
		Tx:           db,
		Clock:        fixedClock{testNow},
		ReceivesMail: func(string) bool { return true },
	})
	if o.parser == nil {
		o.parser = manifest.New()
	}
	svc := stacks.NewService(stacks.ServiceDeps{
		Repo:   stackssqlite.NewStore(db),
		Tx:     db,
		Clock:  fixedClock{testNow},
		Parser: o.parser,
		Projects: func(ctx context.Context, id int64) (bool, error) {
			_, err := projs.Get(ctx, id)
			if errors.Is(err, projects.ErrNotFound) {
				return false, nil
			}
			return err == nil, err
		},
		Logger:       logger,
		MaxFileBytes: o.maxFile,
		SlotWait:     o.slotWait,
	})
	mux := http.NewServeMux()
	httpapi.Register(apiMux{mux}, svc, testTZ)
	return &env{t: t, db: db, projs: projs, svc: svc, mux: mux, logs: logs, logger: logger}
}

// project creates a project named name and returns the path of its stack.
func (e *env) project(name string) string {
	e.t.Helper()
	p, err := e.projs.Create(e.t.Context(), projects.Core{Name: name})
	if err != nil {
		e.t.Fatalf("create project %q: %v", name, err)
	}
	return stackPath(p.ID)
}

// stackPath is the stack route of project id.
func stackPath(id int64) string {
	return "/api/projects/" + strconv.FormatInt(id, 10) + "/stack"
}

// result is a response with its body read.
type result struct {
	status int
	header http.Header
	body   []byte
}

// serve sends req as the member, or with no Principal when anonymous, with
// the test logger in the context, as the request logger middleware would.
func (e *env) serve(req *http.Request, anonymous bool) result {
	e.t.Helper()
	res, err := e.send(req, anonymous)
	if err != nil {
		e.t.Fatalf("read body: %v", err)
	}
	return res
}

// send is serve without the test failure, for other goroutines.
func (e *env) send(req *http.Request, anonymous bool) (result, error) {
	ctx := logging.WithLogger(req.Context(), e.logger)
	if !anonymous {
		ctx = auth.WithPrincipal(ctx, member)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req.WithContext(ctx))
	res := rec.Result()
	body, err := io.ReadAll(res.Body)
	return result{status: res.StatusCode, header: res.Header, body: body}, err
}

// do sends method target with body (none when "") as the member.
func (e *env) do(method, target, body string) result {
	e.t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	return e.serve(httptest.NewRequest(method, target, r), false)
}

// part is one part of a multipart body.
type part struct {
	field    string
	filename string // "" means no filename parameter
	content  []byte
}

// multipartBody returns a multipart/form-data body holding parts, and its
// Content-Type.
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

// uploadRequest is a POST of one file part named filename to path.
func (e *env) uploadRequest(path, filename string, content []byte) *http.Request {
	e.t.Helper()
	body, ct := multipartBody(e.t, part{field: "file", filename: filename, content: content})
	req := httptest.NewRequest(http.MethodPost, path+"/files", body)
	req.Header.Set("Content-Type", ct)
	return req
}

// upload sends one file part named filename to the stack at path.
func (e *env) upload(path, filename string, content []byte) result {
	e.t.Helper()
	return e.serve(e.uploadRequest(path, filename, content), false)
}

// testdata is the fixture directory of internal/stacks/adapters/manifest.
const testdata = "../manifest/testdata"

// fixture reads a parser fixture of internal/stacks/adapters/manifest.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := fs.ReadFile(os.DirFS(testdata), name)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return b
}

// fixtures maps every accepted name to a real fixture of that format.
var fixtures = map[stacks.FileName]string{
	stacks.ComposerLock: "basic-composer.lock",
	stacks.ComposerJSON: "basic-composer.json",
	stacks.PackageLock:  "npm10-package-lock.json",
	stacks.PackageJSON:  "fixture-package.json",
	stacks.PnpmLock:     "pnpm9-pnpm-lock.yaml",
	stacks.YarnLock:     "yarn1-yarn.lock",
	stacks.GoMod:        "basic-go.mod",
	stacks.Requirements: "basic-requirements.txt",
}

// stackJSON is the stack of every answer, as the SPA reads it
// (web/src/api/types.ts).
type stackJSON struct {
	PackageCount int    `json:"package_count"`
	DisplayTZ    string `json:"display_tz"`
	Files        []struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		Ecosystem    string `json:"ecosystem"`
		PackageCount int    `json:"package_count"`
		Guessed      bool   `json:"guessed"`
		UploadedAt   string `json:"uploaded_at"`
	} `json:"files"`
	Packages []struct {
		ID        int64  `json:"id"`
		Ecosystem string `json:"ecosystem"`
		Name      string `json:"name"`
		Version   string `json:"version"`
		Scanned   bool   `json:"scanned"`
	} `json:"packages"`
}

// decodeStack decodes a stack answer that must have status.
func decodeStack(t *testing.T, what string, res result, status int) stackJSON {
	t.Helper()
	if res.status != status {
		t.Fatalf("%s: status %d, want %d; body %s", what, res.status, status, res.body)
	}
	if ct := res.header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("%s: Content-Type %q", what, ct)
	}
	var s stackJSON
	dec := json.NewDecoder(bytes.NewReader(res.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("%s: body %s: %v", what, res.body, err)
	}
	if s.Files == nil || s.Packages == nil {
		t.Errorf("%s: body %s has a null list", what, res.body)
	}
	if s.DisplayTZ != testTZ {
		t.Errorf("%s: display_tz %q, want %q", what, s.DisplayTZ, testTZ)
	}
	return s
}

// errBody is the JSON error envelope of ADR 0007 §6.
type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// wantError checks that res is an error with status and code, with no
// member other than code and message, and returns its message.
func wantError(t *testing.T, what string, res result, status int, code string) string {
	t.Helper()
	if res.status != status {
		t.Fatalf("%s: status %d, want %d; body %s", what, res.status, status, res.body)
	}
	var e errBody
	dec := json.NewDecoder(bytes.NewReader(res.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		t.Fatalf("%s: body %s: %v", what, res.body, err)
	}
	if e.Error.Code != code || e.Error.Message == "" {
		t.Errorf("%s: error %+v, want code %q and a message", what, e.Error, code)
	}
	return e.Error.Message
}

// parsed returns the packages manifest.New gives the fixture of name.
func parsed(t *testing.T, name stacks.FileName, content []byte) []stacks.Package {
	t.Helper()
	pkgs, err := manifest.New().Parse(name, bytes.NewReader(content))
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return pkgs
}

func TestUploadEveryAcceptedName(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")

	total := 0
	for _, name := range stacks.FileNames {
		content := fixture(t, fixtures[name])
		pkgs := parsed(t, name, content)
		guessed := false
		for _, p := range pkgs {
			guessed = guessed || p.Guessed
		}
		s := decodeStack(t, "upload "+string(name), e.upload(path, string(name), content), http.StatusOK)
		total += len(pkgs)
		if s.PackageCount != total {
			t.Errorf("upload %s: package_count %d, want %d", name, s.PackageCount, total)
		}
		var found bool
		for _, f := range s.Files {
			if f.Name != string(name) {
				continue
			}
			found = true
			if f.Ecosystem != string(name.Ecosystem()) || f.PackageCount != len(pkgs) || f.Guessed != guessed ||
				f.UploadedAt != "2026-12-09T09:00:00Z" || f.ID <= 0 {
				t.Errorf("upload %s: file %+v, want ecosystem %s, %d packages, guessed %v, uploaded_at in UTC",
					name, f, name.Ecosystem(), len(pkgs), guessed)
			}
		}
		if !found {
			t.Errorf("upload %s: no such file in %s", name, e.do(http.MethodGet, path, "").body)
		}
	}
	got := decodeStack(t, "GET", e.do(http.MethodGet, path, ""), http.StatusOK)
	if len(got.Files) != len(stacks.FileNames) || got.PackageCount != total {
		t.Errorf("GET: %d files and %d packages, want %d and %d", len(got.Files), got.PackageCount,
			len(stacks.FileNames), total)
	}
}

func TestPackageJSONIsGuessed(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")
	s := decodeStack(t, "upload package.json",
		e.upload(path, "package.json", fixture(t, "fixture-package.json")), http.StatusOK)
	if len(s.Files) != 1 || !s.Files[0].Guessed || s.Files[0].Ecosystem != "npm" {
		t.Errorf("package.json: files %+v, want one guessed npm file", s.Files)
	}
}

func TestUnsupportedName(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")
	content := fixture(t, "basic-go.mod")

	list := "composer.lock, composer.json, package-lock.json, package.json, pnpm-lock.yaml, yarn.lock, go.mod"
	for _, name := range []string{"go.sum", "Package.json", "package.json ", "package.json.bak", "notes.txt"} {
		msg := wantError(t, name, e.upload(path, name, content), http.StatusUnsupportedMediaType, "unsupported_type")
		if !strings.Contains(msg, list) || !strings.Contains(msg, "requirements.txt") {
			t.Errorf("%s: message %q does not list the accepted names", name, msg)
		}
		wantGoSum := name == "go.sum"
		if got := strings.Contains(msg, "go.sum lists modules that are never built; upload go.mod"); got != wantGoSum {
			t.Errorf("%s: message %q; go.sum reason %v, want %v", name, msg, got, wantGoSum)
		}
	}
	// The multipart parser gives the base name of the part's file name, so
	// a name with a directory is the accepted name it ends in.
	s := decodeStack(t, "../package.json", e.upload(path, "../package.json", fixture(t, "fixture-package.json")),
		http.StatusOK)
	if len(s.Files) != 1 || s.Files[0].Name != "package.json" {
		t.Fatalf("../package.json: files %+v, want one package.json", s.Files)
	}
	rm := e.do(http.MethodDelete, path+"/files/"+strconv.FormatInt(s.Files[0].ID, 10), "")
	decodeStack(t, "remove package.json", rm, http.StatusOK)
	// A part without a file name has no accepted name either.
	wantError(t, "no file name", e.upload(path, "", content), http.StatusUnsupportedMediaType, "unsupported_type")
	if s := decodeStack(t, "GET", e.do(http.MethodGet, path, ""), http.StatusOK); len(s.Files) != 0 {
		t.Errorf("after refused names: files %+v, want none", s.Files)
	}
}

func TestReuploadReplacesAndRefusalKeeps(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")

	first := decodeStack(t, "npm 6", e.upload(path, "package-lock.json", fixture(t, "npm6-package-lock.json")),
		http.StatusOK)
	small := []byte(`{"name":"app","lockfileVersion":3,"packages":{"":{"name":"app"},` +
		`"node_modules/left-pad":{"version":"1.3.0"}}}`)
	second := decodeStack(t, "re-upload", e.upload(path, "package-lock.json", small), http.StatusOK)
	if len(second.Files) != 1 || second.Files[0].PackageCount != 1 || second.PackageCount != 1 ||
		second.Files[0].ID == first.Files[0].ID {
		t.Fatalf("re-upload: %+v, want one new file of one package in place of %+v", second, first)
	}

	// A re-upload the parser refuses keeps the file and its packages
	// (Review Focus 4).
	for _, bad := range [][]byte{
		[]byte(`{"lockfileVersion":4,"packages":{}}`),
		[]byte("not json"),
		fixture(t, "yarn1-yarn.lock"),
	} {
		res := e.upload(path, "package-lock.json", bad)
		wantError(t, "refused re-upload", res, http.StatusBadRequest, "bad_request")
		got := decodeStack(t, "GET", e.do(http.MethodGet, path, ""), http.StatusOK)
		if len(got.Files) != 1 || got.Files[0].ID != second.Files[0].ID || got.PackageCount != 1 {
			t.Errorf("after a refused re-upload: %+v, want %+v", got, second)
		}
	}
	msg := wantError(t, "version 4", e.upload(path, "package-lock.json", []byte(`{"lockfileVersion":4}`)),
		http.StatusBadRequest, "bad_request")
	if msg != stacks.ReasonUnsupportedVersion {
		t.Errorf("version 4: message %q, want %q", msg, stacks.ReasonUnsupportedVersion)
	}
	msg = wantError(t, "line", e.upload(path, "requirements.txt", []byte("flask\n%%%\n")),
		http.StatusBadRequest, "bad_request")
	if !strings.HasSuffix(msg, " (line 2)") {
		t.Errorf("requirements line 2: message %q, want the line", msg)
	}
}

func TestRemoveFile(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")
	other := e.project("Orders")
	s := decodeStack(t, "upload", e.upload(path, "go.mod", fixture(t, "basic-go.mod")), http.StatusOK)
	o := decodeStack(t, "upload other", e.upload(other, "go.mod", fixture(t, "basic-go.mod")), http.StatusOK)
	id := strconv.FormatInt(s.Files[0].ID, 10)

	// A file of another project is not found.
	wantError(t, "other project's file", e.do(http.MethodDelete, other+"/files/"+id, ""),
		http.StatusNotFound, "not_found")
	for _, bad := range []string{"0", "01", "-1", "+1", "abc", "99999999999999999999", "999"} {
		wantError(t, "file id "+bad, e.do(http.MethodDelete, path+"/files/"+bad, ""),
			http.StatusNotFound, "not_found")
	}

	got := decodeStack(t, "remove", e.do(http.MethodDelete, path+"/files/"+id, ""), http.StatusOK)
	if len(got.Files) != 0 || got.PackageCount != 0 {
		t.Errorf("after remove: %+v, want an empty stack", got)
	}
	wantError(t, "remove again", e.do(http.MethodDelete, path+"/files/"+id, ""), http.StatusNotFound, "not_found")
	if kept := decodeStack(t, "GET other", e.do(http.MethodGet, other, ""), http.StatusOK); kept.PackageCount !=
		o.PackageCount {
		t.Errorf("other project: %+v, want unchanged %+v", kept, o)
	}
}

func TestHandEntries(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")

	s := decodeStack(t, "add npm", e.do(http.MethodPost, path+"/packages",
		`{"ecosystem":"npm","name":" left-pad ","version":"1.3.0"}`), http.StatusCreated)
	if len(s.Packages) != 1 || s.Packages[0].Name != "left-pad" || s.Packages[0].Version != "1.3.0" ||
		s.Packages[0].Ecosystem != "npm" || !s.Packages[0].Scanned || s.PackageCount != 1 {
		t.Fatalf("add npm: %+v", s)
	}
	s = decodeStack(t, "add Other", e.do(http.MethodPost, path+"/packages",
		`{"ecosystem":"Other","name":"nginx web server","version":"1.25"}`), http.StatusCreated)
	var other int64
	for _, p := range s.Packages {
		if p.Ecosystem == "Other" {
			other = p.ID
			if p.Scanned {
				t.Errorf("Other entry %+v: scanned, want false", p)
			}
		}
	}
	if other == 0 || s.PackageCount != 2 {
		t.Fatalf("add Other: %+v", s)
	}

	msg := wantError(t, "duplicate", e.do(http.MethodPost, path+"/packages",
		`{"ecosystem":"npm","name":"left-pad","version":"1.3.0"}`), http.StatusConflict, "duplicate")
	if msg != "that package and version are already listed" {
		t.Errorf("duplicate: message %q", msg)
	}
	wantError(t, "invalid entry", e.do(http.MethodPost, path+"/packages",
		`{"ecosystem":"npm","name":"left pad","version":"1.3.0"}`), http.StatusBadRequest, "bad_request")
	wantError(t, "unknown ecosystem", e.do(http.MethodPost, path+"/packages",
		`{"ecosystem":"NPM","name":"left-pad","version":"1.3.0"}`), http.StatusBadRequest, "bad_request")

	for _, body := range []string{
		``,
		`null`,
		`[]`,
		`{}`,
		`{"ecosystem":"npm","name":"a"}`,
		`{"ecosystem":"npm","name":"a","version":null}`,
		`{"ecosystem":"npm","name":"a","version":1}`,
		`{"ecosystem":"npm","name":"a","version":"1","extra":"x"}`,
		`{"ecosystem":"npm","name":"a","version":"1","name":"b"}`,
		`{"Ecosystem":"npm","name":"a","version":"1"}`,
		`{"ecosystem":"npm","name":"a","version":"1"} {}`,
		`{"ecosystem":"npm","name":"a","version":"1"`,
	} {
		wantError(t, "body "+body, e.do(http.MethodPost, path+"/packages", body), http.StatusBadRequest,
			"bad_request")
	}
	big := `{"ecosystem":"npm","name":"a","version":"` + strings.Repeat("1", stacks.MaxHandBody) + `"}`
	wantError(t, "body over 4 KiB", e.do(http.MethodPost, path+"/packages", big), http.StatusRequestEntityTooLarge,
		"too_large")
	// Exactly 4 KiB is read; over the bound by one byte is not.
	pad := strings.Repeat(" ", stacks.MaxHandBody-len(`{"ecosystem":"npm","name":"b","version":"1.0.0"}`))
	at := `{"ecosystem":"npm","name":"b","version":"1.0.0"}` + pad
	decodeStack(t, "body of 4 KiB", e.do(http.MethodPost, path+"/packages", at), http.StatusCreated)
	wantError(t, "body of 4 KiB + 1", e.do(http.MethodPost, path+"/packages", at+" "),
		http.StatusRequestEntityTooLarge, "too_large")

	s = decodeStack(t, "remove Other", e.do(http.MethodDelete,
		path+"/packages/"+strconv.FormatInt(other, 10), ""), http.StatusOK)
	for _, p := range s.Packages {
		if p.ID == other {
			t.Errorf("after remove: %+v still listed", p)
		}
	}
	wantError(t, "remove again", e.do(http.MethodDelete, path+"/packages/"+strconv.FormatInt(other, 10), ""),
		http.StatusNotFound, "not_found")
	wantError(t, "remove bad id", e.do(http.MethodDelete, path+"/packages/01", ""), http.StatusNotFound,
		"not_found")
}

func TestTooManyHandEntries(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")
	for i := range stacks.MaxHandEntries {
		body := `{"ecosystem":"npm","name":"p` + strconv.Itoa(i) + `","version":"1.0.0"}`
		if res := e.do(http.MethodPost, path+"/packages", body); res.status != http.StatusCreated {
			t.Fatalf("entry %d: status %d, body %s", i, res.status, res.body)
		}
	}
	msg := wantError(t, "entry 501", e.do(http.MethodPost, path+"/packages",
		`{"ecosystem":"npm","name":"last","version":"1.0.0"}`), http.StatusBadRequest, "bad_request")
	if msg != "a project can list at most 500 packages by hand" {
		t.Errorf("entry 501: message %q", msg)
	}
}

func TestProjectIDs(t *testing.T) {
	e := newEnv(t, options{})
	e.project("Payments")
	content := fixture(t, "basic-go.mod")
	for _, id := range []string{"0", "01", "-2", "+2", "abc", "2.0", "99999999999999999999", "999"} {
		base := "/api/projects/" + id + "/stack"
		wantError(t, "GET "+id, e.do(http.MethodGet, base, ""), http.StatusNotFound, "not_found")
		wantError(t, "upload "+id, e.upload(base, "go.mod", content), http.StatusNotFound, "not_found")
		wantError(t, "add "+id, e.do(http.MethodPost, base+"/packages",
			`{"ecosystem":"npm","name":"a","version":"1.0.0"}`), http.StatusNotFound, "not_found")
		wantError(t, "remove file "+id, e.do(http.MethodDelete, base+"/files/1", ""), http.StatusNotFound,
			"not_found")
		wantError(t, "remove package "+id, e.do(http.MethodDelete, base+"/packages/1", ""),
			http.StatusNotFound, "not_found")
	}
}

func TestUnassigned(t *testing.T) {
	e := newEnv(t, options{})
	path := stackPath(projects.UnassignedID)
	s := decodeStack(t, "GET", e.do(http.MethodGet, path, ""), http.StatusOK)
	if s.PackageCount != 0 || len(s.Files) != 0 || len(s.Packages) != 0 {
		t.Errorf("GET Unassigned: %+v, want an empty stack", s)
	}
	const want = "the Unassigned project has no stack"
	for what, res := range map[string]result{
		"upload":         e.upload(path, "go.mod", fixture(t, "basic-go.mod")),
		"add":            e.do(http.MethodPost, path+"/packages", `{"ecosystem":"npm","name":"a","version":"1.0.0"}`),
		"remove file":    e.do(http.MethodDelete, path+"/files/1", ""),
		"remove package": e.do(http.MethodDelete, path+"/packages/1", ""),
	} {
		if msg := wantError(t, what, res, http.StatusBadRequest, "bad_request"); msg != want {
			t.Errorf("%s: message %q, want %q", what, msg, want)
		}
	}
}

// failingReader fails the test when the body is read.
type failingReader struct{ t *testing.T }

func (f failingReader) Read([]byte) (int, error) {
	f.t.Error("the body was read")
	return 0, io.ErrUnexpectedEOF
}

func TestSizeLimits(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")
	if e.svc.MaxFileBytes() != 10*mib {
		t.Fatalf("MaxFileBytes %d, want the 10 MB default", e.svc.MaxFileBytes())
	}
	const want = "larger than the 10 MB limit for one stack file"

	// A declared length over the bound is refused before the body is read.
	_, ct := multipartBody(t)
	req := httptest.NewRequest(http.MethodPost, path+"/files", failingReader{t})
	req.Header.Set("Content-Type", ct)
	req.ContentLength = 10*mib + stacks.BodySlack + 1
	if msg := wantError(t, "declared", e.serve(req, false), http.StatusRequestEntityTooLarge, "too_large"); msg != want {
		t.Errorf("declared: message %q, want %q", msg, want)
	}

	// A part of 10 MB + 1 byte, read to its end as comments, is refused
	// while read; a chunked body declares no length.
	body := bytes.Repeat([]byte("# a comment line of requirements\n"), 10*mib/33+1)
	body = body[:10*mib+1]
	req = e.uploadRequest(path, "requirements.txt", body)
	req.Body = io.NopCloser(io.MultiReader(req.Body))
	req.ContentLength = -1
	if msg := wantError(t, "10 MB + 1", e.serve(req, false), http.StatusRequestEntityTooLarge,
		"too_large"); msg != want {
		t.Errorf("10 MB + 1: message %q, want %q", msg, want)
	}
	// Exactly 10 MB is read.
	decodeStack(t, "10 MB", e.upload(path, "requirements.txt", body[:10*mib]), http.StatusOK)
}

// swallowingParser never reads the file and refuses it whatever it holds,
// as a parser that broke the stacks.Parser contract would.
type swallowingParser struct{}

func (swallowingParser) Parse(stacks.FileName, io.Reader) ([]stacks.Package, error) {
	return nil, &stacks.ParseError{Reason: stacks.ReasonInvalidJSON}
}

// readingParser reads r to its end, then refuses the file whatever the
// read gave.
type readingParser struct{}

func (readingParser) Parse(_ stacks.FileName, r io.Reader) ([]stacks.Package, error) {
	_, _ = io.Copy(io.Discard, r)
	return nil, &stacks.ParseError{Reason: stacks.ReasonInvalidJSON}
}

// The answer to a failed upload is the part over the limit first, then the
// body's own failure, then the service's error (ADR 0016 decision 9).
func TestUploadErrorPrecedence(t *testing.T) {
	const maxFile = 64 << 10
	e := newEnv(t, options{parser: readingParser{}, maxFile: maxFile})
	path := e.project("Payments")

	// Over the limit: 413, not the parser's 400.
	wantError(t, "over the limit", e.upload(path, "go.mod", bytes.Repeat([]byte("a"), maxFile+1)),
		http.StatusRequestEntityTooLarge, "too_large")
	// Cut short: the body's 400 malformed, not the parser's reason.
	body, ct := multipartBody(t, part{field: "file", filename: "go.mod", content: []byte("module x\n")})
	req := httptest.NewRequest(http.MethodPost, path+"/files", bytes.NewReader(body.Bytes()[:body.Len()-20]))
	req.Header.Set("Content-Type", ct)
	if msg := wantError(t, "cut short", e.serve(req, false), http.StatusBadRequest, "bad_request"); msg !=
		"send one file, in a multipart part named file" {
		t.Errorf("cut short: message %q, want the upload's", msg)
	}
	// Nothing failed but the parser: its reason.
	if msg := wantError(t, "refused", e.upload(path, "go.mod", []byte("module x\n")), http.StatusBadRequest,
		"bad_request"); msg != stacks.ReasonInvalidJSON {
		t.Errorf("refused: message %q, want the parser's", msg)
	}

	// A parser that never reads gets its own refusal, whatever the body.
	e = newEnv(t, options{parser: swallowingParser{}, maxFile: maxFile})
	path = e.project("Payments")
	if msg := wantError(t, "unread", e.upload(path, "go.mod", bytes.Repeat([]byte("a"), maxFile+1)),
		http.StatusBadRequest, "bad_request"); msg != stacks.ReasonInvalidJSON {
		t.Errorf("unread: message %q, want the parser's", msg)
	}
}

func TestMalformedUploads(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")

	// Not multipart.
	req := httptest.NewRequest(http.MethodPost, path+"/files", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	wantError(t, "not multipart", e.serve(req, false), http.StatusBadRequest, "bad_request")
	// No part named file.
	body, ct := multipartBody(t, part{field: "other", filename: "go.mod", content: []byte("module x\n")})
	req = httptest.NewRequest(http.MethodPost, path+"/files", body)
	req.Header.Set("Content-Type", ct)
	wantError(t, "no file part", e.serve(req, false), http.StatusBadRequest, "bad_request")
	// A body cut short inside the file part.
	body, ct = multipartBody(t, part{field: "file", filename: "go.mod", content: fixture(t, "basic-go.mod")})
	cut := body.Bytes()[:body.Len()-60]
	req = httptest.NewRequest(http.MethodPost, path+"/files", bytes.NewReader(cut))
	req.Header.Set("Content-Type", ct)
	wantError(t, "cut short", e.serve(req, false), http.StatusBadRequest, "bad_request")
	if s := decodeStack(t, "GET", e.do(http.MethodGet, path, ""), http.StatusOK); len(s.Files) != 0 {
		t.Errorf("after malformed uploads: %+v, want none stored", s.Files)
	}
}

// stalledReader fails as a body read past the read deadline of ADR 0009 §2
// does.
type stalledReader struct{}

func (stalledReader) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

// A body that stops arriving answers 400 with its own message on both
// routes that read a body (ADR 0009 §2), and stores nothing.
func TestStalledBody(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")
	const msgStalled = "the upload took too long or stopped arriving; try again"

	// Before the part header: refused by the adapter, which logs it.
	_, ct := multipartBody(t)
	req := httptest.NewRequest(http.MethodPost, path+"/files", stalledReader{})
	req.Header.Set("Content-Type", ct)
	req.ContentLength = -1
	start := len(e.logs.String())
	if msg := wantError(t, "before the part", e.serve(req, false), http.StatusBadRequest,
		"bad_request"); msg != msgStalled {
		t.Errorf("before the part: message %q, want %q", msg, msgStalled)
	}
	if logged := e.logs.String()[start:]; strings.Count(logged, "\n") != 1 ||
		!strings.Contains(logged, `"level":"INFO"`) || !strings.Contains(logged, `"outcome":"stalled"`) {
		t.Errorf("before the part: logged %q, want one info line with outcome stalled", logged)
	}

	// Inside a go.mod part: the service's read fails, and the answer is the
	// body's, not a fault.
	body, ct := multipartBody(t, part{field: "file", filename: "go.mod", content: fixture(t, "basic-go.mod")})
	head := body.Bytes()[:body.Len()-80]
	req = httptest.NewRequest(http.MethodPost, path+"/files", io.MultiReader(bytes.NewReader(head), stalledReader{}))
	req.Header.Set("Content-Type", ct)
	req.ContentLength = -1
	start = len(e.logs.String())
	if msg := wantError(t, "inside the part", e.serve(req, false), http.StatusBadRequest,
		"bad_request"); msg != msgStalled {
		t.Errorf("inside the part: message %q, want %q", msg, msgStalled)
	}
	if logged := e.logs.String()[start:]; strings.Contains(logged, `"level":"ERROR"`) ||
		!strings.Contains(logged, `"outcome":"unreadable"`) {
		t.Errorf("inside the part: logged %q, want the service's unreadable line and no error line", logged)
	}
	if s := decodeStack(t, "GET", e.do(http.MethodGet, path, ""), http.StatusOK); len(s.Files) != 0 {
		t.Errorf("after stalled uploads: files %+v, want none", s.Files)
	}

	// A hand entry's body.
	req = httptest.NewRequest(http.MethodPost, path+"/packages", stalledReader{})
	req.ContentLength = -1
	if msg := wantError(t, "hand entry", e.serve(req, false), http.StatusBadRequest,
		"bad_request"); msg != "the request took too long or stopped arriving; try again" {
		t.Errorf("hand entry: message %q", msg)
	}
	if s := decodeStack(t, "GET", e.do(http.MethodGet, path, ""), http.StatusOK); len(s.Packages) != 0 {
		t.Errorf("after a stalled hand entry: packages %+v, want none", s.Packages)
	}
}

func TestOutsideTheGuard(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")
	req := httptest.NewRequest(http.MethodGet, path, nil)
	wantError(t, "no principal", e.serve(req, true), http.StatusInternalServerError, "internal")
	wantError(t, "no principal upload", e.serve(e.uploadRequest(path, "go.mod", []byte("module x\n")), true),
		http.StatusInternalServerError, "internal")
}

// blockingParser blocks every parse of a go.mod until release is closed,
// telling entered first; other names go to manifest.New.
type blockingParser struct {
	entered chan struct{}
	release chan struct{}
}

func (b blockingParser) Parse(name stacks.FileName, r io.Reader) ([]stacks.Package, error) {
	if name == stacks.GoMod {
		b.entered <- struct{}{}
		<-b.release
	}
	return manifest.New().Parse(name, r)
}

func TestBusy(t *testing.T) {
	bp := blockingParser{entered: make(chan struct{}, stacks.ParseSlots), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(bp.release) }) }
	var wg sync.WaitGroup
	e := newEnv(t, options{parser: bp, slotWait: 50 * time.Millisecond})
	// Registered after newEnv, so it runs before the database closes:
	// the holders are released and waited for even when the test fails
	// first.
	t.Cleanup(func() {
		release()
		wg.Wait()
	})
	path := e.project("Payments")
	before := decodeStack(t, "upload", e.upload(path, "package.json", fixture(t, "fixture-package.json")),
		http.StatusOK)

	// Two go.mod uploads hold both slots.
	results := make([]result, stacks.ParseSlots)
	for i := range stacks.ParseSlots {
		other := e.project("Holder " + strconv.Itoa(i))
		req := e.uploadRequest(other, "go.mod", fixture(t, "basic-go.mod"))
		wg.Go(func() { results[i], _ = e.send(req, false) })
	}
	for range stacks.ParseSlots {
		<-bp.entered
	}

	// A third upload waits SlotWait, then answers 503 busy with the
	// Retry-After of ADR 0016 decision 9, and keeps the old file
	// (Review Focus 3).
	res := e.upload(path, "package.json", []byte(`{"dependencies":{"left-pad":"1.3.0"}}`))
	msg := wantError(t, "third upload", res, http.StatusServiceUnavailable, "busy")
	if msg != "the server is busy reading other stack files; try again in a few seconds" {
		t.Errorf("busy: message %q", msg)
	}
	if ra := res.header.Get("Retry-After"); ra != "5" {
		t.Errorf("busy: Retry-After %q, want 5", ra)
	}
	release()
	wg.Wait()
	for i, r := range results {
		decodeStack(t, "holder "+strconv.Itoa(i), r, http.StatusOK)
	}
	after := decodeStack(t, "GET", e.do(http.MethodGet, path, ""), http.StatusOK)
	if len(after.Files) != 1 || after.Files[0].ID != before.Files[0].ID ||
		after.PackageCount != before.PackageCount {
		t.Errorf("after busy: %+v, want the old file %+v", after, before)
	}
}

// boundary matches name as a whole token, not inside a longer name, so
// the package "ms" is not found in "msg".
func boundary(name string) *regexp.Regexp {
	const notName = `[^A-Za-z0-9@/._-]`
	return regexp.MustCompile(`(^|` + notName + `)` + regexp.QuoteMeta(name) + `($|` + notName + `)`)
}

// leaks returns the first of secrets that s holds as a whole token, or "".
func leaks(s string, secrets []string) string {
	for _, sec := range secrets {
		if boundary(sec).MatchString(s) {
			return sec
		}
	}
	return ""
}

// TestNoPackageDataInLogsOrErrors uploads every fixture, under its own
// name and refused under another, and under a client file name of its
// own: the captured log lines and the error bodies hold no package name
// or dotted version from any fixture, and not the client's file name
// (ADR 0016 decision 15; Review Focus 5).
func TestNoPackageDataInLogsOrErrors(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")

	entries, err := os.ReadDir(testdata)
	if err != nil {
		t.Fatalf("read testdata: %v", err)
	}
	// own is the accepted name each fixture's own suffix calls for.
	own := func(file string) (stacks.FileName, bool) {
		for _, n := range stacks.FileNames {
			if strings.HasSuffix(file, string(n)) {
				return n, true
			}
		}
		switch {
		case strings.HasPrefix(file, "pnpm"):
			return stacks.PnpmLock, true
		}
		return "", false
	}
	const clientName = "leaky-client-name"
	secrets := []string{clientName}
	var errorBodies []string
	for _, ent := range entries {
		name, ok := own(ent.Name())
		if !ok || ent.IsDir() {
			continue
		}
		content := fixture(t, ent.Name())
		pkgs, err := manifest.New().Parse(name, bytes.NewReader(content))
		for _, p := range pkgs {
			secrets = append(secrets, p.Name)
			if strings.Contains(p.Version, ".") {
				secrets = append(secrets, p.Version)
			}
		}
		if res := e.upload(path, string(name), content); err == nil {
			decodeStack(t, "upload "+ent.Name(), res, http.StatusOK)
		} else {
			// A fixture the parsers refuse, such as a pnpm file with an
			// alias.
			wantError(t, "upload "+ent.Name(), res, http.StatusBadRequest, "bad_request")
			errorBodies = append(errorBodies, string(res.body))
		}
		// The same bytes under every other name; most are refused.
		for _, other := range stacks.FileNames {
			if other == name {
				continue
			}
			if res := e.upload(path, string(other), content); res.status != http.StatusOK {
				errorBodies = append(errorBodies, string(res.body))
			}
		}
		res := e.upload(path, clientName+"-"+ent.Name(), content)
		wantError(t, "client name", res, http.StatusUnsupportedMediaType, "unsupported_type")
		errorBodies = append(errorBodies, string(res.body))
	}
	// The check itself finds a name as a token, and only as one.
	if leaks("refused: react", secrets) != "react" || leaks(`{"msg":"stacks: upload"}`, secrets) != "" {
		t.Fatalf("leaks does not find names as tokens")
	}
	if len(errorBodies) < 20 {
		t.Fatalf("only %d refusals; the test refuses too little", len(errorBodies))
	}
	for _, b := range errorBodies {
		if sec := leaks(b, secrets); sec != "" {
			t.Errorf("error body %s holds %q", b, sec)
		}
	}
	lines := strings.Split(strings.TrimSpace(e.logs.String()), "\n")
	if len(lines) < len(errorBodies) {
		t.Fatalf("%d log lines for %d refusals", len(lines), len(errorBodies))
	}
	for _, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		for k, v := range m {
			s, ok := v.(string)
			if !ok || k == "time" {
				continue
			}
			if sec := leaks(s, secrets); sec != "" {
				t.Errorf("log line %s: %s holds %q", line, k, sec)
			}
		}
	}
}

// TestRefusalLogging checks the handler's own log lines: one info line,
// with the project and a fixed outcome, for each refusal that never
// reaches a service method, and none of its own for what the service
// logs.
func TestRefusalLogging(t *testing.T) {
	e := newEnv(t, options{})
	path := e.project("Payments")
	id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/projects/"), "/stack")

	_, ct := multipartBody(t)
	declared := httptest.NewRequest(http.MethodPost, path+"/files", failingReader{t})
	declared.Header.Set("Content-Type", ct)
	declared.ContentLength = 20 * mib
	notMultipart := httptest.NewRequest(http.MethodPost, path+"/files", strings.NewReader("x"))
	notMultipart.Header.Set("Content-Type", "text/plain")
	stalled := httptest.NewRequest(http.MethodPost, path+"/files", stalledReader{})
	stalled.Header.Set("Content-Type", ct)
	stalled.ContentLength = -1

	for _, tc := range []struct {
		what    string
		req     *http.Request
		outcome string
	}{
		{"415", e.uploadRequest(path, "go.sum", []byte("x")), "unsupported_type"},
		{"declared 413", declared, "too_large"},
		{"malformed", notMultipart, "malformed"},
		{"stalled", stalled, "stalled"},
		{"unknown project", e.uploadRequest("/api/projects/999/stack", "go.mod", []byte("x")), "not_found"},
		{"Unassigned", e.uploadRequest(stackPath(projects.UnassignedID), "go.mod", []byte("x")), "unassigned"},
	} {
		start := len(e.logs.String())
		e.serve(tc.req, false)
		logged := strings.TrimSpace(e.logs.String()[start:])
		if strings.Count(logged, "\n") != 0 || logged == "" {
			t.Errorf("%s: logged %q, want one line", tc.what, logged)
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(logged), &m); err != nil {
			t.Fatalf("%s: log line %q: %v", tc.what, logged, err)
		}
		if m["level"] != "INFO" || m["outcome"] != tc.outcome {
			t.Errorf("%s: log line %s, want info with outcome %s", tc.what, logged, tc.outcome)
		}
		if tc.what != "unknown project" && tc.what != "Unassigned" {
			if got, _ := m["project_id"].(float64); strconv.FormatFloat(got, 'f', -1, 64) != id {
				t.Errorf("%s: log line %s, want project_id %s", tc.what, logged, id)
			}
		}
	}

	// A parse refusal reaches the service, which logs it once.
	start := len(e.logs.String())
	e.upload(path, "package-lock.json", []byte("not json"))
	if n := strings.Count(e.logs.String()[start:], "\n"); n != 1 {
		t.Errorf("parse refusal: %d log lines, want the service's one: %s", n, e.logs.String()[start:])
	}
}
