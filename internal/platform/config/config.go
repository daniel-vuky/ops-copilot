// Package config loads and validates the process configuration from
// environment variables (ADR 0001 §2). It reports every bad variable at once
// and never echoes a raw value in an error.
//
// One variable is outside Load: MCPGODEBUG, read by the MCP SDK that serves
// /mcp. It must be unset or valid in every environment (ADR 0014 decision
// 1), because the SDK reads it at package init, before run starts, and
// panics on a malformed value; Load cannot check it. The extract child is
// safe by its fixed environment (only GOMEMLIMIT, see childproc.go).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/textproto"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"

	// Embed the IANA time zone database: the distroless image has no
	// /usr/share/zoneinfo, so time.LoadLocation would otherwise fail there.
	_ "time/tzdata"
)

// Default values for the optional variables.
const (
	defaultDisplayTZ  = "Asia/Ho_Chi_Minh"
	defaultListenAddr = ":8080"
	defaultLogLevel   = "info"
	defaultDataDir    = "/data"
)

// Document limits of ADR 0008 §6, in MB of 2^20 bytes.
const (
	defaultDocumentMaxFileMB  = 20
	maxDocumentMaxFileMB      = 100
	defaultDocumentMaxTotalMB = 200
	maxDocumentMaxTotalMB     = 1024
	bytesPerMB                = 1 << 20
)

// Declared stack limit of ADR 0016 decision 7, in MB of 2^20 bytes.
const (
	defaultStackMaxFileMB = 10
	maxStackMaxFileMB     = 50
)

// hostnamePattern is the character set allowed in a PUBLIC_URL host name:
// lower-case ASCII letters, digits, dots and hyphens, starting and ending
// with a letter or digit. Internationalised names must be given in punycode.
var hostnamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

// Fixed error reasons. They never contain the raw value, which may hold a
// secret (for example user info in PUBLIC_URL).
const (
	reasonRequired   = "is required"
	reasonPublicURL  = "must be an https origin: https://host[:port] with no path, query, fragment or user info"
	reasonTimeZone   = "unknown time zone"
	reasonLocalZone  = "must name a zone, not Local"
	reasonListenAddr = "must be host:port with a port from 1 to 65535"
	reasonLogLevel   = "must be one of debug, info, warn, error"
	reasonDataDir    = "must be an absolute path"
	reasonPrintable  = "must be printable ASCII with no whitespace"
	reasonEmailList  = "must be a comma-separated list of ASCII email addresses with a dotted domain"
	reasonDomainList = "must be a comma-separated list of host names with at least one dot"
	reasonNoAllowed  = "is required when ALLOWED_DOMAINS is empty"
	reasonHeaderName = "must be an HTTP header name (an RFC 9110 token)"
	reasonFileMB     = "must be a whole number of MB from 1 to 100"
	reasonTotalMB    = "must be a whole number of MB from 1 to 1024"
	reasonStackMB    = "must be a whole number of MB from 1 to 50"
	reasonBool       = "must be true or false"
)

// asciiSpace is the ASCII whitespace trimmed around each list entry.
const asciiSpace = " \t\n\v\f\r"

// headerNameChars are the RFC 9110 tchar bytes. A header name is a token: one
// or more of them.
const headerNameChars = "!#$%&'*+-.^_`|~0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// Config is the validated process configuration.
type Config struct {
	// PublicURL is the external https origin and OAuth issuer, normalised to
	// "https://" plus the lower-cased host and optional port, with no
	// trailing slash.
	PublicURL string
	// DisplayTZ is the IANA name of the zone times are shown in.
	DisplayTZ string
	// DisplayLocation is DisplayTZ loaded as a location.
	DisplayLocation *time.Location
	// ListenAddr is the host:port the HTTP server binds to.
	ListenAddr string
	// LogLevel is the minimum level written to the log.
	LogLevel slog.Level
	// DataDir is the absolute, cleaned directory that holds the database,
	// its snapshots and uploaded files.
	DataDir string
	// GoogleClientID is the OAuth client id of the Google web application.
	GoogleClientID string
	// GoogleClientSecret is that client's secret. It is never logged.
	GoogleClientSecret Secret
	// AllowedEmails lists the people who may sign in (ADR 0002 §1, ADR 0007
	// §1): lower-cased, deduplicated and sorted.
	AllowedEmails []string
	// AllowedDomains lists the host names whose people may sign in when the
	// hd claim matches: lower-cased, deduplicated and sorted.
	AllowedDomains []string
	// AdminEmails lists the admins, a subset of AllowedEmails: lower-cased,
	// deduplicated and sorted.
	AdminEmails []string
	// TrustedIPHeader is the canonical name of the header the proxy in front
	// sets to the client IP (ADR 0002 §7), or "" to use the peer address.
	TrustedIPHeader string
	// DocumentMaxFileBytes is DOCUMENT_MAX_FILE_MB in bytes: the largest
	// uploaded file, and the most extracted text one file may give
	// (ADR 0008 §4 and §6).
	DocumentMaxFileBytes int64
	// DocumentMaxTotalBytes is DOCUMENT_MAX_TOTAL_MB in bytes: the most the
	// files of live documents, and separately their extracted text, may
	// take in total (ADR 0008 §4 and §6).
	DocumentMaxTotalBytes int64
	// StackMaxFileBytes is STACK_MAX_FILE_MB in bytes: the largest
	// declared stack file one upload may carry (ADR 0016 decision 7).
	StackMaxFileBytes int64
	// SMTPHost is SMTP_HOST: a lower-cased host name or an IP literal with
	// no zone, brackets or port, or "" when email is not configured
	// (ADR 0017 decision 3). Join it with SMTPPort by net.JoinHostPort.
	SMTPHost string
	// SMTPPort is SMTP_PORT, or 587 for starttls and 465 for tls when it is
	// unset; 0 when email is not configured.
	SMTPPort int
	// SMTPTLS is SMTP_TLS: "starttls" (the default) or "tls"; "" when email
	// is not configured.
	SMTPTLS string
	// SMTPUsername is SMTP_USERNAME, or "" for no authentication.
	SMTPUsername string
	// SMTPPassword is SMTP_PASSWORD, set exactly when SMTPUsername is. It
	// is never logged.
	SMTPPassword Secret
	// SMTPFrom is SMTP_FROM as auth.NormalizeEmail returns it: the envelope
	// sender and the From address.
	SMTPFrom string
	// GoogleChatWebhookURL is GOOGLE_CHAT_WEBHOOK_URL rebuilt on
	// https://chat.googleapis.com with no port, or the zero Secret when Chat
	// is not configured. Its key and token are credentials; it is never
	// logged.
	GoogleChatWebhookURL Secret
	// GoogleChatSpace is the <space> of GoogleChatWebhookURL, which is not
	// secret, or "" when Chat is not configured.
	GoogleChatSpace string
	// ZeroWireEnabled is ZERO_WIRE_ENABLED: whether each CVE scan fetches
	// the Zero Wire feed and the CVE screen shows its matches (ADR 0018
	// decision 3, ADR 0020 decision 20). Default true.
	ZeroWireEnabled bool
	// NewRelicUserAPIKey is NEW_RELIC_USER_API_KEY, the key of the New Relic
	// tools (ADR 0022 decision 8), or the zero Secret when New Relic is not
	// configured. It is never logged.
	NewRelicUserAPIKey Secret
	// NewRelicAccountID is NEW_RELIC_ACCOUNT_ID, the one account the tools
	// read, or 0 when New Relic is not configured.
	NewRelicAccountID int64
	// NewRelicRegion is NEW_RELIC_REGION: "us" (the default), "eu" or "jp";
	// "" when New Relic is not configured.
	NewRelicRegion string
	// CompanyMCPURL is COMPANY_MCP_URL with its scheme and host lower-cased
	// and its port and path as written, or "" when the company MCP proxy is
	// off (ADR 0023 decision 2). It is never logged.
	CompanyMCPURL string
	// CompanyMCPToken is COMPANY_MCP_TOKEN, the static token of the company
	// MCP, set exactly when CompanyMCPURL is. It is never logged.
	CompanyMCPToken Secret
	// CompanyMCPTools lists the tool names of COMPANY_MCP_TOOLS as written,
	// sorted; nil when no tool is allowed.
	CompanyMCPTools []string
	// CompanyMCPRepoArg is COMPANY_MCP_REPO_ARG, the argument of every
	// company tool that names the repository. It is never "" when
	// CompanyMCPTools has a name.
	CompanyMCPRepoArg string
	// Investigator is INVESTIGATOR: "cli", "api", or "" for no investigator
	// (ADR 0024 decision 3).
	Investigator string
	// Model is MODEL, the model every run asks; default "claude-opus-5-5"
	// (ADR 0024 decision 3).
	Model string
	// InvestigationConcurrency is INVESTIGATION_CONCURRENCY: how many runs
	// may run at once, 1 to 4, default 2 (ADR 0024 decision 4).
	InvestigationConcurrency int
	// InvestigationMaxTokens is INVESTIGATION_MAX_TOKENS: the token budget
	// of one run, 1,000 to 2,000,000, default 200,000 (ADR 0024 decision 4).
	InvestigationMaxTokens int64
	// InvestigationMaxTurns is INVESTIGATION_MAX_TURNS: the turn budget of
	// one run, 1 to 200, default 30 (ADR 0024 decision 4).
	InvestigationMaxTurns int
	// InvestigationMaxMinutes is INVESTIGATION_MAX_MINUTES: the time budget
	// of one run in minutes, 1 to 60, default 10 (ADR 0024 decision 4).
	InvestigationMaxMinutes int
	// AnthropicAPIKey is ANTHROPIC_API_KEY, the key of the api investigator
	// (ADR 0033 decision 3), or the zero Secret when it is unset. It is never
	// empty when Investigator is "api"; the other modes do not use it. It is
	// never logged.
	AnthropicAPIKey Secret
	// InvestigationRetentionDays is INVESTIGATION_RETENTION_DAYS: how many
	// days an investigation is kept, 2 to 3650, default 90 (ADR 0032 §3).
	InvestigationRetentionDays int
	// WebhookPayloadRetentionDays is WEBHOOK_PAYLOAD_RETENTION_DAYS: how
	// many days the payload of an alert event is kept, 1 to 3650, default 30
	// (ADR 0032 §3).
	WebhookPayloadRetentionDays int
	// TokenRetentionDays is TOKEN_RETENTION_DAYS: how many days an ended
	// credential is kept, 1 to 3650, default 30 (ADR 0032 §3).
	TokenRetentionDays int
}

// VarError reports one environment variable with a bad value.
type VarError struct {
	// Name is the environment variable name.
	Name string
	// Reason is a phrase saying what is wrong that never contains the
	// variable's value.
	Reason string
}

// Error returns "<Name>: <Reason>".
func (e *VarError) Error() string {
	return e.Name + ": " + e.Reason
}

// Load reads the configuration through getenv and validates it. On failure
// the error joins one *VarError per bad variable, in the order PUBLIC_URL,
// DISPLAY_TZ, LISTEN_ADDR, LOG_LEVEL, DATA_DIR, GOOGLE_CLIENT_ID,
// GOOGLE_CLIENT_SECRET, ALLOWED_EMAILS, ALLOWED_DOMAINS, ADMIN_EMAILS,
// TRUSTED_IP_HEADER, DOCUMENT_MAX_FILE_MB, DOCUMENT_MAX_TOTAL_MB,
// STACK_MAX_FILE_MB, SMTP_HOST, SMTP_TLS, SMTP_PORT, SMTP_USERNAME,
// SMTP_PASSWORD, SMTP_FROM, GOOGLE_CHAT_WEBHOOK_URL, ZERO_WIRE_ENABLED,
// NEW_RELIC_USER_API_KEY, NEW_RELIC_ACCOUNT_ID, NEW_RELIC_REGION,
// COMPANY_MCP_URL, COMPANY_MCP_TOKEN, COMPANY_MCP_TOOLS,
// COMPANY_MCP_REPO_ARG, INVESTIGATOR, MODEL, INVESTIGATION_CONCURRENCY,
// INVESTIGATION_MAX_TOKENS, INVESTIGATION_MAX_TURNS,
// INVESTIGATION_MAX_MINUTES, ANTHROPIC_API_KEY, INVESTIGATION_RETENTION_DAYS,
// WEBHOOK_PAYLOAD_RETENTION_DAYS, TOKEN_RETENTION_DAYS.
func Load(getenv func(string) string) (Config, error) {
	var (
		cfg  Config
		errs []error
		err  error
	)

	if cfg.PublicURL, err = parsePublicURL(getenv("PUBLIC_URL")); err != nil {
		errs = append(errs, err)
	}
	if cfg.DisplayTZ, cfg.DisplayLocation, err = parseDisplayTZ(getenv("DISPLAY_TZ")); err != nil {
		errs = append(errs, err)
	}
	if cfg.ListenAddr, err = parseListenAddr(getenv("LISTEN_ADDR")); err != nil {
		errs = append(errs, err)
	}
	if cfg.LogLevel, err = parseLogLevel(getenv("LOG_LEVEL")); err != nil {
		errs = append(errs, err)
	}
	if cfg.DataDir, err = parseDataDir(getenv("DATA_DIR")); err != nil {
		errs = append(errs, err)
	}
	if cfg.GoogleClientID, err = parseClientID(getenv("GOOGLE_CLIENT_ID")); err != nil {
		errs = append(errs, err)
	}
	if cfg.GoogleClientSecret, err = parseClientSecret(getenv("GOOGLE_CLIENT_SECRET")); err != nil {
		errs = append(errs, err)
	}
	var allowErrs []error
	cfg.AllowedEmails, cfg.AllowedDomains, cfg.AdminEmails, allowErrs = parseAllowlist(
		getenv("ALLOWED_EMAILS"), getenv("ALLOWED_DOMAINS"), getenv("ADMIN_EMAILS"))
	errs = append(errs, allowErrs...)
	if cfg.TrustedIPHeader, err = parseTrustedIPHeader(getenv("TRUSTED_IP_HEADER")); err != nil {
		errs = append(errs, err)
	}
	if cfg.DocumentMaxFileBytes, err = parseMB(getenv("DOCUMENT_MAX_FILE_MB"),
		"DOCUMENT_MAX_FILE_MB", defaultDocumentMaxFileMB, maxDocumentMaxFileMB, reasonFileMB); err != nil {
		errs = append(errs, err)
	}
	if cfg.DocumentMaxTotalBytes, err = parseMB(getenv("DOCUMENT_MAX_TOTAL_MB"),
		"DOCUMENT_MAX_TOTAL_MB", defaultDocumentMaxTotalMB, maxDocumentMaxTotalMB, reasonTotalMB); err != nil {
		errs = append(errs, err)
	}
	if cfg.StackMaxFileBytes, err = parseMB(getenv("STACK_MAX_FILE_MB"),
		"STACK_MAX_FILE_MB", defaultStackMaxFileMB, maxStackMaxFileMB, reasonStackMB); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, parseSMTP(getenv, &cfg)...)
	if cfg.GoogleChatWebhookURL, cfg.GoogleChatSpace, err = parseChatWebhook(
		getenv("GOOGLE_CHAT_WEBHOOK_URL")); err != nil {
		errs = append(errs, err)
	}
	if cfg.ZeroWireEnabled, err = parseBool(getenv("ZERO_WIRE_ENABLED"), "ZERO_WIRE_ENABLED", true); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, parseNewRelic(getenv, &cfg)...)
	errs = append(errs, parseCompanyMCP(getenv, &cfg)...)
	errs = append(errs, parseInvestigation(getenv, &cfg)...)
	errs = append(errs, parseAnthropic(getenv, &cfg)...)
	errs = append(errs, parseRetention(getenv, &cfg)...)

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

// LogAttrs returns the configuration as log attributes. The allow lists
// appear as counts, so no email is logged, and the client secret is left out.
// The notification channels appear only as whether each is configured, so no
// SMTP or Chat value is logged, and New Relic the same way, without its key,
// account or region. The company MCP appears as whether it is configured and
// how many tools are allowed, without its URL, token, tool names or argument.
// The investigator appears as its mode ("off" when there is none), its model
// and how many runs may run at once; the run budgets and the Anthropic key are
// left out. The retention periods appear in days.
// A future secret field must be a Secret.
func (c Config) LogAttrs() []slog.Attr {
	return []slog.Attr{
		slog.String("public_url", c.PublicURL),
		slog.String("display_tz", c.DisplayTZ),
		slog.String("listen_addr", c.ListenAddr),
		slog.String("log_level", c.LogLevel.String()),
		slog.String("data_dir", c.DataDir),
		slog.Int("allowed_emails", len(c.AllowedEmails)),
		slog.Int("allowed_domains", len(c.AllowedDomains)),
		slog.Int("admin_emails", len(c.AdminEmails)),
		slog.String("trusted_ip_header", c.TrustedIPHeader),
		slog.Int64("document_max_file_bytes", c.DocumentMaxFileBytes),
		slog.Int64("document_max_total_bytes", c.DocumentMaxTotalBytes),
		slog.Int64("stack_max_file_bytes", c.StackMaxFileBytes),
		slog.Bool("email_configured", c.EmailConfigured()),
		slog.Bool("chat_configured", c.ChatConfigured()),
		slog.Bool("zero_wire_enabled", c.ZeroWireEnabled),
		slog.Bool("new_relic_configured", c.NewRelicConfigured()),
		slog.Bool("company_mcp_configured", c.CompanyMCPConfigured()),
		slog.Int("company_mcp_tools", len(c.CompanyMCPTools)),
		slog.String("investigator", c.logInvestigator()),
		slog.String("model", c.Model),
		slog.Int("investigation_concurrency", c.InvestigationConcurrency),
		slog.Int("investigation_retention_days", c.InvestigationRetentionDays),
		slog.Int("webhook_payload_retention_days", c.WebhookPayloadRetentionDays),
		slog.Int("token_retention_days", c.TokenRetentionDays),
	}
}

func parsePublicURL(raw string) (string, error) {
	const name = "PUBLIC_URL"
	if raw == "" {
		return "", &VarError{Name: name, Reason: reasonRequired}
	}
	bad := &VarError{Name: name, Reason: reasonPublicURL}

	// url.Parse drops an empty query or fragment ("?" or "#"), so check the
	// raw value first.
	if strings.ContainsAny(raw, "?#") {
		return "", bad
	}
	u, err := url.Parse(raw)
	if err != nil {
		// The parse error quotes the raw value; it is deliberately dropped.
		return "", bad
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil ||
		u.Hostname() == "" || (u.Path != "" && u.Path != "/") {
		return "", bad
	}
	port := u.Port()
	if port == "" {
		// Port() is also empty for "host:", which is not a valid origin.
		if strings.HasSuffix(u.Host, ":") {
			return "", bad
		}
	} else if !validPort(port) || port[0] == '0' {
		// A leading zero ("0443") would defeat the canonical form below.
		return "", bad
	}
	if !validHost(u) {
		return "", bad
	}

	host := strings.ToLower(u.Host)
	if port == "443" {
		// 443 is the https default; store the origin without it.
		host = strings.TrimSuffix(host, ":443")
	}
	return "https://" + host, nil
}

// validHost reports whether u's host is a bracketed IPv6 literal with no
// zone, or a name (or IPv4 address) made only of hostnamePattern characters.
func validHost(u *url.URL) bool {
	name := strings.ToLower(u.Hostname())
	if strings.HasPrefix(u.Host, "[") {
		addr, err := netip.ParseAddr(name)
		return err == nil && addr.Is6() && addr.Zone() == ""
	}
	return hostnamePattern.MatchString(name)
}

func parseDisplayTZ(raw string) (string, *time.Location, error) {
	const name = "DISPLAY_TZ"
	if raw == "" {
		raw = defaultDisplayTZ
	}
	if raw == "Local" {
		return "", nil, &VarError{Name: name, Reason: reasonLocalZone}
	}
	loc, err := time.LoadLocation(raw)
	if err != nil {
		return "", nil, &VarError{Name: name, Reason: reasonTimeZone}
	}
	return raw, loc, nil
}

func parseListenAddr(raw string) (string, error) {
	if raw == "" {
		raw = defaultListenAddr
	}
	_, port, err := net.SplitHostPort(raw)
	if err != nil || !validPort(port) {
		return "", &VarError{Name: "LISTEN_ADDR", Reason: reasonListenAddr}
	}
	return raw, nil
}

func parseLogLevel(raw string) (slog.Level, error) {
	if raw == "" {
		raw = defaultLogLevel
	}
	switch strings.ToLower(raw) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, &VarError{Name: "LOG_LEVEL", Reason: reasonLogLevel}
	}
}

// parseDataDir returns raw, or the default when it is empty, as a cleaned
// absolute path. A trailing slash is accepted and removed.
func parseDataDir(raw string) (string, error) {
	if raw == "" {
		raw = defaultDataDir
	}
	if !filepath.IsAbs(raw) {
		return "", &VarError{Name: "DATA_DIR", Reason: reasonDataDir}
	}
	return filepath.Clean(raw), nil
}

func parseClientID(raw string) (string, error) {
	const name = "GOOGLE_CLIENT_ID"
	if raw == "" {
		return "", &VarError{Name: name, Reason: reasonRequired}
	}
	if !printableNoSpace(raw) {
		return "", &VarError{Name: name, Reason: reasonPrintable}
	}
	return raw, nil
}

// parseClientSecret refuses a byte outside printable ASCII, such as a
// trailing newline pasted with the secret, which Google would reject at the
// first sign-in instead of at start.
func parseClientSecret(raw string) (Secret, error) {
	const name = "GOOGLE_CLIENT_SECRET"
	if raw == "" {
		return Secret{}, &VarError{Name: name, Reason: reasonRequired}
	}
	if !printableNoSpace(raw) {
		return Secret{}, &VarError{Name: name, Reason: reasonPrintable}
	}
	return NewSecret(raw), nil
}

// printableNoSpace reports whether every byte of s is printable ASCII
// without the space: '!' (0x21) to '~' (0x7E).
func printableNoSpace(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '!' || s[i] > '~' {
			return false
		}
	}
	return true
}

// parseAllowlist parses ALLOWED_EMAILS, ALLOWED_DOMAINS and ADMIN_EMAILS and
// returns their errors in that order. Emails follow auth.NormalizeEmail and
// domains auth.NormalizeDomain, the one grammar of ADR 0007 §1. At least one
// of the two allow lists must be non-empty, and every admin must be in
// ALLOWED_EMAILS (ADR 0002 §1). Each check runs only when the lists it reads
// parsed cleanly, so one typo is reported once; with both allow lists empty,
// only that is reported, not the admins outside them.
func parseAllowlist(rawEmails, rawDomains, rawAdmins string) (emails, domains, admins []string, errs []error) {
	emails, emailsOK := parseList(rawEmails, auth.NormalizeEmail)
	domains, domainsOK := parseList(rawDomains, auth.NormalizeDomain)
	admins, adminsOK := parseList(rawAdmins, auth.NormalizeEmail)

	noList := emailsOK && domainsOK && len(emails) == 0 && len(domains) == 0
	switch {
	case !emailsOK:
		errs = append(errs, &VarError{Name: "ALLOWED_EMAILS", Reason: reasonEmailList})
	case noList:
		errs = append(errs, &VarError{Name: "ALLOWED_EMAILS", Reason: reasonNoAllowed})
	}
	if !domainsOK {
		errs = append(errs, &VarError{Name: "ALLOWED_DOMAINS", Reason: reasonDomainList})
	}
	switch {
	case !adminsOK:
		errs = append(errs, &VarError{Name: "ADMIN_EMAILS", Reason: reasonEmailList})
	case emailsOK && !noList:
		missing := 0
		for _, a := range admins {
			if _, found := slices.BinarySearch(emails, a); !found {
				missing++
			}
		}
		if missing > 0 {
			// The count, not the emails: an error never echoes a value.
			errs = append(errs, &VarError{
				Name:   "ADMIN_EMAILS",
				Reason: fmt.Sprintf("must be a subset of ALLOWED_EMAILS (%d not listed there)", missing),
			})
		}
	}
	return emails, domains, admins, errs
}

// parseList splits raw on commas, trims ASCII whitespace from each entry and
// passes it to normalize. It returns the normalised entries sorted and
// deduplicated, or false when an entry is empty or refused. A raw made only
// of ASCII whitespace is an empty list. Other whitespace, such as U+00A0, is
// not trimmed, so the entry is refused as non-ASCII.
func parseList(raw string, normalize func(string) (string, bool)) ([]string, bool) {
	if strings.Trim(raw, asciiSpace) == "" {
		return nil, true
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		v, ok := normalize(strings.Trim(p, asciiSpace))
		if !ok {
			return nil, false
		}
		out = append(out, v)
	}
	slices.Sort(out)
	return slices.Compact(out), true
}

// parseTrustedIPHeader returns raw in canonical header form, or "" when it is
// empty. raw must be an RFC 9110 token, so a space or a colon is refused.
func parseTrustedIPHeader(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if strings.Trim(raw, headerNameChars) != "" {
		return "", &VarError{Name: "TRUSTED_IP_HEADER", Reason: reasonHeaderName}
	}
	return textproto.CanonicalMIMEHeaderKey(raw), nil
}

// parseMB returns raw, or def when it is empty, as a number of MB from 1 to
// limit, converted to bytes. Only ASCII digits are allowed, so a sign, a
// space, a fraction or a unit is refused with reason, which never quotes
// raw.
func parseMB(raw, name string, def, limit int64, reason string) (int64, error) {
	if raw == "" {
		return def * bytesPerMB, nil
	}
	if strings.Trim(raw, "0123456789") != "" {
		return 0, &VarError{Name: name, Reason: reason}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 1 || n > limit {
		return 0, &VarError{Name: name, Reason: reason}
	}
	return n * bytesPerMB, nil
}

// parseBool reads a switch: "" gives def, and only the exact words "true"
// and "false" are accepted, so a typo fails start instead of silently
// picking a value (ADR 0018 decision 3).
func parseBool(raw, name string, def bool) (bool, error) {
	switch raw {
	case "":
		return def, nil
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, &VarError{Name: name, Reason: reasonBool}
}

// validPort reports whether s is a decimal port from 1 to 65535. Only ASCII
// digits are allowed, so "+80" and service names such as "http" fail.
func validPort(s string) bool {
	if s == "" || len(s) > 5 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}
