package claudecli_test

import (
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// logger returns a logger that writes to the log of the kit.
func (k *kit) logger() *slog.Logger { return slog.New(slog.NewTextHandler(k.log, nil)) }

func TestCommandLine(t *testing.T) {
	k := newKit(t, nil, step{Do: doInit}, text("Report."), step{Do: doResult})
	if o := k.investigate(t.Context(), "The prompt."); o.err != nil {
		t.Fatal(o.err)
	}
	got := k.seen("start")[0]
	want := []string{
		"-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--model", "claude-test-1", "--system-prompt", "System text.",
		"--tools", "",
		"--allowed-tools", "mcp__ops__echo,mcp__ops__slow",
		"--permission-mode", "dontAsk",
		"--strict-mcp-config", "--mcp-config",
		`{"mcpServers":{"ops":{"type":"http","url":"` + k.url + `","headers":{"Authorization":"Bearer ${OPS_COPILOT_RUN_TOKEN}"}}}}`,
		"--setting-sources", "",
		"--settings",
		`{"env":{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1","DISABLE_TELEMETRY":"1","ENABLE_TOOL_SEARCH":"false"},"permissions":{"deny":["Read"]}}`,
		"--disable-slash-commands", "--no-session-persistence",
	}
	if !slices.Equal(got.Args, want) {
		t.Errorf("arguments:\n got %q\nwant %q", got.Args, want)
	}
	if got.Prompt != "The prompt." {
		t.Errorf("standard input = %q, want the prompt", got.Prompt)
	}
	secret := got.env("OPS_COPILOT_RUN_TOKEN")
	if len(secret) != 43 {
		t.Fatalf("the run token has %d characters, want 43", len(secret))
	}
	if strings.Contains(strings.Join(got.Args, "\n"), secret) {
		t.Error("an argument holds the run token")
	}
}

func TestToolNames(t *testing.T) {
	for _, name := range []string{"two words", "a,b", "tool(x)", "tool*", "é", "a\nb"} {
		t.Run(name, func(t *testing.T) {
			k := newKit(t, nil, step{Do: doInit})
			tools, err := investigator.NewToolset(investigator.Options{Logger: slog.New(slog.DiscardHandler)}, investigator.Tool{
				Name: name, InputSchema: json.RawMessage(`{"type":"object"}`),
				Call: investigatorCall,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := k.request(t.Context(), "prompt")
			req.Tools = tools
			_, err = k.adapter.Investigate(t.Context(), req)
			if !errors.Is(err, investigations.ErrPermanent) {
				t.Errorf("error = %v, want one wrapping ErrPermanent", err)
			}
			if err != nil && strings.Contains(err.Error(), name) {
				t.Errorf("the error names the tool: %v", err)
			}
			if len(k.seen("start")) != 0 {
				t.Error("a CLI was started")
			}
		})
	}
}

func TestEnvironment(t *testing.T) {
	for _, name := range []string{"COMPANY_MCP_TOKEN", "NEW_RELIC_USER_API_KEY", "SMTP_PASSWORD", "GOOGLE_CLIENT_SECRET", "HTTPS_PROXY"} {
		t.Setenv(name, "made-up")
	}
	k := newKit(t, nil, step{Do: doInit}, text("Report."), step{Do: doResult})
	if o := k.investigate(t.Context(), "prompt"); o.err != nil {
		t.Fatal(o.err)
	}
	got := k.seen("start")[0]
	var set []string
	for _, e := range got.Env {
		name, _, _ := strings.Cut(e, "=")
		set = append(set, name)
	}
	slices.Sort(set)
	if want := []string{"CLAUDE_CONFIG_DIR", "HOME", "OPS_COPILOT_RUN_TOKEN", "PATH", "TMPDIR"}; !slices.Equal(set, want) {
		t.Errorf("the environment holds %q, want exactly %q", set, want)
	}
	for name, want := range map[string]string{
		"HOME": k.home, "PATH": "/usr/local/bin:/usr/bin:/bin", "CLAUDE_CONFIG_DIR": k.credentials,
		"TMPDIR": filepath.Join(filepath.Dir(got.Dir), "tmp"),
	} {
		if v := got.env(name); v != want {
			t.Errorf("%s = %q, want %q", name, v, want)
		}
	}
	if filepath.Dir(filepath.Dir(got.Dir)) != k.credentials {
		t.Errorf("the working directory %q is not inside a run's directory of %q", got.Dir, k.credentials)
	}
}
