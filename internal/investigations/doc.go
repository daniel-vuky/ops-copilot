// Package investigations holds the investigation record of ADR 0001 §10 as
// settled by ADR 0015 §2–§3 and §9: one investigation per deduplicated
// alert incident, its alert events, the bound on stored payloads, and the
// port to the repository that keeps them. Ingest, which decides when an
// investigation is opened or an event attached, lives in
// internal/monitoring (ADR 0015 §1).
//
// It is a domain package: it imports the standard library only (ADR 0001
// §1). SQLite lives in internal/investigations/adapters.
package investigations
