package httpapi

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

func TestRefusalReason(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"filter internal", fmt.Errorf("x: %w", secretfilter.ErrInternal), "filter"},
		{"deadline", context.DeadlineExceeded, "deadline"},
		{"wrapped deadline", fmt.Errorf("x: %w", context.DeadlineExceeded), "deadline"},
		{"writer busy", store.ErrWriterBusy, "writer_busy"},
		{"wrapped writer busy", fmt.Errorf("x: %w", store.ErrWriterBusy), "writer_busy"},
		{"writer busy at the deadline", fmt.Errorf("x: %w: %w", store.ErrWriterBusy, context.DeadlineExceeded), "writer_busy"},
		{"other", errors.New("disk I/O error"), "store"},
		{"client cancel", fmt.Errorf("x: %w", context.Canceled), "canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := refusalReason(tt.err); got != tt.want {
				t.Errorf("refusalReason(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}
