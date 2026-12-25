# 30. Set conventions for report notifications

Date: 2026-12-25

## Status

Accepted

Amends [0024](0024-set-conventions-for-investigation-runs.md) §11, §12, §14 and §16 (a run that ends as reported or failed queues its notification in the same `Write`; one more route; one info line per resend and one warning when `Queue` refuses) and [0027](0027-set-conventions-for-the-investigations-screen.md) §4, §12 and §16 (the detail answer gains the delivery and the run that can be resent; one more action; when the detail refreshes). Clarifies [0003](0003-investigate-through-a-locked-down-tool-surface.md) §5 ("nothing is stored or sent" is about the payload and the report: no part of either, and no text made from either, is sent; a fixed sentence that the run failed is neither), §6 and §7 (what a run with no report sends, what "the latest finished run" is, where a resend is recorded, and that a resend also goes to the Chat space) and [0017](0017-set-conventions-for-notifications.md) §18 (its rule that no answer holds a recipient list is about the two routes of that decision; the detail answer holds a send's recipients). Applies [0005](0005-set-conventions-for-the-sqlite-store.md) §1 and §2, [0006](0006-set-conventions-for-the-job-scheduler.md) §3, [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §5 and §6, [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) §4 and §8, 0017 §8 to §16 and [0029](0029-set-conventions-for-the-cli-investigator-and-the-read-only-root.md) §7 and §8 without changing them.

## Context

[UC-24 #41](https://github.com/daniel-vuky/ops-copilot/issues/41) sends a finished run's report to the project's recipients and to Google Chat, lets a member resend it, and shows its delivery on the Investigations screen. The `Notifier`, its retries, the sanitiser and the tables exist (0017); runs and reports exist (0024); the screen exists (0027).

Open points:

1. which ends of a run send something, and what a failed run with no report sends;
2. where the notification is queued, and what a failure to queue it does to the run;
3. how a run's sends are found again, and where a resend is recorded;
4. which run a resend sends, and when it is refused;
5. what the delivery panel shows for each channel, and how it stays current.

Daniel left the choices of this ticket to the Fable review, in advance (2026-12-25).

### Queueing: Option A: in the `Write` that ends the run (chosen)

- Pro: a run cannot end without its notification, and a retried or repeated attempt cannot send twice; it is the seam 0017 §10 was made for.
- Con: a store error while queueing keeps the run from ending, as any store error in that `Write` does.

### Queueing: Option B: in a `Write` of its own after the run ended

- Pro: queueing can never hold back the end of a run.
- Con: a crash between the two loses the report's notification silently, and nothing would find it again.

### A failed run with no report: Option A: a fixed sentence (chosen)

- Pro: nobody is left believing that an alert is being looked at. A full queue already tells the project (0024 §8).
- Con: while the investigator is off or disabled, each new alert sends one such message.

### A failed run with no report: Option B: nothing

- Con: the recipients learn that an alert was not investigated only by opening the screen.

### Finding the sends: Option A: a table of deliveries (chosen)

- Pro: the first send and every resend are rows on the run, with who asked and when, as 0003 §7 asks.
- Con: one more table.

### Finding the sends: Option B: a `notification_id` column on the run

- Con: a resend overwrites it, so the run keeps no record of the earlier sends or of who asked.

## Decision

### What is sent

1. **Which runs.** A run that ends as `reported` or `failed` queues one notification of kind `report` (0017 §8), whatever its `origin` and whichever path ends it: the check, the end of an attempt or the failure hook (0024 §11, §12). A run that ends as `stopped` queues none, since a member ended it, and a `skipped` run keeps the notice of 0024 §8.
2. **The text**, built by one pure function from the investigation, the run as read back in the same `Write` after it ended, and the project's name:
   - title: `Report: `, `Investigation failed: ` or `Investigation stopped: ` (a resend only) for the run's state, then the investigation's title, or `alert from New Relic` (or `Azure Monitor`) when it is empty;
   - severity: the investigation's; project: as 0024 §8 (the name after `secretfilter.Text`, else `project N`);
   - summary: the run's stored `summary`. A failed run that has none gets the fixed sentence of its `end_reason`:

     | `end_reason` | Summary |
     |---|---|
     | `budget_tokens`, `budget_turns`, `budget_time` | `The run reached its budget and kept no finding.` |
     | `filter_failed` | `A check for secrets failed, so this run has no report.` |
     | `investigator_off` | `This alert was not investigated: the investigator is off or disabled on this server.` |
     | `investigator_failed` | `The investigator stopped with an error, so there is no report.` |
     | `credential_expired` | `The Claude CLI must sign in again, so there is no report.` |
     | any other, or none | `The run failed, so there is no report.` |

   - link path: `/investigations/<id>`; created by: nobody, or the member who resends.

   The function takes the summary and never the finding, the evidence or the fix (0003 §6). The title and the summary pass no further secret filter: both are stored output of one (0015 §7, 0024 §13). A `filter_failed` run has no stored part, so nothing of its report or payload can be sent (0003 §5). Every field then passes the sanitiser when it is sent (0017 §14).
3. **Recipients** are the project's at the moment of queueing, read in the same `Write`. The allowlist is checked at send time (0017 §13).

### Queueing and storage

4. **In the `Write` that ends the run.** The `Write` that makes the run `reported` or `failed` also queues the notification (0017 §10) and inserts its delivery (decision 5), only when that `Write` is the one that made the run final. So a repeated attempt or a late hook sends nothing twice.
   - When `Queue` refuses the values (a `*notify.InvalidError`, returned before it writes anything), the run still ends, without a delivery. Outside the hook, which logs nothing (0024 §11), one warning with the ids says so after the commit. A run must not be investigated again because of its notification. This is a guard only: with today's bounds (50 recipients on both sides, a title that is never empty) `Queue` has nothing to refuse.
   - Any other error fails the `Write`, as 0017 §10 requires: the attempt is retried as after any failed end `Write`.
5. **Table** `investigation_deliveries` (migration `0014_investigation_deliveries.sql`, `STRICT`, times in ms): `id INTEGER PRIMARY KEY AUTOINCREMENT`; `run_id` (references `investigation_runs`, cascade on delete); `notification_id` (references `notifications`, `ON DELETE SET NULL`, so the record of who resent outlives the notification's retention, SU-12); `requested_by` (the member's email, `NULL` for the send at the run's end); `created_at`.
   - Indexes: `(run_id, id)` serves the cascade and "the run's latest delivery"; `(notification_id)` serves that foreign key; a unique partial index on `(run_id) WHERE requested_by IS NULL` allows one automatic delivery per run.
   - Runs that ended before this migration have no delivery and are not sent; a member may resend the latest one.

### Resend

6. **The route.** `POST /api/investigations/{id}/runs/{number}/resend`, any member, behind the `/api` guard, which checks the CSRF token (0007 §5). It has no body; one that is sent is not read. It names the run, so a stale page never sends another report than the one it offered.
   - **The latest finished run** (0003 §7) is the investigation's run with the highest number among those that are `reported`, `failed` or `stopped` and have a stored `summary`. A run with no report is passed over, whatever ended it; so is a `skipped` or an open one.
   - One `Write`: the run exists, else `404 not_found`. It answers `409 duplicate` (0012 §8), each case with its own fixed message, when the run is not that run; when a send of its latest delivery is still `queued` or `retrying`, which also makes a double click send once; or when no channel would get it (no channel configured, or only email with no recipient). Then `Queue` with `created_by` the member's email, and a delivery with `requested_by` the same.
   - The answer is `202` with the run, as 0024 §9. An `{id}` or `{number}` that is not a canonical positive decimal answers `404`, as there.
   - One info line after the commit: `investigation_id`, `run_id`, `number`. No line holds an email, a recipient or a text of the message (0024 §16, 0017 §18).

### The delivery panel

7. **The answer of `GET /api/investigations/{id}`** gains two members:
   - `resend_run`: the number of the latest finished run (decision 6), else `null`. A pending send does not change it; the route refuses that.
   - in `run`, `delivery`: that run's latest delivery as `requested_by` and `requested_at` (both `null` for the automatic send or none), and `channels`: email, then chat, each with `channel`, `target`, `recipients`, `skipped`, `state`, `attempts` and `at`. `delivery` is always an object with both channels, also for a run with no delivery; `recipients` and `skipped` are `[]` when the channel has no send and the run is final:

     ```json
     {"resend_run": 2,
      "run": {"number": 2, "delivery": {"requested_by": null, "requested_at": null, "channels": [
        {"channel": "email", "target": "smtp.example.test:587 · ops@example.test", "recipients": ["a@example.test"],
         "skipped": [], "state": "sent", "attempts": 1, "at": "2026-12-25T02:36:00Z"},
        {"channel": "chat", "target": "space AAAA", "recipients": [],
         "skipped": [], "state": "retrying", "attempts": 2, "at": "2026-12-25T02:37:00Z"}]}}}
     ```
   - `target` is the `Notifier`'s non-secret target (0017 §4), `null` when the channel has none. `recipients` are the send's, or, while the run is open, the project's current ones; `[]` for Chat. `skipped` is the send's `skipped_recipients`, `[]` when the channel has no send. `attempts` is the send's, else 0. `at` is the send's `updated_at` for a state other than `waiting`, else `null`.
   - `state`, the first that applies: the state of the delivery's send on that channel, `queued` answered as `waiting`, the others as `retrying`, `sent`, `failed` or `skipped`; `not_configured` when the channel has no `Notifier`; for an open run, `no_recipients` for email when the project has none, else `waiting`; else `not_sent`.
   - The SQLite adapter reads the delivery, its sends and the project's recipients in the read transaction of 0027 §1. `cmd/ops-copilot` passes the configured channels and their targets, as it passes the other settings of the screen. `last_error` is not answered.
   - Members already read a project's recipients (0012 §4), so the answer shows them no address they could not read. What is new is which addresses a send left out, and why (`not_allowed`, `invalid` or a reply code).
8. **The panel** "Report delivery" stands below the run, for the run shown. One row per channel: a pill, "Email to the project's recipients" with the addresses or "Google Chat" with its target, and the time in `display_tz`.
   - Pills: Waiting (with "when done" for an open run), Retrying (with the number of failed attempts), Sent, Failed, Not sent. `skipped` shows as Not sent with "no recipient may receive mail"; `no_recipients` as Not sent with "the project has no recipients"; `not_configured` as Not configured.
   - Recipients left out of a send are listed under it, with "not on the allowlist" for `not_allowed` and "refused" for any other reason.
   - A resend adds "Resent by <email>" with its time. Every string is shown as text (0027 §6).
9. **The action (amends 0027 §12).** "Resend report" shows beside Run again when the run shown is `resend_run` and the latest run is not open, so the report on screen is the one that is sent. It is sent, disabled in flight, answered and refetched as the other two are. A success says "Report queued for sending." in the status line.
10. **Refresh (amends 0027 §16).** The detail is also fetched again every 5 seconds while a channel of the shown run is `waiting` or `retrying`. Its other rules stand: not in a hidden tab, not after a `4xx`.

### Tests

11. **What the tests cover.** One notification for each path that ends a run as `reported` or `failed`, none for `stopped` and `skipped`, none twice after a repeated attempt; the fixed sentence of every `end_reason` and of none; a `filter_failed` run whose report and payload text appear nowhere in the message; a run that ends although `Queue` refuses the values. End to end, through the real queue, sanitiser and builders of both channels: a summary with an external URL and a bare domain arrives as `[link removed]`, and sentinels planted in the finding, the evidence and the fix are absent from the email and the card. The route: each refusal, an earlier report resent past a later run that has none, a member and an admin, a missing CSRF token, the email recorded. The card with `<`, `&` and `<url|text>` in the summary, HTML-escaped. A hook that finds the run final queues nothing. The foreign key actions of decision 5. The panel: every state.

## Consequences

**Easier:**

- Whoever is responsible for a project learns the outcome of every alert, including that nobody could look at it.
- A report is sent exactly when its run ends, and a restart neither loses nor repeats the queueing.
- Who resent a report, and when, stays on the run.

**Harder:**

- While the investigator is off or disabled, every new investigation sends one message that says so.
- A rerun sends its report to all the recipients again, whoever asked for it.
- The link opens the investigation at its latest run, which may be newer than the run the message is about: a link path holds no query (0017 §16).
- A report cannot be resent while one of its channels is still retrying, up to about 21 minutes.
- A resend goes to every configured channel, the one that had already worked included.
- A run with no report cannot be resent; the latest earlier report can.
- A member can resend again as soon as the last sends ended; each resend is recorded with the member's email.
- Once retention (SU-12) deletes a notification, its delivery keeps who asked and when, and its channels show Not sent. The ADR that sets that retention keeps a `report` notification as long as its run, or changes this.
- A page with a retrying send polls until that send ends.
