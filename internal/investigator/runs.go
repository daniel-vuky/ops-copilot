package investigator

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
)

// The errors of Run.IssueToken.
var (
	errRunEnded    = errors.New("investigator: the run has ended")
	errTokenIssued = errors.New("investigator: the run has a token already")
)

// Recorder gets one step for each call that finishes while its run is open
// (ADR 0021 decision 3). Steps of a run arrive one at a time, under the
// run's lock: a slow recorder holds up the run's calls and Run.Close, and a
// recorder must not call Run.Close, Runs.CloseAll or Toolset.Call for the
// same run, which would wait for itself.
type Recorder func(Step)

// tokenHash is the SHA-256 of a token's text, the only trace the process
// keeps of it (ADR 0021 decision 6).
type tokenHash [sha256.Size]byte

// Runs holds the open runs and the hashes of their tokens, in memory only
// (ADR 0021 decision 6). It is safe for concurrent use. Make one with
// NewRuns.
type Runs struct {
	mu sync.Mutex
	// open holds the runs that have not ended, so CloseAll finds them.
	open map[*Run]struct{}
	// byToken holds the run of each token.
	byToken map[tokenHash]*Run
	// closed is set by CloseAll: no run opens any more.
	closed bool
}

// NewRuns returns an empty set of runs.
func NewRuns() *Runs {
	return &Runs{open: map[*Run]struct{}{}, byToken: map[tokenHash]*Run{}}
}

// Run is one open or ended run (ADR 0021 decision 6). It is safe for
// concurrent use. Make one with Runs.Open.
type Run struct {
	runs *Runs
	info RunInfo
	rec  Recorder

	// ctx ends when the run does, and is what says so: it ends with the
	// context given to Open, or when Close cancels it.
	ctx    context.Context
	cancel context.CancelFunc

	// finishing is the run's lock: it makes the decision to record a step
	// and the recording one, and serialises the recorder.
	finishing sync.Mutex

	// The rest is guarded by runs.mu. hash is set once issued is, and stop
	// undoes the watch on the context given to Open.
	issued bool
	hash   tokenHash
	stop   func() bool
}

// Open opens a run (ADR 0021 decision 6). It ends at Run.Close, at CloseAll
// or when ctx ends, whichever is first. rec may be nil, and info may be
// zero. After CloseAll, and when ctx has ended, the run has ended already:
// its calls answer OutcomeEnded.
func (r *Runs) Open(ctx context.Context, info RunInfo, rec Recorder) *Run {
	run := &Run{runs: r, info: info, rec: rec}
	run.ctx, run.cancel = context.WithCancel(ctx)

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || run.ctx.Err() != nil {
		run.cancel()
		return run
	}
	r.open[run] = struct{}{}
	// Close waits for r.mu before it reads run.stop. Calls and Lookup do
	// not wait for this to run: they check run.ctx.
	run.stop = context.AfterFunc(ctx, run.Close)
	return run
}

// Lookup returns the open run that token was issued to (ADR 0021 decisions 6
// and 8). Anything else, such as an API key, an OAuth token or the token of
// a run that ended, is unknown.
func (r *Runs) Lookup(token string) (*Run, bool) {
	if !auth.ValidToken(token) {
		return nil, false
	}
	hash := tokenHash(auth.HashToken(token))
	r.mu.Lock()
	defer r.mu.Unlock()
	// The lookup is by hash, so its time says nothing about a token.
	run := r.byToken[hash]
	if run == nil || run.ctx.Err() != nil {
		return nil, false
	}
	return run, true
}

// CloseAll ends every run, as Run.Close does, and opens no new one from then
// on (ADR 0021 decision 7). Every run has ended before it waits for the
// first recorder.
func (r *Runs) CloseAll() {
	r.mu.Lock()
	r.closed = true
	runs := make([]*Run, 0, len(r.open))
	for run := range r.open {
		runs = append(runs, run)
	}
	r.mu.Unlock()

	for _, run := range runs {
		run.cancel()
	}
	for _, run := range runs {
		run.Close()
	}
}

// String keeps what Runs holds out of formatted output. It is a set of
// hashes and runs, which no log needs.
func (r *Runs) String() string { return "investigator.Runs" }

// GoString is String for %#v.
func (r *Runs) GoString() string { return r.String() }

// Info returns what the run was opened with.
func (r *Run) Info() RunInfo { return r.info }

// Done returns a channel that is closed once the run has ended: at Close, at
// Runs.CloseAll or when the context given to Open ends, whichever is first
// (ADR 0021 decision 6). A run opened after CloseAll or with an ended context
// has it closed already. It is the same channel on every call. It closes at
// the cancel, before Close has waited for a step being recorded: a step may
// still be being recorded when it closes; only Close having returned means
// none is (see Close).
func (r *Run) Done() <-chan struct{} { return r.ctx.Done() }

// IssueToken returns the run's token, 43 characters, for the one client of
// the internal endpoint that works for this run (ADR 0021 decision 6). It is
// handed out once: a second call, or a call after the run ended, is an
// error. The caller passes it on by environment, never on a command line or
// to a log.
func (r *Run) IssueToken() (string, error) {
	token, err := auth.NewToken()
	if err != nil {
		return "", fmt.Errorf("investigator: run token: %w", err)
	}
	r.runs.mu.Lock()
	defer r.runs.mu.Unlock()
	// Close cancels ctx before it takes runs.mu to remove the token, so a
	// token added here is always removed.
	if r.ctx.Err() != nil {
		return "", errRunEnded
	}
	if r.issued {
		return "", errTokenIssued
	}
	r.issued, r.hash = true, tokenHash(auth.HashToken(token))
	r.runs.byToken[r.hash] = r
	return token, nil
}

// Close ends the run: its token opens nothing, its calls in flight are
// cancelled and answer OutcomeEnded, and once Close has returned no step is
// recorded (ADR 0021 decision 6). It waits for a step being recorded, not
// for the calls. It may be called more than once.
func (r *Run) Close() {
	r.cancel()

	// A call that decided before the cancel holds the lock until its step
	// is recorded; one that decides later sees that the run ended.
	r.finishing.Lock()
	r.finishing.Unlock() //nolint:staticcheck // waiting is the point

	r.runs.mu.Lock()
	defer r.runs.mu.Unlock()
	delete(r.runs.open, r)
	if r.issued {
		delete(r.runs.byToken, r.hash)
	}
	if r.stop != nil {
		r.stop()
	}
}

// finish records step when the run is open, and reports whether it was. The
// decision and the recording are one under the run's lock (ADR 0021 decision
// 6). A panic of the recorder is recovered, and fault is its type.
func (r *Run) finish(step Step) (open bool, fault string) {
	r.finishing.Lock()
	defer r.finishing.Unlock()
	if r.ctx.Err() != nil {
		return false, ""
	}
	open = true
	if r.rec == nil {
		return open, ""
	}
	defer func() {
		if v := recover(); v != nil {
			fault = causeType(v)
		}
	}()
	r.rec(step)
	return open, ""
}

// String names the run by its number, for a log.
func (r *Run) String() string { return fmt.Sprintf("investigator.Run(%d)", r.info.ID) }

// GoString is String for %#v.
func (r *Run) GoString() string { return r.String() }
