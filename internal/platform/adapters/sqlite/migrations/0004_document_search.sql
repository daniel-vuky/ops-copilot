-- Document search (ADR 0010; amends ADR 0008 §4, §7 and §8).
--
-- documents is rebuilt to add the state indexed and chunk_count (§5): a
-- document records its chunk count when it becomes indexed and has a count
-- of 0 in every other state. Rows are copied with their ids, and the
-- AUTOINCREMENT sequence is carried over from the old table's row of
-- sqlite_sequence, so a number above the highest id is not reused either
-- (ADR 0008 §2).
CREATE TABLE documents_new (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    name             TEXT    NOT NULL CHECK (length(CAST(name AS BLOB)) BETWEEN 1 AND 255),
    type             TEXT    NOT NULL CHECK (type IN ('markdown', 'pdf', 'docx', 'drawio')),
    size_bytes       INTEGER NOT NULL CHECK (size_bytes >= 0),
    hash             TEXT    NOT NULL CHECK (length(hash) = 64 AND hash NOT GLOB '*[^0-9a-f]*'),
    state            TEXT    NOT NULL CHECK (state IN ('extracting', 'extracted', 'indexed', 'no_text', 'failed')),
    failure_reason   TEXT    CHECK ((state = 'failed') = (failure_reason IS NOT NULL)),
    text_bytes       INTEGER NOT NULL DEFAULT 0 CHECK (text_bytes >= 0),
    chunk_count      INTEGER NOT NULL DEFAULT 0 CHECK (chunk_count >= 0),
    job_id           INTEGER,
    uploaded_at      INTEGER NOT NULL,
    uploaded_by      TEXT    NOT NULL CHECK (length(uploaded_by) BETWEEN 3 AND 254),
    uploaded_by_name TEXT    NOT NULL CHECK (length(uploaded_by_name) <= 200),
    deleted_at       INTEGER,
    deleted_by       TEXT    CHECK (deleted_by IS NULL OR length(deleted_by) BETWEEN 3 AND 254),
    CHECK ((deleted_at IS NULL) = (deleted_by IS NULL)),
    CHECK (state = 'indexed' OR chunk_count = 0)
) STRICT;
INSERT INTO documents_new
    (id, name, type, size_bytes, hash, state, failure_reason, text_bytes, job_id,
     uploaded_at, uploaded_by, uploaded_by_name, deleted_at, deleted_by)
    SELECT id, name, type, size_bytes, hash, state, failure_reason, text_bytes, job_id,
           uploaded_at, uploaded_by, uploaded_by_name, deleted_at, deleted_by
    FROM documents;
DELETE FROM sqlite_sequence WHERE name = 'documents_new';
INSERT INTO sqlite_sequence (name, seq) SELECT 'documents_new', seq FROM sqlite_sequence WHERE name = 'documents';
DROP TABLE documents;
ALTER TABLE documents_new RENAME TO documents;
CREATE UNIQUE INDEX documents_live_hash ON documents (hash) WHERE deleted_at IS NULL;
CREATE INDEX documents_live ON documents (uploaded_at, id) WHERE deleted_at IS NULL;

-- Every live extracted document is extracted again, so it gets its
-- headings, and then indexed (§5).
DELETE FROM document_pages WHERE hash IN (SELECT hash FROM documents WHERE state = 'extracted' AND deleted_at IS NULL);
UPDATE documents SET state = 'extracting', text_bytes = 0 WHERE state = 'extracted' AND deleted_at IS NULL;

-- The headings of a page as JSON, [{"offset":N,"level":L,"title":"…"}],
-- or NULL when it has none (§1). They are stored with the page, so a page
-- can be indexed again without the file.
ALTER TABLE document_pages ADD COLUMN headings TEXT CHECK (headings IS NULL OR json_valid(headings));

-- Chunks of a file's text, keyed by its hash (§2). seq numbers them in the
-- file from 1. start_byte and end_byte are their range in the text of their
-- page. section is the section of the longest piece, between the first and
-- last section of the chunk. section_title is the section's title as the
-- file holds it, NULL when it has none; title is its folded form, and body
-- the folded text (§3), which never holds U+0002 or U+0003, the snippet hit
-- markers. embedding is kept for hybrid search later (ADR 0001 §9).
CREATE TABLE document_chunks (
    id            INTEGER PRIMARY KEY,
    hash          TEXT    NOT NULL CHECK (length(hash) = 64 AND hash NOT GLOB '*[^0-9a-f]*'),
    seq           INTEGER NOT NULL CHECK (seq >= 1),
    page          INTEGER NOT NULL CHECK (page BETWEEN 1 AND 5000),
    first_section INTEGER NOT NULL CHECK (first_section >= 0),
    last_section  INTEGER NOT NULL CHECK (last_section >= first_section),
    section       INTEGER NOT NULL CHECK (section BETWEEN first_section AND last_section),
    section_title TEXT,
    start_byte    INTEGER NOT NULL CHECK (start_byte >= 0),
    end_byte      INTEGER NOT NULL CHECK (end_byte > start_byte),
    title         TEXT    NOT NULL DEFAULT '',
    body          TEXT    NOT NULL,
    embedding     BLOB,
    UNIQUE (hash, seq),
    CHECK (instr(body, char(2)) = 0 AND instr(body, char(3)) = 0 AND instr(title, char(2)) = 0 AND instr(title, char(3)) = 0)
) STRICT;

-- The index of the folded title and text of each chunk (§4). It is an
-- external-content table on document_chunks, kept in step by the triggers
-- below; chunks are only inserted and deleted, never updated.
CREATE VIRTUAL TABLE document_chunks_fts USING fts5(title, body, content='document_chunks', content_rowid='id', tokenize='porter unicode61 remove_diacritics 2');
CREATE TRIGGER document_chunks_ai AFTER INSERT ON document_chunks BEGIN
    INSERT INTO document_chunks_fts (rowid, title, body) VALUES (new.id, new.title, new.body);
END;
CREATE TRIGGER document_chunks_ad AFTER DELETE ON document_chunks BEGIN
    INSERT INTO document_chunks_fts (document_chunks_fts, rowid, title, body) VALUES ('delete', old.id, old.title, old.body);
END;
