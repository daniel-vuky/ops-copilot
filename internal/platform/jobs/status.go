package jobs

import "time"

// statusWindow is how old the last good due read may be, and how long ago
// a failing step's backoff may have ended, before Status stops counting
// it: twice the longest step backoff (ADR 0031 decision 12).
const statusWindow = time.Minute

// failingTries is how many tries in a row a dispatcher step must have
// failed for Status to call it failing (ADR 0031 decision 12).
const failingTries = 3

// Status is what the scheduler says about itself (ADR 0031 decision 12).
type Status struct {
	// Running is true while the read of the due jobs succeeded within the
	// last 60 s and no dispatcher step is failing; false means stalled.
	Running bool
	// LastRunAt is when a job last started, before a restart included; nil
	// when none ever did.
	LastRunAt *time.Time
}

// Status reports whether the scheduler is running and when it last started
// a job (ADR 0031 decision 12). It reads memory only, so it is cheap and
// never waits for the database. Before Recover completes, Running is false
// and LastRunAt is nil.
func (s *Scheduler) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Read under s.mu, so no due read recorded before it is in its future.
	now := s.clock.Now()

	var out Status
	if !s.lastRun.IsZero() {
		at := s.lastRun
		out.LastRunAt = &at
	}
	// Abs: a read further ahead than the window comes from before the clock
	// was set back, and says nothing about the last 60 s.
	out.Running = s.recovered && now.Sub(s.lastDueRead).Abs() <= statusWindow && !s.anyStepFailing(now)
	return out
}

// anyStepFailing reports whether a dispatcher step is failing at now: its
// last three tries failed, and its backoff has not ended or ended less
// than statusWindow ago. The window runs from the backoff's end because
// the next try may itself wait up to 30 s for the writer (ADR 0005 §2).
//
// A backoff that ends further ahead than the longest one (the clock was
// set back) does not count: it has run out for stepReady too. If the
// step's work is still due, the next tick tries it and a failure sets a
// backoff on the new clock; if it is not due, nothing is failing. The
// caller holds s.mu.
func (s *Scheduler) anyStepFailing(now time.Time) bool {
	for _, st := range s.steps {
		if st.failures < failingTries || st.until.Sub(now) > s.t.stepBackoffMax {
			continue
		}
		if now.Sub(st.until) < statusWindow {
			return true
		}
	}
	return false
}
