// Package mcpsdk serves the document tools on the public /mcp endpoint (ADR
// 0014 decisions 2–4 and 10). It holds the /mcp HTTP middleware (read
// deadline, Origin, credential through a Checker port, batch refusal,
// no-store) and the MCP SDK server. What it shares with the investigator's
// internal endpoint is in internal/platform/adapters/mcphttp (ADR 0021
// decision 8). Only adapters and cmd/ tests import the SDK (ADR 0014
// decision 1).
package mcpsdk

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// CredKind says which credential a request on /mcp carries (ADR 0014
// decision 4). The zero value is no kind.
type CredKind int

// The two credentials /mcp accepts (ADR 0002 §12 and §13).
const (
	// CredKey is an API key: "oc_" + 43 base64url characters, from
	// Authorization: Bearer or x-api-key.
	CredKey CredKind = iota + 1
	// CredToken is an OAuth access token: exactly 43 base64url characters,
	// only from Authorization: Bearer.
	CredToken
)

// String returns a fixed name for k, fit for a log line.
func (k CredKind) String() string {
	switch k {
	case CredKey:
		return "api_key"
	case CredToken:
		return "access_token"
	default:
		return "none"
	}
}

// Credential is the one credential of a request on /mcp (ADR 0014 decision
// 4). Value is the secret itself: String, GoString and LogValue print only
// the kind, so a Credential formatted or logged by mistake never shows it.
type Credential struct {
	Kind  CredKind
	Value string
}

// String returns the kind only, never the value.
func (c Credential) String() string { return "mcpsdk.Credential{" + c.Kind.String() + "}" }

// GoString returns the kind only, never the value, for %#v.
func (c Credential) GoString() string { return c.String() }

// LogValue returns the kind only, never the value.
func (c Credential) LogValue() slog.Value { return slog.StringValue(c.Kind.String()) }

// errBadCredential is what ParseCredential returns for a credential of the
// wrong shape or from more than one source. It names neither.
var errBadCredential = errors.New("mcpsdk: credential of the wrong shape or from more than one source")

// ErrRefused is the only refusal a Checker returns: the credential is
// unknown, expired, revoked or its owner is no longer allowlisted (ADR 0014
// decision 4). The /mcp middleware answers it with 401, or 429 past the
// limit. cmd/ops-copilot maps oauth.ErrRefused and apikeys.ErrRefused to it;
// any other error is a fault and answers 500.
var ErrRefused = errors.New("mcpsdk: credential refused")

// bearerScheme is the Authorization scheme /mcp accepts, matched without
// case (ADR 0014 decision 4).
const bearerScheme = "Bearer"

// ParseCredential reads the credential of a request on /mcp from h (ADR 0014
// decision 4). It reports present false, with no error, when neither
// Authorization nor x-api-key is sent. Otherwise exactly one of them must be
// sent, once: Authorization: Bearer <v> (scheme in any case) or
// x-api-key: <v>. The value is routed by shape without a database read:
// apikeys.ValidKeyShape is an API key; auth.ValidToken, only from
// Authorization, is an access token. Both headers, a repeated header,
// another Authorization scheme or any other value is refused with an error
// that names neither the header nor the value. Nothing is read from the
// query string.
func ParseCredential(h http.Header) (Credential, bool, error) {
	authz := h.Values("Authorization")
	keys := h.Values("X-Api-Key")
	switch {
	case len(authz) == 0 && len(keys) == 0:
		return Credential{}, false, nil
	case len(authz)+len(keys) != 1:
		return Credential{}, true, errBadCredential
	case len(keys) == 1:
		if apikeys.ValidKeyShape(keys[0]) {
			return Credential{Kind: CredKey, Value: keys[0]}, true, nil
		}
		return Credential{}, true, errBadCredential
	}
	scheme, v, ok := strings.Cut(authz[0], " ")
	if !ok || !strings.EqualFold(scheme, bearerScheme) {
		return Credential{}, true, errBadCredential
	}
	switch {
	case apikeys.ValidKeyShape(v):
		return Credential{Kind: CredKey, Value: v}, true, nil
	case auth.ValidToken(v):
		return Credential{Kind: CredToken, Value: v}, true, nil
	default:
		return Credential{}, true, errBadCredential
	}
}

// Checker checks a credential of the right shape and stamps its last use
// (ADR 0014 decisions 4 and 5). cmd/ops-copilot wires it to
// oauth.Service.CheckAccessToken, apikeys.Service.Check,
// oauth.Service.TouchConnection and apikeys.Service.Touch.
type Checker interface {
	// CheckAccessToken returns the person behind an OAuth access token and
	// the id of its connection (ADR 0011 §15). A token that is not valid
	// returns ErrRefused; any other error is a fault.
	CheckAccessToken(ctx context.Context, v string) (auth.Principal, int64, error)
	// CheckKey returns the person behind an API key and the key's id. A
	// key that is not valid returns ErrRefused; any other error is a
	// fault.
	CheckKey(ctx context.Context, v string) (auth.Principal, int64, error)
	// TouchConnection stamps the last use of a connection, at most once a
	// minute; it logs and ignores its own failures. It runs after the
	// answer was flushed, when the request's context may already be done:
	// the middleware passes context.WithoutCancel of it, and the stamp
	// must not depend on ctx being live.
	TouchConnection(ctx context.Context, id int64)
	// TouchKey stamps the last use of an API key, at most once a minute;
	// it logs and ignores its own failures. Its ctx is detached as for
	// TouchConnection.
	TouchKey(ctx context.Context, id int64)
}

// Caller is the person a request on /mcp was accepted for, with the kind
// and id of the credential that admitted them. It never holds the
// credential itself.
type Caller struct {
	Principal auth.Principal
	Kind      CredKind
	// ID is the connection id for CredToken and the key id for CredKey.
	ID int64
}

// callerKey is the context key of the Caller.
type callerKey struct{}

// withCaller returns a copy of ctx that carries c.
func withCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom returns the Caller the /mcp middleware put in ctx, and whether
// there is one.
func CallerFrom(ctx context.Context) (Caller, bool) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	return c, ok
}
