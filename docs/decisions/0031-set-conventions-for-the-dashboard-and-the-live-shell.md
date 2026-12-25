# 31. Set conventions for the dashboard and the live shell

Date: 2026-12-25

## Status

Accepted

Amends [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) §8 and §15 (whether a source is set and when it last received an authenticated call are shown to every member on the dashboard; the webhooks API, the path hint, create and rotate stay admin only). Clarifies [0006](0006-set-conventions-for-the-job-scheduler.md) (the scheduler can say whether it runs and when it last started a job). Adds two indexes to the tables of [0015](0015-set-conventions-for-alert-ingest.md) §2 and [0020](0020-set-conventions-for-osv-scanning-and-cve-findings.md) §15. Applies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §2, §6 and §13, [0002](0002-sign-in-with-google-and-an-embedded-oauth-server.md) §3, §5 and §6, [0003](0003-investigate-through-a-locked-down-tool-surface.md) §5, [0005](0005-set-conventions-for-the-sqlite-store.md) §1 and §2, [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §6, [0008](0008-set-conventions-for-documents.md) §4, 0012 §7, 0015 §7 and §9, [0017](0017-set-conventions-for-notifications.md) §18, [0019](0019-set-conventions-for-the-server-configuration-view.md) §1 and §3, 0020 §12, §16 and §18, [0023](0023-set-conventions-for-the-company-mcp-proxy.md) §9, [0024](0024-set-conventions-for-investigation-runs.md) §3 to §6, §10, §12 and §15, [0027](0027-set-conventions-for-the-investigations-screen.md) §1, §2, §11, §14, §16 and §17, [0029](0029-set-conventions-for-the-cli-investigator-and-the-read-only-root.md) §7 and §8 and [0030](0030-set-conventions-for-report-notifications.md) §8 without changing them.

## Context

[UC-25 #42](https://github.com/daniel-vuky/ops-copilot/issues/42) builds the Main dashboard (`design/ui/Main.dc.html`) and makes the Sidebar and the Topbar live (`design/ui/Sidebar.dc.html`, `design/ui/Topbar.dc.html`). Everything they show already exists in some domain: alert events, runs, findings, documents, webhook tokens, notification sends, and the states of the investigator and the company MCP. The scheduler is the one part that reports no state yet.

Open points:

1. where the code that puts these together lives, and which routes serve it;
2. what each figure counts, where the design leaves it open;
3. what "scheduler state and last run time" and "secret filter" mean;
4. what a member may see of the webhooks, whose API is admin only;
5. how the shell and the dashboard refresh, when the other screens poll only while something is open.

Daniel left the choices of this ticket to the Fable review, in advance (2026-12-25). The one change of who may see what, decision 10, he approved himself (2026-12-25).

### Reads: Option A: two routes, each domain answers for its own tables (chosen)

- Pro: the shell's answer stays small, since every page polls it; "latest run", "New" and "configured" keep their one definition in the domain that owns them.
- Con: the parts of one answer are read one after another, so two of them can disagree for one refresh.

### Reads: Option B: one SQLite adapter that reads every table for the dashboard

- Pro: one read transaction.
- Con: a second copy of the rules for New, the latest run and a channel's state, which would drift from the first.

### Reads: Option C: the SPA calls the existing routes and counts

- Pro: no new route.
- Con: about seven requests per refresh, among them the CVE list with its stack counts; the webhooks route refuses members; nothing answers the last 24 hours or the recent events.

### Refresh: Option A: poll while the tab is visible (chosen)

- Pro: the pattern of the other screens (0027 §16); a new alert appears by itself.
- Con: each visible tab sends requests all day.

### Refresh: Option B: poll only while something is open

- Con: an idle dashboard would never show a new alert, which is what it is for.

## Decision

### Packages and routes

1. **Owners.** `internal/overview` holds the two views, their ports and the service that fills them. It may import the domains whose types its ports return, never an adapter. No domain imports it. Its HTTP adapter is `internal/overview/adapters/httpapi`; it has no SQLite adapter.
   - `internal/investigations`, `internal/cve` and `internal/knowledge` each gain one small read model for it, read by their own SQLite adapter in one read transaction (0005 §2). `internal/monitoring`, `internal/notify`, `internal/companymcp`, the run service and the scheduler are asked through methods they have or gain here.
   - `internal/overview` does not import `internal/platform/config` (0019 §1): `cmd/ops-copilot` passes it the mode (the one adapter choice of 0024 §3, as 0027 §1), the budget, `INVESTIGATION_CONCURRENCY` and `DISPLAY_TZ` as plain values.
   - The view types of `internal/overview` have no field for a path hint, a last 4, a target or an error text; `internal/monitoring` gains a read that answers only whether each source is set and when it last accepted a call.
   - The SPA's dashboard lives in `web/src/dashboard/`; the shell stays in `web/src/shell/`.
2. **Common rules.** Both routes sit behind the `/api` guard (0007 §6) and serve any member. They take no query parameter (one that is sent answers `400 bad_request`), read no body, write nothing, and answer `Cache-Control: no-store`. Times are RFC 3339 in UTC, `null` when unset; lists are never `null`. A part that fails makes the whole answer `500 internal`, with one fault line: the part's fixed name, a fixed class and the root cause's type, never its text (as 0027 §2). There is no partial answer.
   - A `200` from either route is logged at debug level, as `/healthz` is; any other answer at info level.
   - No answer holds a webhook path hint, token or last 4 characters, a channel's target, a recipient, an email, an error text, a report part, a tool call or a value of the configuration beyond the mode, the budget, the concurrency and `DISPLAY_TZ`.
3. **`GET /api/status`**, for the shell on every page:

   ```json
   {"display_tz": "Asia/Ho_Chi_Minh",
    "investigator": {"state": "ready", "mode": "cli"},
    "scheduler": {"state": "running", "last_run_at": "2026-12-25T02:38:00Z"},
    "company_mcp": {"state": "reachable"},
    "secret_filter": {"state": "on"},
    "badges": {"investigating": 1, "new_urgent_findings": 2}}
   ```

   - `investigator.state` is that of 0029 §7; `mode` is `cli`, `api` or `off`, as 0027 §11.
   - `company_mcp.state` is that of 0023 §9.
   - `secret_filter.state` is always `on`: the filter is compiled in, has no switch and fails closed (0003 §5, 0012), so a server that answers has it.
   - `badges.investigating` is the number of runs in state `investigating`. `badges.new_urgent_findings` is the number of New findings (0020 §12) of severity `high` or `critical`: a badge for high findings that left critical ones out would hide the worse case.
4. **`GET /api/dashboard`**:

   ```json
   {"display_tz": "Asia/Ho_Chi_Minh", "now": "2026-12-25T02:38:00Z",
    "alerts": {"newrelic": 3, "azure": 1},
    "runs": {"investigating": 1, "queued": 1, "limit": 2,
             "current": [{"investigation_id": 42, "title": "…", "source": "newrelic", "number": 1,
                          "started_at": "…", "turns": 7, "tokens": 41200, "running_ms": 192000}]},
    "budget": {"tokens": 200000, "turns": 30, "minutes": 10},
    "cves": {"new": {"critical": 0, "high": 2, "medium": 1, "low": 0},
             "scan": {"last_at": "…", "failed_at": null, "active": false}},
    "documents": {"count": 128, "size_bytes": 77594624, "without_text": 3},
    "activity": {
      "alerts": [{"event_id": 88, "at": "…", "severity": "high", "investigation_id": 42, "title": "…",
                  "source": "newrelic", "project_id": 3, "project": "…", "first": true,
                  "state": "investigating", "end_reason": null, "turns": 7, "has_fix": false}],
      "findings": [{"finding_id": 12, "at": "…", "severity": "high", "advisory_id": "…", "package": "…",
                    "installed": "…", "fixed": "…", "source": "composer.lock", "project_id": 3, "project": "…",
                    "state": "open", "new": true}]},
    "webhooks": [{"source": "newrelic", "state": "set", "last_accepted_at": "…"}],
    "channels": [{"channel": "email", "state": "working", "failed_attempts": 0, "last_at": "…"}]}
   ```

### What each figure means

5. **Alerts, last 24 h:** the `firing` alert events received in the 24 hours before `now`, by source. Each firing call counts, also one attached to an open investigation (0015 §9), as the design counts it; `resolved` events do not.
6. **Runs.** `investigating` and `queued` count runs in those states; a run waiting for its next attempt is normally `queued` (0024 §12.5). `limit` is `INVESTIGATION_CONCURRENCY`. `current` holds the `investigating` runs, the latest started first, cut at 8 (normally at most `INVESTIGATION_CONCURRENCY`; 0024 §10 lets a run waiting for a retry show `investigating`), each with its recorded spend, which 0024 §12.4 updates after each turn; `budget` is today's setting (0027 §11).
7. **CVEs.** `new` counts the New findings (0020 §12) by severity; `scan` has the meanings of 0020 §16.
8. **Documents:** the live documents, the sum of their file sizes, and those in state `no_text` (0008 §4). A `failed` document is not counted as one without text; Knowledge shows it.
9. **Recent activity:** the 20 newest `firing` alert events and the 20 findings that became New last, whatever their state is now.
   - An alert event carries its investigation's title, project and latest run (0024 §6); `severity` is the event's own. `first` is true for the event that opened the investigation. `turns` and `has_fix` are the latest run's; the text of a fix is not read out.
   - A finding's `at` is the `finished_at` of the scan in `new_scan_id`; the order is that scan descending, then severity, then id. So a finding found again after it was resolved is recent again (0020 §12).
   - The SPA merges the two by time for All and shows the newest 20. Rows with the same time keep the server's order, alerts before findings. The filter needs no request.
10. **Webhooks (amends 0012 §8 and §15).** `state` is `set` or `not_set` and `last_accepted_at` is the last authenticated call with the current token (0012 §7), for every member. Neither helps to forge a call. Path hints and rotation stay admin only.
11. **Channels** are the states of 0017 §18, without the target.
12. **Scheduler state (clarifies 0006).** The scheduler keeps, in memory, when its read of the due jobs last succeeded, when it last started a job and, for each dispatcher step (the due read, a kind's claims, a kind's period insert, the sweep), how many times in a row it failed and when its backoff ends, as it does today.
    - `running`: the due read succeeded within the last 60 seconds, twice the longest backoff of a failing step, and no step is failing. `stalled`: anything else.
    - A step is failing when its last three tries failed and its backoff has not ended or ended less than 60 seconds ago. A failing step is tried again when its backoff ends, and a try that waits for the writer takes up to 30 seconds more (0005 §2), so the 60 seconds run from the backoff's end, not from the failure. One busy writer does not show, and a step whose work went away stops counting. A backoff that ends further ahead than the longest one (the clock was set back) counts as ended, as the dispatcher treats it.
    - Until the first due read succeeds, the end of `Recover` stands in for it; there is no third state.
    - `last_run_at` is when a job last started; at start it is the newest `started_at` in `jobs`, read once in `Recover`, `null` when no job ever ran.
13. **Indexes** (migration `0015_overview.sql`, add-only): `alert_events (received_at, investigation_id) WHERE state = 'firing'` for decisions 5 and 9, so the 24-hour count reads no event row; and `cve_findings (new_scan_id, state, severity)` for decisions 3, 7 and 9, so the badge and the counts read no finding row. Decision 9's findings read every finding of the newest scan before they keep 20. The documents totals scan the live documents, as the Knowledge list does, and decision 12 scans `jobs` once at start. Every other read uses an index that exists. No table changes.

### The screens

14. **Refresh.** `/api/status` is fetched every 15 seconds on every page. `/api/dashboard` is fetched every 15 seconds while the dashboard shows, and every 5 seconds while a run is `queued` or `investigating`, a scan is active or a channel is `retrying`. Neither is fetched while the tab is hidden; both are fetched at once when it is shown again. Sessions end at a fixed time (0007), so polling never extends one.
    - A fetch that has no answer after 10 seconds is aborted and counts as failed.
    - A `4xx` answer stops that route's fetches, the one on showing the tab included, as 0027 §16. After any other failed fetch that route alone is fetched every 60 seconds, whatever is open, until a fetch of it succeeds; Retry on the dashboard fetches at once.
    - Refreshed figures are not announced to screen readers; the page would never be quiet.
15. **When a fetch fails.** The System panel shows every row as "Unknown" with the neutral dot, and the badges disappear, so an unreachable server never shows as healthy. The mode chip and the time zone keep their last value. The dashboard keeps its last figures under an error line with Retry; before the first answer it shows only the error.
16. **Topbar.** The chip is `POC · cli`, `Production · api`, or `Investigator off` for the mode `off`. The time zone note is `DISPLAY_TZ` and its current offset, as `Asia/Ho_Chi_Minh · UTC+7`: a browser cannot name a zone's abbreviation reliably. When the browser cannot use `DISPLAY_TZ`, the note reads `UTC`, as the times then are (0027 §17). Neither shows a value before the first answer.
17. **Sidebar.** Each System row has a dot, a word and, where it applies, a second value: Investigator `Ready`, `Checking`, `Disabled` with the mode, or `Off`; Scheduler `Running` or `Stalled` with the last run time; Company MCP `Reachable`, `Checking`, `Unreachable` or `Not configured`; Secret filter `On`. A badge shows only above 0; its accessible text is `N investigating` and `N new high or critical findings`.
    - The last run time is `HH:MM` when it is today in `DISPLAY_TZ`, else the day and month; none when `null`.
    - Dots: green for Ready, Running, Reachable and On; red for Disabled, Stalled and Unreachable; neutral for Checking, Off, Not configured and Unknown.
18. **Dashboard cards.**
    - The four figures link to their screens: `/investigations`, `/investigations?filter=open`, `/cve?state=new` and `/knowledge`.
    - "New CVEs" shows the count of the most severe band that has New findings, with its name, then the other bands that have any; with no New finding it shows `0` alone. Below it: `Scanned <last_at>`, or `Not scanned yet` when `last_at` is null, followed by `· last scan failed` when `failed_at` is set. The card is tinted red only when that band is `high` or `critical`.
    - "Investigating now" shows each run of `current` with turns, tokens and time against `budget`, formatted as 0027 §14, or one line saying that nothing is being investigated. A bar is full at its budget. Its width is an SVG attribute, since the CSP allows no style attribute.
    - An alert row reads `#42 · title` when `first`, else the title with the note `Attached to #42` and no other. A first row's note is `Turn 7 of 30`, `Waiting to start`, `Fix suggested`, or the short reason of a failed or skipped run. An empty title reads as 0027 §11. Its pill is the Investigations screen's for the latest run's state, `No run` included (0027 §11).
    - The short reasons: `Queue was full`, `Token budget reached`, `Turn budget reached`, `Time budget reached`, `Secret filter failed`, `Investigator off or disabled`, `Investigator failed`, `Credential expired`.
    - A finding row reads `<advisory_id> in <package> <installed>`, with `OSV · <source>` below it as the CVE screen names the source; its pill is the CVE screen's (New, Open, Ignored or Resolved, 0020 §18) and its note `Fixed in <fixed>` when `fixed` is set.
    - Each row links to `/investigations/<id>` or `/cve/findings/<id>` (0001 §13). Every string from the server is shown as text (0002 §6).
    - "Inputs and outputs" shows New Relic and Azure Monitor (`Receiving`, `No calls yet`, `Not set`), the OSV daily scan by the precedence of 0020 §18 (`Scanning`, else `Failed`, else `Not scanned yet`, else `Done`), with `failed_at` as its time when `Failed`, else `last_at`, Email and Google Chat (`Sent`, `Retrying` with the failed attempts, `Failed`, `No sends yet`, `Not configured`), each with its last time: `HH:MM` when it is on the day of `now` in `DISPLAY_TZ`, else the date and time.
19. **Differences from the design,** on purpose: an alert row names no monitored app, since only the payload holds it; a reported row does not repeat when its report was sent, which the investigation shows (0030 §8); the time zone note names the zone, not an abbreviation (decision 16); every finding of one scan shares that scan's time.

### Tests

20. **What the tests cover.** The 24-hour boundary; an attached and a resolved event; the latest run of an investigation with several and with none; New, reopened and ignored findings and both severities of the badge; a document in each state; both states of the scheduler: a due read that fails and recovers, a claim that keeps failing while the due read succeeds, also when each try waits 30 seconds for the writer, and no successful read after start; `last_run_at` across a restart; a member and an admin reading both routes; sentinels in the webhook token, the path hint, a channel's target, a recipient, a send's and a job's last error, a run's finding and fix, and `requested_by`, absent from both answers; a failing part; each polled query's plan uses the index named for it. The SPA: every state of every row, a failed fetch, a fetch with no answer, the pace after a failed fetch, a `4xx`, the hidden tab, an alert title with HTML shown as text, and times in a zone other than the browser's.

## Consequences

**Easier:**

- One look says what is burning, whether the tool itself works and whether anything reaches it.
- A stopped scheduler or an unreachable company MCP shows on every page.
- Each figure has one owner, so the dashboard cannot disagree with the screen it links to.

**Harder:**

- Each visible tab sends 4 to 16 requests a minute. Their `200` answers are logged at debug level only, so polling does not push other lines out of the 50 MB the host keeps.
- Two parts of one answer can disagree for one refresh.
- A scan that finds many new findings fills the CVE half of All until newer alerts arrive.
- `Receiving` means that an authenticated call arrived with this token, not that an alert was stored: a call the parser refuses or that answers `503` counts too (0012 §7, 0015 §7), and the time beside it is the only sign of a quiet or broken webhook.
- `Ready` says that the start-up check passed. A credential that expires later shows as failed runs in Recent activity and reaches the admins by notification (0029 §8), not in the System panel.
- A run's time and tokens stand still during a long turn.
- A new kind of input, output or component must be added to the view, the answer and the screen.
