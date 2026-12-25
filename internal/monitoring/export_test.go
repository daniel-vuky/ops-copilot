package monitoring

// SetFilter replaces the secret filter of s, so tests can drive its
// failures. Production code never replaces it: NewService sets
// secretfilter.JSON with zero Options.
func SetFilter(s *Service, f func([]byte) ([]byte, error)) {
	s.filter = f
}

// HoldSource takes the lock of src in s, as a rotation does, and returns the
// function that releases it. Call that exactly once.
func HoldSource(s *Service, src Source) (release func()) {
	st := s.sources[src]
	st.mu.Lock()
	return st.mu.Unlock
}
