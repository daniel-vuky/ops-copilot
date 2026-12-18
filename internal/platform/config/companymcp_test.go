package config_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// The company MCP variables and made-up values for them (ADR 0023 decision 2).
const (
	mcpURLVar     = "COMPANY_MCP_URL"
	mcpTokenVar   = "COMPANY_MCP_TOKEN" //nolint:gosec // G101: a variable name, not a credential
	mcpToolsVar   = "COMPANY_MCP_TOOLS"
	mcpRepoArgVar = "COMPANY_MCP_REPO_ARG"

	validMCPURL     = "https://mcp.example.com/code/mcp"
	validMCPRepoArg = "repo_name"

	// mcpMarker is inside a value of every rejected case that has room for
	// it: no error may hold it.
	mcpMarker = "Mark3r"
)

// The fixed errors of the company MCP variables.
const (
	mcpURLMissing     = mcpURLVar + ": is required when another COMPANY_MCP_ variable is set"
	mcpTokenMissing   = mcpTokenVar + ": is required when another COMPANY_MCP_ variable is set"
	mcpRepoArgMissing = mcpRepoArgVar + ": is required when COMPANY_MCP_TOOLS is not empty"
	mcpURLBad         = mcpURLVar + ": must be an https URL of at most 2048 printable ASCII characters: " +
		"https://host[:port][/path] with no query, fragment or user info"
	mcpTokenBad = mcpTokenVar + ": must be 16 to 4096 printable ASCII characters with no whitespace"
	mcpToolsBad = mcpToolsVar + ": must be a comma-separated list of at most 20 different tool names, " +
		"each 1 to 40 ASCII letters, digits, underscores or hyphens"
	mcpRepoArgBad = mcpRepoArgVar + ": must be 1 to 64 ASCII letters, digits, underscores or hyphens"
)

// mcpToken returns a made-up token of n characters that starts with the
// marker.
func mcpToken(n int) string {
	return mcpMarker + strings.Repeat("x", n-len(mcpMarker))
}

// mcpToolNames returns n different tool names as COMPANY_MCP_TOOLS lists
// them.
func mcpToolNames(n int) string {
	names := make([]string, 0, n)
	for i := range n {
		names = append(names, fmt.Sprintf("%s_%02d", mcpMarker, i))
	}
	return strings.Join(names, ",")
}

// companyMCPEnv returns the four variables, all valid, with over in place of
// the values it holds. Setting a variable to "" in over leaves it unset.
func companyMCPEnv(over map[string]string) map[string]string {
	out := map[string]string{
		mcpURLVar:     validMCPURL,
		mcpTokenVar:   mcpToken(16),
		mcpToolsVar:   "read_file",
		mcpRepoArgVar: validMCPRepoArg,
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

func TestLoadCompanyMCPUnset(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(nil)))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if cfg.CompanyMCPConfigured() {
		t.Error("CompanyMCPConfigured() = true, want false")
	}
	if cfg.CompanyMCPTokenSet() {
		t.Error("CompanyMCPTokenSet() = true, want false")
	}
	if cfg.CompanyMCPURL != "" || cfg.CompanyMCPToken != (config.Secret{}) ||
		cfg.CompanyMCPTools != nil || cfg.CompanyMCPRepoArg != "" {
		t.Errorf("company MCP fields set with no COMPANY_MCP_ variable: %+v", cfg)
	}
}

func TestLoadCompanyMCPAccepted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		token       string
		tools       string
		repoArg     string
		wantTools   []string
		wantRepoArg string
	}{
		{name: "URL and token alone", token: mcpToken(16)},
		{name: "longest token", token: mcpToken(4096)},
		{name: "token with the first and last printable characters", token: "!" + mcpToken(16) + "~"},
		{name: "blank tools mean none", token: mcpToken(16), tools: " \t "},
		{name: "argument without tools", token: mcpToken(16), repoArg: "repo", wantRepoArg: "repo"},
		{
			name: "tools and argument", token: mcpToken(16), tools: "search-code,Read_File2", repoArg: "Repo-name_1",
			wantTools: []string{"Read_File2", "search-code"}, wantRepoArg: "Repo-name_1",
		},
		{
			name: "spaces around names trimmed", token: mcpToken(16), tools: " a , b ", repoArg: "r",
			wantTools: []string{"a", "b"}, wantRepoArg: "r",
		},
		{
			name: "names that differ in case", token: mcpToken(16), tools: "read,Read", repoArg: "r",
			wantTools: []string{"Read", "read"}, wantRepoArg: "r",
		},
		{
			name: "longest name and argument", token: mcpToken(16),
			tools: strings.Repeat("t", 40), repoArg: strings.Repeat("r", 64),
			wantTools: []string{strings.Repeat("t", 40)}, wantRepoArg: strings.Repeat("r", 64),
		},
		{
			name: "most names", token: mcpToken(16), tools: mcpToolNames(20), repoArg: "r",
			wantTools: strings.Split(mcpToolNames(20), ","), wantRepoArg: "r",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{
				mcpURLVar: validMCPURL, mcpTokenVar: tt.token, mcpToolsVar: tt.tools, mcpRepoArgVar: tt.repoArg,
			})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if !cfg.CompanyMCPConfigured() {
				t.Error("CompanyMCPConfigured() = false, want true")
			}
			if !cfg.CompanyMCPTokenSet() {
				t.Error("CompanyMCPTokenSet() = false, want true")
			}
			if cfg.CompanyMCPURL != validMCPURL {
				t.Errorf("CompanyMCPURL = %q, want %q", cfg.CompanyMCPURL, validMCPURL)
			}
			if got := cfg.CompanyMCPToken.Reveal(); got != tt.token {
				t.Errorf("CompanyMCPToken = %q, want %q", got, tt.token)
			}
			if !slices.Equal(cfg.CompanyMCPTools, tt.wantTools) || (cfg.CompanyMCPTools == nil) != (tt.wantTools == nil) {
				t.Errorf("CompanyMCPTools = %#v, want %#v", cfg.CompanyMCPTools, tt.wantTools)
			}
			if cfg.CompanyMCPRepoArg != tt.wantRepoArg {
				t.Errorf("CompanyMCPRepoArg = %q, want %q", cfg.CompanyMCPRepoArg, tt.wantRepoArg)
			}
		})
	}
}

func TestLoadCompanyMCPURLAccepted(t *testing.T) {
	t.Parallel()

	longest := "https://mcp.example.com/"
	longest += strings.Repeat("p", 2048-len(longest))
	tests := []struct {
		name, in, want string
	}{
		{"host only", "https://mcp.example.com", "https://mcp.example.com"},
		{"port", "https://mcp.example.com:8443", "https://mcp.example.com:8443"},
		{"default port kept", "https://mcp.example.com:443/mcp", "https://mcp.example.com:443/mcp"},
		{"path", "https://mcp.example.com/code/mcp", "https://mcp.example.com/code/mcp"},
		{"trailing slash kept", "https://mcp.example.com/mcp/", "https://mcp.example.com/mcp/"},
		{"root slash kept", "https://mcp.example.com/", "https://mcp.example.com/"},
		{"escaped path kept", "https://mcp.example.com/a%2Fb%20c", "https://mcp.example.com/a%2Fb%20c"},
		{"host lower-cased, path not", "HTTPS://MCP.Example.com:8443/Code/MCP", "https://mcp.example.com:8443/Code/MCP"},
		{"IPv6 literal", "https://[2001:db8::1]:8443/mcp", "https://[2001:db8::1]:8443/mcp"},
		{"upper-case IPv6 literal", "https://[2001:DB8::A]/mcp", "https://[2001:db8::a]/mcp"},
		{"IPv4 address", "https://192.0.2.10/mcp", "https://192.0.2.10/mcp"},
		{"longest", longest, longest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(companyMCPEnv(map[string]string{mcpURLVar: tt.in}))))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.CompanyMCPURL != tt.want {
				t.Errorf("CompanyMCPURL = %q, want %q", cfg.CompanyMCPURL, tt.want)
			}
		})
	}
}

// TestLoadCompanyMCPRejected compares each error with its fixed phrase, so no
// part of a value can be in it, and checks that nothing else is reported.
func TestLoadCompanyMCPRejected(t *testing.T) {
	t.Parallel()

	only := func(k, v string) map[string]string { return map[string]string{k: v} }
	with := func(k, v string) map[string]string { return companyMCPEnv(map[string]string{k: v}) }
	url := func(v string) map[string]string { return with(mcpURLVar, v) }
	token := func(v string) map[string]string { return with(mcpTokenVar, v) }
	tools := func(v string) map[string]string { return with(mcpToolsVar, v) }
	repoArg := func(v string) map[string]string { return with(mcpRepoArgVar, v) }

	tooLong := "https://mcp.example.com/" + mcpMarker
	tooLong += strings.Repeat("p", 2049-len(tooLong))

	tests := []struct {
		name string
		env  map[string]string
		want []string // the whole error, line by line
	}{
		{"URL alone", only(mcpURLVar, validMCPURL), []string{mcpTokenMissing}},
		{"token alone", only(mcpTokenVar, mcpToken(16)), []string{mcpURLMissing}},
		{"tools alone", only(mcpToolsVar, mcpMarker), []string{mcpURLMissing, mcpTokenMissing, mcpRepoArgMissing}},
		{"blank tools alone", only(mcpToolsVar, " "), []string{mcpURLMissing, mcpTokenMissing}},
		{"argument alone", only(mcpRepoArgVar, mcpMarker), []string{mcpURLMissing, mcpTokenMissing}},
		{"no URL", url(""), []string{mcpURLMissing}},
		{"no token", token(""), []string{mcpTokenMissing}},
		{"tools without argument", repoArg(""), []string{mcpRepoArgMissing}},

		{"URL with http", url("http://mcp.example.com/" + mcpMarker), []string{mcpURLBad}},
		{"URL without scheme", url("mcp.example.com/" + mcpMarker), []string{mcpURLBad}},
		{"URL without slashes", url("https:mcp.example.com/" + mcpMarker), []string{mcpURLBad}},
		{"URL without host", url("https:///" + mcpMarker), []string{mcpURLBad}},
		{"URL with port alone", url("https://:8443/" + mcpMarker), []string{mcpURLBad}},
		{"URL with empty port", url("https://mcp.example.com:/" + mcpMarker), []string{mcpURLBad}},
		{"URL with port 0", url("https://mcp.example.com:0/" + mcpMarker), []string{mcpURLBad}},
		{"URL with port above the limit", url("https://mcp.example.com:65536/" + mcpMarker), []string{mcpURLBad}},
		{"URL with zero-led port", url("https://mcp.example.com:0443/" + mcpMarker), []string{mcpURLBad}},
		{"URL with user", url("https://" + mcpMarker + "@mcp.example.com"), []string{mcpURLBad}},
		{"URL with user and password", url("https://u:" + mcpMarker + "@mcp.example.com"), []string{mcpURLBad}},
		{"URL with empty user", url("https://@mcp.example.com/" + mcpMarker), []string{mcpURLBad}},
		{"URL with query", url("https://mcp.example.com/mcp?key=" + mcpMarker), []string{mcpURLBad}},
		{"URL with empty query", url("https://mcp.example.com/" + mcpMarker + "?"), []string{mcpURLBad}},
		{"URL with fragment", url("https://mcp.example.com/mcp#" + mcpMarker), []string{mcpURLBad}},
		{"URL with empty fragment", url("https://mcp.example.com/" + mcpMarker + "#"), []string{mcpURLBad}},
		{"URL with control character", url("https://mcp.example.com/\x01" + mcpMarker), []string{mcpURLBad}},
		{"URL with trailing newline", url("https://mcp.example.com/" + mcpMarker + "\n"), []string{mcpURLBad}},
		{"URL with leading blank", url(" https://mcp.example.com/" + mcpMarker), []string{mcpURLBad}},
		{"URL with blank in path", url("https://mcp.example.com/a " + mcpMarker), []string{mcpURLBad}},
		{"URL with no-break space in path", url("https://mcp.example.com/a\u00a0" + mcpMarker), []string{mcpURLBad}},
		{"URL with bad escape", url("https://mcp.example.com/%zz" + mcpMarker), []string{mcpURLBad}},
		{"URL with bad host", url("https://mcp_" + mcpMarker + ".example.com"), []string{mcpURLBad}},
		{"URL with IPv6 zone", url("https://[fe80::1%25" + mcpMarker + "]/mcp"), []string{mcpURLBad}},
		{"URL over 2048 bytes", url(tooLong), []string{mcpURLBad}},

		{"token of 15 characters", token(mcpToken(15)), []string{mcpTokenBad}},
		{"token of 4097 characters", token(mcpToken(4097)), []string{mcpTokenBad}},
		{"token with inner blank", token(mcpToken(16) + " " + mcpToken(16)), []string{mcpTokenBad}},
		{"token with trailing blank", token(mcpToken(16) + " "), []string{mcpTokenBad}},
		{"token with tab", token(mcpToken(16) + "\t" + mcpToken(16)), []string{mcpTokenBad}},
		{"token with trailing newline", token(mcpToken(16) + "\n"), []string{mcpTokenBad}},
		{"token with non-ASCII letter", token(mcpToken(16) + "é"), []string{mcpTokenBad}},
		{"token with DEL", token(mcpToken(16) + "\x7f"), []string{mcpTokenBad}},

		{"tools with empty entry", tools(mcpMarker + ",,b"), []string{mcpToolsBad}},
		{"tools with trailing comma", tools(mcpMarker + ","), []string{mcpToolsBad}},
		{"tools of one comma", tools(","), []string{mcpToolsBad}},
		{"tools with repeated name", tools(mcpMarker + ",b," + mcpMarker), []string{mcpToolsBad}},
		{"tools with repeated name after trimming", tools(mcpMarker + ", " + mcpMarker), []string{mcpToolsBad}},
		{"tool name of 41 characters", tools(mcpToken(41)), []string{mcpToolsBad}},
		{"tool name with dot", tools(mcpMarker + ".read"), []string{mcpToolsBad}},
		{"tool name with slash", tools(mcpMarker + "/read"), []string{mcpToolsBad}},
		{"tool name with inner blank", tools(mcpMarker + " read"), []string{mcpToolsBad}},
		{"tool name with non-ASCII letter", tools(mcpMarker + "é"), []string{mcpToolsBad}},
		{"21 tool names", tools(mcpToolNames(21)), []string{mcpToolsBad}},

		{"argument of 65 characters", repoArg(mcpToken(65)), []string{mcpRepoArgBad}},
		{"argument with dot", repoArg(mcpMarker + ".name"), []string{mcpRepoArgBad}},
		{"argument with inner blank", repoArg(mcpMarker + " name"), []string{mcpRepoArgBad}},
		{"argument with trailing newline", repoArg(mcpMarker + "\n"), []string{mcpRepoArgBad}},
		{"argument blank", repoArg(" "), []string{mcpRepoArgBad}},
		{
			"bad argument without tools",
			companyMCPEnv(map[string]string{mcpToolsVar: "", mcpRepoArgVar: mcpMarker + ".name"}),
			[]string{mcpRepoArgBad},
		},

		{
			"bad tools without argument",
			companyMCPEnv(map[string]string{mcpToolsVar: mcpMarker + ",", mcpRepoArgVar: ""}),
			[]string{mcpToolsBad, mcpRepoArgMissing},
		},
		{
			"all bad, after NEW_RELIC_REGION",
			map[string]string{
				nrKeyVar: validNRKey, nrAccountVar: validNRAccount, nrRegionVar: "mars",
				mcpURLVar:     "http://mcp.example.com/" + mcpMarker,
				mcpTokenVar:   mcpMarker,
				mcpToolsVar:   mcpMarker + ".read",
				mcpRepoArgVar: mcpMarker + ".name",
			},
			[]string{nrRegionBad, mcpURLBad, mcpTokenBad, mcpToolsBad, mcpRepoArgBad},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(tt.env)))
			if err == nil {
				t.Fatal("Load: want an error, got nil")
			}
			if want := strings.Join(tt.want, "\n"); err.Error() != want {
				t.Errorf("error = %q, want the fixed text %q", err, want)
			}
			if strings.Contains(err.Error(), mcpMarker) {
				t.Errorf("error %q holds a value", err)
			}
			for _, line := range tt.want {
				name, _, _ := strings.Cut(line, ":")
				if varError(err, name) == nil {
					t.Errorf("error %q has no *VarError for %s", err, name)
				}
			}
			if cfg.CompanyMCPConfigured() {
				t.Error("CompanyMCPConfigured() = true after an error, want false")
			}
		})
	}
}

func TestCompanyMCPTokenSet(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		token config.Secret
		want  bool
	}{
		{"zero Secret", config.Secret{}, false},
		{"empty value", config.NewSecret(""), false},
		{"value", config.NewSecret(mcpToken(16)), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := config.Config{CompanyMCPToken: tt.token}
			if got := cfg.CompanyMCPTokenSet(); got != tt.want {
				t.Errorf("CompanyMCPTokenSet() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCompanyMCPNeverPrinted checks that the token never comes out of the
// configuration through fmt, JSON or LogAttrs, and that LogAttrs says only
// whether the company MCP is configured and how many tools are allowed.
func TestCompanyMCPNeverPrinted(t *testing.T) {
	t.Parallel()

	token := mcpToken(40)
	cfg, err := config.Load(env(withRequired(companyMCPEnv(map[string]string{
		mcpTokenVar: token, mcpToolsVar: "read_file,search_code",
	}))))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	jsonCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal(cfg): %v", err)
	}
	var logLine bytes.Buffer
	slog.New(slog.NewJSONHandler(&logLine, nil)).LogAttrs(t.Context(), slog.LevelInfo,
		"config loaded", cfg.LogAttrs()...)

	outputs := map[string]string{
		"fmt":      fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg),
		"json":     string(jsonCfg),
		"log line": logLine.String(),
	}
	for name, out := range outputs {
		if strings.Contains(out, token) {
			t.Errorf("%s output holds the company MCP token: %s", name, out)
		}
	}
	for _, v := range []string{"mcp.example.com", "read_file", "search_code", validMCPRepoArg} {
		if strings.Contains(logLine.String(), v) {
			t.Errorf("log line holds %q: %s", v, logLine.String())
		}
	}

	got := map[string]string{}
	for _, a := range cfg.LogAttrs() {
		if strings.Contains(a.Key, "company_mcp") {
			got[a.Key] = a.Value.String()
		}
	}
	if len(got) != 2 || got["company_mcp_configured"] != "true" || got["company_mcp_tools"] != "2" {
		t.Errorf("company MCP attributes = %v, want company_mcp_configured true and company_mcp_tools 2", got)
	}
}
