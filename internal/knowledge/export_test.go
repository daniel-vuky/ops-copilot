package knowledge

// LockHeld reports whether the one lock of ADR 0008 §1 is held, for the
// lock-scope test. A successful TryLock is undone at once.
func (s *Service) LockHeld() bool {
	if s.mu.TryLock() {
		s.mu.Unlock()
		return false
	}
	return true
}
