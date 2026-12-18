# 21. Set conventions for the investigator's internal endpoint and tools

Date: 2026-12-15

## Status

Amended by [0023](0023-set-conventions-for-the-company-mcp-proxy.md)

Amends [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) §10 (a third filter function, `Filter`) and [0010](0010-set-conventions-for-document-search.md) §7 (a second way to read text, with the text around a range). Clarifies [0003](0003-investigate-through-a-locked-down-tool-surface.md) §2, §3 and §5 (the endpoint, the cut, what a failed step is), 0012 §10 (the mechanism it leaves to UC-18) and [0014](0014-set-conventions-for-the-public-mcp-endpoint-and-api-keys.md) §3 (its 4 calls in flight are those of public `/mcp`). Applies 0014 §1 and §2, 0014 §7 except where decisions 11 to 13 say otherwise, and [0009](0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md) §2.

## Context

Milestone M3 investigates alerts with Claude. 0003 §2 says that one internal MCP endpoint on `127.0.0.1` serves every investigator tool to the `cli` adapter, that a run authenticates with a random token held in memory, and that the `api` adapter calls the same tools in-process. [UC-18 #35](https://github.com/daniel-vuky/ops-copilot/issues/35) builds it with the document tools. Later tickets add to it: the New Relic tools ([UC-19 #36](https://github.com/daniel-vuky/ops-copilot/issues/36)), the company MCP proxy ([UC-20 #37](https://github.com/daniel-vuky/ops-copilot/issues/37)), runs and reports ([UC-21 #38](https://github.com/daniel-vuky/ops-copilot/issues/38)), and the `cli` and `api` adapters ([UC-22 #39](https://github.com/daniel-vuky/ops-copilot/issues/39), [UC-26 #44](https://github.com/daniel-vuky/ops-copilot/issues/44)).

Open points:

1. what a tool is in code, so that both call paths filter, cut and limit alike;
2. how a run's token is made, checked and ended, and in which order a request on the endpoint is checked;
3. how the port is chosen;
4. how `get_doc` and `search_docs` are filtered when the caller chooses where a part starts. 0012 §10 asks for a window whose edges the caller cannot move, or for text wider than the part with every match that crosses its edge replaced, and leaves the mechanism to this ADR. A search snippet has the same problem: the query decides where it starts and ends, so it can begin just after `password: `.

### Filtering a part

#### Option A: filter text wider than the part, and replace every match that touches it (chosen)

- Pro: nothing stored changes; a new filter rule applies to every document at once; one mechanism serves both tools.
- Con: the filter gets a third function, and each part costs a wider read.

#### Option B: store a filtered copy of every page when it is indexed

- Pro: reads stay simple.
- Con: doubles the stored text (0010 already stores it about three times), every filter change needs a re-index, and offsets in the filtered copy differ from those of search hits and the UI.

#### Option C: fixed parts, each filtered on its own

- Pro: no new filter function.
- Con: a secret on a fixed edge still passes in two halves, or loses the key name that identifies it; a search hit could no longer be opened where it matched.

### Port: an env setting, or any free port (chosen)

A setting can name a public address by mistake or collide with another service. Nobody but the binary's own child process needs the port, so the kernel can choose it.

Daniel asked for this ticket with its open questions settled by the Fable review's recommendations. The decisions below follow that review.

## Decision

### Tools

1. **One tool set, one call path.** The domain package `internal/investigator` holds the tool type, the tool set, runs and tokens. It imports no SDK (0014 §1).
   - A tool declares its name, title, description, JSON input schema, identifier fields, an optional timeout, and a function from the run's information (read-only) and raw JSON arguments to a result.
   - `Toolset.Call(ctx, run, name, arguments)` is the only way to run a tool. The endpoint and, later, the `api` adapter both use it, so checks, limits, filtering and the cut are the same. It refuses arguments over 64 KiB. The tool decodes its arguments strictly: an unknown field, a missing required field, a wrong type or trailing data is refused with a fixed text that never repeats them.
   - The endpoint registers tools with the SDK's raw `Server.AddTool`, and a receiving middleware hands every `tools/call`, whatever its name, to `Toolset.Call`, so the SDK answers no call in its own words. `Toolset.Tools()` lists name, title, description and schema for both adapters.
   - The tool names are fixed at start. UC-19 and UC-20 add their tools to the set. A title, description or schema that does not come from this binary (UC-20) passes the secret filter and a size bound before it is listed.
   - Nothing adds these tools to public `/mcp`: neither `internal/docstools` nor its adapter imports `internal/investigator`. An import test enforces this, and a test lists the tools of both endpoints.
   - A tool only reads (0003 §6). Every tool is announced with `readOnlyHint`.
2. **Results.** A result is either text or one JSON document, never both. `Toolset.Call` then, in this order:
   1. filters the whole result with `ToolOutput` set: `secretfilter.Text` for text, `secretfilter.JSON` with the tool's identifier fields for JSON;
   2. cuts it when it is longer than 32,000 characters (runes): it keeps the first 32,000, moved back to before a `[REDACTED:…]` marker the cut would split, and adds a last line saying that the result was cut at 32,000 characters. The note is outside the 32,000. A JSON document cut this way is no longer JSON; it is sent as text like any other result, and a tool avoids it by paging.

   The answer holds text content only, with no structured content. An error text Claude can act on, which a tool returns as an exported error type, takes the same path as a result. A tool bounds what it reads to at most 4 MiB (0012 §10). A tool that can hold more than one result's worth takes an offset or a page and says where the next part starts (0003 §3).
3. **Outcomes.** A call gives an answer with a text and one outcome:

   | Outcome | When | Text |
   |---|---|---|
   | `ok` | the tool answered | the filtered, cut result |
   | `refused` | unknown tool, bad arguments, or an error Claude can act on | fixed or filtered text |
   | `busy` | no slot, or the timeout passed | "The server is busy; try again" |
   | `cancelled` | the caller's context ended while the run is open | "The call was cancelled" |
   | `ended` | the run ended before or during the call | "This run has ended" |
   | `dropped` | the secret filter failed, in the tool or after it | "The result was dropped because it could not be checked for secrets" |
   | `failed` | any other error, or a panic | "internal error" |

   Every outcome but `ok` is an `isError` result on the endpoint. `dropped` carries nothing of the result. "The step is recorded as failed" (0003 §5) means: the run's recorder gets one step for each call that finishes while the run is open, with the tool name, the arguments, the answer and the duration, and UC-21 stores any outcome but `ok` as a failed step. The arguments pass `secretfilter.JSON` with no exemption first; when that fails, the step holds the fixed text "arguments withheld". An unknown tool name is recorded only as "unknown tool".
4. **Limits.** At most 4 calls run at once across all runs, in a pool of their own, so neither endpoint can starve the other. Each call has one budget, the tool's timeout or 10 seconds, that covers the wait for a slot and the work, as in 0014 §7. A tool that ignores its context keeps its slot until it returns. A panic is recovered inside `Toolset.Call`, so it cannot end the process on either path.
5. **Logs.** One line per call: the run's number, the tool name (or "unknown tool"), the outcome and the duration; for `failed`, also the type of the root cause. Never an argument, a result, a token, a panic value or an error text.

### Runs and the endpoint

6. **Runs and tokens.** `Runs.Open(ctx, RunInfo{ID, ProjectID}, recorder)` opens a run. An id of 0 and a nil recorder are allowed, for the start-up check of 0003 §4. UC-20 reads the project's repositories by `ProjectID` at call time, through its own port.
   - The run ends at `Run.Close` or when `ctx` ends, whichever is first, so a job that forgets `Close` leaves no open run. Ending it removes its token and cancels its calls in flight. Whether a finishing call is recorded or answers `ended` is decided under the run's lock, which also serialises the recorder: once `Close` has returned, no step is recorded. `Close` is idempotent.
   - A run has no token until `Run.IssueToken` is called, which the `api` adapter never needs to; a second call, or a call after the run ended, is an error. The token is 32 random bytes, base64url (`auth.NewToken`). The process keeps only its SHA-256 hash, in memory, as the key of the run; the token is handed out once. Nothing is written to the database or the log, and a restart forgets every token.
   - OAuth access tokens, API keys and webhook tokens are never looked up there, so they are refused like any unknown value; and a run token is an unknown credential on public `/mcp`.
7. **Listener.** The endpoint listens on `127.0.0.1` with port 0, so the kernel picks a free port; there is no setting. Its URL, `http://127.0.0.1:<port>/mcp`, comes from the listener. The listener is opened before the public one, and a failure stops the start. It is a separate `http.Server` with its own handler and its own readiness, never the one of `/healthz`; the public router has no route to it. It serves in both modes; with no token issued, every request is refused.
   - When the process stops, every open run is ended first, and no new one opens; then the server drains, beside the public server and the scheduler.
8. **Order of checks on a request.**
   1. The read deadline of 0009 §2 with `n` = 64 KiB, and no drain.
   2. The path is exactly `/mcp`, else 404.
   3. `Host` is exactly `127.0.0.1:<port>`, and `Origin` is absent or exactly `http://127.0.0.1:<port>`, else 403. No browser is a client of this endpoint, so this stops DNS rebinding and cross-site requests. The SDK's own localhost protection stays on.
   4. Exactly one `Authorization: Bearer <token>` of an open run, else 401 with `WWW-Authenticate: Bearer` and a fixed body. `x-api-key` and the query string are never read. There is no refusal limit: only processes in the same container can connect, and a token has 256 random bits.
   5. The batch refusal and the 64 KiB body bound of 0014 §2, then the SDK, which never sees `Authorization`, `X-Api-Key` or `Cookie`.

   Every answer is `Cache-Control: no-store`. A refusal of steps 2 to 4 logs one warning with its status only, never the path, the `Host` or a header value. A panic outside a tool call is recovered and logged with its type and a stack without argument words. The SDK is configured as in 0014 §2 but for the localhost protection, and with `SetCacheable` giving a TTL of 0 and the scope `private`. The parts both endpoints need (the no-store writer, the batch peek, the panic recovery) move to one shared platform adapter, `internal/platform/adapters/mcphttp`; public `/mcp` behaves as before.

### Document tools

9. **`secretfilter.Filter` (amends 0012 §10).** `Filter(s string, o Options) (*View, error)` filters `s` as `Text` does and keeps where each match was. `View.Slice(start, end)` returns the output for those bytes of `s`; a match that overlaps the range, however little, appears as its whole marker. A range outside `s` or not at character boundaries is an error. So two slices that meet inside a secret both show the marker and neither shows a piece of it. `View.Masked(pos)` says whether a byte lies in a match. Errors are those of 0012 §12.
10. **Text around a range (amends 0010 §7).** `knowledge` gains a read that returns, for a range between two positions of a document, its text with up to `margin` bytes before it and after it, across pages joined by a line break, and where the range lies in it. The store selects only the bytes it needs, so no whole page row is copied into the Go heap; SQLite still reads the row, one at a time. Only the investigator's tools use it; the UI and public `/mcp` read as before. The margin is 64 KiB on each side.
11. **Both tools answer JSON** (decision 2), with the members the structured content of 0014 §7 has. The filter then reads each string on its own, so a name, a title or an excerpt that ends in `password="` cannot mask the positions or the strings after it. They come from a type of their own in `internal/docstools`, not a mode of the public tools, so an unfiltered tool cannot be given to the investigator.
    - The document's name and each title are filtered before they are cut. A title at its storage limit (1,000 bytes, 0010 §1) is shown without its last run of non-space characters, since the cut may have split a secret.
12. **`get_doc`** takes the inputs and follows the part rule of 0014 §7, with three differences:
    - The text is a slice of the part filtered with its margins. The tool compares the part in both reads; if the document changed between them, the answer is that it is still being processed.
    - Markers and JSON escapes can make the text longer than the part. The part then ends at the last character at which its JSON form stays within 25,000 characters, so the next start is always the first byte not shown. The JSON form of the section list is kept within 4,000 characters, and `more_sections` counts the rest; that of the name within 600, so an answer stays within 30,000. A heading inside the part that starts in a match is left out.
    - A start inside a character is moved back by the tool to the start of that character instead of refused, so offsets do not show where the characters of a masked text begin.

    Positions stay those of the stored text.
13. **`search_docs`** takes the inputs of 0014 §7. The snippet FTS5 makes is never shown, because its edges follow the query. For each hit, the tool reads the hit's chunk with its margins, takes its slice, folds it (0010 §3) and filters it again, since folding can turn full-width letters into a key name. The excerpt is at most 600 characters of that, again a slice, around the first place where the first marked word of the FTS5 snippet stands, or from the start when it is not there. A hit whose document is gone since the search is left out. The JSON form of a name and of a section title is cut to 300 characters and that of an excerpt to 800, so 20 hits stay within 30,000.

## Consequences

**Easier:**

- UC-19 and UC-20 add a tool by declaring it; filter, cut, limits, logs and outcomes come with it.
- UC-21 gets every step with its outcome from one recorder, in both modes, with nothing unfiltered in it.
- A secret cannot be read in two halves by choosing offsets, nor through a search snippet.
- The internal port cannot be exposed by a setting.

**Harder:**

- A match longer than the 64 KiB margin is seen only in part: an unclosed quoted value under a secret-named key, a cookie or bracket line over 64 KiB, a private key with no end line, or one run of random characters that long. The entropy rule still covers the last two.
- A query that finds a hit shows that its words are in the library, masked or not: one whole word at a time, or one character at a time for CJK text, which is indexed by character.
- The length in bytes of a masked text can be worked out from the positions.
- A key name in full-width letters is masked in a search excerpt, which is folded, but not in `get_doc`, which shows the stored text. This is a limit of the filter's patterns (0013 §7).
- The filter runs twice on document text.
- Text in a JSON answer carries escapes (`\n`, `\"`), which cost some tokens.
- Each search filters up to 20 windows of about 132 KiB, and for each of them SQLite reads the whole page row. Up to 8 tool calls now run at once, 4 on each endpoint, each holding at most one page row in SQLite; the internal `get_doc` loads a whole page row as the public one does, until [SU-34 #83](https://github.com/daniel-vuky/ops-copilot/issues/83).
- The port changes at every start, so UC-22 writes the MCP config for each run. It passes the token by environment, never on a command line.
- Whether the pinned Claude CLI sends an `Origin` header is not verified; UC-22 checks it.
- Two endpoints share `mcphttp`, so a change there is reviewed for both.
