package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	authsqlite "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// The two routes of ADR 0031 decisions 3 and 4.
const (
	overviewStatus    = "/api/status"
	overviewDashboard = "/api/dashboard"
)

// overviewPaths are both routes.
var overviewPaths = []string{overviewStatus, overviewDashboard}

// The values of the filled server beyond those of runs_e2e_test.go.
const (
	overviewBusyTitle   = "Checkout is slow on the bilby host"
	overviewQueuedTitle = "Queue depth is high"
	overviewUploader    = "uploader@example.test"
	overviewDocError    = "DOCUMENTERRORNUMBAT"
	overviewSendError   = "SENDERRORNUMBAT"
	overviewJobError    = "JOBERRORNUMBAT"
	overviewRequester   = "requester@example.test"
	overviewIgnoreText  = "IGNOREREASONNUMBAT"
	// overviewHint stands in for the last 4 characters of a webhook token:
	// '-' and 'Z' keep it out of ids, hex and times.
	overviewHint = "Zq-Z"
)

// overviewE2E is the program itself, started by run over the store in dir,
// with a session made beforehand for each person: Google is the one part
// these tests cannot sign in with. fixture reads and changes the store
// beside it.
type overviewE2E struct {
	*stackE2E
	sessions map[string]string // by email
	fixture  *sql.DB
}

// seedOverview opens the store in the DATA_DIR of env, which no server uses,
// stores a session for the member, the admin and a person the allowlist does
// not admit, calls more when it is not nil, and returns the sessions by
// email.
func seedOverview(t *testing.T, env map[string]string, more func(cfg config.Config, db *sqlite.DB)) map[string]string {
	t.Helper()
	cfg, err := config.Load(envOf(env))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	db, err := sqlite.Open(t.Context(), sqlite.Options{Dir: cfg.DataDir, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()
	sessions := map[string]string{}
	now := time.Now()
	for _, email := range []string{stackMember, stackAdmin, e2eStranger} {
		token, err := auth.NewToken()
		if err != nil {
			t.Fatalf("NewToken: %v", err)
		}
		err = db.Write(t.Context(), func(ctx context.Context) error {
			return authsqlite.NewSessionStore(db).CreateSession(ctx, auth.Session{
				IDHash: auth.HashToken(token), Email: email, Name: "Example Person",
				CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour),
			})
		})
		if err != nil {
			t.Fatalf("create a session: %v", err)
		}
		sessions[email] = token
	}
	if more != nil {
		more(cfg, db)
	}
	return sessions
}

// startOverviewE2E starts run with env, at debug level, and waits until it
// is ready. It stops at the end of the test.
func startOverviewE2E(t *testing.T, env, sessions map[string]string) *overviewE2E {
	t.Helper()
	env = maps.Clone(env)
	env["LISTEN_ADDR"] = freeAddr(t)
	env["LOG_LEVEL"] = "debug"

	fixture, err := sql.Open("sqlite", filepath.Join(env["DATA_DIR"], sqlite.FileName)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	t.Cleanup(func() { _ = fixture.Close() })

	logs := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		var err error
		if code := run(ctx, nil, envOf(env), nil, logs, logs); code != exitOK {
			err = fmt.Errorf("run() = %d", code)
		}
		done <- err
	}()
	tr := &http.Transport{}
	e := &overviewE2E{
		stackE2E: &stackE2E{
			t: t, addr: env["LISTEN_ADDR"], client: &http.Client{Transport: tr, Timeout: rawWait},
			logs: logs, cancel: cancel, done: done,
		},
		sessions: sessions,
		fixture:  fixture,
	}
	t.Cleanup(tr.CloseIdleConnections)
	t.Cleanup(e.stop)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("log:\n%s", logs.String())
		}
	})
	waitFor(t, "a ready server", func() bool {
		res, err := e.client.Get("http://" + e.addr + "/healthz")
		if err != nil {
			return false
		}
		_ = res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	return e
}

// browser returns a new browser with the session of email, or none for "".
func (e *overviewE2E) browser(email string) *browser {
	b := &browser{t: e.t, srv: &httptest.Server{URL: "http://" + e.addr}, client: e.client, cookies: map[string]string{}}
	if email != "" {
		b.cookies[sessionCookie] = e.sessions[email]
	}
	return b
}

// signedIn returns a new browser with the session of email and its CSRF
// token.
func (e *overviewE2E) signedIn(email string) *stackBrowser {
	e.t.Helper()
	b := e.browser(email)
	return &stackBrowser{browser: b, csrf: b.me().CSRFToken}
}

// waitJobs waits until the job of each of the four recurring kinds has run
// and the store holds running running jobs and queued queued ones, of which
// waiting were never tried: nothing then starts before a retry is due.
func (e *overviewE2E) waitJobs(running, queued, waiting int) {
	e.t.Helper()
	want := [4]int{4, running, queued, waiting}
	var got [4]int
	defer func() {
		if got != want {
			e.t.Logf("recurring kinds done, running, queued, never tried = %v, want %v", got, want)
		}
	}()
	waitFor(e.t, "the jobs to settle", func() bool {
		err := e.fixture.QueryRowContext(context.Background(), `SELECT
			count(DISTINCT kind) FILTER (WHERE period_at IS NOT NULL AND state = 'succeeded'),
			count(*) FILTER (WHERE state = 'running'),
			count(*) FILTER (WHERE state = 'queued'),
			count(*) FILTER (WHERE state = 'queued' AND attempts = 0) FROM jobs`).
			Scan(&got[0], &got[1], &got[2], &got[3])
		if err != nil {
			e.t.Fatalf("read the jobs: %v", err)
		}
		return got == want
	})
}

// exec runs a statement on the store and fails unless it changes a row, or
// is a change of the schema.
func (e *overviewE2E) exec(query string, args ...any) {
	e.t.Helper()
	res, err := e.fixture.ExecContext(context.Background(), query, args...)
	if err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
	if n, err := res.RowsAffected(); !strings.HasPrefix(query, "ALTER") && (err != nil || n == 0) {
		e.t.Fatalf("%s: changed %d rows, %v; want some", query, n, err)
	}
}

var (
	jsonNow     = regexp.MustCompile(`"now":"[^"]*"`)
	jsonTime    = regexp.MustCompile(`"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ"`)
	jsonRunning = regexp.MustCompile(`"running_ms":\d+`)
)

// steady returns an answer with "T" in place of every time in UTC and 0 for
// the running time of a run: what is left is the same on every run of a
// test.
func steady(body string) string {
	return jsonRunning.ReplaceAllString(jsonTime.ReplaceAllString(body, `"T"`), `"running_ms":0`)
}

// wantSame reads path as a member and as an admin, fails unless both get a
// 200 with no-store and the same bytes, the server's clock aside, and
// returns the member's.
func (e *overviewE2E) wantSame(path string) string {
	e.t.Helper()
	var bodies []string
	for _, email := range []string{stackMember, stackAdmin} {
		res, body := e.browser(email).do(http.MethodGet, path, nil)
		if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" ||
			res.Header.Get("Content-Type") != "application/json; charset=utf-8" {
			e.t.Fatalf("GET %s: status %d, header %v, body %s; want 200 JSON with no-store", path, res.StatusCode, res.Header, body)
		}
		bodies = append(bodies, string(body))
	}
	if m, a := jsonNow.ReplaceAllString(bodies[0], ""), jsonNow.ReplaceAllString(bodies[1], ""); m != a {
		e.t.Errorf("GET %s: a member and an admin get different answers\nmember %s\nadmin  %s", path, m, a)
	}
	return bodies[0]
}

// wantAnswer fails unless both roles get want from path, compared as steady
// leaves it.
func (e *overviewE2E) wantAnswer(path, want string) {
	e.t.Helper()
	if got := steady(e.wantSame(path)); got != want {
		e.t.Errorf("GET %s =\n%s\nwant\n%s", path, got, want)
	}
}

// accessLevels returns the level of the access-log lines of logs by method,
// route, path and status, failing when equal requests have different levels.
func accessLevels(t *testing.T, logs string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, l := range runLines(t, logs, "http request") {
		key := fmt.Sprintf("%v [%v] %v %v", l["method"], l["route"], l["path"], l["status"])
		level, _ := l["level"].(string)
		if prev, ok := out[key]; ok && prev != level {
			t.Errorf("%s was logged at %s and at %s", key, prev, level)
		}
		out[key] = level
	}
	return out
}

// TestOverviewEmptyE2E starts run twice on a store with nothing in it. The
// first start has only INVESTIGATOR=api configured: its investigator is ready
// from the start (ADR 0033 decision 11), both routes answer with zeros, the
// guard and the common rules hold for both, and only their 200 is a debug line.
// The second has no INVESTIGATOR: its investigator is off, whether or not a key
// is set, the last run of the first start is still shown, and a part that
// cannot be read makes the whole answer 500 with one fault line (ADR 0031
// decisions 1 to 4 and 12).
func TestOverviewEmptyE2E(t *testing.T) {
	const queryMark = "QUERYNUMBAT"
	keepDefaultLogger(t)
	env := runsEnv(t.TempDir())
	env["INVESTIGATOR"] = "api"
	env["ANTHROPIC_API_KEY"] = anthropicE2EKey
	sessions := seedOverview(t, env, nil)
	e := startOverviewE2E(t, env, sessions)
	e.waitJobs(0, 0, 0)

	e.wantAnswer(overviewStatus, `{"display_tz":"Asia/Ho_Chi_Minh","investigator":{"state":"ready","mode":"api"},`+
		`"scheduler":{"state":"running","last_run_at":"T"},"company_mcp":{"state":"off"},"secret_filter":{"state":"on"},`+
		`"badges":{"investigating":0,"new_urgent_findings":0}}`)
	e.wantAnswer(overviewDashboard, `{"display_tz":"Asia/Ho_Chi_Minh","now":"T","alerts":{"newrelic":0,"azure":0},`+
		`"runs":{"investigating":0,"queued":0,"limit":2,"current":[]},"budget":{"tokens":200000,"turns":30,"minutes":10},`+
		`"cves":{"new":{"critical":0,"high":0,"medium":0,"low":0},"scan":{"last_at":"T","failed_at":null,"active":false}},`+
		`"documents":{"count":0,"size_bytes":0,"without_text":0},"activity":{"alerts":[],"findings":[]},`+
		`"webhooks":[{"source":"newrelic","state":"not_set","last_accepted_at":null},`+
		`{"source":"azure","state":"not_set","last_accepted_at":null}],`+
		`"channels":[{"channel":"email","state":"not_configured","failed_attempts":0,"last_at":null},`+
		`{"channel":"chat","state":"not_configured","failed_attempts":0,"last_at":null}]}`)

	member := e.signedIn(stackMember)
	for _, path := range overviewPaths {
		res, body := e.browser("").do(http.MethodGet, path, nil)
		wantRefusal(t, "GET "+path+" signed out", res, body, http.StatusUnauthorized, "unauthenticated")
		res, body = e.browser(e2eStranger).do(http.MethodGet, path, nil)
		wantRefusal(t, "GET "+path+" off the allowlist", res, body, http.StatusUnauthorized, "unauthenticated")
		res, body = member.do(http.MethodGet, path+"?x="+queryMark, nil)
		wantRefusal(t, "GET "+path+" with a parameter", res, body, http.StatusBadRequest, "bad_request")
		res, body = member.call(http.MethodPost, path, nil)
		wantRefusal(t, "POST "+path, res, body, http.StatusMethodNotAllowed, "method_not_allowed")
		res, body = member.do(http.MethodGet, path+"/x", nil)
		wantRefusal(t, "GET "+path+"/x", res, body, http.StatusNotFound, "not_found")
	}
	logs := e.stopAndLogs()

	wantLevels := map[string]string{"GET [GET /healthz] /healthz 200": "DEBUG", "GET [GET /api/me] /api/me 200": "INFO"}
	for _, path := range overviewPaths {
		maps.Copy(wantLevels, map[string]string{
			"GET [GET " + path + "] " + path + " 200": "DEBUG",
			"GET [GET " + path + "] " + path + " 400": "INFO",
			"GET [/api/] " + path + " 401":            "INFO",
			"POST [/api/] " + path + " 405":           "INFO",
			"GET [/api/] " + path + "/x 404":          "INFO",
		})
	}
	got := accessLevels(t, logs)
	delete(got, "GET [GET /healthz] /healthz 503") // when asked before it was ready
	if !maps.Equal(got, wantLevels) {
		t.Errorf("access-log levels = %v\nwant %v", got, wantLevels)
	}
	if l := runLines(t, logs, "overview: request failed"); len(l) != 0 {
		t.Errorf("fault lines = %v, want none", l)
	}
	wantNoErrorLine(t, logs)
	assertLogOmits(t, logs, map[string]string{
		"query": queryMark, "member": stackMember, "admin": stackAdmin, "stranger": e2eStranger,
		"Anthropic key": anthropicE2EKey,
	})

	// The jobs of today ran, so the next start has none to run: what it says
	// of the last one is what it read from the store.
	e.exec("UPDATE jobs SET started_at = started_at - 86400000 WHERE started_at IS NOT NULL")
	delete(env, "INVESTIGATOR") // the key stays, and is not used
	e = startOverviewE2E(t, env, sessions)
	if got, want := e.wantSame(overviewStatus), `"investigator":{"state":"off","mode":"off"}`; !strings.Contains(got, want) {
		t.Errorf("GET %s without INVESTIGATOR = %s, want it to hold %s", overviewStatus, got, want)
	}
	lastRun := ""
	waitFor(t, "the last run of the store", func() bool {
		var ms int64
		if err := e.fixture.QueryRowContext(t.Context(), "SELECT max(started_at) FROM jobs").Scan(&ms); err != nil {
			t.Fatalf("read the last start: %v", err)
		}
		lastRun = `"scheduler":{"state":"running","last_run_at":"` + time.UnixMilli(ms).UTC().Format(time.RFC3339) + `"}`
		return strings.Contains(e.wantSame(overviewStatus), lastRun)
	})

	// Without its table the CVE domain cannot be read, and both answers need
	// it.
	e.exec("ALTER TABLE cve_findings RENAME TO cve_findings_away")
	member = e.signedIn(stackMember)
	var requestIDs []string
	for _, path := range overviewPaths {
		res, body := member.do(http.MethodGet, path, nil)
		wantRefusal(t, "GET "+path+" without a table", res, body, http.StatusInternalServerError, "internal")
		if want := `{"error":{"code":"internal","message":"internal error"}}`; string(body) != want {
			t.Errorf("GET %s without a table: body %s, want %s", path, body, want)
		}
		requestIDs = append(requestIDs, res.Header.Get("X-Request-Id"))
	}
	logs = e.stopAndLogs()
	faults := runLines(t, logs, "overview: request failed")
	if len(faults) != len(overviewPaths) {
		t.Fatalf("fault lines = %v, want one for each route", faults)
	}
	for i, l := range faults {
		want := map[string]any{
			"time": l["time"], "level": "ERROR", "msg": "overview: request failed",
			"part": "cve", "class": "other", "cause": "*sqlite.Error", "request_id": requestIDs[i],
		}
		if !maps.Equal(l, want) {
			t.Errorf("fault line = %v, want %v", l, want)
		}
	}
	got = accessLevels(t, logs)
	for _, path := range overviewPaths {
		if key := "GET [GET " + path + "] " + path + " 500"; got[key] != "INFO" {
			t.Errorf("%s: logged at %q, want INFO", key, got[key])
		}
	}
	assertLogOmits(t, logs, map[string]string{"error text": "no such table", "table": "cve_findings"})
}

// overviewOSV is an OSV port with one advisory for each of two packages: a
// critical one that is fixed and a medium one that is not.
type overviewOSV struct{}

func (overviewOSV) Query(_ context.Context, qs []cve.Query) ([][]string, error) {
	out := make([][]string, len(qs))
	for i, q := range qs {
		out[i] = []string{"GHSA-" + q.Name}
	}
	return out, nil
}

func (overviewOSV) Get(_ context.Context, id string, pkgs []cve.PackageKey) (cve.Advisory, bool, error) {
	detail := cve.PackageDetail{Vectors: []cve.Vector{{Type: cve.VectorV3, Vector: "CVSS:3.0/AV:N/AC:L/PR:N/UI:R/S:U/C:N/I:H/A:N"}}}
	if id == "GHSA-aaaa" {
		detail = cve.PackageDetail{
			Vectors: []cve.Vector{{Type: cve.VectorV3, Vector: "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H"}},
			Fixed:   []string{"1.0.1"},
		}
	}
	a := cve.Advisory{ID: id, Summary: "Invented flaw", Packages: map[cve.PackageKey]cve.PackageDetail{}}
	for _, k := range pkgs {
		a.Packages[k] = detail
	}
	return a, true, nil
}

// startFilledOverviewE2E starts the program with every part configured and
// something to show for each: a reported run with a fix, a run being
// investigated with a second alert attached, a queued one, two new findings,
// documents, an email that will be tried again and a sent Chat message. It
// returns the New Relic webhook's token too.
func startFilledOverviewE2E(t *testing.T) (*overviewE2E, string) {
	t.Helper()
	keepDefaultLogger(t)
	newCVESources = func(config.Config) cveSources { return cveSources{Advisories: overviewOSV{}} }
	t.Cleanup(func() { newCVESources = fakeCVESources })
	useCompanyMCP(t, &fakeCompany{list: listCompanyTools})
	email, chat := newTestEmail(), newTestChat()
	email.failWith(&notify.SendError{Text: "synthetic refusal"})
	useNotifiers(t, email, chat)
	// Run 1 reports; the next one stays open after its first turn.
	report := newTestInvestigator(false)
	var calls atomic.Int32
	useInvestigator(t, investigatorFunc(func(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
		if calls.Add(1) == 1 {
			return report.Investigate(ctx, req)
		}
		if err := req.Turn(ctx, investigations.TurnReport{Usage: runsTurn1}); err != nil {
			return investigations.Outcome{}, err
		}
		<-ctx.Done()
		return investigations.Outcome{}, context.Cause(ctx)
	}))

	env := cliEnv(t, t.TempDir())
	env["INVESTIGATION_CONCURRENCY"] = "1"
	sessions := seedOverview(t, env, func(cfg config.Config, db *sqlite.DB) {
		projSvc := newProjectsService(cfg, db, clock.System{})
		shop, err := projSvc.Create(t.Context(), projects.Core{Name: runsProject, NewRelicApps: []string{runsApp}})
		if err != nil {
			t.Fatalf("create project: %v", err)
		}
		if _, err := projSvc.SetRecipients(t.Context(), shop.ID, []string{runsRecipient}); err != nil {
			t.Fatalf("set recipients: %v", err)
		}
		stackSvc := newStacksService(cfg, db, clock.System{}, slog.New(slog.DiscardHandler), projSvc)
		for _, name := range []string{"aaaa", "bbbb"} {
			if _, err := stackSvc.AddPackage(t.Context(), shop.ID, "npm", name, "1.0.0"); err != nil {
				t.Fatalf("add package %s: %v", name, err)
			}
		}
		seedDocuments(t, db)
	})
	e := startOverviewE2E(t, env, sessions)
	_, tok := e.signedIn(stackAdmin).webhookURL("newrelic", "")

	member := e.signedIn(stackMember)
	// waitNewest waits until the newest alert's run is in state after turns.
	waitNewest := func(state string, turns int) {
		t.Helper()
		waitFor(t, "the newest alert's run "+state, func() bool {
			d := readScreen[struct {
				Activity struct {
					Alerts []struct {
						State string `json:"state"`
						Turns int    `json:"turns"`
					} `json:"alerts"`
				} `json:"activity"`
			}](t, member, overviewDashboard)
			a := d.Activity.Alerts
			return len(a) > 0 && a[0].State == state && a[0].Turns == turns
		})
	}
	e.alert(tok, "e2e-overview-0001", runsTitle, runsApp)
	waitNewest("reported", 2)
	e.alert(tok, "e2e-overview-0002", overviewBusyTitle, runsApp)
	waitNewest("investigating", 1)
	e.alert(tok, "e2e-overview-0002", overviewBusyTitle, runsApp)
	e.alert(tok, "e2e-overview-0003", overviewQueuedTitle)
	// Running: run 2. Queued: run 3, never tried, and the emails of the
	// findings and of the report, to be tried again in a minute.
	e.waitJobs(1, 3, 1)
	return e, tok
}

// seedDocuments stores four documents: one with text, one without, one that
// failed and a deleted one.
func seedDocuments(t *testing.T, db *sqlite.DB) {
	t.Helper()
	now := time.Now().UnixMilli()
	err := db.Write(t.Context(), func(ctx context.Context) error {
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		for i, d := range []struct {
			state              string
			reason             any
			deletedAt, deletor any
		}{
			{state: "extracted"},
			{state: "no_text"},
			{state: "failed", reason: overviewDocError},
			{state: "no_text", deletedAt: now, deletor: overviewUploader},
		} {
			if _, err := q.ExecContext(ctx, `INSERT INTO documents (name, type, size_bytes, hash, state, failure_reason,
				uploaded_at, uploaded_by, uploaded_by_name, deleted_at, deleted_by) VALUES (?, 'pdf', ?, ?, ?, ?, ?, ?, '', ?, ?)`,
				fmt.Sprintf("runbook-%d.pdf", i), 1000<<i, strings.Repeat(fmt.Sprint(i), 64), d.state, d.reason,
				now, overviewUploader, d.deletedAt, d.deletor); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed the documents: %v", err)
	}
}

// TestOverviewE2E: both routes of the program show what every part holds,
// with every member of the answers, and the same to a member and an admin;
// their 200 is a debug line and a 401 an info line (ADR 0031 decisions 2 to
// 11).
func TestOverviewE2E(t *testing.T) {
	e, _ := startFilledOverviewE2E(t)

	e.wantAnswer(overviewStatus, `{"display_tz":"Asia/Ho_Chi_Minh","investigator":{"state":"ready","mode":"cli"},`+
		`"scheduler":{"state":"running","last_run_at":"T"},"company_mcp":{"state":"reachable"},"secret_filter":{"state":"on"},`+
		`"badges":{"investigating":1,"new_urgent_findings":1}}`)
	alert := func(event, investigation int, title string, project int, name string, first bool, state string, turns int, fix bool) string {
		return fmt.Sprintf(`{"event_id":%d,"at":"T","severity":"high","investigation_id":%d,"title":%q,"source":"newrelic",`+
			`"project_id":%d,"project":%q,"first":%t,"state":%q,"end_reason":null,"turns":%d,"has_fix":%t}`,
			event, investigation, title, project, name, first, state, turns, fix)
	}
	e.wantAnswer(overviewDashboard, `{"display_tz":"Asia/Ho_Chi_Minh","now":"T","alerts":{"newrelic":4,"azure":0},`+
		`"runs":{"investigating":1,"queued":1,"limit":1,"current":[{"investigation_id":2,"title":"`+overviewBusyTitle+`",`+
		`"source":"newrelic","number":1,"started_at":"T","turns":1,"tokens":120,"running_ms":0}]},`+
		`"budget":{"tokens":200000,"turns":30,"minutes":10},`+
		`"cves":{"new":{"critical":1,"high":0,"medium":1,"low":0},"scan":{"last_at":"T","failed_at":null,"active":false}},`+
		`"documents":{"count":3,"size_bytes":7000,"without_text":1},"activity":{"alerts":[`+strings.Join([]string{
		alert(4, 3, overviewQueuedTitle, 1, "Unassigned", true, "queued", 0, false),
		alert(3, 2, overviewBusyTitle, 2, runsProject, false, "investigating", 1, false),
		alert(2, 2, overviewBusyTitle, 2, runsProject, true, "investigating", 1, false),
		alert(1, 1, runsTitle, 2, runsProject, true, "reported", 2, true),
	}, ",")+`],"findings":[`+
		`{"finding_id":1,"at":"T","severity":"critical","advisory_id":"GHSA-aaaa","package":"aaaa","installed":"1.0.0",`+
		`"fixed":"1.0.1","source":"by_hand","project_id":2,"project":"`+runsProject+`","state":"open","new":true},`+
		`{"finding_id":2,"at":"T","severity":"medium","advisory_id":"GHSA-bbbb","package":"bbbb","installed":"1.0.0",`+
		`"fixed":null,"source":"by_hand","project_id":2,"project":"`+runsProject+`","state":"open","new":true}]},`+
		`"webhooks":[{"source":"newrelic","state":"set","last_accepted_at":"T"},`+
		`{"source":"azure","state":"not_set","last_accepted_at":null}],`+
		`"channels":[{"channel":"email","state":"retrying","failed_attempts":1,"last_at":"T"},`+
		`{"channel":"chat","state":"working","failed_attempts":0,"last_at":"T"}]}`)
	for _, path := range overviewPaths {
		res, body := e.browser("").do(http.MethodGet, path, nil)
		wantRefusal(t, "GET "+path+" signed out", res, body, http.StatusUnauthorized, "unauthenticated")
	}

	got := accessLevels(t, e.stopAndLogs())
	for _, path := range overviewPaths {
		for key, want := range map[string]string{
			"GET [GET " + path + "] " + path + " 200": "DEBUG",
			"GET [/api/] " + path + " 401":            "INFO",
		} {
			if got[key] != want {
				t.Errorf("%s: logged at %q, want %s", key, got[key], want)
			}
		}
	}
}

// TestOverviewE2ESentinels: what neither answer may hold is in the store and
// the configuration behind the filled server, and reaches neither answer,
// for a member or an admin, nor the log (ADR 0031 decisions 2 and 20).
func TestOverviewE2ESentinels(t *testing.T) {
	e, tok := startFilledOverviewE2E(t)
	// Planted past the program, so only these two routes could show them.
	e.exec("UPDATE webhook_tokens SET last4 = ?", overviewHint)
	e.exec("UPDATE notification_sends SET last_error = ?", overviewSendError)
	e.exec("UPDATE jobs SET last_error = ?", overviewJobError)
	e.exec("UPDATE investigation_runs SET origin = 'rerun', requested_by = ?", overviewRequester)
	e.exec("UPDATE investigation_deliveries SET requested_by = ?", overviewRequester)
	e.exec("UPDATE cve_findings SET state = 'ignored', ignored_at = 1, ignored_by = ?, ignore_reason = ? WHERE severity = 'medium'",
		overviewRequester, overviewIgnoreText)

	secrets := map[string]string{
		"path hint": overviewHint, "email target": noticeEmailTarget, "chat target": noticeChatTarget,
		"mail from": "notify@example.test", "recipient": runsRecipient, "send error": overviewSendError,
		"job error": overviewJobError, "report summary": runsSummary, "report finding": runsFinding, "report fix": runsFix,
		"search argument": `"disk"`, "requested_by": overviewRequester, "ignore reason": overviewIgnoreText,
		"document error": overviewDocError, "uploader": overviewUploader,
		"member email": stackMember, "admin email": stackAdmin,
		"configured secret": secretMark, "company host": companyE2EHost, "company path": companyE2EPath,
	}
	if len(tok) != 43 {
		t.Fatalf("the webhook token has %d characters, want 43", len(tok))
	}
	for _, email := range []string{stackMember, stackAdmin} {
		// The planted webhook, email, report and finding are all shown.
		_, body := e.browser(email).do(http.MethodGet, overviewDashboard, nil)
		for _, shown := range []string{
			`{"source":"newrelic","state":"set"`, `"state":"retrying"`, `"has_fix":true`, `"state":"ignored"`,
		} {
			if !bytes.Contains(body, []byte(shown)) {
				t.Errorf("GET %s as %s does not show %s: %s", overviewDashboard, email, shown, body)
			}
		}
		for _, path := range overviewPaths {
			res, body := e.browser(email).do(http.MethodGet, path, nil)
			if res.StatusCode != http.StatusOK || !json.Valid(body) {
				t.Fatalf("GET %s: status %d, body %s; want 200 JSON", path, res.StatusCode, body)
			}
			lower := strings.ToLower(string(body) + fmt.Sprint(res.Header))
			for _, what := range slices.Sorted(maps.Keys(secrets)) {
				if strings.Contains(lower, strings.ToLower(secrets[what])) {
					t.Errorf("GET %s as %s holds the %s: %s", path, email, what, body)
				}
			}
			assertNoToken(t, string(body), "answer of "+path, tok)
		}
	}

	logs := e.stopAndLogs()
	assertLogOmits(t, logs, secrets)
	assertNoToken(t, logs, "webhook token", tok)
}

// TestOverviewNeedsEveryPart: both routes are mounted when every service they
// read is set, and neither is when any one of them is missing.
func TestOverviewNeedsEveryPart(t *testing.T) {
	cfg, err := config.Load(envOf(runsEnv(t.TempDir())))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	logs := &lockedBuffer{}
	logger := logging.New(logs, slog.LevelDebug)
	ctx, db, clk := t.Context(), openE2EDB(t), clock.System{}
	sched := newScheduler(db, clk, logger) // never run
	projSvc := newProjectsService(cfg, db, clk)
	notifySvc, err := notifyDeps(cfg, db, clk, sched, logger)
	if err != nil {
		t.Fatalf("notifyDeps: %v", err)
	}
	cveSvc, err := cveDeps(cfg, db, clk, sched, logger, newStacksService(cfg, db, clk, logger, projSvc), projSvc,
		notifySvc, fakeCVESources(cfg))
	if err != nil {
		t.Fatalf("cveDeps: %v", err)
	}
	docs, err := knowledgeDeps(cfg, db, sched, logger)
	if err != nil {
		t.Fatalf("knowledgeDeps: %v", err)
	}
	inv, err := startInvestigator(ctx, logger)
	if err != nil {
		t.Fatalf("startInvestigator: %v", err)
	}
	t.Cleanup(func() { _ = inv.Close() })
	runs, _, err := runsDeps(ctx, cfg, db, clk, sched, logger, notifySvc, projSvc, inv)
	if err != nil {
		t.Fatalf("runsDeps: %v", err)
	}
	hooks, err := monitoringDeps(ctx, cfg, db, clk, logger, projSvc, runs)
	if err != nil {
		t.Fatalf("monitoringDeps: %v", err)
	}
	idp := newFakeIDP()
	idp.signInAs(auth.Identity{Email: stackMember, EmailVerified: true, Name: "Example Person"})

	for _, tt := range []struct {
		name   string
		remove func(d *httpDeps)
		want   int
	}{
		{"every service", func(*httpDeps) {}, http.StatusOK},
		{"no Runs", func(d *httpDeps) { d.Runs = nil }, http.StatusNotFound},
		{"no CVE", func(d *httpDeps) { d.CVE = nil }, http.StatusNotFound},
		{"no Knowledge", func(d *httpDeps) { d.Knowledge = nil }, http.StatusNotFound},
		{"no Monitoring", func(d *httpDeps) { d.Monitoring = nil }, http.StatusNotFound},
		{"no Notify", func(d *httpDeps) { d.Notify = nil }, http.StatusNotFound},
		{"no Scheduler", func(d *httpDeps) { d.Scheduler = nil }, http.StatusNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := httpDeps{
				Config: cfg, DB: db, Provider: idp,
				Runs: runs, CVE: cveSvc, Knowledge: docs, Monitoring: hooks, Notify: notifySvc, Scheduler: sched,
			}
			tt.remove(&d)
			member := startE2ELogged(t, d, logs)
			member.signIn("/")
			for _, path := range overviewPaths {
				if res, body := member.do(http.MethodGet, path, nil); res.StatusCode != tt.want {
					t.Errorf("GET %s: status %d, body %s; want %d", path, res.StatusCode, body, tt.want)
				}
			}
		})
	}
}
