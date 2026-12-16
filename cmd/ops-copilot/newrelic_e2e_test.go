package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/nrtools"
	"github.com/daniel-vuky/ops-copilot/internal/nrtools/adapters/nerdgraph"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// realNewNewRelicAPI is the binary's newNewRelicAPI, kept before TestMain
// replaces it with fakeNewRelicAPI: package variables are set before TestMain
// runs.
var realNewNewRelicAPI = newNewRelicAPI

// nrE2EAccount is a made-up account id, as a number and as it is written. It
// has 10 digits, so it cannot stand by chance in the 9 of the fraction of a
// log line's time.
const (
	nrE2EAccount     = 1987650432
	nrE2EAccountText = "1987650432"
)

// nrE2EKey is a made-up user key. It is put together here so that no scanner
// takes the source for a leak.
var nrE2EKey = "NRAK-" + strings.Repeat("Q7", 14)

// fakeNewRelic is New Relic in the tests of this package. query, when set,
// answers NRQL; without it, and for every search, there is nothing to find.
type fakeNewRelic struct {
	query func(ctx context.Context) (nrtools.NRQLResult, error)
}

func (f fakeNewRelic) NRQL(ctx context.Context, _ string, _ time.Duration) (nrtools.NRQLResult, error) {
	if f.query == nil {
		return nrtools.NRQLResult{}, nil
	}
	return f.query(ctx)
}

func (fakeNewRelic) SearchEntities(context.Context, string) (nrtools.EntityPage, error) {
	return nrtools.EntityPage{}, nil
}

// fakeNewRelicAPI replaces newNewRelicAPI in every test of this package, so
// no test, run()-based ones included, reaches New Relic.
func fakeNewRelicAPI(config.Config) (nrtools.API, error) { return fakeNewRelic{}, nil }

// nrE2EConfig is the New Relic part of a good configuration.
func nrE2EConfig() config.Config {
	return config.Config{
		NewRelicUserAPIKey: config.NewSecret(nrE2EKey),
		NewRelicAccountID:  nrE2EAccount,
		NewRelicRegion:     "eu",
	}
}

// startNewRelicE2E starts the whole stack with the four tools over api.
func startNewRelicE2E(t *testing.T, api nrtools.API) *mcpE2E {
	t.Helper()
	return startMCPE2E(t, investigator.NewRelicTools(nrtools.New(api, nrE2EAccount, clock.System{}))...)
}

// TestNewRelicToolsInsideOnly checks the exact tools of both endpoints: the
// four of New Relic are on the internal one, and public /mcp serves the two
// document tools and knows no other (ADR 0021 decision 1, ADR 0022 decision
// 1).
func TestNewRelicToolsInsideOnly(t *testing.T) {
	e := startNewRelicE2E(t, fakeNewRelic{})
	person := e.signedIn(auth.Identity{Email: e2eMember, EmailVerified: true, Name: "Member Example"})
	oe := &oauthE2E{t: t, b: person.browser, idp: e.idp, svc: e.oauth, logs: e.logs, secrets: map[string]string{}}
	key := createKey(oe, person, e2eMember, "Laptop", 30).Key
	_, token := openRun(t, e.inv, nil)

	public, _ := e.session(e.url, apiKey(key), "")
	internal, _ := e.connect(e.inv.origin(), bearer(token), "")
	newRelic := []string{"newrelic_deployments", "newrelic_entities", "newrelic_incidents", "newrelic_nrql"}
	for _, side := range []struct {
		name string
		cs   *mcp.ClientSession
		want []string
	}{
		{"public", public, []string{"get_doc", "search_docs"}},
		{"internal", internal, []string{
			"get_doc", "newrelic_deployments", "newrelic_entities", "newrelic_incidents", "newrelic_nrql", "search_docs",
		}},
	} {
		tools, err := side.cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatalf("%s tools/list: %v", side.name, err)
		}
		var names []string
		for _, tool := range tools.Tools {
			names = append(names, tool.Name)
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Errorf("%s %s is not announced as read-only", side.name, tool.Name)
			}
		}
		slices.Sort(names)
		if !slices.Equal(names, side.want) {
			t.Errorf("%s tools = %v, want exactly %v", side.name, names, side.want)
		}
	}
	for _, name := range newRelic {
		var wire *jsonrpc.Error
		if _, err := public.CallTool(t.Context(), &mcp.CallToolParams{Name: name}); !errors.As(err, &wire) {
			t.Errorf("%s on public /mcp: error %v, want a JSON-RPC error", name, err)
		}
	}
}

// TestNewRelicCallE2E asks one NRQL query through the internal endpoint: the
// secrets in its rows are masked in the answer and in the step, and the log
// holds nothing of the query, the rows, the key or the account (ADR 0021
// decisions 2, 3 and 5, ADR 0022 decisions 5 and 7).
func TestNewRelicCallE2E(t *testing.T) {
	const (
		word     = "narwhal"
		query    = "SELECT message FROM Log WHERE message LIKE '%" + word + "%'"
		password = "otter-kettle-saddle-fig" //nolint:gosec // G101: made up
	)
	e := startNewRelicE2E(t, fakeNewRelic{query: func(context.Context) (nrtools.NRQLResult, error) {
		return nrtools.NRQLResult{Rows: []json.RawMessage{
			json.RawMessage(`{"message":"capybara login","password":"` + password + `","note":"` + nrE2EKey + `"}`),
		}}, nil
	}})
	steps := &stepRecorder{}
	_, token := openRun(t, e.inv, steps.record)
	cs, tr := e.connect(e.inv.origin(), bearer(token), "")

	res := callTool(t, cs, "newrelic_nrql", map[string]any{"query": query})
	text := toolText(t, res)
	const row = `"rows":[{"message":"capybara login","password":"[REDACTED:secret]","note":"[REDACTED:newrelic_key]"}]}`
	if res.IsError || !strings.HasSuffix(text, row) {
		t.Errorf("newrelic_nrql: isError %v, text %q; want it to end in %s", res.IsError, text, row)
	}
	recorded := steps.all()
	if len(recorded) != 1 {
		t.Fatalf("%d steps, want 1", len(recorded))
	}
	if s := recorded[0]; s.Tool != "newrelic_nrql" || s.Answer.Text != text || s.Answer.Outcome != investigator.OutcomeOK {
		t.Errorf("step = %+v, want the answer the client got", s)
	}
	for _, x := range tr.exchanges {
		for _, secret := range []string{password, nrE2EKey} {
			if piece := leaked(string(x.res), secret); piece != "" {
				t.Errorf("the answer to %.200s holds %q of a secret", x.req, piece)
			}
		}
	}

	logs := e.stopAndLogs()
	if !strings.Contains(logs, `"tool":"newrelic_nrql","outcome":"ok"`) {
		t.Errorf("the log has no line of the call: %s", logs)
	}
	assertLogOmits(t, logs, map[string]string{
		"query": word, "row": "capybara", "password": password, "key": nrE2EKey, "account": nrE2EAccountText,
	})
	assertNoToken(t, logs, "run token", token)
}

// TestNewRelicRunEndsDuringCall checks that ending a run cancels its question
// to New Relic, and that the caller is told so (ADR 0021 decisions 3 and 6).
func TestNewRelicRunEndsDuringCall(t *testing.T) {
	asked := make(chan struct{}, 1)
	e := startNewRelicE2E(t, fakeNewRelic{query: func(ctx context.Context) (nrtools.NRQLResult, error) {
		asked <- struct{}{}
		<-ctx.Done()
		return nrtools.NRQLResult{}, ctx.Err()
	}})
	steps := &stepRecorder{}
	run, token := openRun(t, e.inv, steps.record)
	cs, _ := e.connect(e.inv.origin(), bearer(token), "")

	type result struct {
		res *mcp.CallToolResult
		err error
	}
	answer := make(chan result, 1)
	go func() {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "newrelic_nrql", Arguments: map[string]any{"query": "SELECT count(*) FROM Log"},
		})
		answer <- result{res, err}
	}()
	within(t, "the question to New Relic", asked)
	run.Close()
	got := within(t, "the answer", answer)
	if got.err != nil {
		t.Fatalf("the call in flight: %v, want an answer", got.err)
	}
	if text := toolText(t, got.res); !got.res.IsError || text != invEnded {
		t.Errorf("the call in flight: isError %v, text %q; want %q", got.res.IsError, text, invEnded)
	}
	if recorded := steps.all(); len(recorded) != 0 {
		t.Errorf("steps = %+v, want none", recorded)
	}
}

// TestNewNewRelicAPI checks that the binary asks New Relic through the
// NerdGraph client, and that a configuration it cannot use is an error that
// quotes none of it, with no client beside it. Building it makes no call.
func TestNewNewRelicAPI(t *testing.T) {
	api, err := realNewNewRelicAPI(nrE2EConfig())
	if err != nil {
		t.Fatalf("newNewRelicAPI: %v", err)
	}
	if _, ok := api.(*nerdgraph.Client); !ok {
		t.Errorf("API = %T, want *nerdgraph.Client", api)
	}

	for name, change := range map[string]func(*config.Config){
		"no key":         func(c *config.Config) { c.NewRelicUserAPIKey = config.Secret{} },
		"account":        func(c *config.Config) { c.NewRelicAccountID = -nrE2EAccount },
		"unknown region": func(c *config.Config) { c.NewRelicRegion = "atlantis" },
	} {
		cfg := nrE2EConfig()
		change(&cfg)
		api, err := realNewNewRelicAPI(cfg)
		if err == nil || api != nil {
			t.Errorf("%s: newNewRelicAPI = %v, %v; want nil and an error", name, api, err)
			continue
		}
		for _, v := range []string{nrE2EKey, nrE2EAccountText, "atlantis"} {
			if strings.Contains(err.Error(), v) {
				t.Errorf("%s: the error quotes the configuration: %v", name, err)
			}
		}
	}
}

// TestNewRelicTools checks that the tools are there only when New Relic is
// configured, that a client that cannot be built is a *startError, and that
// the one log line says on or off and no more (ADR 0022 decision 8).
func TestNewRelicTools(t *testing.T) {
	build := func(cfg config.Config) ([]investigator.Tool, string, error) {
		logs := &lockedBuffer{}
		tools, err := newRelicTools(t.Context(), cfg, logging.New(logs, slog.LevelDebug))
		return tools, logs.String(), err
	}
	for _, tt := range []struct {
		name    string
		cfg     config.Config
		tools   int
		enabled bool
	}{
		{"off", config.Config{}, 0, false},
		{"on", nrE2EConfig(), 4, true},
	} {
		tools, logs, err := build(tt.cfg)
		if err != nil || len(tools) != tt.tools {
			t.Errorf("%s: %d tools, error %v; want %d", tt.name, len(tools), err, tt.tools)
		}
		lines := jsonLines(t, bytes.NewBufferString(logs))
		if len(lines) != 1 {
			t.Fatalf("%s: the log is %q, want one line", tt.name, logs)
		}
		checkNewRelicLine(t, lines, tt.enabled)
	}

	newNewRelicAPI = realNewNewRelicAPI
	t.Cleanup(func() { newNewRelicAPI = fakeNewRelicAPI })
	bad := nrE2EConfig()
	bad.NewRelicRegion = "atlantis"
	tools, logs, err := build(bad)
	var se *startError
	if tools != nil || !errors.As(err, &se) || se.msg != "new relic client setup failed" {
		t.Errorf("bad region: %d tools, error %v; want a *startError only", len(tools), err)
	}
	if logs != "" {
		t.Errorf("bad region: the log holds %q, want nothing", logs)
	}
}

// checkNewRelicLine checks the "new relic tools" line of a start, which has
// no value but enabled.
func checkNewRelicLine(t *testing.T, lines []map[string]any, enabled bool) {
	t.Helper()
	l, ok := findLine(lines, "new relic tools")
	if !ok {
		t.Fatalf("no %q line in %v", "new relic tools", lines)
	}
	if l["enabled"] != enabled {
		t.Errorf("new relic tools: enabled = %v, want %v", l["enabled"], enabled)
	}
	if keys := slices.Sorted(maps.Keys(l)); !slices.Equal(keys, []string{"enabled", "level", "msg", "time"}) {
		t.Errorf("new relic tools: the line has the keys %v, want enabled only", keys)
	}
}

// TestRunNewRelic checks that run gives the investigator the New Relic tools
// when the three variables are set and only then, and that neither the key
// nor the account is in what it writes (ADR 0022 decision 8).
func TestRunNewRelic(t *testing.T) {
	for _, tt := range []struct {
		name  string
		env   map[string]string
		on    bool
		tools float64 // JSON numbers decode as float64
	}{
		{"configured", map[string]string{
			"NEW_RELIC_USER_API_KEY": nrE2EKey, "NEW_RELIC_ACCOUNT_ID": nrE2EAccountText, "NEW_RELIC_REGION": "eu",
		}, true, 6},
		{"not configured", nil, false, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			keepDefaultLogger(t)
			env := map[string]string{
				"PUBLIC_URL":           "https://ops.example.test",
				"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
				"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
				"ALLOWED_EMAILS":       "owner@example.com",
				"LISTEN_ADDR":          freeAddr(t),
				"DATA_DIR":             t.TempDir(),
				"LOG_LEVEL":            "debug",
			}
			maps.Copy(env, tt.env)
			code, stdout, stderr := serveUntilHealthy(t, envOf(env))
			if code != exitOK {
				t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr)
			}
			out := stdout.String() + stderr.String()
			lines := jsonLines(t, stdout)
			if l, _ := findLine(lines, "config loaded"); l["new_relic_configured"] != tt.on {
				t.Errorf("config loaded: new_relic_configured = %v, want %v", l["new_relic_configured"], tt.on)
			}
			checkNewRelicLine(t, lines, tt.on)
			if l, _ := findLine(lines, "investigator endpoint listening"); l["tools"] != tt.tools {
				t.Errorf("investigator endpoint listening: tools = %v, want %v", l["tools"], tt.tools)
			}
			assertLogOmits(t, out, map[string]string{"key": nrE2EKey, "account": nrE2EAccountText})
		})
	}
}
