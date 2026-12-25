package oauth

import "github.com/daniel-vuky/ops-copilot/internal/auth"

// GraceLen returns how many grace entries s holds (ADR 0011 §12).
func GraceLen(s *Service) int {
	s.grace.mu.Lock()
	defer s.grace.mu.Unlock()
	return s.grace.order.Len()
}

// PendingLen returns how many pending authorization requests s holds (ADR
// 0011 §4).
func PendingLen(s *Service) int {
	s.requests.mu.Lock()
	defer s.requests.mu.Unlock()
	return s.requests.order.Len()
}

// SetAllowlist replaces s's allowlist, as a configuration change would
// between two requests. Tests call it between requests only.
func SetAllowlist(s *Service, al auth.Allowlist) {
	s.allowlist = al
}
