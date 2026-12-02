-- API keys for the public /mcp endpoint (ADR 0002 §13, as amended by ADR
-- 0014 decision 8). A key is "oc_" + 43 base64url characters; only the
-- SHA-256 hash of the full 46-character key and its first 7 characters
-- (the prefix shown in Settings, ADR 0004 §1) are stored, never the key.
-- Row ids use AUTOINCREMENT so an id held in memory (the last-used
-- throttle key "apikey:<id>") never names a later row. The length limits
-- on owner and hosted_domain mirror sessions (0002_auth.sql) and
-- oauth_connections (0005_oauth.sql), and must move with them. SQLite's
-- length() of a TEXT value stops at its first NUL, so every TEXT column
-- bounded by length() also refuses NUL (instr(x, char(0)) = 0).
--
-- name is 1 to 100 characters after trimming; the Service refuses Cc, Cf,
-- Zl and Zp (ADR 0012 §2), which a CHECK cannot see. owner and
-- hosted_domain are the email and hd claim of the session that created the
-- key (ADR 0007 §1); hosted_domain is NULL for an account outside Google
-- Workspace. A key is live while revoked_at is NULL and expires_at is in
-- the future. revoked_at is set once and the key is never used again.
-- last_used_at is written by the /mcp check at most once a minute (ADR
-- 0014 decision 5).
CREATE TABLE api_keys (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    key_hash      BLOB    NOT NULL UNIQUE CHECK (length(key_hash) = 32),
    prefix        TEXT    NOT NULL CHECK (length(prefix) = 7 AND substr(prefix, 1, 3) = 'oc_'
                                          AND substr(prefix, 4) NOT GLOB '*[^A-Za-z0-9_-]*' AND instr(prefix, char(0)) = 0),
    name          TEXT    NOT NULL CHECK (length(name) BETWEEN 1 AND 100 AND instr(name, char(0)) = 0),
    owner         TEXT    NOT NULL CHECK (length(owner) BETWEEN 3 AND 254 AND instr(owner, char(0)) = 0),
    hosted_domain TEXT    CHECK (hosted_domain IS NULL OR length(hosted_domain) BETWEEN 1 AND 253 AND instr(hosted_domain, char(0)) = 0),
    scope         TEXT    NOT NULL CHECK (scope = 'docs:read'),
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL CHECK (expires_at > created_at),
    revoked_at    INTEGER,
    last_used_at  INTEGER
) STRICT;

-- Serves the Settings list and the cap of 20 live keys per person.
CREATE INDEX api_keys_owner ON api_keys (owner);
-- Serves the deletion of expired keys (SU-12).
CREATE INDEX api_keys_expiry ON api_keys (expires_at);
