// Package investigations holds the investigation record of ADR 0001 §10 as
// settled by ADR 0015 §2–§3 and §9: one investigation per deduplicated
// alert incident, its alert events, the bound on stored payloads, and the
// port to the repository that keeps them. Ingest, which decides when an
// investigation is opened or an event attached, lives in
// internal/monitoring (ADR 0015 §1).
//
// It also holds the investigation runs of ADR 0024: their model, and the
// port to the repository that keeps runs and their steps (§5–§6); the
// RunService, which queues, reruns and stops runs and plays each attempt
// of the investigation.run job (§7–§12); the Investigator port its
// adapters implement (§2); the prompt builder, which puts the filtered
// alert in a nonce-delimited block (§12.2); and the report parser and
// filter, which turn the final or latest text into a stored report or
// partial finding (§13).
//
// DeliveryRepository is the port to the deliveries of a run's report: the
// send at the run's end and each resend (ADR 0030 §5–§6).
//
// For the Investigations screen it holds the read model and its read port,
// ScreenReader (ADR 0027 decision 1).
//
// It is a domain package (ADR 0001 §1): besides the standard library it
// may import only internal/investigator, internal/secretfilter,
// internal/notify, internal/platform/jobs, internal/platform/store and
// internal/platform/clock (ADR 0024 §1), never an adapter, an SDK or
// internal/platform/config. SQLite lives in internal/investigations/adapters.
package investigations
