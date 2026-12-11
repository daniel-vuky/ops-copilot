package jobs_test

import (
	"context"
	"errors"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// active calls s.Active outside any Write and fails the test on error.
func active(t *testing.T, s *jobs.Scheduler, kind, key string) bool {
	t.Helper()
	ok, err := s.Active(t.Context(), kind, key)
	if err != nil {
		t.Fatalf("Active(%s, %s): %v", kind, key, err)
	}
	return ok
}

// TestActive checks ADR 0020 decision 1: Active reports whether a queued
// or running job of the kind holds the key.
func TestActive(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	s := newScheduler(t, db, st, newFakeClock())
	register(t, s, jobs.Kind{Name: "cve.scan", Handler: noop})
	register(t, s, jobs.Kind{Name: "doc.extract", Handler: noop})

	if active(t, s, "cve.scan", "scan") {
		t.Error("Active with no job = true, want false")
	}

	id := enqueue(t, db, s, "cve.scan", nil, jobs.UniqueKey("scan"))
	if !active(t, s, "cve.scan", "scan") {
		t.Error("Active with a queued job = false, want true")
	}
	if active(t, s, "doc.extract", "scan") {
		t.Error("Active of another kind = true, want false")
	}
	if active(t, s, "cve.scan", "other") {
		t.Error("Active of another key = true, want false")
	}

	write(t, db, func(ctx context.Context) error {
		_, err := st.MarkRunning(ctx, id, testNow)
		return err
	})
	if !active(t, s, "cve.scan", "scan") {
		t.Error("Active with a running job = false, want true")
	}

	write(t, db, func(ctx context.Context) error {
		_, err := st.MarkSucceeded(ctx, id, testNow)
		return err
	})
	if active(t, s, "cve.scan", "scan") {
		t.Error("Active after the job succeeded = true, want false")
	}
}

func TestActiveUnknownKind(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	s := newScheduler(t, db, st, newFakeClock())

	if _, err := s.Active(t.Context(), "nope", "scan"); !errors.Is(err, jobs.ErrUnknownKind) {
		t.Errorf("Active(unknown kind) = %v, want jobs.ErrUnknownKind", err)
	}
}

// TestActiveStoreError checks a store failure is returned, wrapped.
func TestActiveStoreError(t *testing.T) {
	t.Parallel()
	db, st := openStore(t)
	fs := newFlakyStore(st)
	fs.failActive.Store(true)
	s := jobs.New(fs, db, jobs.Options{Clock: newFakeClock(), Logger: discard()})
	register(t, s, jobs.Kind{Name: "cve.scan", Handler: noop})

	if ok, err := s.Active(t.Context(), "cve.scan", "scan"); !errors.Is(err, errInjected) || ok {
		t.Errorf("Active = %v, %v; want false and the store error", ok, err)
	}
}
