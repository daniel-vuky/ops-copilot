package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authsqlite "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/cve/adapters/osv"
	cvesqlite "github.com/daniel-vuky/ops-copilot/internal/cve/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/cve/adapters/zerowire"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// realNewCVESources is the binary's newCVESources, kept before TestMain
// replaces it with fakeCVESources: package variables are set before
// TestMain runs.
var realNewCVESources = newCVESources

// fakeOSV is the OSV port of the tests: no advisory for any query.
type fakeOSV struct{}

func (fakeOSV) Query(_ context.Context, qs []cve.Query) ([][]string, error) {
	return make([][]string, len(qs)), nil
}

func (fakeOSV) Get(context.Context, string, []cve.PackageKey) (cve.Advisory, bool, error) {
	return cve.Advisory{}, false, nil
}

// fakeFeed is the Zero Wire port of the tests: every fetch fails as an
// unreachable feed would, which never fails a scan (ADR 0018 decision 4).
type fakeFeed struct{}

func (fakeFeed) Fetch(context.Context) (cve.FeedResult, error) {
	return cve.FeedResult{}, &cve.FeedError{Outcome: "network", Class: "other"}
}

// fakeCVESources replaces newCVESources in every test of this package, so
// no test, run()-based ones included, reaches OSV or the feed.
func fakeCVESources(cfg config.Config) cveSources {
	src := cveSources{Advisories: fakeOSV{}}
	if cfg.ZeroWireEnabled {
		src.Briefings = fakeFeed{}
	}
	return src
}

// TestNewCVESources: the binary's sources are the OSV client and, only when
// Zero Wire is on, the feed (ADR 0018 decision 3). Building them makes no
// call.
func TestNewCVESources(t *testing.T) {
	on := realNewCVESources(config.Config{ZeroWireEnabled: true})
	if _, ok := on.Advisories.(*osv.Client); !ok {
		t.Errorf("Advisories = %T, want *osv.Client", on.Advisories)
	}
	if _, ok := on.Briefings.(*zerowire.Feed); !ok {
		t.Errorf("Briefings with Zero Wire on = %T, want *zerowire.Feed", on.Briefings)
	}
	off := realNewCVESources(config.Config{ZeroWireEnabled: false})
	if _, ok := off.Advisories.(*osv.Client); !ok {
		t.Errorf("Advisories = %T, want *osv.Client", off.Advisories)
	}
	if off.Briefings != nil {
		t.Errorf("Briefings with Zero Wire off = %T, want nil", off.Briefings)
	}
}

// cveE2E is the CVE routes through newHTTPHandler and the /api guard, with
// a scheduler that never runs: a "Scan now" stays queued. anon is a
// browser that never signs in.
type cveE2E struct {
	t    *testing.T
	db   *sqlite.DB
	cve  *cve.Service
	idp  *fakeIDP
	anon *browser
	logs *lockedBuffer
}

// startCVEE2E builds the services as run does, with fake CVE sources and
// Zero Wire on, and serves them on a TLS test server.
func startCVEE2E(t *testing.T) *cveE2E {
	t.Helper()
	dir := t.TempDir()
	cfg := stackConfig(dir)
	cfg.ZeroWireEnabled = true
	cfg.DisplayLocation = mustLocation(t, cfg.DisplayTZ)
	logs := &lockedBuffer{}
	logger := logging.New(logs, slog.LevelDebug)
	db := openE2EDB(t)
	clk := clock.System{}
	sched := newScheduler(db, clk, logger)
	notifySvc, err := notifyDeps(cfg, db, clk, sched, logger)
	if err != nil {
		t.Fatalf("notifyDeps: %v", err)
	}
	projSvc := newProjectsService(cfg, db, clk)
	stackSvc := newStacksService(cfg, db, clk, logger, projSvc)
	cveSvc, err := cveDeps(cfg, db, clk, sched, logger, stackSvc, projSvc, notifySvc, fakeCVESources(cfg))
	if err != nil {
		t.Fatalf("cveDeps: %v", err)
	}
	idp := newFakeIDP()
	anon := startE2ELogged(t, httpDeps{
		Config: cfg, DB: db, Provider: idp,
		Projects: projSvc, Stacks: stackSvc, Notify: notifySvc, CVE: cveSvc,
	}, logs)
	return &cveE2E{t: t, db: db, cve: cveSvc, idp: idp, anon: anon, logs: logs}
}

// mustLocation loads the IANA zone name.
func mustLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("LoadLocation(%q): %v", name, err)
	}
	return loc
}

// signedIn returns a browser of the same server signed in as email, with
// its CSRF token.
func (e *cveE2E) signedIn(email string) *stackBrowser {
	e.t.Helper()
	b := &browser{t: e.t, srv: e.anon.srv, client: e.anon.client, cookies: map[string]string{}}
	e.idp.signInAs(auth.Identity{Email: email, EmailVerified: true, Name: "Example Person"})
	b.signIn("/cve")
	return &stackBrowser{browser: b, csrf: b.me().CSRFToken}
}

// cveRoutes are every CVE route, with a finding id that does not exist.
var cveRoutes = [][2]string{
	{http.MethodGet, "/api/cve/findings"},
	{http.MethodGet, "/api/cve/findings/1"},
	{http.MethodPost, "/api/cve/findings/1/ignore"},
	{http.MethodPost, "/api/cve/findings/1/reopen"},
	{http.MethodPost, "/api/cve/scan"},
	{http.MethodGet, "/api/cve/projects"},
}

// TestCVERoutesEndToEnd drives the CVE routes of ADR 0020 decision 16
// through the /api guard (ADR 0007 §6) and the body policy (ADR 0009):
// no session is refused on every route, a member reads with no-store, a
// POST needs the CSRF token, "Scan now" queues one scan and then answers
// 409 while it is queued, and the ignore bound answers 413.
func TestCVERoutesEndToEnd(t *testing.T) {
	e := startCVEE2E(t)
	for _, r := range cveRoutes {
		res, body := e.anon.doBody(r[0], r[1], http.Header{"Content-Type": {"application/json"}},
			strings.NewReader(`{"reason":"x"}`))
		if res.StatusCode != http.StatusUnauthorized || errorCode(t, body) != "unauthenticated" {
			t.Errorf("%s %s with no session: status %d, body %s; want 401 unauthenticated", r[0], r[1], res.StatusCode, body)
		}
	}

	// stackMember is not an admin: the routes are for any member.
	m := e.signedIn(stackMember)
	for _, path := range []string{"/api/cve/findings", "/api/cve/projects"} {
		res, body := m.do(http.MethodGet, path, nil)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("member GET %s: status %d, body %s; want 200", path, res.StatusCode, body)
		}
		if got := res.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("member GET %s: Cache-Control %q, want no-store", path, got)
		}
	}
	for _, r := range cveRoutes[2:5] {
		res, body := m.doBody(r[0], r[1], http.Header{"Content-Type": {"application/json"}},
			strings.NewReader(`{"reason":"x"}`))
		m.want(r[0]+" "+r[1]+" without CSRF", res, body, http.StatusForbidden, "csrf")
	}

	res, body := m.call(http.MethodPost, "/api/cve/scan", nil)
	m.want("POST /api/cve/scan", res, body, http.StatusAccepted, "")
	if string(body) != `{}` {
		t.Errorf("POST /api/cve/scan body %s, want {}", body)
	}
	res, body = m.call(http.MethodPost, "/api/cve/scan", nil)
	m.want("POST /api/cve/scan again", res, body, http.StatusConflict, "duplicate")

	res, body = m.call(http.MethodGet, "/api/cve/findings", nil)
	m.want("GET /api/cve/findings", res, body, http.StatusOK, "")
	var list struct {
		DisplayTZ string `json:"display_tz"`
		Scan      struct {
			LastAt *string `json:"last_at"`
			NextAt *string `json:"next_at"`
			Active bool    `json:"active"`
		} `json:"scan"`
		ZeroWire struct {
			Enabled bool `json:"enabled"`
		} `json:"zero_wire"`
		Findings []json.RawMessage `json:"findings"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("GET /api/cve/findings: body %s: %v", body, err)
	}
	if !list.Scan.Active || list.Scan.LastAt != nil || list.Scan.NextAt == nil ||
		list.DisplayTZ != "Asia/Ho_Chi_Minh" || !list.ZeroWire.Enabled || list.Findings == nil {
		t.Errorf("GET /api/cve/findings: %s; want an active scan, no last scan, a next run, Zero Wire on and []", body)
	}
	// The next run is 06:00 in DISPLAY_TZ (ADR 0020 decision 2).
	if list.Scan.NextAt != nil {
		next, err := time.Parse(time.RFC3339, *list.Scan.NextAt)
		if err != nil || next.In(mustLocation(t, "Asia/Ho_Chi_Minh")).Hour() != 6 {
			t.Errorf("next_at %q is not 06:00 in the display zone (%v)", *list.Scan.NextAt, err)
		}
	}

	big := `{"reason":"x"}` + strings.Repeat(" ", 4096)
	res, body = m.doBody(http.MethodPost, "/api/cve/findings/1/ignore",
		http.Header{"X-Csrf-Token": {m.csrf}, "Content-Type": {"application/json"}}, strings.NewReader(big))
	m.want("POST ignore over 4 KiB", res, body, http.StatusRequestEntityTooLarge, "too_large")
	res, body = m.call(http.MethodPost, "/api/cve/findings/1/ignore", map[string]string{"reason": "Invented reason"})
	m.want("POST ignore of an unknown finding", res, body, http.StatusNotFound, "not_found")
	res, body = m.call(http.MethodPost, "/api/cve/findings/01/reopen", nil)
	m.want("POST reopen of a non-canonical id", res, body, http.StatusNotFound, "not_found")

	logs := e.logs.String()
	if strings.Contains(logs, "Invented reason") {
		t.Errorf("the logs hold the ignore reason")
	}
	if !strings.Contains(logs, `"action":"scan_now"`) {
		t.Errorf("the logs lack the Scan now line")
	}
}

// TestServerConfigurationZeroWireRow: with the CVE service wired, the
// server configuration answers the Zero Wire row from the stored
// briefings (ADR 0020 decision 21).
func TestServerConfigurationZeroWireRow(t *testing.T) {
	e := startCVEE2E(t)
	m := e.signedIn(stackMember)
	get := func() string {
		res, body := m.call(http.MethodGet, "/api/settings/server", nil)
		m.want("GET /api/settings/server", res, body, http.StatusOK, "")
		var out struct {
			ZeroWire  json.RawMessage `json:"zero_wire"`
			DisplayTZ string          `json:"display_tz"`
		}
		if err := json.Unmarshal(body, &out); err != nil || out.DisplayTZ != "Asia/Ho_Chi_Minh" {
			t.Fatalf("GET /api/settings/server: body %s (%v); want display_tz Asia/Ho_Chi_Minh", body, err)
		}
		return string(out.ZeroWire)
	}
	if got := get(); got != `{"enabled":true,"last_fetched_at":null}` {
		t.Errorf("zero_wire before a fetch = %s", got)
	}
	fetched := time.Date(2026, 12, 10, 23, 0, 7, 0, time.UTC)
	err := e.db.Write(t.Context(), func(ctx context.Context) error {
		return cvesqlite.NewStore(e.db).ReplaceBriefings(ctx, []cve.Briefing{{
			Slug: "invented-briefing", Title: "Invented title", ReviewedAt: fetched, CVEs: []string{"CVE-2026-1111"},
		}}, fetched)
	})
	if err != nil {
		t.Fatalf("store a briefing: %v", err)
	}
	if got := get(); got != `{"enabled":true,"last_fetched_at":"2026-12-10T23:00:07Z"}` {
		t.Errorf("zero_wire after a fetch = %s", got)
	}
}

// TestRunScansCVEs: run registers the cve.scan kind before the
// scheduler's Recover, so a scan a previous run left queued runs (with the
// fake sources TestMain installs) and stores an ok scan row; the findings
// route then shows it. No "unregistered kinds" warning is written.
func TestRunScansCVEs(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()
	const owner = "owner@example.com"

	ctx := context.Background()
	db, err := sqlite.Open(ctx, sqlite.Options{Dir: dataDir, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	session, err := auth.NewToken()
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewToken: %v", err)
	}
	now := time.Now()
	var jobID int64
	err = db.Write(ctx, func(ctx context.Context) error {
		var inserted bool
		jobID, inserted, err = sqlite.NewJobStore(db).Insert(ctx, jobs.NewJob{
			Kind: cve.KindScan, RunAfter: now, Now: now, UniqueKey: cve.ScanKey,
		})
		if err != nil {
			return err
		}
		if !inserted {
			return errors.New("job not inserted")
		}
		return authsqlite.NewSessionStore(db).CreateSession(ctx, auth.Session{
			IDHash: auth.HashToken(session), Email: owner, Name: "Owner Example",
			CreatedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour),
		})
	})
	if err != nil {
		_ = db.Close()
		t.Fatalf("seed: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       owner,
		"ADMIN_EMAILS":         owner,
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             dataDir,
	})
	base := "http://" + env("LISTEN_ADDR")
	var outcome, list string
	var status int
	code, stdout, stderr := serveUntilHealthyThen(t, env, func(client *http.Client) {
		outcome = waitScanRow(t, dataDir, jobID)
		req, _ := http.NewRequest(http.MethodGet, base+"/api/cve/findings", nil)
		req.Header.Set("Cookie", "__Host-oc_session="+session)
		status, list = doRequest(t, client, req)
	})
	if code != 0 {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if outcome != cve.OutcomeOK {
		t.Errorf("scan row of job %d: outcome %q, want ok", jobID, outcome)
	}
	if status != http.StatusOK || !strings.Contains(list, `"last_at":"`) {
		t.Errorf("GET /api/cve/findings: %d %s; want 200 with the scan's last_at", status, list)
	}

	lines := jsonLines(t, stdout)
	if w, ok := findLine(lines, "queued jobs of unregistered kinds"); ok {
		t.Errorf("run warned about unregistered kinds %v: cve.scan must be registered before Recover", w["kinds"])
	}
	l, ok := findLine(lines, "cve scan attempt")
	if !ok || l["outcome"] != "ok" {
		t.Errorf("cve scan attempt line = %v, want outcome ok", l)
	}
	if zw, ok := findLine(lines, "zero wire fetch"); !ok || zw["outcome"] != "network" {
		t.Errorf("zero wire fetch line = %v, want the fake feed's network outcome", zw)
	}
}

// waitScanRow polls the database in dataDir, beside the running server,
// until job jobID has a cve_scans row, for up to 20 s (the scheduler's
// tick is a second; a loaded runner may be slow), and returns its outcome.
func waitScanRow(t *testing.T, dataDir string, jobID int64) string {
	t.Helper()
	fixture, err := sql.Open("sqlite", filepath.Join(dataDir, sqlite.FileName)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Errorf("open fixture: %v", err)
		return ""
	}
	defer func() { _ = fixture.Close() }()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var outcome string
		err := fixture.QueryRowContext(context.Background(),
			"SELECT outcome FROM cve_scans WHERE job_id = ?", jobID).Scan(&outcome)
		switch {
		case err == nil:
			return outcome
		case !errors.Is(err, sql.ErrNoRows):
			t.Errorf("read scan row: %v", err)
			return ""
		}
		if time.Now().After(deadline) {
			t.Errorf("job %d has no scan row after 20 s", jobID)
			return ""
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestCVEProjects: the cve.Projects adapter answers a project's name and
// recipients, cve.ErrNotFound for a missing one, and for any other failure
// an error whose text is a fixed phrase with the id, keeping its cause.
func TestCVEProjects(t *testing.T) {
	cfg := stackConfig(t.TempDir())
	projSvc := newProjectsService(cfg, openE2EDB(t), clock.System{})
	p, err := projSvc.Create(t.Context(), projects.Core{Name: "Invented Payments"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	port := cveProjects{svc: projSvc}

	name, rcpts, err := port.NameAndRecipients(t.Context(), p.ID)
	if err != nil || name != "Invented Payments" || len(rcpts) != 0 {
		t.Errorf("NameAndRecipients(%d) = %q, %v, %v", p.ID, name, rcpts, err)
	}
	if _, _, err := port.NameAndRecipients(t.Context(), p.ID+100); !errors.Is(err, cve.ErrNotFound) {
		t.Errorf("missing project: error %v, want cve.ErrNotFound", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err = port.NameAndRecipients(ctx, p.ID)
	want := "project " + strconv.FormatInt(p.ID, 10) + ": read failed"
	if err == nil || err.Error() != want || !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled read: error %v, want %q wrapping context.Canceled", err, want)
	}
}

// TestFilterProjectName: the CVE service's filter is secretfilter.Text
// with no exemption (ADR 0020 decision 13): a plain name passes, and a
// name holding a token-shaped value does not reach a notification as it is.
func TestFilterProjectName(t *testing.T) {
	if got, err := filterProjectName("Invented Payments"); err != nil || got != "Invented Payments" {
		t.Errorf("plain name = %q, %v", got, err)
	}
	const token = "ghp_EXAMPLEexampleEXAMPLEexample0123456789" //nolint:gosec // G101: synthetic test value
	got, err := filterProjectName("Payments " + token)
	if err == nil && strings.Contains(got, token) {
		t.Errorf("a token-shaped name passes the filter: %q", got)
	}
}

// oneAdvisory is an OSV port that returns one advisory for every query,
// with every queried package and no vector.
type oneAdvisory struct{}

func (oneAdvisory) Query(_ context.Context, qs []cve.Query) ([][]string, error) {
	out := make([][]string, len(qs))
	for i := range out {
		out[i] = []string{"GHSA-aaaa-bbbb-cccc"}
	}
	return out, nil
}

func (oneAdvisory) Get(_ context.Context, id string, pkgs []cve.PackageKey) (cve.Advisory, bool, error) {
	a := cve.Advisory{ID: id, Summary: "Invented flaw", Packages: map[cve.PackageKey]cve.PackageDetail{}}
	for _, k := range pkgs {
		a.Packages[k] = cve.PackageDetail{}
	}
	return a, true, nil
}

// TestCVEDepsFiltersProjectName: the service cveDeps builds passes the
// project name of a new-findings notification through the secret filter
// (ADR 0020 decision 13), so a token-shaped name never reaches the stored
// notification's title or project.
func TestCVEDepsFiltersProjectName(t *testing.T) {
	const token = "ghp_EXAMPLEexampleEXAMPLEexample0123456789" //nolint:gosec // G101: synthetic test value
	cfg := stackConfig(t.TempDir())
	cfg.DisplayLocation = mustLocation(t, cfg.DisplayTZ)
	logger := slog.New(slog.DiscardHandler)
	db := openE2EDB(t)
	clk := clock.System{}
	sched := newScheduler(db, clk, logger)
	notifySvc, err := notifyDeps(cfg, db, clk, sched, logger)
	if err != nil {
		t.Fatalf("notifyDeps: %v", err)
	}
	projSvc := newProjectsService(cfg, db, clk)
	stackSvc := newStacksService(cfg, db, clk, logger, projSvc)
	p, err := projSvc.Create(t.Context(), projects.Core{Name: "Payments " + token})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := stackSvc.AddPackage(t.Context(), p.ID, "npm", "invented-pkg", "1.0.0"); err != nil {
		t.Fatalf("add package: %v", err)
	}
	cveSvc, err := cveDeps(cfg, db, clk, sched, logger, stackSvc, projSvc, notifySvc, cveSources{Advisories: oneAdvisory{}})
	if err != nil {
		t.Fatalf("cveDeps: %v", err)
	}
	if err := cveSvc.ScanKind().Handler(t.Context(), jobs.Job{ID: 1, Kind: cve.KindScan, Attempt: 1}); err != nil {
		t.Fatalf("scan: %v", err)
	}

	rows, err := db.Reader().QueryContext(t.Context(), "SELECT title, coalesce(project, '') FROM notifications WHERE kind = 'cve'")
	if err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	defer func() { _ = rows.Close() }()
	n := 0
	for rows.Next() {
		var title, project string
		if err := rows.Scan(&title, &project); err != nil {
			t.Fatalf("scan row: %v", err)
		}
		n++
		if strings.Contains(title, token) || strings.Contains(project, token) {
			t.Errorf("notification title %q, project %q hold the token", title, project)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if n != 1 {
		t.Errorf("%d cve notifications, want 1", n)
	}
}
