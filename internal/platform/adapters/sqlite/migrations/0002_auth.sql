-- Web sessions (ADR 0002 §5, ADR 0007). id_hash is the SHA-256 of the raw
-- session id; the raw id exists only in the person's cookie.
CREATE TABLE sessions (
    id_hash        BLOB    NOT NULL PRIMARY KEY CHECK (length(id_hash) = 32),
    email          TEXT    NOT NULL CHECK (length(email) BETWEEN 3 AND 254),
    name           TEXT    NOT NULL CHECK (length(name) <= 200),
    hosted_domain  TEXT    CHECK (hosted_domain IS NULL OR length(hosted_domain) BETWEEN 1 AND 253),
    created_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL CHECK (expires_at > created_at)
) STRICT;
CREATE INDEX sessions_expiry ON sessions (expires_at);
