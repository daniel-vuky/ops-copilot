package nrtools_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/nrtools"
)

// TestAdapterErrors pins the text of each adapter error, which holds nothing
// of New Relic's, and that none wraps a cause (ADR 0022 decision 7).
func TestAdapterErrors(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{&nrtools.QueryError{Message: "NRQL Syntax Error near zebra"}, "new relic: query refused"},
		{&nrtools.QueryError{}, "new relic: query refused"},
		{&nrtools.QueryTimeoutError{}, "new relic: query timeout"},
		{&nrtools.RateLimitError{}, "new relic: rate limited"},
		{&nrtools.TooLargeError{}, "new relic: answer too large"},
		{&nrtools.KeyError{}, "new relic: key refused"},
		{&nrtools.UnreachableError{}, "new relic: unreachable"},
		{&nrtools.StatusError{Code: 503}, "new relic: unexpected status"},
		{&nrtools.AnswerError{}, "new relic: bad answer"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%T", tt.err), func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
			if cause := errors.Unwrap(tt.err); cause != nil {
				t.Errorf("Unwrap() = %v, want nil", cause)
			}
		})
	}
}

// TestQueryErrorKeepsMessage checks that the tools can still read what New
// Relic said of the query.
func TestQueryErrorKeepsMessage(t *testing.T) {
	err := fmt.Errorf("nrql: %w", &nrtools.QueryError{Message: "unknown function"})
	var qe *nrtools.QueryError
	if !errors.As(err, &qe) || qe.Message != "unknown function" {
		t.Errorf("errors.As(%v) gave %+v, want the message", err, qe)
	}
}

func TestUserError(t *testing.T) {
	err := error(&nrtools.UserError{Text: "Give a shorter name"})
	if got := err.Error(); got != "Give a shorter name" {
		t.Errorf("Error() = %q, want the text", got)
	}
	if cause := errors.Unwrap(err); cause != nil {
		t.Errorf("Unwrap() = %v, want nil", cause)
	}
}
