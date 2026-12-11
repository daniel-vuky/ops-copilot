// Package zerowire reads Cloudflare's Zero Wire feed for the CVE domain
// (ADR 0018 decisions 2, 5 and 6; ADR 0020 decision 1). Its Feed
// implements cve.Briefings over one constant URL, FeedURL, which is never
// configurable.
//
// The call (ADR 0018 decision 5) is one GET under the caller's context
// and a 10 s timeout covering the body, with the adapter's own
// http.Client: a clone of Go's default transport (proxy from the
// environment, default TLS verification), no cookie jar, no redirect
// followed. It sends the User-Agent given to New and nothing else of
// note: no cookie, no credential. The answer must be 200 with media type
// application/rss+xml, application/xml or text/xml; a declared
// Content-Length over 4 MiB fails before reading, and the body, after any
// transfer decompression, is read through a 4 MiB cap, the rest after the
// end of rss read and discarded within it.
//
// Parsing (ADR 0018 decision 6, parse.go) is one pass of encoding/xml
// tokens with Strict set, no CharsetReader (UTF-8 only) and no entity
// map, never Skip or DecodeElement. A directive (DOCTYPE included), an
// element deeper than 16 levels, more than 500 items, more than 5,000
// kept (CVE id, slug) pairs, a title that is not valid UTF-8, a root that
// is not rss with exactly one channel, or any error before the end of rss
// fails the whole feed and keeps nothing. Items are matched by namespace
// and local name (title, link, pubDate and description in no namespace,
// encoded in the RSS content module's), so atom:link is never a link; in
// an item the first occurrence of each wins and its text (every
// descendant's character data) is trimmed. An item is kept only with an
// exact briefing link and slug, a pubDate in RFC 1123 with zone GMT, UTC
// or a numeric offset (kept in UTC), a non-empty cleaned title (cut to
// 300 bytes by cve.CleanSummary) and at least one CVE id, of which the
// first 100 distinct in the order title, description, encoded are kept.
// Of two items with one slug the later pubDate is kept, the first on a
// tie. A feed that keeps no item fails with no_items.
//
// Every failure is a *cve.FeedError whose outcome and class follow ADR
// 0018 decision 12 and whose text is "zero wire: <outcome>": never a URL,
// feed text or a body. Nothing is logged here; the scan handler logs the
// outcome and counts.
package zerowire
