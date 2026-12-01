-- Webhook tokens (ADR 0002 §14, ADR 0012 §5 and §6). Alert sources
-- authenticate with a token in the webhook path; only its SHA-256 hash and
-- its last 4 characters (for display) are stored, never the token. Row ids
-- use AUTOINCREMENT so an id held in memory (the current token of a source,
-- the last-used throttle key "webhook:<id>") never names a later row. The
-- length bound of created_by mirrors sessions (0002_auth.sql) and must move
-- with it. SQLite's length() of a TEXT value stops at its first NUL, so
-- every TEXT column bounded by length() also refuses NUL
-- (instr(x, char(0)) = 0).

-- One row per token ever issued. replaced_at is set when a rotation
-- replaces the row; replaced rows stay for retention (ADR 0004 §7, SU-12).
-- last_used_at is the last authenticated request, written at most once a
-- minute per source (ADR 0001 §3, ADR 0012 §7).
CREATE TABLE webhook_tokens (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    source       TEXT    NOT NULL CHECK (source IN ('newrelic', 'azure')),
    token_hash   BLOB    NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    last4        TEXT    NOT NULL CHECK (length(last4) = 4 AND last4 NOT GLOB '*[^A-Za-z0-9_-]*' AND instr(last4, char(0)) = 0),
    created_at   INTEGER NOT NULL,
    created_by   TEXT    NOT NULL CHECK (length(created_by) BETWEEN 3 AND 254 AND instr(created_by, char(0)) = 0),
    replaced_at  INTEGER,
    last_used_at INTEGER
) STRICT;
-- At most one current (not replaced) token per source.
CREATE UNIQUE INDEX webhook_tokens_current ON webhook_tokens (source) WHERE replaced_at IS NULL;
-- Serves retention of replaced rows.
CREATE INDEX webhook_tokens_replaced ON webhook_tokens (replaced_at) WHERE replaced_at IS NOT NULL;
