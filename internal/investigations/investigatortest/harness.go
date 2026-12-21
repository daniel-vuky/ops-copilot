package investigatortest

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// The tools of the harness.
const (
	// toolEcho answers its "text" argument.
	toolEcho = "echo"
	// toolSlow signals SlowStarted, then blocks until its call ends.
	toolSlow = "slow"
)

// slowTimeout is the budget of one call of toolSlow: longer than any
// deadline of the test set, so the run's context, not the call's own
// budget, ends it.
const slowTimeout = 30 * time.Second

// echoSchema is the input schema of toolEcho.
const echoSchema = `{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`

// Harness is what an adapter under test works with: the runs and the tool
// set that the domain would give it (ADR 0024 §17). Make one with
// NewHarness.
type Harness struct {
	// Runs opens the runs; an adapter's internal endpoint looks tokens up
	// in it.
	Runs *investigator.Runs
	// Tools is the tool set, with toolEcho and toolSlow.
	Tools *investigator.Toolset
	// SlowStarted receives once each time toolSlow starts, up to 16 starts
	// nobody has received.
	SlowStarted <-chan struct{}

	// listed counts the listings of Tools by run.
	listed *listings
}

// NewHarness returns a harness with a tool set of two tools: toolEcho,
// which answers its "text" argument, and toolSlow, which signals
// SlowStarted and blocks until its call ends. Every run of it ends when the
// test does.
//
// toolEcho takes its definition from a Source, so each listing by
// Toolset.Tools is counted for the run it lists for.
func NewHarness(t *testing.T) Harness {
	t.Helper()

	listed := &listings{byRun: map[int64]int{}}
	started := make(chan struct{}, 16)
	tools, err := investigator.NewToolset(
		investigator.Options{Logger: slog.New(slog.DiscardHandler)},
		investigator.Tool{Name: toolEcho, Source: listed, Call: echo},
		investigator.Tool{
			Name:        toolSlow,
			Title:       "Slow",
			Description: "Waits until the call is cancelled and answers nothing.",
			InputSchema: json.RawMessage(`{"type":"object"}`),
			Timeout:     slowTimeout,
			Call: func(ctx context.Context, _ investigator.RunInfo, _ json.RawMessage) (investigator.Result, error) {
				select {
				case started <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return investigator.Result{}, context.Cause(ctx)
			},
		},
	)
	if err != nil {
		t.Fatalf("investigatortest: tool set: %v", err)
	}
	runs := investigator.NewRuns()
	t.Cleanup(runs.CloseAll)
	return Harness{Runs: runs, Tools: tools, SlowStarted: started, listed: listed}
}

// echo is the work of toolEcho.
func echo(_ context.Context, _ investigator.RunInfo, args json.RawMessage) (investigator.Result, error) {
	var in struct {
		Text string `json:"text"`
	}
	if err := investigator.DecodeArgs(args, &in, "text"); err != nil {
		return investigator.Result{}, err
	}
	return investigator.TextResult(in.Text), nil
}

// listings is the Source of toolEcho's definition. It counts how often a
// listing asked for it, by run.
type listings struct {
	mu    sync.Mutex
	byRun map[int64]int
}

// Definitions gives toolEcho's definition and counts the listing.
func (l *listings) Definitions(_ context.Context, run investigator.RunInfo) (map[string]investigator.Definition, error) {
	l.mu.Lock()
	l.byRun[run.ID]++
	l.mu.Unlock()
	return map[string]investigator.Definition{toolEcho: {
		Title:       "Echo",
		Description: "Answers its text argument.",
		InputSchema: json.RawMessage(echoSchema),
	}}, nil
}

// count returns how many listings were for the run numbered id.
func (l *listings) count(id int64) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.byRun[id]
}
