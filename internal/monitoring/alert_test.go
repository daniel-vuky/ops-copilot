package monitoring_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
)

func TestInvalidPayloadError(t *testing.T) {
	t.Parallel()
	var err error = &monitoring.InvalidPayloadError{Member: "data.essentials.severity"}

	if got, want := err.Error(), "monitoring: invalid alert payload: data.essentials.severity"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	wrapped := fmt.Errorf("ingest: %w", err)
	if !errors.Is(wrapped, monitoring.ErrInvalidPayload) {
		t.Error("errors.Is(wrapped, ErrInvalidPayload) = false")
	}
	if errors.Is(err, errors.New("monitoring: invalid alert payload")) {
		t.Error("errors.Is matched an unrelated error with the same text")
	}
	var p *monitoring.InvalidPayloadError
	if !errors.As(wrapped, &p) {
		t.Fatal("errors.As(wrapped, *InvalidPayloadError) = false")
	}
	if p.Member != "data.essentials.severity" {
		t.Errorf("Member = %q", p.Member)
	}
}

func TestReExportedConstants(t *testing.T) {
	t.Parallel()
	pairs := []struct{ got, want string }{
		{string(monitoring.SeverityCritical), string(investigations.SeverityCritical)},
		{string(monitoring.SeverityHigh), string(investigations.SeverityHigh)},
		{string(monitoring.SeverityMedium), string(investigations.SeverityMedium)},
		{string(monitoring.SeverityLow), string(investigations.SeverityLow)},
		{string(monitoring.StateFiring), string(investigations.StateFiring)},
		{string(monitoring.StateResolved), string(investigations.StateResolved)},
	}
	for _, p := range pairs {
		if p.got != p.want {
			t.Errorf("re-exported %q, want %q", p.got, p.want)
		}
	}
}
