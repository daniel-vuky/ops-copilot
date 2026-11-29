// Package config loads and validates the process configuration from
// environment variables (ADR 0001 §2). It reports every bad variable at once
// and never echoes a raw value in an error.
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
	reasonClientID   = "must be printable ASCII with no whitespace"
	reasonEmailList  = "must be a comma-separated list of ASCII email addresses with a dotted domain"
	reasonDomainList = "must be a comma-separated list of host names with at least one dot"
	reasonNoAllowed  = "is required when ALLOWED_DOMAINS is empty"
	reasonHeaderName = "must be an HTTP header name (an RFC 9110 token)"
)

// maxEmailLen is the longest email accepted, in bytes (RFC 5321 §4.5.3.1.3
// path limit less the angle brackets).
const maxEmailLen = 254

// localPartChars are the bytes allowed in the local part of an email: the
// RFC 5322 atext characters (lower-case letters only, since emails are
// lower-cased first) plus the dot.
const localPartChars = "abcdefghijklmnopqrstuvwxyz0123456789!#$%&'*+-/=?^_`{|}~."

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
}

// VarError reports one environment variable with a bad value.
type VarError struct {
	// Name is the environment variable name.
	Name string
	// Reason is a fixed phrase saying what is wrong. It never contains the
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
// TRUSTED_IP_HEADER.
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

	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return cfg, nil
}

// LogAttrs returns the configuration as log attributes. The allow lists
// appear as counts, so no email is logged, and the client secret is left out.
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
	for i := 0; i < len(raw); i++ {
		// Printable ASCII without the space: '!' (0x21) to '~' (0x7E).
		if raw[i] < '!' || raw[i] > '~' {
			return "", &VarError{Name: name, Reason: reasonClientID}
		}
	}
	return raw, nil
}

func parseClientSecret(raw string) (Secret, error) {
	if raw == "" {
		return Secret{}, &VarError{Name: "GOOGLE_CLIENT_SECRET", Reason: reasonRequired}
	}
	return NewSecret(raw), nil
}

// parseAllowlist parses ALLOWED_EMAILS, ALLOWED_DOMAINS and ADMIN_EMAILS and
// returns their errors in that order. At least one of the two allow lists
// must be non-empty, and every admin must be in ALLOWED_EMAILS (ADR 0002 §1).
// Each check runs only when the lists it reads parsed cleanly, so one typo is
// reported once.
func parseAllowlist(rawEmails, rawDomains, rawAdmins string) (emails, domains, admins []string, errs []error) {
	emails, emailsOK := parseList(rawEmails, normalizeEmail)
	domains, domainsOK := parseList(rawDomains, normalizeDomain)
	admins, adminsOK := parseList(rawAdmins, normalizeEmail)

	switch {
	case !emailsOK:
		errs = append(errs, &VarError{Name: "ALLOWED_EMAILS", Reason: reasonEmailList})
	case domainsOK && len(emails) == 0 && len(domains) == 0:
		errs = append(errs, &VarError{Name: "ALLOWED_EMAILS", Reason: reasonNoAllowed})
	}
	if !domainsOK {
		errs = append(errs, &VarError{Name: "ALLOWED_DOMAINS", Reason: reasonDomainList})
	}
	switch {
	case !adminsOK:
		errs = append(errs, &VarError{Name: "ADMIN_EMAILS", Reason: reasonEmailList})
	case emailsOK:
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

// normalizeEmail returns s lower-cased when it is an email of this grammar,
// which auth.NormalizeEmail must also accept:
//
//	email  = local "@" domain          ; at most 254 bytes, ASCII only
//	local  = 1*( atext / "." )         ; RFC 5322 atext, any dot placement
//	domain = a host name matching hostnamePattern with at least one dot
//
// Upper-case ASCII letters are folded to lower case. Any non-ASCII byte is
// refused before folding, so U+212A KELVIN SIGN never becomes "k". Quoted
// local parts, display names ("A <a@example.com>") and address literals are
// refused.
func normalizeEmail(s string) (string, bool) {
	if s == "" || len(s) > maxEmailLen || !isASCII(s) {
		return "", false
	}
	s = strings.ToLower(s)
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || strings.Trim(local, localPartChars) != "" {
		return "", false
	}
	// A second "@" lands in domain, which the host-name check refuses.
	if _, ok := normalizeDomain(domain); !ok {
		return "", false
	}
	return s, true
}

// normalizeDomain returns s lower-cased when it is an ASCII host name that
// matches hostnamePattern and holds at least one dot.
func normalizeDomain(s string) (string, bool) {
	if !isASCII(s) {
		return "", false
	}
	s = strings.ToLower(s)
	if !strings.Contains(s, ".") || !hostnamePattern.MatchString(s) {
		return "", false
	}
	return s, true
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

// isASCII reports whether every byte of s is below 0x80.
func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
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
