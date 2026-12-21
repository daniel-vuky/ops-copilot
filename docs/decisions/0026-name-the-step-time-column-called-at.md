# 26. Name the step time column called_at

Date: 2026-12-19

## Status

Accepted

Amends [0024](0024-set-conventions-for-investigation-runs.md) §5: the time column of `investigation_steps` is named `called_at`, not `at`, and this ADR states what it holds. Applies [0005](0005-set-conventions-for-the-sqlite-store.md) decision 1 without changing it.

## Context

[0024](0024-set-conventions-for-investigation-runs.md) §5 lists the columns of `investigation_steps` and ends the list with `at`, the time of the tool call. [0005](0005-set-conventions-for-the-sqlite-store.md) decision 1 says that every time column is an `INTEGER` of milliseconds since the Unix epoch, "named `<something>_at`". A bare `at` has no `<something>`, so the two accepted ADRs disagree on this one name. The final review of UC-21 ([#38](https://github.com/daniel-vuky/ops-copilot/issues/38)) found the mismatch before the migration that creates the table was merged. No database holds the table yet, so the name can still change at no cost.

### Option A: keep `at`

- No change to 0024 or the code.
- Leaves one time column that breaks the store's naming rule. Every later reader of the schema has to learn the exception.

### Option B: rename it `called_at`

- Follows 0005 decision 1, like every other time column (`created_at`, `started_at`, `finished_at`, `last_used_at`).
- `called_at` names the event the time belongs to: the step's tool call.
- Needs this ADR, because 0024 is accepted and names the column.

## Decision

1. The time column of `investigation_steps` is `called_at`, an `INTEGER` of milliseconds since the Unix epoch, as migration 0013 declares it and 0005 decision 1 requires. It holds the time, from the clock port, at which the run's recorder received the finished call; the call began `duration_ms` earlier, a wait for a slot included. 0024 §5 named the column `at` without giving it a meaning; this decision gives it one, matching what the code stores.
2. The change is made in migration `0013_investigation_runs.sql` itself, since that migration ships for the first time in the same pull request. So no later migration is needed to rename it.
3. Everything else in 0024 §5 stands as written.

## Consequences

**Easier:**

- Every time column in the schema follows one rule, so queries and reviews can rely on the `_at` suffix.

**Harder:**

- Readers of 0024 §5 must also read this ADR to know the column's real name. The Status line of 0024 points here.
- A development database migrated to version 13 before this ADR keeps `at`, since migrations are tracked by `PRAGMA user_version` only; such a database must be recreated.
