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
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	monsqlite "github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// The values of the stack end-to-end tests (projects and webhooks). Only
// synthetic hosts and emails on example.test appear here.
const (
	stackOrigin = "https://ops.example.test"
	stackAdmin  = "lead@example.test"
	stackMember = "dev@example.test"
	// stackMailDomain is in ALLOWED_DOMAINS, so its people may receive
	// reports (ADR 0012 §3) without being listed in ALLOWED_EMAILS.
	stackMailDomain = "reports.example.test"
	// stackUnknownToken is a well-formed token that no source has.
	stackUnknownToken = "EXAMPLEexampleEXAMPLEexampleEXAMPLE01234560"
	// stackHexToken is a well-formed token that no source has, whose first
	// characters are hex digits: after net/http's one decode, a "%25" before
	// it leaves a stray '%' that a later decode would read as an escape
	// eating part of it (ADR 0013 §8).
	stackHexToken = "ab12cd34EXAMPLEhexLEADINGwebhookTOKEN000000" //nolint:gosec // G101: synthetic test value, not a credential
	// stackAlertBody is a synthetic alert payload both parsers accept: the
	// New Relic members at the top level and the Azure common alert schema
	// beside them, so one body serves both hook routes (ADR 0015 §4–§6).
	stackAlertBody = `{"id":"e2e-incident-0001","priority":"HIGH","state":"ACTIVATED",` +
		`"title":"Synthetic e2e alert","schemaId":"azureMonitorCommonAlertSchema",` +
		`"data":{"essentials":{"alertId":"e2e-alert-0001","severity":"Sev2",` +
		`"monitorCondition":"Fired","alertRule":"Synthetic e2e alert"}}}`
)

// stackConfig is the configuration of the stack end-to-end tests, with
// dir as DATA_DIR.
func stackConfig(dir string) config.Config {
	return config.Config{
		PublicURL:             stackOrigin,
		GoogleClientID:        "client.apps.example",
		GoogleClientSecret:    config.NewSecret("example-client-secret-value"),
		AllowedEmails:         []string{stackMember, stackAdmin},
		AllowedDomains:        []string{stackMailDomain},
		AdminEmails:           []string{stackAdmin},
		DataDir:               dir,
		DisplayTZ:             "Asia/Ho_Chi_Minh",
		DocumentMaxFileBytes:  1 << 20,
		DocumentMaxTotalBytes: 10 << 20,
		StackMaxFileBytes:     1 << 20,
	}
}

// stackE2E is the whole server as run builds it, with the fake Google
// provider in place of Google: the store, the scheduler with its kinds,
// the document library, the webhook tokens loaded before the listener,
// the projects, and httpserver.Server on a real loopback listener, beside
// the scheduler (runTogether). Every one of them logs into logs, from the
// moment the store opens until stop returns, so the buffer holds every
// line the process would write, net/http's error log included.
type stackE2E struct {
	t      *testing.T
	addr   string
	idp    *fakeIDP
	client *http.Client
	logs   *lockedBuffer

	cancel   context.CancelFunc
	done     chan error
	stopOnce sync.Once
}

// startStackE2E starts the stack; it stops at the end of the test, before
// the store closes.
func startStackE2E(t *testing.T) *stackE2E {
	t.Helper()
	dir := t.TempDir()
	cfg := stackConfig(dir)
	logs := &lockedBuffer{}
	logger := logging.New(logs, slog.LevelDebug)
	ctx := context.Background()
	clk := clock.System{}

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
	projSvc := newProjectsService(cfg, db, clk)
	stackSvc := newStacksService(cfg, db, clk, logger, projSvc)
	hooks, err := monitoringDeps(ctx, cfg, db, clk, logger, projSvc, nil)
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
		Stopping:   stopping,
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
		done <- runTogether(runCtx, serve, sched.Run)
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
	return s
}

// stop shuts the server and the scheduler down and waits for both. It is
// safe to call more than once.
func (s *stackE2E) stop() {
	s.stopOnce.Do(func() {
		s.cancel()
		select {
		case err := <-s.done:
			if err != nil {
				s.t.Errorf("server and scheduler: %v", err)
			}
		case <-time.After(rawWait):
			s.t.Error("server and scheduler did not stop")
		}
	})
}

// stopAndLogs stops the stack and returns everything it logged.
func (s *stackE2E) stopAndLogs() string {
	s.stop()
	return s.logs.String()
}

// stackBrowser is a browser signed in to the stack, with its CSRF token.
type stackBrowser struct {
	*browser
	csrf string
}

// signedIn returns a new browser signed in as email through the fake
// provider.
func (s *stackE2E) signedIn(email string) *stackBrowser {
	s.t.Helper()
	b := &browser{
		t: s.t,
		// The browser reads only the URL of its server.
		srv:     &httptest.Server{URL: "http://" + s.addr},
		client:  s.client,
		cookies: map[string]string{},
	}
	s.idp.signInAs(auth.Identity{Email: email, EmailVerified: true, Name: "Example Person"})
	b.signIn("/")
	return &stackBrowser{browser: b, csrf: b.me().CSRFToken}
}

// call sends method path with v as its JSON body (none when v is nil) and
// the CSRF token, and returns the response and its body.
func (b *stackBrowser) call(method, path string, v any) (*http.Response, []byte) {
	b.t.Helper()
	header := http.Header{"X-Csrf-Token": {b.csrf}}
	var body io.Reader
	if v != nil {
		raw, err := json.Marshal(v)
		if err != nil {
			b.t.Fatalf("%s %s: marshal: %v", method, path, err)
		}
		body = bytes.NewReader(raw)
		header.Set("Content-Type", "application/json")
	}
	return b.doBody(method, path, header, body)
}

// want fails unless res answered status and, when code is not empty, that
// error code.
func (b *stackBrowser) want(what string, res *http.Response, body []byte, status int, code string) {
	b.t.Helper()
	if res.StatusCode != status {
		b.t.Fatalf("%s: status %d, body %s; want %d", what, res.StatusCode, body, status)
	}
	if code != "" {
		if got := errorCode(b.t, body); got != code {
			b.t.Fatalf("%s: error code %q, body %s; want %s", what, got, body, code)
		}
	}
}

// webhookURL creates or rotates source's URL with seenLast4 and returns
// the URL and its token, failing unless it answers 200.
func (b *stackBrowser) webhookURL(source, seenLast4 string) (string, string) {
	b.t.Helper()
	path := "/api/webhooks/" + source
	res, body := b.call(http.MethodPost, path, map[string]string{"last4": seenLast4})
	b.want("POST "+path, res, body, http.StatusOK, "")
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		b.t.Fatalf("POST %s: body %s: %v", path, body, err)
	}
	prefix := stackOrigin + "/hooks/" + source + "/"
	tok, ok := strings.CutPrefix(out.URL, prefix)
	if !ok || !auth.ValidToken(tok) || len(tok) != 43 {
		b.t.Fatalf("POST %s: url %q, want %s followed by a 43-character token", path, out.URL, prefix)
	}
	return out.URL, tok
}

// webhookStatus is one source of GET /api/webhooks.
type webhookStatus struct {
	Source         string  `json:"source"`
	State          string  `json:"state"`
	PathHint       *string `json:"path_hint"`
	LastAcceptedAt *string `json:"last_accepted_at"`
}

// webhooks fetches GET /api/webhooks as b, failing unless it answers 200,
// and returns the sources by name.
func (b *stackBrowser) webhooks() map[string]webhookStatus {
	b.t.Helper()
	res, body := b.call(http.MethodGet, "/api/webhooks", nil)
	b.want("GET /api/webhooks", res, body, http.StatusOK, "")
	var out struct {
		Webhooks []webhookStatus `json:"webhooks"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		b.t.Fatalf("GET /api/webhooks: body %s: %v", body, err)
	}
	m := map[string]webhookStatus{}
	for _, w := range out.Webhooks {
		m[w.Source] = w
	}
	return m
}

// rawAnswer is one answer read by rawRequest.
type rawAnswer struct {
	status int
	header http.Header
	body   []byte
	// closing reports that the server announced it closes the connection.
	closing bool
}

// shape is everything of a that must be identical between two refusals:
// the status, the body and every header but the date and the request id.
func (a rawAnswer) shape() string {
	keys := slices.Sorted(maps.Keys(a.header))
	var b strings.Builder
	fmt.Fprintf(&b, "%d close=%v\n", a.status, a.closing)
	for _, k := range keys {
		if k == "Date" || k == "X-Request-Id" {
			continue
		}
		fmt.Fprintf(&b, "%s: %s\n", k, strings.Join(a.header[k], ", "))
	}
	b.Write(a.body)
	return b.String()
}

// rawRequest sends method target exactly as written, on a connection of its
// own, with stackAlertBody when method is POST or PUT, and returns the
// answer. target is not parsed or escaped by any client.
func rawRequest(t *testing.T, addr, method, target string) rawAnswer {
	t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(rawWait)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	body := ""
	if method == http.MethodPost || method == http.MethodPut {
		body = stackAlertBody
	}
	req := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: ops.example.test\r\nContent-Type: application/json\r\n"+
		"Content-Length: %d\r\n\r\n%s", method, target, len(body), body)
	if _, err := io.WriteString(conn, req); err != nil {
		t.Fatalf("%s %s: write: %v", method, target, err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("%s %s: read answer: %v", method, target, err)
	}
	defer func() { _ = res.Body.Close() }()
	resBody, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("%s %s: read body: %v", method, target, err)
	}
	return rawAnswer{status: res.StatusCode, header: res.Header, body: resBody, closing: res.Close}
}

// wantAccepted fails unless a is the answer of an authenticated hook
// request whose alert was ingested: 202 with an empty body and
// Cache-Control: no-store (ADR 0015 §11).
func wantAccepted(t *testing.T, what string, a rawAnswer) {
	t.Helper()
	if a.status != http.StatusAccepted || len(a.body) != 0 || a.header.Get("Cache-Control") != "no-store" {
		t.Errorf("%s: status %d, Cache-Control %q, body %q; want an empty 202 with no-store",
			what, a.status, a.header.Get("Cache-Control"), a.body)
	}
}

// wantHookNotFound fails unless a is identical to ref, the hook 404.
func wantHookNotFound(t *testing.T, what string, a, ref rawAnswer) {
	t.Helper()
	if got, want := a.shape(), ref.shape(); got != want {
		t.Errorf("%s: answer\n%s\nwant the hook 404\n%s", what, got, want)
	}
}

// tokenWindow is the length of the token pieces that must never appear in
// the logs: a token logged partly escaped still leaves such a piece.
const tokenWindow = 12

// assertNoToken fails if logs hold tok, or any tokenWindow characters of
// it, in any ASCII case.
func assertNoToken(t *testing.T, logs, label, tok string) {
	t.Helper()
	for line := range strings.SplitSeq(logs, "\n") {
		lower := strings.ToLower(line)
		for i := 0; i+tokenWindow <= len(tok); i++ {
			if piece := strings.ToLower(tok[i : i+tokenWindow]); strings.Contains(lower, piece) {
				t.Errorf("the logs hold part of the %s (%q at offset %d) in: %s", label, piece, i, line)
				break
			}
		}
	}
}

// hookAnswer is what the server answers to one of hookPaths.
type hookAnswer int

// The answers to hookPaths.
const (
	// answerHook404 is the router's hook 404, whatever the method.
	answerHook404 hookAnswer = iota
	// answerToken is the 202 for a POST when the token is its source's
	// current one, and the hook 404 otherwise.
	answerToken
	// answerUI is the SPA: 405 for a POST, the page for a GET. The path
	// is not /hooks after net/http's one decode, so no hook route or the
	// hooks gate sees it; only the access log and the process logger do.
	answerUI
	// answerAPI is the /api guard's 401 for a request without a session.
	answerAPI
)

// hookPath is a request target that carries a token, and what the server
// answers to it.
type hookPath struct {
	target string
	answer hookAnswer
}

// hookPaths returns the request targets that carry tok for source in a
// form some layer could log: escaped, cased, encoded two or three times,
// with an escaped whitespace, quote, '?' or '#' before the token, or
// otherwise malformed. None may reach a log line unredacted (ADR 0012 §9).
func hookPaths(source, tok string) []hookPath {
	paths := []hookPath{
		{"/HOOKS/" + source + "/" + tok, answerUI},
		{"/Hooks/" + source + "/" + tok, answerUI},
		{"/%68ooks/" + source + "/" + tok, answerHook404},
		{"/%2568ooks/" + source + "/" + tok, answerUI},
		{"/%252568ooks/" + source + "/" + tok, answerUI},
		{"/hooks%2F" + source + "%2F" + tok, answerHook404},
		{"/hooks%252F" + source + "%252F" + tok, answerUI},
		// Percent-encoded unreserved characters are equivalent to the
		// characters themselves (RFC 3986 §6.2.2.2): this is the URL of the
		// token, so it is accepted like it.
		{"/hooks/" + source + "/" + fmt.Sprintf("%%%02X", tok[0]) + tok[1:], answerToken},
		{"/hooks/" + source + "/" + tok + "/", answerHook404},
		{"/hooks/" + source + "/" + tok + "/x", answerHook404},
		{"/hooks//" + source + "/" + tok, answerHook404},
		{"/hooks/./" + source + "/" + tok, answerHook404},
		{"/hooks/x/../" + source + "/" + tok, answerHook404},
		{"/hooks/" + source + "/%2e%2e/" + source + "/" + tok, answerHook404},
		{"/api/hooks/" + source + "/" + tok, answerAPI},
		{"/x/hooks/" + source + "/" + tok, answerUI},
		{"/hooks/" + source + "/" + tok + "?q=" + tok, answerToken},
		{"/hooks/" + source + "/" + tok + "%20", answerHook404},
		// Near misses of a hook path: no hooks word, so only the access
		// log's mask of base64url runs of 43 or more characters, anywhere in
		// the path after the same decoding, keeps the token out (ADR 0013 §8).
		{"/hooks./" + source + "/" + tok, answerUI},
		{"/hook/" + source + "/" + tok, answerUI},
		{"/webhooks/" + source + "/" + tok, answerUI},
		{"/hook/" + source + "/" + tok + "/", answerUI},
		{"/hook/" + source + "/" + tok + ".", answerUI},
		{"/hook/" + source + "/%22" + tok + "%22", answerUI},
		{"/hook/" + source + tok, answerUI},
		{"/hook/" + source + "/" + tok + "x", answerUI},
		{"/api/webhooks/" + source + "/" + tok, answerAPI},
		{"/hook/" + source + "/" + fmt.Sprintf("%%25%02X", tok[0]) + tok[1:], answerUI},
		{"/hook%252F" + source + "%252F" + tok, answerUI},
		{"/" + strings.Repeat("a/", 500) + tok, answerUI},
	}
	// An escaped terminator of the process logger's rule (whitespace, a
	// quote, '?' or '#'), decoded by net/http, before the token or after
	// the hooks segment.
	for _, esc := range []string{"%20", "%09", "%22", "%3F", "%23"} {
		paths = append(paths,
			hookPath{"/HOOKS/" + source + "/" + esc + tok, answerUI},
			hookPath{"/%2568ooks/" + source + "/" + esc + tok, answerUI},
			hookPath{"/hooks/" + source + "/" + esc + tok, answerHook404},
			hookPath{"/hooks" + esc + "/" + source + "/" + tok, answerUI},
			hookPath{"/x" + esc + "hooks/" + source + "/" + tok, answerUI},
		)
	}
	return paths
}

// checkHookPath sends method hp.target and fails unless the answer is
// hp.answer: ref is the hook 404, current reports whether the path's token
// is its source's current one.
func checkHookPath(t *testing.T, addr, method string, hp hookPath, ref rawAnswer, current bool) {
	t.Helper()
	a := rawRequest(t, addr, method, hp.target)
	what := method + " " + hp.target
	switch hp.answer {
	case answerHook404:
		wantHookNotFound(t, what, a, ref)
	case answerToken:
		if current && method == http.MethodPost {
			wantAccepted(t, what, a)
		} else {
			wantHookNotFound(t, what, a, ref)
		}
	case answerUI:
		if method == http.MethodGet {
			if a.status != http.StatusOK || !strings.HasPrefix(a.header.Get("Content-Type"), "text/html") {
				t.Errorf("%s: status %d, Content-Type %q; want the SPA page", what, a.status, a.header.Get("Content-Type"))
			}
		} else if a.status != http.StatusMethodNotAllowed {
			t.Errorf("%s: status %d, want the SPA's 405", what, a.status)
		}
	case answerAPI:
		if a.status != http.StatusUnauthorized || errorCode(t, a.body) != "unauthenticated" {
			t.Errorf("%s: status %d, body %s; want the guard's 401", what, a.status, a.body)
		}
	}
}

// TestWebhooksEndToEnd drives the webhook URLs of ADR 0012 §5–§9 through the
// whole stack: only an admin creates and rotates a URL; the hook ingests
// the alert and answers 202 with its token (ADR 0015 §11), and the
// router's identical 404 without it, on another method, the other source
// and malformed paths; a rotation stops the old URL at once; the alerts
// land in "Unassigned"; and no log line of the whole run holds any token.
func TestWebhooksEndToEnd(t *testing.T) {
	if !auth.ValidToken(stackUnknownToken) {
		t.Fatal("stackUnknownToken is not a well-formed token")
	}
	s := startStackE2E(t)
	admin := s.signedIn(stackAdmin)
	member := s.signedIn(stackMember)

	res, body := member.call(http.MethodGet, "/api/webhooks", nil)
	member.want("member GET /api/webhooks", res, body, http.StatusForbidden, "forbidden")
	res, body = member.call(http.MethodPost, "/api/webhooks/azure", map[string]string{"last4": ""})
	member.want("member POST /api/webhooks/azure", res, body, http.StatusForbidden, "forbidden")

	// The reference 404: a well-formed token while no source has one.
	ref := rawRequest(t, s.addr, http.MethodPost, "/hooks/azure/"+stackUnknownToken)
	if ref.status != http.StatusNotFound || !ref.closing || errorCode(t, ref.body) != "not_found" {
		t.Fatalf("POST /hooks/azure/<unknown>: status %d, close %v, body %s; want the not_found 404 with Connection: close",
			ref.status, ref.closing, ref.body)
	}
	if st := admin.webhooks(); st["azure"].State != "not_set" || st["newrelic"].State != "not_set" {
		t.Fatalf("GET /api/webhooks before any create: %+v, want both not_set", st)
	}

	_, azure := admin.webhookURL("azure", "")
	wantAccepted(t, "POST with the azure token", rawRequest(t, s.addr, http.MethodPost, "/hooks/azure/"+azure))

	refused := map[string][2]string{
		"unknown token":        {http.MethodPost, "/hooks/azure/" + stackUnknownToken},
		"GET":                  {http.MethodGet, "/hooks/azure/" + azure},
		"PUT":                  {http.MethodPut, "/hooks/azure/" + azure},
		"DELETE":               {http.MethodDelete, "/hooks/azure/" + azure},
		"other source":         {http.MethodPost, "/hooks/newrelic/" + azure},
		"no token":             {http.MethodPost, "/hooks/azure/"},
		"bare source":          {http.MethodPost, "/hooks/azure"},
		"bare hooks":           {http.MethodPost, "/hooks"},
		"unknown source":       {http.MethodPost, "/hooks/datadog/" + azure},
		"upper-cased token":    {http.MethodPost, "/hooks/azure/" + strings.ToUpper(azure)},
		"short token":          {http.MethodPost, "/hooks/azure/" + azure[:42]},
		"long token":           {http.MethodPost, "/hooks/azure/" + azure + "x"},
		"trailing slash":       {http.MethodPost, "/hooks/azure/" + azure + "/"},
		"extra segment":        {http.MethodPost, "/hooks/azure/" + azure + "/x"},
		"double slash":         {http.MethodPost, "/hooks//azure/" + azure},
		"dot segment":          {http.MethodPost, "/hooks/./azure/" + azure},
		"dot-dot segment":      {http.MethodPost, "/hooks/x/../azure/" + azure},
		"escaped dot-dot":      {http.MethodPost, "/hooks/azure/%2e%2e/azure/" + azure},
		"escaped h":            {http.MethodPost, "/%68ooks/azure/" + azure},
		"escaped slashes":      {http.MethodPost, "/hooks%2Fazure%2F" + azure},
		"escaped space suffix": {http.MethodPost, "/hooks/azure/" + azure + "%20"},
	}
	for _, name := range slices.Sorted(maps.Keys(refused)) {
		req := refused[name]
		wantHookNotFound(t, name, rawRequest(t, s.addr, req[0], req[1]), ref)
	}
	for _, hp := range hookPaths("azure", azure) {
		checkHookPath(t, s.addr, http.MethodPost, hp, ref, true)
	}

	// The accepted request is stamped, at most a minute stale (ADR 0012 §7).
	deadline := time.Now().Add(waitTimeout)
	for {
		st := admin.webhooks()["azure"]
		if st.State != "set" || st.PathHint == nil || *st.PathHint != "/hooks/azure/•••••"+azure[39:] {
			t.Fatalf("azure after create: %+v, want set with the masked path of its token", st)
		}
		if st.LastAcceptedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("azure last_accepted_at still null after an accepted request")
		}
		// Allowed poll: the stamp is written after the answer is sent.
		time.Sleep(10 * time.Millisecond)
	}

	// A stale last4 (another admin rotated first) changes nothing.
	res, body = admin.call(http.MethodPost, "/api/webhooks/azure", map[string]string{"last4": ""})
	admin.want("POST /api/webhooks/azure with a stale last4", res, body, http.StatusConflict, "duplicate")
	wantAccepted(t, "the azure token after a stale rotation", rawRequest(t, s.addr, http.MethodPost, "/hooks/azure/"+azure))

	_, rotated := admin.webhookURL("azure", azure[39:])
	wantHookNotFound(t, "the replaced azure token", rawRequest(t, s.addr, http.MethodPost, "/hooks/azure/"+azure), ref)
	wantAccepted(t, "the rotated azure token", rawRequest(t, s.addr, http.MethodPost, "/hooks/azure/"+rotated))
	// A double click sends the last4 it saw before the rotation.
	res, body = admin.call(http.MethodPost, "/api/webhooks/azure", map[string]string{"last4": azure[39:]})
	admin.want("POST /api/webhooks/azure again with the old last4", res, body, http.StatusConflict, "duplicate")
	wantAccepted(t, "the rotated azure token after a double click", rawRequest(t, s.addr, http.MethodPost, "/hooks/azure/"+rotated))

	_, newrelic := admin.webhookURL("newrelic", "")
	wantAccepted(t, "the newrelic token", rawRequest(t, s.addr, http.MethodPost, "/hooks/newrelic/"+newrelic))
	wantHookNotFound(t, "the newrelic token on azure", rawRequest(t, s.addr, http.MethodPost, "/hooks/azure/"+newrelic), ref)
	wantHookNotFound(t, "the azure token on newrelic", rawRequest(t, s.addr, http.MethodPost, "/hooks/newrelic/"+rotated), ref)
	for _, hp := range hookPaths("azure", azure) {
		checkHookPath(t, s.addr, http.MethodPost, hp, ref, false)
	}
	for _, hp := range hookPaths("azure", rotated) {
		checkHookPath(t, s.addr, http.MethodPost, hp, ref, true)
	}
	for _, hp := range hookPaths("newrelic", newrelic) {
		checkHookPath(t, s.addr, http.MethodGet, hp, ref, true)
	}

	// Near misses whose token starts with hex digits behind a stray '%'
	// (ADR 0013 §8). net/http decodes "%25" once, leaving "%<token>",
	// "%2<token>" and "%25<token>" in the path; a bare "%" or "%2" is
	// decoded by net/http itself with the token's first hex digits, so only
	// the request target as received holds the whole run.
	for _, prefix := range []string{"/hook/azure/", "/webhooks/azure/"} {
		for _, esc := range []string{"%", "%2", "%25", "%252", "%2525"} {
			checkHookPath(t, s.addr, http.MethodPost, hookPath{prefix + esc + stackHexToken, answerUI}, ref, false)
		}
	}
	// A stray '%' that net/http decodes together with the token's own hex
	// digits, alone or with an escaped token character after it, leaves
	// every decoded run below 43, and the decoded byte that is logged gives
	// the eaten digits back. The request target counts '%' as a run
	// character, so the whole run is still masked (ADR 0013 §8).
	hexTok := stackHexToken
	escByte := func(c byte) string { return fmt.Sprintf("%%%02X", c) }
	for _, target := range []string{
		"/x/%" + hexTok[:2] + escByte(hexTok[2]) + hexTok[3:],
		"/x/%2" + hexTok[:2] + escByte(hexTok[2]) + hexTok[3:],
		"/x/" + hexTok[:20] + "%" + hexTok[20:],
		"/x/" + hexTok[:6] + "%" + hexTok[6:8] + escByte(hexTok[8]) + hexTok[9:],
		"/x/" + hexTok[:6] + "%" + hexTok[6:],
	} {
		checkHookPath(t, s.addr, http.MethodPost, hookPath{target, answerUI}, ref, false)
	}
	// The same stray '%' in a target that is neither origin-form nor
	// "scheme://" form, and in an absolute-form target. A '{' is not a valid
	// path encoding, so net/http's escaped path would re-encode the decoded
	// path without the '%': stage 0 reads the path as received (ADR 0013 §8).
	stray := "/x/" + hexTok[:6] + "%" + hexTok[6:]
	for _, req := range [][2]string{
		{http.MethodGet, "foo:/{" + stray},
		{http.MethodConnect, "h:1/{" + stray},
		{http.MethodPost, "http://ops.example.test" + stray},
	} {
		checkHookPath(t, s.addr, req[0], hookPath{req[1], answerUI}, ref, false)
	}

	// Every accepted POST carried the same alert per source, so the
	// "Unassigned" project holds one investigation of each (ADR 0015 §8,
	// §13).
	res, body = admin.call(http.MethodGet, "/api/projects", nil)
	admin.want("GET /api/projects", res, body, http.StatusOK, "")
	type summary struct {
		ID         int64 `json:"id"`
		AlertCount int   `json:"alert_count"`
	}
	var list struct {
		Projects []summary `json:"projects"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("GET /api/projects: body %s: %v", body, err)
	}
	i := slices.IndexFunc(list.Projects, func(p summary) bool { return p.ID == projects.UnassignedID })
	if i < 0 || list.Projects[i].AlertCount != 2 {
		t.Errorf("GET /api/projects: %s; want Unassigned with alert_count 2", body)
	}

	logs := s.stopAndLogs()
	assertNoToken(t, logs, "hex-leading near-miss token", stackHexToken)
	if strings.Contains(logs, `"msg":"monitoring: alert refused"`) {
		t.Error("a valid alert with a current token was refused")
	}
	assertNoToken(t, logs, "first azure token", azure)
	assertNoToken(t, logs, "rotated azure token", rotated)
	assertNoToken(t, logs, "newrelic token", newrelic)
	// The access lines of the hook requests, and the server's own line at
	// shutdown, show the capture covered the whole run.
	for _, want := range []string{
		`"path":"/hooks/azure/[redacted]"`, `"path":"/hooks/newrelic/[redacted]"`,
		`"path":"/hooks/[redacted]"`, `"path":"/x/[redacted]"`, `"path":"/{/x/[redacted]"`,
		`"msg":"monitoring: alert ingested"`, `"outcome":"opened"`, `"outcome":"attached"`,
		`"msg":"shutting down"`,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("the logs hold no %s: the capture missed part of the run", want)
		}
	}
}

// TestRunServesWebhooks checks the wiring in run: the webhook tokens are
// loaded before the listener opens, so a URL created by an earlier run
// works at once; the hook routes ingest the alert and answer 202 with its
// token (ADR 0015 §11) and 404 for malformed paths; and no line run
// writes holds the token (ADR 0012 §7, §9).
func TestRunServesWebhooks(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()
	ctx := context.Background()
	discard := slog.New(slog.DiscardHandler)
	db, err := sqlite.Open(ctx, sqlite.Options{Dir: dataDir, Logger: discard})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	svc := monitoring.NewService(monitoring.ServiceDeps{
		Repo:      monsqlite.NewStore(db),
		Tx:        db,
		PublicURL: stackOrigin,
		Logger:    discard,
	})
	u, err := svc.CreateOrRotate(ctx, monitoring.SourceAzure, "", stackAdmin)
	if cerr := db.Close(); cerr != nil && err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatalf("create the azure URL: %v", err)
	}
	tok := strings.TrimPrefix(u, stackOrigin+"/hooks/azure/")

	addr := freeAddr(t)
	env := envOf(map[string]string{
		"PUBLIC_URL":           stackOrigin,
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       stackAdmin,
		"ADMIN_EMAILS":         stackAdmin,
		"LISTEN_ADDR":          addr,
		"DATA_DIR":             dataDir,
	})
	code, stdout, stderr := serveUntilHealthyThen(t, env, func(*http.Client) {
		wantAccepted(t, "POST with the stored azure token", rawRequest(t, addr, http.MethodPost, "/hooks/azure/"+tok))
		ref := rawRequest(t, addr, http.MethodPost, "/hooks/azure/"+stackUnknownToken)
		if ref.status != http.StatusNotFound || !ref.closing || errorCode(t, ref.body) != "not_found" {
			t.Errorf("POST with an unknown token: status %d, close %v, body %s; want the not_found 404",
				ref.status, ref.closing, ref.body)
		}
		wantHookNotFound(t, "GET with the azure token", rawRequest(t, addr, http.MethodGet, "/hooks/azure/"+tok), ref)
		for _, method := range []string{http.MethodPost, http.MethodGet} {
			for _, hp := range hookPaths("azure", tok) {
				checkHookPath(t, addr, method, hp, ref, true)
			}
		}
	})
	if code != 0 {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}
	out := stdout.String()
	assertNoToken(t, out, "azure token", tok)
	if !strings.Contains(out, `"path":"/hooks/azure/[redacted]"`) || !strings.Contains(out, `"msg":"stopped"`) {
		t.Errorf("stdout lacks the redacted hook access line or the last line of the run: %s", out)
	}
}

// TestMonitoringDepsLoadFailure checks that a store monitoringDeps cannot
// read the webhook tokens from fails the start with the step's message, so
// run exits instead of serving hooks that refuse every token.
func TestMonitoringDepsLoadFailure(t *testing.T) {
	ctx := context.Background()
	discard := slog.New(slog.DiscardHandler)
	db, err := sqlite.Open(ctx, sqlite.Options{Dir: t.TempDir(), Logger: discard})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	cfg := stackConfig(t.TempDir())
	svc, err := monitoringDeps(ctx, cfg, db, clock.System{}, discard, newProjectsService(cfg, db, clock.System{}), nil)
	var se *startError
	if !errors.As(err, &se) || se.msg != "webhook token load failed" || se.err == nil {
		t.Fatalf("monitoringDeps on a closed store = %v, %v; want the startError %q", svc, err, "webhook token load failed")
	}
	if svc != nil {
		t.Errorf("monitoringDeps returned a service with its error")
	}
}
