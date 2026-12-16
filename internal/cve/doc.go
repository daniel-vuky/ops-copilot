// Package cve is the CVE domain of UC-16 (ADR 0001 §8 and §11 as settled
// by ADR 0004 §5, ADR 0018 and ADR 0020): scans of the declared stacks
// against OSV, grouping and identity of findings, their states and the New
// mark, severity bands, the fixed-version pick, the new-findings
// notification text, and the parts of the Zero Wire enrichment that are
// neither HTTP nor XML (ADR 0020 decision 1, ADR 0018 decision 2).
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1), namely internal/stacks,
// internal/notify, internal/platform/clock, internal/platform/jobs and
// internal/platform/store, and never net/http or encoding/xml (ADR 0020
// decision 1; internal/archtest enforces it). OSV lives in
// internal/cve/adapters/osv, CVSS scoring in internal/cve/adapters/cvss
// (the only importer of go-cvss), the Zero Wire feed in
// internal/cve/adapters/zerowire, SQLite in
// internal/cve/adapters/sqlite and HTTP in internal/cve/adapters/httpapi.
//
// The rules in this package are pure: Reconcile, BuildCandidates and
// NotificationFor read no clock and make no call; times are applied by
// the Repository from the scan's time.
package cve
