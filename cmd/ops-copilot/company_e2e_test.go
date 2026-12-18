package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/companymcp/adapters/mcpclient"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// realNewCompanyMCP is the binary's newCompanyMCP, kept before TestMain
// replaces it with fakeCompanyMCP: package variables are set before TestMain
// runs.
var realNewCompanyMCP = newCompanyMCP

// The made-up address of the company MCP: the two words are in no other value
// of these tests, so a log line that holds one quotes the URL.
const (
	companyE2EHost = "pangolin.example.com"
	companyE2EPath = "/axolotl/mcp"
	companyE2EURL  = "https://" + companyE2EHost + companyE2EPath
)

// companyE2EToken is a made-up token. It is put together here so that no
// scanner takes the source for a leak.
var companyE2EToken = "cmp-" + strings.Repeat("Zq4x", 8)

// fakeCompany is the company MCP in the tests of this package. Without list it
// has no tool. It keeps the calls that reached it.
type fakeCompany struct {
	list func(ctx context.Context) ([]companymcp.ServerTool, error)
	// call answers a call from its arguments.
	call func(args string) (companymcp.Answer, error)

	mu   sync.Mutex
	sent []string // the name and the arguments of each call
}

func (f *fakeCompany) ListTools(ctx context.Context) ([]companymcp.ServerTool, error) {
	if f.list == nil {
		return nil, nil
	}
	return f.list(ctx)
}

func (f *fakeCompany) CallTool(_ context.Context, name string, args json.RawMessage) (companymcp.Answer, error) {
	f.mu.Lock()
	f.sent = append(f.sent, name+" "+string(args))
	f.mu.Unlock()
	return f.call(string(args))
}

// calls returns the calls that reached f.
func (f *fakeCompany) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

// fakeCompanyMCP replaces newCompanyMCP in every test of this package, so no
// test, run()-based ones included, reaches a company MCP.
func fakeCompanyMCP(config.Config) (companymcp.Server, error) { return &fakeCompany{}, nil }

// useCompanyMCP makes newCompanyMCP return f until the test ends.
func useCompanyMCP(t *testing.T, f *fakeCompany) {
	t.Helper()
	newCompanyMCP = func(config.Config) (companymcp.Server, error) { return f, nil }
	t.Cleanup(func() { newCompanyMCP = fakeCompanyMCP })
}

// listCompanyTools is a list of three tools, of which companyE2EConfig names
// the first two.
func listCompanyTools(context.Context) ([]companymcp.ServerTool, error) {
	schema := json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string"},"path":{"type":"string"}}}`)
	var tools []companymcp.ServerTool
	for _, name := range []string{"read_file", "search_code", "list_people"} {
		tools = append(tools, companymcp.ServerTool{Name: name, Description: "Reads.", InputSchema: schema, ReadOnly: true})
	}
	return tools, nil
}

// companyE2EConfig is the company MCP part of a good configuration.
func companyE2EConfig() config.Config {
	return config.Config{
		CompanyMCPURL:     companyE2EURL,
		CompanyMCPToken:   config.NewSecret(companyE2EToken),
		CompanyMCPTools:   []string{"read_file", "search_code"},
		CompanyMCPRepoArg: "repo",
	}
}

// companyE2E is the whole stack with the company MCP's tools, as run wires
// them, over a projects service with a store of its own.
type companyE2E struct {
	*mcpE2E
	projects   *projects.Service
	projectsDB *sqlite.DB
	// shop is a project with the one repository acme/shop.
	shop int64
	// proxyLogs is what the proxy logged.
	proxyLogs *lockedBuffer
}

// startCompanyE2E starts the stack over f and waits until the proxy has its
// tools.
func startCompanyE2E(t *testing.T, f *fakeCompany) *companyE2E {
	t.Helper()
	f.list = listCompanyTools
	useCompanyMCP(t, f)
	db := openE2EDB(t)
	cfg := companyE2EConfig()
	projs := newProjectsService(cfg, db, clock.System{})
	shop, err := projs.Create(t.Context(), projects.Core{Name: "Shop"})
	if err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := projs.SetRepositories(t.Context(), shop.ID, []string{"acme/shop"}); err != nil {
		t.Fatalf("set its repository: %v", err)
	}

	logs := &lockedBuffer{}
	proxy, err := companyMCPProxy(t.Context(), cfg, logging.New(logs, slog.LevelDebug), projs)
	if err != nil || proxy == nil {
		t.Fatalf("companyMCPProxy() = %v, %v; want a proxy", proxy, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- proxy.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run() = %v, want nil", err)
		}
	})
	// It waits for the first list.
	if defs, err := proxy.Definitions(t.Context(), shop.ID); err != nil || len(defs) != 2 {
		t.Fatalf("the proxy offers %d tools, error %v; want 2", len(defs), err)
	}
	return &companyE2E{
		mcpE2E:     startMCPE2E(t, investigator.CompanyTools(proxy)...),
		projects:   projs,
		projectsDB: db,
		shop:       shop.ID,
		proxyLogs:  logs,
	}
}

// openProjectRun opens a run of the project that lasts until the endpoint
// ends, and returns its token.
func (e *companyE2E) openProjectRun(projectID int64, rec investigator.Recorder) string {
	e.t.Helper()
	run := e.inv.Runs.Open(context.Background(), investigator.RunInfo{ID: 7, ProjectID: projectID}, rec)
	token, err := run.IssueToken()
	if err != nil {
		e.t.Fatalf("IssueToken: %v", err)
	}
	return token
}

// listedTools returns the names that cs lists, in order. Every tool must be
// announced as read-only.
func listedTools(t *testing.T, what string, cs *mcp.ClientSession) []string {
	t.Helper()
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("%s tools/list: %v", what, err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s: %s is not announced as read-only", what, tool.Name)
		}
	}
	slices.Sort(names)
	return names
}

// TestCompanyToolsInsideOnly checks the exact tools of both endpoints: the
// internal one has those of COMPANY_MCP_TOOLS for a project with a repository
// and not for "Unassigned", and public /mcp serves the two document tools and
// knows no other (ADR 0021 decision 1, ADR 0023 decisions 1 and 5). Not being
// listed is no protection, so it also calls what is not offered: a run of
// "Unassigned" cannot use a company tool, not even with a repository that
// another project has, and no run can use a tool of the company MCP that
// COMPANY_MCP_TOOLS does not name. Both are refused before anything is sent
// (ADR 0023 decisions 4 and 6).
func TestCompanyToolsInsideOnly(t *testing.T) {
	f := &fakeCompany{call: func(string) (companymcp.Answer, error) {
		return companymcp.Answer{Items: []companymcp.Item{{Kind: companymcp.ItemText, Text: "answered"}}}, nil
	}}
	e := startCompanyE2E(t, f)
	person := e.signedIn(auth.Identity{Email: e2eMember, EmailVerified: true, Name: "Member Example"})
	oe := &oauthE2E{t: t, b: person.browser, idp: e.idp, svc: e.oauth, logs: e.logs, secrets: map[string]string{}}
	key := createKey(oe, person, e2eMember, "Laptop", 30).Key

	public, _ := e.session(e.url, apiKey(key), "")
	shop, _ := e.connect(e.inv.origin(), bearer(e.openProjectRun(e.shop, nil)), "")
	unassigned, _ := e.connect(e.inv.origin(), bearer(e.openProjectRun(projects.UnassignedID, nil)), "")

	own := []string{"get_doc", "search_docs"}
	for _, side := range []struct {
		name string
		cs   *mcp.ClientSession
		want []string
	}{
		{"public", public, own},
		{"internal, a project with a repository", shop, []string{"company_read_file", "company_search_code", "get_doc", "search_docs"}},
		{"internal, Unassigned", unassigned, own},
	} {
		if names := listedTools(t, side.name, side.cs); !slices.Equal(names, side.want) {
			t.Errorf("%s: tools %v, want exactly %v", side.name, names, side.want)
		}
	}
	for _, name := range []string{"company_read_file", "read_file"} {
		var wire *jsonrpc.Error
		if _, err := public.CallTool(t.Context(), &mcp.CallToolParams{Name: name}); !errors.As(err, &wire) {
			t.Errorf("%s on public /mcp: error %v, want a JSON-RPC error", name, err)
		}
	}

	for _, tt := range []struct {
		name string
		cs   *mcp.ClientSession
		tool string
		want string
	}{
		{
			"a company tool for Unassigned", unassigned, "company_read_file",
			"The project of this run has no repository, so the tools of the company MCP cannot be used",
		},
		{"a tool COMPANY_MCP_TOOLS does not name", shop, "company_list_people", "There is no tool with that name"},
	} {
		res := callTool(t, tt.cs, tt.tool, map[string]any{"repo": "acme/shop"})
		if text := toolText(t, res); !res.IsError || text != tt.want {
			t.Errorf("%s: isError %v, text %q; want the error %q", tt.name, res.IsError, text, tt.want)
		}
	}
	if sent := f.calls(); len(sent) != 0 {
		t.Errorf("the company MCP got %q, want nothing", sent)
	}
}

// TestCompanyCallE2E calls the company MCP through the internal endpoint: a
// call on the project's repository is answered and masked, one on another
// repository never leaves until the project has that repository, and neither
// the token and the URL, nor what was asked and answered, is in the log (ADR
// 0021 decisions 2, 3 and 5, ADR 0023 decisions 6 to 8).
func TestCompanyCallE2E(t *testing.T) {
	const (
		password = "otter-kettle-saddle-fig" //nolint:gosec // G101: made up
		refused  = "The repository argument must be exactly one of the repositories in the tool's input schema"
	)
	f := &fakeCompany{call: func(args string) (companymcp.Answer, error) {
		if strings.Contains(args, "broken") {
			return companymcp.Answer{}, errors.New("POST " + companyE2EURL + ": Bearer " + companyE2EToken)
		}
		return companymcp.Answer{Items: []companymcp.Item{
			{Kind: companymcp.ItemText, Text: "capybara = 1\npassword=" + password},
		}}, nil
	}}
	e := startCompanyE2E(t, f)
	steps := &stepRecorder{}
	runToken := e.openProjectRun(e.shop, steps.record)
	cs, tr := e.connect(e.inv.origin(), bearer(runToken), "")

	// call reads path in repo and checks the answer and its step.
	call := func(repo, path, text string, outcome investigator.Outcome) {
		t.Helper()
		res := callTool(t, cs, "company_read_file", map[string]any{"repo": repo, "path": path})
		if got := toolText(t, res); got != text || res.IsError != (outcome != investigator.OutcomeOK) {
			t.Errorf("%s in %s: isError %v, text %q; want %q", path, repo, res.IsError, got, text)
		}
		recorded := steps.all()
		if len(recorded) == 0 {
			t.Fatalf("%s in %s: no step", path, repo)
		}
		last := recorded[len(recorded)-1]
		if last.Tool != "company_read_file" || last.Answer != (investigator.Answer{Text: text, Outcome: outcome}) {
			t.Errorf("%s in %s: step %+v, want the answer the client got and %s", path, repo, last, outcome)
		}
	}
	const masked = "capybara = 1\npassword=[REDACTED:secret]"
	call("acme/shop", "walrus.go", masked, investigator.OutcomeOK)
	call("acme/blog", "walrus.go", refused, investigator.OutcomeRefused)
	if _, err := e.projects.SetRepositories(t.Context(), e.shop, []string{"acme/shop", "acme/blog"}); err != nil {
		t.Fatalf("add a repository: %v", err)
	}
	call("acme/blog", "walrus.go", masked, investigator.OutcomeOK)
	call("acme/shop", "broken.go", "internal error", investigator.OutcomeFailed)

	want := []string{
		`read_file {"path":"walrus.go","repo":"acme/shop"}`,
		`read_file {"path":"walrus.go","repo":"acme/blog"}`,
		`read_file {"path":"broken.go","repo":"acme/shop"}`,
	}
	if sent := f.calls(); !slices.Equal(sent, want) {
		t.Errorf("the company MCP got %q, want %q", sent, want)
	}
	if recorded := steps.all(); len(recorded) != 4 {
		t.Errorf("%d steps, want 4", len(recorded))
	}

	// What a person or Claude can read: the answers and the steps.
	var shown []string
	for _, x := range tr.exchanges {
		shown = append(shown, string(x.res))
	}
	for _, s := range steps.all() {
		shown = append(shown, s.Tool+" "+s.Arguments+" "+s.Answer.Text)
	}
	for _, text := range shown {
		for what, v := range map[string]string{"token": companyE2EToken, "password": password} {
			if piece := leaked(text, v); piece != "" {
				t.Errorf("%.300q holds %q of the %s", text, piece, what)
			}
		}
		if strings.Contains(text, companyE2EHost) || strings.Contains(text, companyE2EPath) {
			t.Errorf("%.300q holds the URL", text)
		}
	}

	logs := e.stopAndLogs() + e.proxyLogs.String()
	if line := `"tool":"company_read_file","outcome":"failed"`; !strings.Contains(logs, line) {
		t.Errorf("the log has no %s: %s", line, logs)
	}
	assertLogOmits(t, logs, map[string]string{
		"host": companyE2EHost, "path of the URL": companyE2EPath, "path": "walrus", "repository": "acme/",
		"answer": "capybara", "password": password,
	})
	assertNoToken(t, logs, "company token", companyE2EToken)
	assertNoToken(t, logs, "run token", runToken)
}

// TestCompanyStoreFailure checks that a store that cannot be read fails a call
// before it leaves, and costs a listing the company's tools only (ADR 0023
// decisions 5 and 6).
func TestCompanyStoreFailure(t *testing.T) {
	f := &fakeCompany{}
	e := startCompanyE2E(t, f)
	steps := &stepRecorder{}
	cs, _ := e.connect(e.inv.origin(), bearer(e.openProjectRun(e.shop, steps.record)), "")
	if err := e.projectsDB.Close(); err != nil {
		t.Fatalf("close the store of the projects: %v", err)
	}

	res := callTool(t, cs, "company_read_file", map[string]any{"repo": "acme/shop"})
	if text := toolText(t, res); !res.IsError || text != "internal error" {
		t.Errorf("the call: isError %v, text %q; want an internal error", res.IsError, text)
	}
	if recorded := steps.all(); len(recorded) != 1 || recorded[0].Answer.Outcome != investigator.OutcomeFailed {
		t.Errorf("steps = %+v, want one that failed", recorded)
	}
	if sent := f.calls(); len(sent) != 0 {
		t.Errorf("the company MCP got %q, want nothing", sent)
	}
	if names := listedTools(t, "internal", cs); !slices.Equal(names, []string{"get_doc", "search_docs"}) {
		t.Errorf("tools = %v, want the document tools only", names)
	}
}

// TestProjectRepositories checks what the proxy is told of a project: its
// repositories as they are stored now, none for an unknown one, and the error
// of a store that cannot be read (ADR 0023 decision 6).
func TestProjectRepositories(t *testing.T) {
	db := openE2EDB(t)
	projs := newProjectsService(config.Config{}, db, clock.System{})
	shop, err := projs.Create(t.Context(), projects.Core{Name: "Shop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projs.SetRepositories(t.Context(), shop.ID, []string{"acme/shop", "acme/Shop-API"}); err != nil {
		t.Fatal(err)
	}
	source := projectRepositories{svc: projs}
	if repos, err := source.Repositories(t.Context(), shop.ID); err != nil ||
		!slices.Equal(repos, []string{"acme/shop", "acme/Shop-API"}) {
		t.Errorf("Repositories() = %q, %v; want the two of the project", repos, err)
	}
	if repos, err := source.Repositories(t.Context(), shop.ID+1); err != nil || len(repos) != 0 {
		t.Errorf("Repositories() of an unknown project = %q, %v; want none and no error", repos, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if repos, err := source.Repositories(t.Context(), shop.ID); err == nil || len(repos) != 0 {
		t.Errorf("Repositories() of a closed store = %q, %v; want an error only", repos, err)
	}
}

// TestNewCompanyMCP checks that the binary asks the company MCP through the
// MCP client, and that a configuration it cannot use is an error that quotes
// none of it, with no client beside it. Building it makes no call.
func TestNewCompanyMCP(t *testing.T) {
	server, err := realNewCompanyMCP(companyE2EConfig())
	if err != nil {
		t.Fatalf("newCompanyMCP: %v", err)
	}
	if _, ok := server.(*mcpclient.Client); !ok {
		t.Errorf("server = %T, want *mcpclient.Client", server)
	}

	for name, change := range map[string]func(*config.Config){
		"no token":       func(c *config.Config) { c.CompanyMCPToken = config.Secret{} },
		"plain http":     func(c *config.Config) { c.CompanyMCPURL = "http://" + companyE2EHost + companyE2EPath },
		"a query":        func(c *config.Config) { c.CompanyMCPURL += "?team=axolotl" },
		"cannot be read": func(c *config.Config) { c.CompanyMCPURL += "%zz" },
	} {
		cfg := companyE2EConfig()
		change(&cfg)
		server, err := realNewCompanyMCP(cfg)
		if err == nil || server != nil {
			t.Errorf("%s: newCompanyMCP = %v, %v; want nil and an error", name, server, err)
			continue
		}
		for _, v := range []string{companyE2EToken, "pangolin", "axolotl"} {
			if strings.Contains(err.Error(), v) {
				t.Errorf("%s: the error quotes the configuration: %v", name, err)
			}
		}
	}
}

// TestCompanyMCPProxy checks that there is a proxy only when the company MCP
// is configured, also with no tool named, that a client or a proxy that cannot
// be built is a *startError, and that the one log line says on or off and how
// many tools are named (ADR 0023 decision 2).
func TestCompanyMCPProxy(t *testing.T) {
	projs := newProjectsService(config.Config{}, openE2EDB(t), clock.System{})
	build := func(cfg config.Config) (*companymcp.Proxy, string, error) {
		logs := &lockedBuffer{}
		proxy, err := companyMCPProxy(t.Context(), cfg, logging.New(logs, slog.LevelDebug), projs)
		return proxy, logs.String(), err
	}
	noTools := companyE2EConfig()
	noTools.CompanyMCPTools, noTools.CompanyMCPRepoArg = nil, ""
	for _, tt := range []struct {
		name  string
		cfg   config.Config
		on    bool
		tools int
	}{
		{"off", config.Config{}, false, 0},
		{"on", companyE2EConfig(), true, 2},
		{"on without a tool", noTools, true, 0},
	} {
		proxy, logs, err := build(tt.cfg)
		if err != nil || (proxy != nil) != tt.on {
			t.Errorf("%s: proxy %v, error %v", tt.name, proxy, err)
		}
		if tools := investigator.CompanyTools(proxy); len(tools) != tt.tools {
			t.Errorf("%s: %d tools, want %d", tt.name, len(tools), tt.tools)
		}
		lines := jsonLines(t, bytes.NewBufferString(logs))
		if len(lines) != 1 {
			t.Fatalf("%s: the log is %q, want one line", tt.name, logs)
		}
		checkCompanyLine(t, lines, tt.on, tt.tools)
	}

	noArg := companyE2EConfig()
	noArg.CompanyMCPRepoArg = ""
	badURL := companyE2EConfig()
	badURL.CompanyMCPURL = "http://" + companyE2EHost
	newCompanyMCP = realNewCompanyMCP
	t.Cleanup(func() { newCompanyMCP = fakeCompanyMCP })
	for msg, cfg := range map[string]config.Config{
		"company mcp client setup failed": badURL,
		"company mcp proxy setup failed":  noArg,
	} {
		proxy, logs, err := build(cfg)
		var se *startError
		if proxy != nil || !errors.As(err, &se) || se.msg != msg {
			t.Errorf("proxy %v, error %v; want a *startError %q only", proxy, err, msg)
		}
		if logs != "" {
			t.Errorf("%s: the log holds %q, want nothing", msg, logs)
		}
	}
}

// checkCompanyLine checks the "company mcp" line of a start, which says
// enabled and, when it is, the number of tools named, and nothing else.
func checkCompanyLine(t *testing.T, lines []map[string]any, enabled bool, tools int) {
	t.Helper()
	l, ok := findLine(lines, "company mcp")
	if !ok {
		t.Fatalf("no %q line in %v", "company mcp", lines)
	}
	want := map[string]any{"level": "INFO", "msg": "company mcp", "time": l["time"], "enabled": enabled}
	if enabled {
		want["tools"] = float64(tools) // JSON numbers decode as float64
	}
	if !maps.Equal(l, want) {
		t.Errorf("company mcp: the line is %v, want %v", l, want)
	}
}

// companyRunEnv is the environment of a run with the four variables set.
func companyRunEnv(t *testing.T) map[string]string {
	return map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       "owner@example.com",
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             t.TempDir(),
		"LOG_LEVEL":            "debug",
		"COMPANY_MCP_URL":      companyE2EURL,
		"COMPANY_MCP_TOKEN":    companyE2EToken,
		"COMPANY_MCP_TOOLS":    "read_file,search_code",
		"COMPANY_MCP_REPO_ARG": "repo",
	}
}

// checkCompanyRun checks the log of a run: the "company mcp" line, the number
// of tools of the investigator, the clean end, and that neither the token nor
// the URL is in it.
func checkCompanyRun(t *testing.T, code int, out string, enabled bool, tools int) {
	t.Helper()
	if code != exitOK {
		t.Errorf("run() = %d, want 0; log %s", code, out)
	}
	lines := jsonLines(t, bytes.NewBufferString(out))
	checkCompanyLine(t, lines, enabled, tools)
	if l, _ := findLine(lines, "investigator endpoint listening"); l["tools"] != float64(2+tools) {
		t.Errorf("investigator endpoint listening: tools = %v, want %d", l["tools"], 2+tools)
	}
	if _, ok := findLine(lines, "stopped"); !ok {
		t.Errorf("no %q line: %s", "stopped", out)
	}
	assertLogOmits(t, out, map[string]string{"host": companyE2EHost, "path": companyE2EPath})
	assertNoToken(t, out, "company token", companyE2EToken)
}

// watchedLog is a log that closes seen once a line holds want.
type watchedLog struct {
	lockedBuffer
	want string
	seen chan struct{}
	once sync.Once
}

func (l *watchedLog) Write(p []byte) (int, error) {
	n, err := l.lockedBuffer.Write(p)
	if bytes.Contains(p, []byte(l.want)) {
		l.once.Do(func() { close(l.seen) })
	}
	return n, err
}

// TestRunCompanyMCP checks that run asks the company MCP when the four
// variables are set, logs how that went without the error's text, and stops
// cleanly (ADR 0023 decisions 2, 4 and 9).
func TestRunCompanyMCP(t *testing.T) {
	for _, tt := range []struct {
		name, want string
		list       func(context.Context) ([]companymcp.ServerTool, error)
	}{
		{"reachable", `"msg":"company mcp: reachable"`, listCompanyTools},
		{
			"unreachable", `"msg":"company mcp: unreachable","cause":"*errors.errorString"`,
			func(context.Context) ([]companymcp.ServerTool, error) {
				return nil, errors.New("POST " + companyE2EURL + ": Bearer " + companyE2EToken)
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			keepDefaultLogger(t)
			useCompanyMCP(t, &fakeCompany{list: tt.list})
			env := companyRunEnv(t)
			log := &watchedLog{want: tt.want, seen: make(chan struct{})}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan int, 1)
			go func() { done <- run(ctx, nil, envOf(env), nil, log, io.Discard) }()

			within(t, tt.want, log.seen)
			cancel()
			checkCompanyRun(t, within(t, "the end of run", done), log.String(), true, 2)
		})
	}
}

// TestRunCompanyMCPOff checks that without the variables no client is built
// and the investigator has the document tools only (ADR 0023 decision 2).
func TestRunCompanyMCPOff(t *testing.T) {
	keepDefaultLogger(t)
	newCompanyMCP = func(config.Config) (companymcp.Server, error) {
		t.Error("a client of the company MCP was built")
		return &fakeCompany{}, nil
	}
	t.Cleanup(func() { newCompanyMCP = fakeCompanyMCP })
	env := companyRunEnv(t)
	maps.DeleteFunc(env, func(name, _ string) bool { return strings.HasPrefix(name, "COMPANY_MCP_") })

	code, stdout, _ := serveUntilHealthy(t, envOf(env))
	checkCompanyRun(t, code, stdout.String(), false, 0)
}

// TestRunCompanyMCPNeverAnswers checks that a company MCP that does not answer
// holds up neither the start nor, beyond the 8 seconds of ADR 0006 §8, the
// end, and that run returns only once the list in flight has (ADR 0023
// decision 4).
func TestRunCompanyMCPNeverAnswers(t *testing.T) {
	keepDefaultLogger(t)
	asked, returned := make(chan struct{}, 1), make(chan struct{})
	useCompanyMCP(t, &fakeCompany{list: func(ctx context.Context) ([]companymcp.ServerTool, error) {
		defer close(returned)
		asked <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}})

	env := companyRunEnv(t)
	var stopAt time.Time
	code, stdout, _ := serveUntilHealthyThen(t, envOf(env), func(client *http.Client) {
		within(t, "the list", asked)
		res, err := client.Get("http://" + env["LISTEN_ADDR"] + "/healthz")
		if err != nil {
			t.Fatalf("GET /healthz while the list is in flight: %v", err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Errorf("GET /healthz while the list is in flight: status %d, want 200", res.StatusCode)
		}
		stopAt = time.Now()
	})
	if took := time.Since(stopAt); took >= 8*time.Second {
		t.Errorf("run() returned %v after the stop, want less than 8s", took)
	}
	select {
	case <-returned:
	default:
		t.Error("run() returned while the list was in flight")
	}
	checkCompanyRun(t, code, stdout.String(), true, 2)
	if strings.Contains(stdout.String(), "company mcp: ") {
		t.Errorf("the log has a state of the company MCP, want none: %s", stdout)
	}
}
