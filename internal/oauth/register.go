package oauth

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// Bounds of a registration (ADR 0011 §3 and §9).
const (
	// maxIncompleteClients is the cap on clients without completed_at.
	maxIncompleteClients = 500
	maxRedirectURIs      = 10
	maxRedirectURIBytes  = 2048
	// maxClientNameChars counts characters (code points), not bytes.
	maxClientNameChars = 100
	// maxHostnameBytes and maxLabelBytes bound a DNS name (RFC 1035 §2.3.4).
	maxHostnameBytes = 253
	maxLabelBytes    = 63
)

// The grant and response types a client may register (ADR 0011 §9).
const (
	grantAuthorizationCode = "authorization_code"
	grantRefreshToken      = "refresh_token"
	responseTypeCode       = "code"
)

// The error codes a registration answers with (RFC 7591 §3.2.2). A
// RegistrationError's Code is one of them.
const (
	// CodeInvalidRedirectURI: redirect_uris is missing, holds 0 or more than
	// 10 URIs, or holds a URI that ADR 0011 §9, 0034 §3 or 0036 refuses.
	CodeInvalidRedirectURI = "invalid_redirect_uri"
	// CodeInvalidClientMetadata: another field has a value ADR 0011 §9 or
	// 0036 §4 refuses.
	CodeInvalidClientMetadata = "invalid_client_metadata"
	// CodeServerError: the client could not be stored. It is not an RFC 7591
	// code; the HTTP adapter answers it with 500.
	CodeServerError = "server_error"
)

// RegistrationRequest is the client metadata of a registration (RFC 7591
// §2), as the HTTP adapter decodes it from the JSON body. Metadata not
// listed here is ignored (ADR 0011 §9). A nil field was absent.
type RegistrationRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              *string  `json:"client_name"`
	TokenEndpointAuthMethod *string  `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	Scope                   *string  `json:"scope"`
}

// RegistrationResponse is the answer to a successful registration (RFC
// 7591 §3.2.1, ADR 0011 §9): the accepted metadata, with the defaults
// filled in, plus client_id and client_id_issued_at. grant_types and
// response_types are always the effective values, authorization_code and
// refresh_token, and code, whatever the client sent (RFC 7591 §3.2.1 lets
// the server replace a value). A confidential client also gets its secret,
// shown this once, and client_secret_expires_at 0 (never).
type RegistrationResponse struct {
	ClientID string `json:"client_id"`
	// ClientSecret is "" for a public client.
	ClientSecret string `json:"client_secret,omitempty"`
	// ClientIDIssuedAt is in Unix seconds.
	ClientIDIssuedAt int64 `json:"client_id_issued_at"`
	// ClientSecretExpiresAt is 0 for a confidential client and nil for a
	// public one.
	ClientSecretExpiresAt   *int64   `json:"client_secret_expires_at,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	Scope                   string   `json:"scope"`
}

// RegistrationError is a refused or failed registration (RFC 7591 §3.2.2).
// Description is a fixed string that never echoes the request (ADR 0011
// §17).
type RegistrationError struct {
	// Code is CodeInvalidRedirectURI, CodeInvalidClientMetadata or
	// CodeServerError.
	Code        string `json:"error"`
	Description string `json:"error_description"`
}

// Status returns the HTTP status of the answer: 500 for CodeServerError,
// else 400 (RFC 7591 §3.2.2).
func (e *RegistrationError) Status() int {
	if e.Code == CodeServerError {
		return http.StatusInternalServerError
	}
	return http.StatusBadRequest
}

// The fixed descriptions of the refusals. They name OAuth parameters, not
// credentials.
//
//nolint:gosec // G101: fixed error descriptions, not credentials
const (
	descRedirectCount = "redirect_uris must list 1 to 10 URIs"
	descRedirectURI   = "each redirect URI must be https, or http on 127.0.0.1, [::1] or localhost, " +
		"at most 2048 bytes of RFC 3986 characters with two hex digits after each %, " +
		"with an ASCII host name that does not end in a number, a dotted IPv4 address or a bracketed IPv6 address, " +
		"not the unspecified one, " +
		"a port of 1 to 65535, a lowercase scheme and no fragment or user info"
	descClientName = "client_name must be at most 100 characters, " +
		"with no control or format characters and no line or paragraph separators"
	descAuthMethod  = "token_endpoint_auth_method must be none, client_secret_post or client_secret_basic"
	descGrantTypes  = "grant_types must include authorization_code and list only authorization_code and refresh_token"
	descRespTypes   = "response_types must list only code"
	descScope       = "scope must be docs:read"
	descServerError = "the client could not be registered"
)

func regError(code, desc string) *RegistrationError {
	return &RegistrationError{Code: code, Description: desc}
}

// Register registers a client (RFC 7591, ADR 0002 §9 as amended by ADR
// 0011 §9). It checks req, generates a client_id and, unless the method is
// none, a secret of which only the SHA-256 is stored, and inserts the
// client in one write transaction inside the cap of 500 clients without
// completed_at, deleting the oldest such client when full.
//
// A refusal returns CodeInvalidRedirectURI or CodeInvalidClientMetadata and
// stores nothing; a failure to generate or store returns CodeServerError and
// is logged without the request's values.
func (s *Service) Register(ctx context.Context, req RegistrationRequest) (RegistrationResponse, *RegistrationError) {
	if rerr := checkRegistration(req); rerr != nil {
		return RegistrationResponse{}, rerr
	}
	method := AuthSecretBasic
	if req.TokenEndpointAuthMethod != nil {
		method = AuthMethod(*req.TokenEndpointAuthMethod)
	}
	name := ""
	if req.ClientName != nil && !blankName(*req.ClientName) {
		name = *req.ClientName
	}

	clientID, err := auth.NewToken()
	if err != nil {
		return s.registerFailed(ctx, err)
	}
	var secret string
	var secretHash []byte
	if method != AuthNone {
		if secret, err = auth.NewToken(); err != nil {
			return s.registerFailed(ctx, err)
		}
		secretHash = auth.HashToken(secret)
	}
	now := s.clock.Now()
	c := Client{
		ClientID:     clientID,
		SecretHash:   secretHash,
		AuthMethod:   method,
		Name:         name,
		RedirectURIs: slices.Clone(req.RedirectURIs),
		CreatedAt:    now,
	}
	var evicted bool
	err = s.tx.Write(ctx, func(ctx context.Context) error {
		var err error
		evicted, err = s.repo.InsertClient(ctx, c, maxIncompleteClients)
		return err
	})
	if err != nil {
		return s.registerFailed(ctx, err)
	}
	if evicted {
		s.log.WarnContext(ctx, "oauth: client cap reached, deleted the oldest client without a completed authorization")
	}

	resp := RegistrationResponse{
		ClientID:                clientID,
		ClientSecret:            secret,
		ClientIDIssuedAt:        now.Unix(),
		RedirectURIs:            slices.Clone(req.RedirectURIs),
		ClientName:              name,
		TokenEndpointAuthMethod: string(method),
		GrantTypes:              []string{grantAuthorizationCode, grantRefreshToken},
		ResponseTypes:           []string{responseTypeCode},
		Scope:                   ScopeDocsRead,
	}
	if method != AuthNone {
		never := int64(0)
		resp.ClientSecretExpiresAt = &never
	}
	return resp, nil
}

// registerFailed logs err, which holds no request value, and returns the
// server error.
func (s *Service) registerFailed(ctx context.Context, err error) (RegistrationResponse, *RegistrationError) {
	s.log.ErrorContext(ctx, "oauth: register client", slog.Any("err", err))
	return RegistrationResponse{}, regError(CodeServerError, descServerError)
}

// checkRegistration applies the rules of ADR 0011 §9, ADR 0034 §3 and ADR
// 0036 to req: the redirect URIs first, then the other metadata.
func checkRegistration(req RegistrationRequest) *RegistrationError {
	if n := len(req.RedirectURIs); n < 1 || n > maxRedirectURIs {
		return regError(CodeInvalidRedirectURI, descRedirectCount)
	}
	for _, u := range req.RedirectURIs {
		if !validRedirectURI(u) {
			return regError(CodeInvalidRedirectURI, descRedirectURI)
		}
	}
	if req.ClientName != nil && !validClientName(*req.ClientName) {
		return regError(CodeInvalidClientMetadata, descClientName)
	}
	if m := req.TokenEndpointAuthMethod; m != nil {
		switch AuthMethod(*m) {
		case AuthNone, AuthSecretPost, AuthSecretBasic:
		default:
			return regError(CodeInvalidClientMetadata, descAuthMethod)
		}
	}
	if req.GrantTypes != nil && (!onlyFrom(req.GrantTypes, grantAuthorizationCode, grantRefreshToken) ||
		!slices.Contains(req.GrantTypes, grantAuthorizationCode)) {
		return regError(CodeInvalidClientMetadata, descGrantTypes)
	}
	if req.ResponseTypes != nil && !onlyFrom(req.ResponseTypes, responseTypeCode) {
		return regError(CodeInvalidClientMetadata, descRespTypes)
	}
	if req.Scope != nil && *req.Scope != ScopeDocsRead {
		return regError(CodeInvalidClientMetadata, descScope)
	}
	return nil
}

// onlyFrom reports whether list is not empty and every element is one of
// allowed. A present but empty list registers nothing usable, so it is
// refused.
func onlyFrom(list []string, allowed ...string) bool {
	if len(list) == 0 {
		return false
	}
	for _, v := range list {
		if !slices.Contains(allowed, v) {
			return false
		}
	}
	return true
}

// validRedirectURI reports whether raw is a redirect URI that ADR 0011 §9,
// ADR 0034 §3 and ADR 0036 accept: at most 2,048 bytes, all of them URI
// characters (uriChars); https, or http on 127.0.0.1, [::1] or localhost;
// no fragment, not even an empty one, and no user info. The scheme must be
// written in lowercase, the host must be an LDH name, a dotted IPv4
// address or a bracketed IPv6 address (validHost), and the port, when
// present, 1 to 65535.
func validRedirectURI(raw string) bool {
	// url.Parse drops an empty fragment ("#"), so check the raw value.
	if raw == "" || len(raw) > maxRedirectURIBytes || strings.Contains(raw, "#") || !uriChars(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" {
		return false
	}
	// url.Parse lowercases the scheme; the raw value must already be in
	// that canonical form.
	if !strings.HasPrefix(raw, u.Scheme+"://") || !validHost(u.Host) {
		return false
	}
	switch u.Scheme {
	case "https":
		return true
	case "http":
		return loopbackHost(u.Hostname())
	default:
		return false
	}
}

// uriChars reports whether every byte of raw is one RFC 3986 §2 allows in
// a URI, with two hex digits after every % (ADR 0036 §2). url.Parse checks
// the escapes of the path only, and accepts other bytes such as a space.
func uriChars(raw string) bool {
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '%':
			if i+2 >= len(raw) || !isHex(raw[i+1:i+3]) {
				return false
			}
		case !strings.ContainsRune("-._~:/?#[]@!$&'()*+,;=", rune(c)):
			return false
		}
	}
	return true
}

// isHex reports whether s holds only hexadecimal digits.
func isHex(s string) bool {
	return strings.Trim(s, "0123456789abcdefABCDEF") == ""
}

// validHost reports whether hostport, the URI's host as url.Parse decoded
// it, is a host ADR 0034 §3 and ADR 0036 §1 accept: an LDH name (labels of
// letters, digits and inner hyphens, each 1 to 63 bytes, joined by single
// dots) or a bracketed IPv6 address without a zone, then an optional port
// of 1 to 65535 written without a leading zero. A browser reads a name
// that ends in a number as an IPv4 address, so such a name must be one in
// dotted decimal form. The unspecified address is refused in every
// spelling: systems take it as the computer itself.
func validHost(hostport string) bool {
	host, port := hostport, ""
	if strings.HasPrefix(hostport, "[") {
		end := strings.IndexByte(hostport, ']')
		if end < 0 {
			return false
		}
		host, port = hostport[1:end], hostport[end+1:]
		addr, err := netip.ParseAddr(host)
		if err != nil || !addr.Is6() || addr.Zone() != "" || addr.Unmap().IsUnspecified() {
			return false
		}
	} else {
		if i := strings.LastIndexByte(hostport, ':'); i >= 0 {
			host, port = hostport[:i], hostport[i:]
		}
		if !ldhName(host) {
			return false
		}
		if endsInNumber(host) {
			// ParseAddr takes four decimal numbers of 0 to 255 with no
			// leading zero, and no other form of an IPv4 address.
			addr, err := netip.ParseAddr(host)
			if err != nil || addr.IsUnspecified() {
				return false
			}
		}
	}
	if port == "" {
		return true
	}
	return validPort(port)
}

// validPort reports whether p is ":" followed by a port of 1 to 65535 with
// no leading zero. A bare ":" is refused.
func validPort(p string) bool {
	digits, ok := strings.CutPrefix(p, ":")
	if !ok || digits == "" || digits[0] == '0' {
		return false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(digits)
	return err == nil && n >= 1 && n <= 65535
}

// endsInNumber reports whether the last label of name is a number to a
// browser, which then reads the whole name as an IPv4 address (WHATWG URL
// Standard, "ends in a number checker"; ADR 0036 §1): decimal digits only,
// or 0x or 0X and zero or more hex digits. name is an LDH name, so its
// last label is not empty.
func endsInNumber(name string) bool {
	last := name[strings.LastIndexByte(name, '.')+1:]
	if strings.Trim(last, "0123456789") == "" {
		return true
	}
	return (strings.HasPrefix(last, "0x") || strings.HasPrefix(last, "0X")) && isHex(last[2:])
}

// ldhName reports whether name is a DNS name of LDH labels (RFC 1035
// §2.3.1, RFC 1123 §2.1): at most 253 bytes, labels of 1 to 63 letters,
// digits and hyphens that neither start nor end with a hyphen, joined by
// single dots, with no trailing dot.
func ldhName(name string) bool {
	if name == "" || len(name) > maxHostnameBytes {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > maxLabelBytes || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

// loopbackHost reports whether host, without brackets or port, is one of
// the loopback hosts of ADR 0002 §9 and ADR 0011 §9: 127.0.0.1, ::1 or
// localhost, compared exactly. It decides which hosts may use http and get
// the free port; what the pages mark as this computer is wider
// (loopbackDisplay).
func loopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "::1" || host == "localhost"
}

// validClientName reports whether name is a client_name ADR 0011 §9 and
// ADR 0036 §4 accept: valid UTF-8, at most 100 characters, none of them a
// control (Cc) or format (Cf, which includes the bidi controls) character
// or a line or paragraph separator (Zl, Zp).
func validClientName(name string) bool {
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxClientNameChars {
		return false
	}
	for _, r := range name {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}

// blankName reports whether name holds only space characters (Zs), which
// counts as no name (ADR 0036 §4).
func blankName(name string) bool {
	return strings.TrimFunc(name, func(r rune) bool { return unicode.Is(unicode.Zs, r) }) == ""
}
