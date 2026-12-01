package auth

import (
	"errors"
	"strings"
)

// ErrNotAllowed reports that the allowlist does not admit an email.
var ErrNotAllowed = errors.New("auth: not allowed")

// Role is what a person may do. It is computed from ADMIN_EMAILS on every
// request and never stored (ADR 0007 §1). The zero value is no role.
type Role int

// The roles of ADR 0002 §1.
const (
	RoleMember Role = iota + 1
	RoleAdmin
)

// String returns "member" or "admin", or "none" for any other value.
func (r Role) String() string {
	switch r {
	case RoleMember:
		return "member"
	case RoleAdmin:
		return "admin"
	default:
		return "none"
	}
}

// Allowlist decides whether a credential may be used (ADR 0002 §2, ADR 0007
// §1) and, through ReceivesMail, who may receive mail (ADR 0012 §3). The
// zero value admits no one.
type Allowlist struct {
	emails  map[string]struct{}
	domains map[string]struct{}
	admins  map[string]struct{}
}

// NewAllowlist builds an Allowlist from ALLOWED_EMAILS, ALLOWED_DOMAINS and
// ADMIN_EMAILS. Each entry goes through NormalizeEmail or NormalizeDomain;
// one they refuse is dropped, so a bad entry admits no one. Config has
// already refused such entries at start.
func NewAllowlist(emails, domains, admins []string) Allowlist {
	return Allowlist{
		emails:  normalizedSet(emails, NormalizeEmail),
		domains: normalizedSet(domains, NormalizeDomain),
		admins:  normalizedSet(admins, NormalizeEmail),
	}
}

// Check is the one credential check of ADR 0007 §1. It admits email when it
// is listed in ALLOWED_EMAILS, whatever hostedDomain is; or when its domain
// is listed in ALLOWED_DOMAINS and hostedDomain (the hd claim saved at
// sign-in) is that same domain. A subdomain does not match its parent.
// Emails and hd are compared after NormalizeEmail and NormalizeDomain, so
// case does not matter and any non-ASCII byte refuses. The role is
// RoleAdmin for an email in ADMIN_EMAILS and RoleMember otherwise. A refusal
// returns ErrNotAllowed.
//
// It is not the mail-recipient check of ADR 0007 §1 (ReceivesMail), which
// ignores hd and never admits a credential.
func (a Allowlist) Check(email, hostedDomain string) (Role, error) {
	e, ok := NormalizeEmail(email)
	if !ok {
		return 0, ErrNotAllowed
	}
	if !a.admitted(e, hostedDomain) {
		return 0, ErrNotAllowed
	}
	if _, ok := a.admins[e]; ok {
		return RoleAdmin, nil
	}
	return RoleMember, nil
}

// ReceivesMail is the mail-recipient check of ADR 0007 §1 and ADR 0012 §3.
// It reports whether email may receive mail: it is listed in ALLOWED_EMAILS,
// or its domain is listed in ALLOWED_DOMAINS (no hd, and a subdomain does
// not match its parent). Emails are compared after NormalizeEmail, so case
// does not matter and a malformed or non-ASCII email receives nothing.
// ADMIN_EMAILS plays no part. It never admits a credential: use Check for
// that.
func (a Allowlist) ReceivesMail(email string) bool {
	e, ok := NormalizeEmail(email)
	if !ok {
		return false
	}
	if _, ok := a.emails[e]; ok {
		return true
	}
	// NormalizeEmail guarantees exactly one "@".
	_, listed := a.domains[e[strings.IndexByte(e, '@')+1:]]
	return listed
}

// admitted reports whether the normalised email e is admitted with
// hostedDomain.
func (a Allowlist) admitted(e, hostedDomain string) bool {
	if _, ok := a.emails[e]; ok {
		return true
	}
	hd, ok := NormalizeDomain(hostedDomain)
	if !ok {
		return false
	}
	// NormalizeEmail guarantees exactly one "@".
	domain := e[strings.IndexByte(e, '@')+1:]
	_, listed := a.domains[domain]
	return listed && hd == domain
}

// normalizedSet returns the entries normalize accepts, as a set.
func normalizedSet(entries []string, normalize func(string) (string, bool)) map[string]struct{} {
	set := make(map[string]struct{}, len(entries))
	for _, raw := range entries {
		if v, ok := normalize(raw); ok {
			set[v] = struct{}{}
		}
	}
	return set
}
