# 32. Set conventions for retention

Date: 2026-12-25

## Status

Accepted

Amends [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §5 (notification rows are kept for the investigation period; a `report` one goes with its investigation) and [0017](0017-set-conventions-for-notifications.md) §8 (notification rows now have a retention). Clarifies 0001 §5 (what the age of each kind of row is, and what goes with it) and [0011](0011-set-conventions-for-the-oauth-server.md) §10 (when connections and tokens are deleted). Adds five indexes to the tables of 0011 §3, [0014](0014-set-conventions-for-the-public-mcp-endpoint-and-api-keys.md) §8 and 0017 §8. Applies 0001 §3 and §6, [0004](0004-settle-open-points-in-adrs-0001-0003.md) §7, [0005](0005-set-conventions-for-the-sqlite-store.md) §1 and §2, [0006](0006-set-conventions-for-the-job-scheduler.md) §1, §4, §5, §7 and §9, [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §4, [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) §5, [0015](0015-set-conventions-for-alert-ingest.md) §2 and §3, [0024](0024-set-conventions-for-investigation-runs.md) §5, §9 and §12, [0025](0025-set-conventions-for-daily-backups.md) §2, [0030](0030-set-conventions-for-report-notifications.md) §5 and [0031](0031-set-conventions-for-the-dashboard-and-the-live-shell.md) §5 without changing them.

## Context

[SU-12 #43](https://github.com/daniel-vuky/ops-copilot/issues/43) deletes old investigations, webhook payloads and dead tokens on a schedule. 0001 §5 sets the periods (90, 30 and 30 days) and 0004 §7 and 0007 §4 add API keys, replaced webhook tokens and expired sessions. Open points:

1. where the job lives, when every domain keeps its SQL in its own adapter;
2. what the age of an investigation is, and what happens to one that is being investigated again;
3. how long notification rows, which hold recipient emails and report summaries, are kept: 0017 §8 leaves it to this ADR, and 0030 asks that a `report` notification stays as long as its run;
4. how the deletes stay short on the one writer, when one investigation can own megabytes of evidence.

Daniel left the choices of this ticket to the Fable review, in advance (2026-12-25).

### Option A: One job, each domain deletes its own rows (chosen)

- Pro: one schedule, one log line and one batch loop; the SQL of a table stays with the domain that owns it.
- Con: a small port, and wiring in `cmd/ops-copilot`.

### Option B: One job kind per domain

- Pro: no shared package.
- Con: five schedules and five copies of the batch loop.

### Option C: One adapter that deletes from every table

- Pro: the least code.
- Con: a second place that knows every domain's tables, which drifts when one of them changes.

## Decision

1. **Code.** The job lives in `internal/platform/retention`. It holds the schedule, the batch loop, the order of the rules and the log line, and imports no domain and no adapter. A rule is a name, a period, a batch size and one call, `Delete(ctx, before time.Time, limit int) (int, error)`, which deletes (or clears) at most `limit` rows older than `before` in the caller's `Write` and says how many. The call is a method of the owning domain's SQLite store; it goes through a domain method only where domain logic is needed, which is the `investigations` rule (decision 6). There are no pass-through service methods. `cmd/ops-copilot` builds the list of rules.
   - The start of a daily period in a time zone is computed in one place, `jobs.DailyOffset(now, loc, start)`; the backup and the CVE scan use it too, with their hours unchanged.

2. **Schedule.** The kind is `platform.retention`: recurring, 24 h, at 02:00 in `DISPLAY_TZ` with that zone's UTC offset at start (0006 §5), one running slot, and the default attempts, delays and limit (0006 §4). Three attempts end within 48 minutes, so in normal operation the backup of 03:00 (0025 §2) copies a database that retention has already been over. It cannot be queued by hand.

3. **Variables**, read at start like the others: `INVESTIGATION_RETENTION_DAYS` (default 90), `WEBHOOK_PAYLOAD_RETENTION_DAYS` (default 30) and `TOKEN_RETENTION_DAYS` (default 30). Each is a whole number of days in canonical decimal, from 1 to 3650, and from 2 for investigations: an event attaches up to 24 h after its investigation opened (0015 §8), so with 2 days no event inside the 24-hour window of the dashboard (0031 §5) belongs to a deleted investigation. A bad value stops the start with a `VarError` that never quotes it. There is no value for "keep for ever". The three values are in the "config loaded" line.

4. **Age.** A day is 24 h. "Now" is read once per attempt from the clock port, and a row is deleted when its time is **strictly earlier** than now minus the period; a row exactly that old stays until the next run. So a row can outlive its period by up to a day, longer when the host was down.

5. **Rules**, in this order:

   | Rule | Rows | Time | Period |
   |---|---|---|---|
   | `payloads` | `alert_events.payload` set to `NULL`; the event row stays (0015 §2) | `received_at` | payload |
   | `investigations` | `investigations`, with their events, runs, steps and deliveries by cascade, and the notifications of those deliveries (decision 6) | `opened_at` | investigation |
   | `notifications` | `notifications` of every kind but `report`, with their sends by cascade, once every send is final | `created_at` | investigation |
   | `oauth_connections` | connections that expired or were revoked, with their tokens by cascade | `expires_at`, `revoked_at` | token |
   | `oauth_tokens` | access and refresh tokens that expired, whatever the state of their connection | `expires_at` | token |
   | `api_keys` | keys that expired or were revoked (0004 §7) | `expires_at`, `revoked_at` | token |
   | `webhook_tokens` | tokens replaced by a rotation (0004 §7); the current one never | `replaced_at` | token |
   | `sessions` | expired sessions (0007 §4) | `expires_at` | token |

   - A row with two times goes when either is old enough.
   - A refresh token that was rotated is not "revoked": it stays until its own expiry plus the period, so its reuse still revokes the connection (0011 §12).
   - Nothing else is deleted. CVE findings in any state, scans, documents, projects and stacks stay (0001 §5, 0004 Consequences, 0020 §12), as do finished job rows (0006 §9, #50) and OAuth clients that completed an authorization, even with no connection left: the person's MCP client keeps using that `client_id`.

6. **Investigations.**
   - The age is that of the investigation, not of its latest run: a run again on an old investigation does not extend it.
   - One with a run that is `queued` or `investigating`, or a delivery with a send that is `queued` or `retrying`, is passed over and taken by a later run of the job.
   - Its `report` notifications are deleted in the same `Write`, with their sends, so no summary and no recipient outlives the report. `internal/investigations` declares the port for it and `notify.Service` implements it, with its SQL in the notify adapter; it deletes by id, only rows of kind `report`, at most 100 ids per statement. In the batch's `Write` (0005 §2) the ids are read from the deliveries first, then the investigations are deleted, then the notifications. `report` notifications are deleted in no other way, which keeps the promise of 0030.

7. **Batches.** Each batch is one `Write` (0001 §3): at most 10 investigations, 50 payloads, or 500 rows of any other rule. The loop goes on until a batch deletes fewer rows than its limit, and gives the writer up between batches, so an ingest waits for one batch at most. A query finds its rows through an index on the rule's time column.
   - A row that is passed over (decision 6, a send that is not final) is excluded by the query that picks the batch, inside the same `Write`. So it takes no place in a batch and never ends the loop early.
   - A rule with one time takes the oldest rows first. A rule with two times takes them in no stated order, so that both indexes serve it.
   - Migration `0016_retention.sql` adds the missing ones, and changes no table: `oauth_connections (expires_at)`, `oauth_connections (revoked_at) WHERE revoked_at IS NOT NULL`, `oauth_tokens (expires_at)`, `api_keys (revoked_at) WHERE revoked_at IS NOT NULL` and `notifications (created_at) WHERE kind <> 'report'`.

8. **Failures.** A rule that fails does not stop the later ones; the attempt then returns every error, each with its rule's name, and is retried. What earlier batches deleted stays deleted, and a repeated attempt finds only what is left (0006 §1). When the attempt's context ends, it stops at once. The log line of decision 9 is written before the error is returned.

9. **Logs.** One info line `retention: deleted` with the count of each rule that deleted something and the duration in ms, whenever there was something, also when the attempt fails. A count is the rows of the rule's own table (payloads cleared for `payloads`), never the rows a cascade took. No line and no error holds an id, an email or any stored text.

10. **Tests.** Each rule at its boundary: one millisecond older goes, exactly as old stays. What must stay: a running investigation, a live credential, the current webhook token, open, ignored and resolved CVE findings. More passed-over rows than a batch holds, followed by one that goes. A batch that fails half-way through a rule. The query plan of each rule's query uses the index of its time column.

## Consequences

**Easier:**

- The database holds about 90 days of investigations and nothing of a dead credential for longer than a month.
- A later ticket adds a rule by writing one delete and one line of wiring; SU-13 can do so for job rows.
- A backup is made from a database that is already pruned.

**Harder:**

- A link to a deleted investigation, in an old email or Chat card, shows "not found".
- A report made by a run again on day 89 is gone on day 91.
- An investigation run again after its payload is gone tells Claude only its title, severity, source and reference (0024 §12).
- Settings shows no last send on a channel that has sent nothing for 90 days.
- The database file does not shrink: SQLite reuses the freed pages. Deleted rows also stay in backups and pre-migration snapshots for up to 14 days (0025 §6, 0005 §4).
- An investigation that was run again many times is deleted in one `Write` with all its evidence, a few MB per run.
- The first start with this image, and a start after 02:00 was missed, runs retention at once (0006 §5).
- A forward clock jump deletes early, as it does for backups (0025, Consequences).
- Shortening a period deletes the difference at the next run, with no question asked. The backups of the last 14 days are the only way back.
