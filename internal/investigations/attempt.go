package investigations

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// maxStepsPerAttempt is how many steps one attempt keeps; later steps only
// add to steps_omitted (ADR 0024 §12.3).
const maxStepsPerAttempt = 200

// stateWriteTimeout bounds every state Write of the handler, which runs
// under context.WithoutCancel of the job's context (ADR 0024 §12).
const stateWriteTimeout = 5 * time.Second

// The log messages of an attempt (ADR 0024 §16).
const (
	msgRunEnded    = "investigations: run ended"
	msgRunRequeued = "investigations: run sent back to the queue"
)

// The handler's own errors. Their texts are fixed (ADR 0006 §7).
var (
	errRunNotFound = errors.New("investigations: the run of the job does not exist")
	errNoPrompt    = errors.New("investigations: the prompt cannot be built")
	errNotStarted  = errors.New("investigations: the run could not be started")
	errRunGone     = errors.New("investigations: the run is gone")
	errNotFinal    = errors.New("investigations: the run did not end")
)

// handle runs one attempt of a run (ADR 0024 §12). It returns nil once a
// Write has left the run final, and an error otherwise: a failed state
// Write, a shutdown, "any other error" of §12.5, or (permanent) a payload
// or run it cannot use.
//
// It first waits for the start-up check of the investigator, with nothing
// written or spent (ADR 0029 decision 7). When ctx ends before that, it
// returns ctx's cause and writes nothing: a stop then ends the run through
// the kind's hook, a shutdown through the next start.
func (s *RunService) handle(ctx context.Context, job jobs.Job) error {
	if err := s.waitForCheck(ctx); err != nil {
		return err
	}
	id, err := decodeRunPayload(job.Payload)
	if err != nil {
		return jobs.Permanent(err)
	}
	c, err := s.check(ctx, id)
	if err != nil {
		return err
	}
	if c.final {
		if c.endedNow {
			s.logRun(ctx, msgRunEnded, c.run, job.Attempt)
		}
		if c.reportRefused {
			s.logReportRefused(ctx, c.run)
		}
		return nil
	}
	a := &attempt{
		s:     s,
		ctx:   ctx,
		job:   job,
		run:   c.run,
		mark:  c.at,
		total: c.run.Spend,
	}
	return a.play(c)
}

// checked is what the check step found (ADR 0024 §12.1).
type checked struct {
	// run is the run as loaded, or as the check left it when final.
	run Run
	// final says the run is final: it was, or the check ended it.
	final bool
	// endedNow says the check made it final.
	endedNow bool
	// reportRefused says the check made it final and the notification
	// queue refused its report notification (ADR 0030 §4).
	reportRefused bool
	// inv, payload and kept are the prompt's inputs, for a started run.
	inv     Investigation
	payload []byte
	kept    bool
	// at is when the run was started: running time is counted from it.
	at time.Time
}

// check is the check step (ADR 0024 §12.1), one Write: a final run stays
// as it is; a stop request makes it stopped; no investigator, or a disabled
// one (ADR 0029 decision 7), makes it failed (investigator_off), clearing
// any report part an earlier attempt left; a budget the recorded spend
// reached makes it failed with that budget's reason, its provisional
// finding kept with the budget's summary. A run it makes failed queues its
// report notification in the same Write (ADR 0030 §4). Otherwise the run is
// started, which clears an earlier attempt's steps and provisional report,
// and the prompt's inputs are read. A missing run is a permanent error.
func (s *RunService) check(ctx context.Context, id int64) (checked, error) {
	var c checked
	err := s.stateWrite(ctx, func(ctx context.Context) error {
		c = checked{}
		run, found, err := s.runs.GetRun(ctx, id)
		if err != nil {
			return err
		}
		if !found {
			return errRunNotFound
		}
		if run.State.Final() {
			c.run, c.final = run, true
			return nil
		}
		now := s.clock.Now()
		if f, ok := s.endAtCheck(run, now); ok {
			finished, err := s.runs.Finish(ctx, id, f)
			if err != nil {
				return err
			}
			c.final, c.endedNow = true, finished
			if c.run, err = s.loadRun(ctx, id); err != nil || !finished {
				return err
			}
			c.reportRefused, err = s.queueRunReport(ctx, c.run)
			return err
		}
		inv, found, err := s.investigations.Get(ctx, run.InvestigationID)
		if err != nil {
			return err
		}
		if !found {
			return errRunNotFound
		}
		payload, kept, err := s.runs.EventPayload(ctx, run.AlertEventID)
		if err != nil {
			return err
		}
		started, err := s.runs.Start(ctx, id, now)
		if err != nil {
			return err
		}
		if !started {
			return errNotStarted
		}
		c.run, c.inv, c.payload, c.kept, c.at = run, inv, payload, kept, now
		return nil
	})
	switch {
	case errors.Is(err, errRunNotFound):
		return checked{}, jobs.Permanent(errRunNotFound)
	case err != nil:
		return checked{}, fmt.Errorf("investigations: check run %d: %w", id, err)
	}
	return c, nil
}

// endAtCheck returns how the check ends run, in the order of ADR 0024
// §12.1, or false when the attempt goes on. It never reads
// s.toolRuns or s.tools: investigator_off comes before them.
func (s *RunService) endAtCheck(run Run, now time.Time) (Finish, bool) {
	state := s.InvestigatorState()
	switch {
	case run.StopRequestedAt != nil:
		return Finish{State: RunStopped, At: now, BudgetSummary: SummaryStopped}, true
	case state == InvestigatorOff || state == InvestigatorDisabled:
		// Not a budget or stopped end: no partial finding (ADR 0024 §12.5),
		// so a finding an earlier attempt left is cleared.
		return Finish{State: RunFailed, Reason: ReasonInvestigatorOff, At: now, Report: &Report{}}, true
	}
	if reason := s.reached(run.Spend, true); reason != "" {
		return Finish{State: RunFailed, Reason: reason, At: now, BudgetSummary: BudgetSummary(reason)}, true
	}
	return Finish{}, false
}

// reached returns the budget spend has reached: tokens, then turns, then,
// with withTime, time; "" when none (ADR 0003 §9: a budget is reached when
// the run would have to go on). Turn never refuses for time: the time
// budget is the attempt context's cause.
func (s *RunService) reached(spend Spend, withTime bool) EndReason {
	switch {
	case spend.Tokens >= s.budget.Tokens:
		return ReasonBudgetTokens
	case spend.Turns >= s.budget.Turns:
		return ReasonBudgetTurns
	case withTime && spend.Running >= s.budget.Time:
		return ReasonBudgetTime
	default:
		return ""
	}
}

// stateWrite runs fn in one Write under context.WithoutCancel of ctx with
// a 5 s limit (ADR 0024 §12), so the end of the job's context never loses
// what the attempt records.
func (s *RunService) stateWrite(ctx context.Context, fn func(ctx context.Context) error) error {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stateWriteTimeout)
	defer cancel()
	return s.tx.Write(wctx, fn)
}

// loadRun returns run id as stored, read with ctx.
func (s *RunService) loadRun(ctx context.Context, id int64) (Run, error) {
	r, found, err := s.runs.GetRun(ctx, id)
	if err != nil {
		return Run{}, err
	}
	if !found {
		return Run{}, errRunGone
	}
	return r, nil
}

// attempt is one attempt of a run, from the check to the end Write (ADR
// 0024 §12.3–§12.5).
//
// Lock order: mu guards the pending steps and spend and the records of a
// refusal and a final answer. The recorder, called under the
// investigator.Run's lock, takes only mu. mu is never held across
// toolRun.Close, a Write or a filter call, so the run's lock and mu are
// never waited for in the other order.
type attempt struct {
	s   *RunService
	ctx context.Context // the job's context; Writes run under WithoutCancel of it
	job jobs.Job
	run Run // as the check loaded it

	toolRun *investigator.Run
	// closedByUs is set before every toolRun.Close by Turn or the handler,
	// so the watcher can tell a CloseAll (shutdown) from our own close.
	closedByUs atomic.Bool

	mu sync.Mutex
	// mark is the Clock time up to which running time is counted.
	mark time.Time
	// total is the run's spend: recorded at the check plus all this
	// attempt added, recorded or not. Turn decides on it.
	total Spend
	// pending is the spend added and not yet recorded.
	pending Spend
	// steps are the steps kept and not yet recorded; kept counts every
	// step kept by this attempt; omitted the omitted ones not yet
	// recorded.
	steps   []StoredStep
	kept    int
	omitted int
	// refused is the budget Turn refused an answer for; "" until then.
	refused EndReason
	// final says Turn accepted a final answer.
	final bool
	// text is the latest TurnReport.Text.
	text string
}

// play runs the prompt, run and end steps (ADR 0024 §12.2–§12.5) of an
// attempt the check started.
func (a *attempt) play(c checked) error {
	s := a.s
	prompt, err := a.prompt(c)
	switch {
	case errors.Is(err, ErrFilter):
		return a.end(endPlan{finish: &Finish{State: RunFailed, Reason: ReasonFilterFailed},
			stopCheck: true, stopped: partial(RunStopped, "", "")})
	case err != nil:
		return a.end(endPlan{other: err, stopCheck: true, stopped: partial(RunStopped, "", "")})
	}

	// The attempt's context: what is left of the time budget, with the
	// cause ErrTimeBudget, then a cancel of our own for ErrRunEnded.
	tctx, cancelTime := context.WithTimeoutCause(a.ctx, s.budget.Time-a.run.Spend.Running, ErrTimeBudget)
	defer cancelTime()
	actx, cancel := context.WithCancelCause(tctx)
	defer cancel(nil)

	a.toolRun = s.toolRuns.Open(actx, investigator.RunInfo{ID: a.run.ID, ProjectID: c.inv.ProjectID}, a.record)

	// The watcher: a run that ended while neither Turn nor the handler
	// closed it and the attempt's context had not ended is a CloseAll
	// (ADR 0021 §7): the attempt's context ends with ErrRunEnded.
	over := make(chan struct{})
	var watcher sync.WaitGroup
	watcher.Go(func() {
		select {
		case <-a.toolRun.Done():
			if !a.closedByUs.Load() && actx.Err() == nil {
				cancel(ErrRunEnded)
			}
		case <-over:
		}
	})

	out, invErr := s.investigator.Investigate(actx, Request{
		Run:    a.toolRun,
		Tools:  s.tools,
		Model:  s.model,
		System: SystemPrompt,
		Prompt: prompt,
		Limits: Limits{Tokens: s.budget.Tokens - a.run.Spend.Tokens, Turns: s.budget.Turns - a.run.Spend.Turns},
		Turn:   a.turn,
	})

	// A broken lock disables the investigator whichever case ends this
	// attempt, before the end Write, so the next run finds it off (ADR 0029
	// decision 5). The admins are told after that Write.
	if lockBroken(invErr) && s.disable(a.ctx, CheckLockBroken) {
		defer s.tellDisabled(a.ctx, CheckLockBroken)
	}

	// Read in this order: our record of a refusal and of a final answer,
	// whether the run ended under us, then the context's cause.
	a.mu.Lock()
	refused, final, latest := a.refused, a.final, a.text
	a.mu.Unlock()
	ended := closed(a.toolRun.Done()) && !a.closedByUs.Load()
	cause := context.Cause(actx)
	if cause == nil && ended {
		cancel(ErrRunEnded)
		cause = context.Cause(actx)
	}

	a.closedByUs.Store(true)
	a.toolRun.Close()
	close(over)
	watcher.Wait()

	return a.end(a.decide(refused, final, cause, out.Text, latest, invErr))
}

// prompt makes the attempt's nonce and prompt (ADR 0024 §12.2). A filter
// failure wraps ErrFilter; any other failure is errNoPrompt.
func (a *attempt) prompt(c checked) (string, error) {
	nonce, err := a.s.nonce()
	if err != nil {
		return "", errNoPrompt
	}
	prompt, err := BuildPrompt(c.inv, c.payload, c.kept, nonce)
	switch {
	case errors.Is(err, ErrFilter):
		return "", err
	case err != nil:
		return "", errNoPrompt
	}
	return prompt, nil
}

// closed reports whether ch is closed.
func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// record is the attempt's Recorder (ADR 0024 §12.3). It runs under the
// investigator.Run's lock and takes only a.mu, never across the filter.
// It keeps at most 200 steps and counts the rest as omitted; after Turn
// refused an answer it keeps nothing.
func (a *attempt) record(step investigator.Step) {
	a.mu.Lock()
	switch {
	case a.refused != "":
		a.mu.Unlock()
		return
	case a.kept >= maxStepsPerAttempt:
		a.omitted++
		a.mu.Unlock()
		return
	}
	// Steps arrive one at a time under the run's lock, so the place is
	// kept for this one while the filter runs.
	a.kept++
	a.mu.Unlock()

	stored := EvidenceStep(step, a.s.clock.Now())

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refused == "" {
		a.steps = append(a.steps, stored)
	}
}

// turn is Request.Turn (ADR 0024 §12.4). It adds the turn's counted
// tokens, one turn and the running time since the last record, then
// decides: an answer that is not final and reaches the token or turn
// budget closes the run and is refused. Either way it then records the
// spend, the pending steps and the provisional finding in one Write; a
// failed Write puts them back, to be recorded with the next one.
//
// A Turn after a refusal (an adapter that spent one more answer, or
// reports corrected figures, ADR 0024 §2) still adds its spend, which the
// end Write records, and is refused again.
//
// Every Turn says that the model answered, so the credential works (ADR 0029
// decision 8).
func (a *attempt) turn(_ context.Context, t TurnReport) error {
	a.s.status.answered()
	now := a.s.clock.Now()
	a.mu.Lock()
	a.addRunning(now)
	counted := max(t.Usage.Counted(), 0)
	a.pending.Tokens += counted
	a.total.Tokens += counted
	a.pending.Turns++
	a.total.Turns++
	a.text = t.Text
	if a.refused != "" {
		reason := a.refused
		a.mu.Unlock()
		return &BudgetError{Reason: reason}
	}
	var refuse EndReason
	if t.Final {
		a.final = true
	} else {
		refuse = a.s.reached(a.total, false)
		a.refused = refuse
	}
	u := a.take(true)
	a.mu.Unlock()

	if refuse != "" {
		a.closedByUs.Store(true)
		a.toolRun.Close()
	}

	// A filter failure stores the finding NULL (ADR 0024 §12.4).
	finding, err := FilterFinding(t.Text)
	if err != nil {
		finding = ""
	}
	u.SetFinding, u.Finding = true, finding
	if err := a.s.stateWrite(a.ctx, func(ctx context.Context) error {
		return a.s.runs.Record(ctx, a.run.ID, u)
	}); err != nil {
		a.putBack(u)
	}

	if refuse != "" {
		return &BudgetError{Reason: refuse}
	}
	return nil
}

// addRunning adds the running time from a.mark to now. Call it with a.mu
// held.
func (a *attempt) addRunning(now time.Time) {
	if d := now.Sub(a.mark); d > 0 {
		a.pending.Running += d
		a.total.Running += d
		a.mark = now
	}
}

// take returns the pending spend, steps and omitted count as an update
// and clears them. With wholeMS the running time is taken in whole
// milliseconds, the unit it is stored in, and the rest stays pending.
// Call it with a.mu held.
func (a *attempt) take(wholeMS bool) RunUpdate {
	u := RunUpdate{AddSpend: a.pending, Steps: a.steps, AddOmitted: a.omitted}
	if wholeMS {
		u.AddSpend.Running = a.pending.Running.Truncate(time.Millisecond)
	}
	a.pending = Spend{Running: a.pending.Running - u.AddSpend.Running}
	a.steps, a.omitted = nil, 0
	return u
}

// putBack returns an update whose Write failed to the pending spend and
// steps, ahead of what came since.
func (a *attempt) putBack(u RunUpdate) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pending.Tokens += u.AddSpend.Tokens
	a.pending.Turns += u.AddSpend.Turns
	a.pending.Running += u.AddSpend.Running
	a.steps = append(u.Steps, a.steps...)
	a.omitted += u.AddOmitted
}

// endPlan is how the end Write leaves the run (ADR 0024 §12.5). Every
// report it may store is prepared, filtered, before the Write; the stop
// request is read inside it.
type endPlan struct {
	// finish, when not nil, makes the run final; its At is set at the end.
	finish *Finish
	// stopCheck makes the Write read the run's stop request first: a run
	// that holds one ends as stopped instead, with the finish in stopped.
	stopCheck bool
	stopped   *Finish
	// other is "any other error": the run goes back to the queue when
	// another attempt is due, else is left for the kind's hook. It is
	// returned.
	other error
	// shutdown records the spend only and leaves the run investigating;
	// cause, the context's, is returned.
	shutdown bool
	cause    error
}

// decide applies the cases of ADR 0024 §12.5 in order, first match. It
// goes by the attempt's own record of a refusal and a final answer and by
// the context's cause, not by the adapter's error, except where a case
// names it. text is Outcome.Text and latest the latest TurnReport.Text,
// which a partial finding falls back on.
func (a *attempt) decide(refused EndReason, final bool, cause error, text, latest string, invErr error) endPlan {
	partialText := text
	if partialText == "" {
		partialText = latest
	}
	switch {
	case refused != "":
		return endPlan{finish: partial(RunFailed, refused, partialText)}
	case final && invErr == nil:
		return endPlan{finish: report(text)}
	case cause != nil && !errors.Is(cause, ErrTimeBudget) && !errors.Is(cause, jobs.ErrStopped):
		// ErrRunEnded, or any other end of the context: a shutdown.
		return endPlan{shutdown: true, cause: cause}
	case errors.Is(cause, ErrTimeBudget):
		return endPlan{finish: partial(RunFailed, ReasonBudgetTime, partialText)}
	case errors.Is(cause, jobs.ErrStopped):
		return endPlan{finish: partial(RunStopped, "", partialText)}
	}
	p := endPlan{stopCheck: true, stopped: partial(RunStopped, "", partialText)}
	switch {
	case invErr == nil:
		p.finish = report(text)
	case errors.Is(invErr, ErrCredentialExpired):
		p.finish = &Finish{State: RunFailed, Reason: ReasonCredentialExpired, Report: &Report{}}
	case errors.Is(invErr, ErrPermanent):
		p.finish = &Finish{State: RunFailed, Reason: ReasonInvestigatorFailed, Report: &Report{}}
	default:
		p.other = invErr
	}
	return p
}

// partial returns the finish of a run that ends in state with reason and
// the partial finding of text (ADR 0024 §13): the parser's report, else
// text as the finding with the budget's summary, or SummaryStopped for a
// stopped run. When the filter fails, the partial finding is dropped and
// the run keeps its reason.
func partial(state RunState, reason EndReason, text string) *Finish {
	summary := BudgetSummary(reason)
	if state == RunStopped {
		summary = SummaryStopped
	}
	r, err := FilterReport(PartialReport(text, summary))
	if err != nil {
		r = Report{}
	}
	return &Finish{State: state, Reason: reason, Report: &r}
}

// report returns the finish of a run whose investigator returned text with
// no error (ADR 0024 §12.5, §13): reported with the filtered report;
// failed with filter_failed and no part stored when the filter fails; or
// failed with investigator_failed for a text that is empty or only white
// space. A failed run keeps no report part: only budget and stopped ends
// keep a partial finding (ADR 0024 §12.5), so the provisional finding is
// cleared.
func report(text string) *Finish {
	if strings.TrimSpace(text) == "" {
		return &Finish{State: RunFailed, Reason: ReasonInvestigatorFailed, Report: &Report{}}
	}
	parsed, _ := ParseReport(text)
	r, err := FilterReport(parsed)
	if err != nil {
		return &Finish{State: RunFailed, Reason: ReasonFilterFailed, Report: &Report{}}
	}
	return &Finish{State: RunReported, Report: &r}
}

// end is the end Write (ADR 0024 §12.5): it records the remaining running
// time, spend and steps (the spend only for a shutdown), then the result
// of p and, for a run it made reported or failed, its report notification
// (ADR 0030 §4), and logs the run's end or its return to the queue after the
// Write commits. A run it ended with credential_expired is then told to the
// admins (ADR 0029 decision 8). It returns nil once the run is final.
func (a *attempt) end(p endPlan) error {
	s := a.s
	now := s.clock.Now()
	a.mu.Lock()
	a.addRunning(now)
	u := a.take(false)
	a.mu.Unlock()
	if p.shutdown {
		u.Steps, u.AddOmitted = nil, 0
	}

	var (
		run                Run
		finished, requeued bool
		reportRefused      bool
	)
	err := s.stateWrite(a.ctx, func(ctx context.Context) error {
		finished, requeued, reportRefused = false, false, false
		if err := s.runs.Record(ctx, a.run.ID, u); err != nil {
			return err
		}
		f := p.finish
		if p.stopCheck {
			cur, err := s.loadRun(ctx, a.run.ID)
			if err != nil {
				return err
			}
			if cur.StopRequestedAt != nil {
				f = p.stopped
			}
		}
		var err error
		switch {
		case f != nil:
			fin := *f
			fin.At = now
			finished, err = s.runs.Finish(ctx, a.run.ID, fin)
		case p.other != nil && a.job.Attempt < a.job.MaxAttempts:
			requeued, err = s.runs.Requeue(ctx, a.run.ID)
		}
		if err != nil {
			return err
		}
		if run, err = s.loadRun(ctx, a.run.ID); err != nil || !finished {
			return err
		}
		reportRefused, err = s.queueRunReport(ctx, run)
		return err
	})
	if err != nil {
		return fmt.Errorf("investigations: end attempt %d of run %d: %w", a.job.Attempt, a.run.ID, err)
	}

	switch {
	case run.State.Final():
		if finished {
			s.logRun(a.ctx, msgRunEnded, run, a.job.Attempt)
			if reportRefused {
				s.logReportRefused(a.ctx, run)
			}
			if run.EndReason == ReasonCredentialExpired {
				s.tellCredentialExpired(a.ctx)
			}
		}
		return nil
	case requeued:
		s.logRun(a.ctx, msgRunRequeued, run, a.job.Attempt)
		return fmt.Errorf("investigations: attempt %d of run %d: %w", a.job.Attempt, a.run.ID, p.other)
	case p.shutdown:
		return fmt.Errorf("investigations: attempt %d of run %d cut short: %w", a.job.Attempt, a.run.ID, p.cause)
	case p.other != nil:
		return fmt.Errorf("investigations: attempt %d of run %d: %w", a.job.Attempt, a.run.ID, p.other)
	default:
		return fmt.Errorf("investigations: attempt %d of run %d: %w", a.job.Attempt, a.run.ID, errNotFinal)
	}
}
