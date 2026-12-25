package claudecli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/claudecli"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/investigatortest"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/investigator/adapters/mcpsdk"
)

// guard bounds every wait of these tests, and with it the life of every
// process they start. It asserts nothing about time.
const guard = 60 * time.Second

// padding is more than a pipe and a copy buffer hold together. The adapter
// handles the lines in the order they come, so once the fake has written a
// line of this size, every line before it has been handled.
const padding = 1 << 20

// The names under which the test binary plays another program, and the files
// beside them.
const (
	cliName        = "claude"
	grandchildName = "grandchild"
	scriptFile     = "script.json"
	seenFile       = "seen.jsonl"
)

// TestMain plays the fake CLI, or a child of it, when the test binary was
// started under its name.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case cliName:
		os.Exit(playCLI())
	case grandchildName:
		time.Sleep(3 * guard) // longer than a test waits for its end
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// The things the fake CLI does, for step.Do.
const (
	doInit   = "init"   // print the init event; S is one more tool it lists
	doAsk    = "ask"    // ask the model for a turn, and get no answer
	doAnswer = "answer" // ask for a turn, print the answer Turn, run its calls
	doResult = "result" // print the result
	doRaw    = "raw"    // print the line S
	doPad    = "pad"    // print an event of N bytes that the adapter ignores
	doMark   = "mark"   // tell the test that this step was reached
	doWait   = "wait"   // wait until the test releases this run
	doFile   = "file"   // write the file S below CLAUDE_CONFIG_DIR
	doChild  = "child"  // start a child that keeps stdout, in a group of its own when N is 1
	doStderr = "stderr" // print S on standard error, N times
	doExit   = "exit"   // exit with status N
	doHang   = "hang"   // do nothing more, and do not exit
)

// step is one thing the fake CLI does.
type step struct {
	Do   string
	S    string
	N    int
	Turn *investigatortest.ScriptTurn
}

// seen is what the fake CLI writes down for the test, one JSON line each.
type seen struct {
	// Kind is "start", "listed", "turn", "mark" or "child".
	Kind string
	// Prompt is the standard input of the run that saw it.
	Prompt string

	// Of "start": the command, and the directories as they were.
	Args, Env         []string
	Dir               string
	DirFiles          []string
	DirMode, TempMode os.FileMode
	ConfigFiles       []string

	// Tools are, of "listed", the tools the endpoint gave.
	Tools []string
	// Received are, of "turn", the tool answers the model has for it.
	Received []string
	// PID is, of "start" and "child", the process.
	PID int
}

// env returns the value of an environment variable of the child.
func (s seen) env(name string) string {
	for _, e := range s.Env {
		if v, ok := strings.CutPrefix(e, name+"="); ok {
			return v
		}
	}
	return ""
}

// flag returns the argument that follows name.
func (s seen) flag(name string) string {
	if i := slices.Index(s.Args, name); i >= 0 && i+1 < len(s.Args) {
		return s.Args[i+1]
	}
	return ""
}

// cli is the fake CLI while it plays.
type cli struct {
	dir     string // where the script is
	prompt  string
	args    seen
	session *mcp.ClientSession
	server  string
	turns   int
	total   investigations.Usage
	answers []string
}

// playCLI plays the script beside the program and returns its exit status.
func playCLI() int {
	c := &cli{dir: filepath.Dir(os.Args[0])}
	raw, err := os.ReadFile(filepath.Join(c.dir, scriptFile)) //nolint:gosec // G703: the test's own directory
	if err != nil {
		return 90
	}
	var steps []step
	if err := json.Unmarshal(raw, &steps); err != nil {
		return 91
	}
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 92
	}
	c.prompt = string(prompt)

	wd, _ := os.Getwd()
	c.args = seen{
		Kind: "start", PID: os.Getpid(), Args: os.Args[1:], Env: os.Environ(), Dir: wd,
		DirFiles: names(wd), DirMode: mode(filepath.Dir(wd)), TempMode: mode(os.Getenv("TMPDIR")),
		ConfigFiles: names(os.Getenv("CLAUDE_CONFIG_DIR")),
	}
	c.note(c.args)

	for _, s := range steps {
		if code, over := c.do(s); over {
			return code
		}
	}
	return 0
}

// do plays one step. over says the process ends with code.
func (c *cli) do(s step) (code int, over bool) {
	switch s.Do {
	case doInit:
		c.init(s.S)
	case doAsk:
		c.note(seen{Kind: "turn", Received: c.answers})
	case doAnswer:
		c.answer(*s.Turn)
	case doResult:
		c.print(map[string]any{
			"type": "result", "subtype": "success", "is_error": false,
			"modelUsage": map[string]any{c.args.flag("--model"): map[string]int64{
				"inputTokens": c.total.Input, "cacheCreationInputTokens": c.total.CacheCreation,
				"cacheReadInputTokens": c.total.CacheRead, "outputTokens": c.total.Output,
			}},
		})
	case doRaw:
		_, _ = os.Stdout.WriteString(s.S + "\n")
	case doPad:
		_, _ = os.Stdout.WriteString(paddingLine(s.N) + "\n")
	case doMark:
		c.note(seen{Kind: "mark"})
	case doWait:
		until := time.Now().Add(guard)
		for time.Now().Before(until) {
			if _, err := os.Stat(releaseFile(c.dir, c.prompt)); err == nil {
				return 0, false
			}
			time.Sleep(5 * time.Millisecond)
		}
		return 93, true
	case doFile:
		path := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), s.S)
		_ = os.MkdirAll(filepath.Dir(path), 0o700)         //nolint:gosec // G703: the test's own directory
		if os.WriteFile(path, []byte("x"), 0o600) != nil { //nolint:gosec // G703: the test's own directory
			return 94, true
		}
	case doChild:
		exe, _ := os.Executable()
		child := &exec.Cmd{
			Path: exe, Args: []string{grandchildName}, Env: []string{}, Stdout: os.Stdout,
			SysProcAttr: &syscall.SysProcAttr{Setpgid: s.N == 1},
		}
		if child.Start() != nil {
			return 95, true
		}
		c.note(seen{Kind: "child", PID: child.Process.Pid})
	case doStderr:
		_, _ = os.Stderr.WriteString(strings.Repeat(s.S, s.N))
	case doExit:
		return s.N, true
	case doHang:
		time.Sleep(guard)
	}
	return 0, false
}

// init connects to the one server of --mcp-config, as the CLI does, and
// prints the init event with what it lists.
func (c *cli) init(extraTool string) {
	var config struct {
		Servers map[string]struct {
			Type, URL string
			Headers   map[string]string
		} `json:"mcpServers"`
	}
	_ = json.Unmarshal([]byte(c.args.flag("--mcp-config")), &config)
	tools, servers := []string{}, []map[string]string{}
	for name, server := range config.Servers {
		c.server = name
		status := "failed"
		client := mcp.NewClient(&mcp.Implementation{Name: "fake-claude", Version: "0"}, nil)
		ctx, cancel := context.WithTimeout(context.Background(), guard)
		defer cancel()
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:             server.URL,
			HTTPClient:           &http.Client{Transport: headers(server.Headers)},
			MaxRetries:           -1,
			DisableStandaloneSSE: true,
		}, nil)
		if err == nil {
			c.session, status = session, "connected"
			if list, err := session.ListTools(ctx, nil); err == nil {
				var listed []string
				for _, tool := range list.Tools {
					listed = append(listed, tool.Name)
					tools = append(tools, "mcp__"+name+"__"+tool.Name)
				}
				c.note(seen{Kind: "listed", Tools: listed})
			}
		}
		servers = append(servers, map[string]string{"name": name, "status": status, "source": "dynamic"})
	}
	if extraTool != "" {
		tools = append(tools, extraTool)
	}
	c.print(map[string]any{
		"type": "system", "subtype": "init", "cwd": c.args.Dir, "tools": tools, "mcp_servers": servers,
		"model": c.args.flag("--model"), "permissionMode": c.args.flag("--permission-mode"),
		"claude_code_version": claudecli.Version,
	})
}

// headers sends its headers with every request, with the variables of the
// environment filled in.
type headers map[string]string

// RoundTrip sends r with the headers.
func (h headers) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for name, value := range h {
		r.Header.Set(name, os.ExpandEnv(value))
	}
	return http.DefaultTransport.RoundTrip(r)
}

// answer prints every event of one answer, in the shape of
// testdata/two-tool-answers.jsonl, and then runs its calls.
func (c *cli) answer(t investigatortest.ScriptTurn) {
	c.note(seen{Kind: "turn", Received: c.answers})
	c.turns++
	id := "msg_" + strconv.Itoa(c.turns)
	start := map[string]int64{
		"input_tokens": t.Usage.Input, "cache_creation_input_tokens": t.Usage.CacheCreation,
		"cache_read_input_tokens": t.Usage.CacheRead, "output_tokens": min(t.Usage.Output, 1),
	}
	c.total.Input += t.Usage.Input
	c.total.CacheCreation += t.Usage.CacheCreation
	c.total.CacheRead += t.Usage.CacheRead
	c.total.Output += t.Usage.Output

	event := func(e map[string]any) {
		c.print(map[string]any{"type": "stream_event", "event": e, "parent_tool_use_id": nil})
	}
	block := func(b map[string]any) {
		c.print(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{
			"id": id, "role": "assistant", "content": []any{b}, "usage": start,
		}})
	}
	event(map[string]any{"type": "message_start", "message": map[string]any{"id": id, "content": []any{}, "usage": start}})
	if t.Thinking != "" {
		block(map[string]any{"type": "thinking", "thinking": t.Thinking, "signature": "sig"})
	}
	if t.Text != "" {
		block(map[string]any{"type": "text", "text": t.Text})
	}
	for i, call := range t.Calls {
		block(map[string]any{
			"type": "tool_use", "id": fmt.Sprintf("toolu_%d_%d", c.turns, i),
			"name": "mcp__" + c.server + "__" + call.Name, "input": call.Args,
		})
	}
	event(map[string]any{"type": "message_delta", "usage": map[string]int64{"output_tokens": t.Usage.Output}})
	event(map[string]any{"type": "message_stop"})

	c.answers = nil
	for _, call := range t.Calls {
		c.answers = append(c.answers, c.call(call))
	}
}

// call runs one tool through the endpoint and returns the text it answers.
func (c *cli) call(call investigatortest.ScriptCall) string {
	if c.session == nil {
		return "no connection"
	}
	ctx, cancel := context.WithTimeout(context.Background(), guard)
	defer cancel()
	res, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: call.Name, Arguments: call.Args})
	if err != nil {
		return "no answer"
	}
	var text string
	for _, content := range res.Content {
		if t, ok := content.(*mcp.TextContent); ok {
			text += t.Text
		}
	}
	return text
}

// print prints one event.
func (c *cli) print(event map[string]any) {
	line, err := json.Marshal(event)
	if err != nil {
		os.Exit(96)
	}
	_, _ = os.Stdout.Write(append(line, '\n'))
}

// note writes s down for the test.
func (c *cli) note(s seen) {
	s.Prompt = c.prompt
	line, err := json.Marshal(s)
	if err != nil {
		os.Exit(97)
	}
	f, err := os.OpenFile(filepath.Join(c.dir, seenFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(98)
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

// paddingLine is an event of n bytes that the adapter ignores.
func paddingLine(n int) string {
	const head, tail = `{"type":"system","subtype":"status","status":"`, `"}`
	return head + strings.Repeat("x", n-len(head)-len(tail)) + tail
}

// releaseFile is the file that releases the run with prompt from a doWait.
func releaseFile(dir, prompt string) string { return filepath.Join(dir, "release-"+prompt) }

// names returns the names in dir.
func names(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{"unreadable"}
	}
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// mode returns the type and permissions of path.
func mode(path string) os.FileMode {
	info, err := os.Lstat(path) //nolint:gosec // G703: a path of the test
	if err != nil {
		return 0
	}
	return info.Mode()
}

// logs is the log of an adapter under test.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write adds one line.
func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// lines returns the lines so far.
func (l *logs) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Collect(strings.Lines(l.buf.String()))
}

// kit is an adapter under test: its fake CLI, its credential directory, the
// endpoint and the tools behind it, and its log.
type kit struct {
	t       *testing.T
	harness investigatortest.Harness
	url     string
	// fake is the directory of the fake CLI, its script and its notes.
	fake string
	// credentials is the credential directory. It holds the two files that
	// stay.
	credentials string
	home        string
	log         *logs
	adapter     *claudecli.Adapter

	mu    sync.Mutex
	calls []investigator.Step
	turns []investigations.TurnReport
}

// newKit returns an adapter whose CLI plays steps. change changes its options.
func newKit(t *testing.T, change func(*claudecli.Options), steps ...step) *kit {
	t.Helper()
	return newKitOn(t, investigatortest.NewHarness(t), change, steps...)
}

// newKitOn is newKit on the runs and tools of h.
func newKitOn(t *testing.T, h investigatortest.Harness, change func(*claudecli.Options), steps ...step) *kit {
	t.Helper()
	k := &kit{
		t: t, harness: h, url: serve(t, h), fake: t.TempDir(), credentials: t.TempDir(), home: t.TempDir(),
		log: &logs{},
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(k.fake, cliName)); err != nil {
		t.Fatal(err)
	}
	k.script(steps...)
	for _, name := range kept {
		k.plant(name)
	}
	opts := claudecli.Options{
		Endpoint: k.url, Logger: slog.New(slog.NewTextHandler(k.log, nil)),
		Program: filepath.Join(k.fake, cliName), Home: k.home, CredentialDir: k.credentials,
		Euid:         func() int { return 65532 },
		RootReadOnly: func() (bool, error) { return true, nil },
	}
	if change != nil {
		change(&opts)
	}
	if k.adapter, err = claudecli.New(opts); err != nil {
		t.Fatal(err)
	}
	return k
}

// kept are the files of the credential directory that stay, in order.
var kept = []string{".claude.json", ".credentials.json"}

// serve serves the real internal endpoint of h on 127.0.0.1 and returns its
// URL.
func serve(t *testing.T, h investigatortest.Harness) string {
	t.Helper()
	ln, err := mcpsdk.Listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: mcpsdk.NewHandler(mcpsdk.Options{
			Toolset: h.Tools, Runs: h.Runs, Addr: mcpsdk.Addr(ln), Version: "test", Logger: slog.New(slog.DiscardHandler),
		}),
		ReadHeaderTimeout: guard,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	return mcpsdk.URL(ln)
}

// script sets what the fake CLI plays from its next start on.
func (k *kit) script(steps ...step) {
	k.t.Helper()
	raw, err := json.Marshal(steps)
	if err != nil {
		k.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(k.fake, scriptFile), raw, 0o600); err != nil {
		k.t.Fatal(err)
	}
}

// plant writes a file below the credential directory.
func (k *kit) plant(name string) {
	k.t.Helper()
	path := filepath.Join(k.credentials, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		k.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("planted"), 0o600); err != nil {
		k.t.Fatal(err)
	}
}

// release lets the run with prompt go on from its doWait.
func (k *kit) release(prompt string) {
	k.t.Helper()
	if err := os.WriteFile(releaseFile(k.fake, prompt), nil, 0o600); err != nil {
		k.t.Fatal(err)
	}
}

// seen returns what the fake wrote down, of one kind.
func (k *kit) seen(kind string) []seen {
	k.t.Helper()
	raw, err := os.ReadFile(filepath.Join(k.fake, seenFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		k.t.Fatal(err)
	}
	var out []seen
	for line := range bytes.Lines(raw) {
		if !bytes.HasSuffix(line, []byte("\n")) {
			break // still being written
		}
		var s seen
		if err := json.Unmarshal(line, &s); err != nil {
			k.t.Fatal(err)
		}
		if s.Kind == kind {
			out = append(out, s)
		}
	}
	return out
}

// waitSeen waits until the fake wrote down n of one kind, and returns them.
func (k *kit) waitSeen(kind string, n int) []seen {
	k.t.Helper()
	var out []seen
	k.eventually(fmt.Sprintf("%d of %q from the fake CLI", n, kind), func() bool {
		out = k.seen(kind)
		return len(out) >= n
	})
	return out
}

// eventually waits until ok holds.
func (k *kit) eventually(what string, ok func() bool) {
	k.t.Helper()
	for until := time.Now().Add(guard); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	k.t.Fatalf("no %s within %v", what, guard)
}

// request opens a run and returns the request for it. Its calls and turns are
// kept in k.
func (k *kit) request(ctx context.Context, prompt string) investigations.Request {
	run := k.harness.Runs.Open(ctx, investigator.RunInfo{ID: 41}, func(s investigator.Step) {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.calls = append(k.calls, s)
	})
	k.t.Cleanup(run.Close)
	return investigations.Request{
		Run: run, Tools: k.harness.Tools, Model: "claude-test-1", System: "System text.", Prompt: prompt,
		Turn: func(_ context.Context, t investigations.TurnReport) error {
			k.mu.Lock()
			defer k.mu.Unlock()
			k.turns = append(k.turns, t)
			return nil
		},
	}
}

// outcome is what one Investigate gave.
type outcome struct {
	text string
	err  error
}

// investigate plays one run to its end.
func (k *kit) investigate(ctx context.Context, prompt string) outcome {
	k.t.Helper()
	return k.wait(k.start(ctx, prompt))
}

// start plays one run in a goroutine of its own.
func (k *kit) start(ctx context.Context, prompt string) <-chan outcome {
	req := k.request(ctx, prompt)
	done := make(chan outcome, 1)
	go func() {
		out, err := k.adapter.Investigate(ctx, req)
		done <- outcome{text: out.Text, err: err}
	}()
	return done
}

// wait returns what Investigate gave.
func (k *kit) wait(done <-chan outcome) outcome {
	k.t.Helper()
	select {
	case o := <-done:
		return o
	case <-time.After(guard):
		k.t.Fatalf("Investigate did not return within %v", guard)
		return outcome{}
	}
}

// reported returns the turns of every run so far.
func (k *kit) reported() []investigations.TurnReport {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.turns)
}

// toolCalls returns the tool calls of every run so far.
func (k *kit) toolCalls() []investigator.Step {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.calls)
}

// wantFiles checks the names in the credential directory.
func (k *kit) wantFiles(want ...string) {
	k.t.Helper()
	if got := names(k.credentials); !slices.Equal(got, want) {
		k.t.Errorf("the credential directory holds %q, want %q", got, want)
	}
}

// wantDead checks that the process ends.
func (k *kit) wantDead(pid int) {
	k.t.Helper()
	k.eventually(fmt.Sprintf("end of process %d", pid), func() bool { return !alive(pid) })
}

// alive reports whether pid runs. One that ended and that nobody has waited
// for yet does not.
func alive(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)) //nolint:gosec // G304: a process of the test
	if err != nil {
		return !errors.Is(err, os.ErrNotExist) || !procMounted()
	}
	_, rest, _ := bytes.Cut(stat, []byte(") "))
	return !bytes.HasPrefix(rest, []byte("Z"))
}

// procMounted reports whether this system has a /proc.
func procMounted() bool {
	_, err := os.Stat("/proc/self/stat")
	return err == nil
}

// text is a final answer of one text.
func text(s string) step {
	return step{Do: doAnswer, Turn: &investigatortest.ScriptTurn{
		Text: s, Usage: investigations.Usage{Input: 7, CacheCreation: 5, CacheRead: 3, Output: 11},
	}}
}

// echo is an answer that calls the echo tool.
func echo(s string) step {
	return step{Do: doAnswer, Turn: &investigatortest.ScriptTurn{
		Text:  "Looking.",
		Calls: []investigatortest.ScriptCall{{Name: "echo", Args: json.RawMessage(`{"text":"` + s + `"}`)}},
	}}
}
