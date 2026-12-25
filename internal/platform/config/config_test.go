package config_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

const (
	validURL        = "https://ops.example.test"
	publicURLReason = "must be an https origin: https://host[:port] with no path, query, fragment or user info"
)

// env returns a getenv function backed by m.
func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// Valid example values for the required variables.
const (
	validClientID     = "123-abc.apps.googleusercontent.example"
	validClientSecret = "example-client-secret-value"
	validEmails       = "owner@example.com"
)

// withRequired returns m plus a valid value for every required variable that
// m does not set. Setting a variable to "" in m leaves it unset.
func withRequired(m map[string]string) map[string]string {
	out := map[string]string{
		"PUBLIC_URL":           validURL,
		"GOOGLE_CLIENT_ID":     validClientID,
		"GOOGLE_CLIENT_SECRET": validClientSecret,
		"ALLOWED_EMAILS":       validEmails,
	}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// varError returns the *VarError for name inside err, or nil.
func varError(err error, name string) *config.VarError {
	var joined interface{ Unwrap() []error }
	if errors.As(err, &joined) {
		for _, e := range joined.Unwrap() {
			if ve := varError(e, name); ve != nil {
				return ve
			}
		}
		return nil
	}
	var ve *config.VarError
	if errors.As(err, &ve) && ve.Name == name {
		return ve
	}
	return nil
}

func TestLoadDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(nil)))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if cfg.PublicURL != validURL {
		t.Errorf("PublicURL = %q, want %q", cfg.PublicURL, validURL)
	}
	if cfg.DisplayTZ != "Asia/Ho_Chi_Minh" {
		t.Errorf("DisplayTZ = %q, want Asia/Ho_Chi_Minh", cfg.DisplayTZ)
	}
	if cfg.DisplayLocation == nil || cfg.DisplayLocation.String() != "Asia/Ho_Chi_Minh" {
		t.Errorf("DisplayLocation = %v, want Asia/Ho_Chi_Minh", cfg.DisplayLocation)
	}
	if cfg.ListenAddr != ":8080" {
		t.Errorf("ListenAddr = %q, want :8080", cfg.ListenAddr)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want %v", cfg.LogLevel, slog.LevelInfo)
	}
	if cfg.DataDir != "/data" {
		t.Errorf("DataDir = %q, want /data", cfg.DataDir)
	}
	if len(cfg.AllowedDomains) != 0 {
		t.Errorf("AllowedDomains = %q, want none", cfg.AllowedDomains)
	}
	if len(cfg.AdminEmails) != 0 {
		t.Errorf("AdminEmails = %q, want none", cfg.AdminEmails)
	}
	if cfg.TrustedIPHeader != "" {
		t.Errorf("TrustedIPHeader = %q, want empty", cfg.TrustedIPHeader)
	}
	if cfg.DocumentMaxFileBytes != 20<<20 {
		t.Errorf("DocumentMaxFileBytes = %d, want %d", cfg.DocumentMaxFileBytes, 20<<20)
	}
	if cfg.DocumentMaxTotalBytes != 200<<20 {
		t.Errorf("DocumentMaxTotalBytes = %d, want %d", cfg.DocumentMaxTotalBytes, 200<<20)
	}
	if cfg.StackMaxFileBytes != 10<<20 {
		t.Errorf("StackMaxFileBytes = %d, want %d", cfg.StackMaxFileBytes, 10<<20)
	}
	if !cfg.ZeroWireEnabled {
		t.Error("ZeroWireEnabled = false, want true")
	}
	if cfg.InvestigationRetentionDays != 90 {
		t.Errorf("InvestigationRetentionDays = %d, want 90", cfg.InvestigationRetentionDays)
	}
	if cfg.WebhookPayloadRetentionDays != 30 {
		t.Errorf("WebhookPayloadRetentionDays = %d, want 30", cfg.WebhookPayloadRetentionDays)
	}
	if cfg.TokenRetentionDays != 30 {
		t.Errorf("TokenRetentionDays = %d, want 30", cfg.TokenRetentionDays)
	}
}

func TestLoadPublicURLAccepted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in, want string
	}{
		{"https://ops.example.test", "https://ops.example.test"},
		{"https://ops.example.test/", "https://ops.example.test"},
		{"https://ops.example.test:8443", "https://ops.example.test:8443"},
		{"HTTPS://Ops.Example.Test", "https://ops.example.test"},
		{"https://ops.example.test:443", "https://ops.example.test"},
		{"https://ops.example.test:443/", "https://ops.example.test"},
		{"https://xn--fiq228c.test", "https://xn--fiq228c.test"},
		{"https://[::1]:8443", "https://[::1]:8443"},
		{"https://[::1]:443", "https://[::1]"},
		{"https://192.0.2.10", "https://192.0.2.10"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"PUBLIC_URL": tt.in})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.PublicURL != tt.want {
				t.Errorf("PublicURL = %q, want %q", cfg.PublicURL, tt.want)
			}
		})
	}
}

func TestLoadPublicURLRejected(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, in string
	}{
		{"missing", ""},
		{"http scheme", "http://ops.example.test"},
		{"path", "https://ops.example.test/app"},
		{"user info", "https://u@ops.example.test"},
		{"query", "https://ops.example.test?x=1"},
		{"empty query", "https://ops.example.test?"},
		{"fragment", "https://ops.example.test#f"},
		{"empty fragment", "https://ops.example.test#"},
		{"no host with port", "https://:8443"},
		{"trailing colon", "https://ops.example.test:"},
		{"port out of range", "https://ops.example.test:99999"},
		{"port zero", "https://ops.example.test:0"},
		{"no scheme", "ops.example.test"},
		{"no host", "https://"},
		{"opaque", "https:ops.example.test"},
		{"port leading zero", "https://ops.example.test:0443"},
		{"quote in host", `https://ops.example.test"onload=x`},
		{"angle bracket in host", "https://ops.example.test<b>"},
		{"comma in host", "https://a.test,b.test"},
		{"escaped percent in host", "https://a%25b"},
		{"non-ASCII host", "https://中.test"},
		{"IPv6 zone", "https://[fe80::1%25en0]"},
		{"trailing dot", "https://ops.example.test."},
		{"leading hyphen", "https://-ops.example.test"},
		{"bracketed name", "https://[ops.example.test]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{"PUBLIC_URL": tt.in})))
			ve := varError(err, "PUBLIC_URL")
			if ve == nil {
				t.Fatalf("Load(%q): want a PUBLIC_URL *VarError, got %v", tt.in, err)
			}
			want := "PUBLIC_URL: " + publicURLReason
			if tt.in == "" {
				want = "PUBLIC_URL: is required"
			}
			if err.Error() != want {
				t.Errorf("error = %q, want the fixed phrase %q", err, want)
			}
		})
	}
}

func TestLoadPublicURLErrorHidesPassword(t *testing.T) {
	t.Parallel()

	// Built from parts: a literal URL with user info trips gosec G101.
	raw := (&url.URL{Scheme: "https", User: url.UserPassword("u", "pw"), Host: "ops.example.test"}).String()
	_, err := config.Load(env(withRequired(map[string]string{"PUBLIC_URL": raw})))
	if err == nil {
		t.Fatal("Load: want an error for user info, got nil")
	}
	if strings.Contains(err.Error(), "pw") {
		t.Errorf("error %q contains the password", err)
	}
	if varError(err, "PUBLIC_URL") == nil {
		t.Errorf("want a PUBLIC_URL *VarError, got %v", err)
	}
}

func TestLoadDisplayTZ(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in      string
		ok      bool
		wantErr string
	}{
		{"UTC", true, ""},
		{"Europe/Paris", true, ""},
		{"Mars/Olympus", false, "DISPLAY_TZ: unknown time zone"},
		{"../../etc/passwd", false, "DISPLAY_TZ: unknown time zone"},
		{"Local", false, "DISPLAY_TZ: must name a zone, not Local"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"DISPLAY_TZ": tt.in})))
			if !tt.ok {
				if varError(err, "DISPLAY_TZ") == nil {
					t.Fatalf("Load: want a DISPLAY_TZ *VarError, got %v", err)
				}
				if err.Error() != tt.wantErr {
					t.Errorf("error = %q, want the fixed phrase %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.DisplayTZ != tt.in || cfg.DisplayLocation.String() != tt.in {
				t.Errorf("DisplayTZ = %q, DisplayLocation = %v, want %q", cfg.DisplayTZ, cfg.DisplayLocation, tt.in)
			}
		})
	}
}

func TestLoadListenAddr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in string
		ok bool
	}{
		{":9000", true},
		{"127.0.0.1:8080", true},
		{"[::1]:8080", true},
		{"8080", false},
		{":+80", false},
		{":0", false},
		{":70000", false},
		{":http", false},
		{":", false},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"LISTEN_ADDR": tt.in})))
			if !tt.ok {
				if varError(err, "LISTEN_ADDR") == nil {
					t.Fatalf("Load: want a LISTEN_ADDR *VarError, got %v", err)
				}
				if want := "LISTEN_ADDR: must be host:port with a port from 1 to 65535"; err.Error() != want {
					t.Errorf("error = %q, want the fixed phrase %q", err, want)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.ListenAddr != tt.in {
				t.Errorf("ListenAddr = %q, want %q", cfg.ListenAddr, tt.in)
			}
		})
	}
}

func TestLoadLogLevel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		ok   bool
		want slog.Level
	}{
		{"DEBUG", true, slog.LevelDebug},
		{"info", true, slog.LevelInfo},
		{"warn", true, slog.LevelWarn},
		{"Error", true, slog.LevelError},
		{"verbose", false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"LOG_LEVEL": tt.in})))
			if !tt.ok {
				if varError(err, "LOG_LEVEL") == nil {
					t.Fatalf("Load: want a LOG_LEVEL *VarError, got %v", err)
				}
				if want := "LOG_LEVEL: must be one of debug, info, warn, error"; err.Error() != want {
					t.Errorf("error = %q, want the fixed phrase %q", err, want)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.LogLevel != tt.want {
				t.Errorf("LogLevel = %v, want %v", cfg.LogLevel, tt.want)
			}
		})
	}
}

func TestLoadDataDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		ok   bool
		want string
	}{
		{"/data", true, "/data"},
		{"/data/", true, "/data"},
		{"/var/lib/ops copilot/", true, "/var/lib/ops copilot"},
		{"/srv//ops/../data", true, "/srv/data"},
		{"data", false, ""},
		{"./data", false, ""},
		{"../data", false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"DATA_DIR": tt.in})))
			if !tt.ok {
				if varError(err, "DATA_DIR") == nil {
					t.Fatalf("Load: want a DATA_DIR *VarError, got %v", err)
				}
				if want := "DATA_DIR: must be an absolute path"; err.Error() != want {
					t.Errorf("error = %q, want the fixed phrase %q", err, want)
				}
				if strings.Contains(err.Error(), tt.in) {
					t.Errorf("error %q echoes raw value %q", err, tt.in)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.DataDir != tt.want {
				t.Errorf("DataDir = %q, want %q", cfg.DataDir, tt.want)
			}
		})
	}
}

func TestLoadJoinsAllErrorsInOrder(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		env      map[string]string
		prefixes []string
	}{
		{
			name:     "three bad",
			env:      map[string]string{"PUBLIC_URL": "", "DISPLAY_TZ": "Nope/Zone", "LOG_LEVEL": "loud"},
			prefixes: []string{"PUBLIC_URL: ", "DISPLAY_TZ: ", "LOG_LEVEL: "},
		},
		{
			name: "all thirty-one bad",
			env: map[string]string{
				"PUBLIC_URL":            "http://ops.example.test",
				"DISPLAY_TZ":            "Nope/Zone",
				"LISTEN_ADDR":           "nowhere",
				"LOG_LEVEL":             "loud",
				"DATA_DIR":              "relative/dir",
				"GOOGLE_CLIENT_ID":      "client id",
				"GOOGLE_CLIENT_SECRET":  "",
				"ALLOWED_EMAILS":        "not-an-email",
				"ALLOWED_DOMAINS":       "localhost",
				"ADMIN_EMAILS":          "Admin <admin@example.com>",
				"TRUSTED_IP_HEADER":     "X Forwarded",
				"DOCUMENT_MAX_FILE_MB":  "101",
				"DOCUMENT_MAX_TOTAL_MB": "1025",
				"STACK_MAX_FILE_MB":     "51",
				// SMTP_USERNAME without SMTP_PASSWORD is reported on
				// SMTP_PASSWORD.
				"SMTP_HOST":               "mail example.com",
				"SMTP_TLS":                "none",
				"SMTP_PORT":               "abc",
				"SMTP_USERNAME":           "mailer-account",
				"SMTP_FROM":               "ops-mailer",
				"GOOGLE_CHAT_WEBHOOK_URL": "http://chat.googleapis.com/v1/spaces/AAAA/messages?key=k&token=t",
				"ZERO_WIRE_ENABLED":       "maybe",
				"NEW_RELIC_USER_API_KEY":  "NRAK-short",
				"NEW_RELIC_ACCOUNT_ID":    "2147483648",
				"NEW_RELIC_REGION":        "mars",
				"COMPANY_MCP_URL":         "http://mcp.example.com/code",
				"COMPANY_MCP_TOKEN":       "short-token",
				"COMPANY_MCP_TOOLS":       "read.file",
				"COMPANY_MCP_REPO_ARG":    "repo.name",

				"INVESTIGATION_RETENTION_DAYS":   "3651",
				"WEBHOOK_PAYLOAD_RETENTION_DAYS": "030",
				"TOKEN_RETENTION_DAYS":           "30d",
			},
			prefixes: []string{
				"PUBLIC_URL: ", "DISPLAY_TZ: ", "LISTEN_ADDR: ", "LOG_LEVEL: ", "DATA_DIR: ",
				"GOOGLE_CLIENT_ID: ", "GOOGLE_CLIENT_SECRET: ", "ALLOWED_EMAILS: ", "ALLOWED_DOMAINS: ",
				"ADMIN_EMAILS: ", "TRUSTED_IP_HEADER: ", "DOCUMENT_MAX_FILE_MB: ",
				"DOCUMENT_MAX_TOTAL_MB: ", "STACK_MAX_FILE_MB: ", "SMTP_HOST: ", "SMTP_TLS: ",
				"SMTP_PORT: ", "SMTP_PASSWORD: ", "SMTP_FROM: ", "GOOGLE_CHAT_WEBHOOK_URL: ",
				"ZERO_WIRE_ENABLED: ", "NEW_RELIC_USER_API_KEY: ", "NEW_RELIC_ACCOUNT_ID: ",
				"NEW_RELIC_REGION: ", "COMPANY_MCP_URL: ", "COMPANY_MCP_TOKEN: ", "COMPANY_MCP_TOOLS: ",
				"COMPANY_MCP_REPO_ARG: ", "INVESTIGATION_RETENTION_DAYS: ",
				"WEBHOOK_PAYLOAD_RETENTION_DAYS: ", "TOKEN_RETENTION_DAYS: ",
			},
		},
		{
			name: "retention after the investigation limits",
			env: map[string]string{
				"INVESTIGATION_MAX_MINUTES":    "61",
				"INVESTIGATION_RETENTION_DAYS": "3651",
			},
			prefixes: []string{"INVESTIGATION_MAX_MINUTES: ", "INVESTIGATION_RETENTION_DAYS: "},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(tt.env)))
			if err == nil {
				t.Fatal("Load: want an error, got nil")
			}
			lines := strings.Split(err.Error(), "\n")
			if len(lines) != len(tt.prefixes) {
				t.Fatalf("error has %d lines, want %d: %q", len(lines), len(tt.prefixes), err)
			}
			for i, p := range tt.prefixes {
				if !strings.HasPrefix(lines[i], p) {
					t.Errorf("line %d = %q, want prefix %q", i, lines[i], p)
				}
			}
			for _, raw := range tt.env {
				if raw != "" && strings.Contains(err.Error(), raw) {
					t.Errorf("error %q echoes raw value %q", err, raw)
				}
			}
		})
	}
}

func TestVarErrorMessage(t *testing.T) {
	t.Parallel()

	e := &config.VarError{Name: "LOG_LEVEL", Reason: "is required"}
	if got, want := e.Error(), "LOG_LEVEL: is required"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestLogAttrs(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(map[string]string{
		"LOG_LEVEL":             "warn",
		"DATA_DIR":              "/srv/ops/",
		"ALLOWED_EMAILS":        "owner@example.com,member@example.com",
		"ALLOWED_DOMAINS":       "example.test",
		"ADMIN_EMAILS":          "owner@example.com",
		"TRUSTED_IP_HEADER":     "CF-Connecting-IP",
		"DOCUMENT_MAX_FILE_MB":  "5",
		"DOCUMENT_MAX_TOTAL_MB": "1024",
		"STACK_MAX_FILE_MB":     "50",
		"ZERO_WIRE_ENABLED":     "false",
	})))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	got := map[string]string{}
	var keys []string
	for _, a := range cfg.LogAttrs() {
		keys = append(keys, a.Key)
		got[a.Key] = a.Value.String()
	}
	want := []string{
		"public_url", "display_tz", "listen_addr", "log_level", "data_dir",
		"allowed_emails", "allowed_domains", "admin_emails", "trusted_ip_header",
		"document_max_file_bytes", "document_max_total_bytes", "stack_max_file_bytes",
		"email_configured", "chat_configured", "zero_wire_enabled", "new_relic_configured",
		"company_mcp_configured", "company_mcp_tools",
		"investigator", "model", "investigation_concurrency",
		"investigation_retention_days", "webhook_payload_retention_days", "token_retention_days",
	}
	if strings.Join(keys, ",") != strings.Join(want, ",") {
		t.Errorf("keys = %v, want %v", keys, want)
	}
	wantValues := map[string]string{
		"public_url":                validURL,
		"display_tz":                "Asia/Ho_Chi_Minh",
		"listen_addr":               ":8080",
		"log_level":                 "WARN",
		"data_dir":                  "/srv/ops",
		"allowed_emails":            "2",
		"allowed_domains":           "1",
		"admin_emails":              "1",
		"trusted_ip_header":         "Cf-Connecting-Ip",
		"document_max_file_bytes":   "5242880",
		"document_max_total_bytes":  "1073741824",
		"stack_max_file_bytes":      "52428800",
		"email_configured":          "false",
		"chat_configured":           "false",
		"zero_wire_enabled":         "false",
		"new_relic_configured":      "false",
		"company_mcp_configured":    "false",
		"company_mcp_tools":         "0",
		"investigator":              "off",
		"model":                     "claude-opus-5-5",
		"investigation_concurrency": "2",

		"investigation_retention_days":   "90",
		"webhook_payload_retention_days": "30",
		"token_retention_days":           "30",
	}
	for k, v := range wantValues {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}

	// The rendered line, as main writes it, holds no email and no secret.
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).LogAttrs(context.Background(), slog.LevelInfo, "config loaded", cfg.LogAttrs()...)
	if line := buf.String(); strings.Contains(line, "@") || strings.Contains(line, validClientSecret) {
		t.Errorf("log line %q holds an email or the client secret", line)
	}
}

func TestLoadGoogleClient(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(nil)))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if cfg.GoogleClientID != validClientID {
		t.Errorf("GoogleClientID = %q, want %q", cfg.GoogleClientID, validClientID)
	}
	if got := cfg.GoogleClientSecret.Reveal(); got != validClientSecret {
		t.Errorf("GoogleClientSecret.Reveal() = %q, want the configured value", got)
	}
	if s := fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg); strings.Contains(s, validClientSecret) {
		t.Errorf("formatted Config holds the client secret: %q", s)
	}
}

func TestLoadGoogleClientRejected(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, key, in, want string
	}{
		{"missing id", "GOOGLE_CLIENT_ID", "", "GOOGLE_CLIENT_ID: is required"},
		{"space in id", "GOOGLE_CLIENT_ID", "client id", "GOOGLE_CLIENT_ID: must be printable ASCII with no whitespace"},
		{"tab in id", "GOOGLE_CLIENT_ID", "client\tid", "GOOGLE_CLIENT_ID: must be printable ASCII with no whitespace"},
		{"leading space in id", "GOOGLE_CLIENT_ID", " clientid", "GOOGLE_CLIENT_ID: must be printable ASCII with no whitespace"},
		{"non-ASCII id", "GOOGLE_CLIENT_ID", "clïent", "GOOGLE_CLIENT_ID: must be printable ASCII with no whitespace"},
		{"DEL in id", "GOOGLE_CLIENT_ID", "client\x7f", "GOOGLE_CLIENT_ID: must be printable ASCII with no whitespace"},
		{"missing secret", "GOOGLE_CLIENT_SECRET", "", "GOOGLE_CLIENT_SECRET: is required"},
		{"trailing space in secret", "GOOGLE_CLIENT_SECRET", "secret-value ", reasonSecretPhrase},
		{"trailing newline in secret", "GOOGLE_CLIENT_SECRET", "secret-value\n", reasonSecretPhrase},
		{"inner tab in secret", "GOOGLE_CLIENT_SECRET", "secret\tvalue", reasonSecretPhrase},
		{"non-ASCII secret", "GOOGLE_CLIENT_SECRET", "secr\u00e9t-value", reasonSecretPhrase},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{tt.key: tt.in})))
			if varError(err, tt.key) == nil {
				t.Fatalf("Load: want a %s *VarError, got %v", tt.key, err)
			}
			if err.Error() != tt.want {
				t.Errorf("error = %q, want the fixed phrase %q", err, tt.want)
			}
			if tt.in != "" && strings.Contains(err.Error(), strings.TrimSpace(tt.in)) {
				t.Errorf("error %q echoes the value", err)
			}
		})
	}
}

// reasonSecretPhrase is the fixed error for a GOOGLE_CLIENT_SECRET with a
// byte outside printable ASCII.
const reasonSecretPhrase = "GOOGLE_CLIENT_SECRET: must be printable ASCII with no whitespace"

// email254 is a syntactically valid email of exactly 254 bytes.
var email254 = strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)

func TestLoadAllowedEmailsAccepted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, in string
		want     []string
	}{
		{"one", "owner@example.com", []string{"owner@example.com"}},
		{"trimmed lower-cased deduplicated sorted",
			" b@Example.COM , A@example.com,b@example.com\t", []string{"a@example.com", "b@example.com"}},
		{"dots plus and subdomain", "First.Last+tag@sub.example.test", []string{"first.last+tag@sub.example.test"}},
		{"atext symbols", "o'brien_x-y!#$%&*/=?^`{|}~@example.com", []string{"o'brien_x-y!#$%&*/=?^`{|}~@example.com"}},
		{"punycode domain", "a@xn--fiq228c.test", []string{"a@xn--fiq228c.test"}},
		{"254 bytes", email254, []string{email254}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"ALLOWED_EMAILS": tt.in})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if !slices.Equal(cfg.AllowedEmails, tt.want) {
				t.Errorf("AllowedEmails = %q, want %q", cfg.AllowedEmails, tt.want)
			}
		})
	}
}

// badEmails are entries that every email list refuses.
var badEmails = []struct{ name, in string }{
	{"no at", "owner.example.com"},
	{"two ats", "a@b@example.com"},
	{"empty local part", "@example.com"},
	{"empty domain", "owner@"},
	{"domain without a dot", "owner@localhost"},
	{"underscore in domain", "owner@exa_mple.com"},
	{"leading hyphen in domain", "owner@-example.com"},
	{"trailing dot in domain", "owner@example.com."},
	{"leading dot in domain", "owner@.example.com"},
	{"consecutive dots in domain", "owner@a..b.com"},
	{"label ending in a hyphen", "a@foo-.example.com"},
	{"label starting with a hyphen", "a@x.-y.com"},
	{"IPv4 domain", "a@192.0.2.1"},
	{"numeric last label", "a@example.123"},
	{"64-byte label", "a@" + strings.Repeat("x", 64) + ".example.com"},
	{"dot local part", ".@example.com"},
	{"consecutive dots in local part", "a..b@example.com"},
	{"65-byte local part", strings.Repeat("l", 65) + "@example.com"},
	{"display-name form", "A <a@example.com>"},
	{"angle brackets", "<a@example.com>"},
	{"quoted local part", `"a b"@example.com`},
	{"space in local part", "a b@example.com"},
	{"comma-free semicolon list", "a@example.com;b@example.com"},
	{"non-ASCII local part", "\u00e4@example.com"},
	{"Kelvin sign", "\u212Aelvin@example.com"},
	{"no-break space", "\u00a0a@example.com"},
	{"non-ASCII domain", "a@ex\u00e4mple.com"},
	{"control character", "a\x00@example.com"},
	{"255 bytes", "a" + email254},
	{"empty entry", "a@example.com,,b@example.com"},
	{"trailing comma", "a@example.com,"},
}

func TestLoadAllowedEmailsRejected(t *testing.T) {
	t.Parallel()

	const want = "ALLOWED_EMAILS: must be a comma-separated list of ASCII email addresses with a dotted domain"
	for _, tt := range badEmails {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{"ALLOWED_EMAILS": tt.in})))
			if varError(err, "ALLOWED_EMAILS") == nil {
				t.Fatalf("Load(%q): want an ALLOWED_EMAILS *VarError, got %v", tt.in, err)
			}
			if err.Error() != want {
				t.Errorf("error = %q, want the fixed phrase %q", err, want)
			}
		})
	}
}

func TestLoadAllowedDomains(t *testing.T) {
	t.Parallel()

	accepted := []struct {
		name, in string
		want     []string
	}{
		{"one", "example.com", []string{"example.com"}},
		{"trimmed lower-cased deduplicated sorted",
			" Example.TEST, example.com ,example.test", []string{"example.com", "example.test"}},
		{"punycode", "xn--fiq228c.test", []string{"xn--fiq228c.test"}},
	}
	for _, tt := range accepted {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"ALLOWED_DOMAINS": tt.in})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if !slices.Equal(cfg.AllowedDomains, tt.want) {
				t.Errorf("AllowedDomains = %q, want %q", cfg.AllowedDomains, tt.want)
			}
		})
	}

	const want = "ALLOWED_DOMAINS: must be a comma-separated list of host names with at least one dot"
	rejected := []struct{ name, in string }{
		{"no dot", "localhost"},
		{"trailing dot", "example.com."},
		{"leading dot", ".example.com"},
		{"consecutive dots", "a..b.com"},
		{"label ending in a hyphen", "foo-.example.com"},
		{"label starting with a hyphen", "x.-y.com"},
		{"IPv4 address", "192.0.2.1"},
		{"numeric last label", "example.123"},
		{"64-byte label", strings.Repeat("x", 64) + ".example.com"},
		{"leading hyphen", "-example.com"},
		{"space", "exa mple.com"},
		{"wildcard", "*.example.com"},
		{"at sign", "@example.com"},
		{"email", "a@example.com"},
		{"url", "https://example.com"},
		{"non-ASCII", "exämple.com"},
		{"empty entry", "example.com,,example.test"},
	}
	for _, tt := range rejected {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{"ALLOWED_DOMAINS": tt.in})))
			if varError(err, "ALLOWED_DOMAINS") == nil {
				t.Fatalf("Load(%q): want an ALLOWED_DOMAINS *VarError, got %v", tt.in, err)
			}
			if err.Error() != want {
				t.Errorf("error = %q, want the fixed phrase %q", err, want)
			}
		})
	}
}

func TestLoadAllowlistNeedsOneList(t *testing.T) {
	t.Parallel()

	const want = "ALLOWED_EMAILS: is required when ALLOWED_DOMAINS is empty"
	for _, emails := range []string{"", " "} {
		_, err := config.Load(env(withRequired(map[string]string{"ALLOWED_EMAILS": emails})))
		if varError(err, "ALLOWED_EMAILS") == nil {
			t.Fatalf("Load(ALLOWED_EMAILS=%q): want an ALLOWED_EMAILS *VarError, got %v", emails, err)
		}
		if err.Error() != want {
			t.Errorf("error = %q, want the fixed phrase %q", err, want)
		}
	}

	cfg, err := config.Load(env(withRequired(map[string]string{"ALLOWED_EMAILS": "", "ALLOWED_DOMAINS": "example.com"})))
	if err != nil {
		t.Fatalf("Load with only ALLOWED_DOMAINS: unexpected error: %v", err)
	}
	if len(cfg.AllowedEmails) != 0 || !slices.Equal(cfg.AllowedDomains, []string{"example.com"}) {
		t.Errorf("AllowedEmails = %q, AllowedDomains = %q, want none and [example.com]", cfg.AllowedEmails, cfg.AllowedDomains)
	}

	// With both lists empty, ADMIN_EMAILS is not also reported as outside
	// ALLOWED_EMAILS: the missing list is the one mistake.
	_, err = config.Load(env(withRequired(map[string]string{
		"ALLOWED_EMAILS": "", "ALLOWED_DOMAINS": "", "ADMIN_EMAILS": "boss@example.com",
	})))
	if err == nil || err.Error() != want {
		t.Errorf("Load with no allow list and an admin: got %v, want only %q", err, want)
	}

	// A bad ALLOWED_DOMAINS is reported alone, not as a missing list.
	_, err = config.Load(env(withRequired(map[string]string{"ALLOWED_EMAILS": "", "ALLOWED_DOMAINS": "localhost"})))
	if err == nil || varError(err, "ALLOWED_EMAILS") != nil || varError(err, "ALLOWED_DOMAINS") == nil {
		t.Errorf("Load with a bad ALLOWED_DOMAINS only: got %v, want one ALLOWED_DOMAINS error", err)
	}
}

func TestLoadAdminEmails(t *testing.T) {
	t.Parallel()

	accepted := []struct {
		name, allowed, admins string
		want                  []string
	}{
		{"none", "owner@example.com", "", nil},
		{"subset", "owner@example.com,member@example.com", " Owner@Example.com,owner@example.com ", []string{"owner@example.com"}},
		{"all", "b@example.com,a@example.com", "b@example.com,a@example.com", []string{"a@example.com", "b@example.com"}},
	}
	for _, tt := range accepted {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"ALLOWED_EMAILS": tt.allowed, "ADMIN_EMAILS": tt.admins})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if !slices.Equal(cfg.AdminEmails, tt.want) {
				t.Errorf("AdminEmails = %q, want %q", cfg.AdminEmails, tt.want)
			}
		})
	}

	rejected := []struct {
		name, domains, allowed, admins, want string
	}{
		{"two outside", "", "owner@example.com", "x@example.com, owner@example.com ,y@example.com",
			"ADMIN_EMAILS: must be a subset of ALLOWED_EMAILS (2 not listed there)"},
		{"inside an allowed domain only", "example.com", "owner@example.test", "boss@example.com",
			"ADMIN_EMAILS: must be a subset of ALLOWED_EMAILS (1 not listed there)"},
		{"display-name form", "", "admin@example.com", "Admin <admin@example.com>",
			"ADMIN_EMAILS: must be a comma-separated list of ASCII email addresses with a dotted domain"},
	}
	for _, tt := range rejected {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{
				"ALLOWED_DOMAINS": tt.domains, "ALLOWED_EMAILS": tt.allowed, "ADMIN_EMAILS": tt.admins,
			})))
			if varError(err, "ADMIN_EMAILS") == nil {
				t.Fatalf("Load: want an ADMIN_EMAILS *VarError, got %v", err)
			}
			if err.Error() != tt.want {
				t.Errorf("error = %q, want the fixed phrase %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "@") {
				t.Errorf("error %q holds an email", err)
			}
		})
	}

	const wantSyntax = "ADMIN_EMAILS: must be a comma-separated list of ASCII email addresses with a dotted domain"
	for _, tt := range badEmails {
		t.Run("bad "+tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{"ADMIN_EMAILS": tt.in})))
			if varError(err, "ADMIN_EMAILS") == nil {
				t.Fatalf("Load(ADMIN_EMAILS=%q): want an ADMIN_EMAILS *VarError, got %v", tt.in, err)
			}
			if err.Error() != wantSyntax {
				t.Errorf("error = %q, want the fixed phrase %q", err, wantSyntax)
			}
		})
	}
}

func TestLoadTrustedIPHeader(t *testing.T) {
	t.Parallel()

	accepted := []struct{ in, want string }{
		{"", ""},
		{"CF-Connecting-IP", "Cf-Connecting-Ip"},
		{"x-forwarded-for", "X-Forwarded-For"},
		{"X-Real-IP", "X-Real-Ip"},
		{"X_Client~IP", "X_client~ip"},
	}
	for _, tt := range accepted {
		t.Run("ok "+tt.in, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"TRUSTED_IP_HEADER": tt.in})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.TrustedIPHeader != tt.want {
				t.Errorf("TrustedIPHeader = %q, want %q", cfg.TrustedIPHeader, tt.want)
			}
		})
	}

	const want = "TRUSTED_IP_HEADER: must be an HTTP header name (an RFC 9110 token)"
	for _, in := range []string{"X Forwarded", " X-Real-IP", "X-Real-IP\n", "X-Forwarded:", "X-Ä", "X(IP)", "X/IP"} {
		t.Run("bad "+in, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{"TRUSTED_IP_HEADER": in})))
			if varError(err, "TRUSTED_IP_HEADER") == nil {
				t.Fatalf("Load(%q): want a TRUSTED_IP_HEADER *VarError, got %v", in, err)
			}
			if err.Error() != want {
				t.Errorf("error = %q, want the fixed phrase %q", err, want)
			}
		})
	}
}

func TestLoadDocumentLimits(t *testing.T) {
	t.Parallel()

	accepted := []struct {
		file, total         string
		wantFile, wantTotal int64
	}{
		{"", "", 20 << 20, 200 << 20},
		{"1", "1", 1 << 20, 1 << 20},
		{"100", "1024", 100 << 20, 1024 << 20},
		{"64", "512", 64 << 20, 512 << 20},
	}
	for _, tt := range accepted {
		t.Run("ok "+tt.file+"/"+tt.total, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{
				"DOCUMENT_MAX_FILE_MB":  tt.file,
				"DOCUMENT_MAX_TOTAL_MB": tt.total,
			})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.DocumentMaxFileBytes != tt.wantFile {
				t.Errorf("DocumentMaxFileBytes = %d, want %d", cfg.DocumentMaxFileBytes, tt.wantFile)
			}
			if cfg.DocumentMaxTotalBytes != tt.wantTotal {
				t.Errorf("DocumentMaxTotalBytes = %d, want %d", cfg.DocumentMaxTotalBytes, tt.wantTotal)
			}
		})
	}

	rejected := []struct {
		name, raw, want string
	}{
		{"DOCUMENT_MAX_FILE_MB", "0", "DOCUMENT_MAX_FILE_MB: must be a whole number of MB from 1 to 100"},
		{"DOCUMENT_MAX_FILE_MB", "101", "DOCUMENT_MAX_FILE_MB: must be a whole number of MB from 1 to 100"},
		{"DOCUMENT_MAX_FILE_MB", "abc", "DOCUMENT_MAX_FILE_MB: must be a whole number of MB from 1 to 100"},
		{"DOCUMENT_MAX_FILE_MB", "-5", "DOCUMENT_MAX_FILE_MB: must be a whole number of MB from 1 to 100"},
		{"DOCUMENT_MAX_FILE_MB", "+5", "DOCUMENT_MAX_FILE_MB: must be a whole number of MB from 1 to 100"},
		{"DOCUMENT_MAX_FILE_MB", " 5", "DOCUMENT_MAX_FILE_MB: must be a whole number of MB from 1 to 100"},
		{"DOCUMENT_MAX_FILE_MB", "2.5", "DOCUMENT_MAX_FILE_MB: must be a whole number of MB from 1 to 100"},
		{"DOCUMENT_MAX_FILE_MB", "99999999999999999999", "DOCUMENT_MAX_FILE_MB: must be a whole number of MB from 1 to 100"},
		{"DOCUMENT_MAX_TOTAL_MB", "0", "DOCUMENT_MAX_TOTAL_MB: must be a whole number of MB from 1 to 1024"},
		{"DOCUMENT_MAX_TOTAL_MB", "1025", "DOCUMENT_MAX_TOTAL_MB: must be a whole number of MB from 1 to 1024"},
		{"DOCUMENT_MAX_TOTAL_MB", "abc", "DOCUMENT_MAX_TOTAL_MB: must be a whole number of MB from 1 to 1024"},
		{"DOCUMENT_MAX_TOTAL_MB", "200MB", "DOCUMENT_MAX_TOTAL_MB: must be a whole number of MB from 1 to 1024"},
	}
	for _, tt := range rejected {
		t.Run("bad "+tt.name+"="+tt.raw, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{tt.name: tt.raw})))
			if varError(err, tt.name) == nil {
				t.Fatalf("Load(%s=%q): want a %s *VarError, got %v", tt.name, tt.raw, tt.name, err)
			}
			// The fixed phrase, so the reason never carries the raw value.
			if err.Error() != tt.want {
				t.Errorf("error = %q, want the fixed phrase %q", err, tt.want)
			}
		})
	}
}

func TestLoadStackMaxFile(t *testing.T) {
	t.Parallel()

	accepted := []struct {
		raw  string
		want int64
	}{
		{"", 10 << 20},
		{"1", 1 << 20},
		{"50", 50 << 20},
	}
	for _, tt := range accepted {
		t.Run("ok "+tt.raw, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"STACK_MAX_FILE_MB": tt.raw})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.StackMaxFileBytes != tt.want {
				t.Errorf("StackMaxFileBytes = %d, want %d", cfg.StackMaxFileBytes, tt.want)
			}
		})
	}

	const want = "STACK_MAX_FILE_MB: must be a whole number of MB from 1 to 50"
	for _, raw := range []string{"0", "51", "100", "abc", "-5", "+5", " 5", "2.5", "10MB", "99999999999999999999"} {
		t.Run("bad "+raw, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{"STACK_MAX_FILE_MB": raw})))
			if varError(err, "STACK_MAX_FILE_MB") == nil {
				t.Fatalf("Load(%q): want a STACK_MAX_FILE_MB *VarError, got %v", raw, err)
			}
			// The fixed phrase, so the reason never carries the raw value.
			if err.Error() != want {
				t.Errorf("error = %q, want the fixed phrase %q", err, want)
			}
		})
	}
}

func TestLoadZeroWireEnabled(t *testing.T) {
	t.Parallel()

	accepted := []struct {
		raw  string
		want bool
	}{
		{"", true},
		{"true", true},
		{"false", false},
	}
	for _, tt := range accepted {
		t.Run("ok "+tt.raw, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"ZERO_WIRE_ENABLED": tt.raw})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if cfg.ZeroWireEnabled != tt.want {
				t.Errorf("ZeroWireEnabled = %v, want %v", cfg.ZeroWireEnabled, tt.want)
			}
		})
	}

	// Only the two exact words: any other value fails start (ADR 0018
	// decision 3).
	const want = "ZERO_WIRE_ENABLED: must be true or false"
	for _, raw := range []string{"TRUE", "True", "FALSE", "1", "0", "yes", "no", "on", " true", "true ", "t", "enabled"} {
		t.Run("bad "+raw, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{"ZERO_WIRE_ENABLED": raw})))
			if varError(err, "ZERO_WIRE_ENABLED") == nil {
				t.Fatalf("Load(%q): want a ZERO_WIRE_ENABLED *VarError, got %v", raw, err)
			}
			// The fixed phrase, so the reason never carries the raw value.
			if err.Error() != want {
				t.Errorf("error = %q, want the fixed phrase %q", err, want)
			}
		})
	}
}
