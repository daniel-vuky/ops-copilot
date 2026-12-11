package cve

import "time"

// The outcomes of the scan line (ADR 0020 decision 17). store covers
// reading the inputs, the results Write and a Queue error; a cancelled or
// timed-out attempt logs the outcome of the step it was in.
const (
	outcomeOK         = "ok"
	outcomeDoneBefore = "done_before"
	outcomeOSV        = "osv"
	outcomeTooMany    = "too_many"
	outcomeStore      = "store"
)

// The Zero Wire outcomes the scan sets itself (ADR 0018 decision 12); the
// fetch's failures come from FeedError.
const (
	zwOK        = "ok"
	zwStore     = "store"
	zwNotStored = "not_stored"
	// zwNetwork and zwOther class an error that is not a *FeedError, which
	// a Briefings port never returns.
	zwNetwork = "network"
	zwOther   = "other"
)

// scanLog is the scan line of one attempt (ADR 0020 decision 17): counts
// only, never a package name, version, advisory id, summary, project name,
// reason text or email.
type scanLog struct {
	outcome    string
	projects   int
	queries    int
	advisories int
	findings   int
	newCount   int
	resolved   int
	notified   int
}

// logScan writes l with the attempt's duration d.
func (s *Service) logScan(l scanLog, d time.Duration) {
	s.log.Info("cve scan attempt",
		"outcome", l.outcome,
		"projects", l.projects,
		"queries", l.queries,
		"advisories", l.advisories,
		"findings", l.findings,
		"new", l.newCount,
		"resolved", l.resolved,
		"notified", l.notified,
		"duration_ms", d.Milliseconds())
}

// zwLog is the Zero Wire line of one attempt that fetched (ADR 0018
// decision 12): the outcome, the class for network, the kept and dropped
// item counts, the kept pair count and the fetch's duration; never a
// title, slug, CVE id or any feed text.
type zwLog struct {
	outcome string
	class   string
	kept    int
	dropped int
	pairs   int
	dur     time.Duration
}

// logZeroWire writes z.
func (s *Service) logZeroWire(z zwLog) {
	args := []any{"outcome", z.outcome}
	if z.outcome == zwNetwork {
		args = append(args, "class", z.class)
	}
	args = append(args, "kept", z.kept, "dropped", z.dropped, "pairs", z.pairs, "duration_ms", z.dur.Milliseconds())
	s.log.Info("zero wire fetch", args...)
}
