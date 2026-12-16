package companymcp_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
)

// TestAdapterErrors pins the text of each adapter error, which holds nothing
// of the company MCP's, and that none wraps a cause (ADR 0023 decision 8).
func TestAdapterErrors(t *testing.T) {
	tests := []struct {
		err  error
		want string
	}{
		{&companymcp.ServerError{Message: "no file near zebra"}, "company mcp: call refused"},
		{&companymcp.ServerError{}, "company mcp: call refused"},
		{&companymcp.TokenError{}, "company mcp: token refused"},
		{&companymcp.UnreachableError{}, "company mcp: unreachable"},
		{&companymcp.RateLimitError{}, "company mcp: rate limited"},
		{&companymcp.StatusError{Code: 503}, "company mcp: unexpected status"},
		{&companymcp.AnswerError{}, "company mcp: bad answer"},
		{&companymcp.TooLargeError{}, "company mcp: answer too large"},
		{&companymcp.LeakError{}, "company mcp: answer holds the token"},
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

// TestServerErrorKeepsMessage checks that the proxy can still read what the
// company MCP said.
func TestServerErrorKeepsMessage(t *testing.T) {
	err := fmt.Errorf("call: %w", &companymcp.ServerError{Message: "no such file"})
	var se *companymcp.ServerError
	if !errors.As(err, &se) || se.Message != "no such file" {
		t.Errorf("errors.As(%v) gave %+v, want the message", err, se)
	}
}

func TestUserError(t *testing.T) {
	err := error(&companymcp.UserError{Text: "Give a repository"})
	if got := err.Error(); got != "Give a repository" {
		t.Errorf("Error() = %q, want the text", got)
	}
	if cause := errors.Unwrap(err); cause != nil {
		t.Errorf("Unwrap() = %v, want nil", cause)
	}
}
