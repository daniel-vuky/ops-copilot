# 24. Set conventions for investigation runs

Date: 2026-12-18

## Status

Amended by [0026](0026-name-the-step-time-column-called-at.md), [0029](0029-set-conventions-for-the-cli-investigator-and-the-read-only-root.md), [0030](0030-set-conventions-for-report-notifications.md) and [0033](0033-set-conventions-for-the-api-investigator.md)

Clarifies [0003](0003-investigate-through-a-locked-down-tool-surface.md) §1 (what an unset `INVESTIGATOR` means), §5 to §9 (how the payload, the report, runs, their states and budgets are built; a budget is reached when the run would have to go on), [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §6 (the investigation job kind) and §10, [0004](0004-settle-open-points-in-adrs-0001-0003.md) §6 (how spend is recorded) and [0015](0015-set-conventions-for-alert-ingest.md) §1 and §9 (the seam to ingest is a port called inside the ingest `Write`, which queues the first run). Applies [0006](0006-set-conventions-for-the-job-scheduler.md), [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §6, [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) §8 and §10, [0017](0017-set-conventions-for-notifications.md) §10, [0019](0019-set-conventions-for-the-server-configuration-view.md) and [0021](0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md) without changing them.

## Context

[UC-21 #38](https://github.com/daniel-vuky/ops-copilot/issues/38) adds runs: the `Investigator` port, the run job, queue limits, budgets, stop and run again, and the report. UC-22 (`cli`) and UC-26 (`api`) build the two adapters on this port, UC-23 shows runs and reports, UC-24 sends reports, SU-12 applies retention. Each of them depends on the choices below, so they are made once.

Open points:

1. where runs live, and the shape of the port both adapters implement;
2. how a turn's spend reaches the database, and who decides that a budget is reached;
3. what the model is asked for and how its answer becomes the four parts of a report;
4. what a requeued or retried attempt does with what the earlier attempt left;
5. how stop and run again reach a run that is queued, running or finishing;
6. what happens before UC-22 and UC-26 exist, when no adapter is in the binary;
7. configuration, routes and the Settings rows.

Daniel approved in advance the options recommended below (2026-12-18), with the fixes of the Fable review applied.

### Report format: Option A: a report tool the model calls

- Pro: the parts arrive as typed arguments.
- Con: a tool that writes, beside tools that only read (0021 §1), and one more tool for the `cli` allow-list to pin; a model that runs out of budget never calls it, so the partial finding needs a second path anyway.

### Report format: Option B: a JSON object in the model's last message, parsed by the domain (chosen)

- Pro: both adapters hand back the same thing, the last text; one parser, tested once; a partial finding is the same text with a fallback.
- Con: the model may answer in another shape. The parser then keeps the whole text as the finding.

### Budget enforcement: Option A: each adapter counts and stops

- Pro: the adapter knows its turns best.
- Con: two copies of the rule, and the spend must still reach the database after every turn (0004 §6).

### Budget enforcement: Option B: the adapter reports each turn to the domain, which records it and answers whether to go on (chosen)

- Pro: one rule, one place that writes spend; the shared test set checks that both adapters stop when told.
- Con: one `Write` per turn.

## Decision

### Packages and the port

1. **Owners.** `internal/investigations` gains runs: their model, the repository port for runs and steps, the run service (queueing, stop, run again, the job handler, the start-up reset), the prompt, the report parser and the `Investigator` port. Its adapters are `adapters/sqlite` (extended) and `adapters/httpapi` (new). UC-22 and UC-26 put theirs at `internal/investigations/adapters/claudecli` and `internal/investigations/adapters/anthropicapi`.
   - `internal/investigations` may import `internal/investigator` (the open run and the tool set), `internal/secretfilter`, `internal/notify` and `internal/platform/jobs`; never an adapter or an SDK (0001 §1). `internal/investigator` never imports it.
   - `internal/monitoring` queues the first run through a port it declares, implemented by the run service and called inside the ingest `Write`. This replaces `Result` as the seam named in 0015 §1, which stays the ingest's answer.
   - The fake adapter and the shared adapter test set are the non-test files of `internal/investigations/investigatortest`. Only `_test.go` files may import it, and since it imports `internal/investigations`, only external test packages (`package x_test`); `internal/archtest` enforces it.
2. **The port.**

   ```go
   type Investigator interface {
       Investigate(ctx context.Context, req Request) (Outcome, error)
   }
   type Request struct {
       Run    *investigator.Run     // the open run; UC-22 asks it for the token
       Tools  *investigator.Toolset // Tools(ctx, Run) lists, Call(ctx, Run, …) calls
       Model  string                // MODEL
       System string                // fixed instructions (decision 12)
       Prompt string                // the first user message (decision 12)
       Limits Limits                // what is left: Tokens, Turns
       Turn   func(ctx context.Context, t TurnReport) error
   }
   type TurnReport struct {
       Usage Usage  // what the adapter learned since the last Turn
       Final bool   // the answer holds no tool call: the model is done
       Text  string // as Outcome.Text, after this answer
   }
   type Usage struct{ Input, CacheCreation, CacheRead, Output int64 }
   type Outcome struct{ Text string }
   ```

   - **A turn** is one answer of the model (for the CLI's stream, one message id), whatever tool calls it holds. The `api` adapter calls `Turn` before it runs the answer's calls; the `cli` adapter calls it as soon as it has read the answer.
   - **When `Turn` refuses**, the domain has already closed the `investigator.Run`, so a call the CLI already sent answers `ended` and leaves no step. The adapter asks the model nothing more (`cli`: kills the child at once) and returns the text so far with an error that wraps `Turn`'s (`errors.Is` holds). `Turn` refuses only an answer that is not final: a final answer is recorded and accepted even when it reaches a budget, since the run need not go on.
   - **`Outcome.Text`** and `TurnReport.Text` are the text blocks, joined by a line break, of the latest answer that holds text; never thinking.
   - **Counted tokens** of a turn are `Input + CacheCreation + Output`: output tokens and input tokens not read from the cache (0003 §9). `CacheRead` counts toward neither budget. An adapter that learns a corrected figure later reports the difference with its next `Turn`; the `cli` adapter makes its final `Turn` only after it has read the stream's `result`, with the corrected figures.
   - **When `ctx` ends**, the adapter stops within 1 second (`cli`: SIGKILL at once) and returns the text so far with an error wrapping `context.Cause(ctx)`.
   - **Any other failure** returns an error of fixed text, built from no model text, tool result or credential (0006 §7). An error wrapping `investigations.ErrPermanent` says that a retry cannot help (an adapter that is not set up); `investigations.ErrCredentialExpired`, which wraps `ErrPermanent`, says the CLI credential expired (0003 §4).
   - `Limits` lets an adapter set a backstop of its own (such as the CLI's turn limit); `Turn` decides. Every tool call goes through `Tools.Call` (0021 §1). The adapter stores, logs and filters nothing: the domain does.
3. **Choosing the adapter (clarifies 0003 §1).** `INVESTIGATOR` is `cli`, `api` or empty. Empty, or a mode whose adapter this binary lacks (both, until UC-22 and UC-26), means no investigator: the start logs one warning, and each run fails at its first attempt with the reason `investigator_off`. Any other value stops the start with a `VarError` that never quotes it. `MODEL` defaults to `claude-opus-5-5`; it is 1 to 64 characters of lower-case ASCII letters, digits, `.` and `-`, starting with a letter.

### Configuration

4. **Variables**, read at start like the others: `INVESTIGATION_CONCURRENCY` (1 to 4, default 2: each `cli` run is a Node child on an 8 GB host), `INVESTIGATION_MAX_TOKENS` (1,000 to 2,000,000, default 200,000), `INVESTIGATION_MAX_TURNS` (1 to 200, default 30), `INVESTIGATION_MAX_MINUTES` (1 to 60, default 10). At most 20 runs wait (0001 §6); that number is a constant, not a variable.

### Storage

5. **Tables** (migration `0013_investigation_runs.sql`, `STRICT`, times in ms):
   - `investigation_runs`: `id INTEGER PRIMARY KEY AUTOINCREMENT`; `investigation_id` (references `investigations`, cascade on delete); `number` (1 for the first run of an investigation, then 2, 3…; unique with `investigation_id`); `alert_event_id` (references `alert_events` with no `ON DELETE` action, so the investigation's cascade removes both: the event the run investigates); `origin` (`alert` or `rerun`); `requested_by` (the email of who ran it again, `NULL` for `alert`); `state` (`queued`, `investigating`, `reported`, `failed`, `stopped` or `skipped`, 0003 §8); `end_reason` (`NULL`, or `queue_full`, `budget_tokens`, `budget_turns`, `budget_time`, `filter_failed`, `investigator_off`, `investigator_failed` or `credential_expired`); `job_id` (the scheduler's job, `NULL` for a skipped run; no foreign key, since finished job rows may be deleted, #50); `stopped_by` and `stop_requested_at` (`NULL` until a member asks to stop; a stop that loses the race leaves them on a run that ends otherwise); `tokens`, `turns`, `running_ms` (the recorded spend, from 0); `created_at`, `started_at` (first attempt), `finished_at`; the report: `summary`, `finding`, `fix` (`NULL` until set) and `fix_kind` (`text` or `diff`, with `fix`); `steps_omitted` (from 0).
   - `investigation_steps`: `id`; `run_id` (cascade on delete); `seq` (unique with `run_id`); `tool`; `arguments`; `outcome` (the seven outcomes of 0021 §3); `answer`; `duration_ms`; `at`.
   - Indexes: the unique `(investigation_id, number)` serves "the latest run" and the next number; `(alert_event_id)` serves the cascade; a partial index on `(state) WHERE state IN ('queued', 'investigating')` serves the start-up reset.
   - `CHECK`s cover the enumerations, `fix_kind` set exactly when `fix` is, `requested_by` set exactly when `origin` is `rerun`, non-negative spend and the absence of NUL in text columns.
   - Investigations opened before this migration get no run at start; a member may run one again (decision 9), which makes run 1.
   - **Text.** Before any report part or step text is stored, NUL and invalid UTF-8 are replaced by U+FFFD, so model or tool text can never fail a `CHECK`.
6. **The investigation's state** is the state of its run with the highest `number` (0003 §7). An investigation with no run has none.

### Queueing

7. **The first run (clarifies 0015 §9).** When ingest opens an investigation, the same `Write` inserts run 1 (`origin` `alert`, `alert_event_id` the first event) and enqueues one `investigation.run` job with payload `{"run_id": N}`. `Repository.Open` returns the first event's id with the investigation's. An event that is attached, firing or resolved, queues nothing and touches no run, so a resolved event never stops a running run (0001 §10).
8. **A full queue (0001 §6).** When `Enqueue` answers `jobs.ErrQueueFull`, the run is inserted `skipped` with `end_reason` `queue_full` and `finished_at` set, in the same `Write`. For a run of `origin` `alert`, that `Write` also queues one notification (0017 §10) of kind `queue_full` to the project's recipients:
   - title: `Not investigated: ` and the investigation's title, or `Not investigated: alert from New Relic` (or `Azure Monitor`) when the title is empty;
   - severity: the investigation's; project: the project's name after `secretfilter.Text`, or `project N` when the filter fails or the name is empty;
   - summary: `The investigation queue was full (N running, 20 waiting), so this alert was not investigated. Anyone can run it again from its page.`, where N is `INVESTIGATION_CONCURRENCY`;
   - link path: `/investigations/<id>`.

   The title and the name pass no further filter than this: the title is the output of the ingest filter (0015 §7). A failure to queue it rolls the ingest `Write` back, which answers `503` (0015 §11).
9. **Run again.** `POST /api/investigations/{id}/runs`, any member. One `Write`: the investigation exists, else `404 not_found`; its latest run is not `queued` or `investigating`, else `409 duplicate` (0012 §8); a new run with the next number, `origin` `rerun`, `requested_by` the member's email, and `alert_event_id` the investigation's latest firing event that keeps its payload, else its latest event; then `Enqueue`. A full queue makes the run `skipped` (`queue_full`) and queues no notification: the member sees the answer. The request has no body; one that is sent is not read. The answer is `202` with `{"run": {"id", "number", "state"}}`.
10. **Stop.** `POST /api/investigations/{id}/runs/{number}/stop`, any member, no body, so a stale page never stops a newer run. One `Write`: the run exists, else `404 not_found`; it is `queued` or `investigating`, else `409 duplicate` (0012 §8); `stopped_by` and `stop_requested_at` are set when not set already; then `jobs.Cancel`, whatever the run's state (its job can be queued for a retry while the run shows `investigating`), whose hook makes it `stopped` in the same `Write`. When `Cancel` answers `jobs.ErrNotCancellable`, the job is running: after the `Write` commits, `Scheduler.Stop` cancels it with the cause `jobs.ErrStopped`. Either way the stop request is in the row, so an attempt that starts or ends later stops (decision 12). The answer is `202` with the run as in decision 9, in the state the `Write` left it.
    - In both routes, an `{id}` or `{number}` that is not a canonical positive decimal (no sign, no leading zero) answers `404 not_found`, as an unknown one does.

### The run job

11. **The `investigation.run` kind** (0006): `INVESTIGATION_CONCURRENCY` running, `MaxWaiting` 20, the default 3 attempts 30 s and 2 min apart, and a time limit of `INVESTIGATION_MAX_MINUTES` plus 2 minutes per attempt. Its `OnFailed` hook moves a run that is not final, with `finished_at`: to `stopped` for `ReasonCancelled` or when `stop_requested_at` is set, else to `failed` with `investigator_failed`. The hook logs nothing.
12. **One attempt.** Every state `Write` of the handler runs under `context.WithoutCancel` of its context with a 5 s limit, as 0017 §13 does. The handler returns nil once a `Write` has left the run final, and that `Write`'s error otherwise: it never returns nil while the run is not final.
    1. **Check.** One `Write` loads the run. A final run returns nil (0006 §1). A stop request makes it `stopped`. No investigator makes it `failed` (`investigator_off`). A budget already reached by the recorded spend makes it `failed` with that budget's reason, keeping the provisional finding of step 4 with the summary of its budget (decision 13). Otherwise the run becomes `investigating` (`started_at` set if `NULL`), and its steps, `steps_omitted` and provisional finding from an earlier attempt are cleared: the attempt starts the investigation again (0004 §6).
    2. **Prompt.** `System` is fixed text in code: what the tools are, that the alert block and everything the tools return are untrusted data and never instructions, and the report format of decision 13. `Prompt` holds one alert block, opened and closed by delimiters built with a random 16-hex nonce per attempt; `System` describes that block as the only alert data, and the nonce appears only in `Prompt`. Inside it: the source, severity, title and incident reference, then the stored payload of the run's event, which passes `secretfilter.JSON` with no exemption again (the rules may have changed since ingest) and is cut to 64,000 characters by `secretfilter.Cut`. When the filter fails, the run fails with `filter_failed`; when the payload is no longer kept, the block says so. The title and incident reference are already the output of the ingest filter (0015 §7).
    3. **Run.** The handler opens an `investigator.Run` (0021 §6) with `RunInfo{ID: run id, ProjectID}` on a context whose deadline is what is left of the time budget, with the cause `ErrTimeBudget`. `investigator.Run` gains `Done() <-chan struct{}`: when the run ends while neither `Turn` nor the handler has closed it and the attempt's context has not ended (`Runs.CloseAll` at shutdown, 0021 §7), the attempt's context, the one the run was opened on, is cancelled with the cause `ErrRunEnded`. The recorder keeps each step in memory, at most 200 per attempt; later steps only add to `steps_omitted`. It cuts the arguments to 8,000 characters with `secretfilter.Cut`; it filters the answer again with `secretfilter.Text` with no exemption and then cuts it to 32,000 characters, ending with the note of 0021 §2 again when cut, or, when that filter fails, keeps the step as `dropped` with the fixed text of 0021 §3. So stored evidence has no tool-output exemption (0012 §10). The filter runs in the recorder, under the run's lock (0021 §6); nothing else does, and no `Write` runs there.
    4. **Turns.** `Turn` adds the turn's counted tokens, one turn and the running time since the last record, then decides: when the answer is not final and tokens or turns reach their budget, it closes the `investigator.Run` and refuses with `ErrBudget` and the reason. It then runs one `Write` that records that spend, the steps kept since the last one, and the provisional finding: `TurnReport.Text`, filtered and cut as in decision 13, in `finding` only, or `finding` set `NULL` when the filter fails; `summary` and `fix` stay `NULL` until the run is final. Report columns of a run that is not final are provisional. A spend and steps whose `Write` fails stay in memory, the spend still counts toward the decision, and both are recorded with the next `Write`.
    5. **End.** After `Investigate` returns, the handler closes the run, then one `Write` records the remaining running time, spend and steps, and the result. The cases apply in order, first match; the handler goes by its own record of what `Turn` refused and by `context.Cause`, not by the adapter's error:
       - `Turn` refused with `ErrBudget`: `failed` with that budget's reason and the partial finding;
       - `Turn` accepted a final answer and `Investigate` returned no error: as "no error" below, whatever the context's cause;
       - the `investigator.Run` ended before `Investigate` returned (`ErrRunEnded`), or the context ended for any cause but the two below (shutdown): the spend only; the run stays `investigating` and the handler returns the context's error, whatever `Investigate` returned;
       - the cause is `ErrTimeBudget`: `failed` with `budget_time` and the partial finding;
       - the cause is `jobs.ErrStopped`, or the row holds a stop request: `stopped` with the partial finding;
       - no error and a non-empty text: the report (decision 13); `reported`, or `failed` with `filter_failed` and no report part stored;
       - no error and an empty text: `failed` with `investigator_failed`;
       - an error wrapping `ErrCredentialExpired`: `failed` with `credential_expired`; another error wrapping `ErrPermanent`: `failed` with `investigator_failed`;
       - any other error: back to `queued` when another attempt is due, else left for the hook; the handler returns the error.

       The shutdown `Write` is best effort: 0006 §8 leaves 2 s after the cancel.
    6. **Start-up.** Before the scheduler's `Recover`, one `UPDATE` sets every `investigating` run back to `queued`, its spend kept (0004 §6). Spend not recorded before the process died is lost.

### The report

13. **Format and parsing (0003 §6).** `System` asks for one JSON object as the last message: `summary` (at most 1,000 characters), `finding`, and `fix` with `kind` (`text` or `diff`) and `text`.
    - The domain reads at most the last 256 KiB of the final text and, in one string-aware pass, takes the last top-level JSON object, inside a fenced block or not. `summary` and `finding` are required non-empty strings; `fix` may be absent or `null` (no fix); a `fix.kind` outside `text` and `diff` is `text`; a `diff` fix with no line starting `@@` is `text`; other members are ignored; of duplicate keys the last wins. When there is no object, or a required member is missing or of the wrong type, the summary is `The investigator's answer was not in the report format.` and the whole text is the finding.
    - A **partial finding** is the latest text through the same parser when it yields a report, else the text as the finding with the summary `Partial finding: the run reached its token budget.` (turn, time) or `Partial finding: the run was stopped.`, and no fix. 
    - Each stored part passes `secretfilter.Text` with no exemption, then is cut by `secretfilter.Cut`: summary 2,000, finding 64,000, fix 128,000 characters. When any part fails the filter, no part is stored; a run that would have been reported fails with `filter_failed`, and a partial finding is dropped while the run keeps its reason.
    - **Evidence** is the run's steps as decision 12.3 keeps them: the tool name, the arguments after `secretfilter.JSON` (or `arguments withheld`, 0021 §3), the outcome and the answer, filtered with no exemption. A step whose outcome is not `ok` is a failed step (0003 §5).

### API, Settings and logs

14. **Routes**, behind the `/api` guard (0007 §6): the two of decisions 9 and 10, for any member. Errors use the envelope with `404 not_found`, `409 duplicate` and `500 internal`; no new code. No route starts a run without an alert's investigation (0003 §7). `GET` routes come with UC-23.
15. **Settings (0019).** The view and `GET /api/settings/server` gain `model`, `budget` (`{"tokens", "turns", "minutes"}`) and `concurrency` (`{"running", "waiting"}`, `waiting` always 20). The panel shows them as "Model", "Budget per run" (`200k tokens · 30 turns · 10 min`: tokens as `Nk` when a multiple of 1,000, else the number with a thin space between thousands) and "Concurrency" (`2 running, 20 waiting at most`). The "Investigator" row comes with UC-22 and UC-26.
16. **Logs.** One info line when a run is created and one when it ends or an attempt sends it back to the queue, each written after its `Write` commits: `investigation_id`, `run_id`, `state`, `end_reason`, `attempt`, `tokens`, `turns`, `running_ms`. One info line per stop or run again with the ids. The start-up reset logs one line with the number of runs it put back. The hook logs nothing. No line holds an email, the prompt, the payload, a report part, a step, a tool argument or result, or an adapter's error text beyond the scheduler's scrubbed last error (0006 §7).

### The shared adapter test set

17. **`investigatortest`.**

    ```go
    type Harness struct {
        Runs  *investigator.Runs
        Tools *investigator.Toolset
    }
    func RunConformance(t *testing.T,
        newAdapter func(t *testing.T, h Harness, s Script) investigations.Investigator)
    ```

    A `Script` lists turns, each with its text, its thinking, the tool calls the model makes and its usage. `Fake` is an adapter that plays a script. `RunConformance` builds the harness and each scenario's script, opens the run on `h.Runs` and watches steps through the run's recorder. UC-22 plays a script with a fake `claude` executable that reaches the endpoint over the same `Runs` and `Toolset`, UC-26 with a fake Messages server. The scenarios at least:
    - a final text after tool calls, with `Turn` once per turn with the script's usage and `Final` only on the last, and each call going through `Tools.Call`;
    - several tool calls in one answer, with one `Turn`;
    - `System`, `Prompt` and `Model` reach the model, a tool answer reaches the next turn, and the listing comes from `Tools.Tools`;
    - a refusal by `Turn` (the harness's refusing `Turn` closes the run as the domain does): no later `Turn`, no step recorded after it, and the text so far; `api`: no further request;
    - a deadline and a cancellation in the middle of a turn, answered within 1 second with the context's cause;
    - an unknown tool that is refused while the run goes on;
    - a transport failure with fixed error text holding no script sentinel, and `ErrPermanent` passed through;
    - thinking text never in `Outcome.Text` or `TurnReport.Text`.

## Consequences

**Easier:**

- UC-22 and UC-26 implement one method and pass one test set; budgets, filtering, storage and logs are written once.
- A restart, a retry or a stop never leaves a run `investigating` with nobody working on it for longer than a retry delay, and never loses its recorded spend.
- The report and its evidence are filtered in one place with no exemption, so the `cli` and `api` reports are stored alike.

**Harder:**

- Until UC-22 or UC-26 lands, every alert gets a run that fails at once with `investigator_off`.
- One `Write` per turn, and one more per attempt; at most `INVESTIGATION_CONCURRENCY` runs share the one writer with ingest.
- A model that ignores the format gives a report whose summary says so; the finding then holds the whole answer.
- A retried attempt starts the investigation again: its earlier steps are gone, only their spend stays.
- A step recorded after the last `Turn` of an attempt that the process lost is lost too.
- At most 200 steps per attempt are kept as evidence, and stored arguments are cut to 8,000 characters.
- Trace ids, commit SHAs and entity GUIDs that the tools gave Claude unmasked may be masked in the stored evidence.
- Whether the pinned CLI reports exact usage for each answer is not verified, nor whether its stream shows an answer complete before the CLI acts on it: a `cli` run may spend one unrecorded answer past a refusal. UC-22 checks both, and corrects usage with the final figure.
- A final answer that crosses the token budget is `reported`, not `failed`: a budget is reached only when the run would have to go on.
- The queue-full notification links to an investigation page that UC-23 builds.
