package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
	"github.com/daniel-vuky/ops-copilot/internal/projects/adapters/httpapi"
	projectssqlite "github.com/daniel-vuky/ops-copilot/internal/projects/adapters/sqlite"
)

// testNow is the time of every write, on a whole second.
var testNow = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// fixedClock is a clock.Clock that always returns t.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

// The people of these tests. Only example domains appear here.
var (
	member = auth.Principal{Email: "mia@example.org", Name: "Mia Example", Role: auth.RoleMember}
	admin  = auth.Principal{Email: "ops@example.com", Name: "Ops Example", Role: auth.RoleAdmin}
)

// receivesMail admits ops@example.com and anyone at example.org, as an
// allowlist with ALLOWED_EMAILS=ops@example.com and
// ALLOWED_DOMAINS=example.org would.
func receivesMail(email string) bool {
	return email == "ops@example.com" || strings.HasSuffix(email, "@example.org")
}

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

// env is the project routes on the real service and a real database.
type env struct {
	t      *testing.T
	db     *platformsqlite.DB
	svc    *projects.Service
	mux    *http.ServeMux
	logs   *logBuffer
	logger *slog.Logger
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
	// Close is idempotent, so a test may close db early to make the
	// store fail.
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	svc := projects.NewService(projects.ServiceDeps{
		Repo:         projectssqlite.NewStore(db),
		Tx:           db,
		Clock:        fixedClock{testNow},
		ReceivesMail: receivesMail,
	})
	mux := http.NewServeMux()
	httpapi.Register(apiMux{mux}, svc)
	logs := &logBuffer{}
	return &env{
		t:      t,
		db:     db,
		svc:    svc,
		mux:    mux,
		logs:   logs,
		logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
}

// result is a response with its body read.
type result struct {
	status int
	header http.Header
	body   []byte
}

// errBody is the JSON error envelope with the members this adapter adds.
type errBody struct {
	Error struct {
		Code    string  `json:"code"`
		Message string  `json:"message"`
		Field   *string `json:"field"`
		Entry   *string `json:"entry"`
	} `json:"error"`
}

// serve sends req as p (no Principal when p is nil) with the test logger in
// the context, as the request logger middleware would.
func (e *env) serve(p *auth.Principal, req *http.Request) result {
	e.t.Helper()
	ctx := logging.WithLogger(req.Context(), e.logger)
	if p != nil {
		ctx = auth.WithPrincipal(ctx, *p)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req.WithContext(ctx))
	res := rec.Result()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatalf("read body: %v", err)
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

// create creates a project as a member through the API and returns it.
func (e *env) create(name string, apps, groups []string) projectJSON {
	e.t.Helper()
	res := e.do(&member, http.MethodPost, "/api/projects", coreBody(name, apps, groups))
	if res.status != http.StatusCreated {
		e.t.Fatalf("create %q: status %d, body %s", name, res.status, res.body)
	}
	return decode[projectJSON](e.t, res)
}

// projectJSON is the project of the answers, as the SPA reads it.
type projectJSON struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	Builtin        bool     `json:"builtin"`
	NewRelicApps   []string `json:"newrelic_apps"`
	ResourceGroups []string `json:"resource_groups"`
	Repositories   []string `json:"repositories"`
	Recipients     []string `json:"recipients"`
	CreatedAt      string   `json:"created_at"`
	UpdatedAt      string   `json:"updated_at"`
}

// summaryJSON is one project of GET /api/projects.
type summaryJSON struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	Builtin            bool   `json:"builtin"`
	NewRelicAppCount   int    `json:"newrelic_app_count"`
	ResourceGroupCount int    `json:"resource_group_count"`
	RepositoryCount    int    `json:"repository_count"`
	RecipientCount     int    `json:"recipient_count"`
	AlertCount         int    `json:"alert_count"`
}

// coreBody is the JSON of a create or core update; a nil list is sent as
// [].
func coreBody(name string, apps, groups []string) string {
	b, _ := json.Marshal(map[string]any{"name": name, "newrelic_apps": list(apps), "resource_groups": list(groups)})
	return string(b)
}

// listBody is the JSON of a repositories or recipients update; a nil list
// is sent as [].
func listBody(field string, values []string) string {
	b, _ := json.Marshal(map[string]any{field: list(values)})
	return string(b)
}

// list returns s, or an empty list for nil.
func list(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// decode reads res's JSON body as T, failing the test on error.
func decode[T any](t *testing.T, res result) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(res.body, &v); err != nil {
		t.Fatalf("decode %T: %v; body %s", v, err, res.body)
	}
	return v
}

// wantError checks that res is the JSON error envelope with status and
// code, and returns it.
func wantError(t *testing.T, res result, status int, code string) errBody {
	t.Helper()
	if res.status != status {
		t.Fatalf("status = %d, want %d; body %s", res.status, status, res.body)
	}
	if ct := res.header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	b := decode[errBody](t, res)
	if b.Error.Code != code {
		t.Errorf("code = %q, want %q; body %s", b.Error.Code, code, res.body)
	}
	if b.Error.Message == "" {
		t.Errorf("empty message; body %s", res.body)
	}
	return b
}

func TestListUnassignedFirstWithCounts(t *testing.T) {
	e := newEnv(t)
	e.create("zeta", []string{"zeta-api", "zeta-web"}, []string{"rg-zeta"})
	alpha := e.create("Alpha", nil, nil)
	if res := e.do(&admin, http.MethodPut, fmt.Sprintf("/api/projects/%d/repositories", alpha.ID),
		listBody("repositories", []string{"acme/alpha"})); res.status != http.StatusOK {
		t.Fatalf("set repositories: %d %s", res.status, res.body)
	}
	if res := e.do(&admin, http.MethodPut, "/api/projects/1/recipients",
		listBody("recipients", []string{"ops@example.com", "a@example.org"})); res.status != http.StatusOK {
		t.Fatalf("set recipients: %d %s", res.status, res.body)
	}

	res := e.do(&member, http.MethodGet, "/api/projects", "")
	if res.status != http.StatusOK {
		t.Fatalf("status = %d; body %s", res.status, res.body)
	}
	got := decode[struct {
		Projects []summaryJSON `json:"projects"`
	}](t, res).Projects
	want := []summaryJSON{
		{ID: 1, Name: "Unassigned", Builtin: true, RecipientCount: 2},
		{ID: alpha.ID, Name: "Alpha", RepositoryCount: 1},
		{ID: alpha.ID - 1, Name: "zeta", NewRelicAppCount: 2, ResourceGroupCount: 1},
	}
	if !slices.Equal(got, want) {
		t.Errorf("projects = %+v, want %+v", got, want)
	}
}

func TestListAlertCount(t *testing.T) {
	e := newEnv(t)
	shop := e.create("Shop", nil, nil)
	for i, project := range []int64{projects.UnassignedID, projects.UnassignedID, shop.ID} {
		err := e.db.Write(t.Context(), func(ctx context.Context) error {
			q, err := e.db.WriteTx(ctx)
			if err != nil {
				return err
			}
			_, err = q.ExecContext(ctx, `INSERT INTO investigations
				(project_id, source, dedupe_key, severity, title, incident_ref, opened_at, last_event_at)
				VALUES (?, 'newrelic', printf('%064d', ?), 'high', 'High error rate', 'ref', 0, 0)`, project, i)
			return err
		})
		if err != nil {
			t.Fatalf("insert investigation: %v", err)
		}
	}
	e.create("Quiet", nil, nil)

	res := e.do(&member, http.MethodGet, "/api/projects", "")
	if res.status != http.StatusOK {
		t.Fatalf("status = %d; body %s", res.status, res.body)
	}
	raw := decode[struct {
		Projects []map[string]json.RawMessage `json:"projects"`
	}](t, res).Projects
	want := map[string]string{"Unassigned": "2", "Shop": "1", "Quiet": "0"}
	if len(raw) != len(want) {
		t.Fatalf("projects = %s", res.body)
	}
	for _, p := range raw {
		var name string
		if err := json.Unmarshal(p["name"], &name); err != nil {
			t.Fatalf("name: %v; body %s", err, res.body)
		}
		got, ok := p["alert_count"]
		if !ok {
			t.Errorf("project %q has no alert_count; body %s", name, res.body)
			continue
		}
		if string(got) != want[name] {
			t.Errorf("project %q alert_count = %s, want %s", name, got, want[name])
		}
	}
}

func TestListNeverNull(t *testing.T) {
	e := newEnv(t)
	res := e.do(&member, http.MethodGet, "/api/projects", "")
	if !bytes.Contains(res.body, []byte(`"projects":[{`)) {
		t.Errorf("body = %s", res.body)
	}
}

func TestCreateAsMember(t *testing.T) {
	e := newEnv(t)
	res := e.do(&member, http.MethodPost, "/api/projects",
		coreBody("  Payments ", []string{"pay-api", " PAY-API ", "pay-web"}, []string{"rg-pay"}))
	if res.status != http.StatusCreated {
		t.Fatalf("status = %d; body %s", res.status, res.body)
	}
	got := decode[projectJSON](t, res)
	want := projectJSON{
		ID: got.ID, Name: "Payments",
		NewRelicApps: []string{"pay-api", "pay-web"}, ResourceGroups: []string{"rg-pay"},
		Repositories: []string{}, Recipients: []string{},
		CreatedAt: "2026-12-01T09:00:00Z", UpdatedAt: "2026-12-01T09:00:00Z",
	}
	if got.ID <= projects.UnassignedID || !equalProject(got, want) {
		t.Errorf("project = %+v, want %+v", got, want)
	}
	// Empty lists are [], never null.
	if !bytes.Contains(res.body, []byte(`"repositories":[]`)) || !bytes.Contains(res.body, []byte(`"recipients":[]`)) {
		t.Errorf("body = %s", res.body)
	}
}

func equalProject(a, b projectJSON) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Builtin == b.Builtin &&
		slices.Equal(a.NewRelicApps, b.NewRelicApps) && slices.Equal(a.ResourceGroups, b.ResourceGroups) &&
		slices.Equal(a.Repositories, b.Repositories) && slices.Equal(a.Recipients, b.Recipients) &&
		a.CreatedAt == b.CreatedAt && a.UpdatedAt == b.UpdatedAt
}

func TestGetShowsEveryListToMembers(t *testing.T) {
	e := newEnv(t)
	p := e.create("Payments", []string{"pay-api"}, []string{"rg-pay"})
	path := fmt.Sprintf("/api/projects/%d", p.ID)
	e.do(&admin, http.MethodPut, path+"/repositories", listBody("repositories", []string{"acme/pay"}))
	e.do(&admin, http.MethodPut, path+"/recipients", listBody("recipients", []string{"Lan@Example.org"}))

	res := e.do(&member, http.MethodGet, path, "")
	if res.status != http.StatusOK {
		t.Fatalf("status = %d; body %s", res.status, res.body)
	}
	got := decode[projectJSON](t, res)
	want := projectJSON{
		ID: p.ID, Name: "Payments",
		NewRelicApps: []string{"pay-api"}, ResourceGroups: []string{"rg-pay"},
		Repositories: []string{"acme/pay"}, Recipients: []string{"lan@example.org"},
		CreatedAt: "2026-12-01T09:00:00Z", UpdatedAt: "2026-12-01T09:00:00Z",
	}
	if !equalProject(got, want) {
		t.Errorf("project = %+v, want %+v", got, want)
	}
}

func TestGetUnassigned(t *testing.T) {
	e := newEnv(t)
	got := decode[projectJSON](t, e.do(&member, http.MethodGet, "/api/projects/1", ""))
	want := projectJSON{
		ID: 1, Name: "Unassigned", Builtin: true,
		NewRelicApps: []string{}, ResourceGroups: []string{}, Repositories: []string{}, Recipients: []string{},
		CreatedAt: "1970-01-01T00:00:00Z", UpdatedAt: "1970-01-01T00:00:00Z",
	}
	if !equalProject(got, want) {
		t.Errorf("project = %+v, want %+v", got, want)
	}
}

func TestUpdateCoreAsMember(t *testing.T) {
	e := newEnv(t)
	p := e.create("Payments", []string{"pay-api"}, []string{"rg-pay"})
	res := e.do(&member, http.MethodPut, fmt.Sprintf("/api/projects/%d", p.ID),
		coreBody("Billing", []string{"bill-api"}, nil))
	if res.status != http.StatusOK {
		t.Fatalf("status = %d; body %s", res.status, res.body)
	}
	got := decode[projectJSON](t, res)
	if got.Name != "Billing" || !slices.Equal(got.NewRelicApps, []string{"bill-api"}) ||
		len(got.ResourceGroups) != 0 || got.ResourceGroups == nil {
		t.Errorf("project = %+v", got)
	}
}

// TestUpdateCoreAsAdmin: an admin edits the core section as a member does.
func TestUpdateCoreAsAdmin(t *testing.T) {
	e := newEnv(t)
	p := e.create("Payments", nil, nil)
	res := e.do(&admin, http.MethodPut, fmt.Sprintf("/api/projects/%d", p.ID),
		coreBody("Billing", nil, []string{"rg-bill"}))
	if res.status != http.StatusOK {
		t.Fatalf("status = %d; body %s", res.status, res.body)
	}
	if got := decode[projectJSON](t, res); got.Name != "Billing" || !slices.Equal(got.ResourceGroups, []string{"rg-bill"}) {
		t.Errorf("project = %+v", got)
	}
}

func TestUnassignedRefusesCoreAndRepositories(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		name   string
		p      *auth.Principal
		method string
		target string
		body   string
	}{
		{"same name", &member, http.MethodPut, "/api/projects/1", coreBody("Unassigned", nil, nil)},
		{"rename", &admin, http.MethodPut, "/api/projects/1", coreBody("Other", nil, nil)},
		{"apps", &member, http.MethodPut, "/api/projects/1", coreBody("Unassigned", []string{"app"}, nil)},
		{"repositories", &admin, http.MethodPut, "/api/projects/1/repositories",
			listBody("repositories", []string{"acme/x"})},
		{"no repositories", &admin, http.MethodPut, "/api/projects/1/repositories",
			listBody("repositories", []string{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantError(t, e.do(tc.p, tc.method, tc.target, tc.body), http.StatusBadRequest, "bad_request")
		})
	}
	got := decode[projectJSON](t, e.do(&member, http.MethodGet, "/api/projects/1", ""))
	if got.Name != "Unassigned" || len(got.NewRelicApps)+len(got.Repositories) != 0 {
		t.Errorf("Unassigned changed: %+v", got)
	}
}

func TestAdminSetsRepositoriesAndRecipients(t *testing.T) {
	e := newEnv(t)
	p := e.create("Payments", nil, nil)
	path := fmt.Sprintf("/api/projects/%d", p.ID)

	res := e.do(&admin, http.MethodPut, path+"/repositories",
		listBody("repositories", []string{"acme/pay", " acme/pay ", "acme/pay/sub"}))
	if res.status != http.StatusOK {
		t.Fatalf("repositories: status %d; body %s", res.status, res.body)
	}
	if got := decode[projectJSON](t, res).Repositories; !slices.Equal(got, []string{"acme/pay", "acme/pay/sub"}) {
		t.Errorf("repositories = %q", got)
	}

	res = e.do(&admin, http.MethodPut, path+"/recipients",
		listBody("recipients", []string{"OPS@example.com", "lan@EXAMPLE.org"}))
	if res.status != http.StatusOK {
		t.Fatalf("recipients: status %d; body %s", res.status, res.body)
	}
	if got := decode[projectJSON](t, res).Recipients; !slices.Equal(got, []string{"ops@example.com", "lan@example.org"}) {
		t.Errorf("recipients = %q", got)
	}

	// Unassigned takes recipients.
	res = e.do(&admin, http.MethodPut, "/api/projects/1/recipients", listBody("recipients", []string{"ops@example.com"}))
	if res.status != http.StatusOK {
		t.Fatalf("Unassigned recipients: status %d; body %s", res.status, res.body)
	}
	if got := decode[projectJSON](t, res).Recipients; !slices.Equal(got, []string{"ops@example.com"}) {
		t.Errorf("Unassigned recipients = %q", got)
	}
}

func TestMemberRefusedOnAdminRoutes(t *testing.T) {
	e := newEnv(t)
	p := e.create("Payments", nil, nil)
	for _, target := range []string{
		fmt.Sprintf("/api/projects/%d/repositories", p.ID),
		fmt.Sprintf("/api/projects/%d/recipients", p.ID),
		"/api/projects/1/recipients",
		"/api/projects/1/repositories",
		"/api/projects/abc/recipients",
		"/api/projects/999/repositories",
	} {
		t.Run(target, func(t *testing.T) {
			body := listBody("repositories", []string{"acme/pay"})
			if strings.HasSuffix(target, "/recipients") {
				body = listBody("recipients", []string{"mia@example.org"})
			}
			wantError(t, e.do(&member, http.MethodPut, target, body), http.StatusForbidden, "forbidden")
		})
	}
	got := decode[projectJSON](t, e.do(&member, http.MethodGet, fmt.Sprintf("/api/projects/%d", p.ID), ""))
	if len(got.Repositories) != 0 || len(got.Recipients) != 0 {
		t.Errorf("project changed: %+v", got)
	}
}

// TestMemberCannotSmuggleAdminFields: the create and core routes refuse a
// body with repositories or recipients, so a member cannot change them
// through any route (plan invariant 3).
func TestMemberCannotSmuggleAdminFields(t *testing.T) {
	e := newEnv(t)
	p := e.create("Payments", nil, nil)
	for _, tc := range []struct {
		name   string
		method string
		target string
		body   string
	}{
		{"create repositories", http.MethodPost, "/api/projects",
			`{"name":"Other","newrelic_apps":[],"resource_groups":[],"repositories":["acme/x"]}`},
		{"create recipients", http.MethodPost, "/api/projects",
			`{"name":"Other","newrelic_apps":[],"resource_groups":[],"recipients":["mia@example.org"]}`},
		{"core repositories", http.MethodPut, fmt.Sprintf("/api/projects/%d", p.ID),
			`{"name":"Payments","newrelic_apps":[],"resource_groups":[],"repositories":["acme/x"]}`},
		{"core recipients", http.MethodPut, fmt.Sprintf("/api/projects/%d", p.ID),
			`{"name":"Payments","newrelic_apps":[],"resource_groups":[],"Recipients":["mia@example.org"]}`},
		{"core builtin", http.MethodPut, fmt.Sprintf("/api/projects/%d", p.ID),
			`{"name":"Payments","newrelic_apps":[],"resource_groups":[],"builtin":true}`},
		{"unassigned recipients", http.MethodPut, "/api/projects/1",
			`{"name":"Unassigned","newrelic_apps":[],"resource_groups":[],"recipients":["mia@example.org"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantError(t, e.do(&member, tc.method, tc.target, tc.body), http.StatusBadRequest, "bad_request")
		})
	}
	res := decode[struct {
		Projects []summaryJSON `json:"projects"`
	}](t, e.do(&member, http.MethodGet, "/api/projects", ""))
	if len(res.Projects) != 2 {
		t.Errorf("projects = %+v", res.Projects)
	}
	for _, s := range res.Projects {
		if s.RepositoryCount != 0 || s.RecipientCount != 0 {
			t.Errorf("project changed: %+v", s)
		}
	}
}

func TestIDsNotFound(t *testing.T) {
	e := newEnv(t)
	e.create("Payments", nil, nil)
	ids := []string{"0", "-1", "abc", "01", "+2", "1e3", "999", "9223372036854775807", "9223372036854775808", "%20"}
	routes := []struct {
		method string
		suffix string
		body   string
	}{
		{http.MethodGet, "", ""},
		{http.MethodPut, "", coreBody("New", nil, nil)},
		{http.MethodPut, "/repositories", listBody("repositories", []string{"acme/x"})},
		{http.MethodPut, "/recipients", listBody("recipients", []string{"ops@example.com"})},
	}
	for _, rt := range routes {
		for _, id := range ids {
			t.Run(rt.method+" "+id+rt.suffix, func(t *testing.T) {
				b := wantError(t, e.do(&admin, rt.method, "/api/projects/"+id+rt.suffix, rt.body),
					http.StatusNotFound, "not_found")
				if b.Error.Message != "project not found" {
					t.Errorf("message = %q", b.Error.Message)
				}
			})
		}
	}
}

// TestIDCheckedBeforeBody: a malformed id answers 404 without reading the
// body.
func TestIDCheckedBeforeBody(t *testing.T) {
	e := newEnv(t)
	body := &countingReader{r: strings.NewReader(coreBody("New", nil, nil))}
	req := httptest.NewRequest(http.MethodPut, "/api/projects/abc", body)
	wantError(t, e.serve(&member, req), http.StatusNotFound, "not_found")
	if body.n != 0 {
		t.Errorf("read %d bytes of the body", body.n)
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func TestDuplicateNamesEntryAndProject(t *testing.T) {
	e := newEnv(t)
	e.create("Payments", []string{"pay-api"}, []string{"rg-pay"})
	other := e.create("Billing", nil, nil)
	for _, tc := range []struct {
		name      string
		method    string
		target    string
		body      string
		field     string
		entry     string
		inMessage []string
	}{
		{"app on create", http.MethodPost, "/api/projects", coreBody("Search", []string{"PAY-API"}, nil),
			"newrelic_apps", "PAY-API", []string{`"PAY-API"`, `"Payments"`}},
		{"group on update", http.MethodPut, fmt.Sprintf("/api/projects/%d", other.ID),
			coreBody("Billing", nil, []string{"RG-Pay"}),
			"resource_groups", "RG-Pay", []string{`"RG-Pay"`, `"Payments"`}},
		{"name on create", http.MethodPost, "/api/projects", coreBody("payments", nil, nil),
			"name", "payments", []string{`"payments"`, `"Payments"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := wantError(t, e.do(&member, tc.method, tc.target, tc.body), http.StatusConflict, "duplicate")
			if b.Error.Field == nil || *b.Error.Field != tc.field {
				t.Errorf("field = %v, want %q", b.Error.Field, tc.field)
			}
			if b.Error.Entry == nil || *b.Error.Entry != tc.entry {
				t.Errorf("entry = %v, want %q", b.Error.Entry, tc.entry)
			}
			for _, s := range tc.inMessage {
				if !strings.Contains(b.Error.Message, s) {
					t.Errorf("message %q does not contain %s", b.Error.Message, s)
				}
			}
		})
	}
}

func TestInvalidNamesEntry(t *testing.T) {
	e := newEnv(t)
	p := e.create("Payments", nil, nil)
	path := fmt.Sprintf("/api/projects/%d", p.ID)
	tooMany := make([]string, projects.MaxEntries+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("acme/r%d", i)
	}
	for _, tc := range []struct {
		name   string
		method string
		target string
		body   string
		field  string
		entry  *string // nil: no entry member
	}{
		{"empty name", http.MethodPost, "/api/projects", coreBody("  ", nil, nil), "name", nil},
		{"bad app", http.MethodPost, "/api/projects", coreBody("New", []string{"ok", "bad\u0007app"}, nil),
			"newrelic_apps", ptr("bad\u0007app")},
		{"name with line separator", http.MethodPost, "/api/projects", coreBody("New\u2028Name", nil, nil),
			"name", ptr("New\u2028Name")},
		{"app with paragraph separator", http.MethodPut, path, coreBody("Payments", []string{"pay\u2029api"}, nil),
			"newrelic_apps", ptr("pay\u2029api")},
		{"bad group", http.MethodPut, path, coreBody("Payments", nil, []string{"rg pay"}),
			"resource_groups", ptr("rg pay")},
		{"reserved name", http.MethodPut, path, coreBody("UNASSIGNED", nil, nil), "name", ptr("UNASSIGNED")},
		{"bad repository", http.MethodPut, path + "/repositories", listBody("repositories", []string{"acme/../x"}),
			"repositories", ptr("acme/../x")},
		{"too many repositories", http.MethodPut, path + "/repositories", listBody("repositories", tooMany),
			"repositories", nil},
		{"not an email", http.MethodPut, path + "/recipients", listBody("recipients", []string{"not-an-email"}),
			"recipients", ptr("not-an-email")},
		{"refused recipient", http.MethodPut, path + "/recipients",
			listBody("recipients", []string{"ops@example.com", "eve@example.net"}),
			"recipients", ptr("eve@example.net")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &member
			if strings.HasSuffix(tc.target, "repositories") || strings.HasSuffix(tc.target, "recipients") {
				p = &admin
			}
			b := wantError(t, e.do(p, tc.method, tc.target, tc.body), http.StatusBadRequest, "bad_request")
			if b.Error.Field == nil || *b.Error.Field != tc.field {
				t.Errorf("field = %v, want %q", b.Error.Field, tc.field)
			}
			switch {
			case tc.entry == nil && b.Error.Entry != nil:
				t.Errorf("entry = %q, want none", *b.Error.Entry)
			case tc.entry != nil && (b.Error.Entry == nil || *b.Error.Entry != *tc.entry):
				t.Errorf("entry = %v, want %q", b.Error.Entry, *tc.entry)
			case tc.entry != nil:
				if q := fmt.Sprintf("%q", *tc.entry); !strings.Contains(b.Error.Message, q) {
					t.Errorf("message %q does not name %s", b.Error.Message, q)
				}
			}
		})
	}
}

func ptr(s string) *string { return &s }

// TestRefusalsLogNoInput: refused entries are user input and never reach a
// log line.
func TestRefusalsLogNoInput(t *testing.T) {
	e := newEnv(t)
	e.create("Payments", []string{"pay-api"}, nil)
	wantError(t, e.do(&member, http.MethodPost, "/api/projects", coreBody("Search", []string{"PAY-API"}, nil)),
		http.StatusConflict, "duplicate")
	wantError(t, e.do(&member, http.MethodPost, "/api/projects", coreBody("Search", []string{"marker\u0007entry"}, nil)),
		http.StatusBadRequest, "bad_request")
	wantError(t, e.do(&admin, http.MethodPut, "/api/projects/1/recipients",
		listBody("recipients", []string{"marker@example.net"})), http.StatusBadRequest, "bad_request")
	if logs := e.logs.String(); strings.Contains(logs, "PAY-API") || strings.Contains(logs, "marker") {
		t.Errorf("logs hold user input: %s", logs)
	}
}

// TestMaxBodyBytesIs64KiB pins the JSON body bound of ADR 0012 §4; the
// other body tests are relative to it.
func TestMaxBodyBytesIs64KiB(t *testing.T) {
	if httpapi.MaxBodyBytes != 64<<10 {
		t.Errorf("MaxBodyBytes = %d, want %d (64 KiB, ADR 0012 §4)", httpapi.MaxBodyBytes, 64<<10)
	}
}

func TestBodyOverLimitTooLarge(t *testing.T) {
	e := newEnv(t)
	p := e.create("Payments", nil, nil)
	big := coreBody("Payments", nil, nil)
	big = big[:len(big)-1] + `,"x":"` + strings.Repeat("a", httpapi.MaxBodyBytes) + `"}`
	for _, tc := range []struct {
		name    string
		p       *auth.Principal
		method  string
		target  string
		chunked bool
	}{
		{"create declared", &member, http.MethodPost, "/api/projects", false},
		{"create chunked", &member, http.MethodPost, "/api/projects", true},
		{"core declared", &member, http.MethodPut, fmt.Sprintf("/api/projects/%d", p.ID), false},
		{"repositories chunked", &admin, http.MethodPut, fmt.Sprintf("/api/projects/%d/repositories", p.ID), true},
		{"recipients declared", &admin, http.MethodPut, "/api/projects/1/recipients", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, strings.NewReader(big))
			if tc.chunked {
				req.ContentLength = -1
			}
			wantError(t, e.serve(tc.p, req), http.StatusRequestEntityTooLarge, "too_large")
		})
	}
}

func TestBodyAtLimitAccepted(t *testing.T) {
	e := newEnv(t)
	body := coreBody("Payments", nil, nil)
	body += strings.Repeat(" ", httpapi.MaxBodyBytes-len(body))
	req := httptest.NewRequest(http.MethodPost, "/api/projects", strings.NewReader(body))
	req.ContentLength = -1
	if res := e.serve(&member, req); res.status != http.StatusCreated {
		t.Errorf("status = %d; body %s", res.status, res.body)
	}
}

func TestMalformedBodies(t *testing.T) {
	e := newEnv(t)
	p := e.create("Payments", nil, nil)
	core := fmt.Sprintf("/api/projects/%d", p.ID)
	for _, tc := range []struct {
		name   string
		p      *auth.Principal
		method string
		target string
		body   string
		field  string // "" means no field member
	}{
		{"empty", &member, http.MethodPost, "/api/projects", "", ""},
		{"not json", &member, http.MethodPost, "/api/projects", "name=x", ""},
		{"array", &member, http.MethodPost, "/api/projects", "[]", ""},
		{"string", &member, http.MethodPost, "/api/projects", `"x"`, ""},
		{"null", &member, http.MethodPost, "/api/projects", "null", ""},
		{"trailing", &member, http.MethodPost, "/api/projects", coreBody("A", nil, nil) + "{}", ""},
		{"truncated", &member, http.MethodPost, "/api/projects", `{"name":"A"`, ""},
		{"unknown field", &member, http.MethodPost, "/api/projects",
			`{"name":"A","newrelic_apps":[],"resource_groups":[],"extra":1}`, ""},
		{"missing name", &member, http.MethodPost, "/api/projects", `{"newrelic_apps":[],"resource_groups":[]}`, "name"},
		{"missing apps", &member, http.MethodPut, core, `{"name":"A","resource_groups":[]}`, "newrelic_apps"},
		{"null groups", &member, http.MethodPut, core, `{"name":"A","newrelic_apps":[],"resource_groups":null}`,
			"resource_groups"},
		{"wrong type", &member, http.MethodPut, core, `{"name":"A","newrelic_apps":[1],"resource_groups":[]}`, ""},
		{"name not string", &member, http.MethodPut, core, `{"name":7,"newrelic_apps":[],"resource_groups":[]}`, ""},
		{"missing repositories", &admin, http.MethodPut, core + "/repositories", `{}`, "repositories"},
		{"null recipients", &admin, http.MethodPut, core + "/recipients", `{"recipients":null}`, "recipients"},
		{"repositories with name", &admin, http.MethodPut, core + "/repositories",
			`{"repositories":[],"name":"x"}`, ""},
		{"recipients as string", &admin, http.MethodPut, core + "/recipients", `{"recipients":"ops@example.com"}`, ""},
		{"name in other case", &member, http.MethodPost, "/api/projects",
			`{"NAME":"A","newrelic_apps":[],"resource_groups":[]}`, ""},
		{"apps in other case", &member, http.MethodPut, core,
			`{"name":"A","NewRelic_Apps":[],"resource_groups":[]}`, ""},
		{"recipients in other case", &admin, http.MethodPut, core + "/recipients", `{"Recipients":[]}`, ""},
		{"duplicate name", &member, http.MethodPost, "/api/projects",
			`{"name":"A","newrelic_apps":[],"resource_groups":[],"name":"B"}`, ""},
		{"duplicate repositories", &admin, http.MethodPut, core + "/repositories",
			`{"repositories":["acme/a"],"repositories":[]}`, ""},
		{"duplicate escaped key", &member, http.MethodPut, core,
			`{"name":"A","newrelic_apps":[],"resource_groups":[],"n\u0061me":"B"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := wantError(t, e.do(tc.p, tc.method, tc.target, tc.body), http.StatusBadRequest, "bad_request")
			switch {
			case tc.field == "" && b.Error.Field != nil:
				t.Errorf("field = %q, want none", *b.Error.Field)
			case tc.field != "" && (b.Error.Field == nil || *b.Error.Field != tc.field):
				t.Errorf("field = %v, want %q", b.Error.Field, tc.field)
			}
			if b.Error.Entry != nil {
				t.Errorf("entry = %q, want none", *b.Error.Entry)
			}
		})
	}
	got := decode[projectJSON](t, e.do(&member, http.MethodGet, core, ""))
	if got.Name != "Payments" {
		t.Errorf("project changed: %+v", got)
	}
}

// stalledReader fails as a body read past the read deadline of ADR 0009 §2
// does.
type stalledReader struct{}

func (stalledReader) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

func TestStalledBody(t *testing.T) {
	e := newEnv(t)
	req := httptest.NewRequest(http.MethodPost, "/api/projects", stalledReader{})
	req.ContentLength = -1
	b := wantError(t, e.serve(&member, req), http.StatusBadRequest, "bad_request")
	if !strings.Contains(b.Error.Message, "too long") {
		t.Errorf("message = %q", b.Error.Message)
	}
}

func TestNoPrincipalInternal(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, "/api/projects", ""},
		{http.MethodGet, "/api/projects/1", ""},
		{http.MethodPost, "/api/projects", coreBody("New", nil, nil)},
		{http.MethodPut, "/api/projects/2", coreBody("New", nil, nil)},
		{http.MethodPut, "/api/projects/2/repositories", listBody("repositories", nil)},
		{http.MethodPut, "/api/projects/1/recipients", listBody("recipients", nil)},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			wantError(t, e.do(nil, tc.method, tc.target, tc.body), http.StatusInternalServerError, "internal")
		})
	}
	res := decode[struct {
		Projects []summaryJSON `json:"projects"`
	}](t, e.do(&member, http.MethodGet, "/api/projects", ""))
	if len(res.Projects) != 1 {
		t.Errorf("projects = %+v", res.Projects)
	}
}

func TestStoreFaultInternal(t *testing.T) {
	e := newEnv(t)
	if err := e.db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, tc := range []struct {
		method, target, body, op string
	}{
		{http.MethodGet, "/api/projects", "", "list"},
		{http.MethodGet, "/api/projects/1", "", "get"},
		{http.MethodPost, "/api/projects", coreBody("New", nil, nil), "create"},
		{http.MethodPut, "/api/projects/1/recipients", listBody("recipients", []string{"ops@example.com"}), "set recipients"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			b := wantError(t, e.do(&admin, tc.method, tc.target, tc.body), http.StatusInternalServerError, "internal")
			if b.Error.Message != "internal error" {
				t.Errorf("message = %q", b.Error.Message)
			}
		})
	}
	logs := e.logs.String()
	if !strings.Contains(logs, `"msg":"project request failed"`) || !strings.Contains(logs, `"op":"set recipients"`) {
		t.Errorf("logs = %s", logs)
	}
	if strings.Contains(logs, "ops@example.com") {
		t.Errorf("logs hold input: %s", logs)
	}
}

// The routes mount on the real sign-in adapter, behind its guard.
var _ httpapi.APIMux = (*authhttp.Handlers)(nil)
