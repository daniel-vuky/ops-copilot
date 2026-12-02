# 14. Set conventions for the public MCP endpoint and API keys

Date: 2026-12-01

## Status

Accepted

Amends [0010](0010-set-conventions-for-document-search.md) §7 (each part also carries its headings and the title of the section open at its start) and [0002](0002-sign-in-with-google-and-an-embedded-oauth-server.md) §13 (a key has a name; a person has at most 20 live keys). Clarifies 0002 §12 and §13 (how a credential on `/mcp` is read, checked and refused; a key's text form), [0003](0003-investigate-through-a-locked-down-tool-surface.md) §3 and 0010 §7 (what one `get_doc` part is) and 0003 §5 (document text on public `/mcp` is not filtered). Applies [0009](0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md) §2 to `/mcp` bodies (§3 does not apply), [0011](0011-set-conventions-for-the-oauth-server.md) §3 and §15 to connections and access tokens, [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §1, §5 and §6 to keys and their routes, [0004](0004-settle-open-points-in-adrs-0001-0003.md) §1 to the key prefix, [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) §2 to key names and §8 to the key cap, and [0005](0005-set-conventions-for-the-sqlite-store.md) §1 and §2 to the key table and every write.

## Context

Three tickets let each allowlisted person connect Claude Code or claude.ai to Ops Copilot and have Claude search and read the documents of the Knowledge screen:

- the document tools on `/mcp` ([UC-07 #22](https://github.com/daniel-vuky/ops-copilot/issues/22)), for OAuth access tokens (0011);
- API keys ([UC-08 #23](https://github.com/daniel-vuky/ops-copilot/issues/23)), a second credential on the same endpoint;
- the Settings screens for both ([UC-09 #24](https://github.com/daniel-vuky/ops-copilot/issues/24)).

Later tickets build on what they set: the investigator's internal MCP endpoint and its tools ([UC-18 #35](https://github.com/daniel-vuky/ops-copilot/issues/35)) and the company MCP proxy ([UC-20 #37](https://github.com/daniel-vuky/ops-copilot/issues/37)) reuse the MCP library and its setup; retention ([SU-12 #43](https://github.com/daniel-vuky/ops-copilot/issues/43)) deletes expired keys.

0002 §12–13, 0003 §3, 0010 §7 and 0011 §15 fix what `/mcp` serves and who may call it. They leave open:

1. which MCP implementation serves `/mcp`, and how it is configured;
2. in which order a request on `/mcp` is checked, how its credential is read, and how refusals are bounded;
3. what the two tools take and answer, and what one `get_doc` part is;
4. how a search hit is opened where it matched, and how a reader learns the sections, when 0010 §7 returns text without its headings;
5. how API keys are stored, created, listed and revoked, and how a person sees and revokes their MCP connections.

Out of scope: the investigator's internal endpoint and the New Relic and company MCP tools (UC-18 to UC-20); deleting expired tokens and keys (SU-12); making the server reachable from the internet (SU-11); a ranged SQL read of page text (a follow-up issue).

### Option A: The official Go SDK, `github.com/modelcontextprotocol/go-sdk` (chosen)

- Pro: it follows the MCP spec and negotiates protocol versions; UC-18 and UC-20 can reuse it.
- Con: a dependency whose defaults must be set explicitly. On v1.9.0 (`go 1.25.0`, builds with `CGO_ENABLED=0` on arm64 and amd64, about 5 MB), by default it:
  - advertises `tools.listChanged` and `logging`, and forces an SSE stream for `subscriptions/listen` even in JSON mode;
  - refuses a non-loopback `Host` on a loopback listener, and overwrites `Cache-Control`;
  - copies request headers into each request's `Extra.Header`;
  - sends a handler's `err.Error()` to the client, runs handlers on a context without the HTTP request's deadline, and has no `recover` around handlers;
  - accepts JSON-RPC batches when no `Mcp-Protocol-Version` is sent;
  - requires `Content-Type: application/json` (415) and an `Accept` naming JSON and event-stream (400);
  - reads `MCPGODEBUG` at init, and panics on a malformed value.

  The `mcp` package links its `auth`/`oauthex` packages and `golang.org/x/oauth2`. New modules: `google/jsonschema-go`, `segmentio/encoding`, `segmentio/asm` (pure-Go path), `yosida95/uritemplate`, `golang.org/x/time`, `golang.org/x/sync`.

### Option B: A hand-written minimal JSON-RPC server

- Pro: no dependency.
- Con: we would follow spec changes ourselves, risk clients refusing it, and write a client for UC-20.

### Option C: Settle the setup in code without an ADR

- Pro: no new document.
- Con: UC-18 and UC-20 reuse the SDK setup, the check order and the credential rules; without an ADR they would copy code that no ADR records.

Daniel chose option A and approved the decisions below.

## Decision

### Library and setup

1. **Library.** `github.com/modelcontextprotocol/go-sdk` at an exact version (v1.9.0), imported only by adapters and `cmd/` tests, never by a domain package. Upgrades are ordinary reviewed changes. `MCPGODEBUG` must be unset or valid in every environment (the SDK panics at init otherwise, the `extract` subcommand too when run by hand; the child the binary starts never sees the variable, 0008).
2. **SDK configuration** (UC-18 and UC-20 start from it; `DisableLocalhostProtection` is for this endpoint only, and the internal endpoint decides its own Host and Origin checks):
   - one `mcp.Server` shared by all requests, `ServerOptions{Logger: nil, Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}, KeepAlive: 0}`: no `listChanged`, no `logging`, so no request opens a stream;
   - `StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 64 << 10, DisableLocalhostProtection: true, PropagateRequestCancellation: true, Logger: nil}`. Localhost protection is off because our own `Origin` check (decision 3) does that job and the SDK's check breaks any proxy on the same host;
   - a `ResponseWriter` wrapper sets `Cache-Control: no-store` again at the first `WriteHeader`/`Write`, keeping `Unwrap` and `Flush`;
   - `/mcp` sends no CORS headers;
   - a body whose first non-blank byte is `[` (a JSON-RPC batch) is refused with 400 before the SDK. The peek reads through the same 64 KiB bound, keeps only the peeked bytes and hands the SDK those bytes plus the rest;
   - the router gets the `/mcp` handler as a `NewRouter` argument, replacing its 404 fallback for that exact path.

### Requests on `/mcp`

3. **Order of checks (clarifies 0002 §12).**
   1. The read deadline of 0009 §2 with `n` = 64 KiB, set first. A stalled body answers 400 (0009 §2). The drain of 0009 §3 does not apply.
   2. `Origin`: absent passes. Present and not exactly `PUBLIC_URL`'s origin (including `null` and unparsable) answers 403 with a fixed JSON message saying the origin is not allowed.
   3. The credential (decision 4): 401 or 429.
   4. The batch refusal (decision 2), then the SDK (405, 415, 400, 413).

   Tool calls run with at most 4 in flight across the process (a semaphore; the wait for a slot counts against the call's budget, decision 7).
4. **Credential (clarifies 0002 §12 and §13).**
   - Exactly one source: `Authorization: Bearer <v>` (scheme matched without case) or `x-api-key: <v>`. Both present, either header repeated, another `Authorization` scheme, or nothing at all is a refusal. Nothing is read from the query string.
   - Routed by shape: `oc_` + 43 base64url characters is an API key; exactly 43 base64url characters is an OAuth access token; anything else is refused without a database read. An access token sent as `x-api-key` is refused.
   - A key is valid when its hash (SHA-256 of the full 46-character key, `auth.HashToken`) is stored, not revoked, not expired, and `Allowlist.Check(owner, hosted_domain)` admits it (0007 §1). A token is valid by 0011 §15, through a new `oauth.Service.CheckAccessToken`.
   - **Refusal:** 401 with `WWW-Authenticate: Bearer resource_metadata="<PUBLIC_URL>/.well-known/oauth-protected-resource/mcp"` and a fixed JSON body that never says which check failed.
   - **Limit:**
     - a missing credential is never counted;
     - a wrong shape answers 401 without a database read, and is not counted;
     - a well-formed but unknown, expired, revoked or not-allowed credential counts against the client IP. `/mcp` gets its own `httpserver.RateLimiter` (60 per minute, IPv6 per /64, at most 10,000 addresses, as 0007 §2 and 0011 §16), fed by `httpserver.ClientIP` (0002 §7); it never shares the `/oauth/token` instance. Past that, such requests answer 429 with `Retry-After: 60` instead of 401;
     - a valid credential is always served.

     This bounds guessing noise, not database reads.
   - After the check, the SDK gets a clone of the request without `Authorization` and `X-Api-Key`; the person (email) travels in the context.
5. **Last used.** `oauth.Service.TouchConnection(id)` and `apikeys.Service.Touch(id)`, each with its own `store.LastUsed` (keys `oauthconn:<id>`, `apikey:<id>`), write at most once a minute per connection or key. The middleware calls them after the answer is flushed, never inside another write.

### Document tools

6. **Reads carry headings (amends 0010 §7).** `ReadText` selects the page headings in the same statement. Each `TextPart` carries the headings that start inside it (byte offsets in the page, as `knowledge.Heading` holds them; a heading at the part's own start counts as inside it and is the section open at its start) and the title of the section open at its start. The UI ignores them.
7. **Tools.** Only `search_docs` and `get_doc` are registered.
   - **Registration and errors.** Tools are added with the generic `mcp.AddTool`, so argument-shape errors (wrong type, missing or unknown argument) come from the SDK's schema check in its own words; range and meaning errors come from `docstools` with fixed text. Handlers always set `Content` (plain text built by us); a successful result also carries structured content with the same data, an `isError` result carries the text alone. Handlers never return a domain error to the SDK: errors a person can act on are `isError` results with fixed text; anything else is a generic "internal error" result, logged without arguments.
   - **Result size.** The text content of every result our handlers build stays within the 32,000 characters of 0003 §3 (0010 §7): `get_doc` shortens the list of section titles, never the document text; `search_docs` cuts a hit's section title and snippet. Two things are outside that bound: the structured content, and an argument-shape error, whose text is the SDK's and can repeat the caller's own arguments, up to the 64 KiB body.
   - **No secret filter.** Results on public `/mcp` do not pass the secret filter (clarifies 0003 §5, which covers the investigator's runs): a person reads through Claude what they can already read on the Knowledge screen. The investigator's document tools (UC-18) filter as 0012 §10 says.
   - **Panics and time.** A receiving middleware (`Server.AddReceivingMiddleware`) recovers panics for every method, schema check and decoding included. Each call has one 10-second budget, started when it reaches our handler; the wait for one of the 4 slots and the work both count against it. A call that gets no slot or does not finish in that time answers "The server is busy; try again", logged at warn with the tool name only.
   - **`search_docs`:** `query` (non-empty string; the first 500 bytes are used, as 0010 §4) and `limit` (1–20, default 10). Each hit: `doc N`, name, page, section title when known, snippet, and the `page` and `offset` where it matched (`knowledge.Hit.Start`), to pass to `get_doc`. No hits: "No matches".
   - **`get_doc`:** `doc` (required), `page` and `offset` (optional; any start 0010 §7 accepts).
     - **One part (clarifies 0003 §3 and 0010 §7)** is at most 24,000 bytes. When the text ends inside those 24,000 bytes, the part runs to the end. Otherwise it ends at the last section start after the first 4,000 bytes; failing that, at the last page end after the first 4,000 bytes; failing that, at the UTF-8 cut. PDF and draw.io have pages but no headings, so their parts end at a page end, or at the UTF-8 cut inside a page longer than one part.
     - The answer names the document, the pages and section titles it covers and, when more follows, the `page` and `offset` to pass next.
     - Deleted: "Document N was deleted". Not indexed: its state ("still being processed", "has no text", "failed"). Unknown: "No document N". A start 0010 §7 refuses: "That position is not valid for document N; start again without page and offset".
     - The returned text is cloned so the page row is not kept alive.

### API keys and connections

8. **API keys (amends 0002 §13).**
   - The key is `oc_` + `auth.NewToken()` (32 random bytes, 43 base64url characters). Live means not revoked and not expired, for keys and connections.
   - **Storage** (migration `0008_api_keys.sql`, STRICT, times in ms): `api_keys` with
     - `id INTEGER PRIMARY KEY AUTOINCREMENT` and `key_hash` (unique);
     - `prefix` (`oc_` + the next 4 characters, 0004 §1);
     - `name` (1–100 characters after trimming, refusing Cc, Cf, Zl and Zp as 0012 §2);
     - `owner` (email) and `hosted_domain` (from the creating session, 0007 §1);
     - `scope TEXT NOT NULL CHECK (scope = 'docs:read')`;
     - `created_at`, `expires_at`, `revoked_at` and `last_used_at`.

     Indexes on `owner` and on `expires_at` (for SU-12).
   - **Create** `POST /api/keys` `{name, expires_in_days}` (1–365): body at most 4 KiB, unknown fields refused; answers `201` with the key once and `Cache-Control: no-store`. Any member, for themselves. At most 20 live keys per person, counted inside the same `Write`; the 21st is `409 duplicate`.
   - Errors use the codes of 0007 §6 and 0008, no new code: an invalid name or expiry is `400 bad_request`, a larger body `413 too_large`, the 21st key `409 duplicate` (0012 §8).
   - **List** `GET /api/keys`: live keys only; the caller's own keys; for an admin, everyone's. Fields: id, name, owner, prefix, scope, created, last used (or null), expires.
   - **Revoke** `POST /api/keys/{id}/revoke`: own only for a member (another's id is `404 not_found`), any for an admin. The owner check and the revoke run in one `Write`; idempotent.
   - `/api/*` never accepts a key: the guard reads only the session cookie, and a test proves it with both headers.
   - Package `internal/apikeys`, with `adapters/sqlite` and `adapters/httpapi`.
9. **MCP connections API (applies 0011 §3).**
   - New `oauth.Service` surface: `Connections(principal)` (live only; the caller's own connections; for an admin, everyone's) and `RevokeOwned(principal, id)` (owner check and revoke in one `Write`, then the rest of 0011 §3: its tokens are deleted and its grace entries dropped).
   - `GET /api/connections`: id, app name, `redirect_host` (host[:port]) and a boolean `loopback`, which `oauth.RedirectDisplay` gives, person, connected, last used, expires.
   - `POST /api/connections/{id}/revoke`: own only for a member (another's id is `404 not_found`), any for an admin; an unknown id is `404 not_found`. The owner check and the revoke run in one `Write`; idempotent: revoking a connection the caller may revoke that is already revoked or expired answers the same success and changes nothing.

### Code layout

10. **Package shape.**
    - Domain `internal/docstools` (tool logic, part rules, formatting) works against `knowledge` through a small port; it imports no SDK.
    - `internal/docstools/adapters/mcpsdk` builds the SDK server and handler.
    - The `/mcp` middleware lives in `internal/docstools/adapters/mcpsdk` and takes a credential-checker port; `cmd/ops-copilot` wires it to `oauth.Service.CheckAccessToken` and `apikeys.Service.Check`.

### Screens

11. **Settings and Knowledge** (following `design/ui/Settings.dc.html` and `Knowledge.dc.html`; every write carries the CSRF token of 0007 §5).
    - **Settings → MCP connections:** "Your MCP connections" (member) or "MCP connections · everyone" (admin). Each row: app (its name and redirect host, with "(local app)" after a loopback host), person, connected, last used, expires, and Revoke with a confirmation naming app and person; the button's accessible name is `Revoke <app> for <person>`. App names are text only.
    - **Settings → API keys:** the same split. Each row: name, owner, prefix, last used ("never used"), expires, and Revoke with confirmation (accessible name `Revoke key <name>`). "Create key" takes a name and an expiry (a select of 30, 90, 180 and 365 days), then shows the key once with Copy key and "It will not be shown again". The key is created with a plain `await` and component state, as `WebhooksPanel` does, never `useMutation` or the query cache. The section says keys read documents only, expire within 365 days, and go in `Authorization: Bearer` or `x-api-key`.
    - **Knowledge → "Use from Claude":** an "Online" pill, `claude mcp add --transport http ops-copilot <PUBLIC_URL>/mcp` with Copy, a line that apps can use `search_docs` and `get_doc` and nothing else, and a link to Settings. `GET /api/me` returns `PUBLIC_URL` as `publicUrl` for this command, and both Settings lists return `display_tz` (0001 §2).

## Consequences

**Easier:**

- Each allowlisted person can connect Claude Code or claude.ai with OAuth, or another MCP client with an API key, and read the documents.
- UC-18 and UC-20 reuse one library and start from the setup of decision 2; UC-20 gets an MCP client without writing one.
- A search hit opens where it matched, and a document that fits in 24,000 bytes is read in one call.
- A revoked credential or a person who left the allowlist is refused on the next request, and no stream stays open, so no access outlives a revocation by more than one call in flight.
- No token or key reaches a tool, a log line or an error text, and one tool panic cannot end the process.
- SU-12 deletes expired keys through the index on `expires_at`.

**Harder:**

- A client that sends another `Origin` is refused with 403. That claude.ai's connector sends none is not verified; the fixed 403 message lets a first failed connection be diagnosed from the client side.
- JSON-RPC batches are refused, although the 2025-03-26 MCP revision requires servers to accept them. A client of that revision that batches is refused; later revisions removed batching, and no client we target batches.
- `MCPGODEBUG` must be unset or valid wherever the binary runs: a malformed value panics at init, also in the `extract` subcommand run by hand (the child the binary starts gets a fixed environment, 0008).
- The SDK adds about 5 MB and six new modules, and its defaults must be set explicitly; every upgrade is a reviewed change.
- Until the ranged-read follow-up lands, each `get_doc` call loads the whole page row; at most 4 calls in flight bound this to 4 times the largest page row, text and headings; the UI's reads are outside this limit, as before.
- Argument-shape errors reach the client in the SDK's words, not ours.
- Every `get_doc` answer carries the part text twice, in the text content and in the structured content, so a client that gives the model both pays for it twice.
- A person has at most 20 live keys.
- Past 60 counted refusals in a minute from one address, a client with an expired token gets 429 without `WWW-Authenticate` and does not refresh until the minute passes. All claude.ai users share Anthropic addresses, and without `TRUSTED_IP_HEADER` everyone shares the proxy's.
- A secret uploaded in a document reaches every allowlisted person's MCP client, as it reaches the UI.
