package claudecli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// tokenVariable is the environment variable that holds the run token, the
// only place it is in.
const tokenVariable = "OPS_COPILOT_RUN_TOKEN" //nolint:gosec // G101: the name of a variable, not a credential

// childPath is the PATH of the CLI.
const childPath = "/usr/local/bin:/usr/bin:/bin"

// settings is the --settings of the CLI (ADR 0029 decision 2): no traffic the
// run does not need, every tool sent to the model at once, and, by the deny
// rule, no file read for an @ in the prompt.
const settings = `{"env":{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1","DISABLE_TELEMETRY":"1","ENABLE_TOOL_SEARCH":"false"},"permissions":{"deny":["Read"]}}`

// errToolName says that a tool cannot be named in --allowed-tools, where a
// comma, a space or a bracket would change what is allowed.
var errToolName = fmt.Errorf("claudecli: a tool has a name the CLI cannot be given: %w", investigations.ErrPermanent)

// mcpConfig returns the --mcp-config of the CLI: the one server ops at
// endpoint. The CLI fills in the token from its environment.
func mcpConfig(endpoint string) (string, error) {
	type server struct {
		Type    string            `json:"type"`
		URL     string            `json:"url"`
		Headers map[string]string `json:"headers"`
	}
	raw, err := json.Marshal(map[string]map[string]server{"mcpServers": {serverName: {
		Type: "http", URL: endpoint, Headers: map[string]string{"Authorization": "Bearer ${" + tokenVariable + "}"},
	}}})
	if err != nil {
		return "", errors.New("claudecli: the MCP configuration cannot be written")
	}
	return string(raw), nil
}

// arguments returns the arguments of the CLI for req, exactly those of ADR
// 0029 decision 2, with tools as the only ones allowed.
func (a *Adapter) arguments(req investigations.Request, tools []investigator.ToolInfo) ([]string, error) {
	allowed := make([]string, 0, len(tools))
	for _, tool := range tools {
		if !validToolName(tool.Name) {
			return nil, errToolName
		}
		allowed = append(allowed, toolPrefix+tool.Name)
	}
	return []string{
		"-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--model", req.Model, "--system-prompt", req.System,
		"--tools", "",
		"--allowed-tools", strings.Join(allowed, ","),
		"--permission-mode", "dontAsk",
		"--strict-mcp-config", "--mcp-config", a.mcpConfig,
		"--setting-sources", "",
		"--settings", settings,
		"--disable-slash-commands", "--no-session-persistence",
	}, nil
}

// validToolName reports whether name is made of A-Z, a-z, 0-9, _ and - only.
func validToolName(name string) bool {
	for _, c := range []byte(name) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return name != ""
}

// environment returns the whole environment of the CLI (ADR 0029 decision 3).
// Nothing of the server's own is in it.
func (a *Adapter) environment(dir runDir, token string) []string {
	return []string{
		"HOME=" + a.home,
		"PATH=" + childPath,
		"CLAUDE_CONFIG_DIR=" + dir.config,
		tokenVariable + "=" + token,
		"TMPDIR=" + dir.tmp,
	}
}
