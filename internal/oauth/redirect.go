package oauth

import (
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// MatchRedirect reports whether sent, the redirect_uri of an authorization
// request, matches one of the registered URIs (ADR 0002 §9, ADR 0011 §5.3).
// Matching is exact, byte for byte, except that an http URI on a loopback
// host may differ in port only (RFC 8252 §7.3): the scheme as written, the
// host, the path and the query must still be equal, and the host must be
// the same loopback host (127.0.0.1, [::1] or localhost), never another.
// An https URI never matches on another port, even on localhost.
func MatchRedirect(registered []string, sent string) bool {
	if sent == "" {
		return false
	}
	if slices.Contains(registered, sent) {
		return true
	}
	key, ok := loopbackKey(sent)
	if !ok {
		return false
	}
	for _, r := range registered {
		if k, ok := loopbackKey(r); ok && k == key {
			return true
		}
	}
	return false
}

// loopbackKey returns raw without its port when raw is a redirect URI that
// registration accepts (validRedirectURI) with the http scheme and a
// loopback host: the scheme as written, "://", the host (bracketed for IPv6), and
// everything after the authority unchanged. ok is false for any other URI.
// The rest of the URI is kept as written, so a path or query that only
// decodes to the same value does not match. A URI registered before a rule
// of ADR 0036 that refuses it has no key, so it matches exactly only.
func loopbackKey(raw string) (string, bool) {
	if !validRedirectURI(raw) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || !loopbackHost(u.Hostname()) {
		return "", false
	}
	scheme, after, ok := strings.Cut(raw, "://")
	if !ok {
		return "", false
	}
	// validRedirectURI refused user info and fragments, so the authority
	// ends at the first '/' or '?'.
	end := strings.IndexAny(after, "/?")
	if end < 0 {
		end = len(after)
	}
	if after[:end] != u.Host {
		return "", false
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host + after[end:], true
}

// clientRedirect returns base, a redirect URI as the client sent it, with
// params appended to its query (RFC 6749 §4.1.2 and §4.1.2.1): after '?'
// when base has no query, else after '&'. The query base already has is
// kept as written, never decoded and re-encoded, so a registered
// "https://a.example.test/cb?x=1&a=2" becomes "…/cb?x=1&a=2&code=…". A
// base ending in '?' or '&' gets no extra separator. Registered URIs have
// no fragment (ADR 0011 §9), so base has none either.
func clientRedirect(base string, params url.Values) string {
	sep := "&"
	switch {
	case !strings.Contains(base, "?"):
		sep = "?"
	case strings.HasSuffix(base, "?"), strings.HasSuffix(base, "&"):
		sep = ""
	}
	return base + sep + params.Encode()
}

// RedirectDisplay returns what the consent page and the list of
// connections show of redirectURI (ADR 0011 §8, ADR 0036 §3): its
// host[:port] in lower case, with brackets kept for IPv6 and the port only
// when the URI names one, and whether the host is this computer to a
// browser that runs on it (loopbackDisplay), which the page marks "(this
// computer)". It is for display only: registration, MatchRedirect and the
// redirects use the URI as written. A registered URI has an ASCII host and
// no user info (ADR 0011 §9). A URI that does not parse or has no host
// returns "" and false.
func RedirectDisplay(redirectURI string) (host string, loopback bool) {
	u, err := url.Parse(redirectURI)
	if err != nil || u.Host == "" {
		return "", false
	}
	return strings.ToLower(u.Host), loopbackDisplay(strings.ToLower(u.Hostname()))
}

// loopbackDisplay reports whether host, in lower case and without brackets
// or port, is localhost or a loopback address in any spelling: 127.0.0.0/8,
// ::1, or an IPv4-mapped address of 127.0.0.0/8 (ADR 0036 §3).
func loopbackDisplay(host string) bool {
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}
