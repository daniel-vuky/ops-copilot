# 23. Set conventions for the company MCP proxy

Date: 2026-12-16

## Status

Accepted

Clarifies [0003](0003-investigate-through-a-locked-down-tool-surface.md) §3 (how the tool and repository checks are made). Amends [0021](0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md) §1 (a tool's definition may come from a source that is asked at listing time, for one run, and may not offer it; the endpoint answers `tools/list` from the tool set and registers no tool with the SDK). Applies 0021 §2 to §8, [0014](0014-set-conventions-for-the-public-mcp-endpoint-and-api-keys.md) §1 and [0019](0019-set-conventions-for-the-server-configuration-view.md) §3 without changing them.

## Context

An investigation reads code only through the company's MCP server, which is reached with a static token. [UC-20 #37](https://github.com/daniel-vuky/ops-copilot/issues/37) adds the proxy to the tool set of 0021. 0003 §3 gives the rules: only the tools named in `COMPANY_MCP_TOOLS`, only for the repositories of the run's project, nothing for "Unassigned".

The server is not ours. Its tool names, schemas, descriptions and answers are input from outside, and it can be down, slow or changed at any time. What it calls its tools and arguments is not known to this repository, which is public.

Facts about the MCP Go SDK v1.9.0 client, read in its source on 2026-12-16: it tries the 2026-07-28 `server/discover` first and falls back to `initialize`; it reads a whole answer into memory with no bound of its own for JSON; it opens a second stream for server messages unless told not to; it retries broken streams five times by default; it follows redirects inside one origin by default; its errors can quote the server's text and the URL, and a local transport failure and a JSON-RPC error of the server have the same Go type. It sends the request that closes a session, and the notice that a call was cancelled, on a context of their own with 5 seconds each. On the 2026-07-28 protocol, `CallTool` may list the tools again and retry once when the server says a header does not match. It decodes a tool's schema into a map, so a member given twice arrives once. `ListTools` leaves out a tool whose `x-mcp-header` annotations are invalid.

Open points:

1. where a proxied tool's description and schema come from, when they are fetched, and what happens while the server is down;
2. what the repository check compares, and how an argument can get around it;
3. what of an answer reaches Claude;
4. how a session is kept, bounded and authenticated;
5. what "reachable" means and who asks;
6. configuration.

### Definitions: Option A: fetch once at start

- Pro: the tool set stays fixed, as 0021 built it.
- Con: a company server that is down when the binary starts means no code tools until someone restarts it, with nothing in an investigation to say so.

### Definitions: Option B: describe the tools ourselves, in env or code

- Pro: no listing call; nothing from outside is announced.
- Con: the tools are the company's and this repository is public. Copied schemas go stale, and a stale schema is how a repository argument stops being checked.

### Definitions: Option C: fixed names, definitions refreshed in the background and read at listing time (chosen)

- Pro: the names stay fixed and come from env; a server that comes back is picked up; the list can differ by run, so "Unassigned" sees no company tool and other runs see which repositories they may name.
- Con: 0021 §1 needs an amendment, and one goroutine runs beside the servers.

Daniel asked for this ticket with its open questions settled by the Fable review's recommendations. The decisions below follow that review.

## Decision

1. **Packages.** `internal/companymcp` holds the definitions, the argument check, the mapping of an answer, the status and the port it calls. `internal/companymcp/adapters/mcpclient` is the only code that calls the company MCP, with the SDK of 0014 §1. `internal/investigator` declares the tools over it. The import test is extended: nothing under `internal/docstools` imports `internal/companymcp`, and no file of `internal/companymcp` outside its adapters imports `net/http`. The tool-list test of 0021 §1 shows the proxied tools on the internal endpoint only.
2. **Configuration.**

   | Variable | Value |
   |---|---|
   | `COMPANY_MCP_URL` | an `https` URL with an optional path; no user info, query or fragment |
   | `COMPANY_MCP_TOKEN` | the static token: 16 to 4,096 printable ASCII characters, no white space; a `config.Secret`, revealed only to build the adapter |
   | `COMPANY_MCP_TOOLS` | comma-separated tool names, spaces around them trimmed, each 1 to 40 of `[A-Za-z0-9_-]`, at most 20, none twice, compared exactly; empty means none |
   | `COMPANY_MCP_REPO_ARG` | the name of one top-level argument, 1 to 64 of `[A-Za-z0-9_-]`; required when `COMPANY_MCP_TOOLS` is not empty |

   With none of them set the proxy is off, and the start logs so. Any of them without both the URL and the token stops the start.
3. **Names.** A proxied tool is offered as `company_` and its own name, so it can never take the name of another tool, and a step shows where it came from. The names are fixed at start, from env. A name the company MCP does not have is never offered. The `cli` adapter names the internal server in at most 9 characters, so a full name, `mcp__<server>__company_<name>`, stays within 64.
4. **Definitions.** The binary asks the company MCP for its tool list at start, without holding up the start, and then every 5 minutes, or every minute while the last try failed. A list is at most 20 pages and 4 MiB in all. The last good list stays in use when a later try fails. Only tools named in `COMPANY_MCP_TOOLS` are kept.
   - This is a loop beside the servers, not a job of 0001 §6: it keeps nothing in the database, has nothing to recover, and would leave 288 job rows a day. It returns only when its context ends. A panic in a try is recovered and counts as a failed try.
   - A tool is **fit** when all of this holds; otherwise it is not offered, and a warning names it and a fixed reason, once for each change:
     - the server lists the name once;
     - its input schema is an object with `"type": "object"`, at most 16 KiB as compact JSON and 32 levels deep, with no `oneOf`, `anyOf`, `allOf`, `not`, `if`, `$ref` or `patternProperties` at its top level;
     - every name under any `properties` is 1 to 64 of `[A-Za-z0-9_.-]`, since a schema the Anthropic API refuses would fail every run that is offered the tool;
     - no property is called `result_offset`, which is ours (decision 7);
     - `properties` has the argument named by `COMPANY_MCP_REPO_ARG`, with `"type": "string"`. A tool without it would ignore the argument, and the repository check would check nothing;
     - it is not marked as writing: a tool with `destructiveHint` true is never fit. Once any tool in the server's whole list, kept or not, has `readOnlyHint` true, a kept tool without it is not fit. When no tool has it, the server does not annotate, and the tool is offered with one warning. The hint is no proof: `COMPANY_MCP_TOOLS` is the operator's statement that a tool only reads (0003 §6).
   - What is announced passes the secret filter string by string, as free text, since the key-name rule of 0012 §11 would replace the schema of an argument called `page_token`. A title (200 characters) and a description (4,000 characters), and any `description` or `title` inside the schema, are shown as filtered and then cut. If the filter changes anything else in the schema, or fails on any string of the definition, the tool is not fit. `x-mcp-header` annotations are not announced.
5. **Listing for a run (amends 0021 §1).** A tool may name a source of definitions, which several tools can share. For a run, the source gives the title, description and schema of each of its tools that is offered; a tool it does not give is not offered. A listing asks each source once. `Toolset.Tools` takes the run and a context; the endpoint's receiving middleware answers `tools/list` from it, as it answers `tools/call` from `Toolset.Call`, and sets the cache fields of 0021 §8 on it and announces every tool with `readOnlyHint`, as before. No tool is registered with the SDK any more, so a missing middleware lists nothing. Names are still fixed at start, and every other tool is listed as before.
   - A proxied tool is offered to a run only when the run's project is not "Unassigned" and not 0, has at least one repository, and the tool is fit. The schema's repository argument gets the project's repositories as its `enum`, in place of any the server gave, and joins `required`, so Claude knows what it may name.
   - A listing waits, at most 10 seconds or until the listing's context ends, only while no try of decision 4 has ended and only for a run whose project could be offered a proxied tool. The wait is inside `Toolset.Tools`, so both adapters get it, and a run that starts with the binary has its tools.
   - A source that fails or panics means that its tools are not offered to that run; the others are listed, and one log line names the error type.
   - An adapter lists once when a run starts and keeps that list. A later difference is not a fault: decision 6 decides every call.
   - Not being listed is no protection by itself: decision 6 checks every call again.
6. **The check of a call.** Before anything is sent, in this order; each failure is an error Claude can act on (0021 §3), with a fixed text:
   1. the tool has a fit definition now;
   2. the run's project is not "Unassigned" and not 0, and has repositories, read from the store at call time;
   3. the arguments are one JSON object of at most 64 KiB (0021 §1) with no member given twice at any depth, and every top-level member is, letter for letter, a property of the announced schema (the company's, and `result_offset`). `result_offset`, when given, is a whole number from 0. So a second spelling (`Repo` beside `repo`) that the company server might read instead never leaves;
   4. the repository argument is there and is a string that equals one of the project's repositories byte for byte. Nothing is trimmed, folded or decoded further.

   The arguments are then written again from what was checked, without `result_offset`, numbers as their text, so the company server reads the same members and values that the check did. Invalid UTF-8 is refused. Nothing else of the caller's request is forwarded: no `_meta`, no progress token.
7. **Answers.**
   - Text content, and the text of an embedded text resource, is joined by line breaks. An image, audio, a binary resource or a link is replaced by a fixed line that says what was left out; a link's address is not shown. With no text item, `structuredContent` is the answer when there is one, else those fixed lines; an answer with nothing at all is one fixed line.
   - A single text that is a JSON object or array, and `structuredContent`, are filtered as JSON, everything else as text, so the filter sees the strings a JSON document holds and not their escapes. There are no identifier fields; 40-hex commit SHAs are exempt as in any tool output (0003 §5).
   - An answer marked `isError`, and a JSON-RPC error the company MCP sends for the call, are errors Claude can act on: its text, filtered by the tool, cut with `secretfilter.Cut` to 1,000 characters for a JSON-RPC error, then filtered again by `Toolset.Call`. An answer that asks for more input is one with a fixed text.
   - **Paging (0003 §3).** Every proxied tool takes one argument of ours, `result_offset`, a whole number from 0, 0 when left out. It is added to the announced schema and removed before the call is forwarded. The tool filters the whole answer itself. When the filtered answer is longer than 30,000 characters or `result_offset` is above 0, it skips the first `result_offset` characters of the filtered text, cut with `secretfilter.Cut` so no marker is split, keeps the next 30,000, and, when more is left, says in a last line where the next part starts; that part is text, even of a JSON document. A shorter answer with no offset goes to `Toolset.Call` in its own form. An offset at or past the end is an error Claude can act on. An `isError` answer is not paged. Each part calls the company tool again, so the description says to repeat the same arguments; an answer that changed in between gives parts that do not join.
   - The adapter checks every decoded string it returns for the token: text, structured content, error text, and a listed title, description or schema. One that holds it makes the whole answer a failure; nothing of it is shown.
8. **Calls.** Each call and each list has a session of its own: connect, ask, close. No MCP session is shared, so there is nothing to repair when the server restarts. The HTTP client and its connections are one for the adapter's life.
   - The budget is 30 seconds for a call (0021 §4) and for a list. The adapter's HTTP transport gives every request a deadline of its own: that of the call, or 2 seconds for what the SDK sends after the call (the close of the session, the notice of a cancel). The adapter never waits longer than that for a close, at shutdown either, and a failed close never changes the answer.
   - HTTPS with the certificate verified, to the configured URL only: `Authorization: Bearer <token>`, `User-Agent: ops-copilot/<version>`, no redirect followed. A request to any other URL is refused before it gets the token.
   - A response body is read up to 4 MiB, after decompression, event streams included; a larger one is refused with a text that says to narrow the call.
   - No second stream, no stream retry, no SDK logger, no capability announced (no roots, sampling or elicitation), no automatic multi-round trip. The list and retry inside `CallTool` are allowed, inside the call's budget and the byte bound. The server's `instructions` are ignored.
   - Errors are types of `internal/companymcp` that wrap nothing: token refused (401, 403), unreachable, limited (429), another status, an answer of another shape, too large. Limited and too large are errors Claude can act on; the others are `failed` (0021 §3), and the log names the type. The adapter classifies an error of the SDK by what its own HTTP transport recorded for the last request sent before it (no response, the status, the size), never by the type or text of the SDK error. A `server/discover` the server refuses and the SDK follows with `initialize` is not an error. Only when that last response was 2xx is a JSON-RPC error the server's, and then only its `message` is used.
9. **Status.** `internal/companymcp` answers a status: `off`, `checking` (no try has ended yet), `reachable` (the last try of decision 4 got a list) or `unreachable`, with the time of the last try. A tool call does not change it. UC-25 shows it in the Sidebar; this ticket adds no route. A change of state writes one log line, with the error type and never the URL.
10. **Server configuration view (0019 §3).** One row, "Company MCP", in the place of the design: `"company_mcp": {"token_set": true, "allowed_tools": 4}`. `allowed_tools` is the number of names in `COMPANY_MCP_TOOLS`. The panel shows "Token set · 4 read tools allowed" or "Token not set". `config` gets a method that says whether the token is set.

## Consequences

**Easier:**

- Prompt injection can at most read more of the project's own repositories, with tools the operator chose.
- A company server that is down, slow or changed costs an investigation its code tools, never the start of the binary or another tool.
- UC-21 to UC-26 get the proxied tools with no work of their own; UC-25 has one method to ask.

**Harder:**

- The check covers one argument. A tool that can name a repository in another one (a search query with `repo:`, a list, a URL, a path that leaves the repository) gets around it, and nothing here can tell. The operator must not list such a tool.
- One argument must hold the whole repository name, under one name for every tool. A server that takes the owner and the name apart cannot be used, and tools that name the argument differently cannot both be offered.
- The proxy trusts the company MCP to honour its own schema and to read only.
- Every call pays for a handshake: one to four more requests. Each further part of a long answer pays for the call again.
- A tool whose schema uses `$ref` or a choice at its top level, or whose name has a dot, cannot be offered. A schema the Anthropic API refuses for another reason fails every run offered it, until the tool leaves `COMPANY_MCP_TOOLS`.
- A run that starts while no list was ever fetched has no code tools, and only the status and the log say why.
- 20 tools with large schemas can take a good part of a run's token budget.
- The secret filter masks long identifiers in code (a 64-hex digest, a lock file's hashes) and file contents sent as base64, and a secret in code that no rule knows is not masked.
- A slow call keeps one of the 4 slots (0021 §4) for up to 32 seconds.
- A company server behind a private certificate authority needs that authority in the trust store (`SSL_CERT_FILE`).
- Names, schemas and answers were checked against a fake server; the first run with the real one may show a difference.
