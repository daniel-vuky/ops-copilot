package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/docstools/adapters/mcpsdk"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	knowsqlite "github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// The values of the /mcp end-to-end tests. Only example domains appear
// here.
const (
	// mcpMarker is a word found in one section of the runbook only.
	mcpMarker = "quokkamarker"
	// mcpFaultMarker is the query of the tool calls that fail or run out
	// of time: it must never reach the log (ADR 0014 decision 7).
	mcpFaultMarker = "wombatfaultquery"
	// mcpWait bounds the wait for a last-used stamp, written after the
	// answer is flushed (ADR 0014 decision 5).
	mcpWait = 5 * time.Second
	// legacyProtocol is the protocol of the second run, with the
	// initialize handshake; listenProtocol is the stateless one of
	// subscriptions/listen and server/discover.
	legacyProtocol = "2025-06-18"
	listenProtocol = "2026-07-28"
	// mcpChallenge is the WWW-Authenticate of every 401 on /mcp (ADR 0014
	// decision 4).
	mcpChallenge = `Bearer resource_metadata="` + oauthIssuer + `/.well-known/oauth-protected-resource/mcp"`
	// toolsListBody is a JSON-RPC tools/list request.
	toolsListBody = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
)

// e2eClock is a settable clock: the system time moved by an offset, so
// time still flows between steps and a step can jump ahead.
type e2eClock struct {
	mu     sync.Mutex
	offset time.Duration
}

// Now returns the system time in UTC plus the offset.
func (c *e2eClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().UTC().Add(c.offset)
}

// advance moves the clock d ahead.
func (c *e2eClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// mcpConfig is the configuration of the /mcp end-to-end tests, with dir as
// DATA_DIR: the member and the admin are listed, and e2eDomainPerson is
// admitted through ALLOWED_DOMAINS with its hd.
func mcpConfig(dir string) config.Config {
	return config.Config{
		PublicURL:             oauthIssuer,
		GoogleClientID:        "client.apps.example",
		GoogleClientSecret:    config.NewSecret("example-client-secret-value"),
		AllowedEmails:         []string{e2eMember, e2eAdmin},
		AllowedDomains:        []string{e2eDomain},
		AdminEmails:           []string{e2eAdmin},
		DataDir:               dir,
		DisplayTZ:             "Asia/Ho_Chi_Minh",
		DocumentMaxFileBytes:  1 << 20,
		DocumentMaxTotalBytes: 10 << 20,
	}
}

// mcpE2E is the whole server as run builds it, API keys, /mcp and the
// investigator's internal endpoint included, with the fake Google provider and the settable clock given to
// the handler and to the OAuth and API key services. Every part logs into
// logs, from the moment the store opens, other handlers built on the same
// store included, so the buffer holds the whole run's log.
type mcpE2E struct {
	t      *testing.T
	cfg    config.Config
	clk    *e2eClock
	db     *sqlite.DB
	logger *slog.Logger
	logs   *lockedBuffer
	idp    *fakeIDP
	docs   *knowledge.Service
	oauth  *oauth.Service
	// inv is the investigator's internal endpoint (ADR 0021).
	inv    *investigatorEndpoint
	url    string
	client *http.Client
	// others are the handlers built by otherHandler.
	others []*httptest.Server

	cancel   context.CancelFunc
	done     chan error
	stopOnce sync.Once
}

// startMCPE2E starts the stack; it stops at the end of the test, before
// the store closes. extra are tools the investigator has beside the
// document tools.
func startMCPE2E(t *testing.T, extra ...investigator.Tool) *mcpE2E {
	t.Helper()
	dir := t.TempDir()
	cfg := mcpConfig(dir)
	logs := &lockedBuffer{}
	logger := logging.New(logs, slog.LevelDebug)
	ctx := context.Background()
	clk := &e2eClock{}

	db, err := sqlite.Open(ctx, sqlite.Options{Dir: dir, Logger: logger})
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
	docs, err := knowledgeStarted(ctx, cfg, db, sched, logger)
	if err != nil {
		t.Fatalf("knowledgeStarted: %v", err)
	}
	inv, err := startInvestigator(ctx, logger, append(investigatorTools(docs), extra...)...)
	if err != nil {
		t.Fatalf("startInvestigator: %v", err)
	}
	t.Cleanup(func() { _ = inv.Close() })
	idp := newFakeIDP()
	ready := &httpserver.Readiness{}
	stopping := make(chan struct{})
	h, err := newHTTPHandler(httpDeps{
		Config:    cfg,
		DB:        db,
		Clock:     clk,
		Logger:    logger,
		Ready:     ready,
		Provider:  idp,
		Knowledge: docs,
		OAuth:     oauthSvc,
		APIKeys:   newAPIKeysService(cfg, db, clk, logger),
		Stopping:  stopping,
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
		done <- runTogether(runCtx, serve, inv.Serve, sched.Run)
	}()

	tr := &http.Transport{}
	e := &mcpE2E{
		t:      t,
		cfg:    cfg,
		clk:    clk,
		db:     db,
		logger: logger,
		logs:   logs,
		idp:    idp,
		docs:   docs,
		oauth:  oauthSvc,
		inv:    inv,
		url:    "http://" + ln.Addr().String(),
		client: &http.Client{
			Transport:     tr,
			Timeout:       rawWait,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		cancel: cancel,
		done:   done,
	}
	t.Cleanup(tr.CloseIdleConnections)
	t.Cleanup(e.stop)
	return e
}

// otherHandler serves a second handler of the binary on the same store and
// clock, built from cfg with its own OAuth and API key services, docs as
// its library and toolTimeout as its tool budget, and returns its URL. It
// logs into the same buffer.
func (e *mcpE2E) otherHandler(cfg config.Config, docs *knowledge.Service, toolTimeout time.Duration) string {
	e.t.Helper()
	ready := &httpserver.Readiness{}
	ready.SetReady(true)
	h, err := newHTTPHandler(httpDeps{
		Config:         cfg,
		DB:             e.db,
		Clock:          e.clk,
		Logger:         e.logger,
		Ready:          ready,
		Provider:       e.idp,
		Knowledge:      docs,
		OAuth:          newOAuthService(cfg, e.db, e.clk, e.logger),
		APIKeys:        newAPIKeysService(cfg, e.db, e.clk, e.logger),
		MCPToolTimeout: toolTimeout,
	})
	if err != nil {
		e.t.Fatalf("newHTTPHandler: %v", err)
	}
	srv := httptest.NewServer(h)
	e.t.Cleanup(srv.Close)
	e.others = append(e.others, srv)
	return srv.URL
}

// closedLibrary returns a document library whose store is closed, so
// every search fails with a store error.
func (e *mcpE2E) closedLibrary() *knowledge.Service {
	e.t.Helper()
	db, err := sqlite.Open(context.Background(), sqlite.Options{Dir: e.t.TempDir(), Logger: e.logger})
	if err != nil {
		e.t.Fatalf("open store: %v", err)
	}
	if err := db.Close(); err != nil {
		e.t.Fatalf("close store: %v", err)
	}
	return knowledge.NewService(knowledge.ServiceDeps{
		Repo:         knowsqlite.NewDocuments(db),
		Tx:           db,
		Logger:       e.logger,
		MaxFileBytes: e.cfg.DocumentMaxFileBytes,
	})
}

// stop shuts every server and the scheduler down and waits for them. It
// is safe to call more than once.
func (e *mcpE2E) stop() {
	e.stopOnce.Do(func() {
		for _, srv := range e.others {
			srv.Close()
		}
		e.cancel()
		select {
		case err := <-e.done:
			if err != nil {
				e.t.Errorf("server and scheduler: %v", err)
			}
		case <-time.After(rawWait):
			e.t.Error("server and scheduler did not stop")
		}
	})
}

// stopAndLogs stops everything and returns the whole run's log.
func (e *mcpE2E) stopAndLogs() string {
	e.stop()
	return e.logs.String()
}

// signedIn returns a new browser signed in as id through the fake
// provider.
func (e *mcpE2E) signedIn(id auth.Identity) *stackBrowser {
	e.t.Helper()
	b := &browser{
		t:       e.t,
		srv:     &httptest.Server{URL: e.url},
		client:  e.client,
		cookies: map[string]string{},
	}
	e.idp.signInAs(id)
	b.signIn("/")
	return &stackBrowser{browser: b, csrf: b.me().CSRFToken}
}

// keyRow is one key of GET /api/keys and the core of the create answer.
type keyRow struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Owner      string  `json:"owner"`
	Prefix     string  `json:"prefix"`
	Scope      string  `json:"scope"`
	LastUsedAt *string `json:"last_used_at"`
	ExpiresAt  string  `json:"expires_at"`
	Key        string  `json:"key"`
}

// connectionRow is one connection of GET /api/connections.
type connectionRow struct {
	ID         int64   `json:"id"`
	App        string  `json:"app"`
	Email      string  `json:"email"`
	LastUsedAt *string `json:"last_used_at"`
}

// createKey creates a key named name for days days through POST /api/keys
// as b, checks the 201, and records the key and its secret part as
// secrets of the run.
func createKey(oe *oauthE2E, b *stackBrowser, owner, name string, days int) keyRow {
	b.t.Helper()
	res, body := b.call(http.MethodPost, "/api/keys", map[string]any{"name": name, "expires_in_days": days})
	b.want("POST /api/keys", res, body, http.StatusCreated, "")
	if got := res.Header.Get("Cache-Control"); got != "no-store" {
		b.t.Errorf("POST /api/keys: Cache-Control %q, want no-store", got)
	}
	var k keyRow
	if err := json.Unmarshal(body, &k); err != nil {
		b.t.Fatalf("POST /api/keys: body %s: %v", body, err)
	}
	if len(k.Key) != 46 || !strings.HasPrefix(k.Key, "oc_") || k.Prefix != k.Key[:7] || k.Owner != owner ||
		k.Name != name || k.Scope != "docs:read" || k.LastUsedAt != nil {
		b.t.Fatalf("POST /api/keys: answer id %d, owner %q, name %q, scope %q, prefix %q, key length %d; "+
			"want an oc_ key of 46 characters for %s, never used", k.ID, k.Owner, k.Name, k.Scope, k.Prefix, len(k.Key), owner)
	}
	oe.secret("API key", k.Key)
	oe.secret("API key secret part", k.Key[3:])
	return k
}

// keys fetches GET /api/keys as b and checks its display_tz.
func (e *mcpE2E) keys(b *stackBrowser) []keyRow {
	e.t.Helper()
	res, body := b.call(http.MethodGet, "/api/keys", nil)
	b.want("GET /api/keys", res, body, http.StatusOK, "")
	var out struct {
		Keys      []keyRow `json:"keys"`
		DisplayTZ string   `json:"display_tz"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		e.t.Fatalf("GET /api/keys: body %s: %v", body, err)
	}
	if out.DisplayTZ != e.cfg.DisplayTZ {
		e.t.Errorf("GET /api/keys: display_tz %q, want DISPLAY_TZ %q", out.DisplayTZ, e.cfg.DisplayTZ)
	}
	return out.Keys
}

// connections fetches GET /api/connections as b and checks that it
// returns the configured display_tz (ADR 0014 decision 9).
func (e *mcpE2E) connections(b *stackBrowser) []connectionRow {
	e.t.Helper()
	res, body := b.call(http.MethodGet, "/api/connections", nil)
	b.want("GET /api/connections", res, body, http.StatusOK, "")
	var out struct {
		Connections []connectionRow `json:"connections"`
		DisplayTZ   string          `json:"display_tz"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		e.t.Fatalf("GET /api/connections: body %s: %v", body, err)
	}
	if out.DisplayTZ != e.cfg.DisplayTZ {
		e.t.Errorf("GET /api/connections: display_tz %q, want DISPLAY_TZ %q", out.DisplayTZ, e.cfg.DisplayTZ)
	}
	return out.Connections
}

// oneKey returns the key with id among ks.
func oneKey(t *testing.T, ks []keyRow, id int64) keyRow {
	t.Helper()
	for _, k := range ks {
		if k.ID == id {
			return k
		}
	}
	t.Fatalf("key %d is not listed in %+v", id, ks)
	return keyRow{}
}

// oneConnection returns the connection with id among cs.
func oneConnection(t *testing.T, cs []connectionRow, id int64) connectionRow {
	t.Helper()
	for _, c := range cs {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("connection %d is not listed in %+v", id, cs)
	return connectionRow{}
}

// waitFor polls cond until it holds, failing after mcpWait.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	// Allowed poll: the stamp is written after the answer is flushed.
	deadline := time.Now().Add(mcpWait)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not seen after %s", what, mcpWait)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// connectOAuth registers a public client named app and runs an
// authorization of b's for it, then exchanges the code, and returns the
// tokens.
func connectOAuth(oe *oauthE2E, b *stackBrowser, app string) tokenAnswer {
	oe.t.Helper()
	reg := oe.register(`{"redirect_uris":["` + loopbackRegistered + `"],"client_name":"` + app + `",` +
		`"token_endpoint_auth_method":"none"}`)
	g := oe.authorize(b.browser, reg.ClientID, loopbackRegistered, app)
	res, body := oe.postForm("/oauth/token", with(exchangeForm(g), "client_id", reg.ClientID), "", "")
	return oe.wantTokens(app+" exchange", res, body)
}

// checkMCPHeaders fails unless h carries Cache-Control: no-store and no
// Access-Control-* header (ADR 0014 decision 2).
func checkMCPHeaders(t *testing.T, what string, h http.Header) {
	t.Helper()
	if got := h.Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control %q, want no-store", what, got)
	}
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "access-control-") {
			t.Errorf("%s: CORS header %s: %v", what, k, h[k])
		}
	}
}

// mcpExchange is one request body sent by the SDK client and the body of
// its answer.
type mcpExchange struct {
	req, res []byte
}

// mcpTransport adds fixed header lines to every request of the SDK
// client, checks the headers of every answer and records the bodies.
type mcpTransport struct {
	t      *testing.T
	base   http.RoundTripper
	header http.Header

	mu        sync.Mutex
	exchanges []mcpExchange
}

func (m *mcpTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range m.header {
		r.Header[k] = v
	}
	var reqBody []byte
	if r.Body != nil {
		b, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		reqBody = b
		r.Body = io.NopCloser(bytes.NewReader(b))
	}
	res, err := m.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	checkMCPHeaders(m.t, "SDK client "+r.Method+" /mcp", res.Header)
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil {
		return nil, err
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	m.mu.Lock()
	m.exchanges = append(m.exchanges, mcpExchange{req: reqBody, res: body})
	m.mu.Unlock()
	return res, nil
}

// answerTo returns the answer body to the first request of method.
func (m *mcpTransport) answerTo(method string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.exchanges {
		var req struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(x.req, &req) == nil && req.Method == method {
			return x.res, true
		}
	}
	return nil, false
}

// session connects an SDK client to base's /mcp with cred and the allowed
// Origin, on protocol (the SDK's latest when empty).
func (e *mcpE2E) session(base string, cred http.Header, protocol string) (*mcp.ClientSession, *mcpTransport) {
	e.t.Helper()
	header := cred.Clone()
	header.Set("Origin", oauthIssuer)
	return e.connect(base, header, protocol)
}

// connect connects an SDK client to base's /mcp that sends header with
// every request, on protocol (the SDK's latest when empty).
func (e *mcpE2E) connect(base string, header http.Header, protocol string) (*mcp.ClientSession, *mcpTransport) {
	e.t.Helper()
	tr := &mcpTransport{t: e.t, base: e.client.Transport, header: header}
	var opts *mcp.ClientSessionOptions
	if protocol != "" {
		opts = &mcp.ClientSessionOptions{ProtocolVersion: protocol}
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e-client", Version: "0"}, nil).Connect(e.t.Context(),
		&mcp.StreamableClientTransport{
			Endpoint:             base + "/mcp",
			HTTPClient:           &http.Client{Transport: tr, Timeout: rawWait},
			MaxRetries:           -1,
			DisableStandaloneSSE: true,
		}, opts)
	if err != nil {
		e.t.Fatalf("connect to %s/mcp: %v", base, err)
	}
	e.t.Cleanup(func() { _ = cs.Close() })
	return cs, tr
}

// checkHandshake checks the negotiated protocol and that the handshake's
// answer, initialize on the legacy protocol and server/discover on the
// default one, advertises only tools, with no listChanged and no logging
// (ADR 0014 decision 2).
func checkHandshake(t *testing.T, cs *mcp.ClientSession, tr *mcpTransport, protocol string) {
	t.Helper()
	wantVersion, method := listenProtocol, "server/discover"
	if protocol != "" {
		wantVersion, method = protocol, "initialize"
	}
	init := cs.InitializeResult()
	if init == nil || init.ProtocolVersion != wantVersion {
		t.Fatalf("handshake: result %+v, want protocol %s", init, wantVersion)
	}
	caps, err := json.Marshal(init.Capabilities)
	if err != nil {
		t.Fatal(err)
	}
	if string(caps) != `{"tools":{}}` {
		t.Errorf("handshake: capabilities %s, want only tools", caps)
	}
	if init.ServerInfo == nil || init.ServerInfo.Name != "ops-copilot" || init.ServerInfo.Version != version {
		t.Errorf("handshake: server info %+v, want ops-copilot %s", init.ServerInfo, version)
	}
	raw, ok := tr.answerTo(method)
	if !ok {
		t.Fatalf("handshake: no %s request was sent", method)
	}
	if bytes.Contains(raw, []byte("listChanged")) || bytes.Contains(raw, []byte(`"logging"`)) {
		t.Errorf("%s answer advertises listChanged or logging: %s", method, raw)
	}
}

// callTool calls tool with args and fails on a protocol error.
func callTool(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", tool, err)
	}
	return res
}

// toolText returns the text of res's one content block.
func toolText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("result has %d content blocks, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content is %T, want text", res.Content[0])
	}
	return tc.Text
}

// structured decodes the structured content of a successful res into v.
func structured(t *testing.T, tool string, res *mcp.CallToolResult, v any) {
	t.Helper()
	if res.IsError {
		t.Fatalf("%s: error result %q", tool, toolText(t, res))
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("%s: structured content: %v", tool, err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: structured content %s: %v", tool, raw, err)
	}
}

// useTools runs the document tools through cs: the tool list is exactly
// the two; a search for mcpMarker finds doc, whose hit opens in one get_doc
// call at the hit; the document read from its start part by part is the
// whole of text; and an unknown tool is a JSON-RPC error.
func useTools(t *testing.T, cs *mcp.ClientSession, doc int64, text string) {
	t.Helper()
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"get_doc", "search_docs"}) {
		t.Errorf("tools = %v, want exactly get_doc and search_docs", names)
	}

	var found mcpsdk.SearchOut
	structured(t, "search_docs", callTool(t, cs, "search_docs", map[string]any{"query": mcpMarker}), &found)
	var hit *mcpsdk.HitOut
	for i := range found.Hits {
		if found.Hits[i].Doc == doc {
			hit = &found.Hits[i]
		}
	}
	if hit == nil {
		t.Fatalf("search_docs %s: hits %+v, want one on doc %d", mcpMarker, found.Hits, doc)
	}
	if hit.Page != 1 || hit.Offset <= 0 || hit.Offset >= len(text) {
		t.Fatalf("search_docs: hit at page %d offset %d, want page 1 inside the %d bytes of text", hit.Page, hit.Offset, len(text))
	}
	var at mcpsdk.DocOut
	structured(t, "get_doc at the hit",
		callTool(t, cs, "get_doc", map[string]any{"doc": doc, "page": hit.Page, "offset": hit.Offset}), &at)
	if at.Doc != doc || !strings.HasPrefix(text[hit.Offset:], at.Text) || !strings.Contains(at.Text, mcpMarker) {
		t.Errorf("get_doc at the hit: doc %d, %d bytes; want the text from offset %d holding %s",
			at.Doc, len(at.Text), hit.Offset, mcpMarker)
	}

	var whole strings.Builder
	args := map[string]any{"doc": doc}
	parts := 0
	for {
		parts++
		if parts > 20 {
			t.Fatalf("get_doc: still not at the end after %d parts", parts)
		}
		var part mcpsdk.DocOut
		structured(t, "get_doc", callTool(t, cs, "get_doc", args), &part)
		whole.WriteString(part.Text)
		if part.Next == nil {
			break
		}
		args = map[string]any{"doc": doc, "page": part.Next.Page, "offset": part.Next.Offset}
	}
	if parts < 2 || whole.String() != text {
		t.Errorf("get_doc from the start: %d parts, %d bytes; want at least 2 parts that join to the %d bytes of text",
			parts, whole.Len(), len(text))
	}

	_, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "delete_doc", Arguments: map[string]any{}})
	var wire *jsonrpc.Error
	if !errors.As(err, &wire) {
		t.Errorf("unknown tool: error %v, want a JSON-RPC error", err)
	}
}

// mcpRaw sends method /mcp to base with body and the headers of an MCP
// client plus header, checks the no-store and CORS rule on the answer and
// returns it.
func (e *mcpE2E) mcpRaw(what, base, method string, header http.Header, body string) rawAnswer {
	e.t.Helper()
	req, err := http.NewRequestWithContext(e.t.Context(), method, base+"/mcp", strings.NewReader(body))
	if err != nil {
		e.t.Fatalf("%s: %v", what, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range header {
		req.Header[k] = v
	}
	res, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("%s: %v", what, err)
	}
	defer func() { _ = res.Body.Close() }()
	resBody, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatalf("%s: read body: %v", what, err)
	}
	checkMCPHeaders(e.t, what, res.Header)
	return rawAnswer{status: res.StatusCode, header: res.Header, body: resBody, closing: res.Close}
}

// wantStatus fails unless a answered status and, when code is set, that
// error code in the envelope.
func wantStatus(t *testing.T, what string, a rawAnswer, status int, code string) {
	t.Helper()
	if a.status != status {
		t.Errorf("%s: status %d, body %s; want %d", what, a.status, a.body, status)
		return
	}
	if code != "" {
		if got := errorCode(t, a.body); got != code {
			t.Errorf("%s: error code %q, want %s", what, got, code)
		}
	}
}

// bearer and apiKey are the two ways to send a credential (ADR 0014
// decision 4).
func bearer(v string) http.Header { return http.Header{"Authorization": {"Bearer " + v}} }

func apiKey(v string) http.Header { return http.Header{"X-Api-Key": {v}} }

// listen sends the raw subscriptions/listen POST of the stateless protocol
// with cred and checks that it answers an event stream with the
// acknowledgment and the result, and that the body ends within 1 s: no
// stream stays open on /mcp (ADR 0014 decision 2, Review Focus 1).
func (e *mcpE2E) listen(cred http.Header) {
	e.t.Helper()
	t := e.t
	body := `{"jsonrpc":"2.0","id":7,"method":"subscriptions/listen","params":{` +
		`"_meta":{"io.modelcontextprotocol/protocolVersion":"` + listenProtocol + `",` +
		`"io.modelcontextprotocol/clientCapabilities":{}},` +
		`"notifications":{"toolsListChanged":true}}}`
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", listenProtocol)
	req.Header.Set("Mcp-Method", "subscriptions/listen")
	for k, v := range cred {
		req.Header[k] = v
	}
	res, err := e.client.Do(req)
	if err != nil {
		t.Fatalf("subscriptions/listen: %v", err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("subscriptions/listen: the body did not end within 1 s: %v", err)
	}
	checkMCPHeaders(t, "subscriptions/listen", res.Header)
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("subscriptions/listen: status %d, Content-Type %q, body %s; want 200 and an event stream",
			res.StatusCode, res.Header.Get("Content-Type"), raw)
	}
	var acked, result bool
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(data)), &msg); err != nil {
			t.Fatalf("subscriptions/listen: event %q: %v", data, err)
		}
		switch {
		case msg.Method == "notifications/subscriptions/acknowledged":
			acked = !result
		case string(msg.ID) == "7" && msg.Result != nil:
			result = true
		}
	}
	if !acked || !result {
		t.Errorf("subscriptions/listen: body %s; want the acknowledgment, then the result", raw)
	}
}

// runbook is a Markdown runbook of about 40 KB in 40 sections; section 31
// holds mcpMarker.
func runbook() []byte {
	var b strings.Builder
	b.WriteString("# Worker runbook\n\n")
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&b, "## Step %d\n\n", i)
		for j := 1; j <= 12; j++ {
			fmt.Fprintf(&b, "Line %d.%d: check the queue depth, restart the worker and read the dashboard again.\n", i, j)
		}
		if i == 31 {
			fmt.Fprintf(&b, "The %s procedure applies to this step only.\n", mcpMarker)
		}
		b.WriteString("\n")
	}
	return []byte(b.String())
}

// TestMCPEndToEnd runs /mcp on the whole stack with the SDK client, once on
// the SDK's default protocol and once on 2025-06-18 (ADR 0014): an OAuth
// token and an API key from POST /api/keys, sent as Bearer and as
// x-api-key, use both tools; last use lands on the right row; /api never
// accepts a key; a member never sees or revokes another person's key or
// connection; no stream stays open; every refusal is the same 401 until the
// limit, then 429; and no token, key or tool argument reaches the log.
func TestMCPEndToEnd(t *testing.T) {
	for _, tc := range []struct{ name, protocol string }{
		{"default protocol", ""},
		{"protocol " + legacyProtocol, legacyProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) { runMCPEndToEnd(t, tc.protocol) })
	}
}

func runMCPEndToEnd(t *testing.T, protocol string) {
	e := startMCPE2E(t)
	person := e.signedIn(auth.Identity{
		Email: e2eDomainPerson, EmailVerified: true, HostedDomain: e2eDomain, Name: "Domain Person",
	})
	oe := &oauthE2E{t: t, b: person.browser, idp: e.idp, svc: e.oauth, logs: e.logs, secrets: map[string]string{}}

	// The library: one runbook, indexed through the real child.
	lib := &docsE2E{browser: person.browser, csrf: person.csrf, jobLogs: e.logs}
	doc := lib.upload("runbook.md", runbook())
	if got := lib.settled(doc.ID); got.State != "indexed" {
		t.Fatalf("runbook.md settled as %+v, want indexed", got)
	}
	text := lib.text(doc.ID)

	// The person's credentials: an OAuth connection and an API key, both
	// unused so far; both lists carry DISPLAY_TZ.
	tok := connectOAuth(oe, person, "Example CLI")
	key := createKey(oe, person, e2eDomainPerson, "Laptop", 30)
	conns := e.connections(person)
	if len(conns) != 1 || conns[0].App != "Example CLI" || conns[0].Email != e2eDomainPerson || conns[0].LastUsedAt != nil {
		t.Fatalf("GET /api/connections = %+v, want the person's one unused connection", conns)
	}
	conn := conns[0]
	if k := oneKey(t, e.keys(person), key.ID); k.LastUsedAt != nil {
		t.Fatalf("new key last used at %v, want never", *k.LastUsedAt)
	}

	// The token: last use lands on the connection only.
	cs, tr := e.session(e.url, bearer(tok.AccessToken), protocol)
	checkHandshake(t, cs, tr, protocol)
	useTools(t, cs, doc.ID, text)
	var connUsed string
	waitFor(t, "the connection's last use", func() bool {
		c := oneConnection(t, e.connections(person), conn.ID)
		if c.LastUsedAt != nil {
			connUsed = *c.LastUsedAt
		}
		return c.LastUsedAt != nil
	})
	if k := oneKey(t, e.keys(person), key.ID); k.LastUsedAt != nil {
		t.Errorf("a call with the token stamped the key: last used %s", *k.LastUsedAt)
	}

	// The key, both ways, two minutes later so that a stamp on the
	// connection would show: last use lands on the key only.
	e.clk.advance(2 * time.Minute)
	for _, cred := range []http.Header{bearer(key.Key), apiKey(key.Key)} {
		cs, tr := e.session(e.url, cred, protocol)
		checkHandshake(t, cs, tr, protocol)
		useTools(t, cs, doc.ID, text)
	}
	waitFor(t, "the key's last use", func() bool {
		return oneKey(t, e.keys(person), key.ID).LastUsedAt != nil
	})
	if c := oneConnection(t, e.connections(person), conn.ID); c.LastUsedAt == nil || *c.LastUsedAt != connUsed {
		t.Errorf("calls with the key changed the connection's last use from %s to %v", connUsed, c.LastUsedAt)
	}

	// No stream stays open.
	e.listen(bearer(tok.AccessToken))

	// Refusals with a valid credential: another Origin, GET, a batch and a
	// body over 64 KiB.
	wantStatus(t, "another Origin", e.mcpRaw("another Origin", e.url, http.MethodPost,
		http.Header{"Authorization": {"Bearer " + tok.AccessToken}, "Origin": {"https://other.example.test"}},
		toolsListBody), http.StatusForbidden, "forbidden")
	wantStatus(t, "GET /mcp", e.mcpRaw("GET /mcp", e.url, http.MethodGet, bearer(tok.AccessToken), ""),
		http.StatusMethodNotAllowed, "")
	wantStatus(t, "batch", e.mcpRaw("batch", e.url, http.MethodPost, apiKey(key.Key), "["+toolsListBody+"]"),
		http.StatusBadRequest, "bad_request")
	big := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"pad":"` + strings.Repeat("a", 64<<10) + `"}}`
	wantStatus(t, "64 KiB+ body", e.mcpRaw("64 KiB+ body", e.url, http.MethodPost, bearer(tok.AccessToken), big),
		http.StatusRequestEntityTooLarge, "")

	// /api never accepts a key, in either header, without a session.
	for _, route := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/me", ""},
		{http.MethodGet, "/api/documents", ""},
		{http.MethodGet, "/api/keys", ""},
		{http.MethodPost, "/api/keys", `{"name":"via key","expires_in_days":1}`},
	} {
		for _, cred := range []http.Header{bearer(key.Key), apiKey(key.Key)} {
			req, err := http.NewRequestWithContext(t.Context(), route.method, e.url+route.path, strings.NewReader(route.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			for k, v := range cred {
				req.Header[k] = v
			}
			res, err := e.client.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", route.method, route.path, err)
			}
			body, err := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			what := fmt.Sprintf("%s %s with the key in %v", route.method, route.path, headerNames(cred))
			wantStatus(t, what, rawAnswer{status: res.StatusCode, header: res.Header, body: body}, http.StatusUnauthorized,
				"unauthenticated")
		}
	}

	// Two people: the member sees only their own key and no connection,
	// and revoking the person's key or connection answers exactly the 404
	// of an unknown id.
	member := e.signedIn(auth.Identity{Email: e2eMember, EmailVerified: true, Name: "Member Example"})
	memberKey := createKey(oe, member, e2eMember, "Member key", 30)
	if ks := e.keys(member); len(ks) != 1 || ks[0].ID != memberKey.ID {
		t.Errorf("member's GET /api/keys = %+v, want only their own key", ks)
	}
	if cs := e.connections(member); len(cs) != 0 {
		t.Errorf("member's GET /api/connections = %+v, want none", cs)
	}
	for _, kind := range []struct{ path string }{{"/api/keys/%d/revoke"}, {"/api/connections/%d/revoke"}} {
		other := key.ID
		if strings.Contains(kind.path, "connections") {
			other = conn.ID
		}
		res, body := member.call(http.MethodPost, fmt.Sprintf(kind.path, other), nil)
		theirs := rawAnswer{status: res.StatusCode, header: res.Header, body: body, closing: res.Close}
		res, body = member.call(http.MethodPost, fmt.Sprintf(kind.path, 999_999), nil)
		unknown := rawAnswer{status: res.StatusCode, header: res.Header, body: body, closing: res.Close}
		wantStatus(t, "member revokes another's: "+kind.path, theirs, http.StatusNotFound, "not_found")
		if theirs.shape() != unknown.shape() {
			t.Errorf("%s: another person's id answers\n%s\nand an unknown id\n%s", kind.path, theirs.shape(), unknown.shape())
		}
	}
	wantStatus(t, "the person's key after the member's revoke", e.mcpRaw("key after the member's revoke", e.url,
		http.MethodPost, apiKey(key.Key), toolsListBody), http.StatusOK, "")
	wantStatus(t, "the person's token after the member's revoke", e.mcpRaw("token after the member's revoke", e.url,
		http.MethodPost, bearer(tok.AccessToken), toolsListBody), http.StatusOK, "")

	// A store fault answers "internal error" and a call past its budget
	// "busy"; neither log line holds the query.
	deallowed := e.cfg
	deallowed.AllowedDomains = nil
	faulty := e.otherHandler(deallowed, e.closedLibrary(), 0)
	cs, _ = e.session(faulty, apiKey(memberKey.Key), protocol)
	if res := callTool(t, cs, "search_docs", map[string]any{"query": mcpFaultMarker}); !res.IsError ||
		toolText(t, res) != "internal error" {
		t.Errorf("search_docs on a closed store: %+v, want the internal error result", res)
	}
	slow := e.otherHandler(e.cfg, e.docs, time.Nanosecond)
	cs, _ = e.session(slow, apiKey(memberKey.Key), protocol)
	if res := callTool(t, cs, "search_docs", map[string]any{"query": mcpFaultMarker}); !res.IsError ||
		toolText(t, res) != "The server is busy; try again" {
		t.Errorf("search_docs past its budget: %+v, want the busy result", res)
	}

	// Every refusal answers the same 401.
	var refusals []struct {
		what string
		a    rawAnswer
	}
	refused := func(what, base string, cred http.Header) {
		t.Helper()
		refusals = append(refusals, struct {
			what string
			a    rawAnswer
		}{what, e.mcpRaw(what, base, http.MethodPost, cred, toolsListBody)})
	}
	refused("no credential", e.url, nil)
	refused("wrong shape", e.url, bearer("not-a-token"))
	unknownToken, unknownKey := newVerifier(t), "oc_"+newVerifier(t)
	refused("unknown token", e.url, bearer(unknownToken))
	refused("unknown key", e.url, apiKey(unknownKey))
	// The person is no longer admitted on a handler whose ALLOWED_DOMAINS
	// drops their domain.
	refused("de-allowlisted token", faulty, bearer(tok.AccessToken))
	refused("de-allowlisted key as Bearer", faulty, bearer(key.Key))
	refused("de-allowlisted key as x-api-key", faulty, apiKey(key.Key))

	// Credentials that expire: a one-day key and a second connection.
	shortKey := createKey(oe, person, e2eDomainPerson, "One day", 1)
	shortTok := connectOAuth(oe, person, "Example Agent")
	wantStatus(t, "one-day key", e.mcpRaw("one-day key", e.url, http.MethodPost, apiKey(shortKey.Key), toolsListBody),
		http.StatusOK, "")
	wantStatus(t, "second token", e.mcpRaw("second token", e.url, http.MethodPost, bearer(shortTok.AccessToken),
		toolsListBody), http.StatusOK, "")

	// Revocation through the API ends the credential at the next call.
	res, body := person.call(http.MethodPost, fmt.Sprintf("/api/keys/%d/revoke", key.ID), nil)
	person.want("revoke the key", res, body, http.StatusNoContent, "")
	refused("revoked key as Bearer", e.url, bearer(key.Key))
	refused("revoked key as x-api-key", e.url, apiKey(key.Key))
	res, body = person.call(http.MethodPost, fmt.Sprintf("/api/connections/%d/revoke", conn.ID), nil)
	person.want("revoke the connection", res, body, http.StatusNoContent, "")
	refused("revoked connection's token", e.url, bearer(tok.AccessToken))

	e.clk.advance(24*time.Hour + time.Minute)
	refused("expired key", e.url, apiKey(shortKey.Key))
	refused("expired token", e.url, bearer(shortTok.AccessToken))

	ref := refusals[0].a
	if ref.status != http.StatusUnauthorized || ref.header.Get("WWW-Authenticate") != mcpChallenge ||
		errorCode(t, ref.body) != "unauthenticated" {
		t.Errorf("no credential: status %d, WWW-Authenticate %q, body %s; want 401 with %s",
			ref.status, ref.header.Get("WWW-Authenticate"), ref.body, mcpChallenge)
	}
	for _, r := range refusals[1:] {
		if got, want := r.a.shape(), ref.shape(); got != want {
			t.Errorf("%s: answer\n%s\nwant the same 401 as no credential\n%s", r.what, got, want)
		}
	}

	// Last: past 60 counted refusals in a minute from one address, 429
	// without WWW-Authenticate; /oauth/token has its own limiter.
	e.clk.advance(2 * time.Minute)
	for i := 1; i <= 60; i++ { // ADR 0014 decision 4: 60 per minute
		a := e.mcpRaw("counted refusal", e.url, http.MethodPost, bearer(unknownToken), toolsListBody)
		if a.status != http.StatusUnauthorized {
			t.Fatalf("counted refusal %d: status %d, want 401", i, a.status)
		}
	}
	limited := e.mcpRaw("refusal past the limit", e.url, http.MethodPost, bearer(unknownToken), toolsListBody)
	wantStatus(t, "refusal past the limit", limited, http.StatusTooManyRequests, "too_many_requests")
	if limited.header.Get("Retry-After") != "60" || limited.header.Get("WWW-Authenticate") != "" {
		t.Errorf("429: Retry-After %q, WWW-Authenticate %q; want 60 and none",
			limited.header.Get("Retry-After"), limited.header.Get("WWW-Authenticate"))
	}
	res, body = oe.postForm("/oauth/token", with(refreshForm(unknownToken), "client_id", "unknown-client"), "", "")
	if res.StatusCode == http.StatusTooManyRequests {
		t.Errorf("POST /oauth/token after the /mcp limit: 429 %s, want its own limiter", body)
	}
	// The window is one minute: 30 s later the address is still limited,
	// 61 s after the first counted refusal it is counted afresh.
	e.clk.advance(30 * time.Second)
	wantStatus(t, "refusal 30 s later", e.mcpRaw("refusal 30 s later", e.url, http.MethodPost,
		bearer(unknownToken), toolsListBody), http.StatusTooManyRequests, "too_many_requests")
	e.clk.advance(31 * time.Second)
	wantStatus(t, "refusal 61 s later", e.mcpRaw("refusal 61 s later", e.url, http.MethodPost,
		bearer(unknownToken), toolsListBody), http.StatusUnauthorized, "unauthenticated")

	// Behind a proxy, refusals count per TRUSTED_IP_HEADER address (ADR
	// 0002 §7, ADR 0014 decision 4): one address past the limit leaves
	// another address on the same connection unlimited.
	proxied := e.cfg
	proxied.TrustedIPHeader = "X-Real-Ip"
	behindProxy := e.otherHandler(proxied, e.docs, 0)
	from := func(addr string) http.Header {
		return http.Header{"X-Api-Key": {unknownKey}, "X-Real-Ip": {addr}}
	}
	for i := 1; i <= 60; i++ {
		a := e.mcpRaw("counted refusal behind the proxy", behindProxy, http.MethodPost, from("198.51.100.1"), toolsListBody)
		if a.status != http.StatusUnauthorized {
			t.Fatalf("counted refusal %d from 198.51.100.1: status %d, want 401", i, a.status)
		}
	}
	wantStatus(t, "61st refusal from 198.51.100.1", e.mcpRaw("61st refusal from 198.51.100.1", behindProxy,
		http.MethodPost, from("198.51.100.1"), toolsListBody), http.StatusTooManyRequests, "too_many_requests")
	wantStatus(t, "first refusal from 198.51.100.2", e.mcpRaw("first refusal from 198.51.100.2", behindProxy,
		http.MethodPost, from("198.51.100.2"), toolsListBody), http.StatusUnauthorized, "unauthenticated")

	// The whole run's log holds no token, key or secret part, and the
	// fault and busy lines hold no tool argument.
	logs := e.stopAndLogs()
	for _, secret := range []struct{ label, v string }{
		{"access token", tok.AccessToken},
		{"refresh token", tok.RefreshToken},
		{"second access token", shortTok.AccessToken},
		{"second refresh token", shortTok.RefreshToken},
		{"API key", key.Key},
		{"API key secret part", key.Key[3:]},
		{"one-day key", shortKey.Key},
		{"member's key", memberKey.Key},
	} {
		assertNoToken(t, logs, secret.label, secret.v)
	}
	assertLogOmits(t, logs, oe.secrets)
	if strings.Contains(logs, mcpFaultMarker) {
		t.Errorf("the log holds a tool argument (%s): %s", mcpFaultMarker, logs)
	}
	wantLine := func(msg, level string) {
		t.Helper()
		for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
			var rec map[string]any
			if json.Unmarshal([]byte(line), &rec) == nil && rec["msg"] == msg && rec["level"] == level &&
				rec["tool"] == "search_docs" {
				return
			}
		}
		t.Errorf("the log has no %s line %q for search_docs", level, msg)
	}
	wantLine("mcp: tool failed", "ERROR")
	wantLine("mcp: tool call busy", "WARN")
}

// headerNames names the header lines of h, for test messages.
func headerNames(h http.Header) string {
	var names []string
	for k := range h {
		names = append(names, k)
	}
	return strings.Join(names, ",")
}

// TestRunServesMCP checks that run mounts /mcp, which needs the document
// library, the OAuth server and the API key service: a request without a
// credential answers the 401 of ADR 0014 decision 4, not the router's 404.
func TestRunServesMCP(t *testing.T) {
	keepDefaultLogger(t)
	addr := freeAddr(t)
	env := envOf(map[string]string{
		"PUBLIC_URL":           oauthIssuer,
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       e2eAdmin,
		"LISTEN_ADDR":          addr,
		"DATA_DIR":             t.TempDir(),
	})
	var status int
	var challenge, cacheControl string
	code, _, stderr := serveUntilHealthyThen(t, env, func(c *http.Client) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+addr+"/mcp",
			strings.NewReader(toolsListBody))
		if err != nil {
			t.Errorf("POST /mcp: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		res, err := c.Do(req)
		if err != nil {
			t.Errorf("POST /mcp: %v", err)
			return
		}
		_ = res.Body.Close()
		status, challenge, cacheControl = res.StatusCode, res.Header.Get("WWW-Authenticate"), res.Header.Get("Cache-Control")
	})
	if code != 0 {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}
	if status != http.StatusUnauthorized || challenge != mcpChallenge || cacheControl != "no-store" {
		t.Errorf("POST /mcp without a credential: status %d, WWW-Authenticate %q, Cache-Control %q; want 401, %s and no-store",
			status, challenge, cacheControl, mcpChallenge)
	}
}
