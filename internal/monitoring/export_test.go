package monitoring

// SetFilter replaces the secret filter of s, so tests can drive its
// failures. Production code never replaces it: NewService sets
// secretfilter.JSON with zero Options.
func SetFilter(s *Service, f func([]byte) ([]byte, error)) {
	s.filter = f
}
