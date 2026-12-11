package config

import (
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// SMTP TLS modes of ADR 0017 decision 3. There is no unencrypted mode.
const (
	smtpTLSStartTLS = "starttls"
	smtpTLSImplicit = "tls"
)

// Default SMTP ports per TLS mode (ADR 0017 decision 3).
const (
	defaultSMTPPortStartTLS = 587
	defaultSMTPPortImplicit = 465
)

// The Google Chat incoming webhook URL of ADR 0017 decision 3:
// https://chat.googleapis.com/v1/spaces/<space>/messages?key=...&token=...
const (
	chatHost       = "chat.googleapis.com"
	chatPathPrefix = "/v1/spaces/"
	chatPathSuffix = "/messages"
)

// chatSpacePattern is the <space> of a Chat webhook URL: 1 to 64 ASCII
// letters, digits, '-' or '_'.
var chatSpacePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Fixed error reasons for the notification variables. Like the others, they
// never contain the raw value.
const (
	reasonSMTPHost     = "must be a host name or an IP address, with no port, brackets or zone"
	reasonSMTPNoHost   = "is required when another SMTP_ variable is set"
	reasonSMTPTLS      = "must be starttls or tls"
	reasonSMTPPort     = "must be a whole number from 1 to 65535"
	reasonSMTPUsername = "is required when SMTP_PASSWORD is set"
	reasonSMTPPassword = "is required when SMTP_USERNAME is set"
	reasonSMTPFromNeed = "is required when SMTP_HOST is set"
	reasonSMTPFrom     = "must be one ASCII email address with a dotted domain"
	reasonChatURL      = "must be https://chat.googleapis.com/v1/spaces/<space>/messages with exactly " +
		"the query parameters key and token, no user info, no port but 443 and no fragment"
)

// EmailConfigured reports whether SMTP_HOST is set, so email notifications
// have a channel (ADR 0017 decision 2).
func (c Config) EmailConfigured() bool {
	return c.SMTPHost != ""
}

// ChatConfigured reports whether GOOGLE_CHAT_WEBHOOK_URL is set, so Chat
// notifications have a channel (ADR 0017 decision 2).
func (c Config) ChatConfigured() bool {
	return c.GoogleChatSpace != ""
}

// parseSMTP reads the SMTP_* variables of ADR 0017 decision 3 into cfg and
// returns their errors in the order SMTP_HOST, SMTP_TLS, SMTP_PORT,
// SMTP_USERNAME or SMTP_PASSWORD, SMTP_FROM. With SMTP_HOST empty, email is
// not configured, and any other SMTP_* variable set is one SMTP_HOST error.
func parseSMTP(getenv func(string) string, cfg *Config) []error {
	host := getenv("SMTP_HOST")
	rawTLS := getenv("SMTP_TLS")
	rawPort := getenv("SMTP_PORT")
	username := getenv("SMTP_USERNAME")
	password := getenv("SMTP_PASSWORD")
	rawFrom := getenv("SMTP_FROM")

	if host == "" {
		if rawTLS != "" || rawPort != "" || username != "" || password != "" || rawFrom != "" {
			return []error{&VarError{Name: "SMTP_HOST", Reason: reasonSMTPNoHost}}
		}
		return nil
	}

	var errs []error
	var ok bool
	if cfg.SMTPHost, ok = parseSMTPHost(host); !ok {
		errs = append(errs, &VarError{Name: "SMTP_HOST", Reason: reasonSMTPHost})
	}

	defaultPort := defaultSMTPPortStartTLS
	switch strings.ToLower(rawTLS) {
	case "", smtpTLSStartTLS:
		cfg.SMTPTLS = smtpTLSStartTLS
	case smtpTLSImplicit:
		cfg.SMTPTLS = smtpTLSImplicit
		defaultPort = defaultSMTPPortImplicit
	default:
		errs = append(errs, &VarError{Name: "SMTP_TLS", Reason: reasonSMTPTLS})
	}

	switch {
	case rawPort == "":
		cfg.SMTPPort = defaultPort
	case validPort(rawPort):
		// validPort admits only 1 to 65535 in ASCII digits, so Atoi cannot
		// fail here.
		cfg.SMTPPort, _ = strconv.Atoi(rawPort)
	default:
		errs = append(errs, &VarError{Name: "SMTP_PORT", Reason: reasonSMTPPort})
	}

	switch {
	case username != "" && password == "":
		errs = append(errs, &VarError{Name: "SMTP_PASSWORD", Reason: reasonSMTPPassword})
	case username == "" && password != "":
		errs = append(errs, &VarError{Name: "SMTP_USERNAME", Reason: reasonSMTPUsername})
	default:
		cfg.SMTPUsername = username
		if password != "" {
			cfg.SMTPPassword = NewSecret(password)
		}
	}

	switch from, fromOK := auth.NormalizeEmail(rawFrom); {
	case rawFrom == "":
		errs = append(errs, &VarError{Name: "SMTP_FROM", Reason: reasonSMTPFromNeed})
	case !fromOK:
		errs = append(errs, &VarError{Name: "SMTP_FROM", Reason: reasonSMTPFrom})
	default:
		cfg.SMTPFrom = from
	}
	return errs
}

// parseSMTPHost returns raw as an IP literal in canonical form, with no
// zone, or as a host name of hostnamePattern lower-cased. Brackets, a port,
// whitespace and control characters are refused, so callers can join the
// host and port with net.JoinHostPort.
func parseSMTPHost(raw string) (string, bool) {
	if !printableNoSpace(raw) {
		return "", false
	}
	if addr, err := netip.ParseAddr(raw); err == nil {
		if addr.Zone() != "" {
			return "", false
		}
		return addr.String(), true
	}
	name := strings.ToLower(raw)
	if !hostnamePattern.MatchString(name) {
		return "", false
	}
	return name, true
}

// parseChatWebhook returns the GOOGLE_CHAT_WEBHOOK_URL of ADR 0017 decision 3
// as a Secret, rebuilt on the canonical host with no port, and its <space>.
// Empty means Chat is not configured. The raw value is checked for
// printable ASCII before url.Parse, whose error would quote it.
func parseChatWebhook(raw string) (Secret, string, error) {
	if raw == "" {
		return Secret{}, "", nil
	}
	bad := &VarError{Name: "GOOGLE_CHAT_WEBHOOK_URL", Reason: reasonChatURL}

	// url.Parse drops an empty fragment ("#"), so check the raw value first.
	if !printableNoSpace(raw) || strings.Contains(raw, "#") {
		return Secret{}, "", bad
	}
	u, err := url.Parse(raw)
	if err != nil {
		// The parse error quotes the raw value; it is deliberately dropped.
		return Secret{}, "", bad
	}
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil ||
		!strings.EqualFold(u.Hostname(), chatHost) {
		return Secret{}, "", bad
	}
	// Port() is "" both with no port and for "host:", which is refused.
	if port := u.Port(); port != "443" && (port != "" || strings.HasSuffix(u.Host, ":")) {
		return Secret{}, "", bad
	}
	// Any percent-encoding in the path is refused; EscapedPath holds it
	// whether or not url.Parse kept a RawPath.
	if strings.Contains(u.EscapedPath(), "%") {
		return Secret{}, "", bad
	}
	space, ok := strings.CutPrefix(u.Path, chatPathPrefix)
	if ok {
		space, ok = strings.CutSuffix(space, chatPathSuffix)
	}
	if !ok || !chatSpacePattern.MatchString(space) || !validChatQuery(u.RawQuery) {
		return Secret{}, "", bad
	}
	return NewSecret("https://" + chatHost + u.Path + "?" + u.RawQuery), space, nil
}

// validChatQuery reports whether rawQuery holds exactly the parameters key
// and token, once each and not empty. Their values may be percent-encoded.
func validChatQuery(rawQuery string) bool {
	q, err := url.ParseQuery(rawQuery)
	if err != nil || len(q) != 2 {
		return false
	}
	for _, name := range []string{"key", "token"} {
		if v := q[name]; len(v) != 1 || v[0] == "" {
			return false
		}
	}
	return true
}
