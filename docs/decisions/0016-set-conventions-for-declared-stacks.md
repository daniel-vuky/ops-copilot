# 16. Set conventions for declared stacks

Date: 2026-12-09

## Status

Accepted

Clarifies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §11 (what each accepted file gives, what "guessed" means, how names are normalised) and [0004](0004-settle-open-points-in-adrs-0001-0003.md) §4 (the variable `STACK_MAX_FILE_MB` and how the parsers bound their work, as 0004's Consequences ask). Amends [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §6 (one more `/api` error code, `503 busy`, decision 10). Builds on [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md) §1, §4 and §14 without changing any of their clauses ("Unassigned" has no stack; stack routes under `/api/projects/{id}`; a new section on the Projects screen), so 0012's Status is unchanged. Applies [0005](0005-set-conventions-for-the-sqlite-store.md) §1 and §2 to the new tables and every write, [0008](0008-set-conventions-for-documents.md) §6 (the multipart `file` part, `413 too_large` while read, `415 unsupported_type`, `400 bad_request`) and [0009](0009-set-a-read-deadline-for-api-request-bodies-and-drain-refused-ones.md) §2 and §3 (read deadline; the drain limit is the largest `/api` body bound).

## Context

[UC-14 #31](https://github.com/daniel-vuky/ops-copilot/issues/31) lets any member declare a project's stack: upload one of the eight files 0001 §11 accepts, or enter packages by hand. [UC-16 #33](https://github.com/daniel-vuky/ops-copilot/issues/33) then scans those packages with OSV daily, so what is stored here is what gets scanned. 0001 §11 names the files and says versions from ranges are "guessed"; 0004 §4 caps a file at 10 MB and its Consequences say the cap does not bound the parser's work. Open points:

1. which package owns the stack, and where the eight file formats are read;
2. the tables, and what UC-16 may rely on in them;
3. what each format gives, how a version is guessed, and how names are compared;
4. how a hostile file under the cap is kept from exhausting memory or CPU, and how many parses run at once;
5. the routes, the answers, and what is logged.

Lockfiles were generated with npm 6, 7 and 10, pnpm 7, 8, 9, 10 and 11, and Yarn 1 and 4 to check the rules below against real files. pnpm writes flow collections on value lines (`resolution: {integrity: …}`) in every version, and pnpm 11 and later may put a separate YAML document (`---`) before the app's, holding pnpm's own environment (config dependencies and the package manager); this repository's own `web/pnpm-lock.yaml` is such a file.

### Option A: A new `stacks` domain; the parsers as an adapter behind a port (chosen)

- Pro: the formats stay out of domain code; UC-16 adds scans and findings beside it without moving anything.
- Con: one more domain package.

### Option B: Inside `projects`

- Pro: fewer packages.
- Con: `projects` (0012) gains a second concern with its own limits, parsers and a large table, and UC-16 would import it for packages.

### Option C: Keep the uploaded file and parse it in a job, as documents do

- Rejected: the screen needs the package count and the "guessed" note at once; a bounded parse of 10 MB takes milliseconds; keeping files adds disk, backup and retention work for bytes nobody reads again.

### Option D: Read `pnpm-lock.yaml` with a YAML library

- Rejected: no Go YAML library reads a document as a bounded stream; a node tree of a hostile 10 MB file takes hundreds of MB in-process, so 0004's Consequences would need a child process as for `extract`. A line scanner over the shape pnpm writes is linear and constant in memory.

Daniel asked that every open question of this ticket be settled by following the Fable review's recommendation without asking him, and that an ADR settled this way be accepted on that delegated approval, with a note at the top of the pull request that lands it. The decisions below are the recommendations of the Fable design and ADR reviews of UC-14.

## Decision

### Packages

1. **Owners.**
   - `internal/stacks` is a domain package: the accepted names and their ecosystems, name normalisation, the hand-entry rules, the `Service` and the `Repository` port. It declares its own small port to ask whether a project exists, and imports `projects` only for `UnassignedID`.
   - The eight parsers live in `internal/stacks/adapters/manifest`, standard library only, behind a `Parser` port that reads a stream. Each parse runs under `recover`, which turns a panic into a fixed error. Each parser has a Go fuzz target seeded with its fixtures.
   - SQLite lives in `internal/stacks/adapters/sqlite`, HTTP in `internal/stacks/adapters/httpapi`.
   - The multipart reading of documents (`withFile` and its helpers in `internal/knowledge/adapters/httpapi`) moves to `internal/platform/adapters/httpserver`, and both upload routes use it.

### Tables

2. **Tables** (migration `0010_stacks.sql`, `STRICT`, ms times):
   - `stack_files`: `id` AUTOINCREMENT; `project_id` → `projects` (cascade); `name` (one of the eight names, a `CHECK`); `ecosystem` (`npm`|`Packagist`|`Go`|`PyPI`); `package_count` (≥ 0); `guessed` (0 or 1: at least one of its packages is guessed); `uploaded_at`. Unique `(project_id, name)`. `CHECK (project_id <> 1)`.
   - `stack_packages`: `id` AUTOINCREMENT; `project_id` → `projects` (cascade); `file_id` → `stack_files` (cascade), NULL for a hand entry; `ecosystem` (`npm`|`Packagist`|`Go`|`PyPI`|`Other`); `name`; `version`; `guessed` (0 or 1); `created_at`.
   - Backstop `CHECK`s on `stack_packages`: `name` 1–512 bytes and `version` at most 128 bytes, neither holding NUL; `ecosystem <> 'Other' OR file_id IS NULL`; `guessed = 0 OR file_id IS NOT NULL`; `version <> '' OR guessed = 1`; `project_id <> 1`.
   - Two indexes on `stack_packages`: `(file_id)`, which serves the cascade; and a unique `(project_id, ecosystem, name, version) WHERE file_id IS NULL`, which keeps hand entries unique and serves reading them. UC-16 adds the indexes its queries need in its own migration.
   - `version = ''` means "unknown": a range with no lower bound (decision 5). UC-16 decides whether such a package is queried without a version or listed as not scanned.
   - Package ids change on every re-upload. UC-16 keys findings on project, ecosystem, name and advisory, never on `stack_packages.id`, so ignore state and first-seen dates survive a new upload.
   - The uploaded bytes are never stored or written to disk.

### Files

3. **Accepted names.** The multipart part's file name (Go's `Part.FileName()`, already a base name) is compared byte for byte with the list: `composer.lock` and `composer.json` give Packagist; `package-lock.json`, `package.json`, `pnpm-lock.yaml` and `yarn.lock` give npm; `go.mod` gives Go; `requirements.txt` gives PyPI. Any other name, `go.sum` included, answers `415 unsupported_type` with a fixed message listing the names (for `go.sum`, saying it lists modules that are never built). The stored and logged name is the constant from the list, never the client's string.
4. **What each file gives.** A lockfile entry whose version (after an `npm:` alias is resolved) does not start with a digit after an optional `v`, or whose source is not the registry, is skipped. The source is read per format: `package-lock` v1, the `version` value after the alias is resolved; v2/v3, `link: true`, or a `resolved` starting with `git` or `file:`; Yarn 1, the first spec's range, after an alias is resolved, when it holds a protocol other than `npm:` or a `/`; Berry, the resolution's protocol; pnpm, the key's version part. A format the parser does not know fails closed with `400 bad_request` and a fixed message; it never looks like a stack with few packages. The minimum shapes are: `composer.lock` has a `packages` array; `composer.json`, `package.json` and `package-lock.json` are one JSON object; `go.mod` has a `module` line; `yarn.lock` and `pnpm-lock.yaml` as below; a `requirements.txt` line that is not a requirement, an option, a comment or blank refuses the file with its line number.
   - `composer.lock`: the `packages` and `packages-dev` arrays, `name` and `version` (a leading `v` stripped); exact.
   - `composer.json`: `require` and `require-dev`; any name without `/` is a platform package (`php`, `ext-*`, `hhvm`, …) and is skipped; versions follow decision 5.
   - `package-lock.json`: `lockfileVersion` must be 1, 2 or 3 and must come before `packages` and `dependencies` (npm writes it third), else `400`; it decides which member is read, so one pass holds one set. For 2 and 3, only `packages` is read: keys without `node_modules/` (the root and workspace members) are skipped, as are entries with `link: true`; the name is the entry's `name` member when present (npm aliases), else the key's last `node_modules/` segment. For 1, `dependencies` is read recursively; a `version` of `npm:real@x` names `real`. Exact.
   - `package.json`: `dependencies`, `devDependencies` and `optionalDependencies`; an `npm:real@range` spec names `real`; a spec that is not a version or range is skipped; versions follow decision 5.
   - `pnpm-lock.yaml`: a line scanner, never a YAML library.
     - **Documents.** A `---` line starts a document; a leading `---` (line 1 of a real file) opens the first document, not an empty one. Each document is scanned on its own; a `---` discards the earlier document's packages and its format refusal (version, key shape, inline value, count), and the answer is the last document's result. Earlier documents are pnpm's environment, so their format never refuses the file; the file-level bounds (a line over 64 KiB, not UTF-8) always do.
     - **Lines read.** `lockfileVersion` is read as an inline scalar, quoted or not, and must be 5.x, 6.x or 9.x, else `400` "not supported". The `packages:` line must have an empty value. Each 2-space key line under `packages:` must end at its `:`. Every other column-0 key and its block, and every line deeper than the package keys, are skipped unread.
     - **Refusals.** An inline value on the `packages:` line or on one of its key lines (anchor `&`, alias `*`, tag `!`, flow collection or scalar), or `? ` key syntax there, refuses the file. So nothing is resolved and no alias can expand.
     - **Keys.** v5 `/name/version` (the version cut at the first `_`, which starts a peer suffix), v6 `/name@version`, v9 `name@version`, quoted or not. A `(…)` suffix is cut at the first `(` before the name is split at the last `@`, since suffixes hold `@` and `/`. A key without its version's shape (git or tarball entries such as `github.com/user/repo/<sha>` or `file:x.tgz`) is skipped. Exact.
   - `yarn.lock`: a line scanner. The file must have a comment line `# yarn lockfile v1` before its first entry (Yarn 1) or a `__metadata:` key (Berry), else `400`. Yarn 1: the header `"spec", "spec":` then `  version "x"`; an `alias@npm:real@range` spec names `real`. Berry: name and version come from the `resolution: "name@npm:x"` line, and only `npm:` resolutions are kept (this skips workspaces, aliases' own keys, `portal:`, `file:`, `exec:`, `patch:` and git). Exact.
   - `go.mod`: `require` lines and blocks, `// indirect` included; quoted paths accepted; `replace old [v] => new v` replaces the module (only that version of it when the left side has one), and a replacement with a local path drops it; every other directive (`go`, `toolchain`, `godebug`, `tool`, `ignore`, `exclude`, `retract`) is ignored. `require`, `replace` and the ignored directives come in line and block form. A leading `v` is stripped. Exact. The Go runtime is not read from `go`/`toolchain`, which state a minimum; it can be entered by hand as `Go` / `stdlib` / version.
   - `requirements.txt`: one requirement per logical line (backslash continuations joined, the joined line bounded like a physical one); comments, blank lines, option lines (`-r`, `-c`, `-e`, `--index-url`, …) and URL, path or `name @ url` requirements are skipped; per-requirement options (`--hash=…`), extras and environment markers are dropped. `==` or `===` with one version (no `*`) is exact; anything else follows decision 5.
   - Every file: a UTF-8 BOM is stripped and CRLF is accepted; a file that is not UTF-8 (such as UTF-16 from PowerShell) is refused with a fixed "not UTF-8" message.
   - Duplicates within one file (same normalised name and version) are collapsed.
5. **Guessed versions** (manifests only: `composer.json`, `package.json`, `requirements.txt`). One exact version, bare or with `=` or `==`, is not guessed; in `package.json` only a full three-part version is exact, and a partial one (`1.2`, `1`) is an X-range, guessed with the missing parts as `0`. Composer bare `1.2` and PyPI `==1.2` stay exact. Anything else is guessed, and the guess is the lowest lower bound:
   - alternatives split on `||` (and on a single `|` for Composer); inside one, an operator is joined to the version after it even across spaces (`>= 1.0`), then constraints split on whitespace and `,`; if any alternative has no lower bound (`<2 || ^3`), the guess is `''`;
   - `^`, `~`, `~=`, `>=`, `>`, `=`, `==` and a bare version give a lower bound; `<`, `<=` and `!=` give none; a hyphen range `a - b` gives `a`;
   - a leading `v` is stripped; `x` and `*` parts become `0`; Composer `@stability`, `#ref` and ` as alias` are dropped;
   - `*`, an empty constraint, a bare PyPI name, `dev-*` or `*-dev` branches and npm dist-tags give `''`;
   - in `package.json`, a spec that still holds `:` or `/` after alias handling (`workspace:`, `catalog:`, `file:`, git, `user/repo`, URLs) is skipped, and any other spec that is not a version or range is a dist-tag (`latest`, `next`), giving `''`.
6. **Names.** One domain function normalises a name per ecosystem, for file entries and hand entries alike, before duplicates are checked: Packagist is ASCII lower-cased; PyPI follows PEP 503 (lower case, runs of `-`, `_` and `.` become `-`); npm, Go and Other are kept as given. Go and Packagist versions lose one leading `v` before a digit, for file and hand entries alike. After the skips of decision 4, a file entry's name and version must be printable ASCII without spaces (0x21–0x7E), with the name 1–512 bytes and the version at most 128 bytes; an entry outside this refuses the file.

### Bounds

7. **Size.** `STACK_MAX_FILE_MB` (MB = 2^20 bytes), default 10, at most 50, a positive integer. A declared length over the limit plus 1 MiB (multipart framing) answers `413 too_large` before reading; the body is bounded at that length and the file part at the limit, counted while read, `413 too_large`. `cmd/ops-copilot` sets the drain limit (0009 §3) to the larger of the documents bound and this one. At most 50 it stays below the documents cap of 100 that 0009 already costed, so a larger setting raises the drain limit only within that cost.
8. **Work.** Every parser reads in one streaming pass and enforces its bounds as entries arrive:
   - JSON: `json.Decoder.Token` reaches the member and entries are handled one at a time; no map or array of entries is decoded whole. Depth is counted on every token, including members that are skipped; nesting deeper than 64 refuses the file.
   - Lines: a physical or joined logical line over 64 KiB refuses the file.
   - Count: at most 20,000 distinct packages per file; the 20,001st refuses the file.
   - Memory per parse is bounded by the decoder's buffer (at most the file) plus the distinct entries (at most 20,000 of 640 bytes), so about 2 × the limit plus 13 MB.
   - No parse deadline: these bounds make parsing linear in the input, and the 0009 §2 read deadline bounds the read.
9. **Concurrency.** At most 2 stack files are parsed and written at once. A request reaches the slot only after its project id is known (`404`) and is not "Unassigned" (`400`), its declared length passed (`413`) and its `file` part header has been read and its name accepted (`415`). It then waits at most 5 s for a slot, else answers `503 busy` with `Retry-After: 5`. The slot is held while the part is streamed and parsed and through the `Write`, so the memory bound of decision 8 holds for the whole process: at most two parse results exist at a time.

### Writes and routes

10. **Error code (amends 0007 §6).** One more code, `503 busy`: a bounded resource stayed taken past its wait. It carries `Retry-After` in seconds. The SPA shows it as "busy, try again".
11. **Writes.** An upload parses fully before any write. One `Write` then deletes the project's file of the same name (its packages cascade) and inserts the new file and its packages, in multi-row `INSERT`s of at most 100 rows. A refused file writes nothing and keeps the old one. Removing a file deletes it and its packages in one `Write`. Stack writes do not change `projects.updated_at`.
12. **Hand entries.** Ecosystem `npm`, `Packagist`, `Go`, `PyPI` or `Other`; name and version trimmed, both required, then normalised (decision 6).
    - For the four scanned ecosystems, name and version are printable ASCII without spaces, the name 1–512 bytes, the version 1–128 bytes; a Go name needs no dot or slash (`stdlib`).
    - For `Other`, both are 1–512 and 1–128 bytes of UTF-8 without Cc, Cf, Zl or Zp characters; inner spaces are allowed.
    - Hand entries are never guessed. A second entry equal after normalisation answers `409 duplicate`. At most 500 per project; the 501st answers `400 bad_request`.
    - `Other` entries are never scanned, and the screen says "Not scanned".
13. **"Unassigned" (builds on 0012 §1).** It has no stack. `GET` on its stack answers `200` with an empty stack; every write answers `400 bad_request`; its editor shows no stack section.
14. **Routes** (builds on 0012 §4; behind the `/api` guard; any member; errors use the envelope of 0007 §6 and the codes of 0007, 0008 and decision 10, without the `field`/`entry` members of 0012 §4):
    - `GET /api/projects/{id}/stack` answers `200` with the stack: `{"package_count", "display_tz", "files": [{"id", "name", "ecosystem", "package_count", "guessed", "uploaded_at"}], "packages": [{"id", "ecosystem", "name", "version", "scanned"}]}`. `package_count` is the sum of the files' counts plus the hand entries; `packages` are the hand entries only; `scanned` is false only for `Other`; times are RFC 3339 in UTC.
    - `POST /api/projects/{id}/stack/files` (multipart, part `file`) answers `200` with the stack.
    - `DELETE /api/projects/{id}/stack/files/{fileID}` answers `200` with the stack.
    - `POST /api/projects/{id}/stack/packages` (one JSON object `{"ecosystem", "name", "version"}` of at most 4 KiB; a larger one answers `413 too_large`; unknown, repeated, missing or mistyped members answer `400 bad_request`) answers `201` with the stack.
    - `DELETE /api/projects/{id}/stack/packages/{packageID}` answers `200` with the stack.
    - An id that is not a canonical positive decimal, an unknown project, or a file or package id of another project answers `404 not_found`.
15. **Logging and messages.** One info line per upload, removal and hand-entry change: `project_id`, the name constant or `by_hand`, `package_count` and the outcome. Never a package name, a version, the client's file name or any file content. A refused file logs at info with its fixed reason. Messages to the client are fixed strings, with at most a line number; they never quote file content.

### Screen

16. **Declared stack section (builds on 0012 §14).** In the project editor of an existing project other than "Unassigned", "Declared stack · N packages" as `design/ui/Projects.dc.html` shows, without "See findings" (UC-16):
    - an upload label listing the accepted names;
    - the file list: name, package count, ecosystem, upload date in `display_tz`, Remove, and when guessed "ranges, so versions are guessed. Upload the lockfile for exact results." (for `requirements.txt`: "… Pin versions with == for exact results.");
    - the hand-entry table: Ecosystem, Package, Version, Scanned ("Yes" or a "Not scanned" tag), Remove, and an add row;
    - errors as text next to the control that caused them.

## Consequences

**Easier:**

- UC-16 reads every package of every project with its ecosystem, version and guess flag from one table, and keys findings so they survive re-uploads.
- A hostile file under the cap costs at most a linear pass and a bounded map; no YAML alias can expand, and a parser panic answers a fixed error.
- A format the parsers do not know is refused loudly instead of declaring a near-empty stack.

**Harder:**

- One file per name per project: a monorepo with several `package-lock.json` files, or a `requirements-dev.txt`, needs one upload per project or hand entries.
- Bytes are not kept, so a fix to a parser needs the file uploaded again.
- A pinned manifest still lacks transitive packages; only lockfiles give them.
- pnpm lockfile versions other than 5.x, 6.x and 9.x are refused until a later change adds them.
- Git, URL, local-path and branch-version (`dev-*`) dependencies are left out of the stack without a note on the screen.
- pnpm's environment document (config dependencies and the package manager) is not part of the stack.
- A `package-lock.json` whose `lockfileVersion` comes after its `packages` or `dependencies` member (npm never writes one) is refused.
- `stack_packages.project_id` has no index of its own; whoever adds project deletion adds one.
- A third upload past two waits up to 5 s and may answer `503 busy`, also while the writer is busy with another stack write.
- Line scanners follow the shape pnpm and Yarn write today; a format change upstream is refused until the scanners follow it.
- Packages with an unknown version (`''`) may be reported loosely or not scanned, as UC-16 decides.
- The Go runtime and other platform software (PHP, nginx) must be entered by hand.
