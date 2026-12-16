package investigator

import (
	"context"
	"testing"
	"testing/synctest"
)

// TestEndedRunsAreForgotten checks that an ended run leaves nothing behind
// in Runs, whichever way it ended, so a long-lived process does not keep it.
func TestEndedRunsAreForgotten(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := NewRuns()
		ctx, cancel := context.WithCancel(t.Context())
		runs := []*Run{
			r.Open(t.Context(), RunInfo{ID: 1}, nil),
			r.Open(ctx, RunInfo{ID: 2}, nil),
			r.Open(t.Context(), RunInfo{ID: 3}, nil),
		}
		for _, run := range runs {
			if _, err := run.IssueToken(); err != nil {
				t.Fatalf("IssueToken: %v", err)
			}
		}
		want := func(when string, n int) {
			t.Helper()
			if len(r.open) != n || len(r.byToken) != n {
				t.Errorf("%s: %d open runs and %d tokens, want %d", when, len(r.open), len(r.byToken), n)
			}
		}
		want("opened", 3)
		runs[0].Close()
		want("one closed", 2)
		cancel()
		synctest.Wait()
		want("one context ended", 1)
		r.CloseAll()
		want("all closed", 0)
		r.Open(t.Context(), RunInfo{ID: 4}, nil)
		want("opened after CloseAll", 0)
	})
}
