package cve_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// TestServiceOverviewScan checks ADR 0031 decision 7: the counts and the
// findings pass through, asked for with the dashboard's bound, and Scan is
// what List gives.
func TestServiceOverviewScan(t *testing.T) {
	last := testNow.Add(-20 * time.Hour)
	failed := testNow.Add(-time.Hour)
	next := testNow.Add(21 * time.Hour)
	for name, tc := range map[string]struct {
		status cve.ScanStatus
		active bool
	}{
		"never scanned":            {},
		"scanned, last one failed": {status: cve.ScanStatus{LastAt: &last, FailedAt: &failed}},
		"active":                   {status: cve.ScanStatus{LastAt: &last}, active: true},
	} {
		t.Run(name, func(t *testing.T) {
			d, repo, fj, _ := unitDeps(t)
			repo.newCounts = cve.NewCounts{Critical: 1, High: 2, Medium: 3, Low: 4}
			repo.recent = []cve.RecentFinding{{ID: 12, At: last, Severity: cve.High, State: cve.Open, New: true}}
			repo.status = tc.status
			fj.active, fj.next = tc.active, next
			svc := newUnit(t, d)

			got, err := svc.Overview(t.Context())
			if err != nil {
				t.Fatalf("Overview: %v", err)
			}
			want := cve.Overview{
				New:      repo.newCounts,
				Scan:     cve.ScanInfo{LastAt: tc.status.LastAt, FailedAt: tc.status.FailedAt, NextAt: next, Active: tc.active},
				Findings: repo.recent,
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("Overview = %+v, want %+v", got, want)
			}
			if !reflect.DeepEqual(repo.overviewLimits, []int{20}) {
				t.Errorf("repo.Overview limits = %v, want [20]", repo.overviewLimits)
			}

			listed, err := svc.List(t.Context(), cve.ListFilter{State: cve.FilterOpen})
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if !reflect.DeepEqual(got.Scan, listed.Scan) {
				t.Errorf("Overview.Scan = %+v, List's = %+v", got.Scan, listed.Scan)
			}
		})
	}
}

// TestServiceOverviewFails checks that a part that fails fails the whole
// overview, with its cause kept (ADR 0031 decision 2).
func TestServiceOverviewFails(t *testing.T) {
	broken := errors.New("broken")
	for name, breakIt := range map[string]func(*fakeRepo, *fakeJobs){
		"store":       func(r *fakeRepo, _ *fakeJobs) { r.overviewErr = broken },
		"scan status": func(r *fakeRepo, _ *fakeJobs) { r.statusErr = broken },
		"scan active": func(_ *fakeRepo, j *fakeJobs) { j.activeErr = broken },
	} {
		t.Run(name, func(t *testing.T) {
			d, repo, fj, _ := unitDeps(t)
			repo.newCounts = cve.NewCounts{High: 2}
			breakIt(repo, fj)
			got, err := newUnit(t, d).Overview(t.Context())
			if !errors.Is(err, broken) {
				t.Errorf("Overview error = %v, want %v", err, broken)
			}
			if !reflect.DeepEqual(got, cve.Overview{}) {
				t.Errorf("Overview = %+v with an error, want the zero value", got)
			}
		})
	}
}

// TestServiceNewUrgentCount checks that the count and its error pass
// through.
func TestServiceNewUrgentCount(t *testing.T) {
	d, repo, _, _ := unitDeps(t)
	svc := newUnit(t, d)
	repo.urgent = 3
	if got, err := svc.NewUrgentCount(t.Context()); err != nil || got != 3 {
		t.Errorf("NewUrgentCount = %d, %v, want 3", got, err)
	}
	repo.overviewErr = errors.New("broken")
	if _, err := svc.NewUrgentCount(t.Context()); !errors.Is(err, repo.overviewErr) {
		t.Errorf("NewUrgentCount error = %v, want %v", err, repo.overviewErr)
	}
}
