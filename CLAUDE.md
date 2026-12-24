# Ops Copilot

A small internal tool for about 20 users and one engineer (Daniel). It watches New Relic, Azure alerts and CVEs in the stacks he runs, serves his documents to Claude over MCP, investigates alerts with Claude and suggests a fix. It never acts on the fix.

It is one Go binary on SQLite with an embedded React SPA. See [ADR 0001](docs/decisions/0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) (architecture), [ADR 0002](docs/decisions/0002-sign-in-with-google-and-an-embedded-oauth-server.md) (sign-in and access), [ADR 0003](docs/decisions/0003-investigate-through-a-locked-down-tool-surface.md) (investigator), [ADR 0007](docs/decisions/0007-set-conventions-for-web-sign-in-and-sessions.md) (web sign-in and sessions), [ADR 0008](docs/decisions/0008-set-conventions-for-documents.md) (documents), [ADR 0009](docs/decisions/0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md) (`/api` request bodies), [ADR 0010](docs/decisions/0010-set-conventions-for-document-search.md) (document search), [ADR 0011](docs/decisions/0011-set-conventions-for-the-oauth-server.md) (OAuth server), [ADR 0012](docs/decisions/0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) (projects, webhook URLs, secret filter), [ADR 0013](docs/decisions/0013-refine-the-secret-filter-rules-and-hook-path-redaction.md) (secret filter rules, hook path redaction), [ADR 0014](docs/decisions/0014-set-conventions-for-the-public-mcp-endpoint-and-api-keys.md) (public MCP endpoint, API keys), [ADR 0015](docs/decisions/0015-set-conventions-for-alert-ingest.md) (alert ingest), [ADR 0016](docs/decisions/0016-set-conventions-for-declared-stacks.md) (declared stacks), [ADR 0017](docs/decisions/0017-set-conventions-for-notifications.md) (notifications), [ADR 0018](docs/decisions/0018-enrich-osv-findings-with-cloudflare-zero-wire-briefings.md) (Zero Wire enrichment), [ADR 0019](docs/decisions/0019-set-conventions-for-the-server-configuration-view.md) (server configuration view), [ADR 0020](docs/decisions/0020-set-conventions-for-osv-scanning-and-cve-findings.md) (OSV scanning, CVE findings), [ADR 0021](docs/decisions/0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md) (investigator's internal endpoint and tools), [ADR 0022](docs/decisions/0022-set-conventions-for-the-new-relic-tools.md) (New Relic tools), [ADR 0023](docs/decisions/0023-set-conventions-for-the-company-mcp-proxy.md) (company MCP proxy), [ADR 0024](docs/decisions/0024-set-conventions-for-investigation-runs.md) (investigation runs), [ADR 0025](docs/decisions/0025-set-conventions-for-daily-backups.md) (daily backups) and [ADR 0027](docs/decisions/0027-set-conventions-for-the-investigations-screen.md) (Investigations screen). It replaces the earlier multi-service attempt in the `opts-copilot` repository. Do not bring back anything from that design unless an ADR says so.

## Sources of truth

- **ADRs:** [`docs/decisions/`](docs/decisions/). They are the highest authority in this repository. Plans, tickets, specs and chat instructions do not override them.
- **UI:** `design/ui/` when present, the visual reference for the SPA (`oc-glass.css`, `colors_and_type.css`). The `.dc.html` templates are references, not production code.
- **Backlog:** GitHub issues on `daniel-vuky/ops-copilot`, tracked on the user project [#5 "ops-copilot"](https://github.com/users/daniel-vuky/projects/5). One epic per milestone (label `epic`); tickets are its sub-issues; "Depends on" is mirrored as blocked-by links, and a ticket is Ready when all its blockers are closed. `SU-xx` = setup ticket, `UC-xx` = use case.

## Rule 1: Always follow the ADRs, never break them

- Before you design, plan or write code, read every ADR that touches the area. Name the ADRs you relied on in the plan and in the PR.
- Never contradict an ADR, silently or "temporarily". That includes adding technology an ADR rules out or leaves out of scope: Postgres, Redis or any other external service, CGO, a UI kit or CSS-in-JS, generated API types, Keycloak or another identity server, actions or deploys executed by the tool, a separate redaction service, and so on.
- An instruction from a ticket, plan, review or chat that conflicts with an ADR does not win. Raise the conflict instead of following it.
- Accepted ADRs are immutable. The only edit allowed to an accepted ADR is its Status line when a newer ADR supersedes or amends it.
- A `Proposed` ADR is a draft under review: it may be edited in place, and no code may depend on it until it is `Accepted`.

## Rule 2: Any change to an accepted ADR needs approval and a new ADR

When a task needs something that differs from an ADR, or makes a new technical choice that later work will depend on:

1. **Stop** before writing code that depends on it.
2. **Explain** to Daniel which ADR and which clause, why it no longer fits, and the options with their trade-offs. Recommend one.
3. **Wait for Daniel's explicit approval.** No approval means no change: keep following the current ADR.
4. **Write a new ADR** with the `add-adr` skill (next number in `docs/decisions/`), as `Proposed`. It states what it supersedes or amends and links to it.
5. **Get a Fable review** of the new ADR (Rule 3) and fix its findings in place. If a fix changes the decision Daniel approved, not only its wording, go back to step 3. Then set it `Accepted`, set the old ADR's Status to `Superseded by [NNNN](NNNN-....md)` or `Amended by [NNNN](NNNN-....md)`, and land both before or with the first commit that depends on them.

Before a milestone's first ticket starts, the choices its ADRs leave to the builder are batched into one "Mx conventions" ADR, Fable-reviewed before that milestone's code. It still follows the steps above; a choice found later amends it with a new ADR.

## Rule 3: Every review step has a Fable review

- **Review steps:** spec or design review (after brainstorming), implementation plan review, every new or changed ADR, each task's code during subagent-driven development, and the final review of the whole branch before opening a PR.
- At each of these steps, dispatch a reviewer subagent with `model: "fable"` (the `code-reviewer` agent for code, a general-purpose agent for specs, plans and ADRs). Never replace it with a self-review, and never skip it because the change looks small.
- Implementation subagents (code, tests, docs, migrations) use `model: "opus"`.
- Give the reviewer the artifact or diff, the relevant ADRs and the ticket's acceptance criteria, not your own conclusions. Inside a plan, what each reviewer gets is set out under "One review context file per plan" below.
- Fix the findings and run the Fable review again until no blocking finding is left (see Rule 4). If you disagree with a finding, check it against the code first (`superpowers:receiving-code-review`), then state the reason in the review summary.

### Keeping reviews and subagents cheap

- **One review context file per plan.** Write `<plan file stem>.review-context.md` beside the plan in `docs/superpowers/plans/`, together with the plan and before the plan review. It quotes verbatim, with ADR number and item, the ADR clauses the plan must honour, always including those that put a duty on review (such as ADR 0009 on the drain limit, ADR 0013 on log paths, ADR 0003 and 0014 on version bumps), then the plan's global constraints and the tickets' acceptance criteria. Never add your own conclusions to it. Update it when an ADR is accepted or the plan changes. Reviewers get it by its absolute path in the main checkout (`docs/superpowers/` is gitignored, so worktrees lack it), never pasted into the prompt.
  - The plan reviewer gets the file's path and the paths of the full ADRs, and checks that the file quotes every clause the plan touches.
  - Every task reviewer gets the file's path and reads it first, instead of whole ADR files. It still opens a full ADR when a finding depends on a clause the file does not quote.
  - The final branch reviewer gets the file's path and the paths of every ADR for the areas the branch touches, and checks the diff against them.
- **Plans pin every cross-task interface.** Each plan has an "Interfaces between tasks" table: for every name one task produces and a later task consumes, its exact signature, call order (start-up, shutdown) and constants, with the producing and consuming task numbers. The plan review checks the table is complete. A requirement found during a task that a later task must honour goes into that table and the later task's brief.
- **Implementer briefs name what to read:** the files and functions to open and the exact signatures from earlier tasks, so the implementer does not search the codebase for them.
- **Batch mechanical tasks.** Only these kinds of task may be batched: UI copy, add-only migration files, docs, renames and plain data types. Up to 4 consecutive such tasks may share one Fable review of their combined diff. A task is never batched when its diff touches `internal/auth`, `internal/oauth`, `internal/apikeys`, `internal/secretfilter`, `internal/monitoring`, the investigator packages, `internal/platform/config`, `jobs`, `logging`, `adapters/httpserver` or `adapters/sqlite` (new add-only migration files excepted), any `httpapi`, `mcpsdk` or `childproc` adapter, `cmd/ops-copilot`, `internal/archtest`, `go.mod`, `package.json`, Dockerfiles, `.github/`, an ADR, `CLAUDE.md` or `.claude/`; or when it adds or changes a credential or token check, role check, cookie, redirect, route, middleware, header, SQL statement, log line, outbound call (HTTP, SMTP, MCP), child process, file path, goroutine, lock, shared in-memory state, timeout or shutdown step, or the rendering of report, alert or document text.
  - Record the batches in the plan; the plan review checks every batch against these lists.
  - If a batched task's diff touches a never-batched area, it leaves the batch and is reviewed alone; the batch reviewer reports any it finds.
  - When in doubt, review the task alone. A batch's review runs before any later task builds on it.
- **Reuse a reviewer only for back-to-back tasks** of the same plan and the same area (the row of the `pr-and-board` area table its diff falls under; the plan notes it per task), resumed with `SendMessage`, so it keeps the context file and design loaded. At most 3 tasks per reviewer, then a fresh one: a batch reviewer is never resumed for another task; re-reviews of the same task go to the same reviewer and do not count. A never-batched task gets a fresh reviewer when the previous one already approved code it builds on. The final branch review always uses a fresh reviewer.

## Rule 4: Review reports always cover Bug, Best Practice, Performance and Security

Every review report (Fable or otherwise) uses these four sections, in this order, and none may be left out. A section with no findings says `None found` and what was checked.

```markdown
**ADR compliance:** pass | violations: <ADR number and clause>

### Bug
- [Critical|High|Medium|Low] `path/file.go:42`: problem. Fix: concrete change.

### Best Practice
- ...

### Performance
- ...

### Security
- ...
```

- **Bug:** wrong behaviour, crashes, races, missed edge cases, broken acceptance criteria.
- **Best Practice:** ADR compliance, ports and adapters boundaries, Go and React idioms, error handling, tests, readability.
- **Performance:** memory on the 8 GB host, SQLite access (indexes, transactions, WAL, N+1), goroutine and job concurrency, bundle size, unnecessary work.
- **Security:** OAuth/OIDC flows, tokens and API keys stored hashed, allowlist checks on every request, webhook secrets, secret filtering of tool results, injection, SSRF, path traversal, secrets in logs.

**Blocking:** any open Critical or High finding, or any ADR violation. Do not open a PR while one is left. Medium and Low findings are fixed or listed in the PR with a reason or a follow-up issue.

Include the final review's four sections in the PR body.

## Rule 5: Pull requests have an assignee, labels and links

- **Branch** from `main`: `<type>/<ticket-id>-<slug>`, e.g. `feat/uc-01-google-sign-in`, `docs/su-01-adr-0001`; `no-ticket` work omits the ID (`docs/claude-md-review-flow`).
- **Commits** are conventional and end with the ticket ID: `feat(auth): add Google sign-in (UC-01)`; `no-ticket` work omits it.
- **Use the `pr-and-board` skill** when picking or starting a ticket, before any `gh pr create` (including one made by `superpowers:finishing-a-development-branch`) and after a merge. It holds the PR checklist (assignee `daniel-vuky`, one type label plus at least one `area:` label, `Closes #N` or `Refs #N`, the body) and the board status moves.
- Never merge a PR yourself. Never commit secrets, `.env` files or `.DS_Store`.

## Other rules

- **Docker first.** Every toolchain (Go, Node/pnpm, linters) runs in the pinned toolchain image through `make` (ADR 0001 §14). Do not install anything on the host (`brew`, `go install`, `npm -g`, `pip`). The host needs only Docker, `make` and `git`. If Docker is not running, ask Daniel to start Docker Desktop.
- **Language.** Talk to Daniel in Vietnamese. Code, comments, docs, ADRs, commits, issues and PRs are in English.
- **Public text.** The repository is public: issues, PRs, commits and files must not contain real hostnames, emails, tokens, webhook URLs or customer names.
- **Keep this file short.** It is loaded into every session and every subagent. Point to `ADR NNNN §x` instead of restating an ADR; no progress notes or changelog (the board has them); runbooks go in `docs/`, procedures used at one moment go in a skill. A new ADR adds at most one line to the Architecture or Security model lists, and its decision numbers to the area table in `pr-and-board`. This applies to new text.
- **Verify before claiming.** Run the checks (`make check`) and read their output before saying something works.
- **CI.** `.github/workflows/check.yml` runs `make check` through the same toolchain image on every PR to `main` and every push to `main`. `main` accepts changes only through a PR whose `make check` is green; direct pushes (docs-only ones included), force-pushes and deletion of `main` are rejected for everyone, admins included. `.github/workflows/images.yml` builds and smoke-tests both images on every PR and publishes them to GHCR on every push to `main`.

## Architecture (from ADR 0001)

- One Go module, one binary in `cmd/ops-copilot`, one container. Ports and adapters: domain logic in `internal/<domain>/`, technology in `internal/<domain>/adapters/<tech>/`. Domain code never imports adapters or vendor SDKs.
- SQLite via `modernc.org/sqlite` (no CGO), WAL mode, embedded SQL migrations applied at start. Uploaded files live on the same volume.
- One SQLite writer connection, `busy_timeout` 5 s, writes in `BEGIN IMMEDIATE`; backups and pre-migration snapshots with `VACUUM INTO`.
- Jobs run on an in-process scheduler backed by a job table (CVE scans, extraction, retention, backups, notifications, investigations: 2 running and 20 waiting by default). At start, jobs left `running` are requeued; 3 attempts by default, and a kind may set its own (ADR 0006 §4).
- Documents (ADR 0008) are stored by SHA-256 under `<DATA_DIR>/uploads/<hh>/<hash>` behind one in-process lock, and extracted by the `doc.extract` job (one at a time) in the `ops-copilot extract` child (60 s, 512 MB, environment only `GOMEMLIMIT`). Limits: `DOCUMENT_MAX_FILE_MB` (default 20) and `DOCUMENT_MAX_TOTAL_MB` (default 200).
- Backups (ADR 0025): the `platform.backup` job at 03:00 `DISPLAY_TZ` writes `<DATA_DIR>/backups/<UTC time>/` (built as `.tmp`, then renamed) with `VACUUM INTO` on its own `mode=ro` connection and the uploads hard-linked in two passes; backups and pre-migration snapshots past 14 days are deleted, never the newest complete backup.
- Search (ADR 0010): the same job then indexes the pages as chunks (at most 4,000 bytes, never across a page, split at headings the child reports beside the text) into FTS5 `porter unicode61 remove_diacritics 2`. Chunk text and queries are folded (NFKC, Adobe small caps, `đ` to `d`, CJK spaced); pages never are. Each query field becomes one quoted phrase bound as a parameter.
- Public `/mcp` (ADR 0014): the official Go MCP SDK at a pinned version, imported by adapters only; stateless, JSON answers, no stream; tool logic in `internal/docstools`; at most 4 tool calls in flight, 10 s each; one `get_doc` part is at most 24,000 bytes.
- Plain HTTP on one public port: `/api/*` (JSON), `/mcp`, `/oauth/*`, `/.well-known/*`, `/hooks/*`, `/healthz`, and the SPA for everything else. TLS belongs to the proxy in front; `PUBLIC_URL` is the external origin.
- The React + TypeScript + Vite SPA is embedded with `go:embed`. React Router and TanStack Query, hand-written API types, no UI kit.
- Images are pushed to GHCR with a commit-SHA tag and a moving `main`/`main-cli` tag: `ops-copilot` (distroless, `api` investigator) and `ops-copilot-cli` (Node and pinned Claude CLI, `cli` investigator). A deployment runs one of them.

## Security model (from ADR 0002, 0003, 0007, 0009, 0011, 0012, 0013, 0014, 0015, 0016, 0017, 0018, 0019, 0020, 0021, 0022, 0023 and 0024)

- The allowlist (env) is checked on every request: sessions, OAuth tokens and API keys. Two roles: member and admin (`ADMIN_EMAILS`).
- Web sign-in (ADR 0007): the in-progress login lives in the sealed `__Host-oc_login` cookie (per-process key, nothing written before the allowlist admits a verified email); the session is `__Host-oc_session` (7 days, no extension), stored as a SHA-256 hash. Every `/api` route sits behind one guard that checks session, allowlist, then CSRF (`X-CSRF-Token`, derived from the session, required on every method but GET, HEAD and OPTIONS); a public `/api` route needs a new ADR.
- `/api` request bodies (ADR 0009): one middleware outside the guard gives every body a read deadline (`30 s + length / 128 KiB/s`) and drains a refused body up to the largest `/api` body bound (16 drains at once), so a refusal reaches the client as JSON; a stalled body answers `400 bad_request`.
- Public `/mcp` serves the document tools only. New Relic and the company MCP are reachable only from the investigator's internal endpoint on `127.0.0.1`, with a per-run token.
- `/mcp` credentials (ADR 0014): exactly one of `Authorization: Bearer` or `x-api-key`, never the query string; an OAuth access token or an `oc_` API key, routed by shape, checked against the allowlist on every request; a foreign `Origin` answers 403; refusals are a 401 that never says which check failed (429 past 60 counted refusals per IP a minute); the SDK and the tools never see the credential headers; document text on `/mcp` is not secret-filtered. API keys are stored as SHA-256 hashes with their owner's `hd`, accepted on `/mcp` only, never on `/api/*`.
- Session ids, OAuth codes and tokens, client secrets, API keys and webhook tokens are stored as SHA-256 hashes. Webhooks authenticate with a path token; the binary redacts it from every log line, and proxies in front must not log `/hooks/` paths.
- The OAuth server (ADR 0011) lives in `internal/oauth`: client secrets, codes and tokens stored as SHA-256 hashes; pending authorizations and 30-second grace pairs in memory only; every `/oauth/*` answer `no-store`; codes, tokens, secrets and `state` never logged.
- The `cli` investigator runs `claude -p` with an allow-list of internal MCP tools only, no built-in tools and a strict MCP config, checked at start. No investigator tool writes to an external system; the only outbound writes are notifications.
- The company MCP proxy forwards only `COMPANY_MCP_TOOLS` (empty means none) and only for the run's project's repositories. New Relic tools never take raw GraphQL.
- The alert payload, every investigator tool result and every report pass the in-process secret filter, which fails closed. It is `internal/secretfilter` (ADR 0012, amended by 0013): an error means drop or refuse; identifier fields and 40-hex strings are exempt from the entropy rule only in tool output.
- Webhook tokens (ADR 0012) are checked in memory in constant time; every log line has `/hooks/` paths redacted by the process logger, and the access log redacts any path holding the word `hooks` (ADR 0013). No other log line writes a request path.
- Alert ingest (ADR 0015): after the token, at most 4 ingests (3 s wait), a 262,144-byte body, filter then one `Write` within 5 s; every retryable failure answers 503; the dedupe key hashes the raw id; nothing from a payload is logged or put in an error but the `incident_ref` of a dropped resolve.
- Declared stacks (ADR 0016): the file name is only compared with the eight accepted names; bytes are parsed in one streaming pass (64 levels, 64 KiB lines, 20,000 packages, printable-ASCII entries, no YAML library), 2 at once (5 s wait, then `503 busy`), and never kept; no package data is logged.
- Notifications (ADR 0017): SMTP only over verified TLS, Chat only to `chat.googleapis.com` with no redirect; every field passes the fail-closed sanitiser (NFKC, then every link but `PUBLIC_URL` plus a plain path becomes `[link removed]`); recipients are re-checked with `ReceivesMail` at send time; stored errors are scrubbed and never hold the webhook URL, a recipient or reply text.
- Zero Wire (ADR 0018): one constant HTTPS feed URL, no redirects, 10 s and 4 MiB, one strict XML token pass (depth 16, no directives); it only marks OSV findings, and no feed text is logged, notified or rendered as HTML.
- Server configuration view (ADR 0019): `GET /api/settings/server` answers only named rows, never a credential or any part of one, nor an `ALLOWED_EMAILS` entry that is not an admin; its packages never call `Secret.Reveal`, and a reflection test covers every `config.Config` field.
- OSV scanning (ADR 0020): one constant host, no redirects, 500 queries a batch, capped bodies and bounded scans; ids are pattern-checked before any request path; a scan stores all results or none; nothing from OSV reaches a notification or a log line, and the project name passes the secret filter.
- Investigator endpoint (ADR 0021): its own server on `127.0.0.1` and a random port, with no setting; only the token of an open run opens it, one per run, kept as a SHA-256 hash in memory; every tool call goes through `Toolset.Call`, which filters the whole result, then cuts it; no argument, result, token, path or header value is logged.
- New Relic tools (ADR 0022): two constant GraphQL `query` documents, every value a variable, one account and one constant host per region, no redirects; NRQL is checked as tokens (no `DELETE`, no `;`); on free NRQL the secret filter protects against secrets met by accident only.
- Company MCP proxy (ADR 0023): tools are `company_<name>`, names fixed by env, definitions from the server and filtered; a call leaves only when every argument is in the announced schema and the repository argument equals one of the project's byte for byte; one HTTPS URL, no redirects, a session per call, 4 MiB, 30 s; the token and the URL are never logged or shown.
- Investigation runs (ADR 0024): the payload is filtered again for the prompt, inside a nonce-delimited block; every report part is filtered with no exemption before it is stored, else none is; a step answer that fails the filter is stored as `dropped`; budgets are decided by the domain after each turn; no log line holds an email, prompt, payload or report text.
- Reports render as text. Their only links point to `PUBLIC_URL`; no Markdown becomes HTML and no remote images load. CSP is `default-src 'self'`.

## Commands

| Command | What it does |
|---|---|
| `make help` | List the targets |
| `make toolchain` | Build the pinned toolchain image (other targets build it when missing) |
| `make lint` | ESLint and `tsc` on `web/`, then golangci-lint |
| `make test` | Frontend tests (Vitest), then Go tests |
| `make build` | Vite build into `web/dist/app`, then the static binary into `bin/ops-copilot`, then checks the embedded UI |
| `make check` | `lint`, `test`, `build` in that order; stops at the first failure |
| `make images` | Build the `ops-copilot` and `ops-copilot-cli` images from `build/image/Dockerfile`, tagged `local` (`VERSION`, `IMAGE_TAG`) |
| `make smoke-images` | Start each image built by `make images` and check it through Docker only; run `make images smoke-images` together so `VERSION` matches |
| `make shell` | Interactive bash in the toolchain |
| `make clean` | Remove `bin` and the build output under `web/dist` |

`lint`, `test` and `build` each run a `-web` half, then a `-go` half (`test` runs `test-web`, then `test-go`); `build` then runs `verify-ui`, which fails unless the binary embeds the built UI. The halves (`lint-web`, `lint-go`, `test-web`, `test-go`, `build-web`, `build-go`, plus `web-deps` and `verify-ui`) are listed by `make help` and can each be run on their own.

- Run `make` from the main checkout, not a git worktree: the toolchain container mounts only the worktree directory and cannot reach the git dir it points to.
- The toolchain image tag follows the hash of `build/toolchain/Dockerfile`. Old tags stay behind (about 1.7 GB each); remove them with `docker image rm`.
- Go, golangci-lint and pnpm caches live in the `ops-copilot-cache` Docker volume. pnpm copies packages from it into `web/node_modules` (no hard links).

## Project skills

| Skill | Use it for |
|---|---|
| `add-adr` | Every new ADR (Rule 2) |
| `pr-and-board` | Starting a ticket, opening a PR, after a merge (Rule 5) |
| `create-issues`, `update-issues`, `get-board-items` | GitHub issues and the project board (through the `gh` CLI; GitHub's MCP OAuth does not work here, so there is no `.mcp.json`) |
| `golang-code-style`, `golang-error-handling`, `golang-concurrency`, `golang-testing`, `golang-security` | Writing and reviewing Go code |
| `multi-stage-dockerfile`, `docker-compose-patterns` | Toolchain image, app images, local compose |

Where each skill came from is in [`.claude/skills/SOURCES.md`](.claude/skills/SOURCES.md).
