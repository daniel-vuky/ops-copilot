package config

import (
	"net/url"
	"regexp"
	"strings"
)

// Limits of the company MCP variables (ADR 0023 decision 2). The ADR sets no
// limit for the URL; this one keeps a mistake from being accepted.
const (
	maxCompanyMCPURLBytes = 2048
	minCompanyMCPToken    = 16
	maxCompanyMCPToken    = 4096
	maxCompanyMCPTools    = 20
)

// The names ADR 0023 decision 2 accepts. Without the m flag, $ matches at the
// end of the text only, so a trailing newline is refused.
var (
	companyMCPToolPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
	companyMCPRepoArgPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// Fixed error reasons for the company MCP variables. Like the others, they
// never contain the raw value.
const (
	reasonCompanyMCPNeed        = "is required when another COMPANY_MCP_ variable is set"
	reasonCompanyMCPNeedRepoArg = "is required when COMPANY_MCP_TOOLS is not empty"
	reasonCompanyMCPURL         = "must be an https URL of at most 2048 printable ASCII characters: " +
		"https://host[:port][/path] with no query, fragment or user info"
	reasonCompanyMCPToken = "must be 16 to 4096 printable ASCII characters with no whitespace" //nolint:gosec // G101: a fixed error reason, not a credential
	reasonCompanyMCPTools = "must be a comma-separated list of at most 20 different tool names, " +
		"each 1 to 40 ASCII letters, digits, underscores or hyphens"
	reasonCompanyMCPRepoArg = "must be 1 to 64 ASCII letters, digits, underscores or hyphens"
)

// CompanyMCPConfigured reports whether the company MCP proxy is on (ADR 0023
// decision 2). Load sets the URL and the token together or not at all.
func (c Config) CompanyMCPConfigured() bool {
	return c.CompanyMCPURL != ""
}

// CompanyMCPTokenSet reports whether the company MCP token is set, for the
// server configuration view (ADR 0023 decision 10). It looks at the value
// without revealing it, since that view never calls Reveal (ADR 0019).
func (c Config) CompanyMCPTokenSet() bool {
	return c.CompanyMCPToken.v != nil && *c.CompanyMCPToken.v != ""
}

// parseCompanyMCP reads the COMPANY_MCP_* variables of ADR 0023 decision 2
// into cfg and returns their errors in the order COMPANY_MCP_URL,
// COMPANY_MCP_TOKEN, COMPANY_MCP_TOOLS, COMPANY_MCP_REPO_ARG. With none of
// them set, the proxy is off; with any of them set, both the URL and the
// token are required, and the argument too when tools are listed.
func parseCompanyMCP(getenv func(string) string, cfg *Config) []error {
	rawURL := getenv("COMPANY_MCP_URL")
	token := getenv("COMPANY_MCP_TOKEN")
	rawTools := getenv("COMPANY_MCP_TOOLS")
	repoArg := getenv("COMPANY_MCP_REPO_ARG")

	if rawURL == "" && token == "" && rawTools == "" && repoArg == "" {
		return nil
	}

	var errs []error
	switch mcpURL, ok := parseCompanyMCPURL(rawURL); {
	case rawURL == "":
		errs = append(errs, &VarError{Name: "COMPANY_MCP_URL", Reason: reasonCompanyMCPNeed})
	case !ok:
		errs = append(errs, &VarError{Name: "COMPANY_MCP_URL", Reason: reasonCompanyMCPURL})
	default:
		cfg.CompanyMCPURL = mcpURL
	}

	switch {
	case token == "":
		errs = append(errs, &VarError{Name: "COMPANY_MCP_TOKEN", Reason: reasonCompanyMCPNeed})
	case len(token) < minCompanyMCPToken, len(token) > maxCompanyMCPToken, !printableNoSpace(token):
		errs = append(errs, &VarError{Name: "COMPANY_MCP_TOKEN", Reason: reasonCompanyMCPToken})
	default:
		cfg.CompanyMCPToken = NewSecret(token)
	}

	tools, ok := parseCompanyMCPTools(rawTools)
	if ok {
		cfg.CompanyMCPTools = tools
	} else {
		errs = append(errs, &VarError{Name: "COMPANY_MCP_TOOLS", Reason: reasonCompanyMCPTools})
	}

	// A refused list is not empty, so it needs the argument as well: both
	// mistakes are reported at once.
	needRepoArg := !ok || len(tools) > 0
	switch {
	case repoArg == "" && needRepoArg:
		errs = append(errs, &VarError{Name: "COMPANY_MCP_REPO_ARG", Reason: reasonCompanyMCPNeedRepoArg})
	case repoArg != "" && !companyMCPRepoArgPattern.MatchString(repoArg):
		errs = append(errs, &VarError{Name: "COMPANY_MCP_REPO_ARG", Reason: reasonCompanyMCPRepoArg})
	default:
		cfg.CompanyMCPRepoArg = repoArg
	}
	return errs
}

// parseCompanyMCPURL returns raw with its scheme and host in lower case and
// its port and path as written, or false when it is not an https URL of the
// form in reasonCompanyMCPURL. The host follows the rules of PUBLIC_URL.
func parseCompanyMCPURL(raw string) (string, bool) {
	// url.Parse drops an empty query or fragment ("?" or "#") and accepts a
	// blank in a path, so check the raw value first.
	if len(raw) > maxCompanyMCPURLBytes || !printableNoSpace(raw) || strings.ContainsAny(raw, "?#") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		// The parse error quotes the raw value; it is deliberately dropped.
		return "", false
	}
	if u.Scheme != "https" || u.Opaque != "" || u.User != nil || !validHost(u) {
		return "", false
	}
	port := u.Port()
	if port == "" {
		// Port() is also empty for "host:", which is not a valid origin.
		if strings.HasSuffix(u.Host, ":") {
			return "", false
		}
	} else if !validPort(port) || port[0] == '0' {
		return "", false
	}

	// With no user info and a host validHost accepts, raw is the scheme,
	// "://", u.Host and the path, so the path is taken from raw: u.String()
	// could escape it another way.
	path := raw[len("https://")+len(u.Host):]
	return "https://" + strings.ToLower(u.Host) + path, true
}

// parseCompanyMCPTools returns the tool names of raw, sorted, or nil when it
// is blank. It returns false for a bad or repeated name, or too many: names
// are compared exactly, so a repeated one is a mistake, not a duplicate to
// drop.
func parseCompanyMCPTools(raw string) ([]string, bool) {
	tools, ok := parseList(raw, func(name string) (string, bool) {
		return name, companyMCPToolPattern.MatchString(name)
	})
	if !ok || len(tools) > maxCompanyMCPTools {
		return nil, false
	}
	// parseList drops repeated entries, so fewer names than entries means
	// that one was repeated.
	if len(tools) > 0 && len(tools) != strings.Count(raw, ",")+1 {
		return nil, false
	}
	return tools, true
}
