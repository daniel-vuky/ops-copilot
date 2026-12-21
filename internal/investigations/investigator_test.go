package investigations_test

import (
	"errors"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

func TestUsageCounted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		u    investigations.Usage
		want int64
	}{
		{"zero", investigations.Usage{}, 0},
		{"cache reads are not counted", investigations.Usage{CacheRead: 9_000}, 0},
		{"input, cache writes and output", investigations.Usage{Input: 100, CacheCreation: 20, CacheRead: 3_000, Output: 4}, 124},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.u.Counted(); got != tt.want {
				t.Errorf("Counted() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestBudgetErrorIs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		reason investigations.EndReason
		want   string
	}{
		{investigations.ReasonBudgetTokens, "investigations: token budget reached"},
		{investigations.ReasonBudgetTurns, "investigations: turn budget reached"},
		{investigations.ReasonBudgetTime, "investigations: budget reached"},
		{investigations.EndReason("made up"), "investigations: budget reached"},
	}
	for _, tt := range tests {
		t.Run(string(tt.reason), func(t *testing.T) {
			t.Parallel()

			var err error = &investigations.BudgetError{Reason: tt.reason}
			if !errors.Is(err, investigations.ErrBudget) {
				t.Error("errors.Is(err, ErrBudget) = false")
			}
			if errors.Is(err, investigations.ErrPermanent) {
				t.Error("a budget error wraps ErrPermanent")
			}
			var be *investigations.BudgetError
			if !errors.As(err, &be) || be.Reason != tt.reason {
				t.Errorf("errors.As gives %+v, want reason %q", be, tt.reason)
			}
			if got := err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCredentialExpiredIsPermanent(t *testing.T) {
	t.Parallel()

	if !errors.Is(investigations.ErrCredentialExpired, investigations.ErrPermanent) {
		t.Error("ErrCredentialExpired does not wrap ErrPermanent")
	}
	if errors.Is(investigations.ErrPermanent, investigations.ErrCredentialExpired) {
		t.Error("ErrPermanent wraps ErrCredentialExpired")
	}
	for _, err := range []error{investigations.ErrBudget, investigations.ErrTimeBudget, investigations.ErrRunEnded} {
		if errors.Is(err, investigations.ErrPermanent) {
			t.Errorf("%v wraps ErrPermanent", err)
		}
	}
}
