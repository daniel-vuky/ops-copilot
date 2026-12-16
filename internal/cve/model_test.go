package cve_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

func TestFeedErrorText(t *testing.T) {
	err := fmt.Errorf("fetch: %w", &cve.FeedError{Outcome: "network", Class: "timeout", Kept: 1})
	if err.Error() != "fetch: zero wire: network" {
		t.Errorf("Error() = %q", err.Error())
	}
	var fe *cve.FeedError
	if !errors.As(err, &fe) || fe.Class != "timeout" || fe.Kept != 1 {
		t.Errorf("errors.As = %+v", fe)
	}
}

func TestErrorTexts(t *testing.T) {
	cases := map[error]string{
		cve.ErrTooManyPackages:   "too many packages",
		cve.ErrTooManyAdvisories: "too many advisories",
		cve.ErrTooManyFindings:   "too many findings",
		cve.ErrAnswerTooLarge:    "osv: answer too large",
	}
	for err, want := range cases {
		if err.Error() != want {
			t.Errorf("error text %q, want %q", err.Error(), want)
		}
	}
}

func TestBounds(t *testing.T) {
	if cve.MaxQueries != 100_000 || cve.MaxAdvisories != 10_000 || cve.MaxPairs != 500_000 ||
		cve.MaxFixedEvents != 200_000 || cve.MaxFindings != 50_000 {
		t.Error("a scan bound differs from ADR 0020 decisions 4 and 6")
	}
}
