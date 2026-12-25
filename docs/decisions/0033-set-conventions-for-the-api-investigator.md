# 33. Set conventions for the api investigator

Date: 2026-12-25

## Status

Accepted

Amends [0024](0024-set-conventions-for-investigation-runs.md) §2 (the `api` adapter logs one warning when a request or an answer ends the attempt with an error; `Final` is false for an answer with no tool call that ends the attempt with an error; the text of a refused answer is not part of `Text`) and §3 (`INVESTIGATOR=api` now has an adapter and needs a key). Applies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §1, [0003](0003-investigate-through-a-locked-down-tool-surface.md) §1, §2, §3, §5 and §9, [0004](0004-settle-open-points-in-adrs-0001-0003.md) §6, [0019](0019-set-conventions-for-the-server-configuration-view.md) §3, [0021](0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md) §1 to §6, 0024 §1, §2, §12 and §17 and [0029](0029-set-conventions-for-the-cli-investigator-and-the-read-only-root.md) §7 without changing them. Completes 0029 §13 (the text of the Investigator row in `api` mode).

## Context

[UC-26 #44](https://github.com/daniel-vuky/ops-copilot/issues/44) adds the second adapter of 0003 §1: the tool loop in this process, with the Anthropic Go SDK and a company API key. The port, the budgets, the filter, the report and the shared test set exist (0024), as do the tools (0021 to 0023). Open points:

1. which part of the SDK is used, and what it may read or send by itself;
2. the request: output limit, thinking, prompt caching;
3. what each way an answer can end means for the run;
4. which failures are tried again, by whom, and what an operator sees of them;
5. how the key is configured.

Daniel left the choices of this ticket to the Fable review, in advance (2026-12-25).

Seen in the source of `github.com/anthropics/anthropic-sdk-go/v2` v2.27.0 and with a fake server; no request was made to the real API:

- `NewClient` reads the base URL, credentials, profiles and extra headers from the environment and from files. `NewMessageService` takes only the options it is given, but its tracing still reads `ANTHROPIC_OPEN_TELEMETRY*` unless an option turns it off.
- The error text of the SDK holds the API's own message.
- An answer that is a redirect, is not an event stream, or stops half-way ends the stream with no error.
- It waits as long as a `Retry-After` header says, with no upper bound, until the context ends. It never repeats a request once the stream has begun.
- `Message.Accumulate` replaces a tool input that is not valid JSON by `{}`, so it cannot be seen on the finished message.
- A stream that is idle for 5 minutes fails with an error wrapping `context.DeadlineExceeded`, although our context is alive.
- The key goes out as `Authorization: Bearer`.

### Option A: the SDK's Messages API, streamed, with a loop of our own (chosen)

- Pro: `Turn` decides after each answer and before its tool calls run (0024 §2); no beta feature.
- Con: about a page of loop to own and test.

### Option B: the SDK's tool runner

- Pro: the loop is written.
- Con: a beta; it starts the calls of an answer itself, so `Turn` would come too late or from inside a hook.

### Option C: plain HTTP, with no SDK

- Pro: no new module, and full control of errors and retries.
- Con: 0003 §1 names the SDK; the event stream and the retries would be ours to keep.

## Decision

### The adapter

1. **Package.** `internal/investigations/adapters/anthropicapi`, the only package that imports the SDK; `internal/archtest` enforces it. The module is `github.com/anthropics/anthropic-sdk-go/v2`, pinned at v2.27.0. Of the SDK it uses the Messages service, its types and its options, and no beta.
2. **The client** is built with `NewMessageService` and explicit options, so nothing of it comes from the environment:
   - The base URL is the constant `https://api.anthropic.com`. Only this package's tests can change it.
   - The HTTP client is our own: a clone of the default transport, so the proxy variables of the host apply, as for Google Chat and OSV (0017 §5, 0020 §5); no redirect followed; verified TLS; at most 2 minutes until the response headers.
   - A response body is read up to 16 MiB, counted after decompression; a longer one fails the request.
   - `User-Agent` is `ops-copilot/<version>`. The SDK also sends its version, the Go version, the operating system and the architecture. Its tracing is turned off by an option.
   - At most 2 retries by the SDK, before the stream begins: connection errors, 408, 409, 429 and 5xx, or what the API's `x-should-retry` header says, which wins. Its waits end with the context, so the run's time budget bounds them.
   - A stream that sends nothing for 5 minutes fails. This limit and the number of retries are passed as options, not left to the SDK's defaults.
3. **The key** is `ANTHROPIC_API_KEY`: `sk-ant-` and 20 to 500 letters, digits, `_` or `-`. A key that starts with `sk-ant-oat` or `sk-ant-admin` is refused: the first belongs to a person's subscription, the second manages an organisation. It is a `config.Secret`, revealed only to build the adapter.
   - It is required when `INVESTIGATOR` is `api`; without it the start stops with a `VarError`. In another mode it is checked when set, and not used.
   - The Claude CLI never gets it (0029 §3). The server configuration view gets no row for it.

### The request

4. **What is sent**: `MODEL`, `max_tokens` 32,000, the system text, the tools and the messages, streamed. `thinking` and `effort` are left out, so every model runs with its own default, and no sampling parameter is sent. There is no server tool, no beta header and no fallback model: 0003 §1 says the model is `MODEL`.
   - The tools are listed once for a run, in the order of `Toolset.Tools`, each with its name, description and input schema as listed.
   - The history only grows. An answer goes back as it came, thinking blocks and their signatures included; nothing sent before is changed.
5. **Prompt caching (0003 §9).** Two breakpoints with the default lifetime of 5 minutes: one on the system block, so runs share the tools and the system text, and the automatic one of the request, which follows the end of the history.
6. **Usage** is what the API reports for each complete answer: input, cache writes, cache reads and output, one `Turn` for each answer. An answer that is not complete is not reported, so its tokens are not in the budget.

### The loop

7. **Tool calls** of one answer run one after another, in their order, through `Toolset.Call`, after `Turn` has accepted the answer. So a run holds at most one of the 4 slots (0021 §4). Their results go back in one message, each with its text and whether it is an error. When the context has ended, or a call answers `ended`, no further call and no further request is made.
8. **How an answer ends.** An answer is complete when the stream gave `message_stop`. Then:

   | Stop reason | What follows |
   |---|---|
   | `tool_use` | `Turn`, the calls, the next request |
   | `end_turn`, `stop_sequence` | the final `Turn`; the run is done |
   | `max_tokens`, `model_context_window_exceeded`, with text and no tool call | the final `Turn`; the cut text is the answer |
   | the same, with a tool call or with no text | `Turn`, not final; no call is run, since the last one may be cut; then an error |
   | `refusal` | `Turn`, not final, without the text of the refused answer; then an error wrapping `ErrPermanent` |
   | any other | `Turn`, not final; then an error |

   An answer with the stop reason `tool_use` and no tool call, or a call whose input is not a JSON object, is an error too, after a `Turn` that is not final. The adapter checks the input as it was streamed. An input streamed as no text is the empty object.
   - Text counts as the text so far (0024 §2) as soon as it is streamed, whether or not its answer completes, as the `cli` adapter's does. Only the text of a refused answer is dropped.
   - When `Turn` refuses, in any row, the adapter returns the text so far with an error wrapping `Turn`'s.
   - When a call answers `ended` while the context has not ended, the error is a fixed one that a retry can help; the handler goes by the run (0024 §12.5).

### Failures

9. **Errors** have fixed texts and wrap nothing of the SDK's.
   - Any 4xx but 408, 409 and 429 wraps `ErrPermanent`: the same request would fail again.
   - 408, 409, 429, 5xx, an error event in the stream, a connection error, a body over the limit, a redirect, an answer that is not an event stream and a stream without `message_stop` do not: the job tries again (0024 §11).
   - The errors of decision 8 do not wrap `ErrPermanent`, except the refusal's.
   - Whether the context ended is read from the context, and the error then wraps `context.Cause(ctx)`. A deadline error of the SDK or the transport while the context is alive is a connection error.
   - `ErrCredentialExpired` stays the CLI's, because its notice tells an admin to sign the CLI in (0029 §8).
10. **Logs (amends 0024 §2).** One warning, `investigations: the Anthropic API request failed`, for each request that ends the attempt, and for each answer that ends it with an error: the run's id, a kind from a fixed list (`status`, `stream`, `connection`, `too_large`, `not_a_stream`, `incomplete`, `refusal`, `cut` or `unexpected`), the status, the API's error type when it is one this code knows, else `other`, the category of a refusal in the same way, and the request id when it is `req_` and 1 to 64 letters or digits. Never the API's message, the key, or anything of the request or the answer. Nothing is logged when the context ended or `Turn` refused.

### Around it

11. **State.** The adapter has no `Checker`, so it is `ready` from the start (0029 §7). Nothing calls the API before the first run, so a wrong key shows there: the run fails with `investigator_failed`, its recipients are told (0030 §1), and the log says 401.
12. **Settings (0029 §13).** The Investigator row shows `api · Anthropic Go SDK`. The answer of the route does not change.
13. **Tests.** The shared test set runs with a fake Messages server that speaks the event stream over HTTP, so the real SDK is under test. Beside it: every row of decision 8 and every class of decision 9, with a sentinel in the API's message that must appear in no error and no log line; the variables of the SDK set in the environment, with no effect; the request bodies of a run, each one starting with the messages of the one before it; both breakpoints; a cut answer with no text; a context that ends in the middle of a stream; an input that is not an object as streamed; a call with no arguments, which runs with `{}`; a request id of the wrong form or length, which is not logged. `make smoke-images` starts the `ops-copilot` image once with `INVESTIGATOR=api`, a key that is visibly made up and no network, and waits for `/healthz`.

## Consequences

**Easier:**

- Going to production is an image, `INVESTIGATOR` and a key. No code changes, no sign-in, no Node.
- Both adapters give the domain the same turns, text and errors, checked by one test set.
- An operator can tell a revoked key, a limit and an outage apart from the log.

**Harder:**

- Alerts, documents, New Relic data and company code go to the Anthropic API under the company's contract.
- The SDK brings 16 indirect modules, OpenTelemetry's API among them, and about 4 MB to a binary of 21 MB.
- Nothing was tried against the real API or with a real key. The first run will show a difference, if there is one.
- A tool schema of the company MCP that the API does not accept fails every run with 400 until that tool leaves `COMPANY_MCP_TOOLS`.
- What a model writes between its tool calls may come back as hidden thinking. A run that reaches its budget early can then have an empty partial finding.
- A model may refuse an alert that reads like an attack. The run then fails, with no second model.
- Tokens of an interrupted answer are billed but not counted. A long `Retry-After` uses up the run's time.
- An answer cut at 32,000 tokens is reported as it is; its summary then says it was not in the report format.
- The CLI may run the same model at another effort than the API's default, so a `cli` report is not an exact preview of an `api` one.
- The API can serve a refused request with another model (a beta). Using it needs a new ADR, since 0003 §1 fixes the model.
- Calls run one at a time, so an answer with several slow queries takes their sum.
- An SDK upgrade can change retries, headers or the stream, so a version bump is a reviewed change.
