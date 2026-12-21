package investigatortest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/investigatortest"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

func TestFakeConformance(t *testing.T) {
	t.Parallel()

	investigatortest.RunConformance(t, func(_ *testing.T, _ investigatortest.Harness, s investigatortest.Script) investigations.Investigator {
		return investigatortest.NewFake(s)
	})
}

// TestFakeScriptEndsWithoutFinalTurn checks the Fake's own behaviour, which
// is not part of the contract: a script that runs out without a final turn
// returns the latest text and nil.
func TestFakeScriptEndsWithoutFinalTurn(t *testing.T) {
	t.Parallel()

	h := investigatortest.NewHarness(t)
	var steps []investigator.Step
	run := h.Runs.Open(t.Context(), investigator.RunInfo{ID: 3}, func(s investigator.Step) { steps = append(steps, s) })
	defer run.Close()
	fake := investigatortest.NewFake(investigatortest.Script{Turns: []investigatortest.ScriptTurn{
		{Text: "Partial text.", Calls: []investigatortest.ScriptCall{{Name: "echo", Args: json.RawMessage(`{"text":"looked"}`)}}},
		{Calls: []investigatortest.ScriptCall{{Name: "echo", Args: json.RawMessage(`{"text":"looked again"}`)}}},
	}})
	var turns []investigations.TurnReport
	out, err := fake.Investigate(t.Context(), investigations.Request{
		Run:   run,
		Tools: h.Tools,
		Turn: func(_ context.Context, r investigations.TurnReport) error {
			turns = append(turns, r)
			return nil
		},
	})

	if err != nil || out.Text != "Partial text." {
		t.Errorf("Investigate = %q, %v; want the latest text and nil", out.Text, err)
	}
	if len(turns) != 2 || turns[0].Final || turns[1].Final {
		t.Errorf("turns = %+v, want two that are not final", turns)
	}
	if len(steps) != 2 {
		t.Errorf("%d steps, want 2", len(steps))
	}
	if got := fake.Received(); len(got) != 2 || !slices.Equal(got[1], []string{"looked"}) {
		t.Errorf("Received() = %q, want the first answer for the second turn", got)
	}
	if got := fake.Requests(); len(got) != 1 || got[0].Run != run {
		t.Errorf("Requests() = %+v, want the one request", got)
	}
	if got := fake.Offered(); !slices.Equal(got, []string{"echo", "slow"}) {
		t.Errorf("Offered() = %q, want echo and slow", got)
	}
}

// TestFakeFailurePassesOnKind checks that a scripted failure passes on only
// its kind, in a fixed text: ErrCredentialExpired (which wraps
// ErrPermanent), ErrPermanent, or neither.
func TestFakeFailurePassesOnKind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                  string
		fail                  error
		permanent, credential bool
	}{
		{"credential expired", fmt.Errorf("script words: %w", investigations.ErrCredentialExpired), true, true},
		{"permanent", fmt.Errorf("script words: %w", investigations.ErrPermanent), true, false},
		{"plain", errors.New("script words"), false, false},
		{"nil", nil, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h := investigatortest.NewHarness(t)
			run := h.Runs.Open(t.Context(), investigator.RunInfo{ID: 5}, nil)
			defer run.Close()
			fake := investigatortest.NewFake(investigatortest.Script{
				Turns:  []investigatortest.ScriptTurn{{Text: "script words"}},
				FailAt: 1,
				Fail:   tt.fail,
			})
			_, err := fake.Investigate(t.Context(), investigations.Request{
				Run:   run,
				Tools: h.Tools,
				Turn:  func(context.Context, investigations.TurnReport) error { return nil },
			})

			if err == nil {
				t.Fatal("Investigate error = nil, want the failure")
			}
			if got := errors.Is(err, investigations.ErrPermanent); got != tt.permanent {
				t.Errorf("errors.Is(err, ErrPermanent) = %v, want %v", got, tt.permanent)
			}
			if got := errors.Is(err, investigations.ErrCredentialExpired); got != tt.credential {
				t.Errorf("errors.Is(err, ErrCredentialExpired) = %v, want %v", got, tt.credential)
			}
			if strings.Contains(err.Error(), "script words") {
				t.Errorf("the error text holds script text: %q", err.Error())
			}
		})
	}
}
