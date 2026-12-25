package investigations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// The tries of the start-up check (ADR 0029 decision 6).
const (
	// checkTries is how often a check that a retry can help is made.
	checkTries = 3
	// checkPause is the time between two tries.
	checkPause = 5 * time.Second
	// checkTimeout is the time limit of one try.
	checkTimeout = 20 * time.Second
)

// checkPrompt is the Prompt of the check's request. The model never answers
// it.
const checkPrompt = "This is the start-up check of Ops Copilot. There is nothing to investigate."

// The log messages of the check (ADR 0029 decision 6). build/image/smoke.sh
// waits for the first two, longer than all tries take; keep it in step.
const (
	msgInvestigatorReady    = "investigations: investigator ready"
	msgInvestigatorDisabled = "investigations: investigator disabled"
	// msgCheckPanicked is logged for each try that panicked, with the type
	// of the panic's value only.
	msgCheckPanicked = "investigations: the investigator's check panicked"
)

// errCheckPanicked is the error of a try that panicked. Its text is fixed.
var errCheckPanicked = errors.New("investigations: the check panicked")

// InvestigatorState is the state of the investigator (ADR 0029 decision 7).
type InvestigatorState string

// The states of the investigator.
const (
	// InvestigatorOff: this binary has none for the configured mode.
	InvestigatorOff InvestigatorState = "off"
	// InvestigatorChecking: the start-up check has not ended; runs wait.
	InvestigatorChecking InvestigatorState = "checking"
	// InvestigatorReady: runs are played.
	InvestigatorReady InvestigatorState = "ready"
	// InvestigatorDisabled: the check failed, or a run found the lock
	// broken. It stays so until the restart.
	InvestigatorDisabled InvestigatorState = "disabled"
)

// investigatorStatus is what the runs share about the investigator. mu is
// held for a read or a change only, never across a Write, a check or a call
// of the adapter, so it may be taken inside a Write.
type investigatorStatus struct {
	// checked is closed when the state leaves InvestigatorChecking; it is
	// closed from the start when there is nothing to check.
	checked chan struct{}

	mu    sync.Mutex
	state InvestigatorState
	// credentialMark says that the admins were told, or are being told, of
	// the expired credential: the number of that notice, 0 for none.
	// credentialNotices is the number given last.
	credentialMark, credentialNotices uint64
}

// newInvestigatorStatus returns the status inv starts with.
func newInvestigatorStatus(inv Investigator) *investigatorStatus {
	st := &investigatorStatus{checked: make(chan struct{}), state: InvestigatorReady}
	if inv == nil {
		st.state = InvestigatorOff
	} else if _, ok := inv.(Checker); ok {
		st.state = InvestigatorChecking
		return st
	}
	close(st.checked)
	return st
}

// get returns the state.
func (st *investigatorStatus) get() InvestigatorState {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.state
}

// become changes the state to to and reports whether that changed it. A
// disabled investigator stays disabled.
func (st *investigatorStatus) become(to InvestigatorState) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.state == InvestigatorDisabled || st.state == to {
		return false
	}
	if st.state == InvestigatorChecking {
		close(st.checked)
	}
	st.state = to
	return true
}

// takeCredentialMark returns the mark of a new notice about the credential,
// or false when the admins were told since the model answered last.
func (st *investigatorStatus) takeCredentialMark() (uint64, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.credentialMark != 0 {
		return 0, false
	}
	st.credentialNotices++
	st.credentialMark = st.credentialNotices
	return st.credentialMark, true
}

// giveCredentialMarkBack undoes takeCredentialMark for a notice that was not
// queued. It leaves the mark of a later notice alone.
func (st *investigatorStatus) giveCredentialMarkBack(mark uint64) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.credentialMark == mark {
		st.credentialMark = 0
	}
}

// answered records that the model answered a run, so the credential works:
// when it expires again, the admins are told again.
func (st *investigatorStatus) answered() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.credentialMark = 0
}

// InvestigatorState returns the state of the investigator (ADR 0029 decision
// 7). It is safe for concurrent use.
func (s *RunService) InvestigatorState() InvestigatorState { return s.status.get() }

// CheckInvestigator runs the start-up check of an investigator that is a
// Checker (ADR 0029 decision 6) and leaves it ready or disabled, with one
// log line and, for disabled, one notice to the admins. Runs wait for it.
//
// It then blocks until ctx ends and returns nil, so it can be one of the
// processes beside the server, where the end of one ends them all. A check
// that the end of ctx cuts off changes nothing and tells nobody. Call it
// once.
func (s *RunService) CheckInvestigator(ctx context.Context) error {
	if c, ok := s.investigator.(Checker); ok {
		s.runCheck(ctx, c)
	}
	<-ctx.Done()
	return nil
}

// runCheck makes the tries of the check and records how it ended.
func (s *RunService) runCheck(ctx context.Context, c Checker) {
	for try := 1; ; try++ {
		err := s.tryCheck(ctx, c)
		switch {
		case ctx.Err() != nil:
			return
		case err == nil:
			if s.status.become(InvestigatorReady) {
				s.log.InfoContext(ctx, msgInvestigatorReady)
			}
			return
		case try == checkTries || errors.Is(err, ErrPermanent):
			reason := checkReason(err)
			if s.disable(ctx, reason) {
				s.tellDisabled(ctx, reason)
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(s.checkPause):
		}
	}
}

// tryCheck makes one try, with a time limit and a run of its own, because a
// run hands out its token once. It waits for Check to return, whatever the
// time limit says. A panic is a failed try, and one log line.
func (s *RunService) tryCheck(ctx context.Context, c Checker) (err error) {
	ctx, cancel := context.WithTimeout(ctx, s.checkTimeout)
	defer cancel()
	run := s.toolRuns.Open(ctx, investigator.RunInfo{}, nil)
	defer run.Close()
	defer func() {
		if v := recover(); v != nil {
			err = errCheckPanicked
			// A fault of the binary, which "cli_not_started" would hide.
			s.log.ErrorContext(ctx, msgCheckPanicked, slog.String("cause", fmt.Sprintf("%T", v)))
		}
	}()
	return c.Check(ctx, Request{
		Run:    run,
		Tools:  s.tools,
		Model:  s.model,
		System: SystemPrompt,
		Prompt: checkPrompt,
	})
}

// checkReason returns the reason of a check that failed with err: that of
// its CheckError, else CheckNotStarted.
func checkReason(err error) CheckReason {
	if ce, ok := errors.AsType[*CheckError](err); ok {
		if _, known := reasonTexts[ce.Reason]; known {
			return ce.Reason
		}
	}
	return CheckNotStarted
}

// lockBroken reports whether err, of Investigate, says that the lock is
// broken (ADR 0029 decision 5).
func lockBroken(err error) bool {
	ce, ok := errors.AsType[*CheckError](err)
	return ok && ce.Reason == CheckLockBroken
}

// disable makes the investigator disabled and logs why. It reports whether
// this call did it: that caller then calls tellDisabled, outside any Write.
func (s *RunService) disable(ctx context.Context, reason CheckReason) bool {
	if !s.status.become(InvestigatorDisabled) {
		return false
	}
	s.log.WarnContext(ctx, msgInvestigatorDisabled, slog.String("reason", string(reason)))
	return true
}

// waitForCheck returns nil once the start-up check has ended, or the cause
// of ctx's end when that comes first.
func (s *RunService) waitForCheck(ctx context.Context) error {
	if closed(s.status.checked) {
		return nil // also for a ctx that has ended: the attempt records that
	}
	select {
	case <-s.status.checked:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
