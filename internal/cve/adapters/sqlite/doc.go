// Package sqlite stores the scans, findings and Zero Wire briefings of
// internal/cve in SQLite, on the cve_scans, cve_findings, finding_cves,
// zero_wire_briefings and zero_wire_cves tables of migration 0012 (ADR
// 0020 decision 15, ADR 0018 decision 7), and reads the CVE screen's lists
// from them and from the stack tables (ADR 0020 decision 16), and the
// dashboard's counts and recent findings (ADR 0031 decisions 3, 7 and 9).
//
// Writes use the write transaction of the caller's Write (ADR 0005 §2)
// and fail with an error matching store.ErrNoWriteTx outside one; so do
// StoredFindings and LatestOK, which the scan and the ignore and reopen
// actions read inside their Write. Every other read runs in the caller's
// Write when ctx carries one, else on the reader pool, in one read
// transaction when it takes more than one statement.
//
// Every value is bound as a parameter; statement text is built only from
// constant fragments. Multi-row statements write at most 100 rows or ids
// (ADR 0020 decision 11, ADR 0018 decision 8); the one exception is the
// resolve of ADR 0020 decision 11.2, one statement by design.
//
// Times are stored as INTEGER Unix ms in UTC (ADR 0005 §1). updated_at
// changes whenever a column other than last_seen_scan_id does: a touch
// (ADR 0020 decision 11.2) leaves it.
//
// No error or log line quotes a package name, version, advisory id,
// summary, project name, reason, email, title, slug or CVE id (ADR 0020
// decision 17, ADR 0018 decision 12): errors name row ids at most.
package sqlite
