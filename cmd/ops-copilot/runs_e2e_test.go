package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/anthropicapi"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/claudecli"
	invsqlite "github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// realNewInvestigatorAdapter is the binary's newInvestigatorAdapter, kept
// before any test replaces it: package variables are set before TestMain
// runs.
var realNewInvestigatorAdapter = newInvestigatorAdapter

// runWait bounds every wait for a run's state in these tests: the run job
// is claimed on the nudge of its Enqueue, so the waits are short.
const runWait = 10 * time.Second

// The values of the run end-to-end tests. Only synthetic hosts, emails and
// texts appear here; each text is in no other value of these tests, so a
// log line that holds one leaks it.
const (
	runsRecipient = "oncall@" + stackMailDomain
	runsTitle     = "Disk full on the quokka worker"
	runsProject   = "Wombat shop"
	runsApp       = "wombat-api"
	runsSummary   = "The numbat volume filled."
	runsFinding   = "The worker's numbat volume filled with rotated logs."
	runsFix       = "Rotate the platypus logs daily."
	// runsReport is the final answer of the reporting investigator, in the
	// report format of ADR 0024 decision 13.
	runsReport = `{"summary":"` + runsSummary + `","finding":"` + runsFinding +
		`","fix":{"kind":"text","text":"` + runsFix + `"}}`
	// warnNoInvestigator is the start's one warning when this binary has no
	// investigator (ADR 0024 decision 3).
	warnNoInvestigator = "investigations: no investigator; runs fail with investigator_off"
)

// The usage of the reporting investigator's two turns: 120 and 250 counted
// tokens (ADR 0024 decision 2).
var (
	runsTurn1 = investigations.Usage{Input: 100, Output: 20, CacheRead: 999}
	runsTurn2 = investigations.Usage{Input: 200, Output: 50}
)

// testInvestigator is the investigator of these tests in place of an
// adapter. When block is false it calls search_docs once through the tool
// set and returns runsReport; when block is true it waits until its
// context ends. Each Investigate first sends its run's id on started,
// when there is room.
type testInvestigator struct {
	block   bool
	started chan int64
}

func newTestInvestigator(block bool) *testInvestigator {
	return &testInvestigator{block: block, started: make(chan int64, 64)}
}

func (f *testInvestigator) Investigate(ctx context.Context, req investigations.Request) (investigations.Outcome, error) {
	select {
	case f.started <- req.Run.Info().ID:
	default:
	}
	if f.block {
		<-ctx.Done()
		return investigations.Outcome{}, context.Cause(ctx)
	}
	if err := req.Turn(ctx, investigations.TurnReport{Usage: runsTurn1}); err != nil {
		return investigations.Outcome{}, err
	}
	if a := req.Tools.Call(ctx, req.Run, "search_docs", json.RawMessage(`{"query":"disk"}`)); a.IsError() {
		return investigations.Outcome{}, errors.New("test investigator: search_docs answered " + string(a.Outcome))
	}
	if err := req.Turn(ctx, investigations.TurnReport{Usage: runsTurn2, Final: true, Text: runsReport}); err != nil {
		return investigations.Outcome{Text: runsReport}, err
	}
	return investigations.Outcome{Text: runsReport}, nil
}

// useInvestigator makes newInvestigatorAdapter return inv until the test
// ends.
func useInvestigator(t *testing.T, inv investigations.Investigator) {
	t.Helper()
	newInvestigatorAdapter = func(config.Config, string, *slog.Logger) (investigations.Investigator, error) {
		return inv, nil
	}
	t.Cleanup(func() { newInvestigatorAdapter = realNewInvestigatorAdapter })
}

// runsEnv is the environment of the run end-to-end tests, with dir as
// DATA_DIR.
func runsEnv(dir string) map[string]string {
	return map[string]string{
		"PUBLIC_URL":           stackOrigin,
		"GOOGLE_CLIENT_ID":     "client.apps.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       stackMember + "," + stackAdmin,
		"ALLOWED_DOMAINS":      stackMailDomain,
		"ADMIN_EMAILS":         stackAdmin,
		"DATA_DIR":             dir,
		"DISPLAY_TZ":           "Asia/Ho_Chi_Minh",
		"ZERO_WIRE_ENABLED":    "false",
	}
}

// runsE2E is the whole server as run wires it, with the fake Google
// provider in place of Google: the configuration read by config.Load, the
// store, the scheduler with every kind run registers but cve.scan,
// platform.backup and platform.retention, the notifications, the projects,
// the document library, the investigator's endpoint, the run service with
// its kind, the start-up reset, the scheduler's Recover, the library's
// start, the webhook tokens and the public port with the run and screen
// routes, served beside the endpoint, the scheduler and the investigator's
// start-up check (runTogether), in run's order.
type runsE2E struct {
	*stackE2E
	cfg      config.Config
	db       *sqlite.DB
	store    *invsqlite.Store
	sched    *jobs.Scheduler
	runs     *investigations.RunService
	projects *projects.Service
}

// startRunsE2E starts the stack with env; it stops at the end of the
// test, before the store closes.
func startRunsE2E(t *testing.T, env map[string]string) *runsE2E {
	t.Helper()
	cfg, err := config.Load(envOf(env))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	logs := &lockedBuffer{}
	logger := logging.New(logs, slog.LevelDebug)
	ctx := context.Background()
	clk := clock.System{}

	db, err := sqlite.Open(ctx, sqlite.Options{Dir: cfg.DataDir, Logger: logger})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	sched := newScheduler(db, clk, logger)
	oauthSvc := newOAuthService(cfg, db, clk, logger)
	if err := sched.Register(oauthSvc.CleanupKind()); err != nil {
		t.Fatalf("register oauth cleanup: %v", err)
	}
	notifySvc, err := notifyDeps(cfg, db, clk, sched, logger)
	if err != nil {
		t.Fatalf("notifyDeps: %v", err)
	}
	projSvc := newProjectsService(cfg, db, clk)
	stackSvc := newStacksService(cfg, db, clk, logger, projSvc)
	docs, err := knowledgeDeps(cfg, db, sched, logger)
	if err != nil {
		t.Fatalf("knowledgeDeps: %v", err)
	}
	inv, err := startInvestigator(ctx, logger, investigatorTools(docs)...)
	if err != nil {
		t.Fatalf("startInvestigator: %v", err)
	}
	t.Cleanup(func() { _ = inv.Close() })
	runs, invMode, err := runsDeps(ctx, cfg, db, clk, sched, logger, notifySvc, projSvc, inv)
	if err != nil {
		t.Fatalf("runsDeps: %v", err)
	}
	if err := runs.ResetAtStart(ctx); err != nil {
		t.Fatalf("ResetAtStart: %v", err)
	}
	if err := sched.Recover(ctx); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if err := knowledgeStart(ctx, docs, logger); err != nil {
		t.Fatalf("knowledgeStart: %v", err)
	}
	hooks, err := monitoringDeps(ctx, cfg, db, clk, logger, projSvc, runs)
	if err != nil {
		t.Fatalf("monitoringDeps: %v", err)
	}
	idp := newFakeIDP()
	ready := &httpserver.Readiness{}
	stopping := make(chan struct{})
	h, err := newHTTPHandler(httpDeps{
		Config:     cfg,
		DB:         db,
		Clock:      clk,
		Logger:     logger,
		Ready:      ready,
		Provider:   idp,
		Knowledge:  docs,
		OAuth:      oauthSvc,
		Projects:   projSvc,
		Stacks:     stackSvc,
		Monitoring: hooks,
		Notify:     notifySvc,
		Runs:       runs,

		InvestigatorMode: invMode,
		Stopping:         stopping,
	})
	if err != nil {
		t.Fatalf("newHTTPHandler: %v", err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := httpserver.NewServer(h, ready, logger)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		serve := func(ctx context.Context) error {
			return serveSignalling(ctx, stopping, func(ctx context.Context) error { return srv.Run(ctx, ln) })
		}
		done <- runTogether(runCtx, serve, inv.Serve, sched.Run, runs.CheckInvestigator)
	}()

	tr := &http.Transport{}
	s := &stackE2E{
		t:    t,
		addr: ln.Addr().String(),
		idp:  idp,
		client: &http.Client{
			Transport:     tr,
			Timeout:       rawWait,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		logs:   logs,
		cancel: cancel,
		done:   done,
	}
	t.Cleanup(tr.CloseIdleConnections)
	t.Cleanup(s.stop)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("log:\n%s", logs.String())
		}
	})
	return &runsE2E{
		stackE2E: s, cfg: cfg, db: db, store: invsqlite.NewStore(db), sched: sched, runs: runs, projects: projSvc,
	}
}

// newRelicToken creates the New Relic webhook URL as the admin and
// returns its token.
func (e *runsE2E) newRelicToken() string {
	e.t.Helper()
	_, tok := e.signedIn(stackAdmin).webhookURL("newrelic", "")
	return tok
}

// alert posts a New Relic alert with incident id, title and the impacted
// entities to the hook route of tok, and fails unless it is ingested (an
// empty 202).
func (e *stackE2E) alert(tok, id, title string, entities ...string) {
	e.t.Helper()
	body := map[string]any{"id": id, "priority": "HIGH", "state": "ACTIVATED", "title": title}
	if len(entities) > 0 {
		body["impactedEntities"] = entities
	}
	raw, err := json.Marshal(body)
	if err != nil {
		e.t.Fatalf("marshal alert: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		"http://"+e.addr+"/hooks/newrelic/"+tok, bytes.NewReader(raw))
	if err != nil {
		e.t.Fatalf("alert %s: %v", id, err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("alert %s: %v", id, err)
	}
	defer func() { _ = res.Body.Close() }()
	got, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusAccepted || len(got) != 0 {
		e.t.Fatalf("alert %s: status %d, body %q; want an empty 202", id, res.StatusCode, got)
	}
}

// run returns run number of investigation invID, failing when there is
// none.
func (e *runsE2E) run(invID int64, number int) investigations.Run {
	e.t.Helper()
	r, found, err := e.store.RunByNumber(context.Background(), invID, number)
	if err != nil || !found {
		e.t.Fatalf("run %d of investigation %d: found %v, error %v", number, invID, found, err)
	}
	return r
}

// waitRun polls run number of investigation invID until it is in state
// want, failing after runWait, and returns it.
func (e *runsE2E) waitRun(invID int64, number int, want investigations.RunState) investigations.Run {
	e.t.Helper()
	// Allowed poll: the run's state is written by the job's goroutine.
	deadline := time.Now().Add(runWait)
	for {
		r, found, err := e.store.RunByNumber(context.Background(), invID, number)
		if err != nil {
			e.t.Fatalf("run %d of investigation %d: %v", number, invID, err)
		}
		if found && r.State == want {
			return r
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("run %d of investigation %d: %+v after %s, want %s", number, invID, r, runWait, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// runAnswer is the body of a 202 of the run routes.
type runAnswer struct {
	Run struct {
		ID     int64  `json:"id"`
		Number int    `json:"number"`
		State  string `json:"state"`
	} `json:"run"`
}

// wantRun fails unless res is a 202 with no-store whose run is id, number
// and state.
func wantRun(t *testing.T, what string, res *http.Response, body []byte, id int64, number int, state string) runAnswer {
	t.Helper()
	if res.StatusCode != http.StatusAccepted || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: status %d, Cache-Control %q, body %s; want 202 with no-store",
			what, res.StatusCode, res.Header.Get("Cache-Control"), body)
	}
	var a runAnswer
	if err := json.Unmarshal(body, &a); err != nil {
		t.Fatalf("%s: body %s: %v", what, body, err)
	}
	if (id != 0 && a.Run.ID != id) || a.Run.Number != number || a.Run.State != state {
		t.Fatalf("%s: body %s; want run id %d, number %d, state %s", what, body, id, number, state)
	}
	return a
}

// wantRefusal fails unless res is status with the envelope of code and
// no-store.
func wantRefusal(t *testing.T, what string, res *http.Response, body []byte, status int, code string) {
	t.Helper()
	if res.StatusCode != status || errorCode(t, body) != code || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("%s: status %d, Cache-Control %q, body %s; want %d %s with no-store",
			what, res.StatusCode, res.Header.Get("Cache-Control"), body, status, code)
	}
}

// runLines returns the log lines whose msg is msg.
func runLines(t *testing.T, logs, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range jsonLines(t, bytes.NewBufferString(logs)) {
		if l["msg"] == msg {
			out = append(out, l)
		}
	}
	return out
}

// runLogSecrets are the texts no log line may hold (ADR 0024 §16).
func runLogSecrets() map[string]string {
	return map[string]string{
		"member email":    stackMember,
		"recipient":       runsRecipient,
		"alert title":     runsTitle,
		"project name":    runsProject,
		"report summary":  runsSummary,
		"report finding":  runsFinding,
		"report fix":      runsFix,
		"search argument": `"disk"`,
	}
}

// TestNewInvestigatorAdapter checks the binary's own choice of the adapter:
// the Claude CLI for cli, the Anthropic API for api, an untyped nil for
// INVESTIGATOR unset, so that investigations are off (ADR 0024 decision 3), and
// an untyped nil with the error when the adapter refuses its options. The
// options of the CLI are the endpoint and the logger only: DeepEqual finds any
// other, a func included. Building an adapter makes no request.
func TestNewInvestigatorAdapter(t *testing.T) {
	const endpoint = "http://127.0.0.1:1/mcp"
	logger := slog.New(slog.DiscardHandler)
	inv, err := realNewInvestigatorAdapter(config.Config{Investigator: "cli"}, endpoint, logger)
	if _, ok := inv.(*claudecli.Adapter); !ok || err != nil {
		t.Errorf("newInvestigatorAdapter(cli) = %T, %v; want a *claudecli.Adapter", inv, err)
	}
	if !reflect.DeepEqual(cliOptions(endpoint, logger), claudecli.Options{Endpoint: endpoint, Logger: logger}) {
		t.Error("cliOptions sets more than the endpoint and the logger, or not these")
	}
	if inv, err := realNewInvestigatorAdapter(config.Config{}, endpoint, logger); inv != nil || err != nil {
		t.Errorf("newInvestigatorAdapter(\"\") = %T, %v; want an untyped nil", inv, err)
	}
	if inv, err := realNewInvestigatorAdapter(config.Config{Investigator: "cli"}, "", logger); inv != nil || err == nil {
		t.Errorf("newInvestigatorAdapter(cli) without an endpoint = %T, %v; want an untyped nil and an error", inv, err)
	}
	if inv, err := realNewInvestigatorAdapter(config.Config{Investigator: "cli"}, endpoint, nil); inv != nil || err == nil {
		t.Errorf("newInvestigatorAdapter(cli) without a logger = %T, %v; want an untyped nil and an error", inv, err)
	}

	newAnthropicAdapter = realNewAnthropicAdapter
	t.Cleanup(func() { newAnthropicAdapter = fakeAnthropicAdapter })
	api := config.Config{Investigator: "api", AnthropicAPIKey: config.NewSecret(anthropicE2EKey)}
	inv, err = realNewInvestigatorAdapter(api, endpoint, logger)
	if _, ok := inv.(*anthropicapi.Adapter); !ok || err != nil {
		t.Errorf("newInvestigatorAdapter(api) = %T, %v; want an *anthropicapi.Adapter", inv, err)
	}
	if inv, err := realNewInvestigatorAdapter(config.Config{Investigator: "api"}, endpoint, logger); inv != nil || err == nil {
		t.Errorf("newInvestigatorAdapter(api) without a key = %T, %v; want an untyped nil and an error", inv, err)
	}
	if inv, err := realNewInvestigatorAdapter(api, endpoint, nil); inv != nil || err == nil {
		t.Errorf("newInvestigatorAdapter(api) without a logger = %T, %v; want an untyped nil and an error", inv, err)
	}
}

// TestRunProjects checks the run service's project names: a project's
// name and recipients, and for an unknown project or a failed read an
// error of fixed text with the id only (ADR 0024 §16, ADR 0015 §11).
func TestRunProjects(t *testing.T) {
	db := openE2EDB(t)
	cfg := stackConfig(t.TempDir())
	projSvc := newProjectsService(cfg, db, clock.System{})
	p, err := projSvc.Create(t.Context(), projects.Core{Name: runsProject})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := projSvc.SetRecipients(t.Context(), p.ID, []string{runsRecipient}); err != nil {
		t.Fatalf("set recipients: %v", err)
	}
	rp := runProjects{svc: projSvc}

	name, rcpts, err := rp.NameAndRecipients(t.Context(), p.ID)
	if err != nil || name != runsProject || len(rcpts) != 1 || rcpts[0] != runsRecipient {
		t.Errorf("NameAndRecipients(%d) = %q, %v, %v; want %q, [%s]", p.ID, name, rcpts, err, runsProject, runsRecipient)
	}

	_, _, err = rp.NameAndRecipients(t.Context(), 999)
	if err == nil || err.Error() != "project 999: read failed" || !errors.Is(err, projects.ErrNotFound) {
		t.Errorf("NameAndRecipients(999) error = %v; want \"project 999: read failed\" wrapping projects.ErrNotFound", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err = rp.NameAndRecipients(ctx, p.ID)
	if err == nil || err.Error() != "project "+strconv.FormatInt(p.ID, 10)+": read failed" ||
		!errors.Is(err, context.Canceled) {
		t.Errorf("NameAndRecipients(cancelled) error = %v; want the fixed text wrapping context.Canceled", err)
	}
}

// TestWebhookStartsRunE2E: a New Relic alert is ingested (202) and its
// run 1 reaches reported through the real scheduler, tool set and store,
// with its report, spend and one step, and logs only ids, states and
// counters (ADR 0024 §7, §12, §16).
func TestWebhookStartsRunE2E(t *testing.T) {
	keepDefaultLogger(t)
	fake := newTestInvestigator(false)
	useInvestigator(t, fake)
	e := startRunsE2E(t, runsEnv(t.TempDir()))
	tok := e.newRelicToken()

	e.alert(tok, "e2e-run-0001", runsTitle)
	r := e.waitRun(1, 1, investigations.RunReported)
	if r.Origin != investigations.OriginAlert || r.RequestedBy != "" || r.EndReason != "" || r.FinishedAt == nil {
		t.Errorf("run = %+v; want an alert run reported with no reason", r)
	}
	wantReport := investigations.Report{Summary: runsSummary, Finding: runsFinding, Fix: runsFix, FixKind: investigations.FixText}
	if r.Report != wantReport {
		t.Errorf("report = %+v, want %+v", r.Report, wantReport)
	}
	if want := runsTurn1.Counted() + runsTurn2.Counted(); r.Spend.Tokens != want || r.Spend.Turns != 2 {
		t.Errorf("spend = %+v, want %d tokens and 2 turns", r.Spend, want)
	}
	steps, err := e.store.Steps(t.Context(), r.ID)
	if err != nil || len(steps) != 1 || steps[0].Tool != "search_docs" || steps[0].Outcome != "ok" {
		t.Errorf("steps = %+v, %v; want one ok search_docs step", steps, err)
	}
	logs := e.stopAndLogs()
	// The scheduler records the job's finish in a Write of its own after the
	// run's end Write; the drain returns only after it, and the store stays
	// open until the test's cleanup.
	row, found, err := e.sched.Get(t.Context(), investigations.RunKind, r.JobID)
	if err != nil || !found || row.State != jobs.StateSucceeded || row.Attempts != 1 {
		t.Errorf("job = %+v, found %v, error %v; want succeeded at attempt 1", row, found, err)
	}
	created := runLines(t, logs, "investigations: run created")
	ended := runLines(t, logs, "investigations: run ended")
	if len(created) != 1 || created[0]["run_id"] != float64(r.ID) || created[0]["state"] != "queued" {
		t.Errorf("run created lines = %v, want one for run %d queued", created, r.ID)
	}
	if len(ended) != 1 || ended[0]["run_id"] != float64(r.ID) || ended[0]["state"] != "reported" ||
		ended[0]["attempt"] != float64(1) {
		t.Errorf("run ended lines = %v, want one for run %d reported at attempt 1", ended, r.ID)
	}
	if l := runLines(t, logs, warnNoInvestigator); len(l) != 0 {
		t.Errorf("a start with an investigator warned %v", l)
	}
	assertLogOmits(t, logs, runLogSecrets())
}

// TestWebhookQueueFullE2E: with one run running and 20 waiting, the 22nd
// alert, which matches no project, is still ingested (202), its run is
// skipped with queue_full, and one queue_full notification goes to the
// recipients of "Unassigned" (ADR 0024 §8, ADR 0001 §6).
func TestWebhookQueueFullE2E(t *testing.T) {
	keepDefaultLogger(t)
	fake := newTestInvestigator(true)
	useInvestigator(t, fake)
	env := runsEnv(t.TempDir())
	env["INVESTIGATION_CONCURRENCY"] = "1"
	// Email is configured so the notification has an email send with its
	// recipients; the SMTP port is a closed loopback one, so its send
	// fails at once and nothing leaves the host.
	env["SMTP_HOST"] = "127.0.0.1"
	env["SMTP_PORT"] = strings.TrimPrefix(freeAddr(t), "127.0.0.1:")
	env["SMTP_FROM"] = "notify@example.test"
	e := startRunsE2E(t, env)
	shop, err := e.projects.Create(t.Context(), projects.Core{Name: runsProject, NewRelicApps: []string{runsApp}})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := e.projects.SetRecipients(t.Context(), projects.UnassignedID, []string{runsRecipient}); err != nil {
		t.Fatalf("set the recipients of Unassigned: %v", err)
	}
	tok := e.newRelicToken()

	e.alert(tok, "e2e-full-01", runsTitle, runsApp)
	within(t, "the first run starting", fake.started)
	for i := 2; i <= 21; i++ {
		e.alert(tok, fmt.Sprintf("e2e-full-%02d", i), runsTitle, runsApp)
	}
	e.alert(tok, "e2e-full-22", runsTitle)

	if r := e.run(1, 1); r.State != investigations.RunInvestigating {
		t.Errorf("run of investigation 1 = %s, want investigating", r.State)
	}
	for id := int64(2); id <= 21; id++ {
		if r := e.run(id, 1); r.State != investigations.RunQueued || r.JobID == 0 {
			t.Errorf("run of investigation %d = %+v, want queued with a job", id, r)
		}
	}
	skipped := e.run(22, 1)
	if skipped.State != investigations.RunSkipped || skipped.EndReason != investigations.ReasonQueueFull ||
		skipped.JobID != 0 || skipped.FinishedAt == nil {
		t.Errorf("run of investigation 22 = %+v, want skipped with queue_full and no job", skipped)
	}
	inv, found, err := e.store.Get(t.Context(), 22)
	if err != nil || !found || inv.ProjectID != projects.UnassignedID {
		t.Errorf("investigation 22 = %+v, found %v, error %v; want it in Unassigned", inv, found, err)
	}
	if inv1, _, _ := e.store.Get(t.Context(), 1); inv1.ProjectID != shop.ID {
		t.Errorf("investigation 1 is in project %d, want %d", inv1.ProjectID, shop.ID)
	}

	type notification struct{ kind, title, project, summary, link, recipients string }
	rows, err := e.db.Reader().QueryContext(t.Context(),
		`SELECT n.kind, n.title, n.project, n.summary, n.link_path, s.recipients
		   FROM notifications n JOIN notification_sends s ON s.notification_id = n.id
		  WHERE s.channel = 'email' ORDER BY n.id`)
	if err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	var got []notification
	for rows.Next() {
		var n notification
		if err := rows.Scan(&n.kind, &n.title, &n.project, &n.summary, &n.link, &n.recipients); err != nil {
			t.Fatalf("scan notification: %v", err)
		}
		got = append(got, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatalf("read notifications: %v", err)
	}
	want := notification{
		kind:    "queue_full",
		title:   "Not investigated: " + runsTitle,
		project: "Unassigned",
		summary: "The investigation queue was full (1 running, 20 waiting), so this alert was not investigated. " +
			"Anyone can run it again from its page.",
		link:       "/investigations/22",
		recipients: `["` + runsRecipient + `"]`,
	}
	if len(got) != 1 || got[0] != want {
		t.Errorf("notifications with an email send = %+v, want one %+v", got, want)
	}
	var count int
	if err := e.db.Reader().QueryRowContext(t.Context(), "SELECT count(*) FROM notifications").Scan(&count); err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	if count != 1 {
		t.Errorf("%d notifications, want 1", count)
	}

	assertLogOmits(t, e.stopAndLogs(), runLogSecrets())
}

// TestRerunAndStopE2E: a member who is not an admin runs an investigation
// again and stops runs through the two routes behind the /api guard (ADR
// 0024 §9, §10, §14, ADR 0007 §6).
func TestRerunAndStopE2E(t *testing.T) {
	keepDefaultLogger(t)
	fake := newTestInvestigator(true)
	useInvestigator(t, fake)
	env := runsEnv(t.TempDir())
	env["INVESTIGATION_CONCURRENCY"] = "1"
	e := startRunsE2E(t, env)
	tok := e.newRelicToken()

	// Investigation 1's run is investigating; investigation 2's waits.
	e.alert(tok, "e2e-stop-01", runsTitle)
	within(t, "run 1 of investigation 1 starting", fake.started)
	e.alert(tok, "e2e-stop-02", runsTitle)
	a1, b1 := e.run(1, 1), e.run(2, 1)
	if a1.State != investigations.RunInvestigating || b1.State != investigations.RunQueued {
		t.Fatalf("runs = %s and %s, want investigating and queued", a1.State, b1.State)
	}

	m := e.signedIn(stackMember)
	const rerun1, rerun2 = "/api/investigations/1/runs", "/api/investigations/2/runs"
	const stop1, stop2 = "/api/investigations/1/runs/1/stop", "/api/investigations/2/runs/1/stop"

	for _, path := range []string{rerun1, rerun2} {
		res, body := m.call(http.MethodPost, path, nil)
		wantRefusal(t, "POST "+path+" while its run is active", res, body, http.StatusConflict, "duplicate")
	}

	// A queued run is stopped in the stop's Write.
	res, body := m.call(http.MethodPost, stop2, nil)
	wantRun(t, "POST "+stop2, res, body, b1.ID, 1, "stopped")
	// A running run is stopped through its job's context.
	res, body = m.call(http.MethodPost, stop1, nil)
	wantRun(t, "POST "+stop1, res, body, a1.ID, 1, "investigating")
	a1 = e.waitRun(1, 1, investigations.RunStopped)
	if a1.StoppedBy != stackMember || a1.StopRequestedAt == nil || a1.EndReason != "" {
		t.Errorf("stopped run = %+v; want stopped by %s with no reason", a1, stackMember)
	}
	if b1 = e.run(2, 1); b1.StoppedBy != stackMember {
		t.Errorf("stopped queued run = %+v; want stopped by %s", b1, stackMember)
	}
	res, body = m.call(http.MethodPost, stop1, nil)
	wantRefusal(t, "POST "+stop1+" on a stopped run", res, body, http.StatusConflict, "duplicate")

	res, body = m.call(http.MethodPost, rerun1, nil)
	a2 := wantRun(t, "POST "+rerun1, res, body, 0, 2, "queued")
	within(t, "run 2 of investigation 1 starting", fake.started)
	r2 := e.waitRun(1, 2, investigations.RunInvestigating)
	if r2.ID != a2.Run.ID || r2.Origin != investigations.OriginRerun || r2.RequestedBy != stackMember ||
		r2.AlertEventID != a1.AlertEventID {
		t.Errorf("run 2 = %+v; want a rerun by %s on event %d", r2, stackMember, a1.AlertEventID)
	}

	for _, path := range []string{"/api/investigations/999/runs", "/api/investigations/01/runs",
		"/api/investigations/1/runs/9/stop", "/api/investigations/1/runs/+1/stop"} {
		res, body := m.call(http.MethodPost, path, nil)
		wantRefusal(t, "POST "+path, res, body, http.StatusNotFound, "not_found")
	}

	for _, path := range []string{rerun1, stop1} {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			res, body := m.call(method, path, nil)
			wantRefusal(t, method+" "+path, res, body, http.StatusMethodNotAllowed, "method_not_allowed")
			if got := res.Header.Get("Allow"); got != http.MethodPost {
				t.Errorf("%s %s: Allow %q, want POST", method, path, got)
			}
		}
		res, body := m.do(http.MethodPost, path, nil)
		wantRefusal(t, "POST "+path+" without CSRF", res, body, http.StatusForbidden, "csrf")
	}

	res, body = m.call(http.MethodPost, "/api/auth/signout", nil)
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /api/auth/signout: status %d, body %s; want 204", res.StatusCode, body)
	}
	for _, path := range []string{rerun2, stop1} {
		res, body := m.call(http.MethodPost, path, nil)
		wantRefusal(t, "POST "+path+" signed out", res, body, http.StatusUnauthorized, "unauthenticated")
	}
	if r := e.run(2, 1); r.State != investigations.RunStopped {
		t.Errorf("investigation 2's run after the refusals = %s, want stopped", r.State)
	}
	if _, found, _ := e.store.RunByNumber(t.Context(), 2, 2); found {
		t.Error("a refused run again made run 2 of investigation 2")
	}

	logs := e.stopAndLogs()
	if l := runLines(t, logs, "investigations: run again"); len(l) != 1 || l[0]["run_id"] != float64(a2.Run.ID) {
		t.Errorf("run again lines = %v, want one for run %d", l, a2.Run.ID)
	}
	// The shutdown ends run 2's tool run before the scheduler's drain
	// (inv.Serve, ADR 0021 decision 7): its attempt returns at once, keeps
	// the run investigating (ADR 0024 §12.5) and is recorded as an ordinary
	// failure due for a retry, not as interrupted by the drain (ADR 0006
	// §8).
	if r := e.run(1, 2); r.State != investigations.RunInvestigating || r.FinishedAt != nil {
		t.Errorf("run 2 after the shutdown = %+v, want still investigating", r)
	}
	var retries int
	for _, l := range runLines(t, logs, "job retry scheduled") {
		if l["kind"] == investigations.RunKind {
			retries++
			if l["id"] != float64(r2.JobID) || l["attempt"] != float64(1) {
				t.Errorf("job retry scheduled line = %v, want job %d at attempt 1", l, r2.JobID)
			}
		}
	}
	if retries != 1 {
		t.Errorf("%d job retry scheduled lines for %s, want 1", retries, investigations.RunKind)
	}
	if l := runLines(t, logs, "job interrupted by shutdown"); len(l) != 0 {
		t.Errorf("job interrupted by shutdown lines = %v, want none", l)
	}
	assertLogOmits(t, logs, runLogSecrets())
}

// TestServerConfigRowsE2E: GET /api/settings/server answers the model,
// the budget and the concurrency read from the environment, waiting
// always 20 (ADR 0024 §15).
func TestServerConfigRowsE2E(t *testing.T) {
	keepDefaultLogger(t)
	env := runsEnv(t.TempDir())
	env["INVESTIGATION_CONCURRENCY"] = "3"
	env["INVESTIGATION_MAX_TOKENS"] = "150000"
	env["INVESTIGATION_MAX_TURNS"] = "12"
	env["INVESTIGATION_MAX_MINUTES"] = "7"
	e := startRunsE2E(t, env)

	res, body := e.signedIn(stackMember).call(http.MethodGet, "/api/settings/server", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/settings/server: status %d, body %s", res.StatusCode, body)
	}
	var got struct {
		Model  string `json:"model"`
		Budget struct {
			Tokens  int64 `json:"tokens"`
			Turns   int   `json:"turns"`
			Minutes int   `json:"minutes"`
		} `json:"budget"`
		Concurrency struct {
			Running int `json:"running"`
			Waiting int `json:"waiting"`
		} `json:"concurrency"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("body %s: %v", body, err)
	}
	if got.Model != "claude-opus-5-5" || got.Budget.Tokens != 150000 || got.Budget.Turns != 12 ||
		got.Budget.Minutes != 7 || got.Concurrency.Running != 3 || got.Concurrency.Waiting != 20 {
		t.Errorf("GET /api/settings/server: %+v from %s; want the default model, 150000 tokens, 12 turns, "+
			"7 minutes, 3 running and 20 waiting", got, body)
	}
}

// seedRun stores in a new store in dir an investigation of "Unassigned"
// with one firing event, its run 1 and that run's investigation.run job,
// then closes the store. With investigating, the run is investigating with
// 500 tokens, 1 turn and 1 s recorded, and its job running at attempt 1,
// as a process that died mid-run leaves them; otherwise both are queued
// and the job has no attempt. It returns the run.
func seedRun(t *testing.T, dir string, investigating bool) investigations.Run {
	t.Helper()
	ctx := t.Context()
	db, err := sqlite.Open(ctx, sqlite.Options{Dir: dir, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	}()
	store := invsqlite.NewStore(db)
	now := time.Now()
	var run investigations.Run
	err = db.Write(ctx, func(ctx context.Context) error {
		invID, eventID, err := store.Open(ctx, investigations.Investigation{
			ProjectID: projects.UnassignedID, Source: "newrelic", DedupeKey: strings.Repeat("ab", 32),
			Severity: investigations.SeverityHigh, Title: runsTitle, IncidentRef: "e2e-seed-0001",
			OpenedAt: now, LastEventAt: now,
		}, investigations.Event{
			State: investigations.StateFiring, Severity: investigations.SeverityHigh, At: now,
			Payload: []byte(`{"id":"e2e-seed-0001"}`),
		})
		if err != nil {
			return err
		}
		run, err = store.InsertRun(ctx, investigations.NewRun{
			InvestigationID: invID, AlertEventID: eventID, Origin: investigations.OriginAlert, At: now,
		})
		if err != nil {
			return err
		}
		q, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		state, attempts, startedAt := "queued", 0, any(nil)
		if investigating {
			state, attempts, startedAt = "running", 1, now.UnixMilli()
		}
		res, err := q.ExecContext(ctx, `INSERT INTO jobs (kind, payload, state, attempts, run_after_at,
			created_at, started_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			investigations.RunKind, []byte(fmt.Sprintf(`{"run_id":%d}`, run.ID)), state, attempts,
			now.UnixMilli(), now.UnixMilli(), startedAt, now.UnixMilli())
		if err != nil {
			return err
		}
		jobID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		if err := store.SetJob(ctx, run.ID, jobID); err != nil {
			return err
		}
		if !investigating {
			return nil
		}
		if _, err := store.Start(ctx, run.ID, now); err != nil {
			return err
		}
		return store.Record(ctx, run.ID, investigations.RunUpdate{
			AddSpend: investigations.Spend{Tokens: 500, Turns: 1, Running: time.Second},
		})
	})
	if err != nil {
		t.Fatalf("seed the run: %v", err)
	}
	return run
}

// seededRun is what pollRun reads of a run.
type seededRun struct {
	state, reason string
	tokens, turns int64
	jobAttempts   int
}

// pollRun polls the store in dir, beside the running program, until run
// id is in state want, failing after runWait, and returns what it read.
func pollRun(t *testing.T, dir string, id int64, want string) seededRun {
	t.Helper()
	fixture, err := sql.Open("sqlite", filepath.Join(dir, sqlite.FileName)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer func() { _ = fixture.Close() }()
	// Allowed poll: the run's state is written by the program's job.
	deadline := time.Now().Add(runWait)
	for {
		var r seededRun
		err := fixture.QueryRowContext(t.Context(),
			`SELECT r.state, COALESCE(r.end_reason, ''), r.tokens, r.turns, j.attempts
			   FROM investigation_runs r JOIN jobs j ON j.id = r.job_id WHERE r.id = ?`, id).
			Scan(&r.state, &r.reason, &r.tokens, &r.turns, &r.jobAttempts)
		if err != nil {
			t.Fatalf("read run %d: %v", id, err)
		}
		if r.state == want {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %d: %+v after %s, want %s", id, r, runWait, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// runRunsEnv is the environment of a run() of these tests, with dir as
// DATA_DIR.
func runRunsEnv(t *testing.T, dir string) map[string]string {
	env := runsEnv(dir)
	env["LISTEN_ADDR"] = freeAddr(t)
	return env
}

// TestRunsResetAtStart: run puts a run a dead process left investigating
// back in the queue, its spend kept, before the scheduler's Recover
// requeues its job, and the scheduler then runs it again to the end (ADR
// 0024 §12.6, ADR 0006 §2–§3).
func TestRunsResetAtStart(t *testing.T) {
	keepDefaultLogger(t)
	useInvestigator(t, newTestInvestigator(false))
	dir := t.TempDir()
	seeded := seedRun(t, dir, true)

	var got seededRun
	code, stdout, stderr := serveUntilHealthyThen(t, envOf(runRunsEnv(t, dir)), func(*http.Client) {
		got = pollRun(t, dir, seeded.ID, "reported")
	})
	if code != exitOK {
		t.Fatalf("run() = %d, want 0; stderr %s", code, stderr)
	}
	if want := 500 + runsTurn1.Counted() + runsTurn2.Counted(); got.tokens != want || got.turns != 3 || got.jobAttempts != 2 {
		t.Errorf("run = %+v, want %d tokens and 3 turns kept across the restart, job at attempt 2", got, want)
	}

	logs := stdout.String()
	lines := jsonLines(t, stdout)
	reset := runLines(t, logs, "investigations: runs put back in the queue at start")
	if len(reset) != 1 || reset[0]["count"] != float64(1) {
		t.Errorf("reset lines = %v, want one with count 1", reset)
	}
	if req := runLines(t, logs, "jobs requeued"); len(req) != 1 || req[0]["count"] != float64(1) {
		t.Errorf("jobs requeued lines = %v, want one with count 1", req)
	}
	order := []string{
		"investigator endpoint listening",
		"investigations: runs put back in the queue at start",
		"jobs requeued",
		"uploads swept",
		"listening",
	}
	for i := 1; i < len(order); i++ {
		if a, b := lineIndex(lines, order[i-1]), lineIndex(lines, order[i]); a < 0 || b < 0 || a >= b {
			t.Errorf("line %q at %d, %q at %d; want both, in that order", order[i-1], a, order[i], b)
		}
	}
	ended := runLines(t, logs, "investigations: run ended")
	if len(ended) != 1 || ended[0]["state"] != "reported" || ended[0]["attempt"] != float64(2) {
		t.Errorf("run ended lines = %v, want one reported at attempt 2", ended)
	}
	if l := runLines(t, logs, warnNoInvestigator); len(l) != 0 {
		t.Errorf("a start with an investigator warned %v", l)
	}
	assertLogOmits(t, logs, runLogSecrets())
}

// TestNoInvestigatorFailsRuns: with the binary's own newInvestigatorAdapter
// and INVESTIGATOR unset, the only mode without an adapter, run warns once at
// start and the scheduler fails a queued run with investigator_off at its
// first attempt (ADR 0024 decision 3, §12.1).
func TestNoInvestigatorFailsRuns(t *testing.T) {
	keepDefaultLogger(t)
	dir := t.TempDir()
	seeded := seedRun(t, dir, false)

	var got seededRun
	code, stdout, stderr := serveUntilHealthyThen(t, envOf(runRunsEnv(t, dir)), func(*http.Client) {
		got = pollRun(t, dir, seeded.ID, "failed")
	})
	if code != exitOK {
		t.Fatalf("run() = %d, want 0; stderr %s", code, stderr)
	}
	if got.reason != "investigator_off" || got.tokens != 0 || got.turns != 0 || got.jobAttempts != 1 {
		t.Errorf("run = %+v, want failed with investigator_off at attempt 1, nothing spent", got)
	}
	logs := stdout.String()
	warn := runLines(t, logs, warnNoInvestigator)
	if len(warn) != 1 || warn[0]["level"] != "WARN" {
		t.Errorf("warning lines = %v, want one WARN", warn)
	}
	ended := runLines(t, logs, "investigations: run ended")
	if len(ended) != 1 || ended[0]["end_reason"] != "investigator_off" || ended[0]["attempt"] != float64(1) {
		t.Errorf("run ended lines = %v, want one with investigator_off at attempt 1", ended)
	}
	assertLogOmits(t, logs, runLogSecrets())
}

// TestAPIModeRunsE2E: with INVESTIGATOR=api an alert's run is played by the
// adapter of newAnthropicAdapter, which gets the key, and its page shows the
// mode api. There is no start-up check and no warning, and the key, which is in
// the environment of the process as in the real server's, is in no log line and
// not in the server configuration view (ADR 0033 decisions 3, 11 and 12).
func TestAPIModeRunsE2E(t *testing.T) {
	keepDefaultLogger(t)
	fake := newTestInvestigator(false)
	var key string
	newAnthropicAdapter = func(cfg config.Config, _ *slog.Logger) (investigations.Investigator, error) {
		key = cfg.AnthropicAPIKey.Reveal()
		return fake, nil
	}
	t.Cleanup(func() { newAnthropicAdapter = fakeAnthropicAdapter })
	env := runsEnv(t.TempDir())
	env["INVESTIGATOR"] = "api"
	env["ANTHROPIC_API_KEY"] = anthropicE2EKey
	t.Setenv("ANTHROPIC_API_KEY", anthropicE2EKey)
	e := startRunsE2E(t, env)
	if key != anthropicE2EKey {
		t.Errorf("newAnthropicAdapter got the key %q, want the configured one", key)
	}

	e.alert(e.newRelicToken(), "e2e-api-0001", runsTitle)
	e.waitRun(1, 1, investigations.RunReported)
	member := e.signedIn(stackMember)
	d := readScreen[screenDetail](t, member, "/api/investigations/1")
	if d.Investigator.Mode != "api" || d.Run == nil || d.Run.State != "reported" {
		t.Errorf("investigator = %+v, run %+v; want the mode api and the run reported", d.Investigator, d.Run)
	}
	res, body := member.do(http.MethodGet, "/api/settings/server", nil)
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), `"investigator":{"mode":"api"`) {
		t.Errorf("GET /api/settings/server: status %d, body %s; want 200 with the mode api", res.StatusCode, body)
	}
	if piece := leaked(string(body), anthropicE2EKey); piece != "" {
		t.Errorf("the server configuration view holds %q of the key", piece)
	}

	logs := e.stopAndLogs()
	for _, msg := range []string{
		warnNoInvestigator, "investigations: investigator ready", "investigations: investigator disabled",
	} {
		if l := runLines(t, logs, msg); len(l) != 0 {
			t.Errorf("%q lines = %v, want none", msg, l)
		}
	}
	if l := runLines(t, logs, "investigations: run ended"); len(l) != 1 || l[0]["state"] != "reported" {
		t.Errorf("run ended lines = %v, want one reported", l)
	}
	if piece := leaked(logs, anthropicE2EKey); piece != "" {
		t.Errorf("the log holds %q of the key", piece)
	}
	assertLogOmits(t, logs, runLogSecrets())
}

// TestRunExitsWhenRunResetFails checks that run exits with 1 when the
// start-up reset of investigation runs fails (ADR 0024 §12.6), before the
// scheduler's Recover and the listener, and logs it under its own message.
func TestRunExitsWhenRunResetFails(t *testing.T) {
	keepDefaultLogger(t)
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), sqlite.Options{Dir: dir, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	fixture, err := sql.Open("sqlite", filepath.Join(dir, sqlite.FileName))
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	// The steps reference the runs, so they go first.
	_, err = fixture.ExecContext(t.Context(), "DROP TABLE investigation_steps; DROP TABLE investigation_runs")
	if err := errors.Join(err, fixture.Close()); err != nil {
		t.Fatalf("drop the run tables: %v", err)
	}

	// The deadline only bounds a run that wrongly starts serving.
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	if code := run(ctx, nil, envOf(runRunsEnv(t, dir)), nil, &stdout, &stderr); code != exitError {
		t.Fatalf("run() = %d, want 1 (stdout %q)", code, stdout.String())
	}
	lines := jsonLines(t, &stdout)
	l, ok := findLine(lines, "investigation run reset failed")
	if !ok || l["level"] != "ERROR" {
		t.Fatalf("investigation run reset failed line = %v (found %v), want one at ERROR; stdout %q", l, ok, stdout.String())
	}
	for _, msg := range []string{"jobs requeued", "uploads swept", "listening", "store close failed"} {
		if _, ok := findLine(lines, msg); ok {
			t.Errorf("unexpected %q line in stdout: %q", msg, stdout.String())
		}
	}
}

// TestRunChecksInvestigator: run starts the investigator's check beside the
// server, and a run that waited for it is then played (ADR 0029 decisions 6
// and 7).
func TestRunChecksInvestigator(t *testing.T) {
	keepDefaultLogger(t)
	claude := useFakeClaude(t)
	dir := t.TempDir()
	seeded := seedRun(t, dir, false)
	env := cliEnv(t, dir)
	env["LISTEN_ADDR"] = freeAddr(t)

	code, stdout, stderr := serveUntilHealthyThen(t, envOf(env), func(*http.Client) {
		pollRun(t, dir, seeded.ID, "reported")
	})
	if code != exitOK {
		t.Fatalf("run() = %d, want 0; stderr %s", code, stderr)
	}
	logs := stdout.String()
	if l := runLines(t, logs, "investigations: investigator ready"); len(l) != 1 {
		t.Errorf("investigator ready lines = %v, want one", l)
	}
	if n := len(claude.starts()); n != 2 {
		t.Errorf("the CLI was started %d times, want once for the check and once for the run", n)
	}
	claude.wantNoSecrets(logs)
	assertLogOmits(t, logs, runLogSecrets())
}

// TestRunStopsDuringCheck: the end of run's context, which is what a signal
// does, during the start-up check ends the CLI and run at once. A check cut
// off like that changes nothing and tells nobody (ADR 0029 decision 7).
func TestRunStopsDuringCheck(t *testing.T) {
	keepDefaultLogger(t)
	claude := useFakeClaude(t)
	claude.write(claudeHoldFile, "") // never released
	dir := t.TempDir()
	env := cliEnv(t, dir)
	env["LISTEN_ADDR"] = freeAddr(t)

	var ended time.Time
	code, stdout, stderr := serveUntilHealthyThen(t, envOf(env), func(*http.Client) {
		waitFor(t, "the start of the CLI", func() bool { return len(claude.starts()) == 1 })
		ended = time.Now()
	})
	// Far less than the limit of a try and the life of the fake.
	if took := time.Since(ended); code != exitOK || took > 5*time.Second {
		t.Errorf("run() = %d, %s after its context ended; want 0 within 5s; stderr %s", code, took, stderr)
	}
	logs := stdout.String()
	for _, msg := range []string{"investigations: investigator ready", "investigations: investigator disabled"} {
		if l := runLines(t, logs, msg); len(l) != 0 {
			t.Errorf("a check cut off logged %v", l)
		}
	}
	starts := claude.starts()
	if len(starts) != 1 {
		t.Fatalf("the CLI was started %d times, want once", len(starts))
	}
	if err := syscall.Kill(starts[0].PID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("signal 0 to the CLI after run returned: %v, want no such process", err)
	}

	fixture, err := sql.Open("sqlite", filepath.Join(dir, sqlite.FileName))
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer func() { _ = fixture.Close() }()
	var notices int
	if err := fixture.QueryRowContext(t.Context(), "SELECT count(*) FROM notifications").Scan(&notices); err != nil {
		t.Fatalf("count notifications: %v", err)
	}
	if notices != 0 {
		t.Errorf("%d notifications, want none", notices)
	}
}

// TestRunExitsWhenAdapterFails checks that run exits with 1, before it opens
// the public listener, when the investigator adapter cannot be made.
func TestRunExitsWhenAdapterFails(t *testing.T) {
	keepDefaultLogger(t)
	newInvestigatorAdapter = func(config.Config, string, *slog.Logger) (investigations.Investigator, error) {
		return nil, errors.New("no adapter")
	}
	t.Cleanup(func() { newInvestigatorAdapter = realNewInvestigatorAdapter })

	// The deadline only bounds a run that wrongly starts serving.
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	if code := run(ctx, nil, envOf(runRunsEnv(t, t.TempDir())), nil, &stdout, &stderr); code != exitError {
		t.Fatalf("run() = %d, want 1 (stdout %q)", code, stdout.String())
	}
	lines := jsonLines(t, &stdout)
	if l, ok := findLine(lines, "investigator setup failed"); !ok || l["level"] != "ERROR" {
		t.Errorf("investigator setup failed line = %v (found %v), want one at ERROR", l, ok)
	}
	if _, ok := findLine(lines, "listening"); ok {
		t.Error("run opened the public listener without its investigator adapter")
	}
}

// watchHealth asks /healthz again and again, and fails the test for every
// answer that is not 200 "ok". The function it returns ends that, and fails
// when there was no answer at all.
func (e *runsE2E) watchHealth() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	answers := make(chan int, 1)
	go func() {
		n := 0
		defer func() { answers <- n }()
		for ctx.Err() == nil {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+e.addr+"/healthz", nil)
			if err != nil {
				e.t.Errorf("GET /healthz: %v", err)
				return
			}
			res, err := e.client.Do(req)
			if err != nil {
				if ctx.Err() == nil {
					e.t.Errorf("GET /healthz: %v", err)
				}
				return
			}
			body, err := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if ctx.Err() != nil {
				return
			}
			if err != nil || res.StatusCode != http.StatusOK || string(body) != "ok" {
				e.t.Errorf("GET /healthz: status %d, body %q, %v; want 200 ok", res.StatusCode, body, err)
				return
			}
			n++
			time.Sleep(5 * time.Millisecond)
		}
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if n := <-answers; n == 0 {
				e.t.Error("GET /healthz was never answered ok")
			}
		})
	}
	// Also when the test fails before it calls stop; this runs before the
	// cleanup that stops the server.
	e.t.Cleanup(stop)
	return stop
}

// queuedNotice is a stored notification with the recipients of its email.
type queuedNotice struct{ kind, title, summary, link, project, severity, recipients string }

// notices returns every stored notification, in order.
func (e *runsE2E) notices() []queuedNotice {
	e.t.Helper()
	rows, err := e.db.Reader().QueryContext(context.Background(),
		`SELECT n.kind, n.title, n.summary, COALESCE(n.link_path, ''), COALESCE(n.project, ''),
		        COALESCE(n.severity, ''), COALESCE(s.recipients, '')
		   FROM notifications n
		   LEFT JOIN notification_sends s ON s.notification_id = n.id AND s.channel = 'email'
		  ORDER BY n.id`)
	if err != nil {
		e.t.Fatalf("read notifications: %v", err)
	}
	var out []queuedNotice
	for rows.Next() {
		var n queuedNotice
		if err := rows.Scan(&n.kind, &n.title, &n.summary, &n.link, &n.project, &n.severity, &n.recipients); err != nil {
			e.t.Fatalf("scan notification: %v", err)
		}
		out = append(out, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		e.t.Fatalf("read notifications: %v", err)
	}
	return out
}

// noticesOf returns the notices of kind, in order.
func noticesOf(all []queuedNotice, kind string) []queuedNotice {
	var out []queuedNotice
	for _, n := range all {
		if n.kind == kind {
			out = append(out, n)
		}
	}
	return out
}

// TestCLIRunEndToEnd: with INVESTIGATOR=cli an alert is investigated by the
// Claude CLI, a fake here, over the real endpoint: its answer is the report,
// its tool call a step, its usage the spend (ADR 0029 decisions 2 to 6).
func TestCLIRunEndToEnd(t *testing.T) {
	keepDefaultLogger(t)
	claude := useFakeClaude(t)
	e := startRunsE2E(t, cliEnv(t, t.TempDir()))
	stopHealth := e.watchHealth()

	e.alert(e.newRelicToken(), "e2e-cli-0001", runsTitle)
	r := e.waitRun(1, 1, investigations.RunReported)
	wantReport := investigations.Report{Summary: runsSummary, Finding: runsFinding, Fix: runsFix, FixKind: investigations.FixText}
	if r.Report != wantReport {
		t.Errorf("report = %+v, want %+v", r.Report, wantReport)
	}
	if r.Spend.Tokens != runsTurn1.Counted() || r.Spend.Turns != 1 {
		t.Errorf("spend = %+v, want %d tokens and 1 turn", r.Spend, runsTurn1.Counted())
	}
	steps, err := e.store.Steps(t.Context(), r.ID)
	if err != nil || len(steps) != 1 || steps[0].Tool != "search_docs" || steps[0].Outcome != "ok" {
		t.Errorf("steps = %+v, %v; want one ok search_docs step", steps, err)
	}
	if got := e.runs.InvestigatorState(); got != investigations.InvestigatorReady {
		t.Errorf("investigator = %s, want ready", got)
	}
	d := readScreen[screenDetail](t, e.signedIn(stackMember), "/api/investigations/1")
	if d.Investigator.Mode != "cli" {
		t.Errorf("investigator.mode = %q, want cli", d.Investigator.Mode)
	}
	wantReportNotice := queuedNotice{kind: "report", title: "Report: " + runsTitle, summary: runsSummary,
		link: "/investigations/1", project: "Unassigned", severity: "high"}
	if n := e.notices(); len(n) != 1 || n[0] != wantReportNotice {
		t.Errorf("notifications = %+v, want one %+v", n, wantReportNotice)
	}
	stopHealth()
	logs := e.stopAndLogs()

	// The first start is the check's, the second the run's.
	starts := claude.starts()
	if len(starts) != 2 || strings.Contains(starts[0].Prompt, runsTitle) || !strings.Contains(starts[1].Prompt, runsTitle) {
		t.Fatalf("starts of the CLI = %+v; want the check's, then the run's with the alert", starts)
	}
	args := starts[1].Args
	if i := slices.Index(args, "--model"); !slices.Contains(args, "-p") || i < 0 || i+1 >= len(args) || args[i+1] != cliModel {
		t.Errorf("the run started the CLI with %q; want -p and --model %s", args, cliModel)
	}
	if l := runLines(t, logs, "investigations: investigator ready"); len(l) != 1 {
		t.Errorf("investigator ready lines = %v, want one", l)
	}
	if l := runLines(t, logs, warnNoInvestigator); len(l) != 0 {
		t.Errorf("a start with an investigator warned %v", l)
	}
	wantNoErrorLine(t, logs)
	claude.wantNoSecrets(logs)
	assertLogOmits(t, logs, runLogSecrets())
}

// TestCLICheckFailsEndToEnd: a CLI that lists a tool of its own breaks the
// lock, so the check disables the investigator: every run fails with
// investigator_off, the admins are told once, and the server goes on, with
// the mode cli on the Investigations screen (ADR 0029 decisions 6 to 8).
func TestCLICheckFailsEndToEnd(t *testing.T) {
	keepDefaultLogger(t)
	claude := useFakeClaude(t)
	claude.write(claudeExtraFile, "Read")
	claude.write(claudeHoldFile, "")
	e := startRunsE2E(t, cliEnv(t, t.TempDir()))
	stopHealth := e.watchHealth()

	// While the check goes on, alerts are taken and their runs wait.
	waitFor(t, "the start of the CLI", func() bool { return len(claude.starts()) == 1 })
	tok := e.newRelicToken()
	e.alert(tok, "e2e-cli-0002", runsTitle)
	if got, r := e.runs.InvestigatorState(), e.run(1, 1); got != investigations.InvestigatorChecking ||
		r.State != investigations.RunQueued {
		t.Errorf("during the check: investigator %s, run %s; want checking and queued", got, r.State)
	}

	claude.release()
	r := e.waitRun(1, 1, investigations.RunFailed)
	if r.EndReason != investigations.ReasonInvestigatorOff || r.Spend.Tokens != 0 || r.Spend.Turns != 0 {
		t.Errorf("run = %+v, want failed with investigator_off, nothing spent", r)
	}
	if got := e.runs.InvestigatorState(); got != investigations.InvestigatorDisabled {
		t.Errorf("investigator = %s, want disabled", got)
	}
	// The notice is queued in a Write of its own, which the run does not wait
	// for; the run's own report notification is there before it.
	waitFor(t, "the notice to the admins", func() bool { return len(noticesOf(e.notices(), "admin")) > 0 })
	e.alert(tok, "e2e-cli-0003", runsTitle)
	if r := e.waitRun(2, 1, investigations.RunFailed); r.EndReason != investigations.ReasonInvestigatorOff {
		t.Errorf("the next run = %+v, want failed with investigator_off", r)
	}

	d := readScreen[screenDetail](t, e.signedIn(stackMember), "/api/investigations/1")
	if d.Investigator.Mode != "cli" || d.Run == nil || d.Run.EndReason != "investigator_off" {
		t.Errorf("the screen shows %+v and run %+v, want the mode cli and investigator_off", d.Investigator, d.Run)
	}
	stopHealth()
	logs := e.stopAndLogs()

	want := queuedNotice{
		kind:  "admin",
		title: "Investigations are disabled",
		summary: "Alerts are still received, but not investigated, until Ops Copilot restarts and its check of the " +
			"Claude CLI passes. Reason: the CLI did not keep to the read-only tools, or is not the pinned version.",
		link:       "/settings",
		recipients: `["` + stackAdmin + `"]`,
	}
	wantReports := make([]queuedNotice, 2)
	for i := range wantReports {
		wantReports[i] = queuedNotice{kind: "report", title: "Investigation failed: " + runsTitle,
			summary: "This alert was not investigated: the investigator is off or disabled on this server.",
			link:    "/investigations/" + strconv.Itoa(i+1), project: "Unassigned", severity: "high"}
	}
	got := e.notices()
	if admin := noticesOf(got, "admin"); len(admin) != 1 || admin[0] != want {
		t.Errorf("notices to the admins = %+v, want one %+v", admin, want)
	}
	if reports := noticesOf(got, "report"); len(got) != 3 || !slices.Equal(reports, wantReports) {
		t.Errorf("notifications = %+v, want the admins' and %+v", got, wantReports)
	}
	disabled := runLines(t, logs, "investigations: investigator disabled")
	if len(disabled) != 1 || disabled[0]["level"] != "WARN" || disabled[0]["reason"] != "lock_broken" {
		t.Errorf("investigator disabled lines = %v, want one WARN with lock_broken", disabled)
	}
	if l := runLines(t, logs, warnNoInvestigator); len(l) != 0 {
		t.Errorf("a start with an investigator warned %v", l)
	}
	if n := len(claude.starts()); n != 1 {
		t.Errorf("the CLI was started %d times, want once, for the check", n)
	}
	claude.wantNoSecrets(logs)
	assertLogOmits(t, logs, runLogSecrets())
}
