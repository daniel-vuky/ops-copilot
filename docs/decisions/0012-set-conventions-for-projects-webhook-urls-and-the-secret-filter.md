# 12. Set conventions for projects, webhook URLs and the secret filter

Date: 2026-12-01

## Status

Amended by [0013](0013-refine-the-secret-filter-rules-and-hook-path-redaction.md), [0015](0015-set-conventions-for-alert-ingest.md), [0021](0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md) and [0031](0031-set-conventions-for-the-dashboard-and-the-live-shell.md)

Clarifies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §7 and §10, [0002](0002-sign-in-with-google-and-an-embedded-oauth-server.md) §14, [0003](0003-investigate-through-a-locked-down-tool-surface.md) §5 and [0004](0004-settle-open-points-in-adrs-0001-0003.md) §2. Amends [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §6 (two optional members of the error envelope) and [0008](0008-set-conventions-for-documents.md) §3 (the meaning of `409 duplicate`). Applies [0006](0006-set-conventions-for-the-job-scheduler.md) §7, 0007 §1 and 0008 (error codes), and decides the `/hooks` bodies that [0009](0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md) §1 leaves to the route.

## Context

Milestone M2 starts with three tickets that the alert path builds on:

- projects ([UC-10 #27](https://github.com/daniel-vuky/ops-copilot/issues/27)): what an alert is matched against, who receives reports, and which repositories an investigation may read;
- the secret filter ([UC-11 #28](https://github.com/daniel-vuky/ops-copilot/issues/28)): what cleans alert payloads, tool results and reports;
- webhook URLs ([UC-12 #29](https://github.com/daniel-vuky/ops-copilot/issues/29)): how New Relic and Azure Monitor authenticate.

Later tickets depend on choices the ADRs leave open: alert ingest and matching ([UC-13 #30](https://github.com/daniel-vuky/ops-copilot/issues/30)), declared stacks ([UC-14 #31](https://github.com/daniel-vuky/ops-copilot/issues/31)), notifications ([UC-15 #32](https://github.com/daniel-vuky/ops-copilot/issues/32)), tool results ([UC-18 #35](https://github.com/daniel-vuky/ops-copilot/issues/35)), the company MCP proxy ([UC-20 #37](https://github.com/daniel-vuky/ops-copilot/issues/37)), reports ([UC-21 #38](https://github.com/daniel-vuky/ops-copilot/issues/38)) and retention ([SU-12 #43](https://github.com/daniel-vuky/ops-copilot/issues/43)). Open points:

1. how projects and their lists are stored, compared and edited, and which errors the API answers;
2. how webhook tokens are stored, checked and rotated, what an authenticated hook answers before ingest exists, and how the token is kept out of every log line;
3. how the secret filter decides what a secret is, how callers pass identifier fields, and how it fails.

### Option A: Settle each point in code

- Pro: no new document.
- Con: UC-13, UC-18 and UC-21 would build on matching rules, token handling and filter semantics that no ADR records.

### Option B: One ADR for the three foundations (chosen)

- Pro: the later alert, investigator and notification tickets read one place.
- Con: one more ADR.

### Secret filter: a third-party scanner, or our own (chosen)

A scanner library (gitleaks and similar) brings a large dependency with its own rule format and update cadence. 0003 §5 names a small, fixed set of kinds, so the filter is our own code. Its rules stay within 0003 §5: keys named like "key" are matched, and 40-character hexadecimal strings are exempt only in tool output.

Daniel approved the decisions below.

## Decision

### Projects

1. **Storage** (migration `0006_projects.sql`, STRICT, ms times):
   - `projects`: `id` (AUTOINCREMENT), `name`, `builtin` (1 only for "Unassigned"), `created_at`, `updated_at`. "Unassigned" is inserted by the migration with id 1 and `created_at = updated_at = 0` (a fixed literal: 0005 §1 forbids time defaults, and the row predates any clock); readers treat 0 on this built-in row as "no time", and no screen shows it. Names are unique ignoring ASCII case.
   - `project_newrelic_apps (project_id, name)` and `project_resource_groups (project_id, name)`: each name unique across all projects, ignoring ASCII case only (SQLite `NOCASE`, no Unicode folding) (0004 §2). UC-13 matches the same way: exact after trimming, ASCII-case-insensitive.
   - `project_repositories (project_id, repo)` (exact, unique per project) and `project_recipients (project_id, email)` (stored normalised by `NormalizeEmail`, unique per project).
   - Children cascade on delete; projects have no delete route yet. List counts come from grouped subqueries.
2. **Rules.** Values are trimmed, and duplicates within one list are collapsed with the same fold as that list's index (ASCII case for New Relic apps and resource groups, exact for repositories, `NormalizeEmail` for recipients).
   - Project name: 1–100 characters, no control, format, line-separator or paragraph-separator characters (Unicode Cc, Cf, Zl, Zp), not "Unassigned" (any case) for another project.
   - New Relic app name: 1–255 characters, no Cc, Cf, Zl or Zp characters; at most 50 per project.
   - Azure resource group: 1–90 characters of Unicode letters and digits, `_`, `-`, `.`, `(`, `)`, not ending in `.`; at most 50 per project.
   - Repository: two or more `/`-separated segments of `[A-Za-z0-9._-]`, no `.` or `..` segment, at most 255 bytes; at most 50 per project.
   - Recipient: an email that `NormalizeEmail` accepts and that the mail-recipient check admits (decision 3); at most 50 per project.
3. **Mail-recipient check (applies 0007 §1).** A new `Allowlist.ReceivesMail(email) bool`: an email in `ALLOWED_EMAILS`, or whose domain is in `ALLOWED_DOMAINS`. It never admits a credential, and the credential check never admits a recipient. UC-15 re-checks at send time.
4. **API** (behind the `/api` guard; JSON bodies at most 64 KiB, a larger one answering `413 too_large`, with unknown fields refused; errors from 0007 §6 and 0008, no new codes):
   - `GET /api/projects`: all projects, "Unassigned" first then by name, with their lists' counts.
   - `GET /api/projects/{id}`: one project with all lists (members see repositories and recipients read-only). An unknown or non-numeric id → `404 not_found`, on every route of this decision.
   - `POST /api/projects` (member): name, New Relic apps, resource groups → `201`.
   - `PUT /api/projects/{id}` (member): replaces name, New Relic apps and resource groups; any change to "Unassigned" → `400 bad_request`.
   - `PUT /api/projects/{id}/repositories` and `PUT /api/projects/{id}/recipients` (admin; a member → `403 forbidden`) replace that list; repositories on "Unassigned" → `400 bad_request`.
   - A name another project owns → `409 duplicate` naming the entry and the project; an invalid entry or a refused recipient → `400 bad_request` naming the entry.
   - **Error envelope (amends 0007 §6).** A `400` or `409` from these routes carries, beside `code` and `message`, two optional string members inside `error`: `field`, the section the refusal concerns (`name`, `newrelic_apps`, `resource_groups`, `repositories` or `recipients`), and `entry`, the refused entry, cut to at most 256 bytes at a character boundary. `field` is set on every `409` and on every `400` about an entry or a missing member; `entry` is absent when the value is empty or the refusal concerns the whole list. A client that knows only 0007 §6 ignores them; the SPA shows the message next to that field. Other routes add them only through a later ADR.
   - Each write replaces a whole section in one `Write`; concurrent editors: the last write wins.

### Webhook URLs

5. **Storage** (migration `0007_webhooks.sql`): `webhook_tokens`: `id`, `source` (`newrelic` or `azure`), `token_hash` (SHA-256, unique), `last4`, `created_at`, `created_by`, `replaced_at`, `last_used_at`. A partial unique index allows one row per source without `replaced_at`; a partial index on `replaced_at` (where set) serves retention. Rotation sets `replaced_at` on the current row and inserts the new one in one `Write`; replaced rows stay for retention (0004 §7, SU-12).
6. **Token and URL.** 32 random bytes, base64url without padding (43 characters, `auth.NewToken`); `last4` is its last 4 characters. The URL is `PUBLIC_URL + "/hooks/" + source + "/" + token`, returned only by the create/rotate call.
7. **Hook routes and the check.**
   - `POST /hooks/newrelic/{token}` and `POST /hooks/azure/{token}`. The current hash of each source is held in memory (loaded at start), so an anonymous request never reads the database. A rotation holds a per-source lock over its write transaction and the swap of the in-memory hash, so two rotations at once cannot leave a replaced hash in memory. A source without a token is compared against a fixed dummy hash, so timing does not show whether a token is set. The presented token is hashed and compared in constant time with the hash of the path's source only; a token of the other source fails.
   - A source without a token, an unknown, replaced or malformed token, another method or another path answers the same `404` with the same body, with `Connection: close` and without reading the body.
   - **Body hand-off (applies 0009 §1 to `/hooks`):** the token is checked before any body byte is read. Until UC-13 adds ingest (a `MaxBytesReader` of 262,144 bytes with a read deadline of `30 s + n / 128 KiB/s` as in 0009 §2; UC-13's ADR may change these), an authenticated request answers `503` with `Retry-After: 60` and `Connection: close`, so a source retries instead of losing the alert, and stamps `last_used_at` (the last authenticated request, shown as "last" in Settings) at most once a minute per source (`store.LastUsed`).
8. **API** (admin only; `403 forbidden` for members): `GET /api/webhooks` → each source with `state` (`set` or `not_set`), `path_hint` (`/hooks/azure/•••••02fe`) and `last_accepted_at`; `POST /api/webhooks/{source}` with the `last4` the admin saw (empty when not set) creates or rotates → `{ "url": … }` once; a stale `last4` → `409 duplicate` ("already rotated"), so a double click never kills the URL just shown; an unknown source → `404 not_found`. From here on, `409 duplicate` covers any write that conflicts with the current state, as the identical file of 0008 §3 does (amends 0008 §3).
9. **Redaction everywhere.** The process logger (`logging.New`) gets a `ReplaceAttr`, composed with the existing UTC time rewrite, that turns `KindString` and `KindAny` values (errors, URLs and other values) into text, leaves numbers, booleans, durations and times as they are, and replaces, after decoding percent-escapes and case-insensitively, everything after a `hooks` path segment, up to whitespace, `?`, `#` or a quote, with `[redacted]`. This also covers `slog` used by `http.Server.ErrorLog`. The access log writes `/hooks/<source>/[redacted]` only when the request matched one of the two hook routes (taken from the route pattern), and keeps `/hooks/[redacted]` otherwise; the redactor leaves these two already-redacted forms as they are only when, in the decoded text, they are followed by the end of the value, whitespace, `?`, `#` or a quote, and leaves `{token}` only in the exact route patterns `POST /hooks/<source>/{token}`. Percent-escapes are decoded only to find a match, repeatedly up to a fixed bound; a value with no match, or that does not decode, is logged unchanged. The `/hooks/` fallback of the router answers the same 404 as the hook routes, with `Connection: close`. A test drives the real stack and asserts no token appears in captured logs, for these paths and malformed ones.

### Secret filter

10. **Package and API.** `internal/secretfilter`, pure Go, no logger, no I/O. `Text(s string, o Options) (string, error)` for free text; `JSON(raw []byte, o Options) ([]byte, error)` for structured data. `Options{ToolOutput bool; Identifiers []string}`.
    - JSON is rewritten in one streaming pass (`json.Decoder.Token` with `UseNumber`), keeping key order and number text, without HTML escaping. Object keys are filtered as free text too (known formats and the entropy rule, not the key-name rule). A value under a secret-named key (decision 11) is replaced whole when it is a string, object or array; numbers and booleans stay. Other strings are filtered as free text.
    - `Identifiers` applies only to `JSON` and only when `ToolOutput` is set. It lists a tool's identifier fields (e.g. `traceId`, `entity.guid`, `commitSha`), matched case-sensitively as a suffix of the value's dotted key path, aligned to whole segments (`guid` does not match `tokenguid`); array elements add no segment (`results[].entity.guid` is `results.entity.guid`), and a literal dotted key matches the same path. The path is built from the keys as filtered (decision 11), so a key whose identifier segment a filter stage replaced no longer matches; this only masks more. Their values skip the entropy rule only. `ToolOutput` also exempts 40-character hexadecimal strings from the entropy rule (0003 §5, "in any tool's output"). Alert payloads and reports get neither exemption.
    - Two fixed-text errors, never with output: `ErrInput` for input over 4 MiB or invalid JSON (permanent: the same input fails again, so UC-13 answers `400` and the source does not retry), and `ErrInternal` for any other failure, including a recovered panic (UC-13 answers `5xx`). Callers bound what they read before filtering (a read bound of at most 4 MiB) and make any shorter cut afterwards: filter first, then cut, so a cut never splits a secret into pieces the rules no longer see. A tool that serves a part from a caller-chosen start (an offset or a page, 0003 §3, 0010 §7) filters a window whose edges the caller cannot move, or filters text wider than the part it serves and replaces any match that crosses the part's edge, so two reads around a secret cannot each pass half of it; UC-18's ADR decides the mechanism for texts over 4 MiB.
11. **Kinds and patterns** (replacement `[REDACTED:<kind>]`):
    - known formats: `aws_access_key` (`AKIA`/`ASIA` + 16); `github_token` (`ghp_`, `gho_`, `ghu_`, `ghs_`, `ghr_`, `github_pat_`); `gitlab_token` (`glpat-`, `gldt-`, `glrt-`, `glptt-`, `glcbt-`, `GR1348941`); `azure_key` (`AccountKey=`, `SharedAccessKey=`, SAS `sig=` values) and `azure_client_secret` (`xxx8Q~…` client secrets); `google_api_key` (`AIza` + 35); `google_token` (`ya29.`); `slack_token` (`xox[abprs]-`, `xapp-`); `slack_webhook` (hooks.slack.com/services URLs); `newrelic_key` (`NRAK-`, `NRII-`, ingest keys ending `NRAL`); `private_key` (from `-----BEGIN … PRIVATE KEY-----` to its END line, or to the end of the input when truncated); `jwt` (three base64url parts starting `eyJ`); `bearer` (the token after `Bearer `); `basic_auth` (the credentials after `Basic `);
    - `secret`: values of secret-named keys. A key is split into segments at camelCase, `_`, `-` and `.`; it is secret-named when a segment is one of `password`, `passwd`, `pwd`, `secret`, `token`, `credential`, `credentials`, `authorization`, `auth`, `cookie`, `session`, or when its last segment is `key` (`apiKey`, `x-api-key`, `subscription-key`, `AccountKey`, `signing_key`). The segments `author`, `authors` and `authored` never count. String values under names such as `tokenId` or `incidentKey` are therefore redacted. UC-13 stores no raw payload text: severity and state become its own enum values, matched app names and resource groups are stored in the project's own stored spelling, and the dedupe key is stored as the lower-case hex SHA-256 of the source name, a zero byte and the source's incident id (`SHA-256(source + "\x00" + id)`; 0001 §10 needs only equality); an incident id is shown, logged or put into a prompt only as it appears in the filtered payload, and the payload itself is stored only after filtering (0001 §5, 0003 §5). Applies to JSON keys and to free-text `key=value`, `key: value` and `"key": "value"` forms;
    - `connection_string`: the password of `scheme://user:password@host` URLs and the value of `Password=`/`Pwd=` in key-value connection strings;
    - `high_entropy`: candidates are runs of `[A-Za-z0-9+/=_~-]`; `.` always splits a run, so host names and dotted class names are scored label by label. A run containing `/` is one candidate only when it is standard base64 (`[A-Za-z0-9+/]+` with up to two `=`); otherwise it is split at `/`, so each URL path segment is scored on its own. A candidate of 32 characters or more with at least one letter and one digit is redacted when its Shannon entropy is at least 3.0 bits per character for a hex-only run, or 4.3 for any other run; subject to the exemptions of decision 10.
    - Order: `private_key` first, then the known formats (`bearer`, `basic_auth` and `jwt` before the rest), then `connection_string`, then `secret` values, then `high_entropy`; text already replaced is not matched again. In free text an unquoted value ends at whitespace, `,`, `;`, `&`, a quote or the end of the line; a quoted value ends at its closing quote.
    - Patterns are compiled once; Go's RE2 is linear. A cheap prefilter pass decides which patterns run.
12. **Failure contract.** Callers treat an error as "drop or refuse" (0003 §5). The filter never returns partly filtered output with an error, and its errors are fixed strings that never quote input.
13. **Job error text (applies 0006 §7).** The scheduler passes a job's error text through `secretfilter.Text` (no exemptions) after `ScrubURLs`, which stays: it removes URL user info, paths and queries that are not secrets by pattern. If the filter fails, the stored and logged error is the fixed text `error text withheld`.

### Screens

14. **Projects screen** (`/projects`): list ("Unassigned" first, "Alerts that match no project · no repositories", then each project with its New Relic app and resource group counts) and "New project"; editor for name, New Relic apps, resource groups (members), repositories and report recipients (admins; read-only and "Admin only" for members; recipients note "Allowlisted emails only"). No "Declared stack" (UC-14).
15. **Settings screen** (`/settings`): the Webhooks panel (admins only): each source with its state; "not set" with a Create action, or the masked path, the last accepted time and "Rotate token"; the note "Rotating stops the old URL at once…"; the one-time URL dialog with Copy URL and Done, which clears the URL from memory. The "Recipients for the Unassigned project" field (admins only) with Save. Other panels are left for their tickets.

## Consequences

**Easier:**

- UC-13 matches alerts with one rule (exact after trimming, ASCII case ignored), authenticates hooks without touching the database, and dedupes on a hash, so no raw payload text is stored.
- UC-18 and UC-21 call one filter with a clear contract: an error means drop or refuse.
- A webhook token cannot reach a log line through the access log, an error text or a malformed path.
- A double click on "Rotate token" never kills the URL just shown.

**Harder:**

- New Relic app names and resource groups differing only in non-ASCII case are treated as different names.
- Until UC-13 lands, an authenticated hook answers 503, so sources retry and alerts are not processed.
- The entropy rule is a heuristic: some short or low-entropy secrets pass, and some long random identifiers that a tool did not declare are masked.
- String values under names such as `tokenId` or `incidentKey` are masked in stored payloads, and ordinary words after a secret-named key are masked too (`auth: failed for user bob` loses `failed`; `{"key":"env"}` loses `env`).
- The pattern table in `internal/secretfilter/formats.go` and its tests decide where each known format ends (its tail); this ADR names the prefixes.
- Alert prompts and reports get no identifier exemption, so long commit SHAs, trace ids and base64 entity GUIDs quoted in them are masked by the entropy rule; only tool output keeps them.
- Projects cannot be deleted yet.
- Two people editing the same project section at once: the last write wins.
