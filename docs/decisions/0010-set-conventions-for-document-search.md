# 10. Set conventions for document search

Date: 2026-11-30

## Status

Amended by [0014](0014-set-conventions-for-the-public-mcp-endpoint-and-api-keys.md) and [0021](0021-set-conventions-for-the-investigators-internal-endpoint-and-tools.md)

Amends [0008](0008-set-conventions-for-documents.md) §4, §5, §7 and §8. Clarifies [0001](0001-build-ops-copilot-as-one-go-binary-on-sqlite.md) §9. Applies [0006](0006-set-conventions-for-the-job-scheduler.md) §3 and §4.

## Context

Search ([UC-03 #18](https://github.com/daniel-vuky/ops-copilot/issues/18)) splits the extracted text of 0008 §4 into chunks and indexes them with SQLite FTS5 (`porter unicode61`, BM25), as 0001 §9 decides. Search folding ([SU-24 #70](https://github.com/daniel-vuky/ops-copilot/issues/70)) must make text from Chrome's "Save as PDF" findable: Chrome's `/ToUnicode` maps turn some common CJK characters into Kangxi radicals (`文` becomes U+2F42) and small caps into private-use code points (U+F765). `search_docs` and `get_doc` on `/mcp` ([UC-07 #22](https://github.com/daniel-vuky/ops-copilot/issues/22)) and the investigator's document tools (0003 §3) build on the same chunks and text. `get_doc` serves one section or page at a time, and a tool that can return more than 32,000 characters takes an offset or a page.

0001 §9 fixes the engine but leaves open:

1. where headings come from; a DOCX loses its heading styles in extraction, and 0008 §4 stores its text as one page;
2. how big a chunk is, and what bounds the number of chunks of one file;
3. how the text is folded so the same terms match, without changing the text a document shows;
4. how a member's input becomes an FTS5 query;
5. where indexing runs and how it fits the extraction job, the states and the delete of 0008;
6. how a long page is read.

### Option A: Mark DOCX headings in the text

The DOCX extractor writes a heading as `#` × level, a space and its text, and the chunker reads Markdown headings in both.

- Pro: no change to the child's output.
- Con: the stored and returned text of a DOCX is no longer the file's text (0001 §9, 0008 §4). A paragraph that starts with `#` becomes a false heading.

### Option B: Headings beside the text (chosen)

The child returns, for each page, the positions of its headings. The text stays as the file holds it.

- Pro: the text is unchanged; Markdown and DOCX headings take one path; `get_doc` can serve a section as a byte range of the page.
- Con: the child's output and the page table grow by one field.

### Folding: a custom FTS5 tokenizer, or folding in Go (chosen)

`modernc.org/sqlite` is transpiled C, and a tokenizer registered from Go goes through C function pointers in that API. Folding in Go before indexing and before querying keeps the `porter unicode61` tokenizer of 0001 §9. The folded text is then stored in the chunks, which FTS5 reads for snippets.

Daniel chose option B and approved the decisions below.

## Decision

1. **Headings travel beside the text (amends 0008 §4 and §5).**
   - Each page of the child's output may hold `"headings":[{"offset":N,"level":L,"title":"…"}]`:
     - `offset` is the byte offset in the page's text where the heading's line or paragraph starts;
     - `level` is 1 to 6;
     - `title` is the heading's text, with surrounding white space removed.
   - **What the child sends.** It omits a heading whose title is empty. It cuts a title to 1,000 bytes at a UTF-8 boundary. It sends at most 20,000 headings for a file and ignores later ones, whose text then belongs to the last heading sent.
   - **What the parent accepts.** Offsets strictly increase within each page, and each is between 0 and the length of its page's text, on a UTF-8 boundary. Each level is 1 to 6. Each title is non-empty, at most 1,000 bytes, valid UTF-8 and without NUL. At most 20,000 headings in all. Anything else breaks the rules of 0008 §5 and fails extraction.
   - Heading titles are copies of the text, so they do not count in the text size of 0008 §4. They count in the four-times bound on the child's output.
   - **Markdown.** A heading is an ATX heading: a line with up to 3 spaces, then 1 to 6 `#`, then a space, a tab or the end of the line. Its title is the rest of the line without the closing run of `#` (when a space or tab precedes it). Lines inside a fenced code block are not headings: a fence opens with a line of up to 3 spaces and then at least three backticks or tildes (a backtick fence whose rest of the line holds another backtick does not open, as in CommonMark), and closes with a line of up to 3 spaces and at least as many of the same character, followed only by spaces or tabs. An unclosed fence runs to the end of the file. A file that starts with a `---` line (trailing spaces or tabs allowed) keeps that front matter, up to the next `---` line, out of the heading search; without a later `---` line there is no front matter. A leading byte-order mark and CRLF line ends are read as if absent; offsets still point into the stored text, which is unchanged.
   - **DOCX.** A paragraph's level comes from, in this order:
     - its own `w:outlineLvl` 0 to 8, giving level `outlineLvl` + 1;
     - its style's name, compared without case, `Title` (level 1) or `heading 1` to `heading 9` (level N), from `w:name` in `word/styles.xml`, never from the style id, which is localized;
     - its style's `w:outlineLvl`.
     A `w:outlineLvl` of 9 means body text: it gives no heading and stops the lookup. A style that has none of these takes them from its `basedOn` style, followed at most 16 steps. Only the first 10,000 paragraph styles are read; a file with more is treated as having no styles. Levels above 6 become 6. `word/styles.xml` is read under the same decompression bound as `word/document.xml` (0008 §5). When it is missing or cannot be parsed, only paragraph `w:outlineLvl` makes headings, and the file does not fail.
   - PDF and draw.io pages have no headings.
   - Headings are stored with their page, so a page can be indexed again without the file.
2. **Chunks (clarifies 0001 §9).**
   - **Sections.** A file's sections are numbered from 0 in order. Section 0 is the text before the first heading; each heading opens the next section, which runs to the next heading. Sections are cut at page ends. A draw.io file has no headings: each of its stored pages is one section, numbered from 0 in page order, so the first stored page is section 0. A section's title is its heading's title, or for a draw.io page, the page's title when the page has no heading. A section title is cut to 1,000 bytes at a UTF-8 boundary, and its folded form to 2,048 bytes, so a long draw.io page title cannot be copied onto every chunk of its page.
   - **Pieces.** Each part of a section on one page is cut into pieces of at most 4,000 bytes: at the last blank line, else line break, else space, else UTF-8 boundary before that size.
   - **Merging.** A piece shorter than 1,000 bytes is merged into the next piece of the same page while the result stays within 4,000 bytes. Split only at headings, a file with a heading on every line would make one chunk per line, and deleting them would hold the one writer for minutes. Merging bounds that, and the section of each chunk is still known.
   - A chunk records:
     - its hash, and its sequence number in the file, from 1;
     - its page, and the start and end byte offsets of its text in the page's text;
     - its first and last section;
     - its section: the section of its longest piece, the first on a tie;
     - its folded text (decision 3), and the folded title of its section.
   - A chunk whose text is only white space is dropped.
   - **Bound.** A file has at most about one chunk per 1,000 bytes of text plus one per page: about 26,000 at the default `DOCUMENT_MAX_FILE_MB` of 20, and about 110,000 at its cap of 100.
   - A nullable vector column is kept on chunks, and an `Embedder` port with no implementation is declared, for hybrid search later (0001 §9).
3. **Folding.** One fold applies to chunk text and section titles before they are stored, and to every query. Pages, headings and everything a document shows are never folded. The steps run in this order:
   1. Invalid UTF-8 becomes U+FFFD.
   2. Unicode NFKC, with `golang.org/x/text/unicode/norm`. It maps the Kangxi radicals and other compatibility characters to their unified forms.
   3. Adobe's private-use small caps U+F761 to U+F77A become `a` to `z`, and old-style figures U+F730 to U+F739 become `0` to `9`.
   4. `Đ` (U+0110) becomes `D` and `đ` (U+0111) becomes `d`: no Unicode decomposition removes their stroke, so `remove_diacritics` leaves them.
   5. Every other private-use code point becomes a space: unicode61 treats them as letters, so they would glue words together.
   6. NUL and the other C0 controls except tab and line feed, and U+007F, become spaces.
   7. A space is put before and after every Han, Hiragana and Katakana code point, so each is a token: unicode61 does not segment CJK, so a word inside a run of characters would not match otherwise.
   - A folded chunk text is cut to at most 8,192 bytes at a UTF-8 boundary. NFKC can grow text up to 11 times in UTF-8 bytes.
   - A stored folded text never holds U+0002 or U+0003, which mark hits in snippets.
4. **Index and queries.**
   - The FTS5 table indexes two columns of each chunk, its folded section title and its folded text, with the tokenizer `porter unicode61 remove_diacritics 2`. The option keeps 0001 §9's tokenizer and removes diacritics also from letters that carry more than one, as Vietnamese does, so `mot` finds `một`; with fold step 4, `duong` finds `đường`.
   - **From input to query, in this order:**
     1. The input is cut to 500 bytes at a UTF-8 boundary.
     2. It is split at white space into fields.
     3. Each field is folded by steps 1 to 6 of decision 3. A field over 256 bytes is then dropped, and so is one without a letter or number.
     4. Its `"` become spaces. This comes after NFKC, which turns U+FF02 into `"`.
     5. It gets the CJK spacing of step 7 of decision 3.
     6. It becomes one FTS5 phrase in double quotes. A field of Han or Kana characters therefore matches them in order.
   - At most 32 phrases are kept, joined by spaces, so all must match.
   - The query is bound as one parameter. Search syntax or quotes in the input cannot cause an error or change the query. No phrase means no hits, and no query runs.
   - Hits are chunks of live `indexed` documents, ranked by BM25, at most 20. Each hit gives:
     - its document, page, section and byte range, so a reader can start at that page and offset;
     - a snippet of its folded text with its hits marked;
     - a score, the negated `bm25()`, so higher is better.
5. **Indexing is the last step of `doc.extract` (amends 0008 §4 and §8).**
   - The states are `extracting`, `extracted`, `indexed`, `no_text` and `failed`. `extracted` becomes a state in between; `indexed`, `no_text` and `failed` are final. A document records its chunk count when it becomes `indexed`, and has a count of 0 in every other state.
   - The handler continues from the state: `extracting` extracts and records the pages, as in 0008, and then indexes; `extracted` indexes from the stored pages.
   - Chunks are built and folded one batch at a time, outside any write transaction. They are written in short transactions of at most 200 chunks. The first deletes any chunks the hash still has; the last sets `indexed` and the count. Each first checks, as 0008 §8 does, that the job is the document's current job and that the document is live, holds the payload's hash and is `extracted`; otherwise it writes nothing and the handler stops.
   - A document that fails while `extracted` loses its pages, headings and chunks, and its text size becomes 0, so a failed document holds no text and does not count against `DOCUMENT_MAX_TOTAL_MB`.
   - One attempt runs at most 5 minutes.
   - The migration that adds `indexed` sets every live `extracted` document back to `extracting`, deletes its pages and sets its text size to 0, so it is extracted again and gets its headings.
   - At start, before the scheduler runs, each live `extracting` or `extracted` document whose current job is not queued or running gets a new `doc.extract` job as its current job.
6. **Delete and replace remove the chunks of the hash (amends 0008 §7).** The transaction that deletes the pages of a hash on delete or replace also deletes its chunks and their index rows. Decision 2 bounds that number. At the 100 MB cap the delete can still hold the one writer and the one lock for several seconds.
7. **Text is read in parts.** Every reader of a document's text, the document's page in the UI and later `get_doc`, reads it the same way:
   - It asks for a start (a page and a byte offset in that page's text) and a largest size in bytes. The server caps the size at 1 MiB whatever the caller asks. With no start, reading begins at the first stored page.
   - A start whose page has no stored text, or whose offset is past the end of the page's text or inside a character, is refused with `400 bad_request`. An offset equal to the page's length is valid and continues with the next stored page.
   - It gets the text from that start, across pages in order, each part labelled with its page, its title and its offset. It stops at the size, cut at a UTF-8 boundary.
   - It also gets the start of the next part, or none at the end.
   - The UI reads 1 MiB at a time. Each tool sets its own size within the 32,000-character limit of 0003, and `get_doc` may also stop at a section end.
   - A search hit links to the page and offset of its chunk.

## Consequences

**Easier:**

- A DOCX or Markdown document keeps its text as the file holds it, and its sections are known for search and for `get_doc` (UC-07).
- A Chrome PDF is found by the characters a person types, Kangxi radicals and small caps included. A CJK word is found inside a longer run. Vietnamese words are found without their diacritics.
- A search box cannot break or widen the query.
- Delete, replace and indexing each hold the one writer for a bounded time.
- One reading contract serves the UI, the MCP tools and the investigator.

**Harder:**

- The text is stored about three times: as pages, as folded chunks, and in the FTS5 index. At the default library limit of 200 MB of text, that is up to about 600 MB on the volume, and daily snapshots (0001 §4) copy it. The library text limit of 0008 §4 counts the pages only.
- Snippets show folded text. It can differ from the document in compatibility characters, `đ` and `Đ` (shown as `d` and `D`), private-use code points and the spaces around CJK characters.
- CJK search matches characters in order, not words, so a query can match across word boundaries.
- NFKC unifies the Kangxi Radicals block but almost none of the CJK Radicals Supplement (U+2E80 to U+2EF3). Text a PDF writes with those stays unsearchable by the ordinary character.
- A chunk whose folded text passes 8,192 bytes loses its tail from the index, though not from the document.
- Only ATX headings in Markdown and styled headings in DOCX make sections. Setext headings and DOCX headings made of plain bold text do not.
- A document's name is not searched; only its sections and text are.
- Documents extracted before this decision are extracted again once, at the first start after the migration.
- Reading a part loads its whole page row, up to the file limit, on a reader connection.
- The fold adds `golang.org/x/text`.
