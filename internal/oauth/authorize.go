package oauth

import (
	"context"
	"log/slog"
	"net/url"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// Bounds of an authorization request (ADR 0011 §5).
const (
	// maxAuthorizeQueryBytes bounds the raw query of GET /oauth/authorize.
	maxAuthorizeQueryBytes = 8 << 10
	// maxStateBytes bounds state, which is kept in memory and echoed.
	maxStateBytes = 512
	// challengeLen is the length of an S256 code_challenge: SHA-256 as
	// base64url without padding.
	challengeLen = 43
	// methodS256 is the only code_challenge_method (ADR 0002 §10).
	methodS256 = "S256"
)

// The error codes an authorization request redirects with (RFC 6749
// §4.1.2.1, ADR 0011 §5.4) when its client has completed an authorization
// (ADR 0034 §1).
const (
	errUnsupportedResponseType = "unsupported_response_type"
	errInvalidRequest          = "invalid_request"
	errInvalidScope            = "invalid_scope"
)

// PageKind names a page the server shows instead of redirecting to the
// client: a request that cannot be trusted with a redirect (ADR 0011 §5,
// ADR 0034 §1), or one that is no longer pending (ADR 0011 §4). The HTTP
// adapter renders each with its own template (ADR 0011 §8).
type PageKind string

// The pages of ADR 0011 §4 and §5.
const (
	// PageUnknownApp is "Unknown app": client_id is missing or unknown, or
	// the client was deleted before the person answered (ADR 0011 §7).
	PageUnknownApp PageKind = "unknown_app"
	// PageCannotComplete is "This request can't be completed": the query
	// or state is too large or malformed, redirect_uri is missing or
	// unregistered, or a later check fails for a client that has never
	// completed an authorization, so no redirect to the client can be
	// trusted. A failure to read the store shows it too.
	PageCannotComplete PageKind = "cannot_complete"
	// PageExpired is "This request has expired": the request id is unknown,
	// older than 10 minutes, already answered, or lost to a restart.
	PageExpired PageKind = "expired"
)

// AuthorizeOutcome is the result of Authorize: ShowPage, RedirectTo or
// Pending.
type AuthorizeOutcome interface {
	isAuthorizeOutcome()
}

// ShowPage asks the adapter to show Page and not to redirect.
type ShowPage struct {
	Page PageKind
}

// RedirectTo asks the adapter to redirect the browser to URL, a redirect
// URI the client registered with the answer's parameters appended (RFC
// 6749 §4.1.2 and §4.1.2.1, RFC 9207).
type RedirectTo struct {
	URL string
}

// Pending is an authorization request that passed every check and waits
// for the person's consent under RequestID (ADR 0011 §4 and §6).
type Pending struct {
	RequestID string
}

func (ShowPage) isAuthorizeOutcome()   {}
func (RedirectTo) isAuthorizeOutcome() {}
func (Pending) isAuthorizeOutcome()    {}

// Authorize checks the authorization request in rawQuery, the raw query
// of GET /oauth/authorize, in the order of ADR 0011 §5 (amending ADR 0002
// §10):
//
//  1. A query over 8 KiB, a query that does not parse, or a state over 512
//     bytes or sent twice shows PageCannotComplete.
//  2. A missing or unknown client_id shows PageUnknownApp; one sent twice
//     shows PageCannotComplete.
//  3. A redirect_uri that is missing, sent twice, over 2,048 bytes or not
//     matching a registered URI (MatchRedirect) shows PageCannotComplete.
//  4. From here on an error of a client that has completed an authorization
//     redirects to the redirect_uri sent with error, state (when sent, not
//     empty) and iss (RFC 9207). Any other client's error shows
//     PageCannotComplete: anyone can register a client, and this origin must
//     not send browsers to a stranger's site (ADR 0034 §1). The errors are
//     unsupported_response_type unless response_type is exactly "code";
//     invalid_request unless code_challenge is 43 base64url characters and
//     code_challenge_method is S256, or when resource is sent and is not
//     PUBLIC_URL + "/mcp"; invalid_scope for any scope but docs:read. Each
//     of these sent twice fails its own check.
//
// An absent resource is taken as PUBLIC_URL + "/mcp", and an absent or
// empty scope as docs:read. An empty state counts as none. A request
// that passes is stored for 10 minutes (ADR 0011 §4) and returned as
// Pending.
//
// Nothing from the request enters a log line (ADR 0011 §17).
func (s *Service) Authorize(ctx context.Context, rawQuery string) AuthorizeOutcome {
	cannot := ShowPage{Page: PageCannotComplete}

	// 1. Size.
	if len(rawQuery) > maxAuthorizeQueryBytes {
		return cannot
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return cannot
	}
	states, hasState := q["state"]
	if len(states) > 1 || (hasState && len(states[0]) > maxStateBytes) {
		return cannot
	}
	// An empty state is no state: neither this redirect nor the consent
	// answer echoes it.
	hasState = hasState && states[0] != ""
	state := ""
	if hasState {
		state = states[0]
	}

	// 2. Client.
	ids := q["client_id"]
	if len(ids) > 1 {
		return cannot
	}
	if len(ids) == 0 || !auth.ValidToken(ids[0]) {
		return ShowPage{Page: PageUnknownApp}
	}
	client, ok, err := s.repo.ClientByID(ctx, ids[0])
	if err != nil {
		s.log.ErrorContext(ctx, "oauth: authorize: read client", slog.Any("err", err))
		return cannot
	}
	if !ok {
		return ShowPage{Page: PageUnknownApp}
	}

	// 3. Redirect URI.
	redirects := q["redirect_uri"]
	if len(redirects) != 1 || len(redirects[0]) > maxRedirectURIBytes ||
		!MatchRedirect(client.RedirectURIs, redirects[0]) {
		return cannot
	}
	redirect := redirects[0]

	// 4. Errors the client is told about, once a person on the allowlist has
	// connected it (ADR 0034 §1).
	fail := func(code string) AuthorizeOutcome {
		if client.CompletedAt == nil {
			return cannot
		}
		params := url.Values{"error": {code}, "iss": {s.publicURL}}
		if hasState {
			params.Set("state", state)
		}
		return RedirectTo{URL: clientRedirect(redirect, params)}
	}
	if !single(q, "response_type", responseTypeCode) {
		return fail(errUnsupportedResponseType)
	}
	challenges := q["code_challenge"]
	if len(challenges) != 1 || !validChallenge(challenges[0]) || !single(q, "code_challenge_method", methodS256) {
		return fail(errInvalidRequest)
	}
	if _, sent := q["resource"]; sent && !single(q, "resource", s.Resource()) {
		return fail(errInvalidRequest)
	}
	_, scopeSent := q["scope"]
	if scopeSent && !single(q, "scope", "") && !single(q, "scope", ScopeDocsRead) {
		return fail(errInvalidScope)
	}

	id, err := auth.NewToken()
	if err != nil {
		s.log.ErrorContext(ctx, "oauth: authorize: new request id", slog.Any("err", err))
		return cannot
	}
	now := s.clock.Now()
	s.requests.add(Request{
		ID:          id,
		ClientRowID: client.RowID,
		ClientName:  client.Name,
		RedirectURI: redirect,
		State:       state,
		Challenge:   challenges[0],
		Resource:    s.Resource(),
		Scope:       ScopeDocsRead,
		CreatedAt:   now,
	}, now)
	return Pending{RequestID: id}
}

// single reports whether q holds key exactly once, with the value want.
func single(q url.Values, key, want string) bool {
	v := q[key]
	return len(v) == 1 && v[0] == want
}

// validChallenge reports whether c is exactly 43 base64url characters
// (RFC 7636 §4.2 with S256, ADR 0011 §5.4), with no padding.
func validChallenge(c string) bool {
	if len(c) != challengeLen {
		return false
	}
	for i := 0; i < len(c); i++ {
		ch := c[i]
		if (ch < 'A' || ch > 'Z') && (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '-' && ch != '_' {
			return false
		}
	}
	return true
}
