# 18. Enrich OSV findings with Cloudflare Zero Wire briefings

Date: 2026-12-10

## Status

Accepted

Amends [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §11 (a second, read-only source beside OSV that marks findings and never makes them). Builds on [0004](0004-settle-open-points-in-adrs-0001-0003.md) §5 without changing it (finding states and the new-findings notification). Applies [0005](0005-set-conventions-for-the-sqlite-store.md) §1 and §2 to the new tables and their writes, and [0006](0006-set-conventions-for-the-job-scheduler.md) §4, §7 and §8 to the scan job that fetches the feed.

## Context

[UC-16 #33](https://github.com/daniel-vuky/ops-copilot/issues/33) scans declared stacks with OSV (0001 §11). OSV says which advisories affect a package version; it does not say which of them are being exploited or which a security team thinks should be patched first. Daniel wants that signal on the CVE screen, from Cloudflare's [Zero Wire](https://radar.cloudflare.com/zero-wire) briefings.

What the source looked like when this was written (December 2026):

- Zero Wire is a set of briefings written by Cloudforce One. Each covers one flaw or one release (sometimes several CVEs), with its risk (exploited or not, on CISA KEV or not), recommended actions, sources and product tags (`IIS`, `PHP`, `RCE`, …).
- It is published as an RSS 2.0 feed at `https://radar.cloudflare.com/zero-wire/feed`, answering `200` with `Content-Type: application/rss+xml; charset=utf-8` and no token: about 160 KB, 16 items going back five months, UTF-8, no DOCTYPE. Each `item` has `title`, `link` (`https://radar.cloudflare.com/zero-wire/<slug>`), `guid` (`<slug>@<date>`, so it changes when a briefing is reviewed again), `pubDate` (the last review, RFC 1123), `dc:creator`, `description`, `content:encoded` (HTML in CDATA) and one `category` per tag.
- CVE ids have no element of their own and no title holds one. They appear in the text of `content:encoded`, and in some descriptions, for 14 of the 16 items; one item names only GHSA ids and one names none. That text also cites related CVEs that are the subject of another briefing: three CVEs in the copy read are named by two briefings each.
- `robots.txt` does not disallow `/zero-wire`, which is not a licence. Cloudflare publishes Radar API data under CC BY-NC 4.0; the feed's own terms are not stated, and Cloudflare's website terms were not checked.
- Most briefings cover software outside OSV's four ecosystems (IIS, F5, the PHP and Ruby runtimes, nginx, Linux); a few cover npm or Packagist packages.

0001's Context says the tool "must not depend on Cloudflare". That still holds: Zero Wire can be turned off, and no failure of it changes a scan's result.

Open points: what Zero Wire may change, where and when it is fetched, how a hostile or broken feed is bounded, how a finding is matched, what is stored, and what the screen shows.

### Option A: Enrich OSV findings by CVE id (chosen)

- Pro: exact matches only (a finding's CVE ids against the ids a briefing names); OSV stays the only scanner, so finding states, severity and notifications are untouched.
- Pro: one small feed fetched once per scan; nothing new to configure but an off switch.
- Con: few findings will match, since most briefings are about software OSV does not cover.

### Option B: Also match briefing tags against "Other" stack entries

- Rejected: tags and entry names are free text (`IIS` against `iis 10`, `PHP` against `php`), so matches would be guesses, and a guessed match that notifies is noise.

### Option C: Read the briefing pages for their CVE lists

- Rejected: scraping HTML is brittle and costs one request per briefing per scan; the feed gives enough to match.

Daniel chose option A and approved the decisions below, including the licence note under Consequences.

## Decision

1. **Enrichment only (amends 0001 §11).** OSV stays the only source of findings. Zero Wire never creates, resolves, reopens or ignores a finding, never changes its severity (0001 §8), its first-seen date or its New mark (0004 §5), and nothing from it goes into the new-findings notification (0004 §5), a report or the investigator. Putting it anywhere else needs a new ADR.
2. **Owner.** The CVE domain of UC-16 owns a port that returns the current briefings (slug, title, review time and the CVE ids each names); an adapter `adapters/zerowire` under that domain holds the HTTP call and the XML parsing. The domain never sees HTTP or XML.
3. **Switch.** `ZERO_WIRE_ENABLED`, `true` or `false`, default `true`; any other value fails start. The feed URL is a constant in the adapter and is not configurable. When off: no call is made; the list query does no Zero Wire join, so every finding's `zero_wire` is `null`; the Zero Wire filter parameter is ignored, the match count is `0` and `fetched_at` is `null`; the screen shows no chip and no filter; stored rows are kept. The read-only configuration view ([UC-17 #34](https://github.com/daniel-vuky/ops-copilot/issues/34)) shows whether it is on and the last successful fetch.
4. **When.** Each scan job, daily or "Scan now", fetches the feed once before its OSV queries, outside any write transaction (0001 §3, 0005 §2). A failed fetch (decisions 5 and 6) does not fail, retry or delay the scan and never becomes the job's error (0006 §7): the scan goes on with OSV and the stored briefings stay as they were. A retried scan attempt (0006 §4) fetches again. Nothing else fetches the feed.
5. **The call.** `GET` of the constant URL with the adapter's own `http.Client`, under the scan job's context, so the job's time limit (0006 §4) and shutdown (0006 §8) cancel it:
   - 10 s for the whole call, body included;
   - the proxy comes from the environment (Go's default);
   - redirects are not followed: any status other than `200` is a failure;
   - the media type of `Content-Type` must be `application/rss+xml`, `application/xml` or `text/xml`;
   - a declared `Content-Length` over 4 MiB is a failure before reading; the body, after any transfer decompression, is read through a 4 MiB cap, and a longer body is a failure;
   - default TLS verification, never `InsecureSkipVerify`;
   - `User-Agent: ops-copilot/<version>`; no cookies and no credentials are sent.
6. **Parsing.** One pass of `encoding/xml` tokens (`Strict`, no `CharsetReader`, so only UTF-8; no entity map; Go never fetches external entities), not `Skip` or `DecodeElement`:
   - a DOCTYPE or other directive, an element nested deeper than 16 levels, more than 500 `item`s, more than 5,000 kept (CVE id, slug) pairs, or any error before the end of `rss` is a failure, and a failure keeps nothing from the feed;
   - the root is `rss` with one `channel`; elements are matched by namespace and local name: `item`, `link`, `title`, `pubDate` and `description` in no namespace, `encoded` in `http://purl.org/rss/1.0/modules/content/` (so `atom:link` is never a link); in an item the first occurrence of each wins and its text is trimmed of surrounding white space;
   - CVE ids are taken from the text of `title`, `description` and `content:encoded`, in that order: `CVE-[0-9]{4}-[0-9]{4,7}`, case-insensitive, only when the characters on both sides are not ASCII letters or digits, stored upper case; the first 100 distinct ids in reading order are kept per item; that text is never stored;
   - an item is kept only if its `link` is exactly `https://radar.cloudflare.com/zero-wire/` followed by a slug matching `[a-z0-9][a-z0-9-]{0,127}`, its `pubDate` parses as RFC 1123 with the zone `GMT`, `UTC` or a numeric offset (any other zone drops the item; the instant is kept in UTC), its cleaned title is not empty, and it names at least one CVE id; any other item is dropped;
   - the title must be valid UTF-8; characters of the Unicode categories Cc, Cf, Zl and Zp are removed (as 0016 does for `Other` entries) and, when longer than 300 bytes, it is cut to 300 bytes at a rune boundary and ends with `…`;
   - two items with the same slug keep the one with the later `pubDate`;
   - a feed that parses but keeps no item is a failure (`no_items`), so a format change upstream never empties the stored set.
7. **Tables** (next migration number, `STRICT`, ms times per 0005 §1):
   - `zero_wire_briefings`: `slug` (primary key), `title`, `reviewed_at` (the `pubDate` instant), `fetched_at`;
   - `zero_wire_cves`: `cve_id`, `slug` (references `zero_wire_briefings` with `ON DELETE CASCADE`), primary key (`cve_id`, `slug`), `WITHOUT ROWID`, and an index on `slug`;
   - `finding_cves` (written by UC-16): `finding_id` (references the findings table with `ON DELETE CASCADE`), `cve_id`, primary key (`finding_id`, `cve_id`), `WITHOUT ROWID`. It holds the finding's advisory id when that id is CVE-shaped, then the CVE-shaped ids among its OSV `aliases` in OSV's order, upper case, keeping the first 20. An id is CVE-shaped when the whole id matches the pattern of decision 6. Only CVE-shaped ids are upper-cased; the advisory id on the finding stays as OSV gives it. A scan that finds the finding replaces its rows in the scan's results `Write`.
8. **Writes.** A successful fetch replaces every row of `zero_wire_briefings` and `zero_wire_cves` in one `Write` of its own (0005 §2), after the scan's results `Write`, in multi-row `INSERT`s of at most 100 rows. So the stored set mirrors the feed: a briefing that leaves the feed loses its chip at the next scan. If that `Write` fails, the scan still succeeds; the failure is logged with outcome `store` and the old rows stay. An attempt whose results `Write` fails stores no briefings. The caps of decision 6 bound the tables, so they need no retention.
9. **Matching.** A finding is in Zero Wire when one of its `finding_cves` ids is in `zero_wire_cves`. The filter and the count use `EXISTS`; the chip shows the matching briefing with the latest `reviewed_at`, then the lowest slug, picked by a correlated subquery with `LIMIT 1`, so a CVE named by two briefings never duplicates a finding. The match is made at read time and never stored on the finding, so a newer feed changes chips without touching findings.
10. **API.** On UC-16's CVE list and single-finding answers (no new route, no new error code; times RFC 3339 in UTC as on every `/api` answer):
    - each finding has `zero_wire` (on the list answer and on the single-finding answer behind the finding's own page, both following the off switch): `null`, or `{ "slug", "title", "reviewed_on" }`, where `reviewed_on` is the UTC date of `reviewed_at` as `YYYY-MM-DD`, not shifted to the display time zone;
    - the answer has `zero_wire`: `{ "enabled": bool, "fetched_at": RFC 3339 or null }`, `fetched_at` being the `MAX(fetched_at)` of the stored briefings;
    - the list takes a Zero Wire filter that combines with the state and project filters, and the answer carries the number of findings that match within the current state and project filters.
11. **Screen** (builds on `design/ui/Cve.dc.html`):
    - next to the advisory id, a "Cloudflare Zero Wire" chip that links to `https://radar.cloudflare.com/zero-wire/` plus the slug, built by the SPA from that constant and a slug that matches decision 6 (no link otherwise), opening in a new tab with `rel="noopener noreferrer"`; its tooltip is "Cloudflare Zero Wire briefing: <title> · reviewed <date>", as text; the finding's own page (0001 §13) shows the same chip;
    - an "In Zero Wire" toggle with its count, beside the project filter, separate from the Open, New and Ignored tabs;
    - the header line, after the scan times, says "Zero Wire <time of the last successful fetch>", "Zero Wire not fetched yet" or "Zero Wire off";
    - nothing from the feed is rendered as HTML, and no image or other resource from it is loaded (CSP `default-src 'self'` is unchanged).
12. **Logging.** One info line per scan attempt that fetched, written at the first failure, after the briefings `Write`, or when the attempt ends without reaching it: the outcome (`ok`, or one of `network`, `status`, `content_type`, `too_large`, `parse`, `no_items`, `store`, or `not_stored` for a good fetch whose scan wrote no results), for `network` a `class` (`timeout`, `dns`, `tls`, `refused` or `other`; a cancelled job context is `other`), the kept and dropped item counts, the kept pair count and the duration of the fetch. Never a title, slug, CVE id, any feed text or the response body.
13. **Tests.** A synthetic fixture feed in `testdata`, with the real feed's structure and invented slugs, titles, text and ids (no Cloudflare text is committed), and an `httptest` server cover the status, redirect, media type, declared and actual size, depth, DOCTYPE, item-count, pair-count, link, date, title-cleaning, id-boundary and no-item cases; the matching query covers advisory ids, aliases, a CVE named by two briefings and the off switch. No test calls the real feed.

## Consequences

**Easier:**

- A member sees at a glance which OSV findings a security team has written up, with one click to the briefing, and can filter on them to patch those first.
- OSV scanning, finding states, severity and notifications stay exactly as 0001, 0004 and UC-16 set them; turning Zero Wire off removes only the chips, and a broken feed never changes a scan.
- The call goes to one fixed host with no redirects and fixed bounds, so the feed cannot be used to reach anything else or to exhaust memory.

**Harder:**

- Few findings will match: most briefings are about platform software outside npm, Packagist, Go and PyPI, which OSV does not scan (0001 §11). Matching those against "Other" entries was left out (Option B). Briefings that name only GHSA ids never match.
- A chip means "named in a briefing", not "the subject of a briefing": a briefing that cites a related CVE also marks findings for that CVE.
- Briefings that leave the feed lose their chip, even if the flaw is still exploited.
- The feed's shape is not a published contract. If Cloudflare changes it, fetches fail (logged, chips kept from the last good fetch) until the adapter follows.
- The licence is not settled. Radar's API data is CC BY-NC 4.0, which may not cover use on the company's server; the feed's own terms and Cloudflare's website terms were not checked. Only slug, title, review time and CVE ids are stored, and each chip credits Cloudflare and links back to the briefing. Daniel accepts this for the POC; before running on the company's server he checks the terms, or sets `ZERO_WIRE_ENABLED=false`, which stops all calls.
- UC-16 writes `finding_cves`, which it would not need otherwise. #33 gains acceptance criteria for this ADR, including the Zero Wire row of the configuration view of #34, so it now depends on #34.
- Each scan makes one more outbound call, to Cloudflare, revealing that the server reads the feed.
