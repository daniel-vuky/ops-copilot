// Package retention is the daily job of ADR 0032 that deletes old data: the
// platform.retention job kind, its schedule, the batch loop, the order of
// the rules and the log line.
//
// It imports the standard library, internal/platform/clock,
// internal/platform/jobs and internal/platform/store only, no domain and no
// adapter (ADR 0032 §1). What a rule deletes is known to the domain that
// owns the rows; cmd/ops-copilot builds the list of rules.
package retention
