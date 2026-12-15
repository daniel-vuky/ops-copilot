package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// The values of the internal endpoint's tests. The secrets are made up, and
// are plain words, so only the key name before one tells the filter what it
// is.
const (
	// invMarker is a word that stands once in the drawing, beside
	// invHitSecret.
	invMarker = "wombatrestore"
	// invEdgeSecret lies across the end of the first get_doc part.
	invEdgeSecret = "quokka-umbrella-lantern-orchid-meadow-pebble" //nolint:gosec // G101: made up
	invHitSecret  = "walrus-teacup-bramble-violin-harbour-mitten"  //nolint:gosec // G101: made up
	// invMask is what the filter shows for either.
	invMask = "[REDACTED:secret]"
	// invEnded is the answer of a call whose run has ended (ADR 0021
	// decision 3).
	invEnded = "This run has ended"
)

// stepRecorder is a run's recorder that keeps the steps.
type stepRecorder struct {
	mu    sync.Mutex
	steps []investigator.Step
}

func (r *stepRecorder) record(s investigator.Step) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, s)
}

// all returns the steps so far.
func (r *stepRecorder) all() []investigator.Step {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.steps)
}

// openRun opens a run on inv that lasts until it is closed, and returns it
// with its token.
func openRun(t *testing.T, inv *investigatorEndpoint, rec investigator.Recorder) (*investigator.Run, string) {
	t.Helper()
	run := inv.Runs.Open(context.Background(), investigator.RunInfo{ID: 7, ProjectID: 3}, rec)
	token, err := run.IssueToken()
	if err != nil {
		t.Fatalf("IssueToken: %v", err)
	}
	return run, token
}

// origin returns the endpoint's URL without its path.
func (e *investigatorEndpoint) origin() string { return strings.TrimSuffix(e.URL, "/mcp") }

// leaked returns tokenWindow characters of secret that text holds, or "".
func leaked(text, secret string) string {
	for i := 0; i+tokenWindow <= len(secret); i++ {
		if piece := secret[i : i+tokenWindow]; strings.Contains(text, piece) {
			return piece
		}
	}
	return ""
}

// secretDrawing returns a draw.io file of two pages and the text of each.
// The first page is longer than one get_doc part, which ends inside
// invEdgeSecret; the second holds invHitSecret after invMarker, past its
// first search chunk.
func secretDrawing() (file []byte, pages [2]string) {
	filler := func(page, bytes int) []string {
		var lines []string
		for n, i := 0, 1; n < bytes; i++ {
			line := fmt.Sprintf("Line %d.%d: check the queue depth, then read the dashboard again.", page, i)
			lines = append(lines, line)
			n += len(line) + 1
		}
		return lines
	}
	const key = "password="
	// The secret starts 20 bytes before the end of the part.
	first := filler(1, docstools.PartMax-200)
	start := docstools.PartMax - 20 - len(key)
	pad := start - len(strings.Join(first, "\n")) - 1
	first = append(first, strings.Repeat("x", pad-1)+" "+key+invEdgeSecret)
	first = append(first, filler(1, 2000)...)
	second := append(filler(2, 6000), "The "+invMarker+" step needs token="+invHitSecret+" on the host.")
	second = append(second, filler(2, 500)...)

	var b bytes.Buffer
	b.WriteString("<mxfile>")
	for i, lines := range [][]string{first, second} {
		pages[i] = strings.Join(lines, "\n")
		fmt.Fprintf(&b, `<diagram name="Page %d"><mxGraphModel><root>`, i+1)
		for _, line := range lines {
			fmt.Fprintf(&b, `<mxCell value="%s"/>`, html.EscapeString(line))
		}
		b.WriteString("</root></mxGraphModel></diagram>")
	}
	b.WriteString("</mxfile>")
	return b.Bytes(), pages
}

// invDoc is the answer of the investigator's get_doc.
type invDoc struct {
	Doc       int64 `json:"doc"`
	FirstPage int   `json:"first_page"`
	LastPage  int   `json:"last_page"`
	Next      *struct {
		Page   int `json:"page"`
		Offset int `json:"offset"`
	} `json:"next"`
	Text string `json:"text"`
}

// invHits is the answer of the investigator's search_docs.
type invHits struct {
	Hits []struct {
		Doc     int64  `json:"doc"`
		Page    int    `json:"page"`
		Offset  int    `json:"offset"`
		Snippet string `json:"snippet"`
	} `json:"hits"`
}

// TestInternalEndpointE2E uses the internal endpoint on the whole stack with
// the SDK client and the token of a run: it finds a place in an uploaded
// document and reads from there, reads the document part by part, and reads
// from inside a secret. No answer and no step holds a piece of a secret,
// wherever a part starts or ends; the log holds no secret, token or query;
// and the token is in no file of the data directory (ADR 0021 decisions 1,
// 5, 6, 12 and 13).
func TestInternalEndpointE2E(t *testing.T) {
	e := startMCPE2E(t)
	person := e.signedIn(auth.Identity{Email: e2eMember, EmailVerified: true, Name: "Member Example"})
	lib := &docsE2E{browser: person.browser, csrf: person.csrf, jobLogs: e.logs}
	file, pages := secretDrawing()
	doc := lib.upload("restore.drawio", file)
	if got := lib.settled(doc.ID); got.State != "indexed" {
		t.Fatalf("restore.drawio settled as %+v, want indexed", got)
	}
	// The stored text holds the secrets, at the positions used below.
	stored, _, err := e.docs.Text(t.Context(), doc.ID, knowledge.TextCursor{}, 1<<20)
	if err != nil || len(stored) != 2 || stored[0].Text != pages[0] || stored[1].Text != pages[1] {
		t.Fatalf("the stored text is %d parts (error %v), want the two pages of the drawing", len(stored), err)
	}
	edge, hitAt := strings.Index(pages[0], invEdgeSecret), strings.Index(pages[1], invHitSecret)

	steps := &stepRecorder{}
	run, token := openRun(t, e.inv, steps.record)
	cs, tr := e.connect(e.inv.origin(), bearer(token), "")
	var answers []string
	call := func(tool string, args map[string]any, v any) {
		t.Helper()
		res := callTool(t, cs, tool, args)
		text := toolText(t, res)
		if res.IsError || res.StructuredContent != nil {
			t.Fatalf("%s %v: isError %v, text %.200q; want text content only", tool, args, res.IsError, text)
		}
		if err := json.Unmarshal([]byte(text), v); err != nil {
			t.Fatalf("%s %v: text %.200q: %v", tool, args, text, err)
		}
		answers = append(answers, text)
	}
	read := func(page, offset int) invDoc {
		t.Helper()
		var d invDoc
		call("get_doc", map[string]any{"doc": doc.ID, "page": page, "offset": offset}, &d)
		return d
	}

	// A search finds the place beside a secret; get_doc reads on from there.
	var found invHits
	call("search_docs", map[string]any{"query": invMarker}, &found)
	if len(found.Hits) != 1 {
		t.Fatalf("search_docs %s: %+v, want one hit", invMarker, found.Hits)
	}
	hit := found.Hits[0]
	if hit.Doc != doc.ID || hit.Page != 2 || hit.Offset <= 0 || hit.Offset >= hitAt {
		t.Fatalf("search_docs: hit %+v, want page 2 of doc %d, after its start and before byte %d", hit, doc.ID, hitAt)
	}
	if !strings.Contains(hit.Snippet, invMarker+" step needs token="+invMask+" on the host.") {
		t.Errorf("search_docs: snippet %q, want the text around %s with the secret masked", hit.Snippet, invMarker)
	}
	maskedTail := func(from int) string {
		return pages[1][from:hitAt] + invMask + pages[1][hitAt+len(invHitSecret):]
	}
	if at := read(hit.Page, hit.Offset); at.Text != maskedTail(hit.Offset) || at.Next != nil {
		t.Errorf("get_doc at the hit: %d bytes, next %v; want page 2 from byte %d to its end, masked",
			len(at.Text), at.Next, hit.Offset)
	}
	// A search for a word of the secret finds its chunk, and the excerpt does
	// not follow the word into the secret.
	call("search_docs", map[string]any{"query": "bramble"}, &found)
	if len(found.Hits) != 1 || found.Hits[0].Page != hit.Page || found.Hits[0].Offset != hit.Offset ||
		strings.Contains(found.Hits[0].Snippet, "bramble") {
		t.Errorf("search_docs for a word of a secret: %+v, want the same chunk without the word", found.Hits)
	}

	// From the start: the first part ends inside a secret and the second
	// starts there and goes over the page. Both show the whole mask.
	one := read(1, 0)
	firstPart := answers[len(answers)-1]
	if one.Text != pages[0][:edge]+invMask || one.Next == nil || one.Next.Page != 1 ||
		one.Next.Offset <= edge+tokenWindow || one.Next.Offset >= edge+len(invEdgeSecret)-tokenWindow {
		t.Fatalf("first part: %d bytes ending %q, next %+v; want it to end inside the secret at byte %d",
			len(one.Text), one.Text[max(len(one.Text)-40, 0):], one.Next, edge)
	}
	afterEdge := pages[0][edge+len(invEdgeSecret):] + "\n" + maskedTail(0)
	two := read(one.Next.Page, one.Next.Offset)
	if two.Text != invMask+afterEdge || two.FirstPage != 1 || two.LastPage != 2 || two.Next != nil {
		t.Errorf("second part: pages %d to %d, %d bytes starting %.40q, next %v; want the rest of both pages, masked",
			two.FirstPage, two.LastPage, len(two.Text), two.Text, two.Next)
	}

	// A start the caller chose, at the value and inside it.
	for _, offset := range []int{edge, edge + 5} {
		if d := read(1, offset); d.Text != invMask+afterEdge {
			t.Errorf("get_doc from byte %d of the secret: text starts %.40q, want the mask, then the text after it",
				offset-edge, d.Text)
		}
	}

	// The same call in-process, as the api adapter makes it, gives the same.
	args := json.RawMessage(fmt.Sprintf(`{"doc":%d,"page":1,"offset":0}`, doc.ID))
	inProcess := e.inv.Toolset.Call(t.Context(), run, "get_doc", args)
	if inProcess.Outcome != investigator.OutcomeOK || inProcess.Text != firstPart {
		t.Errorf("get_doc in-process: outcome %s, %d bytes; want the %d bytes of the HTTP answer",
			inProcess.Outcome, len(inProcess.Text), len(firstPart))
	}
	answers = append(answers, inProcess.Text)

	// Every call left its step, and no byte sent or recorded shows a secret.
	recorded := steps.all()
	if len(recorded) != len(answers) {
		t.Errorf("%d steps for %d calls", len(recorded), len(answers))
	}
	for i, s := range recorded {
		if i < len(answers) && (s.Answer.Text != answers[i] || s.Answer.Outcome != investigator.OutcomeOK) {
			t.Errorf("step %d (%s, %s) is not the answer the client got", i, s.Tool, s.Answer.Outcome)
		}
	}
	logs := e.stopAndLogs()
	for _, secret := range []string{invEdgeSecret, invHitSecret} {
		for _, x := range tr.exchanges {
			if piece := leaked(string(x.res), secret); piece != "" {
				t.Errorf("the answer to %.200s holds %q of a secret", x.req, piece)
			}
		}
		if piece := leaked(logs, secret); piece != "" {
			t.Errorf("the log holds %q of a secret", piece)
		}
	}
	for _, query := range []string{invMarker, "bramble"} {
		if strings.Contains(logs, query) {
			t.Errorf("the log holds the query %q", query)
		}
	}
	if n := strings.Count(logs, `"msg":"investigator: tool call"`); n != len(answers) {
		t.Errorf("the log has %d tool call lines for %d calls", n, len(answers))
	}
	assertNoToken(t, logs, "run token", token)
	checkTokenNotStored(t, e.cfg.DataDir, token, doc.Name)
}

// checkTokenNotStored fails when a file under dir holds token or its SHA-256
// hash, or when no database file holds known, which the store does hold.
func checkTokenNotStored(t *testing.T, dir, token, known string) {
	t.Helper()
	hash := sha256.Sum256([]byte(token))
	seen := false
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path) //nolint:gosec // G304: a file under t.TempDir()
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), sqlite.FileName) && bytes.Contains(data, []byte(known)) {
			seen = true
		}
		for _, v := range [][]byte{[]byte(token), hash[:], []byte(hex.EncodeToString(hash[:]))} {
			if bytes.Contains(data, v) {
				t.Errorf("%s holds the run token or its hash", d.Name())
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the data directory: %v", err)
	}
	if !seen {
		t.Errorf("no database file holds %q: the check did not read the store", known)
	}
}

// TestInternalTokenOnPublicMCP checks that a run's token opens the internal
// endpoint only, and that nothing else opens it: on public /mcp the token is
// an unknown credential, and an OAuth token and an API key, which public /mcp
// takes, are refused inside (ADR 0021 decisions 6 and 8).
func TestInternalTokenOnPublicMCP(t *testing.T) {
	e := startMCPE2E(t)
	person := e.signedIn(auth.Identity{Email: e2eMember, EmailVerified: true, Name: "Member Example"})
	oe := &oauthE2E{t: t, b: person.browser, idp: e.idp, svc: e.oauth, logs: e.logs, secrets: map[string]string{}}
	access := connectOAuth(oe, person, "Example CLI").AccessToken
	key := createKey(oe, person, e2eMember, "Laptop", 30).Key
	run, token := openRun(t, e.inv, nil)
	internal := e.inv.origin()

	list := func(what, base string, cred http.Header) rawAnswer {
		t.Helper()
		return e.mcpRaw(what, base, http.MethodPost, cred, toolsListBody)
	}
	wantStatus(t, "run token inside", list("run token inside", internal, bearer(token)), http.StatusOK, "")
	wantStatus(t, "OAuth token outside", list("OAuth token outside", e.url, bearer(access)), http.StatusOK, "")
	wantStatus(t, "API key outside", list("API key outside", e.url, apiKey(key)), http.StatusOK, "")

	unknown := newVerifier(t)
	for _, side := range []struct {
		name, base, challenge string
		creds                 map[string]http.Header
	}{
		{"public", e.url, mcpChallenge, map[string]http.Header{
			"run token": bearer(token), "run token as x-api-key": apiKey(token),
		}},
		{"internal", internal, "Bearer", map[string]http.Header{
			"OAuth token": bearer(access), "API key": bearer(key), "API key as x-api-key": apiKey(key),
			"run token as x-api-key": apiKey(token), "no credential": nil,
		}},
	} {
		ref := list("unknown token", side.base, bearer(unknown))
		if got := ref.header.Get("WWW-Authenticate"); ref.status != http.StatusUnauthorized || got != side.challenge {
			t.Errorf("%s, unknown token: status %d, WWW-Authenticate %q; want 401 and %s", side.name, ref.status, got, side.challenge)
		}
		for what, cred := range side.creds {
			if a := list(what, side.base, cred); a.shape() != ref.shape() {
				t.Errorf("%s, %s: answer\n%s\nwant that of an unknown token\n%s", side.name, what, a.shape(), ref.shape())
			}
		}
	}

	run.Close()
	wantStatus(t, "token of an ended run", list("token of an ended run", internal, bearer(token)),
		http.StatusUnauthorized, "unauthenticated")
	logs := e.stopAndLogs()
	assertNoToken(t, logs, "run token", token)
	assertLogOmits(t, logs, oe.secrets)
}

// TestPublicToolsUnchanged checks that public /mcp serves exactly the two
// document tools while the internal endpoint has another, which public /mcp
// does not know (ADR 0021 decision 1).
func TestPublicToolsUnchanged(t *testing.T) {
	probe := investigator.Tool{
		Name: "probe", InputSchema: json.RawMessage(`{"type":"object"}`),
		Call: func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
			return investigator.TextResult("probed"), nil
		},
	}
	e := startMCPE2E(t, probe)
	person := e.signedIn(auth.Identity{Email: e2eMember, EmailVerified: true, Name: "Member Example"})
	oe := &oauthE2E{t: t, b: person.browser, idp: e.idp, svc: e.oauth, logs: e.logs, secrets: map[string]string{}}
	key := createKey(oe, person, e2eMember, "Laptop", 30).Key
	_, token := openRun(t, e.inv, nil)

	public, _ := e.session(e.url, apiKey(key), "")
	internal, _ := e.connect(e.inv.origin(), bearer(token), "")
	for _, side := range []struct {
		name string
		cs   *mcp.ClientSession
		want []string
	}{
		{"public", public, []string{"get_doc", "search_docs"}},
		{"internal", internal, []string{"get_doc", "probe", "search_docs"}},
	} {
		tools, err := side.cs.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatalf("%s tools/list: %v", side.name, err)
		}
		var names []string
		for _, tool := range tools.Tools {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		if !slices.Equal(names, side.want) {
			t.Errorf("%s tools = %v, want exactly %v", side.name, names, side.want)
		}
	}
	if got := toolText(t, callTool(t, internal, "probe", nil)); got != "probed" {
		t.Errorf("probe on the internal endpoint = %q, want its answer", got)
	}
	var wire *jsonrpc.Error
	if _, err := public.CallTool(t.Context(), &mcp.CallToolParams{Name: "probe"}); !errors.As(err, &wire) {
		t.Errorf("probe on public /mcp: error %v, want a JSON-RPC error", err)
	}
}

// servedEndpoint is an internal endpoint on its own, as Serve runs it.
type servedEndpoint struct {
	*investigatorEndpoint
	t    *testing.T
	logs *lockedBuffer
	// stop ends the context of Serve.
	stop context.CancelFunc
	done chan error
}

// serveInvestigator starts an endpoint with tools.
func serveInvestigator(t *testing.T, tools ...investigator.Tool) *servedEndpoint {
	t.Helper()
	logs := &lockedBuffer{}
	inv, err := startInvestigator(t.Context(), logging.New(logs, slog.LevelDebug), tools...)
	if err != nil {
		t.Fatalf("startInvestigator: %v", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	e := &servedEndpoint{investigatorEndpoint: inv, t: t, logs: logs, stop: stop, done: make(chan error, 1)}
	go func() { e.done <- inv.Serve(ctx) }()
	return e
}

// served returns what Serve returned, which must be within waitTimeout.
func (e *servedEndpoint) served() error {
	e.t.Helper()
	select {
	case err := <-e.done:
		return err
	case <-time.After(waitTimeout):
		e.t.Fatalf("Serve did not return within %s; log %s", waitTimeout, e.logs)
		return nil
	}
}

// toolAnswer is the answer to a tool call sent by callNow.
type toolAnswer struct {
	status int
	text   string
	err    error
}

// callNow calls tool with token on a connection of its own. It may run
// outside the test's goroutine.
func (e *servedEndpoint) callNow(token, tool string) toolAnswer {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, tool)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.URL, strings.NewReader(body))
	if err != nil {
		return toolAnswer{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: rawWait, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Do(req)
	if err != nil {
		return toolAnswer{err: err}
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK {
		return toolAnswer{status: res.StatusCode, err: err}
	}
	var msg struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil || len(msg.Result.Content) != 1 {
		return toolAnswer{status: res.StatusCode, err: fmt.Errorf("body %s: %w", raw, err)}
	}
	return toolAnswer{status: res.StatusCode, text: msg.Result.Content[0].Text}
}

// within returns the next value of ch, failing after waitTimeout.
func within[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(waitTimeout):
		t.Fatalf("%s: not seen within %s", what, waitTimeout)
		panic("not reached")
	}
}

// TestInvestigatorShutdown checks that the end of Serve's context ends a run
// whose tool waits: its caller still gets the answer that the run ended, no
// step is recorded, no new run opens, and Serve returns without an error
// (ADR 0021 decision 7).
func TestInvestigatorShutdown(t *testing.T) {
	t.Parallel()
	entered := make(chan struct{}, 1)
	e := serveInvestigator(t, investigator.Tool{
		Name: "wait", InputSchema: json.RawMessage(`{"type":"object"}`),
		Call: func(ctx context.Context, _ investigator.RunInfo, _ json.RawMessage) (investigator.Result, error) {
			entered <- struct{}{}
			<-ctx.Done()
			return investigator.Result{}, ctx.Err()
		},
	})
	steps := &stepRecorder{}
	_, token := openRun(t, e.investigatorEndpoint, steps.record)
	answer := make(chan toolAnswer, 1)
	go func() { answer <- e.callNow(token, "wait") }()
	within(t, "the tool call", entered)

	e.stop()
	if a := within(t, "the answer", answer); a.err != nil || a.text != invEnded {
		t.Errorf("the call in flight answered %+v, want %q", a, invEnded)
	}
	if err := e.served(); err != nil {
		t.Errorf("Serve() = %v, want nil", err)
	}
	if got := steps.all(); len(got) != 0 {
		t.Errorf("steps = %+v, want none", got)
	}
	run := e.Runs.Open(context.Background(), investigator.RunInfo{ID: 8}, nil)
	if _, err := run.IssueToken(); err == nil {
		t.Error("a run opened after the shutdown")
	}
	wantRefused(t, "internal", strings.TrimPrefix(e.origin(), "http://"))
	if err := e.Close(); err != nil {
		t.Errorf("Close() after Serve = %v, want nil", err)
	}
	assertNoToken(t, e.logs.String(), "run token", token)
}

// TestInvestigatorEndsRunsBeforeDraining holds the recorder of one run while
// the context of Serve ends: every other run has ended already, and the
// server drains only once the recorder is done, so nothing is cut while its
// step is stored (ADR 0021 decisions 6 and 7).
func TestInvestigatorEndsRunsBeforeDraining(t *testing.T) {
	t.Parallel()
	e := serveInvestigator(t, investigator.Tool{
		Name: "quick", InputSchema: json.RawMessage(`{"type":"object"}`),
		Call: func(context.Context, investigator.RunInfo, json.RawMessage) (investigator.Result, error) {
			return investigator.TextResult("done"), nil
		},
	})
	recording, release := make(chan struct{}), make(chan struct{})
	_, held := openRun(t, e.investigatorEndpoint, func(investigator.Step) {
		close(recording)
		<-release
	})
	_, other := openRun(t, e.investigatorEndpoint, nil)
	answer := make(chan toolAnswer, 1)
	go func() { answer <- e.callNow(held, "quick") }()
	within(t, "the recorder", recording)
	if a := e.callNow(other, "quick"); a.text != "done" {
		t.Fatalf("a call before the shutdown answered %+v, want done", a)
	}

	e.stop()
	waitFor(t, "the end of the other run", func() bool {
		a := e.callNow(other, "quick")
		if a.err != nil {
			t.Fatalf("a call while a step is recorded: %v, want an answer of the server", a.err)
		}
		return a.status == http.StatusUnauthorized
	})
	if strings.Contains(e.logs.String(), "shutting down") {
		t.Error("the server drains before every run has ended")
	}
	close(release)
	if a := within(t, "the answer", answer); a.err != nil || a.text != "done" {
		t.Errorf("the call whose step was being recorded answered %+v, want done", a)
	}
	if err := e.served(); err != nil {
		t.Errorf("Serve() = %v, want nil", err)
	}
}

// TestInvestigatorServerFailure checks that a server that stops by itself
// ends every run and gives its error, which stops the process.
func TestInvestigatorServerFailure(t *testing.T) {
	t.Parallel()
	e := serveInvestigator(t)
	_, token := openRun(t, e.investigatorEndpoint, nil)
	if err := e.ln.Close(); err != nil {
		t.Fatalf("close the listener: %v", err)
	}
	if err := e.served(); err == nil || !strings.HasPrefix(err.Error(), "investigator endpoint: ") {
		t.Errorf("Serve() = %v, want the error of the server, named", err)
	}
	if _, ok := e.Runs.Lookup(token); ok {
		t.Error("a run is still open")
	}
}

// TestInvestigatorOptionsAsterisk checks that "OPTIONS *", which net/http
// answers by itself unless told not to, gets the endpoint's own 404 (ADR 0021
// decision 8).
func TestInvestigatorOptionsAsterisk(t *testing.T) {
	t.Parallel()
	e := serveInvestigator(t)
	a := rawRequest(t, strings.TrimPrefix(e.origin(), "http://"), http.MethodOptions, "*")
	wantStatus(t, "OPTIONS *", a, http.StatusNotFound, "not_found")
	if got := a.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("OPTIONS *: Cache-Control %q, want no-store", got)
	}
}

// TestStartInvestigatorRefusesBadTools checks that a tool set that cannot be
// built stops the start before the listener opens.
func TestStartInvestigatorRefusesBadTools(t *testing.T) {
	t.Parallel()
	logs := &lockedBuffer{}
	inv, err := startInvestigator(t.Context(), logging.New(logs, slog.LevelDebug), investigator.Tool{Name: "broken"})
	var se *startError
	if inv != nil || !errors.As(err, &se) {
		t.Errorf("startInvestigator() = %v, %v; want a *startError only", inv, err)
	}
	if logs.String() != "" {
		t.Errorf("the log holds %s, want nothing", logs)
	}
}
