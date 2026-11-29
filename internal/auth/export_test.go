package auth

import "time"

// SetSlotWaitForTest sets how long FinishLogin waits for a free exchange
// slot. Call it before the first FinishLogin.
func (s *Service) SetSlotWaitForTest(d time.Duration) {
	s.slotWait = d
}

// ReturnTargetForTest returns a ReturnTarget holding raw as is, without the
// checks of SPAReturnTarget, so tests can build targets no constructor
// yields (for example one too long to seal).
func ReturnTargetForTest(raw string) ReturnTarget {
	return ReturnTarget{target: raw}
}

// SetSealForTest replaces how outcome cookies are sealed, so tests can make
// sealing fail.
func (s *Service) SetSealForTest(f func(LoginPayload) (string, error)) {
	s.seal = f
}
