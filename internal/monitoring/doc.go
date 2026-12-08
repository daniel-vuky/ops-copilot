// Package monitoring holds the alert-source side of ADR 0001 §7 and §10:
// the webhook URLs that New Relic and Azure Monitor authenticate with (ADR
// 0002 §14, ADR 0012 §5–§8), the port to the repository that keeps their
// tokens, the Alert that a source's Parser reads from a payload (ADR
// 0015 §1, §4–§6), and Service.Ingest, which filters an alert payload and
// opens, attaches to or drops an investigation in one write (ADR 0015
// §7–§10).
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1), namely internal/auth,
// internal/investigations, internal/projects, internal/secretfilter and
// internal/platform/{clock,store}. SQLite, HTTP and the payload formats
// live in internal/monitoring/adapters.
package monitoring
