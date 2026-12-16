// Package osv queries OSV for the CVE domain (ADR 0020 decisions 5 and 6).
// Its Client implements cve.Advisories over two JSON endpoints of the
// constant base https://api.osv.dev, which is never configurable:
//
//   - POST /v1/querybatch with at most 500 queries per request, the
//     answer holding exactly one result per query; queries that answered
//     a next_page_token are sent again, with it, in page-only batches, at
//     most 10 pages per query. Ids failing cve.ValidID are dropped and
//     duplicates collapsed; passing cve.MaxPairs kept (query, id) pairs
//     fails at once with an error matching cve.ErrTooManyAdvisories.
//   - GET /v1/vulns/{id}, the id checked by cve.ValidID and passed
//     through url.PathEscape, at most 4 at once. A record whose id is not
//     the requested one fails; a withdrawn record is reported as not kept.
//
// The Client has its own http.Client: a clone of Go's default transport
// (proxy from the environment, default TLS verification), no cookie jar,
// no redirect followed. Every request carries the caller's context, a
// timeout covering the body (60 s for querybatch, 30 s for a vuln) and the
// User-Agent given to New. An answer must be 200 with media type
// application/json; a declared Content-Length over the cap fails before
// reading, and the body, after any transfer decompression, is read
// through the cap (32 MiB for querybatch, 8 MiB for a vuln) into narrow
// structs, the rest read and discarded within the cap. Both size failures
// match cve.ErrAnswerTooLarge. The caps bound the body, not its decoded
// form: an adversarial body can decode to roughly 25 times its size.
//
// A network error, 429 or 5xx is retried up to twice, after 1 s and then
// 3 s, under the caller's context; any other status, 404 included, fails
// at once. Error text is a fixed phrase and at most a status code
// ("osv: vuln: status 404", "osv: querybatch: timeout"): never a URL, a
// package name, an id or body text. Nothing is logged.
//
// What a record keeps (ADR 0020 decision 6) is in decode.go: its id, its
// summary cleaned by cve.CleanSummary to 300 bytes, its first 50 valid
// aliases, and per queried package at most 16 CVSS vectors of at most 256
// bytes (top-level first, then the matching affected entries') and the
// first 20 fixed events of 1 to 128 bytes of printable ASCII from the
// SEMVER and ECOSYSTEM ranges of the matching affected entries. An
// affected entry matches when its ecosystem equals the package's and its
// name equals the package's after stacks.Normalize on both sides.
package osv
