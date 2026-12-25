package cve

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// State is the state of a finding (ADR 0020 decision 12).
type State string

// The finding states.
const (
	Open     State = "open"
	Resolved State = "resolved"
	Ignored  State = "ignored"
)

// Bounds of one scan (ADR 0020 decisions 4 and 6). Passing any fails the
// attempt permanently and writes nothing.
const (
	// MaxQueries is the most distinct (ecosystem, name, version) queries.
	MaxQueries = 100_000
	// MaxAdvisories is the most distinct advisories read.
	MaxAdvisories = 10_000
	// MaxPairs is the most (query, advisory) pairs kept.
	MaxPairs = 500_000
	// MaxFixedEvents is the most fixed events kept in all.
	MaxFixedEvents = 200_000
	// MaxFindings is the most findings across all projects.
	MaxFindings = 50_000
)

// Bounds of what one finding keeps (ADR 0020 decisions 6 and 9, ADR 0018
// decision 7).
const (
	// MaxSummaryBytes is where an OSV summary is cut, before its "…".
	MaxSummaryBytes = 300
	// MaxFindingAliases is the most aliases a finding keeps.
	MaxFindingAliases = 100
	// MaxFindingCVEs is the most CVE ids a finding keeps in finding_cves.
	MaxFindingCVEs = 20
)

// PackageKey is a package of one ecosystem, its Name after
// stacks.Normalize.
type PackageKey struct {
	Ecosystem stacks.Ecosystem
	Name      string
}

// Query is one OSV query: a package version as the stack stores it (ADR
// 0020 decision 3).
type Query struct {
	Ecosystem stacks.Ecosystem
	Name      string
	Version   string
}

// Vector is one CVSS severity entry of an advisory: Type is VectorV3 or
// VectorV4 (ADR 0020 decision 6).
type Vector struct {
	Type   string
	Vector string
}

// Advisory is what a scan keeps of one OSV record (ADR 0020 decision 6):
// its id, its cleaned summary, its first 50 valid aliases in OSV's order,
// and per queried package the vectors and fixed events.
type Advisory struct {
	ID       string
	Summary  string
	Aliases  []string
	Packages map[PackageKey]PackageDetail
}

// PackageDetail is what an advisory says of one package (ADR 0020
// decision 6): at most 16 vectors of at most 256 bytes each, top-level
// first, and the first 20 fixed events in OSV's order.
type PackageDetail struct {
	Vectors []Vector
	Fixed   []string
}

// Member is one advisory of a finding's group for one project and package
// (ADR 0020 decision 8). Score and Scored are AdvisoryScore of its vectors
// for the package; Fixed are its fixed events for the package; Versions
// are the package's queried versions whose query returned it.
type Member struct {
	ID       string
	Summary  string
	Aliases  []string
	Score    float64
	Scored   bool
	Fixed    []string
	Versions []string
}

// Candidate is one group of advisories found for one project's package:
// a finding as a scan sees it, before it is matched to the stored ones
// (ADR 0020 decisions 8–10). Entries are the project's entries of the
// package whose Version is among the members' Versions.
type Candidate struct {
	ProjectID int64
	Ecosystem stacks.Ecosystem
	Package   string
	Members   []Member
	Entries   []stacks.ScanPackage
}

// FindingValues are the fields of a finding a scan sets (ADR 0020
// decisions 9 and 10). Aliases is never nil; Fixed is nil when no fix is
// known.
type FindingValues struct {
	AdvisoryID string
	Aliases    []string
	Summary    string
	Severity   Severity
	Installed  string
	Guessed    bool
	Source     string
	Fixed      *string
}

// StoredFinding is one cve_findings row as a scan reads it (ADR 0020
// decision 15). ResolvedAt is nil unless the row has a resolved_at.
type StoredFinding struct {
	ID             int64
	ProjectID      int64
	Ecosystem      stacks.Ecosystem
	Package        string
	AdvisoryID     string
	Aliases        []string
	Summary        string
	Severity       Severity
	Installed      string
	Guessed        bool
	Source         string
	Fixed          *string
	State          State
	NewScanID      int64
	LastSeenScanID int64
	ResolvedAt     *time.Time
}

// NewFinding is a finding a scan inserts: open, first seen at the scan's
// time, New in this scan (ADR 0020 decision 12).
type NewFinding struct {
	ProjectID int64
	Ecosystem stacks.Ecosystem
	Package   string
	FindingValues
}

// FindingUpdate is a found row whose stored fields or state change (ADR
// 0020 decisions 11.2 and 12). The row also gets last_seen_scan_id this
// scan. ClearResolved sets resolved_at to NULL (a row reopened from
// resolved); ReplaceCVEs replaces its finding_cves rows (ADR 0020 decision
// 11.3).
type FindingUpdate struct {
	ID int64
	FindingValues
	State         State
	NewScanID     int64
	ClearResolved bool
	ReplaceCVEs   bool
}

// Changes is what a scan writes to the findings (ADR 0020 decisions 11
// and 12). Touch lists the found rows that need only last_seen_scan_id;
// Resolve lists the open rows not found; New counts, per project and band,
// the findings that became New in this scan. New is never nil.
type Changes struct {
	Insert  []NewFinding
	Update  []FindingUpdate
	Touch   []int64
	Resolve []int64
	New     map[int64]map[Severity]int
}

// Briefing is one kept Zero Wire item (ADR 0018 decisions 6 and 7):
// CVEs holds its CVE ids, upper case, distinct, at most 100.
type Briefing struct {
	Slug       string
	Title      string
	ReviewedAt time.Time
	CVEs       []string
}

// FeedResult is a successful Zero Wire fetch: its briefings and the
// counts of the Zero Wire log line (ADR 0018 decision 12).
type FeedResult struct {
	Briefings []Briefing
	Kept      int
	Dropped   int
	Pairs     int
}

// ScanRow is one cve_scans row (ADR 0020 decision 15). The counts are nil
// (NULL) on a failed row and set on an ok one.
type ScanRow struct {
	ID            int64
	JobID         int64
	StartedAt     time.Time
	FinishedAt    time.Time
	Outcome       string
	Projects      *int
	Packages      *int
	Advisories    *int
	NewCount      *int
	ResolvedCount *int
}

// The outcomes of a cve_scans row.
const (
	OutcomeOK     = "ok"
	OutcomeFailed = "failed"
)

// ScanStatus is what the list answer says of past scans (ADR 0020
// decision 16): LastAt is the latest ok scan's finished_at; FailedAt is
// the newest scan row's finished_at when that row failed.
type ScanStatus struct {
	LastAt   *time.Time
	FailedAt *time.Time
}

// The list filter states (ADR 0020 decision 16).
const (
	FilterOpen    = "open"
	FilterNew     = "new"
	FilterIgnored = "ignored"
)

// ListFilter selects a page of findings (ADR 0020 decision 16). State is
// FilterOpen, FilterNew or FilterIgnored; ProjectID 0 means every project;
// ZeroWire keeps only findings in Zero Wire.
type ListFilter struct {
	State     string
	ProjectID int64
	ZeroWire  bool
	Offset    int
}

// ListPageSize is the most findings of one list page.
const ListPageSize = 200

// ListPage is one page of findings and the counts beside it (ADR 0020
// decision 16, ADR 0018 decision 10). Stack and Tiles are set only for
// Offset 0.
type ListPage struct {
	Findings          []FindingView
	Total             int
	Stack             *StackSummary
	Tiles             map[Severity]StateCounts
	Counts            StateCounts
	ZeroWireMatch     int
	ZeroWireFetchedAt *time.Time
}

// ScanInfo is the scan part of the list answer (ADR 0020 decision 16) and
// of the dashboard (ADR 0031 decision 7).
type ScanInfo struct {
	LastAt   *time.Time
	FailedAt *time.Time
	NextAt   time.Time
	Active   bool
}

// ListResult is the Service's list answer: a page and the scan status.
type ListResult struct {
	ListPage
	Scan ScanInfo
}

// StateCounts counts findings by tab (ADR 0020 decision 16).
type StateCounts struct {
	Open    int
	New     int
	Ignored int
}

// StackSummary is the stack part of the list answer (ADR 0020 decision
// 16): projects and distinct package versions queried, and at most 50 of
// the entries not scanned.
type StackSummary struct {
	Projects        int
	Packages        int
	NotScannedTotal int
	NotScanned      []NotScanned
}

// The reasons of a NotScanned entry.
const (
	ReasonOther          = "other"
	ReasonUnknownVersion = "unknown_version"
)

// NotScanned is one stack entry a scan does not query (ADR 0020 decision
// 3): Reason is ReasonOther or ReasonUnknownVersion.
type NotScanned struct {
	ProjectID int64
	Project   string
	Ecosystem stacks.Ecosystem
	Name      string
	Reason    string
}

// FindingView is a finding as the screen shows it (ADR 0020 decision 16):
// New is computed at read time; ZeroWire is nil when off or not matched.
type FindingView struct {
	StoredFinding
	Project      string
	FirstSeenAt  time.Time
	New          bool
	IgnoredAt    *time.Time
	IgnoredBy    string
	IgnoreReason string
	ZeroWire     *ZeroWireMark
}

// ZeroWireMark is the briefing a finding's chip shows (ADR 0018 decision
// 9).
type ZeroWireMark struct {
	Slug       string
	Title      string
	ReviewedAt time.Time
}

// ProjectCount is a project's open and New findings (ADR 0020 decision
// 16).
type ProjectCount struct {
	ProjectID int64
	Open      int
	New       int
}

// CleanSummary returns s with characters of the categories Cc, Cf, Zl and
// Zp removed and, when longer than maxBytes, cut to at most maxBytes at
// a rune boundary and ended with "…" (ADR 0020 decision 6, ADR 0018
// decision 6). An invalid UTF-8 byte becomes U+FFFD, so the result is
// valid UTF-8. The result is at most maxBytes + 3 bytes (the "…").
func CleanSummary(s string, maxBytes int) string {
	var b strings.Builder
	b.Grow(min(len(s), max(maxBytes, 0)+len("…")))
	for _, r := range s {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxBytes {
			b.WriteString("…")
			return b.String()
		}
		b.WriteRune(r)
	}
	return b.String()
}
