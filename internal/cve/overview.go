package cve

import "time"

// OverviewFindings is how many of the findings that became New last
// Overview.Findings holds (ADR 0031 decision 9): a build constant, not a
// variable.
const OverviewFindings = 20

// NewCounts counts the New findings (ADR 0020 decision 12) per band.
type NewCounts struct {
	Critical int64
	High     int64
	Medium   int64
	Low      int64
}

// RecentFinding is a finding as the dashboard's recent activity shows it
// (ADR 0031 decision 9).
type RecentFinding struct {
	ID int64
	// At is the finished_at of the scan the finding last became New in, so
	// every finding of one scan shares it.
	At         time.Time
	Severity   Severity
	AdvisoryID string
	Package    string
	Installed  string
	// Fixed is nil when no fix is known.
	Fixed     *string
	Source    string
	ProjectID int64
	// Project is the project's name.
	Project string
	// State is the finding's state now; New is computed at read time.
	State State
	New   bool
}

// Overview is what the dashboard shows of the findings and the scans (ADR
// 0031 decisions 7 and 9).
type Overview struct {
	New NewCounts
	// Scan is the same as in ListResult.
	Scan ScanInfo
	// Findings are the findings that became New last, whatever their state
	// is now: the latest scan first, then the most severe, then by id; at
	// most OverviewFindings; never nil.
	Findings []RecentFinding
}
