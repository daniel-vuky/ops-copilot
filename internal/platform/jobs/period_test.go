package jobs

import (
	"testing"
	"time"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestPeriodStart(t *testing.T) {
	t.Parallel()
	tests := []struct {
		now           string
		every, offset time.Duration
		want          string
	}{
		{now: "2026-11-28T19:59:59Z", every: 24 * time.Hour, offset: 20 * time.Hour, want: "2026-11-27T20:00:00Z"},
		{now: "2026-11-28T20:00:00Z", every: 24 * time.Hour, offset: 20 * time.Hour, want: "2026-11-28T20:00:00Z"},
		{now: "2026-11-28T10:30:00Z", every: time.Hour, offset: 0, want: "2026-11-28T10:00:00Z"},
		{now: "1969-12-31T23:30:00Z", every: time.Hour, offset: 0, want: "1969-12-31T23:00:00Z"},
	}
	for _, tt := range tests {
		got := periodStart(mustTime(t, tt.now), tt.every, tt.offset)
		if want := mustTime(t, tt.want); !got.Equal(want) || got.Location() != time.UTC {
			t.Errorf("periodStart(%s, %v, %v) = %v, want %v UTC", tt.now, tt.every, tt.offset, got, want)
		}
	}
}

func TestNextRun(t *testing.T) {
	t.Parallel()
	s := newTestScheduler()
	if err := s.Register(recurringKind()); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(baseKind()); err != nil {
		t.Fatal(err)
	}
	now := mustTime(t, "2026-11-28T19:59:59Z")
	got, ok := s.NextRun("cve.scan", now)
	if want := mustTime(t, "2026-11-28T20:00:00Z"); !ok || !got.Equal(want) {
		t.Errorf("NextRun(cve.scan) = %v, %v; want %v, true", got, ok, want)
	}
	// At a period start the next run is the following one, strictly after now.
	at := mustTime(t, "2026-11-28T20:00:00Z")
	got, ok = s.NextRun("cve.scan", at)
	if want := mustTime(t, "2026-11-29T20:00:00Z"); !ok || !got.Equal(want) {
		t.Errorf("NextRun(cve.scan) at a period start = %v, %v; want %v, true", got, ok, want)
	}
	if _, ok := s.NextRun("missing", now); ok {
		t.Error("NextRun(unknown kind) ok = true, want false")
	}
	if _, ok := s.NextRun("doc.extract", now); ok {
		t.Error("NextRun(non-recurring kind) ok = true, want false")
	}
}

func TestDailyOffset(t *testing.T) {
	t.Parallel()
	const now = "2026-11-28T10:30:00Z"
	tests := []struct {
		zone  string
		now   string
		start time.Duration
		want  time.Duration
	}{
		{zone: "Asia/Ho_Chi_Minh", now: now, start: 2 * time.Hour, want: 19 * time.Hour},
		{zone: "Asia/Ho_Chi_Minh", now: now, start: 3 * time.Hour, want: 20 * time.Hour},
		{zone: "Asia/Ho_Chi_Minh", now: now, start: 6 * time.Hour, want: 23 * time.Hour},
		{zone: "UTC", now: now, start: 2 * time.Hour, want: 2 * time.Hour},
		{zone: "America/New_York", now: "2026-01-15T10:30:00Z", start: 3 * time.Hour, want: 8 * time.Hour},
		{zone: "America/New_York", now: "2026-07-15T10:30:00Z", start: 3 * time.Hour, want: 7 * time.Hour},
		{zone: "Asia/Kolkata", now: now, start: 2 * time.Hour, want: 20*time.Hour + 30*time.Minute},
	}
	for _, tt := range tests {
		loc, err := time.LoadLocation(tt.zone)
		if err != nil {
			t.Fatal(err)
		}
		got := DailyOffset(mustTime(t, tt.now), loc, tt.start)
		if got != tt.want {
			t.Errorf("DailyOffset(%s, %s, %v) = %v, want %v", tt.now, tt.zone, tt.start, got, tt.want)
		}
		if got < 0 || got >= 24*time.Hour {
			t.Errorf("DailyOffset(%s, %s, %v) = %v, want it in [0, 24h)", tt.now, tt.zone, tt.start, got)
		}
	}
}
