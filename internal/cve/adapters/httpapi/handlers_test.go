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
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/cve/adapters/httpapi"
	cvesqlite "github.com/daniel-vuky/ops-copilot/internal/cve/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
	projectssqlite "github.com/daniel-vuky/ops-copilot/internal/projects/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
	"github.com/daniel-vuky/ops-copilot/internal/stacks/adapters/manifest"
	stackssqlite "github.com/daniel-vuky/ops-copilot/internal/stacks/adapters/sqlite"
)

// The times of these tests, on whole seconds. scanAt is when the one ok
// scan finished; testNow is the service clock, so every ignore and reopen
// happens then; nextRun is what the fake scheduler gives as the next
// period.
var (
	scanAt     = time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	testNow    = time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	nextRun    = time.Date(2026, 12, 11, 23, 0, 0, 0, time.UTC)
	reviewedAt = time.Date(2026, 12, 1, 22, 15, 0, 0, time.UTC)
)

// testTZ is the DISPLAY_TZ the routes return.
const testTZ = "Asia/Ho_Chi_Minh"

// member is a signed-in member, not an admin: every CVE route is open to
// any member (ADR 0020 decision 16).
var member = auth.Principal{Email: "mia@example.test", Name: "Mia Example", Role: auth.RoleMember}

// fixedClock is a clock.Clock that always returns t.
type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

// apiMux is the APIMux of these tests: a plain mux, with the Principal put
// in the context by env.send as the /api guard would.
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

// fakeJobs is the scheduler as the Service sees it: Enqueue holds the
// unique key until reset, as a queued job would; Active reports it.
type fakeJobs struct {
	mu         sync.Mutex
	active     bool
	enqueued   int
	enqueueErr error
	activeErr  error
	next       time.Time
}

func (j *fakeJobs) Enqueue(_ context.Context, kind string, _ []byte, _ ...jobs.EnqueueOption) (int64, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.enqueueErr != nil {
		return 0, j.enqueueErr
	}
	if j.active {
		return 0, fmt.Errorf("jobs: enqueue %q: %w", kind, jobs.ErrAlreadyActive)
	}
	j.active = true
	j.enqueued++
	return int64(40 + j.enqueued), nil
}

func (j *fakeJobs) Active(context.Context, string, string) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.active, j.activeErr
}

func (j *fakeJobs) NextRun(string, time.Time) (time.Time, bool) {
	return j.next, !j.next.IsZero()
}

// fakeAdvisories answers no advisory; no handler test runs a scan.
type fakeAdvisories struct{}

func (fakeAdvisories) Query(_ context.Context, qs []cve.Query) ([][]string, error) {
	return make([][]string, len(qs)), nil
}

func (fakeAdvisories) Get(context.Context, string, []cve.PackageKey) (cve.Advisory, bool, error) {
	return cve.Advisory{}, false, nil
}

// fakeScorer scores nothing.
type fakeScorer struct{}

func (fakeScorer) Score(string) (float64, bool) { return 0, false }

// fakeBriefings fails every fetch, as an unreachable feed would.
type fakeBriefings struct{}

func (fakeBriefings) Fetch(context.Context) (cve.FeedResult, error) {
	return cve.FeedResult{}, &cve.FeedError{Outcome: "network", Class: "other"}
}

// fakeStacks streams no package.
type fakeStacks struct{}

func (fakeStacks) ScanPackages(context.Context, func(stacks.ScanPackage) error) error { return nil }

// fakeNotifier accepts every notification.
type fakeNotifier struct{}

func (fakeNotifier) Queue(context.Context, notify.Notification, []string) (int64, error) {
	return 1, nil
}

// projectsPort adapts projects.Service.Get to cve.Projects, as
// cmd/ops-copilot does.
type projectsPort struct{ svc *projects.Service }

func (p projectsPort) NameAndRecipients(ctx context.Context, id int64) (string, []string, error) {
	pr, err := p.svc.Get(ctx, id)
	if errors.Is(err, projects.ErrNotFound) {
		return "", nil, cve.ErrNotFound
	}
	if err != nil {
		return "", nil, err
	}
	return pr.Name, pr.Recipients, nil
}

// env is the CVE routes on a real cve.Service over a migrated database,
// with fake jobs, advisories, briefings, stacks and notifier.
type env struct {
	t      *testing.T
	db     *platformsqlite.DB
	store  *cvesqlite.Store
	projs  *projects.Service
	stacks *stacks.Service
	jobs   *fakeJobs
	svc    *cve.Service
	mux    *http.ServeMux
	logs   *logBuffer
	logger *slog.Logger
}

// newEnv returns an env with Zero Wire on or off.
func newEnv(t *testing.T, zeroWire bool) *env {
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
		Clock:        fixedClock{scanAt},
		ReceivesMail: func(string) bool { return true },
	})
	stackSvc := stacks.NewService(stacks.ServiceDeps{
		Repo:   stackssqlite.NewStore(db),
		Tx:     db,
		Clock:  fixedClock{scanAt},
		Parser: manifest.New(),
		Projects: func(ctx context.Context, id int64) (bool, error) {
			_, err := projs.Get(ctx, id)
			if errors.Is(err, projects.ErrNotFound) {
				return false, nil
			}
			return err == nil, err
		},
		Logger: slog.New(slog.DiscardHandler),
	})
	fj := &fakeJobs{next: nextRun}
	store := cvesqlite.NewStore(db)
	loc, err := time.LoadLocation(testTZ)
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}
	svc, err := cve.NewService(cve.ServiceDeps{
		Repo:       store,
		Tx:         db,
		Clock:      fixedClock{testNow},
		Jobs:       fj,
		Advisories: fakeAdvisories{},
		Scorer:     fakeScorer{},
		Briefings:  fakeBriefings{},
		ZeroWire:   zeroWire,
		Stacks:     fakeStacks{},
		Projects:   projectsPort{projs},
		Notifier:   fakeNotifier{},
		Filter:     func(s string) (string, error) { return s, nil },
		Location:   loc,
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	mux := http.NewServeMux()
	httpapi.Register(apiMux{mux}, svc, testTZ)
	return &env{
		t: t, db: db, store: store, projs: projs, stacks: stackSvc, jobs: fj, svc: svc,
		mux: mux, logs: logs, logger: logger,
	}
}

// seeded is what seed stored.
type seeded struct {
	payments, ledger int64 // project ids
	f1, f2           int64 // finding ids: high in Payments, low in Ledger
}

// seed stores two projects, a stack with one queried and one unscanned
// entry, one ok scan with two findings and one Zero Wire briefing that
// matches the first finding.
func (e *env) seed() seeded {
	e.t.Helper()
	ctx := e.t.Context()
	var s seeded
	// Payments first, so it has the lower id: GET /api/cve/projects
	// answers by project id.
	for _, p := range []struct {
		name string
		id   *int64
	}{{"Payments", &s.payments}, {"Ledger", &s.ledger}} {
		created, err := e.projs.Create(ctx, projects.Core{Name: p.name})
		if err != nil {
			e.t.Fatalf("create project %s: %v", p.name, err)
		}
		*p.id = created.ID
	}
	for _, p := range [][3]string{{"npm", "left-pad", "1.3.0"}, {"Other", "nginx", "1.25"}} {
		if _, err := e.stacks.AddPackage(ctx, s.payments, p[0], p[1], p[2]); err != nil {
			e.t.Fatalf("add package %s: %v", p[1], err)
		}
	}
	fixed := "1.3.1"
	n := func(v int) *int { return &v }
	err := e.db.Write(ctx, func(ctx context.Context) error {
		scanID, err := e.store.InsertScan(ctx, cve.ScanRow{
			JobID: 7, StartedAt: scanAt.Add(-time.Minute), FinishedAt: scanAt, Outcome: cve.OutcomeOK,
			Projects: n(1), Packages: n(1), Advisories: n(2), NewCount: n(0), ResolvedCount: n(0),
		})
		if err != nil {
			return err
		}
		if err := e.store.Apply(ctx, scanID, scanAt, cve.Changes{
			Insert: []cve.NewFinding{
				{ProjectID: s.payments, Ecosystem: stacks.Npm, Package: "left-pad", FindingValues: cve.FindingValues{
					AdvisoryID: "GHSA-aaaa-bbbb-cccc", Aliases: []string{"CVE-2026-1111"},
					Summary: "Invented flaw in left-pad", Severity: cve.High, Installed: "1.3.0",
					Source: stacks.SourceByHand, Fixed: &fixed,
				}},
				{ProjectID: s.ledger, Ecosystem: stacks.PyPI, Package: "invented-lib", FindingValues: cve.FindingValues{
					AdvisoryID: "PYSEC-2026-1", Aliases: []string{},
					Summary: "Invented flaw in invented-lib", Severity: cve.Low, Installed: "2.0",
					Guessed: true, Source: "requirements.txt",
				}},
			},
			New: map[int64]map[cve.Severity]int{s.payments: {cve.High: 1}, s.ledger: {cve.Low: 1}},
		}); err != nil {
			return err
		}
		return e.store.ReplaceBriefings(ctx, []cve.Briefing{{
			Slug: "invented-briefing", Title: "Invented briefing title", ReviewedAt: reviewedAt,
			CVEs: []string{"CVE-2026-1111"},
		}}, scanAt)
	})
	if err != nil {
		e.t.Fatalf("seed: %v", err)
	}
	stored, err := e.store.List(ctx, cve.ListFilter{State: cve.FilterOpen}, false)
	if err != nil || len(stored.Findings) != 2 {
		e.t.Fatalf("seeded findings: %v, %+v", err, stored)
	}
	s.f1, s.f2 = stored.Findings[0].ID, stored.Findings[1].ID
	return s
}

// result is a response with its body read.
type result struct {
	status int
	header http.Header
	body   []byte
}

// send serves req as the member, or with no Principal when anonymous,
// with the test logger in the context, as the request logger would.
func (e *env) send(req *http.Request, anonymous bool) result {
	e.t.Helper()
	ctx := logging.WithLogger(req.Context(), e.logger)
	if !anonymous {
		ctx = auth.WithPrincipal(ctx, member)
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

// do sends method target with body (none when "") as the member.
func (e *env) do(method, target, body string) result {
	e.t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	return e.send(httptest.NewRequest(method, target, r), false)
}

// wantJSON fails unless res answered status with a body equal, as JSON
// values (member order aside), to want.
func wantJSON(t *testing.T, what string, res result, status int, want string) {
	t.Helper()
	if res.status != status {
		t.Fatalf("%s: status %d, body %s; want %d", what, res.status, res.body, status)
	}
	if got := res.header.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("%s: Content-Type %q", what, got)
	}
	var got, exp any
	if err := json.Unmarshal(res.body, &got); err != nil {
		t.Fatalf("%s: body %s is not JSON: %v", what, res.body, err)
	}
	if err := json.Unmarshal([]byte(want), &exp); err != nil {
		t.Fatalf("%s: want %s is not JSON: %v", what, want, err)
	}
	if !reflect.DeepEqual(got, exp) {
		t.Errorf("%s:\n got %s\nwant %s", what, res.body, compact(t, want))
	}
}

// wantError fails unless res is the ADR 0007 §6 envelope with status and
// code.
func wantError(t *testing.T, what string, res result, status int, code string) {
	t.Helper()
	if res.status != status {
		t.Errorf("%s: status %d, body %s; want %d %s", what, res.status, res.body, status, code)
		return
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(res.body, &env); err != nil || env.Error.Code != code || env.Error.Message == "" {
		t.Errorf("%s: body %s; want error code %s with a message", what, res.body, code)
	}
}

// compact returns s as compact JSON.
func compact(t *testing.T, s string) string {
	t.Helper()
	var b bytes.Buffer
	if err := json.Compact(&b, []byte(s)); err != nil {
		t.Fatalf("compact %s: %v", s, err)
	}
	return b.String()
}

// id formats n.
func id(n int64) string { return strconv.FormatInt(n, 10) }

// f1JSON is the first seeded finding with its Zero Wire mark, open and
// New.
func f1JSON(s seeded, zeroWire bool) string {
	zw := `null`
	if zeroWire {
		zw = `{"slug":"invented-briefing","title":"Invented briefing title","reviewed_on":"2026-12-01"}`
	}
	return `{"id":` + id(s.f1) + `,"project_id":` + id(s.payments) + `,"project":"Payments",
		"severity":"high","advisory_id":"GHSA-aaaa-bbbb-cccc","aliases":["CVE-2026-1111"],
		"summary":"Invented flaw in left-pad","ecosystem":"npm","package":"left-pad",
		"installed":"1.3.0","guessed":false,"fixed":"1.3.1","source":"by_hand",
		"first_seen_at":"2026-12-10T23:00:00Z","state":"open","new":true,"resolved_at":null,
		"ignored":null,"zero_wire":` + zw + `}`
}

// f2JSON is the second seeded finding: no alias, no fix, guessed.
func f2JSON(s seeded) string {
	return `{"id":` + id(s.f2) + `,"project_id":` + id(s.ledger) + `,"project":"Ledger",
		"severity":"low","advisory_id":"PYSEC-2026-1","aliases":[],
		"summary":"Invented flaw in invented-lib","ecosystem":"PyPI","package":"invented-lib",
		"installed":"2.0","guessed":true,"fixed":null,"source":"requirements.txt",
		"first_seen_at":"2026-12-10T23:00:00Z","state":"open","new":true,"resolved_at":null,
		"ignored":null,"zero_wire":null}`
}

// zeroTile is a band with no finding.
const zeroTile = `{"open":0,"new":0,"ignored":0}`

func TestListAnswer(t *testing.T) {
	e := newEnv(t, true)
	s := e.seed()
	res := e.do(http.MethodGet, "/api/cve/findings", "")
	wantJSON(t, "GET /api/cve/findings", res, http.StatusOK, `{
		"display_tz":"Asia/Ho_Chi_Minh",
		"scan":{"last_at":"2026-12-10T23:00:00Z","failed_at":null,"next_at":"2026-12-11T23:00:00Z","active":false},
		"stack":{"projects":1,"packages":1,"not_scanned_total":1,"not_scanned":[
			{"project_id":`+id(s.payments)+`,"project":"Payments","ecosystem":"Other","name":"nginx","reason":"other"}]},
		"tiles":{"critical":`+zeroTile+`,"high":{"open":1,"new":1,"ignored":0},"medium":`+zeroTile+`,
			"low":{"open":1,"new":1,"ignored":0}},
		"counts":{"open":2,"new":2,"ignored":0},
		"zero_wire":{"enabled":true,"fetched_at":"2026-12-10T23:00:00Z","match_count":1},
		"findings":[`+f1JSON(s, true)+`,`+f2JSON(s)+`],
		"total":2}`)

	// A project filter narrows the findings, tiles, counts and match
	// count; the stack stays server-wide.
	res = e.do(http.MethodGet, "/api/cve/findings?project="+id(s.ledger)+"&state=new", "")
	wantJSON(t, "GET ?project=ledger&state=new", res, http.StatusOK, `{
		"display_tz":"Asia/Ho_Chi_Minh",
		"scan":{"last_at":"2026-12-10T23:00:00Z","failed_at":null,"next_at":"2026-12-11T23:00:00Z","active":false},
		"stack":{"projects":1,"packages":1,"not_scanned_total":1,"not_scanned":[
			{"project_id":`+id(s.payments)+`,"project":"Payments","ecosystem":"Other","name":"nginx","reason":"other"}]},
		"tiles":{"critical":`+zeroTile+`,"high":`+zeroTile+`,"medium":`+zeroTile+`,
			"low":{"open":1,"new":1,"ignored":0}},
		"counts":{"open":1,"new":1,"ignored":0},
		"zero_wire":{"enabled":true,"fetched_at":"2026-12-10T23:00:00Z","match_count":0},
		"findings":[`+f2JSON(s)+`],
		"total":1}`)
}

func TestListEmpty(t *testing.T) {
	e := newEnv(t, true)
	res := e.do(http.MethodGet, "/api/cve/findings?state=ignored&zero_wire=1&offset=0", "")
	wantJSON(t, "GET on an empty store", res, http.StatusOK, `{
		"display_tz":"Asia/Ho_Chi_Minh",
		"scan":{"last_at":null,"failed_at":null,"next_at":"2026-12-11T23:00:00Z","active":false},
		"stack":{"projects":0,"packages":0,"not_scanned_total":0,"not_scanned":[]},
		"tiles":{"critical":`+zeroTile+`,"high":`+zeroTile+`,"medium":`+zeroTile+`,"low":`+zeroTile+`},
		"counts":{"open":0,"new":0,"ignored":0},
		"zero_wire":{"enabled":true,"fetched_at":null,"match_count":0},
		"findings":[],
		"total":0}`)
	if !bytes.Contains(res.body, []byte(`"findings":[]`)) || !bytes.Contains(res.body, []byte(`"not_scanned":[]`)) {
		t.Errorf("empty lists are not []: %s", res.body)
	}
}

func TestListNextRunUnknownIsNull(t *testing.T) {
	e := newEnv(t, false)
	e.jobs.next = time.Time{}
	res := e.do(http.MethodGet, "/api/cve/findings", "")
	var got struct {
		Scan map[string]any `json:"scan"`
	}
	if err := json.Unmarshal(res.body, &got); err != nil || res.status != http.StatusOK {
		t.Fatalf("status %d, body %s: %v", res.status, res.body, err)
	}
	if v, ok := got.Scan["next_at"]; !ok || v != nil {
		t.Errorf("scan = %v, want next_at null when the kind has no next run", got.Scan)
	}
}

func TestListOffsetOmitsStackAndTiles(t *testing.T) {
	e := newEnv(t, true)
	s := e.seed()
	res := e.do(http.MethodGet, "/api/cve/findings?offset=1", "")
	wantJSON(t, "GET ?offset=1", res, http.StatusOK, `{
		"display_tz":"Asia/Ho_Chi_Minh",
		"scan":{"last_at":"2026-12-10T23:00:00Z","failed_at":null,"next_at":"2026-12-11T23:00:00Z","active":false},
		"counts":{"open":2,"new":2,"ignored":0},
		"zero_wire":{"enabled":true,"fetched_at":"2026-12-10T23:00:00Z","match_count":1},
		"findings":[`+f2JSON(s)+`],
		"total":2}`)
}

func TestListZeroWireFilter(t *testing.T) {
	t.Run("on", func(t *testing.T) {
		e := newEnv(t, true)
		s := e.seed()
		res := e.do(http.MethodGet, "/api/cve/findings?zero_wire=1", "")
		var got struct {
			Findings []struct {
				ID int64 `json:"id"`
			} `json:"findings"`
			Total int `json:"total"`
		}
		if err := json.Unmarshal(res.body, &got); err != nil || res.status != http.StatusOK {
			t.Fatalf("status %d, body %s: %v", res.status, res.body, err)
		}
		if got.Total != 1 || len(got.Findings) != 1 || got.Findings[0].ID != s.f1 {
			t.Errorf("zero_wire=1: %s, want only finding %d", res.body, s.f1)
		}
	})
	t.Run("off", func(t *testing.T) {
		// Off: the filter is ignored, no finding has a mark, the match
		// count is 0 and fetched_at null, although a briefing is stored
		// (ADR 0018 decision 3).
		e := newEnv(t, false)
		s := e.seed()
		res := e.do(http.MethodGet, "/api/cve/findings?zero_wire=1&offset=0", "")
		wantJSON(t, "GET ?zero_wire=1 with Zero Wire off", res, http.StatusOK, `{
			"display_tz":"Asia/Ho_Chi_Minh",
			"scan":{"last_at":"2026-12-10T23:00:00Z","failed_at":null,"next_at":"2026-12-11T23:00:00Z","active":false},
			"stack":{"projects":1,"packages":1,"not_scanned_total":1,"not_scanned":[
				{"project_id":`+id(s.payments)+`,"project":"Payments","ecosystem":"Other","name":"nginx","reason":"other"}]},
			"tiles":{"critical":`+zeroTile+`,"high":{"open":1,"new":1,"ignored":0},"medium":`+zeroTile+`,
				"low":{"open":1,"new":1,"ignored":0}},
			"counts":{"open":2,"new":2,"ignored":0},
			"zero_wire":{"enabled":false,"fetched_at":null,"match_count":0},
			"findings":[`+f1JSON(s, false)+`,`+f2JSON(s)+`],
			"total":2}`)

		res = e.do(http.MethodGet, "/api/cve/findings/"+id(s.f1), "")
		wantJSON(t, "GET one finding with Zero Wire off", res, http.StatusOK, `{
			"display_tz":"Asia/Ho_Chi_Minh","finding":`+f1JSON(s, false)+`,
			"zero_wire":{"enabled":false,"fetched_at":null}}`)
	})
}

func TestListQueryValidation(t *testing.T) {
	e := newEnv(t, true)
	s := e.seed()
	bad := []string{
		"state=bad", "state=", "state=Open", "state=resolved", "state", "state=open&state=open",
		"project=07", "project=0", "project=-1", "project=+1", "project=1e3", "project=", "project=99999999999999999999",
		"project=1&project=1",
		"zero_wire=0", "zero_wire=true", "zero_wire=", "zero_wire", "zero_wire=1&zero_wire=1",
		"offset=-1", "offset=01", "offset=", "offset=1.5", "offset=+1", "offset=99999999999999999999",
		"offset=0&offset=0",
		"foo=1", "State=open", "state=open&foo=", "%zz=1", "state=open;offset=0",
	}
	for _, q := range bad {
		res := e.do(http.MethodGet, "/api/cve/findings?"+q, "")
		wantError(t, "GET ?"+q, res, http.StatusBadRequest, "bad_request")
	}
	res := e.do(http.MethodGet, "/api/cve/findings?project=999", "")
	wantError(t, "GET ?project=999", res, http.StatusNotFound, "not_found")

	for _, q := range []string{"", "?", "?state=open", "?state=new", "?state=ignored", "?zero_wire=1",
		"?offset=0", "?offset=200", "?project=" + id(s.payments)} {
		if res := e.do(http.MethodGet, "/api/cve/findings"+q, ""); res.status != http.StatusOK {
			t.Errorf("GET %s: status %d, body %s; want 200", q, res.status, res.body)
		}
	}
}

func TestFindingAnswer(t *testing.T) {
	e := newEnv(t, true)
	s := e.seed()
	res := e.do(http.MethodGet, "/api/cve/findings/"+id(s.f1), "")
	wantJSON(t, "GET one finding", res, http.StatusOK, `{
		"display_tz":"Asia/Ho_Chi_Minh","finding":`+f1JSON(s, true)+`,
		"zero_wire":{"enabled":true,"fetched_at":"2026-12-10T23:00:00Z"}}`)

	res = e.do(http.MethodGet, "/api/cve/findings/"+id(s.f2), "")
	wantJSON(t, "GET the second finding", res, http.StatusOK, `{
		"display_tz":"Asia/Ho_Chi_Minh","finding":`+f2JSON(s)+`,
		"zero_wire":{"enabled":true,"fetched_at":"2026-12-10T23:00:00Z"}}`)
}

func TestNonCanonicalIDsAreNotFound(t *testing.T) {
	e := newEnv(t, true)
	s := e.seed()
	ids := []string{"0", "-1", "+1", "01", "1e3", "abc", "1.0", "99999999999999999999", "999"}
	for _, raw := range ids {
		base := "/api/cve/findings/" + raw
		wantError(t, "GET "+base, e.do(http.MethodGet, base, ""), http.StatusNotFound, "not_found")
		wantError(t, "POST "+base+"/ignore", e.do(http.MethodPost, base+"/ignore", `{"reason":"not used"}`),
			http.StatusNotFound, "not_found")
		wantError(t, "POST "+base+"/reopen", e.do(http.MethodPost, base+"/reopen", ""),
			http.StatusNotFound, "not_found")
	}
	// The real finding is untouched.
	f, err := e.svc.Finding(t.Context(), s.f1)
	if err != nil || f.State != cve.Open {
		t.Errorf("finding %d = %+v, %v; want open", s.f1, f, err)
	}
}

func TestIgnoreAndReopen(t *testing.T) {
	e := newEnv(t, true)
	s := e.seed()
	const reason = "Invented reason: not reachable from the service"
	res := e.do(http.MethodPost, "/api/cve/findings/"+id(s.f1)+"/ignore", `{"reason":"  `+reason+`\n"}`)
	ignored := strings.Replace(compact(t, f1JSON(s, true)), `"state":"open","new":true,"resolved_at":null,"ignored":null`,
		`"state":"ignored","new":false,"resolved_at":null,"ignored":{"by":"mia@example.test",`+
			`"at":"2026-12-11T09:30:00Z","reason":"`+reason+`"}`, 1)
	wantJSON(t, "POST ignore", res, http.StatusOK, `{"display_tz":"Asia/Ho_Chi_Minh","finding":`+ignored+`}`)

	// Ignoring again changes nothing and answers the finding.
	res = e.do(http.MethodPost, "/api/cve/findings/"+id(s.f1)+"/ignore", `{"reason":"another reason"}`)
	wantJSON(t, "POST ignore again", res, http.StatusOK, `{"display_tz":"Asia/Ho_Chi_Minh","finding":`+ignored+`}`)

	res = e.do(http.MethodGet, "/api/cve/findings?state=ignored", "")
	if res.status != http.StatusOK || !bytes.Contains(res.body, []byte(`"counts":{"open":1,"new":1,"ignored":1}`)) {
		t.Errorf("GET ?state=ignored: %d %s; want counts open 1, new 1, ignored 1", res.status, res.body)
	}

	// Reopen: last seen in the latest ok scan, so open and New again.
	res = e.do(http.MethodPost, "/api/cve/findings/"+id(s.f1)+"/reopen", "")
	wantJSON(t, "POST reopen", res, http.StatusOK, `{"display_tz":"Asia/Ho_Chi_Minh","finding":`+f1JSON(s, true)+`}`)
	res = e.do(http.MethodPost, "/api/cve/findings/"+id(s.f1)+"/reopen", "")
	wantJSON(t, "POST reopen again", res, http.StatusOK, `{"display_tz":"Asia/Ho_Chi_Minh","finding":`+f1JSON(s, true)+`}`)

	// Unknown finding with a good reason.
	wantError(t, "POST ignore unknown", e.do(http.MethodPost, "/api/cve/findings/999/ignore", `{"reason":"x"}`),
		http.StatusNotFound, "not_found")

	// The service's lines name the finding and the action only (ADR 0020
	// decision 17): no reason, no email, no request path.
	logs := e.logs.String()
	for _, leak := range []string{reason, "another reason", member.Email, "/api/cve"} {
		if strings.Contains(logs, leak) {
			t.Errorf("the logs hold %q: %s", leak, logs)
		}
	}
	if !strings.Contains(logs, `"action":"ignore"`) || !strings.Contains(logs, `"action":"reopen"`) {
		t.Errorf("the logs lack the ignore and reopen lines: %s", logs)
	}
}

func TestIgnoreBody(t *testing.T) {
	e := newEnv(t, true)
	s := e.seed()
	path := "/api/cve/findings/" + id(s.f1) + "/ignore"
	tooLarge := `{"reason":"x"}` + strings.Repeat(" ", 4096-len(`{"reason":"x"}`)+1)
	tests := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"one byte over 4 KiB", tooLarge, http.StatusRequestEntityTooLarge, "too_large"},
		{"empty", "", http.StatusBadRequest, "bad_request"},
		{"not an object", `"x"`, http.StatusBadRequest, "bad_request"},
		{"array", `[{"reason":"x"}]`, http.StatusBadRequest, "bad_request"},
		{"missing member", `{}`, http.StatusBadRequest, "bad_request"},
		{"null member", `{"reason":null}`, http.StatusBadRequest, "bad_request"},
		{"mistyped member", `{"reason":5}`, http.StatusBadRequest, "bad_request"},
		{"unknown member", `{"reason":"x","extra":1}`, http.StatusBadRequest, "bad_request"},
		{"repeated member", `{"reason":"a","reason":"b"}`, http.StatusBadRequest, "bad_request"},
		{"member spelled in another case", `{"Reason":"x"}`, http.StatusBadRequest, "bad_request"},
		{"trailing value", `{"reason":"x"} {}`, http.StatusBadRequest, "bad_request"},
		{"malformed", `{"reason":"x"`, http.StatusBadRequest, "bad_request"},
		{"blank reason", `{"reason":"   "}`, http.StatusBadRequest, "bad_request"},
		{"control character", `{"reason":"a\u0007b"}`, http.StatusBadRequest, "bad_request"},
		{"format character", `{"reason":"a\u200eb"}`, http.StatusBadRequest, "bad_request"},
		{"501 bytes", `{"reason":"` + strings.Repeat("a", 501) + `"}`, http.StatusBadRequest, "bad_request"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantError(t, tt.name, e.do(http.MethodPost, path, tt.body), tt.status, tt.code)
		})
	}
	f, err := e.svc.Finding(t.Context(), s.f1)
	if err != nil || f.State != cve.Open {
		t.Fatalf("after the refusals the finding is %+v, %v; want open", f, err)
	}

	// Exactly 4 KiB is read; 500 bytes of reason are accepted.
	exact := `{"reason":"` + strings.Repeat("r", 500) + `"}`
	exact += strings.Repeat(" ", 4096-len(exact))
	if res := e.do(http.MethodPost, path, exact); res.status != http.StatusOK {
		t.Errorf("a 4 KiB body with a 500-byte reason: status %d, body %s; want 200", res.status, res.body)
	}
}

func TestScanNow(t *testing.T) {
	e := newEnv(t, true)
	res := e.do(http.MethodPost, "/api/cve/scan", "")
	wantJSON(t, "POST scan", res, http.StatusAccepted, `{}`)
	if string(res.body) != `{}` {
		t.Errorf("POST scan body %q, want {}", res.body)
	}
	wantError(t, "POST scan again", e.do(http.MethodPost, "/api/cve/scan", ""), http.StatusConflict, "duplicate")
	if e.jobs.enqueued != 1 {
		t.Errorf("%d scans queued, want 1", e.jobs.enqueued)
	}
	res = e.do(http.MethodGet, "/api/cve/findings", "")
	if res.status != http.StatusOK || !bytes.Contains(res.body, []byte(`"active":true`)) {
		t.Errorf("GET after scan now: %d %s; want scan.active true", res.status, res.body)
	}
}

func TestProjectCounts(t *testing.T) {
	e := newEnv(t, true)
	wantJSON(t, "GET projects on an empty store", e.do(http.MethodGet, "/api/cve/projects", ""),
		http.StatusOK, `{"projects":[]}`)
	s := e.seed()
	wantJSON(t, "GET projects", e.do(http.MethodGet, "/api/cve/projects", ""), http.StatusOK,
		`{"projects":[{"project_id":`+id(s.payments)+`,"open":1,"new":1},{"project_id":`+id(s.ledger)+`,"open":1,"new":1}]}`)
}

func TestFaultsAnswerInternal(t *testing.T) {
	e := newEnv(t, true)
	e.seed()
	e.jobs.activeErr = errors.New("invented store failure")
	wantError(t, "GET list with a failing scheduler", e.do(http.MethodGet, "/api/cve/findings", ""),
		http.StatusInternalServerError, "internal")
	e.jobs.enqueueErr = errors.New("invented enqueue failure")
	wantError(t, "POST scan with a failing scheduler", e.do(http.MethodPost, "/api/cve/scan", ""),
		http.StatusInternalServerError, "internal")
	logs := e.logs.String()
	if !strings.Contains(logs, `"op":"list"`) || !strings.Contains(logs, `"op":"scan"`) ||
		!strings.Contains(logs, "invented store failure") {
		t.Errorf("the faults are not logged with their op and error: %s", logs)
	}
	if strings.Contains(logs, "/api/cve") {
		t.Errorf("a log line holds a request path: %s", logs)
	}
}

func TestEveryRouteNeedsAPrincipal(t *testing.T) {
	e := newEnv(t, true)
	s := e.seed()
	routes := [][2]string{
		{http.MethodGet, "/api/cve/findings"},
		{http.MethodGet, "/api/cve/findings/" + id(s.f1)},
		{http.MethodPost, "/api/cve/findings/" + id(s.f1) + "/ignore"},
		{http.MethodPost, "/api/cve/findings/" + id(s.f1) + "/reopen"},
		{http.MethodPost, "/api/cve/scan"},
		{http.MethodGet, "/api/cve/projects"},
	}
	for _, r := range routes {
		res := e.send(httptest.NewRequest(r[0], r[1], strings.NewReader(`{"reason":"x"}`)), true)
		wantError(t, r[0]+" "+r[1]+" without a principal", res, http.StatusInternalServerError, "internal")
	}
	if e.jobs.enqueued != 0 {
		t.Errorf("a scan was queued without a principal")
	}
}
