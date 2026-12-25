# 27. Set conventions for the Investigations screen

Date: 2026-12-24

## Status

Amended by [0030](0030-set-conventions-for-report-notifications.md)

Clarifies [0003](0003-investigate-through-a-locked-down-tool-surface.md) §6 (which parts of a report the two transforms apply to, and exactly how text in backticks and `doc N` are recognised), [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §9 (how a citation of a deleted document is shown) and §13 (the URLs of an investigation and its runs). Settles what [0024](0024-set-conventions-for-investigation-runs.md) §14 leaves to UC-23: the `GET` routes. Applies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §2, [0003](0003-investigate-through-a-locked-down-tool-surface.md) §7 and §9, [0005](0005-set-conventions-for-the-sqlite-store.md) decision 2, [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §5 and §6, [0008](0008-set-conventions-for-documents.md) §2 and §7, [0009](0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md), [0015](0015-set-conventions-for-alert-ingest.md) §2 and §9, [0021](0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md) §3, [0023](0023-set-conventions-for-the-company-mcp-proxy.md) (the `company_` tool names), [0024](0024-set-conventions-for-investigation-runs.md) §3, §5, §6, §8, §9, §10, §12, §13, §15 and §16 and [0026](0026-name-the-step-time-column-called-at.md) without changing them.

## Context

[UC-23 #40](https://github.com/daniel-vuky/ops-copilot/issues/40) builds the Investigations screen (`design/ui/Investigations.dc.html`): the "Queue and history" list, an investigation's detail with its runs and report, Stop and Run again, and the text renderer for everything Claude wrote. UC-24 adds the Report delivery panel and Resend to the same detail, and UC-25 shows investigations on the Main dashboard. Each of them builds on the choices below, so they are made once.

Open points:

1. the `GET` routes and their answers, and how a page stays small while a run is polled;
2. what "Open" and "Failed" mean in the list;
3. exactly which text the renderer turns into mono text or a link, in which parts;
4. how the screen learns that a cited document was deleted;
5. how the detail refreshes while a run is investigating;
6. what the screen shows for the investigator mode, the model and the budget limits, which runs do not record (0024 §5).

Daniel approved in advance the options recommended below (2026-12-24), with the fixes of the Fable review applied.

### API shape: Option A: one detail read holding the selected run (chosen)

- Pro: one request per poll and one cache entry per investigation and run; the answer is consistent, read in one transaction; Stop and Run again invalidate one key.
- Con: the header and the run history are sent again on every poll (small: at most 50 runs).

### API shape: Option B: separate investigation and run resources

- Pro: a poll fetches only the run.
- Con: two requests and two cache entries per view, which can disagree for a moment (a new run in one, not the other); more routes for the same data.

### Live refresh: Option A: polling every 5 seconds while the latest run is open (chosen)

- Pro: the pattern the CVE screen and the notification channels already use (5 s, 0020 §18); no new connection kind; stops by itself when the run ends and when the tab is hidden.
- Con: a turn shows up to 5 seconds late.

### Live refresh: Option B: Server-Sent Events

- Pro: updates arrive at once.
- Con: one long-lived connection and goroutine per open tab, outside the request deadlines of 0009, and a new event channel from the run service to HTTP; not needed for about 20 users and runs of at most 10 minutes.

### Evidence size: Option A: every step in full on every poll

- Con: up to 200 steps of 8,000-character arguments and 32,000-character answers (0024 §12.3), several MB, copied into Go and encoded again every 5 seconds per viewer.

### Evidence size: Option B: previews in the detail, one step in full on request (chosen)

- Pro: a poll carries at most about 200 KB of step text; SQLite cuts the previews, so the full texts never leave SQLite: they are not copied into Go or encoded.
- Con: one more route, and a click to read a whole tool result. SQLite still reads the overflow pages of long steps to cut them.

### Deleted documents: Option A: the detail answer names the cited documents (chosen)

- Pro: one read; the deleted mark is known when the report renders.
- Con: the server must recognise `doc N` with the same rule as the renderer.

### Deleted documents: Option B: the screen fetches `GET /api/documents/{id}` for each citation

- Con: one request per cited document, and a report renders before it knows which links are dead.

## Decision

### Packages

1. **Owners.**
   - `internal/investigations` gains the read model of the screen and its read port, and `DocRefs`, the server half of the `doc N` rule (decision 7). Its `adapters/sqlite` implements the port; each route's reads run in one read transaction on a reader connection (0005 decision 2), as the CVE, projects and notifications stores do.
   - The SQLite adapter reads project names from `projects` and cited documents from `documents` in that transaction, as the projects adapter reads investigations for `alert_count` (0015 §13). It reads only `id`, `name` and whether `deleted_at` is set of a document.
   - `internal/investigations/adapters/httpapi` gains the three `GET` routes beside the two of 0024 §14. `cmd/ops-copilot` passes it the investigator mode, `MODEL` and the budget (decision 11); the mode comes from the one adapter choice of 0024 §3, never a second one.
   - The SPA's screen lives in `web/src/investigations/`, with its hand-written types in `web/src/api/types.ts` (0001 §13).

### Routes

2. **Common rules.** The routes sit behind the `/api` guard (0007 §6) and serve any member. They read no body; one that is sent is not read (as 0024 §9). Every answer carries `Cache-Control: no-store`, and every `200` answer carries `display_tz`. Times are RFC 3339 in UTC; an absent time is `null`. Errors use the envelope and existing codes only: `400 bad_request` for a query parameter that is unknown, repeated or invalid on any of the three routes, a number that overflows included; `404 not_found` for an `{id}`, `{number}` or `{seq}` that is not a canonical positive decimal or names nothing (0024 §10); `500 internal`. No route writes, and nothing is logged beyond the access log line every request has and the fault line the adapter already writes (ids, fixed class, root cause type; 0024 §16).
3. **`GET /api/investigations`**, with `filter` (`all`, the default, `open` or `failed`) and `offset` (a canonical decimal, default 0).
   - **Open** is an investigation whose latest run (0024 §6) is `queued` or `investigating`; **Failed** one whose latest run is `failed`. An investigation with no run is only in All. Since only the latest run can be open (0024 §9), Open is read through the partial index on open runs.
   - The answer: `display_tz`; `counts` (`all`, `open`, `failed`, over every investigation); `total` (the count for the filter); `investigations`, one page of at most 100, ordered by `opened_at` descending, then `id` descending.
   - **A summary:** `id`, `severity`, `title` (may be empty), `source`, `project_id`, `project` (its name), `opened_at`, `state` (the latest run's state, or `null`) and `latest_run` (its number, or `null`).
4. **`GET /api/investigations/{id}`**, with `run` (a canonical positive decimal; default the latest run).
   - `investigator`: `{mode, model}` and `budget`: `{tokens, turns, minutes}`, as decision 11 says.
   - `investigation`: the summary of decision 3, plus `incident_ref` (may be empty), `last_event_at`, `alert_resolved_at` and `more_alerts`, the number of its `firing` events after the first (0015 §9: a firing match is "attached").
   - `runs`: at most the 50 newest runs, newest first, and `runs_total`. **A run summary:** `number`, `origin`, `requested_by`, `state`, `end_reason`, `stopped_by`, `stop_requested_at`, `created_at`, `started_at`, `finished_at` (emails and reasons as stored, `null` when unset). The history query selects these columns only, never the report columns.
   - `run`: the selected run, or `null` when the investigation has none or `run` names none. It is the run summary plus `spend` (`{tokens, turns, running_ms}`), `report` (`{summary, finding, fix, fix_kind}`, each `null` when unset; provisional while the run is not final, 0024 §12.4), `steps_omitted` and `steps` in `seq` order.
   - **A step preview:** `id` (the step row's id, never reused), `seq`, `tool`, `source`, `arguments`, `arguments_more`, `outcome`, `answer`, `answer_more`, `duration_ms`, `called_at`. `arguments` and `answer` are the first 500 characters (code points) of the stored text, cut in SQL with `substr`; `*_more` says that more follows. `source` is `docs` for `search_docs` and `get_doc`, `newrelic` for a name starting `newrelic_`, `company` for one starting `company_` (0023), else `other`.
   - `documents`: the documents cited in the selected run's summary, finding and `text` fix (not a `diff` fix, not the evidence), found with `DocRefs`: at most 50 distinct numbers in order of first appearance, each answered as `{id, name, deleted}` when a row exists; a number with no row is left out.
5. **`GET /api/investigations/{id}/runs/{number}/steps/{seq}`** answers `display_tz` and `step`: the fields of a step preview, `id` included, with the whole stored `arguments` and `answer` and no `*_more`. A step that a new attempt has since deleted (0024 §12.1) answers `404 not_found`. A new attempt numbers its steps from 1 again, so the SPA keys a loaded step by `id`, and drops a fetched step whose `id` differs from the preview's and fetches the detail again.

### The text renderer (clarifies 0003 §6)

6. **Where it applies.**
   - The summary, the finding and a `text` fix are rendered by the renderer: text, with exactly the two transforms of decision 7.
   - A `diff` fix is shown line by line, every line as text in the mono font, with no transform and no link (decision 9).
   - The evidence (tool name, arguments, outcome, answer) is shown as text in the mono font, with no transform and no link.
   - Every other string from the server (titles, project and document names, incident references, emails) is shown as text, never through the renderer.
   - Evidence and diffs are shown verbatim because backticks are syntax in NRQL, shell and code, and 0003 §6 shows a diff "as a diff". So no part gains a transform beyond the two of 0003 §6, and a link is made only for a `doc N` in Claude's prose.
7. **The two transforms**, applied in one left-to-right pass that runs in time linear in the text's length:
   - **Backticks.** A run is a maximal sequence of backtick characters. A run of length n opens a span when a later run of exactly length n exists; the span ends at the first such run. The text between the two runs, line breaks included, is shown verbatim in the mono font, and the two runs are not shown. A run with no later run of the same length is shown as literal backticks, and the pass goes on after it. Nothing inside a span is transformed.
   - **`doc N`.** Outside spans, a citation is `doc` or `Doc`, one U+0020 space, then 1 to 15 ASCII digits whose first is not `0`, where the character before the `d` or `D`, if any, and the character after the last digit, if any, are not an ASCII letter, digit or `_`. It becomes a link to `/knowledge/documents/N` (0008 §2), whose text is the citation as written and whose path is built from the digits only. A cited document that is deleted is still a link, marked "deleted" in its text (0001 §9, 0008 §7). A number the answer's `documents` does not name is shown as plain text, not a link.
   - **Everything else** is text: Markdown, HTML tags, entities, URLs with or without a scheme, bare domains and image syntax are shown as the characters they are. Text reaches the page only as React text nodes; no HTML string is built or injected, and the only `href` built from report text is that of decision 7's citation. Line breaks and spaces are kept (`white-space: pre-wrap`), and long words wrap. The container, each citation and each mono span isolate their bidirectional text (`unicode-bidi: isolate`).
   - `DocRefs` in Go applies the citation rule to the whole text, spans included, so the server may name a document the screen shows as mono text; never the reverse, except past the 50 cap.
8. **Labels.** The finding of a run that is `queued` or `investigating` is labelled "Finding so far"; of a `reported` run "Finding"; of a `failed` or `stopped` run "Partial finding". A fix is headed "Suggested fix" with the note "A suggestion only. Nothing has been changed." (0003 §6).
9. **Diffs.** A `diff` fix is split at line feeds; one empty line after the last line feed is dropped. A line starting `@@` is a hunk header. A line starting `--- ` is a file line only when the next line starts `+++ `, and a line starting `+++ ` only when the line before it is such a `--- ` file line. A line starting `diff `, `index ` or `\` is a meta line. Otherwise a line starting `+` is added, `-` removed, and anything else context. Each line keeps its first character, so the kind does not rest on colour alone. The block is labelled "Suggested change" for assistive technology. The first 2,000 lines are shown, with a control that shows all of them.

### The screen

10. **URLs (0001 §13).** `/investigations` shows the list and, in place of a detail, a prompt to pick an investigation. `/investigations/:investigationId` shows the list and that investigation; it is the link of every notification (0024 §8). The list filter is `?filter=open` or `?filter=failed` and a past run is `?run=N`; links keep both, and All and the latest run are the defaults left out of the URL.
    - An `:investigationId` that is not a canonical positive decimal shows "Investigation not found" with no request; a `404` shows the same with a link to the list; any other failure shows an error with Retry. A `filter` or `run` in the address that is not valid is treated as absent and never sent.
    - Where the layout is one column, a URL naming an investigation shows the detail without the list, with a "Back to the list" link that keeps `?filter=`.
11. **Header (applies 0024 §3 and §15).** The detail shows the severity, the state of the latest run (`No run` when there is none), the project, the investigator tag, the alert source ("New Relic" or "Azure Monitor"), `opened_at`, the incident reference when set, "N more alerts attached" when `more_alerts` is above 0, and "Alert resolved <time>" when `alert_resolved_at` is set. An empty title shows as "Alert from New Relic" (or "Azure Monitor").
    - The investigator tag and the budget limits are the server's current settings, not values recorded on the run: `mode` is `cli` or `api` when this binary has an adapter for `INVESTIGATOR`, else `off` (0024 §3); `model` is `MODEL`; `budget` is the shape of 0024 §15.
12. **Actions (0003 §7, 0024 §9 and §10).** Stop shows while the latest run is `queued` or `investigating` and stops that run by number; Run again shows otherwise, including when there is no run. Each is sent through the SPA's one API client, which adds `X-CSRF-Token` (0007 §5), is disabled while in flight, and shows the server's message on an error. When the request settles, success or refusal, the screen's queries are fetched again, so a stale page that meets `409 duplicate` shows the current run. Focus moves to the button that replaces the one pressed. A rerun answered `skipped` says that the queue was full.
13. **Run history.** Each run of `runs` shows its number, "From the alert" or "Run again by <email>", `created_at`, its state, and "Stopped by <email>" when it is `stopped` with `stopped_by` set, or "Stop asked by <email>" when `stopped_by` is set on a run that ended otherwise. Each is a link to its `?run=N`; the shown run is marked as current.
14. **Failure and budget (0003 §9).** A `failed` or `skipped` run shows its reason above the finding, as a fixed sentence per `end_reason`. A budget sentence states the run's recorded spend, never a limit: "token budget reached at <tokens>", "turn budget reached after <turns> turns", "time budget reached after <minutes and seconds>" from `running_ms`. The partial finding follows when one was kept. "Budget used" shows tokens, turns and time from `spend` against `budget`: tokens under 1,000 exactly, else in whole thousands rounded down with the exact number in a tooltip, the limit as 0024 §15 writes it; time as minutes and seconds against whole minutes.
15. **Evidence.** "Tool calls" lists the steps with the `called_at` time in `display_tz` to the second, labelled as the finish time (0026 §1), the source, the tool and its arguments, the outcome and the answer preview. A step whose outcome is not `ok` is a failed step (0024 §13): it is marked by style and by its outcome written out. A step with more text has a control that loads it from decision 5's route. `steps_omitted` above 0 adds "N later calls were not kept".
16. **Refresh.** The detail is fetched again every 5 seconds while its investigation's latest run is `queued` or `investigating`, and the list while `counts.open` is above 0. Neither refetches while the tab is hidden or after its last fetch answered a `4xx`, and both stop by themselves when nothing is open. A change of the latest run's state is announced in a polite live region; the finding and steps are not.
17. **Times** are shown in `display_tz` (0001 §2) with the SPA's existing formatter, which falls back to UTC for a zone it cannot use.
18. **Empty state.** When `counts.all` is 0, the screen shows only "No investigations yet", a line saying that an investigation starts when New Relic or Azure Monitor calls a webhook, and a link to the webhook settings (`/settings`). A filter with no match shows a short line in the list instead.

### Tests

19. **What the tests cover.** The renderer's cases: a Markdown link, a Markdown image, an HTML tag (`<img>`, `<a>`, `<script>`), an entity, a URL with a scheme and a bare domain each render as their own characters with no `a` or `img` element but citations; backtick runs of one and more, unclosed runs, a citation inside a span, `Doc`, a leading zero, 16 digits, a citation glued to a letter or `_`, a deleted, a live and an unknown document. The linear-time check runs on the pure tokeniser, not a render, comparing 128,000 and 512,000 characters of adversarial text with a generous bound. `DocRefs` and the renderer read one shared JSON table of citation cases. The routes: each parameter's refusals on all three routes, the filters and their counts with no-run investigations, ordering and paging, `more_alerts`, the 50-run cap and its summary-only columns, previews cut at a code point boundary, step `id`, `documents` (live, deleted, unknown, the 50 cap, a `diff` fix ignored), a deleted step's `404`, `no-store`, and no log line on success beyond the access log.

## Consequences

**Easier:**

- UC-24 adds its delivery panel and Resend to the detail answer and page; UC-25 can reuse the list's counts and filters.
- Report text has one renderer with a fixed, tested grammar; nothing Claude writes can become HTML, an image or a link outside Ops Copilot.
- A poll carries step previews only, and polling stops by itself.
- A citation of a deleted document still opens that document's record.

**Harder:**

- The investigator tag and the budget limits show today's settings: after `MODEL` or a budget variable changes, an older run shows the new values.
- Only `doc N` and `Doc N` link: Claude must cite documents that way, which the run prompt (0024 §12.2) does not yet ask for. Citations past the 50th distinct one show as plain text.
- The evidence and a `diff` fix make no links, so a `doc N` in a tool result or a diff is plain text.
- A whole tool result takes one more request.
- Cutting a preview in SQL still reads every overflow page of a long step: a poll of a 200-step run reads up to about 8 MB of pages inside SQLite, though none of it is copied into Go.
- A turn shows on screen up to 5 seconds after it is recorded, and each open tab with an open run sends one request every 5 seconds.
- The list does not refresh while nothing is open, so a new investigation appears only after a reload or a notification's link.
- The server and the SPA each implement the citation rule; the shared test table keeps them in step.
