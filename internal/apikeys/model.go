package apikeys

import (
	"errors"
	"fmt"
	"time"
)

// Constants of ADR 0014 decision 8.
const (
	// KeyPrefix starts every key; the rest is auth.NewToken().
	KeyPrefix = "oc_"
	// PrefixLen is the length of the stored, displayed prefix: KeyPrefix
	// and the next 4 characters (ADR 0004 §1).
	PrefixLen = len(KeyPrefix) + 4
	// MaxLive is the most live keys one person may hold (amends ADR 0002
	// §13).
	MaxLive = 20
	// MaxDays is the longest expiry of a key, in days; the shortest is 1.
	MaxDays = 365
	// NameMax is the most characters of a key name, after trimming.
	NameMax = 100
	// Scope is the only scope a key carries (ADR 0002 §13).
	Scope = "docs:read"
)

// Key is one stored API key as the API shows it: never the key itself
// nor its hash (ADR 0014 decision 8). Live means not revoked and not
// expired; only live keys are listed or accepted.
type Key struct {
	// ID is the row id, which is never reused. The last-used throttle is
	// keyed by it ("apikey:<id>").
	ID   int64
	Name string
	// Owner is the email of the person who created the key.
	Owner string
	// HostedDomain is the hd claim of the session that created the key,
	// "" for an account outside Google Workspace; Check passes it to
	// auth.Allowlist.Check with Owner (ADR 0007 §1).
	HostedDomain string
	// Prefix is KeyPrefix and the key's next 4 characters, shown in
	// Settings.
	Prefix    string
	Scope     string
	CreatedAt time.Time
	ExpiresAt time.Time
	// LastUsedAt is the time of the last accepted /mcp request, written at
	// most once a minute (ADR 0014 decision 5); nil when never used.
	LastUsedAt *time.Time
}

// Errors of the Service. Match them with errors.Is. The HTTP adapter maps
// them to the codes of ADR 0007 §6, 0008 and 0012 §8 (ADR 0014 decision
// 8).
var (
	// ErrNotFound reports an unknown key id, or another person's key for a
	// member (404 not_found, the same answer, so a member never learns
	// that another person's key exists).
	ErrNotFound = errors.New("apikeys: key not found")
	// ErrRefused reports a key /mcp does not accept: a wrong shape, or an
	// unknown, revoked, expired or no longer allowed key. It never says
	// which (ADR 0014 decision 4).
	ErrRefused = errors.New("apikeys: key refused")
	// ErrTooMany reports a create past MaxLive live keys (409 duplicate,
	// ADR 0012 §8).
	ErrTooMany = fmt.Errorf("apikeys: a person has at most %d live API keys; revoke one first", MaxLive)
)

// The fields an InvalidError names, as the HTTP adapter spells them in
// request bodies (ADR 0014 decision 8).
const (
	FieldName          = "name"
	FieldExpiresInDays = "expires_in_days"
)

// InvalidError reports a name or expiry that breaks the rules of ADR 0014
// decision 8 (400 bad_request). Field is one of the Field constants;
// Reason is a fixed phrase that names the field. It never quotes the
// input.
type InvalidError struct {
	Field  string
	Reason string
}

// Error implements error.
func (e *InvalidError) Error() string {
	return fmt.Sprintf("apikeys: invalid %s: %s", e.Field, e.Reason)
}
