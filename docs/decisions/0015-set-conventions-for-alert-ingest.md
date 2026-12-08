# 15. Set conventions for alert ingest

Date: 2026-12-08

## Status

Accepted

Amends [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) §4 (project summaries gain `alert_count`) and §7 (an authenticated hook ingests its body instead of answering `503`; a wait for an ingest slot and a 5-second ingest deadline are added; the 262,144-byte cap and the read deadline stay). Clarifies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §5 (not every event keeps its payload, decision 3), §8 (a payload without a valid priority or severity is refused) and §10 (what "closed" or "resolved" means for each source, and that a later firing event clears the mark), [0003](0003-investigate-through-a-locked-down-tool-surface.md) §7 (an investigation has no run until UC-21 adds them), [0004](0004-settle-open-points-in-adrs-0001-0003.md) §2 (how resources are read from each payload, and a bound on how many are tried) and §3 (the log line of an unmatched resolve), and 0012 §11 (which stored fields come from the filtered payload). Applies the read-deadline formula of [0009](0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md) §2 to hook bodies, as 0012 §7 does (a stalled hook body answers `503`, not the `400` of 0009 §2; §3 does not apply), [0005](0005-set-conventions-for-the-sqlite-store.md) §1 and §2 to the new tables and every write, [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §6 and [0008](0008-set-conventions-for-documents.md) (the error envelope and the codes `bad_request` and `too_large`), 0012 §1 (the match rule) and §10 (the filter's two errors), and [0013](0013-refine-the-secret-filter-rules-and-hook-path-redaction.md) §9 (no request path in a log line).

## Context

[UC-13 #30](https://github.com/daniel-vuky/ops-copilot/issues/30) turns an authenticated webhook call from New Relic or Azure Monitor into an investigation record. Until now an authenticated hook answers `503` and drops the alert (0012 §7, which leaves the ingest bounds to "UC-13's ADR"). Later tickets build on what this ticket creates: UC-21 adds runs to the record and queues the first one in the same write, UC-23 shows investigations, and SU-12 deletes old payloads. Open points:

1. which package owns the investigation record, and where the vendor payload formats are read;
2. the tables, and how many payloads one investigation keeps;
3. which members of each payload are read, which are required, and what "resolved" means for each source;
4. the order of work on a request, the bounds on concurrent ingests and on time, and the answer to each failure;
5. how the project is matched, and what is logged.

Two vendor facts shape the answers. New Relic issue states are `CREATED`, `ACTIVATED` and `CLOSED` (acknowledgement is a separate boolean), and a workflow's payload is a template the admin may edit. Azure Monitor retries a webhook only after a `408`, `429`, `503` or `504` or a transport error, about 5 times within 75 seconds, then stops calling the endpoint for 15 minutes; its retry delays are fixed (5 to 40 seconds), so `Retry-After` is not expected to slow it.

### Option A: A new `investigations` domain; ingest in `monitoring`; payload parsers as adapters (chosen)

- Pro: UC-21 and UC-23 add runs and screens to `investigations` without moving anything; the vendor formats stay out of domain code.
- Con: two more packages now.

### Option B: Everything in `monitoring`

- Pro: fewer packages.
- Con: investigations would later import `monitoring`, or the code would move.

### Option C: Queue a job per alert and answer `202` at once

- Rejected: a filter failure must answer `5xx` so the source retries (0003 §5), and the dedupe lookup must share one `BEGIN IMMEDIATE` with the insert (0001 §3, §10); a job can fail only after the source has its `2xx`.

Daniel delegated the choice of each answer to the Fable design review of UC-13 and asked that its recommendations be followed. The decisions below are those recommendations; Daniel reviews them in the pull request that lands this ADR.

## Decision

### Packages

1. **Owners.**
   - `internal/investigations` is a domain package: the investigation record, its alert events and their repository port. Its SQLite adapter is `internal/investigations/adapters/sqlite`.
   - `internal/monitoring` owns ingest: `Service.Ingest(ctx, src, raw []byte) (Result, error)` parses, filters, extracts the stored text and runs the one write transaction. `Result` holds the outcome (`opened`, `attached`, `resolved`, `dropped`) and the investigation id; it is the seam UC-21 uses to queue a run in the same write.
   - The payload formats are adapters, `internal/monitoring/adapters/newrelic` and `internal/monitoring/adapters/azure`, each providing a `monitoring.Parser` (`func(raw []byte) (Alert, error)`) and importing only the standard library and `monitoring`. `cmd/ops-copilot` wires one parser per source.
   - `monitoring` may import the domain packages `investigations` and `projects`, never their adapters. The hook handler does transport only: the token, the slot, the body, the status and `Touch`.

### Storage

2. **Tables** (migration `0009_investigations.sql`, `STRICT`, ms times):
   - `investigations`: `id INTEGER PRIMARY KEY AUTOINCREMENT`; `project_id` (references `projects`, no cascade: projects have no delete); `source` (`newrelic` or `azure`); `dedupe_key` (64 lower-case hex characters, 0012 §11); `severity` (`critical`, `high`, `medium` or `low`), which follows the investigation's latest event; `title` (at most 200 characters, may be empty); `incident_ref` (at most 256 bytes, may be empty); `opened_at`; `last_event_at`; `alert_resolved_at` (`NULL` while the alert fires). Indexes: `(dedupe_key, opened_at)`, `(project_id)`, `(opened_at)`.
   - `alert_events`: `id INTEGER PRIMARY KEY AUTOINCREMENT`; `investigation_id` (references `investigations`, cascade on delete); `state` (`firing` or `resolved`); `severity`; `received_at`; `payload TEXT` (the filtered JSON; `NULL` after retention, SU-12, or past decision 3's bound). Indexes: `(investigation_id)`, and `(received_at)` where `payload IS NOT NULL`.
   - `CHECK`s cover the enumerations, the 64-hex `dedupe_key` and the absence of NUL in text columns; `payload` has no length `CHECK`, since the filter's output can be longer than its input.
   - Nothing taken from a payload is stored outside `payload`, `title` and `incident_ref`; all three come from the filtered payload (0012 §11). The matched resource name is not stored, only `project_id`.
3. **Payloads per investigation.** The first 100 events of an investigation keep their payload, counted over all its event rows, so retention never reopens the bound. Later events are still recorded and applied, with `payload` `NULL`.

### Payloads

4. **New Relic** (the default workflow webhook template; the install guide tells the admin to keep it):
   - `id` (required): the incident id, a non-empty string of at most 1,024 bytes.
   - `priority` (required): `CRITICAL`, `HIGH`, `MEDIUM` or `LOW`, ASCII case ignored, mapped one to one (0001 §8).
   - `state` (required): a non-empty string of at most 64 bytes. `CLOSED`, ASCII case ignored, is resolved; any other value is firing.
   - `title` (optional): the title.
   - `impactedEntities` (optional): an array of strings, or one string, in the alert's own order: the resource names.
5. **Azure Monitor** (the common alert schema only; `schemaId` must be exactly `azureMonitorCommonAlertSchema`):
   - `data.essentials.alertId` (required): the incident id, with the same bound as New Relic's `id`.
   - `data.essentials.severity` (required): `Sev0` critical, `Sev1` high, `Sev2` medium, `Sev3` or `Sev4` low (0001 §8).
   - `data.essentials.monitorCondition` (required): a non-empty string of at most 64 bytes. `Resolved`, ASCII case ignored, is resolved; any other value is firing.
   - `data.essentials.alertRule` (optional): the title.
   - `data.essentials.alertTargetIDs` (optional): ARM ids in the alert's own order. An id is split at `/`, which gives an empty segment 0; when segment 1 is `subscriptions` and its segment 3 is `resourceGroups` (both ASCII case ignored), segment 4 is a resource name. Other ids give none.
6. **Required and optional members.** A required member that is missing, of the wrong type or outside its values makes the payload invalid. An optional member that is missing, `null` or of the wrong type counts as absent, and array elements that are not strings are skipped. Other members are ignored. An Azure payload whose `schemaId` is missing or different is invalid. Content type and encoding are not checked; a body that is not JSON is invalid.

### Ingest

7. **Order of work.**
   1. The token check of 0012 §7, before any body byte is read (unchanged).
   2. An ingest slot: at most 4 ingests run at once across both sources; a request waits up to 3 s for one, or until the request ends; a request that gets no slot answers `503` (decision 11).
   3. The body: the rest of the handler is wrapped in `httpserver.BodyLimits{DrainLimit: 262144, Base: DefaultBodyBase, MinRate: DefaultBodyMinRate, MaxDrains: 0}` (the deadline of 0009 §2, no drain), and the body is read with `ReadSmallBody(w, r, 262144)` (0001 §10). The anonymous path is not wrapped, so a refused token keeps its immediate `404`.
   4. `Ingest`, under a 5 s deadline: parse the raw bytes (incident id, severity, state, resource names); run `secretfilter.JSON(raw, Options{})`; parse the filtered bytes with the same parser for `title` and `incident_ref` only, which never fails (a field it cannot read is empty); replace every Unicode Cc, Cf, Zl or Zp character in them with a space; cut `title` to 200 characters and `incident_ref` to 256 bytes at a character boundary; then one `Write`, which reads "now" from the clock inside it.
   5. The answer, then the slot is released, then `Touch` (0012 §7) runs, after every authenticated request whatever its answer.
8. **Dedupe key.** `hex(SHA-256(source + "\x00" + id))` over the raw incident id, byte for byte, with no trimming or case folding (0012 §11), so redaction never joins two incidents. The lookup is `dedupe_key = ? AND opened_at >= now − 24 h`, newest first, `LIMIT 1`, in the same `Write` as the insert (0001 §3, §10).
9. **Outcomes, inside the `Write`.**
   - A match, any state: insert the event (with its payload, within decision 3's bound) and set the investigation's `last_event_at` and `severity` from it. The bound is checked with one indexed read on `(investigation_id)` that stops at the 100th row. A resolved event sets `alert_resolved_at` to now when it is `NULL`; a firing event clears it (the alert fired again). Outcome `attached`, or `resolved` for a resolved event.
   - No match, firing: match the project (decision 10), insert the investigation (`opened_at = last_event_at = now`) and its first event. Outcome `opened`.
   - No match, resolved: nothing is written and the payload is dropped (0004 §3). Outcome `dropped`.
   - An investigation has no run until UC-21, which adds runs and queues the first one in this same `Write` (0003 §7).
10. **Project match** (only when opening, inside the `Write`). Each resource name is trimmed with `strings.TrimSpace`; names that are then empty, longer than 1,024 bytes or not valid UTF-8 are skipped. The first 100 remaining names are tried in the alert's order, each with one indexed lookup in `project_newrelic_apps` (New Relic) or `project_resource_groups` (Azure), ASCII case ignored (0012 §1); the first hit decides (0004 §2). No hit means "Unassigned" (`projects.UnassignedID`).
11. **Answers.** Every answer has `Cache-Control: no-store` and never echoes the payload; errors use the envelope of 0007 §6 with the codes `bad_request` and `too_large` of 0008 and fixed message texts (`httpserver.WriteJSONError`).
    - `202` with an empty body: every accepted event, `dropped` included.
    - `400 bad_request`: a body that is not JSON, an invalid payload (decision 6), filter `ErrInput`, an unreadable body. These are permanent: the same body fails again.
    - `413 too_large`: a body over 262,144 bytes; nothing is stored.
    - `503` with an empty body and `Retry-After: 60`: filter `ErrInternal`, any database error, the 5 s deadline, no slot within 3 s, a stalled body. Every failure that may pass on a retry answers `503`, which Azure Monitor retries; New Relic's retry rules were not verified, and `503` is the conventional code for a retry. The ingest path never answers `500` on purpose.
    - A refusal that leaves body bytes unread (no slot, or `413`) keeps the pattern of the hook handler today: `Connection: close`, flush, then a read deadline of now.
12. **Logging and error text.**
    - One info line per accepted event: `source`, `investigation_id` (absent for `dropped`) and `outcome`. A `dropped` line also has `dedupe_key` (the 64-hex hash) and `incident_ref` (the filtered id, cut to 128 bytes, written through the logger's own quoting, with any remaining control character escaped), and never the payload (0004 §3).
    - A refusal logs at warn with `source` and a fixed reason; an invalid payload names the member, never its value.
    - Parsers return fixed sentinel errors that name at most a member, never input text (Go's `json.SyntaxError` quotes a byte of the input, so it is never passed on). No parser, filter or store error on the ingest path is logged or wrapped with text taken from a payload (`title`, `incident_ref`, resource names, the incident id). The handler logs no request path (0013 §9). The only text taken from a payload in any log line of the ingest path is the `incident_ref` of a `dropped` line; no line carries a title, a resource name, a raw incident id or any part of the body. Every review of ingest code checks these rules.

### Projects

13. **Alert count (amends 0012 §4).** Each summary of `GET /api/projects` gains `alert_count`: the number of investigations of that project, from one grouped subquery in the projects SQLite adapter. The SPA shows it on the "Unassigned" row only, always ("0 alerts", "1 alert", "N alerts"), as `design/ui/Projects.dc.html` shows.

## Consequences

**Easier:**

- UC-21 queues the first run in the `Write` that opens an investigation, through `Result`; SU-12 deletes payloads by one index.
- Every failure a retry may fix answers `503`, so a source that retries does not lose an alert to a busy writer or a filter fault.
- A changed New Relic template or a new Azure condition value still opens an investigation unless the incident id, the severity or the state is missing.
- An alert burst waits briefly for a slot instead of failing at once, while memory stays bounded by 4 bodies of 256 KiB and their filter work.

**Harder:**

- Events delivered out of order can leave the resolved mark wrong: a resolve that arrives before its fire is dropped, so the investigation that fire opens stays unresolved; a fire that arrives after its resolve clears the mark. Nothing corrects either unless a later event arrives.
- A resolve that arrives more than 24 hours after its investigation opened matches nothing and is dropped, so that investigation stays unresolved.
- A panic on the ingest path answers `500` through the server's panic recovery, which Azure does not retry.
- Incident ids are compared byte for byte, so a source that changes an id's case opens a new investigation.
- An event past the 100th of an investigation is recorded without its payload.
- A duplicate delivery after a timeout attaches a second event to the same investigation.
- An admin who edits the New Relic template so that `id`, `priority` or `state` is missing gets `400`, and those alerts are lost; the warn line names the member.
- A fault that outlasts Azure's retries (about 75 seconds), such as a restart or a long writer stall, loses that alert, and Azure then stops calling the endpoint for 15 minutes. Nothing is caught up afterwards.
- A firing event that arrives more than 24 hours after its investigation opened opens a second investigation for the same incident (0001 §10).
- New Relic acknowledgement is not recorded: the default template does not carry it, and an acknowledged issue is stored as firing.
- An Azure alert that is not in the common schema is refused with `400`. One whose targets have no resource group (a subscription-level alert) lands in "Unassigned".
- The filter gives alert payloads no identifier exemption (0012 §10), so a title or incident id can be stored as a `[REDACTED:…]` marker; the dedupe key is not affected.
- A sender holding a valid token can keep all 4 slots for a body's read deadline (about 32 seconds) by sending slowly; other ingests then answer `503`.
- `alert_count` counts investigations, not events, and includes resolved ones until retention removes them.
- A stored payload can be larger than 262,144 bytes, since a marker can be longer than the text it replaces.
