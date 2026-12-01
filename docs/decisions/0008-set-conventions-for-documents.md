# 8. Set conventions for documents

Date: 2026-11-30

## Status

Amended by [0010](0010-set-conventions-for-document-search.md) and [0012](0012-set-conventions-for-projects-webhook-urls-and-the-secret-filter.md)

Amends [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §3, §4 and §9, and [0007](0007-set-conventions-for-web-sign-in-and-sessions.md) §6 (five error codes: `400 bad_request`, `409 duplicate`, `413 too_large`, `413 quota_exceeded` and `415 unsupported_type`). Applies [0006](0006-set-conventions-for-the-job-scheduler.md) §3 and §4.

## Context

Building document upload and extraction ([UC-02 #17](https://github.com/daniel-vuky/ops-copilot/issues/17)) raised eight points that 0001 §9 leaves open. Later tickets build on each of them:

- daily backups hard-link the upload folder ([SU-10 #25](https://github.com/daniel-vuky/ops-copilot/issues/25), 0001 §4);
- search chunks and indexes the extracted text ([UC-03 #18](https://github.com/daniel-vuky/ops-copilot/issues/18));
- `get_doc` on `/mcp` serves documents by number ([UC-07 #22](https://github.com/daniel-vuky/ops-copilot/issues/22));
- reports cite documents as `doc N` ([0003](0003-investigate-through-a-locked-down-tool-surface.md) §6).

The eight points:

1. 0001 §3 and §4 put uploads on the data volume and back them up with hard links. They do not name the folder or the file layout, or say how a file is written and removed safely.
2. 0001 §9 lets a member "replace" a document without saying whether the document keeps its number, which reports cite.
3. 0001 §9 says an identical upload is not indexed twice, but not what happens to the second upload.
4. Nothing says where the extracted text lives, in what shape, or how large it may be.
5. 0001 §9 runs extraction in a child process with a minimal environment. It does not say how the file goes in, how the text comes out, or what the parent accepts.
6. 0001 §9 sets 20 MB per file and 200 MB in total as env defaults. It names no variables, and does not say what "in total" counts or what MB means.
7. 0001 §9 keeps a record of a deleted document. It does not say what the record holds, or when its file and text go.
8. 0006 asks every job kind to choose its attempts, time limit and idempotency, and the extraction job has not.

### Option A: Settle each point in the code of UC-02

- Pro: no new document.
- Con: SU-10, UC-03 and UC-07 would build on a layout and a text table that no ADR records, and changing either later means a data migration.

### Option B: One ADR for the document contract (chosen)

- Pro: the backup, search, MCP and investigation tickets have one place to read.
- Con: one more ADR.

Daniel chose option B and approved the eight decisions below, proposed in the design of UC-02.

## Decision

In this ADR, and in 0001 §9 from now on, MB means 2^20 bytes; the Knowledge screen shows the same unit. A document is "live" while it is not deleted.

1. **Upload folder (amends 0001 §3 and §4).**
   - **Layout.** Files live in `<DATA_DIR>/uploads/` (mode `0700`). Each file is stored as `uploads/<hh>/<hash>`:
     - `<hash>` is the lower-case hex SHA-256 of its bytes;
     - `<hh>` is the first two characters of `<hash>`;
     - each `<hh>` directory has mode `0700`, and each file `0600`.
   - **Writing.** An upload is streamed into a new file in `uploads/.tmp/` while it is hashed and measured.
     - The file is synced before it is renamed to its final name.
     - A file under a final name is always whole, and it is never written again.
     - A name supplied by the client never reaches the file system.
   - **One lock.** One in-process lock guards every change to a final name. It covers two things:
     - moving an upload to its final name together with the write transaction that records it;
     - every removal of a final name.
   - **Removing.** Under that lock, a removal first checks that no live document uses the hash, and leaves the file in place if one does.
   - **Refused uploads.** An upload that is refused or fails before the rename removes only its own file in `.tmp/`. When its hash already has a final name, it does not rename over it. If its write transaction fails after it created a final name, it removes that final name under the same lock, by the rule above. It never removes a final name it did not create.
   - **Start sweep.** At start, before the scheduler and the HTTP listener run, the binary:
     - removes everything in `uploads/.tmp/`;
     - removes every file under a final name that no live document uses.
   - **Backups.** Backups (0001 §4) copy `uploads/` without `.tmp/`.
2. **Replace keeps the document's number (clarifies 0001 §9).**
   - A document's number is its row id, shown as `doc N`. Document rows are never removed, so numbers only increase and are never reused. The document's page is `/knowledge/documents/N`.
   - Replacing a document keeps its number and page. The document takes:
     - the new file's name, type, size and hash;
     - the replacement's time and the member who replaced it, as its upload date and uploader.
   - Its text is cleared, and its extraction is queued again. A queued or running extraction of the previous hash is cancelled or stopped, as for a delete (decision 7).
   - The previous file and its text are removed under decision 1 and decision 7.
   - **Retrying a failed file.** A `failed` document may be replaced by a file with the same hash, which queues its extraction again.
3. **An identical upload is refused (clarifies 0001 §9).**
   - An upload or replacement is refused with `409 duplicate` when its hash equals the current file of a live document. The message names that `doc N`.
   - The one exception is a `failed` document replaced by its own file (decision 2).
   - The check is repeated in the write transaction that records the upload. It is enforced by a unique index on the hash of live documents, so at most one live document uses a hash. Deleted documents do not count.
4. **Extracted text lives in SQLite, keyed by the file's hash.**
   - **Pages.** The text is stored as pages, one row per page with text, holding the page number (from 1, in the child's order), an optional title and the text.
     - A page with no text is not stored, but keeps its number, so page citations match the file.
     - Markdown and DOCX give one page.
     - A PDF gives one page per PDF page.
     - A draw.io file gives one page per diagram page, titled with its name.
   - **Limits.** Each of these fails the extraction:
     - "text too large": the text of one file, titles included, is larger than `DOCUMENT_MAX_FILE_MB` (decision 6) in UTF-8;
     - "too many pages": the file has more than 5,000 pages;
     - "library text full": storing the file's text would take the text of all live documents above `DOCUMENT_MAX_TOTAL_MB`. Each document row records its text size, so this check sums rows, not pages.
   - **One write.** The pages are written in the same write transaction that marks the document extracted.
   - **No text.** A file whose pages hold no text other than white space is marked "No text", whatever its type (0001 §9 names the scanned PDF).
   - **States.** Document states are `extracting`, `extracted`, `no_text` and `failed`.
     - `no_text` and `failed` are final.
     - `extracted` is final until UC-03 adds `indexed`; UC-03 may then make it an in-between state.
5. **The extraction child (clarifies 0001 §9).**
   - **Start.** The parent starts the same binary, found with `os.Executable()` and never through `PATH` or `argv[0]`, as `ops-copilot extract <type> <max text bytes>`.
     - `<type>` is `markdown`, `pdf`, `docx` or `drawio`, decided by the parent (decision 6).
     - `<max text bytes>` is the text limit of decision 4, in bytes.
     - The child's working directory is `/`.
     - The child's environment is exactly `GOMEMLIMIT=400MiB` (0001 §9).
     - Its only descriptors are stdin, stdout and stderr.
     - The parent pipes the file to stdin and passes no path.
   - **What the child does.** The child does not read the configuration or open the database.
     - Where the extractor controls decompression, it bounds it: a DOCX zip entry or a compressed draw.io diagram to four times the text limit. For PDF, the PDF library decompresses streams itself, so the output limit, the 60 s limit and the memory limit apply.
     - The child raises its own `oom_score_adj`, so that the kernel kills it before the server.
     - It still runs as the server's user, so this isolation holds only while the parsers have no file-access bug.
   - **Output.** On success the child writes one JSON object, `{"pages":[{"title":"…","text":"…"}]}`, without HTML escaping, and exits 0.
   - **Refused file.** A file it cannot parse, whose text passes the limit, or with more than 5,000 pages makes it exit 3, with a short printable reason on stderr ("text too large" and "too many pages" for the last two). It stops as soon as it knows. The reason is written by our code and never quotes the file.
   - **What the parent accepts.** It reads at most four times the text limit of decision 4 from stdout, and kills the child when stdout passes that.
     - It requires one JSON object with valid UTF-8 and no NUL.
     - It enforces the limits of decision 4 on the decoded text.
     - It reads at most 4 KiB of stderr. It shows the exit-3 reason as text. On any other exit it neither stores nor logs stderr.
   - **Kills.** The parent kills the child with SIGKILL:
     - 60 s after starting it;
     - as soon as `VmRSS` in `/proc/<pid>/status`, checked every second, is above 512 MB;
     - as soon as the job attempt's context ends (stop, shutdown or the attempt's limit). This is not a failure of the file: the handler returns the context's error.
   - **Permanent failures.** These are deterministic and permanent (decision 8), each with a fixed reason:
     - output that breaks these rules;
     - an exit code other than 0 or 3;
     - a signal the parent did not send.
6. **Types and size limits (amends 0001 §9).**
   - **Type.** The type comes from the file name's extension, ignoring case:
     - `.md` or `.markdown` is `markdown`;
     - `.pdf` is `pdf`;
     - `.docx` is `docx`;
     - `.drawio` is `drawio`.
   - Any other extension is refused with `415 unsupported_type`. A file whose bytes do not match its type fails extraction.
   - **Name.** The client's name is kept for display only and is always shown as text.
     - The type is read from the name before it is cleaned or cut.
     - A name that is not valid UTF-8 is refused with `400 bad_request`.
     - Control characters are removed from it.
     - It is cut to at most 255 bytes, at a UTF-8 character boundary.
     - A request without a file, or whose name is empty after this, is refused with `400 bad_request`.
   - **Limit variables.** `DOCUMENT_MAX_FILE_MB` (default 20, at most 100) limits one file. `DOCUMENT_MAX_TOTAL_MB` (default 200, at most 1024) limits the library. Both are positive integers.
   - **File limit.** An upload over the file limit is refused with `413 too_large` while it is read, against the running byte count. Reading stops one byte past the limit.
   - **Total limit.** The library's size is the sum of the file sizes of live documents. An upload that would take it over the limit is refused with `413 quota_exceeded`.
     - For a replacement, the replaced file's size is subtracted first.
     - The total is checked before the upload is read, against its declared length when there is one, and again in the write transaction that records it. Two uploads at once cannot both pass.
7. **A deleted document keeps a record (clarifies 0001 §9).**
   - Any member can delete a document. Its row stays with:
     - its number, name, type, size and hash;
     - the time it was deleted and who deleted it.
   - Citations in old reports can therefore show it as deleted.
   - A deleted row no longer counts as using its hash (decisions 1, 3 and 6).
   - The document row holds the id of its current extraction job. In the delete's write transaction that job is cancelled if queued. If it is running, it is stopped after the commit.
   - In the same transaction, the text rows of its hash are deleted, since no other live document can use that hash (decision 3).
   - Its file is removed after the commit, under decision 1.
8. **The extraction job (applies 0006 §3 and §4).**
   - **Kind.** The kind is `doc.extract`, and one runs at a time.
   - **Payload and current job.** Its payload is `{"document_id":N,"hash":"…"}`. The job has no unique key. The document row holds the id of its current extraction job, set in the write transaction that queues it.
   - **Idempotent.** The handler continues from the document's state for the payload's hash. It does nothing unless the job is the document's current job, the document is live, holds the payload's hash and is not in a final state.
   - **Permanent failures.** These make the document `failed` at once, with their reason:
     - a file that cannot be parsed;
     - the child's 60 s limit;
     - the memory limit;
     - "text too large", "too many pages" and "library text full" (decision 4);
     - any other permanent failure of decision 5.
   - **Other errors.** Any other error, such as a busy writer or a child that cannot start, follows the default attempts of 0006 §4.
   - **Failed hook.** The kind's failed hook marks the document `failed` only if the job is the document's current job and the document is live, holds the payload's hash and is not in a final state.
   - **Attempt limit.** One attempt runs at most 2 minutes (0006 §4), which covers the child's 60 s and the write that follows. UC-03 may raise it when indexing joins this job.

## Consequences

**Easier:**

- Backups hard-link `uploads/` safely, because a file never changes once it has its final name and partial files stay in `.tmp/`.
- A re-upload, a delete and the start sweep cannot remove a file a live document uses.
- Reports keep citing the same `doc N` after the document is replaced, and a deleted document still has a name to show.
- Search (UC-03) and `get_doc` (UC-07) read text that is already split into pages with stable page numbers, in the same database, and never see a duplicate file.
- A hostile file costs one child at a time, for at most 60 s and about 512 MB plus what it allocates within one second. The child is given no path, no configuration and no descriptor beyond its standard three.

**Harder:**

- A report written before a replacement cites a `doc N` whose text has since changed. The citation shows the current document, not the version Claude read.
- A member cannot upload a second copy of a file under another name; they replace or rename instead.
- Text is capped per file, per library and at 5,000 pages. A small file whose streams decompress into more text fails instead of being cut.
- The memory check reads `/proc` and works only on Linux, where the images run. Elsewhere only the 60 s limit and `GOMEMLIMIT` apply. Between two checks a file can still allocate fast; the decompression bounds and `oom_score_adj` limit, but do not remove, the risk to the host.
- A parent buffers up to four times the text limit plus the decoded text, about 100 MB at the defaults and 500 MB at the 100 MB cap on `DOCUMENT_MAX_FILE_MB`. Raising that variable also makes large files fail on the child's fixed memory limit sooner.
- A DOCX whose `word/document.xml` decompresses to more than four times the text limit fails, even when its text is small.
- Deleted document rows grow without limit. They hold names, sizes and hashes only, no file or text.
