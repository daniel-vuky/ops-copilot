// Package monitoring holds the alert-source side of ADR 0001 §7 and §10:
// the webhook URLs that New Relic and Azure Monitor authenticate with (ADR
// 0002 §14, ADR 0012 §5–§8), the port to the repository that keeps their
// tokens, and the Alert that a source's Parser reads from a payload (ADR
// 0015 §1, §4–§6).
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1), namely internal/auth,
// internal/investigations and internal/platform/{clock,store}. SQLite,
// HTTP and the payload formats live in internal/monitoring/adapters.
package monitoring
