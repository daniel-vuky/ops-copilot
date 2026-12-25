package deploytest

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// deployDir is deploy/ as seen from this package's directory, where go test
// runs the tests.
const deployDir = "../../deploy"

// envLinePattern is a variable of the env template, set or commented out. A
// comment in prose starts with "# ", so it never matches.
var envLinePattern = regexp.MustCompile(`^(#?)([A-Z][A-Z0-9_]*)=(.*)$`)

// envEntry is one variable of the env template.
type envEntry struct {
	key, value string
	commented  bool
	// note is the block of comment lines right above the variable.
	note string
}

// proxyVars are the variables of the template that Go's HTTP client reads,
// not config.Load.
var proxyVars = []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"}

// secretVars are the variables config.Load returns as a config.Secret.
var secretVars = []string{
	"GOOGLE_CLIENT_SECRET",
	"SMTP_PASSWORD",
	"GOOGLE_CHAT_WEBHOOK_URL",
	"NEW_RELIC_USER_API_KEY",
	"COMPANY_MCP_TOKEN",
	"ANTHROPIC_API_KEY",
}

// noDefaultVars are the commented variables that have no default to show, so
// the template leaves them empty. Every other one must show its default.
var noDefaultVars = []string{
	"ADMIN_EMAILS", "TRUSTED_IP_HEADER",
	"SMTP_HOST", "SMTP_USERNAME", "SMTP_PASSWORD", "SMTP_FROM",
	"GOOGLE_CHAT_WEBHOOK_URL",
	"NEW_RELIC_USER_API_KEY", "NEW_RELIC_ACCOUNT_ID",
	"COMPANY_MCP_URL", "COMPANY_MCP_TOKEN", "COMPANY_MCP_TOOLS", "COMPANY_MCP_REPO_ARG",
	"INVESTIGATOR", "ANTHROPIC_API_KEY",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
}

// groupVars are the variables with a default that config.Load refuses unless
// the rest of their group is set.
var groupVars = []string{"SMTP_TLS", "SMTP_PORT", "NEW_RELIC_REGION"}

// readDeployFile returns the content of a file under deploy/.
func readDeployFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(deployDir, name)) //nolint:gosec // G304: a fixed name under deploy/
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// envTemplate returns the variables of deploy/.env.example in file order.
func envTemplate(t *testing.T) []envEntry {
	t.Helper()
	var (
		entries []envEntry
		note    []string
	)
	for line := range strings.Lines(readDeployFile(t, ".env.example")) {
		line = strings.TrimSuffix(line, "\n")
		if m := envLinePattern.FindStringSubmatch(line); m != nil {
			entries = append(entries, envEntry{
				key: m[2], value: m[3], commented: m[1] == "#",
				note: strings.Join(note, "\n"),
			})
			note = nil
			continue
		}
		if strings.HasPrefix(line, "#") {
			note = append(note, line)
		} else {
			note = nil
		}
	}
	return entries
}

// requiredEnv returns the smallest environment config.Load accepts.
func requiredEnv() map[string]string {
	return map[string]string{
		"PUBLIC_URL":           "https://ops.example.org",
		"GOOGLE_CLIENT_ID":     "test-client-id",
		"GOOGLE_CLIENT_SECRET": "test-client-secret",
		"ALLOWED_EMAILS":       "admin@example.org",
	}
}

// load runs config.Load on env and fails the test when it is refused.
func load(t *testing.T, env map[string]string) config.Config {
	t.Helper()
	cfg, err := config.Load(func(name string) string { return env[name] })
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

func TestEnvTemplateListsEveryVariable(t *testing.T) {
	want := map[string]bool{}
	if _, err := config.Load(func(name string) string {
		want[name] = true
		return ""
	}); err == nil {
		t.Fatal("config.Load accepted an empty environment")
	}
	for _, name := range proxyVars {
		want[name] = true
	}

	got := map[string]int{}
	for _, e := range envTemplate(t) {
		got[e.key]++
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got[name] != 1 {
			t.Errorf("%s appears %d times in .env.example, want once", name, got[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if !want[name] {
			t.Errorf("%s is in .env.example, but the binary does not read it", name)
		}
	}
}

func TestEnvTemplateDefaults(t *testing.T) {
	defaults, inGroup := map[string]string{}, map[string]string{}
	var empty []string
	for _, e := range envTemplate(t) {
		switch {
		case !e.commented:
		case e.value == "":
			empty = append(empty, e.key)
		case slices.Contains(groupVars, e.key):
			inGroup[e.key] = e.value
		default:
			defaults[e.key] = e.value
		}
	}

	// An empty value would load as the default too, and so hide a default
	// that the template does not show.
	if got, want := slices.Sorted(slices.Values(empty)), slices.Sorted(slices.Values(noDefaultVars)); !slices.Equal(got, want) {
		t.Errorf("commented variables with no value = %v, want %v", got, want)
	}

	t.Run("on their own", func(t *testing.T) {
		checkDefaults(t, requiredEnv(), defaults)
	})
	t.Run("in a group", func(t *testing.T) {
		env := requiredEnv()
		env["SMTP_HOST"] = "mail.example.org"
		env["SMTP_FROM"] = "ops@example.org"
		env["NEW_RELIC_USER_API_KEY"] = "NRAK-" + strings.Repeat("A", 27)
		env["NEW_RELIC_ACCOUNT_ID"] = "1"
		checkDefaults(t, env, inGroup)
	})
}

// checkDefaults adds each variable of shown to env on its own and fails when
// that changes the configuration, so a value shown is the default.
func checkDefaults(t *testing.T, env, shown map[string]string) {
	t.Helper()
	want := load(t, env)
	for _, name := range slices.Sorted(maps.Keys(shown)) {
		with := maps.Clone(env)
		with[name] = shown[name]
		got, err := config.Load(func(n string) string { return with[n] })
		if err != nil {
			t.Errorf("%s=%s: config.Load: %v", name, shown[name], err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s=%s in .env.example is not the default", name, shown[name])
		}
	}
	// All of them at once, as when an admin uncomments every line.
	maps.Copy(env, shown)
	if got := load(t, env); !reflect.DeepEqual(got, want) {
		t.Error("the values shown in .env.example, set together, are not the defaults")
	}
}

func TestEnvTemplateHoldsNoValueToFill(t *testing.T) {
	var set []string
	for line := range strings.Lines(readDeployFile(t, ".env.example")) {
		line = strings.TrimSuffix(line, "\n")
		if line != "" && !strings.HasPrefix(line, "#") {
			set = append(set, line)
		}
	}
	want := []string{
		"PUBLIC_URL=", "GOOGLE_CLIENT_ID=", "GOOGLE_CLIENT_SECRET=",
		"ALLOWED_EMAILS=", "ALLOWED_DOMAINS=",
	}
	if !slices.Equal(set, want) {
		t.Errorf("lines that are not comments = %q, want %q", set, want)
	}

	entries := map[string]envEntry{}
	for _, e := range envTemplate(t) {
		entries[e.key] = e
	}

	admin, ok := entries["ADMIN_EMAILS"]
	if !ok || !admin.commented || admin.value != "" {
		t.Error("ADMIN_EMAILS must be commented out and empty")
	}
	if !strings.Contains(admin.note, "Settings") || !strings.Contains(admin.note, "admin") {
		t.Errorf("the note on ADMIN_EMAILS must say that Settings needs an admin, got %q", admin.note)
	}

	for _, name := range []string{"DATA_DIR", "LISTEN_ADDR"} {
		if note := entries[name].note; !strings.Contains(note, "compose.yaml") {
			t.Errorf("the note on %s must say that compose.yaml fixes it, got %q", name, note)
		}
	}
	if !strings.Contains(readDeployFile(t, ".env.example"), "Never set MCPGODEBUG") {
		t.Error("the template must say that MCPGODEBUG stays unset")
	}

	_, proxy, _ := strings.Cut(readDeployFile(t, ".env.example"), "# --- Outbound proxy")
	if !strings.Contains(proxy, "Claude CLI") || !strings.Contains(proxy, "INVESTIGATOR=cli") {
		t.Error("the proxy section must say that the Claude CLI does not use the proxy, so INVESTIGATOR=cli needs a direct route")
	}

	for _, name := range append([]string{"COMPANY_MCP_URL", "NEW_RELIC_ACCOUNT_ID"}, secretVars...) {
		if e, ok := entries[name]; !ok || e.value != "" {
			t.Errorf("%s must be listed with no value", name)
		}
	}

	secrets := 0
	for field := range reflect.TypeFor[config.Config]().Fields() {
		if field.Type == reflect.TypeFor[config.Secret]() {
			secrets++
		}
	}
	if secrets != len(secretVars) {
		t.Errorf("config.Config has %d Secret fields and secretVars %d names: add the new variable", secrets, len(secretVars))
	}
}

// settingLines returns the lines of a compose file or unit without
// indentation, blank lines and comment lines, with a newline around each, so
// "\nfoo\n" finds a whole line.
func settingLines(content string) string {
	var b strings.Builder
	b.WriteByte('\n')
	for line := range strings.Lines(content) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

func TestComposeFile(t *testing.T) {
	content := readDeployFile(t, "compose.yaml")

	var services []string
	section := ""
	for line := range strings.Lines(content) {
		line = strings.TrimRight(line, " \n")
		text := strings.TrimLeft(line, " ")
		if text == "" || text[0] == '#' {
			continue
		}
		switch len(line) - len(text) {
		case 0:
			section = text
		case 2:
			if section == "services:" {
				services = append(services, text)
			}
		}
	}
	if !slices.Equal(services, []string{"ops-copilot:"}) {
		t.Errorf("services = %q, want only ops-copilot", services)
	}

	settings := settingLines(content)
	for _, want := range []string{
		"name: ops-copilot",
		"container_name: ops-copilot",
		"image: ${OPS_COPILOT_IMAGE:?run update.sh first}",
		"restart: unless-stopped",
		"env_file:\n- path: ops-copilot.env\nformat: raw",
		"DATA_DIR: /data",
		`LISTEN_ADDR: ":8080"`,
		"ports:\n- \"${OPS_COPILOT_BIND:-127.0.0.1:8080}:8080\"",
		"read_only: true",
		// ./data:/data and ./claude:/home/ops-copilot/.claude in the long
		// form, the only one that can stop Docker from making a directory
		// owned by root. Nothing follows them, so there is no third mount.
		"volumes:\n- type: bind\nsource: ./data\ntarget: /data\nbind:\ncreate_host_path: false\n" +
			"- type: bind\nsource: ./claude\ntarget: /home/ops-copilot/.claude\nbind:\ncreate_host_path: false\ncap_drop:",
		"cap_drop:\n- ALL",
		"security_opt:\n- no-new-privileges:true",
		"driver: json-file\noptions:\nmax-size: 10m\nmax-file: \"5\"",
	} {
		if !strings.Contains(settings, "\n"+want+"\n") {
			t.Errorf("compose.yaml lacks:\n%s", want)
		}
	}
	for _, bad := range []string{"stop_grace_period", "cap_add", "privileged:", "tmpfs", "init:"} {
		if strings.Contains(settings, bad) {
			t.Errorf("compose.yaml must not set %s", bad)
		}
	}
}

func TestUnits(t *testing.T) {
	tests := []struct {
		name      string
		want, bad []string
	}{
		{
			name: "ops-copilot-update.timer",
			want: []string{"[Timer]", "OnCalendar=*:0/5", "[Install]", "WantedBy=timers.target"},
		},
		{
			name: "ops-copilot-update.service",
			want: []string{
				"Requires=docker.service",
				"[Service]",
				"Type=oneshot",
				"ExecStart=@DIR@/update.sh",
				"TimeoutStartSec=15min",
			},
			// It runs as root with the environment systemd gives it, and only
			// the timer is enabled.
			bad: []string{"Environment", "PassEnvironment", "User=", "[Install]"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := settingLines(readDeployFile(t, filepath.Join("systemd", tt.name)))
			for _, want := range tt.want {
				if !strings.Contains(settings, "\n"+want+"\n") {
					t.Errorf("no line %q", want)
				}
			}
			for _, bad := range tt.bad {
				if strings.Contains(settings, "\n"+bad) {
					t.Errorf("a line starts with %q", bad)
				}
			}
		})
	}

	service := settingLines(readDeployFile(t, "systemd/ops-copilot-update.service"))
	if !regexp.MustCompile(`\nAfter=(.* )?docker\.service( .*)?\n`).MatchString(service) {
		t.Error("the service must be ordered After= docker.service")
	}
}
