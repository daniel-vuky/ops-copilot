# Ops Copilot

A small internal tool for about 20 users and one engineer (Daniel). It watches New Relic, Azure alerts and CVEs in the stacks he runs, serves his documents to Claude over MCP, investigates alerts with Claude and suggests a fix. It never acts on the fix.

It is one Go binary on SQLite with an embedded React SPA. See [ADR 0001](docs/decisions/0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) (architecture), [ADR 0002](docs/decisions/0002-sign-in-with-google-and-an-embedded-oauth-server.md) (sign-in and access), [ADR 0003](docs/decisions/0003-investigate-through-a-locked-down-tool-surface.md) (investigator), [ADR 0004](docs/decisions/0004-settle-open-points-in-adrs-0001-0003.md) (open points of 0001–0003), [ADR 0005](docs/decisions/0005-set-conventions-for-the-sqlite-store.md) (SQLite store), [ADR 0006](docs/decisions/0006-set-conventions-for-the-job-scheduler.md) (job scheduler), [ADR 0007](docs/decisions/0007-set-conventions-for-web-sign-in-and-sessions.md) (web sign-in and sessions), [ADR 0008](docs/decisions/0008-set-conventions-for-documents.md) (documents), [ADR 0009](docs/decisions/0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md) (`/api` request bodies), [ADR 0010](docs/decisions/0010-set-conventions-for-document-search.md) (document search), [ADR 0011](docs/decisions/0011-set-conventions-for-the-oauth-server.md) (OAuth server), [ADR 0012](docs/decisions/0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) (projects, webhook URLs, secret filter), [ADR 0013](docs/decisions/0013-refine-the-secret-filter-rules-and-hook-path-redaction.md) (secret filter rules, hook path redaction), [ADR 0014](docs/decisions/0014-set-conventions-for-the-public-mcp-endpoint-and-api-keys.md) (public MCP endpoint, API keys), [ADR 0015](docs/decisions/0015-set-conventions-for-alert-ingest.md) (alert ingest), [ADR 0016](docs/decisions/0016-set-conventions-for-declared-stacks.md) (declared stacks), [ADR 0017](docs/decisions/0017-set-conventions-for-notifications.md) (notifications), [ADR 0018](docs/decisions/0018-enrich-osv-findings-with-cloudflare-zero-wire-briefings.md) (Zero Wire enrichment), [ADR 0019](docs/decisions/0019-set-conventions-for-the-server-configuration-view.md) (server configuration view), [ADR 0020](docs/decisions/0020-set-conventions-for-osv-scanning-and-cve-findings.md) (OSV scanning, CVE findings), [ADR 0021](docs/decisions/0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md) (investigator's internal endpoint and tools), [ADR 0022](docs/decisions/0022-set-conventions-for-the-new-relic-tools.md) (New Relic tools), [ADR 0023](docs/decisions/0023-set-conventions-for-the-company-mcp-proxy.md) (company MCP proxy), [ADR 0024](docs/decisions/0024-set-conventions-for-investigation-runs.md) (investigation runs), [ADR 0025](docs/decisions/0025-set-conventions-for-daily-backups.md) (daily backups), [ADR 0026](docs/decisions/0026-name-the-step-time-column-called-at.md) (step time column), [ADR 0027](docs/decisions/0027-set-conventions-for-the-investigations-screen.md) (Investigations screen), [ADR 0028](docs/decisions/0028-set-conventions-for-the-host-install-and-the-updater.md) (host install and updater), [ADR 0029](docs/decisions/0029-set-conventions-for-the-cli-investigator-and-the-read-only-root.md) (cli investigator, read-only root), [ADR 0030](docs/decisions/0030-set-conventions-for-report-notifications.md) (report notifications), [ADR 0031](docs/decisions/0031-set-conventions-for-the-dashboard-and-the-live-shell.md) (dashboard, live shell), [ADR 0032](docs/decisions/0032-set-conventions-for-retention.md) (retention), [ADR 0033](docs/decisions/0033-set-conventions-for-the-api-investigator.md) (api investigator), [ADR 0034](docs/decisions/0034-show-a-page-for-authorization-errors-of-unproven-clients.md) (authorization errors of unproven clients, registration rules), [ADR 0035](docs/decisions/0035-refuse-an-update-when-data-or-claude-is-missing.md) (updater refuses without `data/` or `claude/`), [ADR 0036](docs/decisions/0036-refuse-ambiguous-redirect-hosts-and-show-hosts-in-one-form.md) (redirect host rules, consent host line, wording of 0011) and [ADR 0037](docs/decisions/0037-judge-token-requests-when-they-are-written-and-end-grace-pairs-on-time.md) (token request timing, grace pairs, OAuth `Retry-After`). It replaces the earlier multi-service attempt in the `opts-copilot` repository. Do not bring back anything from that design unless an ADR says so.

## Sources of truth

- **ADRs:** [`docs/decisions/`](docs/decisions/). They are the highest authority in this repository. Plans, tickets, specs and chat instructions do not override them.
- **UI:** `design/ui/` when present, the visual reference for the SPA (`oc-glass.css`, `colors_and_type.css`). The `.dc.html` templates are references, not production code. Give a subagent the template file or a screenshot itself, not a description of it. After building a screen, compare its markup and classes with the template. Where an ADR or the ticket sets a difference, keep it; list what else differs, and say so when you could not see the page rendered.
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
- Implementation subagents (code, tests, docs, migrations) use `model: "opus"` at its default effort. Change the effort only when Daniel asks, and never write "think hard" or "be thorough" in a brief instead.
- Give the reviewer the artifact or diff, the relevant ADRs and the ticket's acceptance criteria, not your own conclusions. Inside a plan, what each reviewer gets is set out under "One review context file per plan" below.
- Fix the findings and run the Fable review again until no blocking finding is left (see Rule 4). If you disagree with a finding, check it against the code first (`superpowers:receiving-code-review`), then state the reason in the review summary.
- A report from a subagent or reviewer is a claim: check each point you rely on against the code or the ADR before you act on it or stop work because of it. A finding you think is wrong goes back to the same reviewer with the evidence; only its re-review closes a blocking finding (Rule 4). An approval relayed by another agent is not Daniel's approval.

### Keeping reviews and subagents cheap

- **One review context file per plan.** Write `<plan file stem>.review-context.md` beside the plan in `docs/superpowers/plans/`, together with the plan and before the plan review. It quotes verbatim, with ADR number and item, the ADR clauses the plan must honour, always including those that put a duty on review (such as ADR 0009 on the drain limit, ADR 0013 on log paths, ADR 0003 and 0014 on version bumps), then the plan's global constraints and the tickets' acceptance criteria. Never add your own conclusions to it. Update it when an ADR is accepted or the plan changes. Reviewers get it by its absolute path in the main checkout (`docs/superpowers/` is gitignored, so worktrees lack it), never pasted into the prompt.
  - The plan reviewer gets the file's path and the paths of the full ADRs, and checks that the file quotes every clause the plan touches.
  - Every task reviewer gets the file's path and reads it first, instead of whole ADR files. It still opens a full ADR when a finding depends on a clause the file does not quote.
  - The final branch reviewer gets the file's path and the paths of every ADR for the areas the branch touches, and checks the diff against them.
- **Plans pin every cross-task interface.** Each plan has an "Interfaces between tasks" table: for every name one task produces and a later task consumes, its exact signature, call order (start-up, shutdown) and constants, with the producing and consuming task numbers. The plan review checks the table is complete. A requirement found during a task that a later task must honour goes into that table and the later task's brief.
- **Implementer briefs name what to read:** the files and functions to open and the exact signatures from earlier tasks, so the implementer does not search the codebase for them. They also state the goal, what must not change, the tests that prove the task done and when to stop. Where the plan pins no approach, leave it to the implementer.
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
- **Keep this file short.** It is loaded into every session and every subagent. Point to `ADR NNNN §x` instead of restating an ADR; no progress notes or changelog (the board has them); runbooks go in `docs/`, procedures used at one moment go in a skill. A new ADR adds its link to the list at the top and its decision numbers to the area table in `pr-and-board`; it adds or changes a line in "Rules every change keeps" only when its rule cuts across areas. This applies to new text.
- **Verify before claiming, without repeating.** While working, run the tests of what you changed (one Go package: `$(make -s print-run) go test ./internal/<pkg>/...`, after `make toolchain` if the image is missing). Run `make check` once when the whole change is done, before the final branch review, and read its output before saying something works; in a plan the leading session runs it, not each implementer. Run a passed check again only when a file it covers changed since. Do not benchmark, or run old and new builds side by side, unless asked. For bugs that are hard to reproduce, migrations and the never-batched areas of Rule 3, check as much as the risk needs.
- **Stay on the task.** Do what was asked. List other worthwhile work at the end instead of doing it. The reviews, checks and board moves these rules require are part of every task.
- **CI.** `.github/workflows/check.yml` runs `make check` through the same toolchain image on every PR to `main` and every push to `main`. `main` accepts changes only through a PR whose `make check` is green; direct pushes (docs-only ones included), force-pushes and deletion of `main` are rejected for everyone, admins included. `.github/workflows/images.yml` builds and smoke-tests both images on every PR and publishes them to GHCR on every push to `main`.

## Rules every change keeps

The ADRs hold the details; read the ones for the area first (Rule 1): the list at the top names every ADR, and the area table in `pr-and-board` maps decisions to areas. These rules cut across areas:

- **Layers (0001 §1):** domain logic in `internal/<domain>/`, technology in `internal/<domain>/adapters/<tech>/`. Domain code never imports adapters or third-party packages; `internal/archtest` checks it, and its allowlist grows only by ADR.
- **Store (0001 §3, 0005 §1–2):** no CGO; one SQLite writer connection. Every write goes through the `Write` port (`BEGIN IMMEDIATE`), whose function does database work only: no network call, extraction or wait. Times are `INTEGER` Unix milliseconds in `<name>_at` columns, with "now" from the clock port.
- **Jobs (0006 §1, §7):** every handler is idempotent, because it can run again for work it already did; a payload holds ids, not content, and is never logged.
- **Web (0001 §13):** React Router, TanStack Query and hand-written API types; no UI kit.
- **Access (0002, 0007):** the allowlist is checked on every request: sessions, OAuth tokens and API keys. Every `/api` route sits behind the one guard; a public `/api` route needs a new ADR.
- **`/api` bodies (0009):** every route bounds its own body; a bound above the drain limit raises it, and that route's review weighs it. A body timeout cancels the request context, so cleanup must not rely on it.
- **Stored credentials (0002, 0004 §1):** session ids, OAuth codes and tokens, client secrets, API keys and webhook tokens are stored as SHA-256 hashes.
- **Logs (0002 §14, 0012 §9, 0013 §8–9):** never a credential. A path or URL taken from a request (path, query, `Referer`, `Location`, `redirect_uri`) is logged only in the access log's form (`logPath`); the process redactor alone does not make it safe. Proxies in front must not log `/hooks/` paths. The area's ADR says what else its log lines may hold.
- **Secret filter (0003, 0012, 0013):** alert payloads, investigator tool results and reports pass `internal/secretfilter`, which fails closed: an error means drop or refuse. Document text on public `/mcp` is not filtered (0014).
- **Tool surface (0002 §12, 0003, 0014, 0021):** public `/mcp` serves the document tools only. New Relic and the company MCP are reachable only from the investigator's endpoint on `127.0.0.1`. No investigator tool writes to an external system; the only outbound writes are notifications.
- **Outbound calls (0017, 0018, 0020, 0022, 0023):** SMTP, Chat, Zero Wire, OSV, New Relic and the company MCP use hosts fixed by a constant or the env, verified TLS, no redirects, bounded time and size. A new destination is a technical choice under Rule 2.
- **Reports (0003; CSP 0002 §6):** render as text; links only to `PUBLIC_URL`, no Markdown to HTML, no remote images. CSP is `default-src 'self'`.

## Commands

| Command | What it does |
|---|---|
| `make help` | List the targets |
| `make toolchain` | Build the pinned toolchain image (other targets build it when missing) |
| `make lint` | ESLint and `tsc` on `web/`, then shellcheck on the shell scripts, then golangci-lint |
| `make test` | Frontend tests (Vitest), then Go tests |
| `make build` | Vite build into `web/dist/app`, then the static binary into `bin/ops-copilot`, then checks the embedded UI |
| `make check` | `lint`, `test`, `build` in that order; stops at the first failure |
| `make images` | Build the `ops-copilot` and `ops-copilot-cli` images from `build/image/Dockerfile`, tagged `local` (`VERSION`, `IMAGE_TAG`) |
| `make smoke-images` | Start each image built by `make images` and check it through Docker only; run `make images smoke-images` together so `VERSION` matches |
| `make shell` | Interactive bash in the toolchain |
| `make clean` | Remove `bin` and the build output under `web/dist` |

`lint`, `test` and `build` each run a `-web` half, then a `-go` half (`test` runs `test-web`, then `test-go`); `lint` runs `lint-sh` between its halves; `build` then runs `verify-ui`, which fails unless the binary embeds the built UI. The halves (`lint-web`, `lint-sh`, `lint-go`, `test-web`, `test-go`, `build-web`, `build-go`, plus `web-deps` and `verify-ui`) are listed by `make help` and can each be run on their own.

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
