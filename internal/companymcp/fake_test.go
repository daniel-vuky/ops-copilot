package companymcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// The projects of these tests. Only shopID and blogID have repositories.
const (
	shopID  = 7
	blogID  = 8
	emptyID = 9
)

// sentCall is one call that reached the fake company MCP.
type sentCall struct{ name, args string }

// fakeServer is the company MCP. It answers with list and call, and keeps the
// calls that reached it. Both run outside its lock.
type fakeServer struct {
	list func(ctx context.Context) ([]ServerTool, error)
	call func(ctx context.Context, name string, args json.RawMessage) (Answer, error)

	mu   sync.Mutex
	sent []sentCall
}

func (f *fakeServer) ListTools(ctx context.Context) ([]ServerTool, error) { return f.list(ctx) }

func (f *fakeServer) CallTool(ctx context.Context, name string, args json.RawMessage) (Answer, error) {
	f.mu.Lock()
	f.sent = append(f.sent, sentCall{name: name, args: string(args)})
	f.mu.Unlock()
	return f.call(ctx, name, args)
}

// calls returns the calls that reached the server.
func (f *fakeServer) calls() []sentCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

// lists returns a list function that always gives tools.
func lists(tools ...ServerTool) func(context.Context) ([]ServerTool, error) {
	return func(context.Context) ([]ServerTool, error) { return tools, nil }
}

// answers returns a call function that always gives a.
func answers(a Answer) func(context.Context, string, json.RawMessage) (Answer, error) {
	return func(context.Context, string, json.RawMessage) (Answer, error) { return a, nil }
}

// fails returns a call function that always gives err.
func fails(err error) func(context.Context, string, json.RawMessage) (Answer, error) {
	return func(context.Context, string, json.RawMessage) (Answer, error) { return Answer{}, err }
}

// textAnswer is an answer of the texts given.
func textAnswer(texts ...string) Answer {
	var a Answer
	for _, text := range texts {
		a.Items = append(a.Items, Item{Kind: ItemText, Text: text})
	}
	return a
}

// fakeRepositories is the store of the projects' repositories.
type fakeRepositories struct {
	mu    sync.Mutex
	repos map[int64][]string
	err   error
	reads int
}

func (f *fakeRepositories) Repositories(_ context.Context, projectID int64) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return slices.Clone(f.repos[projectID]), f.err
}

// set replaces the repositories of a project.
func (f *fakeRepositories) set(projectID int64, repos ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[projectID] = repos
}

// readCount returns how often the store was read.
func (f *fakeRepositories) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// clockAhead is a clock an hour ahead of time.Now, so a test sees which of
// the two was read.
type clockAhead struct{}

func (clockAhead) Now() time.Time { return time.Now().Add(time.Hour) }

// logBuffer keeps what was logged.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// take returns the lines since the last take, each as "LEVEL message" and its
// attributes in order, and forgets them.
func (b *logBuffer) take(t *testing.T) []string {
	t.Helper()
	b.mu.Lock()
	text := b.buf.String()
	b.buf.Reset()
	b.mu.Unlock()
	lines := []string{}
	for raw := range strings.Lines(text) {
		var members map[string]string
		if err := json.Unmarshal([]byte(raw), &members); err != nil {
			t.Fatalf("log line %q: %v", raw, err)
		}
		line := members["level"] + " " + members["msg"]
		delete(members, "time")
		delete(members, "level")
		delete(members, "msg")
		for _, name := range slices.Sorted(maps.Keys(members)) {
			line += "|" + name + "=" + members[name]
		}
		lines = append(lines, line)
	}
	return lines
}

// env is a proxy over fakes.
type env struct {
	proxy  *Proxy
	server *fakeServer
	repos  *fakeRepositories
	log    *logBuffer
}

// newEnv returns a proxy for the tools given, or read_file alone. Its server
// lists a fit read_file and answers "ok". Nothing runs yet.
func newEnv(t *testing.T, tools ...string) *env {
	t.Helper()
	if len(tools) == 0 {
		tools = []string{"read_file"}
	}
	e := &env{
		server: &fakeServer{list: lists(readFile(checkSchema)), call: answers(textAnswer("ok"))},
		repos: &fakeRepositories{repos: map[int64][]string{
			// The first two must not matter: no such run gets a company tool.
			0:                     {"acme/shop"},
			projects.UnassignedID: {"acme/shop"},
			shopID:                {"acme/shop", "acme/shop-api"},
			blogID:                {"acme/blog"},
		}},
		log: &logBuffer{},
	}
	var err error
	e.proxy, err = New(Options{
		Server: e.server, Repositories: e.repos, Tools: tools, RepoArg: "repo", Clock: clockAhead{},
		Logger: slog.New(slog.NewJSONHandler(e.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

// start runs the loop until the test ends or stop is called. stop waits for
// Run and checks that it returned nil.
func (e *env) start(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- e.proxy.Run(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run() = %v, want nil", err)
		}
	})
	t.Cleanup(stop)
	return stop
}

// started is newEnv with one try of the loop done and the loop stopped.
func started(t *testing.T, tools ...string) *env {
	t.Helper()
	e := newEnv(t, tools...)
	stop := e.start(t)
	e.definitions(t, shopID)
	stop()
	return e
}

// definitions returns the definitions for a project, without an error.
func (e *env) definitions(t *testing.T, projectID int64) map[string]Definition {
	t.Helper()
	defs, err := e.proxy.Definitions(t.Context(), projectID)
	if err != nil {
		t.Fatalf("Definitions(%d) error = %v", projectID, err)
	}
	return defs
}

// ask calls read_file for the shop project with the extra members given.
func (e *env) ask(t *testing.T, members string) (Reply, error) {
	t.Helper()
	return e.proxy.Call(t.Context(), shopID, "read_file", json.RawMessage(`{"repo":"acme/shop"`+members+`}`))
}

// wantUserError checks that err is a *UserError with text and that no reply
// came with it.
func wantUserError(t *testing.T, got Reply, err error, text string) {
	t.Helper()
	var ue *UserError
	if !errors.As(err, &ue) || ue.Text != text {
		t.Errorf("error = %v, want a *UserError with %q", err, text)
	}
	if got.Text != "" || got.JSON != nil {
		t.Errorf("a reply came with the error: %q, %q", got.Text, got.JSON)
	}
}
