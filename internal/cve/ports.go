package cve

import (
	"context"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// Advisories is OSV (ADR 0020 decision 5), implemented by
// internal/cve/adapters/osv. Neither method may be called inside a Write.
type Advisories interface {
	// Query returns, per query and in the order of qs, the distinct
	// advisory ids OSV returned that match ValidID; batching, pagination
	// and retries happen inside. It returns an error matching
	// ErrTooManyAdvisories as soon as its running count of kept (query,
	// id) pairs passes MaxPairs.
	Query(ctx context.Context, qs []Query) ([][]string, error)
	// Get reads advisory id and keeps what ADR 0020 decision 6 says, for
	// each of pkgs. It returns false for a withdrawn advisory or one whose
	// own id is not valid.
	Get(ctx context.Context, id string, pkgs []PackageKey) (Advisory, bool, error)
}

// Scorer scores a CVSS vector (ADR 0020 decision 7), implemented by
// internal/cve/adapters/cvss. It returns false for a vector it cannot
// score.
type Scorer interface {
	Score(vector string) (float64, bool)
}

// Briefings is the Zero Wire feed (ADR 0018 decision 2), implemented by
// internal/cve/adapters/zerowire. Its errors are *FeedError.
type Briefings interface {
	Fetch(ctx context.Context) (FeedResult, error)
}

// Repository keeps scans, findings and briefings (ADR 0020 decision 15,
// ADR 0018 decision 7), implemented by internal/cve/adapters/sqlite.
//
// The writes, and StoredFindings and LatestOK, run inside a
// store.Transactor Write, with that Write's ctx (ADR 0005 §2). The reads
// run on the reader pool, or inside a Write when given its ctx.
type Repository interface {
	// ScanRow returns the cve_scans row of job jobID, of any outcome, in
	// or out of a Write.
	ScanRow(ctx context.Context, jobID int64) (ScanRow, bool, error)
	// InsertScan inserts r and returns its id. Its count pointers are
	// stored as given: set for ok, nil (NULL) for failed.
	InsertScan(ctx context.Context, r ScanRow) (int64, error)
	// StoredFindings returns every cve_findings row.
	StoredFindings(ctx context.Context) ([]StoredFinding, error)
	// Apply writes c for scan scanID at time at (ADR 0020 decisions 11
	// and 12): inserts, updates and touches in statements of at most 100
	// rows or ids, finding_cves for inserted rows and those with
	// ReplaceCVEs, then resolves every open row not seen in scanID with
	// one statement, fails unless it resolved len(c.Resolve) rows, and
	// sets the scan's new_count and resolved_count.
	Apply(ctx context.Context, scanID int64, at time.Time, c Changes) error
	// ReplaceBriefings replaces every stored briefing with bs, fetched at
	// fetchedAt (ADR 0018 decision 8).
	ReplaceBriefings(ctx context.Context, bs []Briefing, fetchedAt time.Time) error
	// LatestOK returns the id of the latest ok scan.
	LatestOK(ctx context.Context) (int64, bool, error)
	// SetIgnored marks finding id ignored at at by by, with reason.
	SetIgnored(ctx context.Context, id int64, at time.Time, by, reason string) error
	// SetReopened sets finding id to state at time at, clearing its
	// ignore columns, with resolvedAt as its resolved_at (nil for NULL).
	SetReopened(ctx context.Context, id int64, state State, resolvedAt *time.Time, at time.Time) error

	// FindingByID returns finding id, with its Zero Wire mark when
	// zeroWire is true.
	FindingByID(ctx context.Context, id int64, zeroWire bool) (FindingView, bool, error)
	// List returns one page of findings for f; with zeroWire false it does
	// no Zero Wire join (ADR 0018 decision 3).
	List(ctx context.Context, f ListFilter, zeroWire bool) (ListPage, error)
	// ScanStatus returns the latest ok scan's time and, when the newest
	// scan row failed, its time.
	ScanStatus(ctx context.Context) (ScanStatus, error)
	// ProjectCounts returns every project with at least one open finding.
	ProjectCounts(ctx context.Context) ([]ProjectCount, error)
	// Overview returns the New findings per band and the limit findings
	// that became New last, in the order of Overview.Findings and never
	// nil, from one consistent state of the store (ADR 0031 decisions 1, 7
	// and 9). limit is at least 1.
	Overview(ctx context.Context, limit int) (NewCounts, []RecentFinding, error)
	// NewUrgentCount returns the number of New findings that are high or
	// critical (ADR 0031 decision 3).
	NewUrgentCount(ctx context.Context) (int64, error)
	// LastFetched returns MAX(fetched_at) of the stored briefings, or
	// false when there are none.
	LastFetched(ctx context.Context) (time.Time, bool, error)
}

// Jobs is the job scheduler as the Service uses it (ADR 0020 decisions 2
// and 16); *jobs.Scheduler satisfies it.
type Jobs interface {
	Enqueue(ctx context.Context, kind string, payload []byte, opts ...jobs.EnqueueOption) (int64, error)
	Active(ctx context.Context, kind, key string) (bool, error)
	NextRun(kind string, now time.Time) (time.Time, bool)
}

// Stacks streams the scan inputs (ADR 0020 decision 1);
// *stacks.Service satisfies it.
type Stacks interface {
	ScanPackages(ctx context.Context, fn func(stacks.ScanPackage) error) error
}

// Projects reads a project's name and notification recipients (ADR 0020
// decision 11.4). A missing project gives an error matching ErrNotFound.
type Projects interface {
	NameAndRecipients(ctx context.Context, id int64) (string, []string, error)
}

// Notifier queues a notification inside the caller's Write (ADR 0017
// decision 10); *notify.Service satisfies it.
type Notifier interface {
	Queue(ctx context.Context, n notify.Notification, recipients []string) (int64, error)
}
