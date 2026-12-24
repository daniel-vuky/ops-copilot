# Skill sources

Where each project skill came from, so it can be updated or audited later. Unless listed under "Written for this repository", they were moved from the earlier `opts-copilot` repository on 2026-11-27.

## Written for this repository

| Skill | Notes |
|---|---|
| pr-and-board | Moved out of CLAUDE.md Rule 5 on 2026-12-08: PR checklist, label tables, board flow |

## Copied from sales-and-ordering-guide (internal)

| Skill | Notes |
|---|---|
| add-adr | Uses `.adr-dir` at repo root (`docs/decisions`) |
| create-issues | Runs through the `gh` CLI |
| update-issues | Runs through the `gh` CLI |
| get-board-items | Runs through the `gh` CLI |

## Third-party (reviewed 2026-11-23 before install)

| Skill | Source | Commit | License |
|---|---|---|---|
| golang-code-style | samber/cc-skills-golang | d68d80a | MIT |
| golang-testing | samber/cc-skills-golang | d68d80a | MIT |
| golang-error-handling | samber/cc-skills-golang | d68d80a | MIT |
| golang-security | samber/cc-skills-golang | d68d80a | MIT |
| golang-concurrency | samber/cc-skills-golang | d68d80a | MIT |
| multi-stage-dockerfile | github/awesome-copilot | f10fdb8 | MIT |
| docker-compose-patterns | docker/skills | caeee20 | Apache-2.0 |

Local changes:
- `add-adr` recommends `Proposed` as the status of a new ADR (CLAUDE.md Rule 2: an ADR is `Proposed` until its Fable review is done).
- `evals/` folders and `docker-compose-patterns/agents/` removed (authoring and test data, not used at runtime).
- `allowed-tools` removed from the five `golang-*` skills. Upstream pre-approves `Bash(git:*)`, `WebFetch`, `Agent` and others while the skill is active; removing it keeps the session's normal permission prompts.
- "Thinking mode" line (reason as thoroughly as possible, `ultrathink`) removed from `golang-security` and `golang-testing` on 2026-12-24: on current models the effort level sets the depth, not a prompt line.

Not carried over from `opts-copilot`:
- `pgvector-semantic-search`: ADR 0001 replaces Postgres + pgvector with SQLite FTS5.
