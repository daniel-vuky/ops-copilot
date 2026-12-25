# 29. Set conventions for the cli investigator and the read-only root

Date: 2026-12-25

## Status

Accepted

Amends:

- [0003](0003-investigate-through-a-locked-down-tool-surface.md) §4: the CLI process gets one more variable, `TMPDIR` (decision 3); "its only writable mount" is read as decision 9 says; "after each run" means the run's own directory at once, and the rest as soon as no CLI runs (decision 4).
- [0024](0024-set-conventions-for-investigation-runs.md) decision 2: an adapter may also have a start-up check (decision 6), `Final` is false for an answer with no tool call that the CLI follows with another (decision 5), and the adapter logs what decisions 4 and 5 say. Decisions 3 and 12.1: runs wait for the check, and `investigator_off` also covers a disabled investigator (decision 7). Decision 12.5: after the end `Write`, a `Write` of its own may queue an admin notice (decision 8).
- [0005](0005-set-conventions-for-the-sqlite-store.md) decision 1 and [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §3: both pools keep SQLite's temporary files in memory (decision 11).
- [0028](0028-set-conventions-for-the-host-install-and-the-updater.md) decision 1: one more directory, `claude/` (decision 9). Its Consequences: the `cli` start-up check no longer counts against the 60 s.

Answers the points that [0021](0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md) Consequences and 0024 Consequences leave to UC-22 (Context). Applies 0001 §1 and §15, [0017](0017-set-conventions-for-notifications.md) decisions 8, 10 and 14, [0019](0019-set-conventions-for-the-server-configuration-view.md) decisions 1 and 3, [0023](0023-set-conventions-for-the-company-mcp-proxy.md) decisions 3 and 4, [0025](0025-set-conventions-for-daily-backups.md) decision 4 and 0028 decisions 2 and 3 without changing them.

## Context

[UC-22 #39](https://github.com/daniel-vuky/ops-copilot/issues/39) adds the `cli` adapter of the `Investigator` port of 0024. 0003 §4 says how the CLI is locked down, and 0024 decision 2 what an adapter does. They leave open which flags do it, how the stream is read, where the start-up check runs and what waits for it, who is told what, and what the container needs.

The pinned CLI, Claude Code 2.1.326, was run in the `ops-copilot-cli` image with no network, against a fake Anthropic API and a fake MCP server. It showed:

1. **It does not start without a writable temporary directory.** On a read-only root it exits with `EROFS: read-only file system, mkdir '/tmp/claude-65532'`. `TMPDIR` in its environment moves that directory. The same setting given through `--settings` is read too late.
2. **It reports its tools before it asks the model.** The stream's first event, `system` `init`, lists the tools, the MCP servers with their state, and the CLI version. The first request to the API follows some 10 ms later. The event comes with no credential too, and never before the prompt is sent.
3. **It runs a tool call as soon as that call's block is complete**, while the rest of the answer still streams. So a call can run before the answer's usage is known.
4. **The usage in its `assistant` events is not final** (`output_tokens` is the figure of the start of the answer). With `--include-partial-messages` the stream also carries the API's own events, and `message_delta` holds the final figure of each answer. The last event, `result`, holds the totals per model.
5. **A credential that no longer works is a typed field.** The `assistant` event carries `error: "authentication_failed"`, at once when there is no credential. When the API refuses the credential, the CLI may first try 10 more times over 180 s, with a `system` `api_retry` event that carries the same `error` before each try, the first after 0.2 s.
6. **An `@` in the prompt reads files.** With no built-in tool and `--permission-mode dontAsk`, a prompt that holds `@<path>` still made the CLI read that file, or list that directory, and send it to the model: its own credential file, `/etc/passwd`, a file in the working directory. The path may be absolute, relative, start with `~`, be quoted, carry `#L1-2`, or stand inside a JSON string, which is how an alert reaches the prompt. `--disallowed-tools Read` did not stop it. The setting `"permissions": {"deny": ["Read"]}` stopped every form. The `init` event does not show the difference.
7. It sends no `Origin` header, so the check of 0021 §8 stands. Before `initialize` it probes with a `server/discover` request.
8. A `CLAUDE.md`, a `settings.json` with a hook, a `.mcp.json` and an MCP server in `.claude.json`, planted in every place it looks, had no effect with the flags of decision 2. A `managed-settings.json` under `/etc/claude-code` is still read. In the container the root is read-only and belongs to root, so nothing in it can put one there.
9. No transcript is written under `--no-session-persistence`. It still writes other files in its configuration directory: `.claude.json`, which does not grow with the runs, `backups/`, `plugins/`, `sessions/` and, unless told not to, `telemetry/`.

A read-only root also breaks the store: SQLite then has nowhere to spill a statement journal, and deleting or indexing a large document fails, and so does a large sort on a reader ([SU-26 #74](https://github.com/daniel-vuky/ops-copilot/issues/74)). The compose file serves both images (0028 decision 3), so this ticket has to settle it.

### Where the CLI's temporary files go

- **Option A: `TMPDIR` in the credential directory (chosen).** One writable mount, as 0003 §4 wants, at the price of a fifth variable that holds no secret.
- **Option B: a tmpfs at `/tmp`.** Keeps the four variables, but adds a second writable place, in the memory of an 8 GB host.
- **Option C: `/tmp` as a symlink into the credential directory, in the image.** Changes neither list, but hides the change from whoever reads the environment, and moves the temporary files of every other program too.

### Where the start-up check runs

- **Option A: beside the server, with runs waiting for it (chosen).** `/healthz` does not wait for a Node process, so a slow or broken CLI cannot make the updater roll back a good image (0028, Consequences). Documents, alerts and CVEs keep working.
- **Option B: before the public port opens.** No waiting state, but the internal endpoint would have to serve before the rest of the start-up is done, and a CLI that hangs would delay the start.

Daniel left the choices of this ticket to the Fable review, in advance.

## Decision

### The adapter

1. **Package.** `internal/investigations/adapters/claudecli`. It imports no SDK. It holds, as constants, the CLI version, the flags of decision 2, the program `/usr/local/bin/claude`, the home `/home/ops-copilot`, the credential directory `/home/ops-copilot/.claude` and the server name `ops`. None of them is a setting; the constructor takes them, so a test can point it at a fake. A test compares the version with `build/image/claude-cli/package.json`, so a version bump changes both and is reviewed (0003, Consequences).
2. **The command.** One child for each attempt, started with exactly these arguments:

   | Argument | Why |
   |---|---|
   | `-p`, `--output-format stream-json`, `--verbose`, `--include-partial-messages` | headless, with every event and the exact usage |
   | `--model <MODEL>`, `--system-prompt <System>` | the request; `System` is fixed text and holds no secret |
   | `--tools ""` | no built-in tool |
   | `--allowed-tools <names>` | the tools `Toolset.Tools` lists for the run, each as `mcp__ops__<name>`, comma-separated |
   | `--permission-mode dontAsk` | anything not allowed is refused, never asked |
   | `--strict-mcp-config`, `--mcp-config <JSON>` | one server, `ops`, of type `http`, with the endpoint's URL and the header `Authorization: Bearer ${OPS_COPILOT_RUN_TOKEN}`; the CLI fills in the token, so it is on no command line |
   | `--setting-sources ""` | no user, project or local settings, and no `CLAUDE.md` |
   | `--settings <JSON>` | the constant below: no telemetry or other traffic the run does not need, every tool sent to the model at once, and no file read for an `@` in the prompt (Context 6) |
   | `--disable-slash-commands`, `--no-session-persistence` | no skills or commands; no transcript |

   ```json
   {"env":{"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1","DISABLE_TELEMETRY":"1","ENABLE_TOOL_SEARCH":"false"},"permissions":{"deny":["Read"]}}
   ```

   `Prompt` goes to its standard input, which is then closed. The CLI is its own process group; the adapter ends it with SIGKILL to the group and always waits for it, at most 1 s longer for a pipe that something else holds open. `Limits` is not used: `Turn` decides.
3. **The environment (amends 0003 §4)** is exactly `HOME`, `PATH` (the constant `/usr/local/bin:/usr/bin:/bin`), `CLAUDE_CONFIG_DIR` (the credential directory), `OPS_COPILOT_RUN_TOKEN` and `TMPDIR`. The variables of a proxy are not passed on: they can hold a password.
4. **The run's directory.** For each child the adapter makes `run-<16 hex>` with mode `0700` in the credential directory, with `tmp` (its `TMPDIR`) and `work` (its empty working directory) inside.
   - After the child has ended the adapter removes that directory. When no other child runs, it then removes everything in the credential directory but `.credentials.json` and `.claude.json`; while one does, the last one to end does it. The same sweep runs before the start-up check. A run's directory is made, and its child started, only while no sweep runs.
   - The sweep follows no symlink out of the credential directory. A failure to remove something is one warning of fixed text with the kind of the error, and does not change the run's result.
5. **Reading the stream.** One JSON object a line, at most 8 MiB; a longer line, or one that is not an object, ends the run as a failure. Unknown events are ignored.
   - **`init` first.** Any `assistant` or `stream_event` before an `init`, a tool whose name does not start with `mcp__ops__`, a server other than `ops`, or a CLI version other than the pinned one is a **broken lock**: the adapter kills the child at once and returns the typed error of decision 6 with the reason `lock_broken`. Every `init` is checked, not only the first. When `ops` is not `connected`, or lists no tool, the child is killed too, and the error is one a retry can help. `init` also names sub-agents and built-in plug-ins; they are not tools, and with no built-in tool nothing can start them. A broken lock is logged with its kind (`order`, `tool`, `server` or `version`) and never with a name the CLI reported. The run service then disables the investigator (decision 7), whichever case of 0024 decision 12.5 ends the attempt, since every later run would meet it too.
   - **An answer** is the blocks of one message id. It is complete at `message_stop`, or, when the CLI got it without streaming, at the first event of another message or the `result`. Its usage is that of `message_start` with the figures of `message_delta` over it, else that of its last `assistant` event. An `assistant` event with an `error` is never an answer: no `Turn`, and its text is never in `Text`.
   - **`Turn`** is called when an answer that holds a tool call is complete. An answer without one waits: when the CLI goes on to another answer it is reported as not final; at the `result` it is reported as final. That last `Turn` also carries the difference between the totals of `result`, over all models, and what was reported before; a negative difference counts as 0.
   - The run succeeds only with a `result` of subtype `success` that is not an error, after a final answer. After the final `Turn` the adapter gives the CLI at most 2 s to exit, then kills it; the outcome stays the one of the `result`.
   - An `assistant` event with the error `authentication_failed` or `oauth_org_not_allowed` ends the run with `ErrCredentialExpired`, a missing credential included: the remedy is the same. So does the second `api_retry` event in a row with one of these errors, so a run does not wait 180 s for it. Every other failure is an error of fixed text, with the exit status at most. Standard error is read and thrown away. No log line holds it, the token or the prompt.

### The start-up check

6. **Who runs it (amends 0024 decision 2).** An adapter may implement `Checker`:

   ```go
   type Checker interface {
       Check(ctx context.Context, req Request) error
   }
   ```

   The run service runs it once, as one of the processes beside the server. That process returns only when its context ends, as in 0023 decision 4, because the end of one ends them all. The internal endpoint has listened since before the server started, so a connection made before it accepts just waits.
   - The run service calls `Check` up to 3 times, 5 s apart, each with a limit of 20 s and a new run with id 0 and no recorder (0021 §6), since a run hands out its token once. The request holds the model, fixed texts and no `Turn`. An error wrapping `ErrPermanent` ends it at once.
   - `internal/investigations` has a typed error for a failed check, wrapping `ErrPermanent`, with one of the reasons `lock_broken`, `runs_as_root`, `root_writable` and `cli_not_started`. Any other error that is left after the third try counts as `cli_not_started`.
   - For the `cli` adapter, `Check` sweeps (decision 4), checks that the process is not root and that `/` is mounted read-only (`statfs`, since a failed write looks the same for a user with no right to it), starts the CLI as for a run, checks `init` and kills it. A `claude` that cannot be executed is not tried again.
   - The child of the check gets an empty directory inside the run's as `CLAUDE_CONFIG_DIR`. It then has no credential, sends the model nothing, and cannot be killed in the middle of renewing one. `init` comes all the same.
   - One fixed line says how it ended: `investigations: investigator ready`, or the warning `investigations: investigator disabled` with the reason.
7. **State (amends 0024 decisions 3 and 12.1).** The investigator is `off` (none in this binary), `checking`, `ready` or `disabled`. The run service answers it for the Sidebar (UC-25); an adapter with no `Checker` is `ready` from the start.
   - A run job waits while the state is `checking`, before its first `Write` (0024 decision 12.1), so waiting spends no budget. When the job's context ends while it waits, the handler returns the context's error with no `Write`: a stop then ends the run through the failure hook, a shutdown through the next start.
   - A failed check, or a broken lock on a run, makes it `disabled` until the restart. Each run then fails at its next attempt with `investigator_off`, as with no investigator. The run that met the broken lock fails with `investigator_failed`. The sentence of the Investigations screen for `investigator_off` becomes `Failed: the investigator is off or disabled on this server.`
   - A check cut off by the shutdown changes nothing and tells nobody.
   - The mode on the Investigations screen stays the one of 0027 decision 11.
8. **What admins are told.** Two notifications of kind `admin` (0017 decision 8), to `ADMIN_EMAILS` and Chat, with no project, no severity and the link `/settings`. Their text is fixed and names no file, because the sanitiser takes a dotted name for a link (0017 decision 14).

   | When | Title | Summary |
   |---|---|---|
   | the state becomes `disabled` | `Investigations are disabled` | `Alerts are still received, but not investigated, until Ops Copilot restarts and its check of the Claude CLI passes. Reason: <reason>.` |
   | a run ends with `credential_expired` | `The Claude CLI must sign in again` | `The Claude CLI has no working credential, so investigations fail. An admin must sign it in, as the deployment notes describe. No restart is needed.` |

   | Reason | Text |
   |---|---|
   | `lock_broken` | `the CLI did not keep to the read-only tools, or is not the pinned version` |
   | `runs_as_root` | `the process runs as root` |
   | `root_writable` | `the root file system is writable; run the installer again, then recreate the container` |
   | `cli_not_started` | `the CLI did not start, or did not reach the internal tools` |

   - Each is queued in a `Write` of its own, the second one after the `Write` that ends the run, so a failure to queue it changes no run. Such a failure is logged.
   - The first is sent once for each start. The second is sent again only after the model has answered a run since, or after a restart. Its mark is in memory: taken under a lock before the `Write`, given back when that fails.

### The container

9. **The compose file (applies 0028 decision 3).** `read_only: true`, and a bind mount of `./claude` at `/home/ops-copilot/.claude` that Docker does not make by itself. Both apply to both images and are harmless for the `api` one, which never uses the directory.
   - 0003 §4 calls the credential directory "its only writable mount". The CLI and the server share one container and one user, so `/data` is writable too, and so is Docker's own `/dev/shm`. The clause is read as: the credential directory is the only writable mount made for the CLI. What keeps the CLI out of `/data` and away from its own credential is that it has no tool that opens a file, and that the deny rule of decision 2 stops the reads its prompt could ask for.
   - `install.sh` makes `claude/` in the install directory as it makes `data/`: `65532:65532`, mode `0700`, never through a symlink. It is not part of the daily backup.
   - A host whose compose file is older has a writable root and no mount. There the check fails with `root_writable`, while everything else works.
10. **Signing in.** The admin runs this on the host:

    ```sh
    docker exec -it ops-copilot env -i HOME=/home/ops-copilot PATH=/usr/local/bin:/usr/bin:/bin CLAUDE_CONFIG_DIR=/home/ops-copilot/.claude TMPDIR=/home/ops-copilot/.claude claude auth login
    ```

    `env -i` keeps the server's secrets, which `docker exec` would hand over, from the CLI (0003 §4). No restart is needed: the next run uses the new credential.
11. **SQLite's temporary files (amends 0005 decision 1).** Both pools are opened with `temp_store(MEMORY)`. The backup's connection stays as 0025 decision 4 says: `VACUUM INTO` was seen to need no temporary file.
12. **Checks.** The shared adapter test set runs against the adapter with a fake `claude` that reaches the real endpoint. `make smoke-images` starts both images as the compose file does, with a read-only root, and the `cli` image once more with no network and `INVESTIGATOR=cli`, where it waits for the `ready` line of decision 6. Two more checks need code that the binary should not carry, so `make smoke-images` compiles them as Go test binaries in the toolchain and runs them inside the images, with a read-only root, no network and only the mounts of decision 9 writable. They work only in those mounts, never in a temporary directory of the test, and are skipped unless the smoke sets a variable:
    - **In both images,** the store indexes and deletes a document of 26,000 chunks.
    - **In the `cli` image,** the adapter itself plays a run with the real CLI against a fake Messages API on loopback and the real internal endpoint. Its prompt names a planted file and a directory by `@` in every form of Context 6. It fails when a request holds the file's text or a listing, and also when no request reaches the fake API or the run does not end with its report. The smoke mounts a `managed-settings.json` at `/etc/claude-code`, whose `env` names the fake API and a made-up key, so the adapter and the environment it gives the CLI are the real ones. Nothing else would show a CLI that reads them again after a version bump.

### Settings

13. **The Investigator row (applies 0019 decision 1)** sits between "Admins" and "Model". `GET /api/settings/server` gains `investigator`: `{"mode", "cli_version"}`, where `mode` is `cli`, `api` or `off` as in 0027 decision 11, and `cli_version` is the pinned version in `cli` mode, else `null`. The panel shows `cli · claude -p, Claude Code <version>`, or `Off`.

## Consequences

**Easier:**

- Alerts are investigated by Claude on the POC host.
- A CLI that gains a tool, loses a flag or changes version is caught at the start, and again on every run, before the model has answered.
- An alert cannot make the CLI read a file for the model.
- The root file system is read-only for both images, so nothing in the container can change the binary or the CLI, or leave a file outside three known places.
- Large documents can be indexed and deleted under that root.

**Harder:**

- Hosts must run `install.sh` again, then `docker compose up -d`, and sign the CLI in once.
- On a host that reaches the internet only through a proxy, `cli` mode does not work.
- When the check fails, or a run finds the lock broken, investigations stay off until a restart, even when the cause was a passing one.
- A tool call of an answer that `Turn` refuses may already have run, because the CLI starts calls while the answer streams. It read only. A call that finished before the refusal is kept as a step; one still in flight answers `ended` and leaves none.
- A run that ends without a `result` keeps the usage of its answers, but not the corrections.
- The lock on file reads rests on one setting of the CLI, which only the smoke test of decision 12 watches.
- The start-up check does not see whether the credential works. The first run does.
- Ending a run in the middle of a renewal of the credential can lose it. Then the admin signs in again.
- Up to `INVESTIGATION_CONCURRENCY` CLI processes run at once, with no memory limit of their own, and each may hold a line of 8 MiB in the server's memory.
- Sorts, statement journals and the index builds of a migration are held in memory. Deleting 26,000 chunks took about 11 to 21 MB.
- The credential file is on the host unencrypted, as the CLI keeps it, readable by root and uid 65532.
- A sweep during `claude auth login` can remove a file the login still needs. Then the admin signs in again.
- That the CLI renews its credential inside this container, and what it reports when the renewal is refused, is known only from its code: no real credential was used. The first weeks on the POC host will show it.
- Organisation-managed settings that Anthropic serves to an account still apply. The POC account is personal and has none.
