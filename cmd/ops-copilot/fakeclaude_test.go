package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/claudecli"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// fakeClaudeName is the name under which the test binary plays the Claude
// CLI, through a symlink (TestMain).
const fakeClaudeName = "claude"

// The files beside the symlink, by which a test and the fake talk.
const (
	// claudeSeenFile holds one JSON line for each start of the fake.
	claudeSeenFile = "seen.jsonl"
	// claudeHoldFile makes the fake wait before its init, while it exists.
	claudeHoldFile = "hold"
	// claudeExtraFile holds the name of one more tool the init lists.
	claudeExtraFile = "extra-tool"
)

// fakeClaudeLife bounds the life of a fake that nothing kills.
const fakeClaudeLife = 30 * time.Second

// claudeTokenVariable is the variable that holds the run token.
const claudeTokenVariable = "OPS_COPILOT_RUN_TOKEN" //nolint:gosec // G101: the name of a variable, not a credential

// claudeStart is what the fake writes down of one start.
type claudeStart struct {
	Args, Env []string
	Prompt    string
	PID       int
}

// isFakeClaude reports whether this process was started as the Claude CLI.
func isFakeClaude() bool { return filepath.Base(os.Args[0]) == fakeClaudeName }

// playFakeClaude plays the Claude CLI and returns its exit status: it prints
// an init with the tools of --allowed-tools, calls search_docs once at the
// server of --mcp-config, and prints one answer, runsReport, with the usage
// runsTurn1, and the result.
func playFakeClaude() int {
	ctx, cancel := context.WithTimeout(context.Background(), fakeClaudeLife)
	defer cancel()
	dir := filepath.Dir(os.Args[0])
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 90
	}
	line, err := json.Marshal(claudeStart{Args: os.Args[1:], Env: os.Environ(), Prompt: string(prompt), PID: os.Getpid()})
	if err != nil {
		return 91
	}
	seen, err := os.OpenFile(filepath.Join(dir, claudeSeenFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // G304: the test's own directory
	if err != nil {
		return 92
	}
	if _, err := seen.Write(append(line, '\n')); errors.Join(err, seen.Close()) != nil {
		return 93
	}
	for ctx.Err() == nil {
		if _, err := os.Stat(filepath.Join(dir, claudeHoldFile)); err != nil { //nolint:gosec // G703: the test's own directory
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	flag := func(name string) string {
		if i := slices.Index(os.Args, name); i >= 0 && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
		return ""
	}
	var servers struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(flag("--mcp-config")), &servers); err != nil {
		return 94
	}
	ops := servers.MCPServers["ops"]
	session, err := mcp.NewClient(&mcp.Implementation{Name: "fake-claude", Version: "0"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:             ops.URL,
			HTTPClient:           &http.Client{Transport: claudeHeaders(ops.Headers)},
			MaxRetries:           -1,
			DisableStandaloneSSE: true,
		}, nil)
	if err != nil {
		return 95
	}
	tools := strings.Split(flag("--allowed-tools"), ",")
	if extra, err := os.ReadFile(filepath.Join(dir, claudeExtraFile)); err == nil { //nolint:gosec // G304: the test's own directory
		tools = append(tools, string(extra))
	}
	event := func(e map[string]any) {
		line, _ := json.Marshal(e) // maps of plain values: it never fails
		_, _ = os.Stdout.Write(append(line, '\n'))
	}
	event(map[string]any{
		"type": "system", "subtype": "init", "tools": tools,
		"mcp_servers":         []any{map[string]string{"name": "ops", "status": "connected"}},
		"claude_code_version": claudecli.Version,
	})

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "search_docs", Arguments: map[string]string{"query": "disk"},
	})
	if err != nil || res.IsError {
		return 96
	}
	usage := map[string]int64{
		"input_tokens": runsTurn1.Input, "cache_read_input_tokens": runsTurn1.CacheRead, "output_tokens": 1,
	}
	stream := func(e map[string]any) {
		event(map[string]any{"type": "stream_event", "event": e, "parent_tool_use_id": nil})
	}
	stream(map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "content": []any{}, "usage": usage}})
	event(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "message": map[string]any{
		"id": "msg_1", "role": "assistant", "usage": usage,
		"content": []any{map[string]string{"type": "text", "text": runsReport}},
	}})
	stream(map[string]any{"type": "message_delta", "usage": map[string]int64{"output_tokens": runsTurn1.Output}})
	stream(map[string]any{"type": "message_stop"})
	event(map[string]any{
		"type": "result", "subtype": "success", "is_error": false,
		"modelUsage": map[string]any{flag("--model"): map[string]int64{
			"inputTokens": runsTurn1.Input, "cacheReadInputTokens": runsTurn1.CacheRead, "outputTokens": runsTurn1.Output,
		}},
	})
	return 0
}

// claudeHeaders sends its headers with every request, with the variables of
// the environment filled in.
type claudeHeaders map[string]string

// RoundTrip sends r with the headers.
func (h claudeHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for name, value := range h {
		r.Header.Set(name, os.ExpandEnv(value))
	}
	return http.DefaultTransport.RoundTrip(r)
}

// fakeClaude is the fake Claude CLI of one test.
type fakeClaude struct {
	t   *testing.T
	dir string
}

// useFakeClaude makes newInvestigatorAdapter return, until the test ends, the
// Claude CLI adapter on the endpoint it is given, with the fake as its CLI
// and with options that let its check pass.
func useFakeClaude(t *testing.T) *fakeClaude {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	f := &fakeClaude{t: t, dir: t.TempDir()}
	program := filepath.Join(f.dir, fakeClaudeName)
	if err := os.Symlink(exe, program); err != nil {
		t.Fatalf("link the fake claude: %v", err)
	}
	home, credentials := t.TempDir(), t.TempDir()
	newInvestigatorAdapter = func(_ config.Config, endpoint string, logger *slog.Logger) (investigations.Investigator, error) {
		return claudecli.New(claudecli.Options{
			Endpoint: endpoint, Logger: logger,
			Program: program, Home: home, CredentialDir: credentials,
			Euid:         func() int { return 65532 },
			RootReadOnly: func() (bool, error) { return true, nil },
		})
	}
	t.Cleanup(func() { newInvestigatorAdapter = realNewInvestigatorAdapter })
	return f
}

// write writes one of the files the fake reads.
func (f *fakeClaude) write(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o600); err != nil {
		f.t.Fatalf("write %s: %v", name, err)
	}
}

// release lets a fake that claudeHoldFile holds go on.
func (f *fakeClaude) release() {
	f.t.Helper()
	if err := os.Remove(filepath.Join(f.dir, claudeHoldFile)); err != nil {
		f.t.Fatalf("release the fake claude: %v", err)
	}
}

// starts returns what each start of the fake wrote down, in order.
func (f *fakeClaude) starts() []claudeStart {
	f.t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, claudeSeenFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		f.t.Fatalf("read what the fake claude saw: %v", err)
	}
	var out []claudeStart
	for line := range bytes.Lines(raw) {
		if !bytes.HasSuffix(line, []byte("\n")) {
			break // still being written
		}
		var s claudeStart
		if err := json.Unmarshal(line, &s); err != nil {
			f.t.Fatalf("read what the fake claude saw: %v", err)
		}
		out = append(out, s)
	}
	return out
}

// cliModel is the MODEL of cliEnv, which is not the default.
const cliModel = "claude-wombat-1"

// secretMark is in every secret of cliSecrets and in no other value.
const secretMark = "BILBYMARK"

// cliSecrets are the made-up secrets of the configuration, by variable. There
// is no Chat webhook URL: a notice would be sent to it over the internet.
func cliSecrets() map[string]string {
	return map[string]string{
		"GOOGLE_CLIENT_SECRET":   "client-" + secretMark,
		"SMTP_PASSWORD":          "mail-" + secretMark,
		"NEW_RELIC_USER_API_KEY": "NRAK-" + strings.Repeat(secretMark, 3),
		"COMPANY_MCP_TOKEN":      "company-" + secretMark,
		"ANTHROPIC_API_KEY":      "sk-ant-test-not-a-real-key-" + secretMark,
	}
}

// cliEnv returns runsEnv for INVESTIGATOR=cli with cliModel and cliSecrets,
// whose email goes to a closed port of 127.0.0.1. It also puts the secrets in
// the environment of this process, as they are in the real server's, so a
// child that inherits it shows them.
func cliEnv(t *testing.T, dir string) map[string]string {
	t.Helper()
	env := runsEnv(dir)
	maps.Copy(env, map[string]string{
		"INVESTIGATOR":         "cli",
		"MODEL":                cliModel,
		"SMTP_HOST":            "127.0.0.1",
		"SMTP_PORT":            strings.TrimPrefix(freeAddr(t), "127.0.0.1:"),
		"SMTP_FROM":            "notify@example.test",
		"SMTP_USERNAME":        "notify",
		"NEW_RELIC_ACCOUNT_ID": "1234567",
		"COMPANY_MCP_URL":      companyE2EURL,
		"COMPANY_MCP_TOOLS":    "read_file",
		"COMPANY_MCP_REPO_ARG": "repo",
	})
	for name, secret := range cliSecrets() {
		env[name] = secret
		t.Setenv(name, secret)
	}
	return env
}

// wantNoSecrets fails when a start of the fake, or logs, holds a secret of
// cliEnv, when logs or a command line holds a run token, or when a start got
// other variables than those of ADR 0029 decision 3.
func (f *fakeClaude) wantNoSecrets(logs string) {
	f.t.Helper()
	mark := strings.ToLower(secretMark)
	if strings.Contains(strings.ToLower(logs), mark) {
		f.t.Errorf("the log holds a secret of the configuration: %s", logs)
	}
	starts := f.starts()
	if len(starts) == 0 || logs == "" {
		f.t.Fatalf("%d starts of the fake claude and a log of %d bytes; there is nothing to check", len(starts), len(logs))
	}
	for i, s := range starts {
		var names []string
		var token string
		for _, e := range s.Env {
			name, value, _ := strings.Cut(e, "=")
			names = append(names, name)
			if name == claudeTokenVariable {
				token = value
			}
			if strings.Contains(strings.ToLower(e), mark) {
				f.t.Errorf("start %d: the variable %s holds a secret of the configuration", i+1, name)
			}
		}
		slices.Sort(names)
		if want := []string{"CLAUDE_CONFIG_DIR", "HOME", claudeTokenVariable, "PATH", "TMPDIR"}; !slices.Equal(names, want) {
			f.t.Errorf("start %d: the variables %v, want %v", i+1, names, want)
		}
		rest := strings.Join(s.Args, "\n") + "\n" + s.Prompt
		if strings.Contains(strings.ToLower(rest), mark) {
			f.t.Errorf("start %d: the arguments or the prompt hold a secret of the configuration", i+1)
		}
		if len(token) < tokenWindow {
			f.t.Fatalf("start %d: a run token of %d characters", i+1, len(token))
		}
		if leaked(rest, token) != "" || leaked(logs, token) != "" {
			f.t.Errorf("start %d: the arguments, the prompt or the log hold the run token", i+1)
		}
	}
}
