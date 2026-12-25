package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// screenPaths are the three reads of the Investigations screen, for run 1
// and step 1 of investigation 1 (ADR 0027 decisions 3 to 5).
var screenPaths = []string{
	"/api/investigations",
	"/api/investigations/1",
	"/api/investigations/1/runs/1/steps/1",
}

// screenList is what these tests read of GET /api/investigations.
type screenList struct {
	DisplayTZ string `json:"display_tz"`
	Counts    struct {
		All    int64 `json:"all"`
		Open   int64 `json:"open"`
		Failed int64 `json:"failed"`
	} `json:"counts"`
	Total          int64 `json:"total"`
	Investigations []struct {
		ID      int64  `json:"id"`
		Title   string `json:"title"`
		Project string `json:"project"`
	} `json:"investigations"`
}

// screenStep is what these tests read of a step, previewed or whole.
type screenStep struct {
	ID     int64  `json:"id"`
	Seq    int    `json:"seq"`
	Tool   string `json:"tool"`
	Source string `json:"source"`
}

// screenChannel is one channel of a run's delivery (ADR 0030 decision 7).
type screenChannel struct {
	Channel    string   `json:"channel"`
	Target     *string  `json:"target"`
	Recipients []string `json:"recipients"`
	Skipped    []struct {
		Email  string `json:"email"`
		Reason string `json:"reason"`
	} `json:"skipped"`
	State    string  `json:"state"`
	Attempts int     `json:"attempts"`
	At       *string `json:"at"`
}

// screenDelivery is the delivery of a run's report.
type screenDelivery struct {
	RequestedBy *string         `json:"requested_by"`
	RequestedAt *string         `json:"requested_at"`
	Channels    []screenChannel `json:"channels"`
}

// screenDetail is what these tests read of GET /api/investigations/{id}.
type screenDetail struct {
	DisplayTZ    string `json:"display_tz"`
	Investigator struct {
		Mode  string `json:"mode"`
		Model string `json:"model"`
	} `json:"investigator"`
	Budget struct {
		Tokens  int64 `json:"tokens"`
		Turns   int64 `json:"turns"`
		Minutes int64 `json:"minutes"`
	} `json:"budget"`
	Investigation struct {
		ID int64 `json:"id"`
	} `json:"investigation"`
	RunsTotal int64 `json:"runs_total"`
	ResendRun *int  `json:"resend_run"`
	Run       *struct {
		Number    int            `json:"number"`
		State     string         `json:"state"`
		EndReason string         `json:"end_reason"`
		Steps     []screenStep   `json:"steps"`
		Delivery  screenDelivery `json:"delivery"`
	} `json:"run"`
}

// readScreen sends GET path with b's session and no CSRF header, fails
// unless it answers 200 with no-store, and returns its JSON as a T.
func readScreen[T any](t *testing.T, b *stackBrowser, path string) T {
	t.Helper()
	res, body := b.do(http.MethodGet, path, nil)
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET %s: status %d, Cache-Control %q, body %s; want 200 with no-store",
			path, res.StatusCode, res.Header.Get("Cache-Control"), body)
	}
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("GET %s: body %s: %v", path, body, err)
	}
	return v
}

// wantOneListed fails unless l counts and lists only investigation 1, of
// the project Unassigned.
func wantOneListed(t *testing.T, what string, l screenList) {
	t.Helper()
	if l.DisplayTZ != "Asia/Ho_Chi_Minh" || l.Counts.All != 1 || l.Total != 1 || len(l.Investigations) != 1 {
		t.Fatalf("%s = %+v; want counts.all 1 and one investigation in Asia/Ho_Chi_Minh", what, l)
	}
	if got := l.Investigations[0]; got.ID != 1 || got.Title != runsTitle || got.Project != "Unassigned" {
		t.Errorf("%s lists %+v; want investigation 1, %q, of Unassigned", what, got, runsTitle)
	}
}

// TestInvestigatorMode checks the mode the screen shows: INVESTIGATOR when
// this binary has an adapter for it, else off (ADR 0027 decision 11).
func TestInvestigatorMode(t *testing.T) {
	for _, tc := range []struct {
		mode       string
		hasAdapter bool
		want       string
	}{
		{"cli", true, "cli"},
		{"api", true, "api"},
		{"", true, "off"},
		{"cli", false, "off"},
		{"", false, "off"},
	} {
		if got := investigatorMode(tc.mode, tc.hasAdapter); got != tc.want {
			t.Errorf("investigatorMode(%q, %v) = %q, want %q", tc.mode, tc.hasAdapter, got, tc.want)
		}
	}
}

// TestRunBudget checks the budget of a run under the default configuration
// (ADR 0024 decision 4).
func TestRunBudget(t *testing.T) {
	cfg, err := config.Load(envOf(runsEnv(t.TempDir())))
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	want := investigations.Budget{Tokens: 200000, Turns: 30, Time: 10 * time.Minute}
	if got := runBudget(cfg); got != want {
		t.Errorf("runBudget = %+v, want %+v", got, want)
	}
}

// TestInvestigationsScreenE2E: the screen's reads are served behind the
// /api guard to any member, with no CSRF token, and show the server's
// settings; for an INVESTIGATOR this binary has no adapter for, the mode is
// off and the run failed with investigator_off (ADR 0027 decisions 2 to 4,
// 11).
func TestInvestigationsScreenE2E(t *testing.T) {
	keepDefaultLogger(t)
	env := runsEnv(t.TempDir())
	env["INVESTIGATOR"] = "api" // configured, with no adapter in this binary
	e := startRunsE2E(t, env)
	tok := e.newRelicToken()

	for _, path := range screenPaths {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+e.addr+path, nil)
		if err != nil {
			t.Fatalf("GET %s signed out: %v", path, err)
		}
		res, err := e.client.Do(req)
		if err != nil {
			t.Fatalf("GET %s signed out: %v", path, err)
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			t.Fatalf("GET %s signed out: read body: %v", path, err)
		}
		wantRefusal(t, "GET "+path+" signed out", res, body, http.StatusUnauthorized, "unauthenticated")
	}

	e.alert(tok, "e2e-screen-0001", runsTitle)
	member := e.signedIn(stackMember)
	wantOneListed(t, "the list", readScreen[screenList](t, member, "/api/investigations"))

	e.waitRun(1, 1, investigations.RunFailed)
	failed := readScreen[screenList](t, member, "/api/investigations?filter=failed")
	wantOneListed(t, "the failed list", failed)
	if failed.Counts.Failed != 1 || failed.Counts.Open != 0 {
		t.Errorf("counts = %+v, want 1 failed and 0 open", failed.Counts)
	}

	d := readScreen[screenDetail](t, member, "/api/investigations/1")
	if d.Investigator.Mode != "off" || d.Investigator.Model != "claude-opus-5-5" {
		t.Errorf("investigator = %+v, want off and claude-opus-5-5", d.Investigator)
	}
	if d.Budget.Tokens != 200000 || d.Budget.Turns != 30 || d.Budget.Minutes != 10 {
		t.Errorf("budget = %+v, want 200000 tokens, 30 turns, 10 minutes", d.Budget)
	}
	if d.DisplayTZ != "Asia/Ho_Chi_Minh" || d.Investigation.ID != 1 {
		t.Errorf("display_tz %q, investigation %d; want Asia/Ho_Chi_Minh, 1", d.DisplayTZ, d.Investigation.ID)
	}
	if d.Run == nil || d.Run.Number != 1 || d.Run.State != "failed" || d.Run.EndReason != "investigator_off" {
		t.Errorf("run = %+v, want run 1 failed with investigator_off", d.Run)
	}

	if d := readScreen[screenDetail](t, member, "/api/investigations/1?run=7"); d.Run != nil || d.RunsTotal != 1 {
		t.Errorf("?run=7: run %+v, runs_total %d; want null and 1", d.Run, d.RunsTotal)
	}
	res, body := member.do(http.MethodGet, "/api/investigations/2", nil)
	wantRefusal(t, "an unknown investigation", res, body, http.StatusNotFound, "not_found")
	res, body = member.do(http.MethodGet, "/api/investigations?bogus=1", nil)
	wantRefusal(t, "an unknown parameter", res, body, http.StatusBadRequest, "bad_request")

	logs := e.stopAndLogs()
	if l := runLines(t, logs, "investigations: read request failed"); len(l) != 0 {
		t.Errorf("read fault lines = %v, want none", l)
	}
	wantNoErrorLine(t, logs)
	assertLogOmits(t, logs, runLogSecrets())
}

// TestInvestigationsScreenStepE2E: with an adapter for INVESTIGATOR the
// detail shows its mode and the run's step, which the step route answers
// whole (ADR 0027 decisions 4, 5 and 11).
func TestInvestigationsScreenStepE2E(t *testing.T) {
	keepDefaultLogger(t)
	useInvestigator(t, newTestInvestigator(false))
	env := runsEnv(t.TempDir())
	env["INVESTIGATOR"] = "cli"
	e := startRunsE2E(t, env)

	e.alert(e.newRelicToken(), "e2e-screen-0002", runsTitle)
	e.waitRun(1, 1, investigations.RunReported)
	member := e.signedIn(stackMember)

	d := readScreen[screenDetail](t, member, "/api/investigations/1")
	if d.Investigator.Mode != "cli" {
		t.Errorf("investigator.mode = %q, want cli", d.Investigator.Mode)
	}
	if d.Run == nil || d.Run.State != "reported" || len(d.Run.Steps) != 1 {
		t.Fatalf("run = %+v, want it reported with one step", d.Run)
	}
	preview := d.Run.Steps[0]
	if preview.ID == 0 || preview.Seq != 1 || preview.Tool != "search_docs" || preview.Source != "docs" {
		t.Errorf("steps[0] = %+v, want step 1, search_docs of docs", preview)
	}

	whole := readScreen[struct {
		DisplayTZ string     `json:"display_tz"`
		Step      screenStep `json:"step"`
	}](t, member, "/api/investigations/1/runs/1/steps/1")
	if whole.Step != preview || whole.DisplayTZ != "Asia/Ho_Chi_Minh" {
		t.Errorf("step = %+v, want %+v in Asia/Ho_Chi_Minh", whole, preview)
	}
	res, body := member.do(http.MethodGet, "/api/investigations/1/runs/1/steps/2", nil)
	wantRefusal(t, "an unknown step", res, body, http.StatusNotFound, "not_found")

	logs := e.stopAndLogs()
	wantNoErrorLine(t, logs)
	assertLogOmits(t, logs, runLogSecrets())
}

// wantNoErrorLine fails when logs holds a line at ERROR.
func wantNoErrorLine(t *testing.T, logs string) {
	t.Helper()
	for _, l := range jsonLines(t, bytes.NewBufferString(logs)) {
		if l["level"] == "ERROR" {
			t.Errorf("error line %v, want none", l)
		}
	}
}
