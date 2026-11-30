-- Documents of the library and their extracted text (ADR 0001 §9, ADR 0008).
-- A row is never removed, so id is the document's number ("doc N") and
-- AUTOINCREMENT keeps it from being reused (§2). hash is the lower-case hex
-- SHA-256 of the current file. A document is live while deleted_at is NULL;
-- at most one live document uses a hash (§3). job_id is the current
-- extraction job (§8). text_bytes is the UTF-8 size of the stored text,
-- titles included, so the library text limit sums rows, not pages (§4).
-- The length limits on uploaded_by, uploaded_by_name and deleted_by mirror
-- sessions.email and sessions.name (0002_auth.sql), where the uploader and
-- deleter come from, and must move with them.
CREATE TABLE documents (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    name             TEXT    NOT NULL CHECK (length(CAST(name AS BLOB)) BETWEEN 1 AND 255),
    type             TEXT    NOT NULL CHECK (type IN ('markdown', 'pdf', 'docx', 'drawio')),
    size_bytes       INTEGER NOT NULL CHECK (size_bytes >= 0),
    hash             TEXT    NOT NULL CHECK (length(hash) = 64 AND hash NOT GLOB '*[^0-9a-f]*'),
    state            TEXT    NOT NULL CHECK (state IN ('extracting', 'extracted', 'no_text', 'failed')),
    failure_reason   TEXT    CHECK ((state = 'failed') = (failure_reason IS NOT NULL)),
    text_bytes       INTEGER NOT NULL DEFAULT 0 CHECK (text_bytes >= 0),
    job_id           INTEGER,
    uploaded_at      INTEGER NOT NULL,
    uploaded_by      TEXT    NOT NULL CHECK (length(uploaded_by) BETWEEN 3 AND 254),
    uploaded_by_name TEXT    NOT NULL CHECK (length(uploaded_by_name) <= 200),
    deleted_at       INTEGER,
    deleted_by       TEXT    CHECK (deleted_by IS NULL OR length(deleted_by) BETWEEN 3 AND 254),
    CHECK ((deleted_at IS NULL) = (deleted_by IS NULL))
) STRICT;
CREATE UNIQUE INDEX documents_live_hash ON documents (hash) WHERE deleted_at IS NULL;
CREATE INDEX documents_live ON documents (uploaded_at, id) WHERE deleted_at IS NULL;
-- Extracted text, one row per page with text, keyed by the file's hash
-- (ADR 0008 §4). page is the 1-based position the child gave; a page with no
-- text keeps its number but has no row. title is NULL when the page has none.
CREATE TABLE document_pages (
    hash  TEXT    NOT NULL CHECK (length(hash) = 64 AND hash NOT GLOB '*[^0-9a-f]*'),
    page  INTEGER NOT NULL CHECK (page BETWEEN 1 AND 5000),
    title TEXT,
    text  TEXT    NOT NULL,
    PRIMARY KEY (hash, page)
) STRICT;
