package cve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// KindScan is the scan job kind and ScanKey the unique key its period jobs
// and "Scan now" share (ADR 0020 decision 2).
const (
	KindScan = "cve.scan"
	ScanKey  = "scan"
)

// The cve.scan kind (ADR 0020 decision 2): a daily period starting at
// scanHour in the display time zone, 15 minutes per attempt, one at a time.
const (
	scanEvery   = 24 * time.Hour
	scanHour    = 6 * time.Hour
	scanTimeout = 15 * time.Minute
)

// ServiceDeps are what a Service is built from (ADR 0020 decision 1).
type ServiceDeps struct {
	// Repo keeps scans, findings and briefings; required.
	Repo Repository
	// Tx runs the Writes (ADR 0005 §2); required.
	Tx store.Transactor
	// Clock gives every time (ADR 0005 §1); nil means clock.System.
	Clock clock.Clock
	// Jobs queues "Scan now" and reports the scan's state; required.
	Jobs Jobs
	// Advisories is OSV; required.
	Advisories Advisories
	// Scorer scores CVSS vectors; required.
	Scorer Scorer
	// Briefings is the Zero Wire feed; required when ZeroWire is set and
	// never called when it is not (ADR 0018 decision 3).
	Briefings Briefings
	// ZeroWire is ZERO_WIRE_ENABLED (ADR 0018 decision 3).
	ZeroWire bool
	// Stacks streams the scan inputs; required.
	Stacks Stacks
	// Projects reads a project's name and recipients; required.
	Projects Projects
	// Notifier queues the new-findings notification; required.
	Notifier Notifier
	// Filter is secretfilter.Text with no exemptions, applied to the
	// project name of a notification (ADR 0020 decision 13); required, so
	// the "project <id>" fallback of NotificationFor never hides a wiring
	// mistake.
	Filter func(string) (string, error)
	// Location is DISPLAY_TZ, which places the daily start at 06:00 (ADR
	// 0020 decision 2); required.
	Location *time.Location
	// Logger receives the lines of ADR 0020 decision 17 and ADR 0018
	// decision 12; nil means slog.Default().
	Logger *slog.Logger
}

// Service runs CVE scans and keeps the findings' states (ADR 0020): the
// cve.scan job, "Scan now", ignore and reopen, and the list and overview
// reads.
type Service struct {
	repo       Repository
	tx         store.Transactor
	clock      clock.Clock
	jobs       Jobs
	advisories Advisories
	scorer     Scorer
	briefings  Briefings
	zeroWire   bool
	stacks     Stacks
	projects   Projects
	notifier   Notifier
	filter     func(string) (string, error)
	offset     time.Duration
	log        *slog.Logger
}

// NewService returns a Service on d. It refuses a missing Repo, Tx, Jobs,
// Advisories, Scorer, Stacks, Projects, Notifier, Filter or Location, and
// a missing Briefings when ZeroWire is set. The daily start's offset is
// fixed from Location's UTC offset at this call (ADR 0020 decision 2).
func NewService(d ServiceDeps) (*Service, error) {
	switch {
	case d.Repo == nil:
		return nil, errors.New("cve: nil repository")
	case d.Tx == nil:
		return nil, errors.New("cve: nil transactor")
	case d.Jobs == nil:
		return nil, errors.New("cve: nil jobs")
	case d.Advisories == nil:
		return nil, errors.New("cve: nil advisories")
	case d.Scorer == nil:
		return nil, errors.New("cve: nil scorer")
	case d.ZeroWire && d.Briefings == nil:
		return nil, errors.New("cve: Zero Wire on with nil briefings")
	case d.Stacks == nil:
		return nil, errors.New("cve: nil stacks")
	case d.Projects == nil:
		return nil, errors.New("cve: nil projects")
	case d.Notifier == nil:
		return nil, errors.New("cve: nil notifier")
	case d.Filter == nil:
		return nil, errors.New("cve: nil filter")
	case d.Location == nil:
		return nil, errors.New("cve: nil location")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	s := &Service{
		repo:       d.Repo,
		tx:         d.Tx,
		clock:      d.Clock,
		jobs:       d.Jobs,
		advisories: d.Advisories,
		scorer:     d.Scorer,
		zeroWire:   d.ZeroWire,
		stacks:     d.Stacks,
		projects:   d.Projects,
		notifier:   d.Notifier,
		filter:     d.Filter,
		offset:     dailyOffset(d.Clock.Now(), d.Location),
		log:        d.Logger,
	}
	if d.ZeroWire {
		s.briefings = d.Briefings
	}
	return s, nil
}

// dailyOffset returns the offset from the Unix epoch that starts a 24 h
// period at 06:00 in loc, with loc's UTC offset at now (ADR 0020 decision
// 2, ADR 0006 §5): 23 h for Asia/Ho_Chi_Minh, 6 h for UTC.
func dailyOffset(now time.Time, loc *time.Location) time.Duration {
	_, secs := now.In(loc).Zone()
	off := (scanHour - time.Duration(secs)*time.Second) % scanEvery
	if off < 0 {
		off += scanEvery
	}
	return off
}

// ScanKind returns the cve.scan job kind (ADR 0020 decisions 2 and 14):
// every 24 h at 06:00 in the display time zone, period key "scan", the
// default attempts, 15 minutes per attempt, one at a time, and the hook
// that records a failed scan. Register it before the scheduler's Recover.
func (s *Service) ScanKind() jobs.Kind {
	return jobs.Kind{
		Name:        KindScan,
		Handler:     s.scan,
		OnFailed:    s.scanFailed,
		Concurrency: 1,
		Timeout:     scanTimeout,
		Every:       scanEvery,
		Offset:      s.offset,
		PeriodKey:   ScanKey,
	}
}

// ZeroWireEnabled reports ZERO_WIRE_ENABLED (ADR 0018 decision 3).
func (s *Service) ZeroWireEnabled() bool { return s.zeroWire }

// ScanNow queues a cve.scan job with the unique key "scan" in its own
// Write (ADR 0020 decision 2). It returns ErrScanActive while a scan is
// queued or running.
func (s *Service) ScanNow(ctx context.Context) error {
	var id int64
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		var err error
		id, err = s.jobs.Enqueue(ctx, KindScan, nil, jobs.UniqueKey(ScanKey))
		return err
	})
	if errors.Is(err, jobs.ErrAlreadyActive) {
		return ErrScanActive
	}
	if err != nil {
		return fmt.Errorf("cve: scan now: %w", err)
	}
	s.log.Info("cve scan requested", "job_id", id, "action", "scan_now")
	return nil
}

// List returns one page of findings and the scan status (ADR 0020 decision
// 16). The Zero Wire filter is dropped when Zero Wire is off (ADR 0018
// decision 3). A ProjectID that names no project gives ErrNotFound.
func (s *Service) List(ctx context.Context, f ListFilter) (ListResult, error) {
	if f.ProjectID != 0 {
		if _, _, err := s.projects.NameAndRecipients(ctx, f.ProjectID); err != nil {
			if errors.Is(err, ErrNotFound) {
				return ListResult{}, ErrNotFound
			}
			return ListResult{}, fmt.Errorf("cve: list: read project: %w", err)
		}
	}
	if !s.zeroWire {
		f.ZeroWire = false
	}
	page, err := s.repo.List(ctx, f, s.zeroWire)
	if err != nil {
		return ListResult{}, fmt.Errorf("cve: list: %w", err)
	}
	scan, err := s.scanInfo(ctx)
	if err != nil {
		return ListResult{}, fmt.Errorf("cve: list: %w", err)
	}
	return ListResult{ListPage: page, Scan: scan}, nil
}

// Overview returns the New findings per band, the scan status as List
// gives it and the findings that became New last (ADR 0031 decisions 7
// and 9). The scan status is read after the store's snapshot, so a scan
// that commits in between shows its last_at beside the previous scan's
// counts for one refresh (ADR 0031, Consequences).
func (s *Service) Overview(ctx context.Context) (Overview, error) {
	counts, recent, err := s.repo.Overview(ctx, OverviewFindings)
	if err != nil {
		return Overview{}, fmt.Errorf("cve: overview: %w", err)
	}
	scan, err := s.scanInfo(ctx)
	if err != nil {
		return Overview{}, fmt.Errorf("cve: overview: %w", err)
	}
	return Overview{New: counts, Scan: scan, Findings: recent}, nil
}

// NewUrgentCount returns the number of New findings that are high or
// critical, the Sidebar's badge (ADR 0031 decision 3).
func (s *Service) NewUrgentCount(ctx context.Context) (int64, error) {
	n, err := s.repo.NewUrgentCount(ctx)
	if err != nil {
		return 0, fmt.Errorf("cve: new urgent count: %w", err)
	}
	return n, nil
}

// scanInfo returns the scan status (ADR 0020 decision 16), the same for
// the list and the dashboard.
func (s *Service) scanInfo(ctx context.Context) (ScanInfo, error) {
	status, err := s.repo.ScanStatus(ctx)
	if err != nil {
		return ScanInfo{}, fmt.Errorf("scan status: %w", err)
	}
	active, err := s.jobs.Active(ctx, KindScan, ScanKey)
	if err != nil {
		return ScanInfo{}, fmt.Errorf("scan active: %w", err)
	}
	next, _ := s.jobs.NextRun(KindScan, s.clock.Now())
	return ScanInfo{LastAt: status.LastAt, FailedAt: status.FailedAt, NextAt: next, Active: active}, nil
}

// Finding returns finding id, with its Zero Wire mark when Zero Wire is
// on, or ErrNotFound.
func (s *Service) Finding(ctx context.Context, id int64) (FindingView, error) {
	v, ok, err := s.repo.FindingByID(ctx, id, s.zeroWire)
	if err != nil {
		return FindingView{}, fmt.Errorf("cve: read finding: %w", err)
	}
	if !ok {
		return FindingView{}, ErrNotFound
	}
	return v, nil
}

// ProjectCounts returns every project with at least one open finding (ADR
// 0020 decision 16).
func (s *Service) ProjectCounts(ctx context.Context) ([]ProjectCount, error) {
	pcs, err := s.repo.ProjectCounts(ctx)
	if err != nil {
		return nil, fmt.Errorf("cve: project counts: %w", err)
	}
	return pcs, nil
}

// LastFetched returns the last successful Zero Wire fetch, or false when
// there is none. When Zero Wire is off it reads nothing and returns false
// (ADR 0020 decision 21).
func (s *Service) LastFetched(ctx context.Context) (time.Time, bool, error) {
	if !s.zeroWire {
		return time.Time{}, false, nil
	}
	at, ok, err := s.repo.LastFetched(ctx)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("cve: last fetched: %w", err)
	}
	return at, ok, nil
}

// scanFailed is the cve.scan OnFailed hook (ADR 0020 decision 14): inside
// the scheduler's Write, it inserts a failed cve_scans row for job, timed
// by the clock now, unless the job already has a row.
func (s *Service) scanFailed(ctx context.Context, job jobs.Job, _ jobs.Reason, _ string) error {
	_, found, err := s.repo.ScanRow(ctx, job.ID)
	if err != nil {
		return fmt.Errorf("cve: read scan row: %w", err)
	}
	if found {
		return nil
	}
	now := s.clock.Now()
	if _, err := s.repo.InsertScan(ctx, ScanRow{JobID: job.ID, StartedAt: now, FinishedAt: now, Outcome: OutcomeFailed}); err != nil {
		return fmt.Errorf("cve: record failed scan: %w", err)
	}
	return nil
}
