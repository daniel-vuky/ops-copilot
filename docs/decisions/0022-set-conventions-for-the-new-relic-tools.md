# 22. Set conventions for the New Relic tools

Date: 2026-12-16

## Status

Accepted

Clarifies [0003](0003-investigate-through-a-locked-down-tool-surface.md) §3 (what the NRQL query endpoint is, the `LIMIT 100` rule, the fixed lookups) and §5 (identifier fields of data whose names the caller chooses). Applies [0021](0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md) §1 to §5 without changing them.

## Context

The investigator reads New Relic through a few fixed, read-only tools (0003 §3). [UC-19 #36](https://github.com/daniel-vuky/ops-copilot/issues/36) adds them to the tool set of 0021. The User API key is not read-only, so no tool takes raw NerdGraph or GraphQL.

What New Relic's public documentation and its open-source Go client say, read on 2026-12-16:

- NerdGraph is one HTTPS endpoint per region (`api.newrelic.com`, `api.eu.newrelic.com`, `api.jp.newrelic.com`, path `/graphql`), with the User API key in the `API-Key` header. `actor.account(id).nrql(query, timeout)` runs NRQL on one account. It allows 25 concurrent requests per user and answers 429 beyond; NRQL stops after 5 seconds unless a timeout is given.
- NRQL has a `DELETE` keyword, documented for Pipeline Control rules. So "NRQL only reads" is not a property of the language.
- Without `LIMIT`, NRQL returns 100 rows, or 10 facets; `LIMIT MAX` is 5,000. `AS` gives a result field any name.
- Deployments are the `Deployment` and `ChangeTrackingEvent` events and alert incidents the `NrAiIncident` events; both are read with NRQL. Entities come from `actor.entitySearch`, 200 a page. How a quote is escaped in its search text is not documented.

Open points:

1. which API "the NRQL query endpoint" of 0003 §3 is;
2. which NRQL is accepted, and where `LIMIT 100` goes;
3. which lookups there are, what they take, and how they page;
4. the identifier exemption, when a query can name any field `traceId`;
5. configuration, and what happens without it.

### Option A: the Insights query API with a query key

- Pro: the key can only query.
- Con: New Relic tells users to move to NerdGraph. It cannot look up entities, so the User API key is needed anyway, beside a second credential.

### Option B: NerdGraph with fixed documents and variables (chosen)

- Pro: one credential, one endpoint, every lookup; what Claude sends is only ever a variable's value.
- Con: the key could do more than the binary lets it, so the fixed documents are a security boundary.

### Option C: New Relic's Go client

- Pro: no request code to write.
- Con: a large dependency that holds every mutation, has retries and logging of its own, and no bound on an answer.

Daniel asked for this ticket with its open questions settled by the Fable review's recommendations. The decisions below follow that review.

## Decision

1. **Packages.** `internal/nrtools` holds the NRQL rules, the lookups and the port they call. `internal/nrtools/adapters/nerdgraph` is the only code that calls New Relic. `internal/investigator` declares the four tools over it, as it does for the document tools. The import test is extended: nothing under `internal/docstools` imports `internal/nrtools`, and no file of `internal/nrtools` outside its adapters imports `net/http`. The tool-list test of 0021 §1 names the four tools on the internal endpoint only.
2. **Requests.** The NRQL query endpoint of 0003 §3 is NerdGraph's `actor.account(id).nrql` field. The adapter holds two GraphQL documents as constants, both `query` operations: one runs NRQL on the configured account, one searches entities. Nothing is ever joined into a document; the account, the NRQL, the timeout and the search text are GraphQL variables. The port has one method for each and no way to pass a document.
   - The host is a constant chosen by the region, over HTTPS, with no redirect followed. `User-Agent` is `ops-copilot/<version>`.
   - An answer is read up to 4 MiB, counted after transfer decompression; a larger one is refused with a text that says to narrow the query.
   - There is no retry: Claude can call again, and the run's budget bounds it.
   - The four tools have a budget of 30 seconds (0021 §4). NRQL gets, as its timeout at New Relic, the whole seconds left of the call's budget less 3, at most 25. When that is under 5 the tool sends no request and answers, as an error Claude can act on (0021 §3), that the server is busy.
3. **NRQL.** `newrelic_nrql` takes `query` (at most 4,000 bytes) and `offset`. The binary reads the query as tokens: white space; comments (`--` or `//` to the line end, `/*` to `*/`); strings in `'` or `"`, in which a backslash takes the next character; names in backticks; words (a run of letters, digits, `_` and `.`, so `http.delete` is one word); and single punctuation characters. Words are compared whole and without ASCII case. It refuses, with a fixed text for each rule and no request:
   - a query whose first token, after white space and comments, is not the word `SELECT`, `FROM`, `SHOW` or `WITH`;
   - the word `DELETE`, and a `;`, outside strings, backticks and comments;
   - an unclosed string, backtick name or block comment, a `(`, `[` or `{` not closed by its own kind in order, and a control character other than a tab, a line feed or a carriage return.

   `LIMIT 100` is added on a new line at the end when the first word is not `SHOW` and no word `LIMIT` stands outside every bracket, so a `LIMIT` in a subquery, a string or a comment does not count. A `SHOW` query lists event types, has no `LIMIT` in New Relic's reference and gets none; its rows are paged like any other. A `LIMIT` the query has stays as it is. The answer says when one was added. An error New Relic gives for the query is shown to Claude, filtered and then cut to 1,000 characters.
4. **Lookups.** Each takes only typed, pattern-checked values, and the binary writes the search text or the NRQL from a fixed template:

   | Tool | Takes | Reads |
   |---|---|---|
   | `newrelic_entities` | `name` (a part of it, at most 200 bytes) or `guid`, exactly one; `offset` | GUID, name, type, domain, whether it reports, alert severity |
   | `newrelic_deployments` | `entity_guid`, `since`, `until`, `offset`, all optional | time, entity, version, commit, description, changelog, deep link |
   | `newrelic_incidents` | `entity_guid`, `incident_id`, `since`, `until`, `offset`, all optional | open and close events: time, incident id, title, priority, condition, policy, entity, query, threshold, close cause, description |

   - A GUID is 1 to 512 characters of `[A-Za-z0-9+/=_-]`; an incident id 1 to 64 of `[A-Za-z0-9-]`. A name holding a quote, a backtick, a backslash or a control character is refused, since no escape is documented.
   - `since` and `until` are RFC 3339 times, sent as epoch milliseconds. `until` defaults to now and `since` to 24 hours before `until`; `since` is before `until` and they span at most 31 days. The answer repeats both, and the descriptions say to pass them again with `offset`.
   - An entity search is limited to the configured account in its text, and an entity of another account in the answer is dropped. The other two run on that account by decision 2. `ChangeTrackingEvent` rows are those of category `Deployment`, as New Relic's own query for both event types filters them. The person who deployed is not read.
   - The alert's id is an issue id, not an incident id. The description of `newrelic_incidents` says so and says to start from the entity and the time.
   - The NRQL of the last two ends in `LIMIT 100`. An answer that holds 100 rows, or an entity search with more than its first 200 matches, says that more may exist and to narrow it.
5. **Answers and paging.** Each tool answers one JSON document whose last member is the list of rows. The tool filters each row (`secretfilter.JSON`, `ToolOutput`, its identifier fields, but for decision 6) and adds rows until their JSON form would pass 28,000 characters; `next_offset` then tells where to go on. A first row longer than that is sent alone and cut by 0021 §2. The members beside the rows hold no copy of the query and stay within 2,000 characters. `offset` counts rows of the same question asked again, so the tool descriptions say to fix the times of an NRQL query before paging. A failure of the filter drops the answer (0021 §3).
6. **Identifier fields.** `traceId`, `trace.id`, `guid`, `entityGuid` and `entity.guid`, for all four tools; the lookups name their members so. In `newrelic_nrql` the tool filters its rows without the exemption when the query holds the word `AS` outside strings, backticks and comments, whatever follows it (`AS 'traceId'`, `AS traceId`, `AS (a, traceId)`), and the answer says so, so Claude can ask again without `AS` when it needs a trace id. `Toolset.Call` then filters the answer again with the tool's identifier fields (0021 §2), which cannot bring back what the first pass masked. This keeps our own exemption from being switched on by a rename; it does not bound what a query can show (Consequences). The other rules of the filter always apply.
7. **Errors.** The adapter returns its own error types, which wrap nothing, so the log names them (0021 §5). Their texts hold nothing of a request or an answer except the query error of decision 3.
   - An entry of the answer's `errors` whose `path` leads to `nrql` is the query error of decision 3.
   - Claude gets a text for what it can act on: the query was refused, it took too long, New Relic is limiting requests, the answer is too large.
   - A refused key, an unreachable host, a status other than 200 or 429, any other entry of `errors` and an answer of another shape are `failed` (0021 §3); the log names the error type, so the operator can tell them apart.
8. **Configuration.** `NEW_RELIC_USER_API_KEY` (`NRAK-` then at least 20 letters or digits, which is what the secret filter masks as `newrelic_key`), `NEW_RELIC_ACCOUNT_ID` (a whole number from 1 to 2,147,483,647) and `NEW_RELIC_REGION` (`us`, the default, `eu` or `jp`). With none of them set, the four tools are not in the set and the start logs that New Relic is off. Any of them without both the key and the account stops the start. The key is a `config.Secret`, revealed only to build the adapter. The server configuration view (0019) gets no row.

## Consequences

**Easier:**

- Prompt injection can at most run another read on one account: no write, no other account, no other host.
- Claude can go from an alert's application name to its GUID, its deployments and its incidents without knowing New Relic's event names, and use NRQL for the rest.
- Changing to a service with a read-only key later changes one adapter.

**Harder:**

- A run of any project can read the whole New Relic account, customer data in its logs included. 0003 §3 restricts projects only for the company MCP. The secret filter is the only mask, within the limit below.
- The filter masks an NRQL answer as New Relic returns it, and the query decides that form: `AS` removes the name the key rule needs (`SELECT password AS 'p'`), `substring()`, `aparse()` and `capture()` cut a value into pieces no rule matches, and `WHERE ... LIKE` answers questions about a value without showing it. In `newrelic_nrql` the filter therefore protects against secrets met by accident, not against a caller that sets out to read one. What bounds such a caller is 0003: Claude has no tool that sends anything out, and reports and notifications are filtered again, with no exemption, and reach allowlisted people only. Closing this means giving up free NRQL, which needs a new decision.
- One account. Reading several needs a new decision.
- A query whose meaning the tokens miss (an undocumented escape) may get a second `LIMIT`, which New Relic refuses, or none, when New Relic's own default holds. Neither writes.
- Field names in New Relic data come from whoever sends it, so a secret logged under `traceId` skips the entropy rule for Claude. Reports have no exemption (0012 §10).
- Documents, field names and error classes were checked against the documentation and a fake server, not a live account. The first run with a real key may show a difference.
- Paging runs the query again, so each page costs a query.
- A slow query keeps one of the 4 slots (0021 §4) for up to 30 seconds; four at once make every other investigator tool answer busy for that time.
