package cve

import "errors"

// Errors of a scan attempt (ADR 0020 decision 4). The scan handler wraps
// each with jobs.Permanent; its log outcome is too_many, or osv for
// ErrAnswerTooLarge. Their text never holds a package name, a version or
// an id.
var (
	// ErrTooManyPackages reports a scan past MaxQueries distinct queries.
	ErrTooManyPackages = errors.New("too many packages")
	// ErrTooManyAdvisories reports a scan past MaxAdvisories distinct
	// advisories, MaxPairs (query, advisory) pairs or MaxFixedEvents
	// fixed events.
	ErrTooManyAdvisories = errors.New("too many advisories")
	// ErrTooManyFindings reports a scan past MaxFindings findings.
	ErrTooManyFindings = errors.New("too many findings")
	// ErrAnswerTooLarge reports an OSV answer whose declared or read body
	// passed its cap (ADR 0020 decision 5). The OSV adapter returns it
	// wrapped.
	ErrAnswerTooLarge = errors.New("osv: answer too large")
)

// Errors of the Service. The HTTP adapter maps them to the codes of ADR
// 0020 decision 16.
var (
	// ErrScanActive reports a "Scan now" while a scan is queued or
	// running (409 duplicate; ADR 0020 decision 2).
	ErrScanActive = errors.New("cve: a scan is already queued or running")
	// ErrNotFound reports an unknown finding or project (404 not_found).
	ErrNotFound = errors.New("cve: not found")
	// ErrBadReason reports an ignore reason that breaks ADR 0020 decision
	// 12 (400 bad_request).
	ErrBadReason = errors.New("cve: invalid ignore reason")
)

// FeedError is the only error a Briefings port returns (ADR 0018 decision
// 12). Outcome is one of network, status, content_type, too_large, parse
// or no_items; Class is set for network only (timeout, dns, tls, refused
// or other). Kept, Dropped and Pairs are the counts reached before the
// failure, for the Zero Wire log line. Its text never holds feed text.
type FeedError struct {
	Outcome string
	Class   string
	Kept    int
	Dropped int
	Pairs   int
}

// Error returns "zero wire: " and the outcome.
func (e *FeedError) Error() string { return "zero wire: " + e.Outcome }
