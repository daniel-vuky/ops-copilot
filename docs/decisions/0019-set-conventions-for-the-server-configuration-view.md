# 19. Set conventions for the server configuration view

Date: 2026-12-11

## Status

Amended by [0020](0020-set-conventions-for-osv-scanning-and-cve-findings.md)

Clarifies [0002](0002-sign-in-with-google-and-an-embedded-oauth-server.md) §1, §3 and its Consequences ("Changing the allowlist or admins needs a restart": what Settings shows of that configuration, and to whom). Applies [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §6 (one guarded `/api` route, its envelope and existing codes) without changing it. Builds on [0017](0017-set-conventions-for-notifications.md) decision 4 (a channel's non-secret target) and [0018](0018-enrich-osv-findings-with-cloudflare-zero-wire-briefings.md) §3 (the Zero Wire row of this view) without changing either.

## Context

The server configuration is set in env and read once at start (`config.Load`, called once in `cmd/ops-copilot`); changing it needs a restart (0002, Consequences). [UC-17 #34](https://github.com/daniel-vuky/ops-copilot/issues/34) shows it read-only in the "Server configuration" panel of Settings (`design/ui/Settings.dc.html`), with the Allowed people, Allowed domains and Admins rows. Later tickets add their own rows to the same view: Zero Wire ([UC-16 #33](https://github.com/daniel-vuky/ops-copilot/issues/33), 0018 §3), Company MCP ([UC-20 #37](https://github.com/daniel-vuky/ops-copilot/issues/37)), Model, Budget per run and Concurrency ([UC-21 #38](https://github.com/daniel-vuky/ops-copilot/issues/38)) and Investigator ([UC-22 #39](https://github.com/daniel-vuky/ops-copilot/issues/39), [UC-26 #44](https://github.com/daniel-vuky/ops-copilot/issues/44)). The process configuration holds secrets beside these values: `GOOGLE_CLIENT_SECRET`, `SMTP_PASSWORD`, `GOOGLE_CHAT_WEBHOOK_URL`, and later the company MCP token and the Anthropic key.

The ADRs leave open:

1. where the code lives;
2. the route, who may call it, and its answer;
3. how a secret is kept out of the answer as rows are added;
4. what the panel shows when a list is empty, and whether admins are named or listed by email.

### Option A: Serialise the configuration with a deny-list of secret fields

- Pro: a new variable appears in Settings with no code.
- Con: a new secret appears in Settings unless someone remembers to deny it. Rejected: the answer must be built from an explicit list of non-secret fields (UC-17).

### Option B: An explicit view built at start, one field per row (chosen)

- Pro: nothing reaches the answer unless a ticket names it; a test can prove the secrets are absent.
- Con: each later row is a small change to the view, the route and the panel.

### Option C: Add the rows to `GET /api/me`

- Pro: no new route.
- Con: `/api/me` is fetched on every page and describes the person, not the server; it would grow with every later row. Rejected.

For UC-17 Daniel asked Claude to follow its own proposals and to open the pull request when done (his words, translated: "follow the proposals, then open the PR"), and his standing instruction is that review findings are settled by the Fable review's recommendation. These decisions are Claude's proposals, accepted on that delegated approval as corrected by the Fable ADR reviews of UC-17, with a note at the top of the pull request that lands them.

## Decision

1. **Package.** The domain is `internal/serverconfig`: a `View` type whose fields are the rows, each a plain value, and the function that builds it from the validated `config.Config` by naming each field it copies. Its HTTP adapter is `internal/serverconfig/adapters/httpapi`. It is the one domain package that imports `internal/platform/config`, which is not an adapter; `config` and `internal/auth` never import it.
   - The view is built once at start; the configuration does not change while the process runs (0002, Consequences).
   - A row that is a build constant (such as the pinned CLI of UC-22) is passed to the builder beside the configuration.
   - A row whose value changes at run time (such as Zero Wire's last successful fetch, 0018 §3) is read at request time through a port declared in `internal/serverconfig`, implemented by the row's own domain and wired in `cmd/ops-copilot`. The port returns typed values (a time, a number, a boolean), never free text. If it fails, the route answers `500 internal` (0007 §6) and logs the port's error; there is no partial answer.
   - Rows follow the order of `design/ui/Settings.dc.html`; a row the design lacks goes last.
2. **Route.** `GET /api/settings/server`, behind the `/api` guard of 0007 §6, for members and admins alike. The answer is one JSON object, built from a struct with one JSON member per row, `Cache-Control: no-store` as the guard sets it. The first ticket whose row holds a time adds `display_tz` (`DISPLAY_TZ`, as the other Settings answers carry it). There is no other member. UC-17's answer:

   ```json
   {"allowed_people": 18, "allowed_domains": [], "admins": ["admin@example.com"]}
   ```

   - `allowed_people` is the number of `ALLOWED_EMAILS` entries after normalisation and deduplication (0007 §1). No `ALLOWED_EMAILS` entry is returned unless `ADMIN_EMAILS` also lists it (`admins` below; 0002 §1 makes the admins a subset).
   - `allowed_domains` is the `ALLOWED_DOMAINS` entries, normalised and sorted; `[]` when it is empty, never `null`.
   - `admins` is the `ADMIN_EMAILS` entries, normalised and sorted; `[]` when it is empty, never `null`.
   - No other method has a handler. After the guard's checks (0007 §6), `HEAD` answers as `GET` without a body, as Go's mux serves it for every `GET` pattern, and any other method answers the guarded mux's JSON `405` with `Allow: GET, HEAD`. No route changes this configuration.
   - Nothing on this route is logged beyond the access log line every request has and, once a row has a port, that port's error, whose text never holds a configuration value.
3. **What may be a row.** A row is a value a person needs to know how the server behaves. It is never a credential, nor any part or transformation of one (a prefix, a suffix, a length, a hash); about a credential a row says only whether it is set. A value `config.Config` holds in a field of its own beside the credential, such as the Chat space of 0017 decision 4, is not part of it.
   - Never in the answer: `GOOGLE_CLIENT_SECRET`, `SMTP_PASSWORD`, `SMTP_USERNAME`, `GOOGLE_CHAT_WEBHOOK_URL` or any part of its key or token, any token, API key, password or client secret, any webhook URL or token, and any `ALLOWED_EMAILS` entry that is not an admin.
   - `internal/serverconfig` and its adapter never call `Secret.Reveal` and hold no field of type `config.Secret`. Whether a credential is set comes from a `config` method that returns a boolean, as `EmailConfigured` does; the first ticket that needs one for a `Secret` (UC-20) adds it to `config`. A test parses the packages' non-test files and fails on a call to `Reveal`.
   - Each ticket that adds a row adds its field to `View`, the answer, the panel and the test's row list (decision 4).
4. **Test.** A test of the adapter fills every field of `config.Config` by reflection with a distinct sentinel: ASCII letters and digits only, so JSON escaping cannot hide one, and a distinct number of at least 7 digits for a numeric field. It fails on a field kind it does not know, so a new field is covered without anyone remembering it. The test names the row fields explicitly. It asserts that the answer holds each row's expected value, that it contains no sentinel of any other field (for `ALLOWED_EMAILS`, of any entry that is not an admin), and that its JSON members are exactly the rows' names, plus `display_tz` once a row holds a time. A ticket that adds a row adds its field to the test's row list.
5. **Panel.** Settings shows the "Server configuration" panel, tagged "Set in env · restart to change", to members and admins alike:
   - "Allowed people": the count, as "N emails" ("1 email" for one).
   - "Allowed domains": the domains, comma-separated, or "None".
   - "Admins": the admin emails, comma-separated, or "None". Names are not shown: the server knows a person's name only from a live session, and an email is what `ADMIN_EMAILS` holds.
   - Every value is rendered as text. While the answer loads the panel shows a loading line, and on failure the error text with Retry, as the other Settings panels do; the rest of Settings does not wait for it.

## Consequences

**Easier:**

- A person sees why they or a colleague can or cannot sign in, and who the admins are, without asking Daniel or reading the env file.
- A new secret in `config.Config` cannot reach Settings by accident: it is not a row until a ticket names it, the reflection test covers every new field without anyone remembering it, and the view packages never reveal a `Secret`.
- Later tickets add a row by adding one field, with no new route.

**Harder:**

- Every member, including anyone admitted through `ALLOWED_DOMAINS`, sees the admins' email addresses and the allowed domains. They are colleagues; the design and UC-17 ask for it.
- Each later row touches the view, the route's struct, the test and the panel.
