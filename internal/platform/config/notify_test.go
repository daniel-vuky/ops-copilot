package config_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// Valid example values for the notification variables (ADR 0017 §3).
const (
	validSMTPHost     = "mail.example.com"
	validSMTPFrom     = "ops@example.com"
	validSMTPUser     = "mailer-account"
	validSMTPPassword = "example-smtp-password" //nolint:gosec // G101: an example test value, not a credential
	validChatURL      = "https://chat.googleapis.com/v1/spaces/AAAA_b-1/messages?key=k&token=t"
)

// chatURL returns a Chat webhook URL on the canonical host with the given
// path tail after /v1/spaces/ and the given query.
func chatURL(tail, query string) string {
	return "https://chat.googleapis.com/v1/spaces/" + tail + "?" + query
}

func TestLoadNotificationsUnset(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(nil)))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if cfg.EmailConfigured() {
		t.Error("EmailConfigured() = true, want false")
	}
	if cfg.ChatConfigured() {
		t.Error("ChatConfigured() = true, want false")
	}
	if cfg.SMTPHost != "" || cfg.SMTPPort != 0 || cfg.SMTPTLS != "" || cfg.SMTPUsername != "" ||
		cfg.SMTPPassword.Reveal() != "" || cfg.SMTPFrom != "" {
		t.Errorf("SMTP fields set with no SMTP variable: %+v", cfg)
	}
	if cfg.GoogleChatWebhookURL.Reveal() != "" || cfg.GoogleChatSpace != "" {
		t.Errorf("Chat fields set with no Chat variable: %+v", cfg)
	}
}

func TestLoadSMTPAccepted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		env      map[string]string
		host     string
		port     int
		tls      string
		username string
		password string
		from     string
	}{
		{
			name: "defaults to starttls on 587",
			env:  map[string]string{"SMTP_HOST": validSMTPHost, "SMTP_FROM": validSMTPFrom},
			host: validSMTPHost, port: 587, tls: "starttls", from: validSMTPFrom,
		},
		{
			name: "explicit starttls",
			env:  map[string]string{"SMTP_HOST": validSMTPHost, "SMTP_TLS": "starttls", "SMTP_FROM": validSMTPFrom},
			host: validSMTPHost, port: 587, tls: "starttls", from: validSMTPFrom,
		},
		{
			name: "tls defaults to 465",
			env:  map[string]string{"SMTP_HOST": validSMTPHost, "SMTP_TLS": "tls", "SMTP_FROM": validSMTPFrom},
			host: validSMTPHost, port: 465, tls: "tls", from: validSMTPFrom,
		},
		{
			name: "explicit port kept with starttls",
			env:  map[string]string{"SMTP_HOST": validSMTPHost, "SMTP_PORT": "2525", "SMTP_FROM": validSMTPFrom},
			host: validSMTPHost, port: 2525, tls: "starttls", from: validSMTPFrom,
		},
		{
			name: "explicit port kept with tls",
			env: map[string]string{
				"SMTP_HOST": validSMTPHost, "SMTP_TLS": "tls", "SMTP_PORT": "587", "SMTP_FROM": validSMTPFrom,
			},
			host: validSMTPHost, port: 587, tls: "tls", from: validSMTPFrom,
		},
		{
			name: "port 65535",
			env:  map[string]string{"SMTP_HOST": validSMTPHost, "SMTP_PORT": "65535", "SMTP_FROM": validSMTPFrom},
			host: validSMTPHost, port: 65535, tls: "starttls", from: validSMTPFrom,
		},
		{
			name: "username and password",
			env: map[string]string{
				"SMTP_HOST": validSMTPHost, "SMTP_FROM": validSMTPFrom,
				"SMTP_USERNAME": validSMTPUser, "SMTP_PASSWORD": validSMTPPassword,
			},
			host: validSMTPHost, port: 587, tls: "starttls", from: validSMTPFrom,
			username: validSMTPUser, password: validSMTPPassword,
		},
		{
			name: "host lower-cased",
			env:  map[string]string{"SMTP_HOST": "Mail.Example.com", "SMTP_FROM": validSMTPFrom},
			host: "mail.example.com", port: 587, tls: "starttls", from: validSMTPFrom,
		},
		{
			name: "IPv6 literal",
			env:  map[string]string{"SMTP_HOST": "::1", "SMTP_FROM": validSMTPFrom},
			host: "::1", port: 587, tls: "starttls", from: validSMTPFrom,
		},
		{
			name: "IPv4 literal",
			env:  map[string]string{"SMTP_HOST": "192.0.2.25", "SMTP_FROM": validSMTPFrom},
			host: "192.0.2.25", port: 587, tls: "starttls", from: validSMTPFrom,
		},
		{
			name: "from lower-cased",
			env:  map[string]string{"SMTP_HOST": validSMTPHost, "SMTP_FROM": "Ops@Example.com"},
			host: validSMTPHost, port: 587, tls: "starttls", from: "ops@example.com",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(tt.env)))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if !cfg.EmailConfigured() {
				t.Error("EmailConfigured() = false, want true")
			}
			if cfg.ChatConfigured() {
				t.Error("ChatConfigured() = true, want false")
			}
			if cfg.SMTPHost != tt.host {
				t.Errorf("SMTPHost = %q, want %q", cfg.SMTPHost, tt.host)
			}
			if cfg.SMTPPort != tt.port {
				t.Errorf("SMTPPort = %d, want %d", cfg.SMTPPort, tt.port)
			}
			if cfg.SMTPTLS != tt.tls {
				t.Errorf("SMTPTLS = %q, want %q", cfg.SMTPTLS, tt.tls)
			}
			if cfg.SMTPUsername != tt.username {
				t.Errorf("SMTPUsername = %q, want %q", cfg.SMTPUsername, tt.username)
			}
			if got := cfg.SMTPPassword.Reveal(); got != tt.password {
				t.Errorf("SMTPPassword = %q, want %q", got, tt.password)
			}
			if cfg.SMTPFrom != tt.from {
				t.Errorf("SMTPFrom = %q, want %q", cfg.SMTPFrom, tt.from)
			}
		})
	}
}

func TestLoadSMTPRejected(t *testing.T) {
	t.Parallel()

	base := func(m map[string]string) map[string]string {
		out := map[string]string{"SMTP_HOST": validSMTPHost, "SMTP_FROM": validSMTPFrom}
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	tests := []struct {
		name  string
		env   map[string]string
		bad   string // the variable the error names
		value string // the raw value that must not appear in the error
	}{
		{"tls none", base(map[string]string{"SMTP_TLS": "none"}), "SMTP_TLS", "none"},
		{"tls ssl", base(map[string]string{"SMTP_TLS": "ssl"}), "SMTP_TLS", "ssl"},
		{"port 0", base(map[string]string{"SMTP_PORT": "0"}), "SMTP_PORT", "0"},
		{"port 65536", base(map[string]string{"SMTP_PORT": "65536"}), "SMTP_PORT", "65536"},
		{"port abc", base(map[string]string{"SMTP_PORT": "abc"}), "SMTP_PORT", "abc"},
		{"port signed", base(map[string]string{"SMTP_PORT": "+587"}), "SMTP_PORT", "+587"},
		{"negative port with tls", base(map[string]string{"SMTP_TLS": "tls", "SMTP_PORT": "-1"}), "SMTP_PORT", "-1"},
		{
			"username without password",
			base(map[string]string{"SMTP_USERNAME": validSMTPUser}),
			"SMTP_PASSWORD", validSMTPUser,
		},
		{
			"password without username",
			base(map[string]string{"SMTP_PASSWORD": validSMTPPassword}),
			"SMTP_USERNAME", validSMTPPassword,
		},
		{"port without host", map[string]string{"SMTP_PORT": "587"}, "SMTP_HOST", "587"},
		{"tls without host", map[string]string{"SMTP_TLS": "tls"}, "SMTP_HOST", "tls"},
		{"username without host", map[string]string{"SMTP_USERNAME": validSMTPUser}, "SMTP_HOST", validSMTPUser},
		{
			"password without host",
			map[string]string{"SMTP_PASSWORD": validSMTPPassword}, "SMTP_HOST", validSMTPPassword,
		},
		{"from without host", map[string]string{"SMTP_FROM": validSMTPFrom}, "SMTP_HOST", validSMTPFrom},
		{"from missing", map[string]string{"SMTP_HOST": validSMTPHost}, "SMTP_FROM", ""},
		{"from not an email", base(map[string]string{"SMTP_FROM": "ops-mailer"}), "SMTP_FROM", "ops-mailer"},
		{
			"from with display name",
			base(map[string]string{"SMTP_FROM": "Ops <ops@example.com>"}), "SMTP_FROM", "Ops <ops@example.com>",
		},
		{"from undotted domain", base(map[string]string{"SMTP_FROM": "ops@localhost"}), "SMTP_FROM", "ops@localhost"},
		{"from two addresses", base(map[string]string{"SMTP_FROM": "a@example.com,b@example.com"}), "SMTP_FROM", "a@example.com,b@example.com"},
		{"from non-ASCII", base(map[string]string{"SMTP_FROM": "opé@example.com"}), "SMTP_FROM", "opé@example.com"},
		{"host with space", base(map[string]string{"SMTP_HOST": "mail example.com"}), "SMTP_HOST", "mail example.com"},
		{"host with newline", base(map[string]string{"SMTP_HOST": "mail.example.com\n"}), "SMTP_HOST", "mail.example.com\n"},
		{"host with control char", base(map[string]string{"SMTP_HOST": "mail\x01.example.com"}), "SMTP_HOST", "mail\x01.example.com"},
		{"host with port", base(map[string]string{"SMTP_HOST": "mail.example.com:25"}), "SMTP_HOST", "mail.example.com:25"},
		{"host bracketed IPv6", base(map[string]string{"SMTP_HOST": "[::1]"}), "SMTP_HOST", "[::1]"},
		{"host IPv6 with zone", base(map[string]string{"SMTP_HOST": "fe80::1%eth0"}), "SMTP_HOST", "fe80::1%eth0"},
		{"host with underscore", base(map[string]string{"SMTP_HOST": "mail_relay.example.com"}), "SMTP_HOST", "mail_relay.example.com"},
		{"host with trailing dot", base(map[string]string{"SMTP_HOST": "mail.example.com."}), "SMTP_HOST", "mail.example.com."},
		{"host with scheme", base(map[string]string{"SMTP_HOST": "smtp://mail.example.com"}), "SMTP_HOST", "smtp://mail.example.com"},
		{"host non-ASCII", base(map[string]string{"SMTP_HOST": "mäil.example.com"}), "SMTP_HOST", "mäil.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(tt.env)))
			if err == nil {
				t.Fatal("Load: want an error, got nil")
			}
			if varError(err, tt.bad) == nil {
				t.Errorf("error %q has no *VarError for %s", err, tt.bad)
			}
			if tt.value != "" && strings.Contains(err.Error(), tt.value) {
				t.Errorf("error %q echoes the raw value %q", err, tt.value)
			}
		})
	}
}

// TestLoadSMTPWithoutHostReportsOnce checks that SMTP variables set without
// SMTP_HOST give one error, not one per variable.
func TestLoadSMTPWithoutHostReportsOnce(t *testing.T) {
	t.Parallel()

	_, err := config.Load(env(withRequired(map[string]string{
		"SMTP_PORT": "587", "SMTP_TLS": "tls", "SMTP_USERNAME": validSMTPUser,
		"SMTP_PASSWORD": validSMTPPassword, "SMTP_FROM": validSMTPFrom,
	})))
	if err == nil {
		t.Fatal("Load: want an error, got nil")
	}
	if lines := strings.Split(err.Error(), "\n"); len(lines) != 1 || !strings.HasPrefix(lines[0], "SMTP_HOST: ") {
		t.Errorf("error = %q, want one SMTP_HOST line", err)
	}
}

func TestLoadChatAccepted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, in, space string
	}{
		{"canonical", validChatURL, "AAAA_b-1"},
		{"upper-case scheme and host", "HTTPS://CHAT.GOOGLEAPIS.COM/v1/spaces/AAAA_b-1/messages?key=k&token=t", "AAAA_b-1"},
		{"explicit port 443", "https://chat.googleapis.com:443/v1/spaces/AAAA_b-1/messages?key=k&token=t", "AAAA_b-1"},
		{"token before key", chatURL("AAAA/messages", "token=t&key=k"), "AAAA"},
		{"percent-encoded token", chatURL("AAAA/messages", "key=k&token=abc%3D"), "AAAA"},
		{"space of 64", chatURL(strings.Repeat("a", 64)+"/messages", "key=k&token=t"), strings.Repeat("a", 64)},
		{"space of 1", chatURL("Z/messages", "key=k&token=t"), "Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.Load(env(withRequired(map[string]string{"GOOGLE_CHAT_WEBHOOK_URL": tt.in})))
			if err != nil {
				t.Fatalf("Load: unexpected error: %v", err)
			}
			if !cfg.ChatConfigured() {
				t.Error("ChatConfigured() = false, want true")
			}
			if cfg.EmailConfigured() {
				t.Error("EmailConfigured() = true, want false")
			}
			if cfg.GoogleChatSpace != tt.space {
				t.Errorf("GoogleChatSpace = %q, want %q", cfg.GoogleChatSpace, tt.space)
			}
			// The stored URL always targets the canonical host on the
			// default port, with the query as given.
			got := cfg.GoogleChatWebhookURL.Reveal()
			wantPrefix := "https://chat.googleapis.com/v1/spaces/" + tt.space + "/messages?"
			if !strings.HasPrefix(got, wantPrefix) {
				t.Errorf("GoogleChatWebhookURL = %q, want prefix %q", got, wantPrefix)
			}
			_, query, _ := strings.Cut(tt.in, "?")
			if !strings.HasSuffix(got, "?"+query) {
				t.Errorf("GoogleChatWebhookURL = %q, want query %q", got, query)
			}
		})
	}
}

func TestLoadChatRejected(t *testing.T) {
	t.Parallel()

	const tail = "AAAA/messages"
	const query = "key=k&token=t"
	tests := []struct {
		name, in string
	}{
		{"http scheme", "http://chat.googleapis.com/v1/spaces/AAAA/messages?" + query},
		{"another host", "https://chat.example.com/v1/spaces/AAAA/messages?" + query},
		{"look-alike host", "https://chat.googleapis.com.evil.example/v1/spaces/AAAA/messages?" + query},
		{"user info", "https://user:pass@chat.googleapis.com/v1/spaces/AAAA/messages?" + query},
		{"user name only", "https://user@chat.googleapis.com/v1/spaces/AAAA/messages?" + query},
		{"port 8443", "https://chat.googleapis.com:8443/v1/spaces/AAAA/messages?" + query},
		{"empty port", "https://chat.googleapis.com:/v1/spaces/AAAA/messages?" + query},
		{"fragment", chatURL(tail, query) + "#frag"},
		{"empty fragment", chatURL(tail, query) + "#"},
		{"missing key", chatURL(tail, "token=t")},
		{"missing token", chatURL(tail, "key=k")},
		{"empty key", chatURL(tail, "key=&token=t")},
		{"empty token", chatURL(tail, "key=k&token=")},
		{"bare key", chatURL(tail, "key&token=t")},
		{"duplicated key", chatURL(tail, "key=k&key=k2&token=t")},
		{"duplicated token", chatURL(tail, "key=k&token=t&token=t2")},
		{"extra parameter", chatURL(tail, "key=k&token=t&threadKey=x")},
		{"upper-case key name", chatURL(tail, "KEY=k&token=t")},
		{"semicolon in query", chatURL(tail, "key=k;token=t")},
		{"no query", "https://chat.googleapis.com/v1/spaces/AAAA/messages"},
		{"empty query", "https://chat.googleapis.com/v1/spaces/AAAA/messages?"},
		{"percent-encoded space", chatURL("AAAA%5Fb/messages", query)},
		{"percent-encoded letter", chatURL("%41AAA/messages", query)},
		{"percent-encoded slash", chatURL("AAAA%2Fmessages", query)},
		{"space of 65", chatURL(strings.Repeat("a", 65)+"/messages", query)},
		{"space with dot", chatURL("AA.AA/messages", query)},
		{"empty space", chatURL("/messages", query)},
		{"extra path segment", chatURL("AAAA/BBBB/messages", query)},
		{"dot segment", chatURL("../AAAA/messages", query)},
		{"trailing slash", chatURL("AAAA/messages/", query)},
		{"wrong version", "https://chat.googleapis.com/v2/spaces/AAAA/messages?" + query},
		{"upper-case path", "https://chat.googleapis.com/V1/SPACES/AAAA/MESSAGES?" + query},
		{"holds a space", chatURL("AAAA/messages", "key=k k&token=t")},
		{"holds a newline", chatURL(tail, query) + "\n"},
		{"holds a tab", chatURL(tail, "key=k\t&token=t")},
		{"holds a non-ASCII byte", chatURL("AAAÄ/messages", query)},
		{"opaque", "https:chat.googleapis.com/v1/spaces/AAAA/messages?" + query},
		{"no scheme", "chat.googleapis.com/v1/spaces/AAAA/messages?" + query},
		{"backslash", "https://chat.googleapis.com\\@evil.example/v1/spaces/AAAA/messages?" + query},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := config.Load(env(withRequired(map[string]string{"GOOGLE_CHAT_WEBHOOK_URL": tt.in})))
			if err == nil {
				t.Fatal("Load: want an error, got nil")
			}
			if varError(err, "GOOGLE_CHAT_WEBHOOK_URL") == nil {
				t.Errorf("error %q has no *VarError for GOOGLE_CHAT_WEBHOOK_URL", err)
			}
			if strings.Contains(err.Error(), tt.in) || strings.Contains(err.Error(), "token=t") {
				t.Errorf("error %q echoes the raw value", err)
			}
		})
	}
}

// TestNotificationSecretsNeverPrinted checks that the SMTP password and the
// Chat webhook URL never come out of the configuration through fmt, JSON or
// LogAttrs, and that LogAttrs holds no SMTP or Chat value at all.
func TestNotificationSecretsNeverPrinted(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(env(withRequired(map[string]string{
		"SMTP_HOST":               validSMTPHost,
		"SMTP_FROM":               validSMTPFrom,
		"SMTP_USERNAME":           validSMTPUser,
		"SMTP_PASSWORD":           validSMTPPassword,
		"GOOGLE_CHAT_WEBHOOK_URL": validChatURL,
	})))
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	if !cfg.EmailConfigured() || !cfg.ChatConfigured() {
		t.Fatalf("EmailConfigured() = %v, ChatConfigured() = %v, want both true",
			cfg.EmailConfigured(), cfg.ChatConfigured())
	}

	jsonCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("json.Marshal(cfg): %v", err)
	}
	var logLine bytes.Buffer
	slog.New(slog.NewJSONHandler(&logLine, nil)).LogAttrs(t.Context(), slog.LevelInfo,
		"config loaded", cfg.LogAttrs()...)

	secrets := []string{validSMTPPassword, validChatURL, "key=k", "token=t"}
	outputs := map[string]string{
		"fmt":      fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg),
		"json":     string(jsonCfg),
		"log line": logLine.String(),
	}
	for name, out := range outputs {
		for _, s := range secrets {
			if strings.Contains(out, s) {
				t.Errorf("%s output holds %q: %s", name, s, out)
			}
		}
	}

	// LogAttrs holds no SMTP or Chat value, secret or not.
	for _, v := range []string{validSMTPHost, validSMTPFrom, validSMTPUser, "AAAA_b-1", "chat.googleapis.com"} {
		if strings.Contains(logLine.String(), v) {
			t.Errorf("log line holds %q: %s", v, logLine.String())
		}
	}
	got := map[string]string{}
	for _, a := range cfg.LogAttrs() {
		got[a.Key] = a.Value.String()
	}
	if got["email_configured"] != "true" || got["chat_configured"] != "true" {
		t.Errorf("email_configured = %q, chat_configured = %q, want true and true",
			got["email_configured"], got["chat_configured"])
	}
}
