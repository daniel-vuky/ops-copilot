---
name: pr-and-board
description: Use when picking the next ticket, starting a ticket, moving a ticket on the board, opening or updating a pull request (before any gh pr create), after a pull request merges, or closing an epic in ops-copilot. Holds the PR checklist (assignee, type and area labels, linked issues, body) and the project board status moves (Backlog, Ready, In progress, In review, Done).
---

# Pull requests and the project board

CLAUDE.md Rule 5 points here. Branch names and commit messages are in Rule 5 itself; the final Fable review that goes in the PR body is Rule 4.

## Starting a ticket

1. Pick a Ready ticket (every blocker closed) with the `get-board-items` skill.
2. Branch from an up-to-date `main`: `<type>/<ticket-id>-<slug>`.
3. Set the ticket to In progress:

   ```bash
   gh project item-edit 5 --owner daniel-vuky --url <issue-url> --field Status --value "In progress"
   ```

4. If it is the first ticket of its epic, set the epic to In progress too.

## While working

- Tick the ticket's acceptance-criteria checkboxes as they are met.

## Opening a pull request

Create the PR with everything set, e.g.:

```bash
gh pr create --base main --assignee daniel-vuky \
  --label enhancement --label area:auth \
  --title "feat(auth): add Google sign-in (UC-01)" --body-file <body.md>
```

- **Assignee:** always `daniel-vuky`.
- **Labels:** exactly one type label plus at least one `area:` label (tables below). Check them with `gh label list` first. If a label from the tables is missing, ask Daniel before creating it.
- **Linked issues:** one `Closes #N` line per ticket the PR finishes, `Refs #N` for partial work. A PR with no ticket gets the `no-ticket` label.
- **Body:** Summary, ADRs followed (and any new ADR), Ticket links, Test plan, and the final Fable review's four sections (Rule 4). The repository is public: no real hostnames, emails, tokens, webhook URLs or customer names.
- **Hosts:** a PR that changes `deploy/` says in its body that hosts must run `install.sh` again (ADR 0028, Consequences).
- **After creating it**, check with `gh pr view --json assignees,labels,body` and fix anything missing.
- Never merge a PR yourself.

| Commit type | Type label |
|---|---|
| `feat` | `enhancement` |
| `fix` | `bug` |
| `docs` (ADRs included) | `documentation` |
| `chore`, `build`, `ci`, `refactor`, `test` | `chore` |

| Area label | Covers (ADR and decision numbers) |
|---|---|
| `area:auth` | Allowlist, roles, Google sign-in, OAuth 2.1 server, API keys, webhook tokens (0002: 1–11, 13–14; 0004: 1; 0007; 0011; 0012: 3, 5–9; 0013: 8–9; 0014: 4, 8–9; 0031: 10; 0032: 5; 0034: 1–3; 0036: 1–6; 0037: 1–8) |
| `area:mcp` | Public `/mcp` docs tools (0002: 12; 0014: 1–7, 10) and the investigator's internal MCP endpoint (0003: 2–3; 0021: 1–8, 11–13; 0023: 3, 5) |
| `area:knowledge` | Document upload, extraction, FTS5 search (0001: 9; 0008; 0010; 0014: 6; 0021: 10; 0031: 8) |
| `area:monitoring` | Projects, severity, webhook ingest and dedupe (0001: 7, 8, 10; 0004: 2–3; 0012: 1–4; 0015: 1–12; 0031: 5, 10; 0032: 5) |
| `area:cve` | OSV scanning and stacks, Zero Wire enrichment (0001: 11; 0004: 4–5; 0016: 1–9, 11–15; 0018: 1–10, 12–13; 0020: 1–17, 20, 23; 0031: 7, 9) |
| `area:investigation` | Investigator modes, cli lockdown, secret filter, reports, budgets, runs, New Relic tools (0003; 0004: 6; 0012: 10–13; 0013: 1–7; 0021: 9; 0022: 1–7; 0023: 1, 4, 6–9; 0024: 1–3, 5–14, 16–17; 0026: 1–3; 0027: 1–5; 0029: 1–8, 12; 0030: 1–7, 11; 0031: 5–6, 9; 0032: 5–6; 0033: 1–2, 4–11, 13) |
| `area:notify` | SMTP and Google Chat, sanitiser, sends (0001: 12; 0017: 1–18; 0020: 13; 0030: 2–5; 0031: 11; 0032: 5–6) |
| `area:ui` | React SPA (0001: 13; 0012: 14–15; 0014: 11; 0015: 13; 0016: 16; 0017: 19; 0018: 11; 0019: 5; 0020: 18–19, 21; 0023: 10; 0024: 15; 0027: 6–19; 0029: 13; 0030: 8–10; 0031: 14–20; 0033: 12) |
| `area:platform` | Binary shape, HTTP, SQLite, backups, retention, scheduler, server configuration view (0001: 1–6; 0004: 7; 0005; 0006; 0009; 0016: 10; 0019: 1–4; 0020: 1, 22; 0022: 8; 0023: 2; 0024: 4; 0025: 1–9; 0029: 11, 13; 0031: 1–4, 12–13, 20; 0032: 1–10; 0033: 3; 0037: 7–8) |
| `area:delivery` | Toolchain, images, CI, install and updater (0001: 14–15; 0028: 1–11; 0029: 9–10, 12; 0033: 13; 0035: 1–3) |
| `adr` | Adds or changes an ADR (with `documentation`) |

`epic` marks milestone epics only; it never goes on a PR.

When a new ADR adds an area or decision numbers, update this table in the same PR.

## Board flow

Project [#5 "ops-copilot"](https://github.com/users/daniel-vuky/projects/5).

| Status | Meaning | How it gets there |
|---|---|---|
| Backlog | At least one blocker is open | "Item added to project" workflow |
| Ready | Every blocker is closed | You, after a merge closes the last blocker, or when picking the next ticket |
| In progress | A branch exists for it | You, when starting the ticket |
| In review | A PR with `Closes #N` is open | "Pull request linked to issue" workflow |
| Done | Issue closed (PR merged into `main`) | "Item closed" workflow |

- A PR for partial work uses `Refs #N`, which creates no link: the ticket stays In progress. Only the PR that finishes it says `Closes #N`.
- A draft PR with `Closes #N` moves the ticket to In review at once; open a PR as draft only when it really is ready for review, or set the ticket back to In progress.
- After `gh pr create` for a PR that is ready for review, check the ticket shows In review; if not, set it with `gh project item-edit 5 --owner daniel-vuky --url <issue-url> --field Status --value "In review"`.
- "Auto-close issue" stays on: a card dragged to Done is closed too.

## After a merge

- Move every ticket whose blockers are now all closed to Ready.
- Close an epic when all its sub-issues are closed.
