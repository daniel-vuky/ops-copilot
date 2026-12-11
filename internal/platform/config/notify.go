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

// maxHostNameLen and maxLabelLen are the DNS limits on a host name and on
// one of its labels, in bytes.
const (
	maxHostNameLen = 253
	maxLabelLen    = 63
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
	reasonSMTPHost     = "must be a host name of at most 253 bytes or an IP address, with no port, brackets or zone"
	reasonSMTPNoHost   = "is required when another SMTP_ variable is set"
	reasonSMTPTLS      = "must be starttls or tls"
	reasonSMTPPort     = "must be a whole number from 1 to 65535"
	reasonSMTPUsername = "is required when SMTP_PASSWORD is set"
	reasonSMTPPassword = "is required when SMTP_USERNAME is set"
	reasonSMTPControl  = "must not contain control characters"
	reasonSMTPFromNeed = "is required when SMTP_HOST is set"
	reasonSMTPFrom     = "must be one ASCII email address with a dotted domain"
	reasonChatURL      = "must be https://chat.googleapis.com/v1/spaces/<space>/messages with exactly " +
		"the query parameters key and token, each printable ASCII, no user info, no port but 443 and no fragment"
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
// SMTP_USERNAME, SMTP_PASSWORD, SMTP_FROM. With SMTP_HOST empty, email is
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

	errs = append(errs, parseSMTPCredentials(username, password, cfg)...)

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

// parseSMTPCredentials stores SMTP_USERNAME and SMTP_PASSWORD in cfg when
// both or neither are set and neither holds a C0 control character or DEL.
// Spaces and non-ASCII stay legal: AUTH PLAIN and AUTH LOGIN send both
// base64-encoded.
func parseSMTPCredentials(username, password string, cfg *Config) []error {
	switch {
	case username != "" && password == "":
		return []error{&VarError{Name: "SMTP_PASSWORD", Reason: reasonSMTPPassword}}
	case username == "" && password != "":
		return []error{&VarError{Name: "SMTP_USERNAME", Reason: reasonSMTPUsername}}
	}
	var errs []error
	if hasControl(username) {
		errs = append(errs, &VarError{Name: "SMTP_USERNAME", Reason: reasonSMTPControl})
	}
	if hasControl(password) {
		errs = append(errs, &VarError{Name: "SMTP_PASSWORD", Reason: reasonSMTPControl})
	}
	if len(errs) > 0 {
		return errs
	}
	cfg.SMTPUsername = username
	if password != "" {
		cfg.SMTPPassword = NewSecret(password)
	}
	return nil
}

// hasControl reports whether s holds a C0 control character or DEL, such as
// a newline pasted with a password.
func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < ' ' || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// parseSMTPHost returns raw as an IP literal in canonical form, with no
// zone, or as a host name lower-cased: hostnamePattern, at most 253 bytes,
// labels of 1 to 63 bytes that neither start nor end with '-', and a last
// label that is not all digits, so a dotted number that is not an IP
// address (999.1.1.1) is refused. Brackets, a port, whitespace and control
// characters are refused, so callers can join the host and port with
// net.JoinHostPort.
func parseSMTPHost(raw string) (string, bool) {
	if len(raw) > maxHostNameLen || !printableNoSpace(raw) {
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
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if l == "" || len(l) > maxLabelLen || l[0] == '-' || l[len(l)-1] == '-' {
			return "", false
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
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
	// url.Parse decodes %C5%BF in a host to U+017F, which EqualFold folds
	// to "s"; ADR 0017 decision 3 compares ignoring ASCII case only, so a
	// non-ASCII host is refused first.
	if !strings.EqualFold(u.Scheme, "https") || u.Opaque != "" || u.User != nil ||
		!printableNoSpace(u.Host) || !strings.EqualFold(u.Hostname(), chatHost) {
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
	if !ok || !chatSpacePattern.MatchString(space) {
		return Secret{}, "", bad
	}
	key, token, ok := parseChatQuery(u.RawQuery)
	if !ok {
		return Secret{}, "", bad
	}
	// The query is rebuilt from the values checked, so what is stored is
	// exactly what was validated.
	return NewSecret("https://" + chatHost + u.Path +
		"?key=" + url.QueryEscape(key) + "&token=" + url.QueryEscape(token)), space, nil
}

// parseChatQuery returns the decoded key and token of rawQuery when it holds
// exactly those two parameters, once each, each decoding to printable ASCII
// with no space. The raw values may be percent-encoded.
func parseChatQuery(rawQuery string) (key, token string, ok bool) {
	q, err := url.ParseQuery(rawQuery)
	if err != nil || len(q) != 2 {
		return "", "", false
	}
	k, t := q["key"], q["token"]
	if len(k) != 1 || len(t) != 1 || k[0] == "" || t[0] == "" ||
		!printableNoSpace(k[0]) || !printableNoSpace(t[0]) {
		return "", "", false
	}
	return k[0], t[0], true
}
