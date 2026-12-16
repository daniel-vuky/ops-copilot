// Package cvss scores the CVSS vectors of OSV advisories for the CVE
// domain (ADR 0020 decision 7, clarifying ADR 0001 §8). Its Scorer
// implements cve.Scorer with github.com/pandatix/go-cvss, the only
// package allowed to import that module (ADR 0020 decision 1, enforced by
// internal/archtest).
//
// A vector starting CVSS:3.0/ or CVSS:3.1/ is parsed whole by go-cvss's
// v3.0 or v3.1 package and scored by its BaseScore. A vector starting
// CVSS:4.0/ keeps only its 11 base metrics (AV, AC, AT, PR, UI, VC, VI,
// VA, SC, SI, SA), which the specification puts first and in that order,
// and is scored by the v4.0 package, so threat and environmental metrics
// never lower or raise a finding's band.
//
// Vectors come from OSV and are untrusted. A vector over 256 bytes, any
// other prefix, a parse error, a score outside [0, 10] or a panic inside
// go-cvss (recovered) gives false; nothing is logged.
package cvss
