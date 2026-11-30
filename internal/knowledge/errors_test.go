package knowledge_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

func TestIsPermanentAndReasonFor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		err       error
		permanent bool
		reason    string
	}{
		{"unparseable", knowledge.ErrUnparseable, true, "cannot be parsed"},
		{"text too large", knowledge.ErrTextTooLarge, true, "text too large"},
		{"too many pages", knowledge.ErrTooManyPages, true, "too many pages"},
		{"time limit", knowledge.ErrTimeLimit, true, "took longer than 60 s"},
		{"memory limit", knowledge.ErrMemoryLimit, true, "used more than 512 MB"},
		{"bad output", knowledge.ErrBadOutput, true, "extraction failed"},
		{"wrapped sentinel", fmt.Errorf("pdf page 3: %w", knowledge.ErrUnparseable), true, "cannot be parsed"},
		{"jobs.Permanent of a sentinel", jobs.Permanent(knowledge.ErrMemoryLimit), true, "used more than 512 MB"},
		{"wrapped unknown", fmt.Errorf("start child: %w", errors.New("exec format error")), false, "extraction failed"},
		{"context cancelled", fmt.Errorf("extract: %w", context.Canceled), false, "extraction failed"},
		{"nil", nil, false, "extraction failed"},
		{"upload error", knowledge.ErrTooLarge, false, "extraction failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := knowledge.IsPermanent(tt.err); got != tt.permanent {
				t.Errorf("IsPermanent(%v) = %v, want %v", tt.err, got, tt.permanent)
			}
			if got := knowledge.ReasonFor(tt.err); got != tt.reason {
				t.Errorf("ReasonFor(%v) = %q, want %q", tt.err, got, tt.reason)
			}
		})
	}
}

func TestReasonConstants(t *testing.T) {
	t.Parallel()

	// The fixed reasons shown to members (ADR 0008 §4, §5 and §8).
	want := map[string]string{
		knowledge.ReasonUnparseable:     "cannot be parsed",
		knowledge.ReasonTextTooLarge:    "text too large",
		knowledge.ReasonTooManyPages:    "too many pages",
		knowledge.ReasonLibraryTextFull: "library text full",
		knowledge.ReasonTimeLimit:       "took longer than 60 s",
		knowledge.ReasonMemoryLimit:     "used more than 512 MB",
		knowledge.ReasonFailed:          "extraction failed",
	}
	if len(want) != 7 {
		t.Fatalf("reasons are not distinct: %v", want)
	}
	for got, w := range want {
		if got != w {
			t.Errorf("reason = %q, want %q", got, w)
		}
	}
}

func TestDuplicateError(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("upload: %w", &knowledge.DuplicateError{DocID: 42})
	var de *knowledge.DuplicateError
	if !errors.As(err, &de) {
		t.Fatalf("errors.As(%v, *DuplicateError) = false", err)
	}
	if de.DocID != 42 {
		t.Errorf("DocID = %d, want 42", de.DocID)
	}
	if got, want := de.Error(), "knowledge: already in the library as doc 42"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if knowledge.IsPermanent(err) {
		t.Error("IsPermanent(duplicate) = true, want false")
	}
}

func TestSentinelsDistinct(t *testing.T) {
	t.Parallel()

	all := []error{
		knowledge.ErrBadRequest, knowledge.ErrUnsupportedType, knowledge.ErrTooLarge,
		knowledge.ErrQuotaExceeded, knowledge.ErrNotFound,
		knowledge.ErrUnparseable, knowledge.ErrTextTooLarge, knowledge.ErrTooManyPages,
		knowledge.ErrTimeLimit, knowledge.ErrMemoryLimit, knowledge.ErrBadOutput,
	}
	for i, a := range all {
		for j, b := range all {
			if i != j && errors.Is(a, b) {
				t.Errorf("errors.Is(%v, %v) = true, want distinct sentinels", a, b)
			}
		}
	}
}
