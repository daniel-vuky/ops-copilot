-- The embedded OAuth server (ADR 0002 §8–11, ADR 0011 §3). Codes and
-- tokens are stored as SHA-256 hashes only; the raw values exist only at
-- the client. Every foreign key cascades on delete and has an index. Row
-- ids use AUTOINCREMENT so an id held in memory (a pending request, a grace
-- entry) never names a later row. The length limits on email and
-- hosted_domain mirror sessions (0002_auth.sql), where they come from, and
-- must move with them. SQLite's length() of a TEXT value stops at its
-- first NUL, so every TEXT column bounded by length() also refuses NUL
-- (instr(x, char(0)) = 0); a client or person could otherwise slip an
-- unbounded tail past the bound.

-- Registered clients (ADR 0011 §3 and §9). secret_hash is NULL exactly for
-- a public client (auth_method 'none'). name is the client_name, '' when
-- none was sent. redirect_uris is a JSON array of 1 to 10 URIs; the
-- 2,048-byte bound of each URI is checked by the adapter, as a CHECK cannot
-- read array elements. completed_at is set by the first successful code
-- exchange; oauth_clients_incomplete serves the cap and the cleanup.
CREATE TABLE oauth_clients (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    client_id     TEXT    NOT NULL UNIQUE CHECK (length(client_id) = 43 AND client_id NOT GLOB '*[^A-Za-z0-9_-]*' AND instr(client_id, char(0)) = 0),
    secret_hash   BLOB    CHECK (secret_hash IS NULL OR length(secret_hash) = 32),
    auth_method   TEXT    NOT NULL CHECK (auth_method IN ('none', 'client_secret_post', 'client_secret_basic')),
    name          TEXT    NOT NULL CHECK (length(name) <= 100 AND instr(name, char(0)) = 0),
    redirect_uris TEXT    NOT NULL CHECK (json_valid(redirect_uris) AND json_type(redirect_uris) = 'array'
                                          AND json_array_length(redirect_uris) BETWEEN 1 AND 10),
    created_at    INTEGER NOT NULL,
    completed_at  INTEGER,
    CHECK ((auth_method = 'none') = (secret_hash IS NULL))
) STRICT;
CREATE INDEX oauth_clients_incomplete ON oauth_clients (created_at) WHERE completed_at IS NULL;

-- Authorization codes (ADR 0011 §3 and §11), keyed by the code's hash.
-- redirect_uri is the one sent with the authorization request. email and
-- hosted_domain are the person's, from the session that allowed it.
-- used_at is set when the code is first presented.
CREATE TABLE oauth_codes (
    code_hash      BLOB    NOT NULL PRIMARY KEY CHECK (length(code_hash) = 32),
    client_row_id  INTEGER NOT NULL REFERENCES oauth_clients (id) ON DELETE CASCADE,
    redirect_uri   TEXT    NOT NULL CHECK (length(CAST(redirect_uri AS BLOB)) BETWEEN 1 AND 2048 AND instr(redirect_uri, char(0)) = 0),
    code_challenge TEXT    NOT NULL CHECK (length(code_challenge) = 43 AND code_challenge NOT GLOB '*[^A-Za-z0-9_-]*' AND instr(code_challenge, char(0)) = 0),
    resource       TEXT    NOT NULL CHECK (length(CAST(resource AS BLOB)) BETWEEN 1 AND 2048 AND instr(resource, char(0)) = 0),
    scope          TEXT    NOT NULL CHECK (scope = 'docs:read'),
    email          TEXT    NOT NULL CHECK (length(email) BETWEEN 3 AND 254 AND instr(email, char(0)) = 0),
    hosted_domain  TEXT    CHECK (hosted_domain IS NULL OR length(hosted_domain) BETWEEN 1 AND 253 AND instr(hosted_domain, char(0)) = 0),
    created_at     INTEGER NOT NULL,
    expires_at     INTEGER NOT NULL CHECK (expires_at > created_at),
    used_at        INTEGER
) STRICT;
CREATE INDEX oauth_codes_client ON oauth_codes (client_row_id);
CREATE INDEX oauth_codes_expiry ON oauth_codes (expires_at);

-- Connections, one per authorization (ADR 0011 §3). code_hash is the hash
-- of the code the connection came from: a plain unique column, not a
-- foreign key, so deleting expired codes never touches a connection.
-- created_at is the code's creation time and expires_at 30 days later
-- (ADR 0002 §11). revoked_at is set once and the connection is never used
-- again. last_used_at is written by the token check on /mcp (UC-07).
-- oauth_connections_email serves the Settings list (UC-09).
CREATE TABLE oauth_connections (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    client_row_id INTEGER NOT NULL REFERENCES oauth_clients (id) ON DELETE CASCADE,
    code_hash     BLOB    NOT NULL UNIQUE CHECK (length(code_hash) = 32),
    redirect_uri  TEXT    NOT NULL CHECK (length(CAST(redirect_uri AS BLOB)) BETWEEN 1 AND 2048 AND instr(redirect_uri, char(0)) = 0),
    email         TEXT    NOT NULL CHECK (length(email) BETWEEN 3 AND 254 AND instr(email, char(0)) = 0),
    hosted_domain TEXT    CHECK (hosted_domain IS NULL OR length(hosted_domain) BETWEEN 1 AND 253 AND instr(hosted_domain, char(0)) = 0),
    resource      TEXT    NOT NULL CHECK (length(CAST(resource AS BLOB)) BETWEEN 1 AND 2048 AND instr(resource, char(0)) = 0),
    scope         TEXT    NOT NULL CHECK (scope = 'docs:read'),
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL CHECK (expires_at > created_at),
    revoked_at    INTEGER,
    last_used_at  INTEGER
) STRICT;
CREATE INDEX oauth_connections_client ON oauth_connections (client_row_id);
CREATE INDEX oauth_connections_email ON oauth_connections (email);

-- Access and refresh tokens of a connection (ADR 0011 §3 and §12), keyed
-- by the token's hash. rotated_at is set on a refresh token that was
-- replaced; an access token never has one.
CREATE TABLE oauth_tokens (
    token_hash    BLOB    NOT NULL PRIMARY KEY CHECK (length(token_hash) = 32),
    connection_id INTEGER NOT NULL REFERENCES oauth_connections (id) ON DELETE CASCADE,
    kind          TEXT    NOT NULL CHECK (kind IN ('access', 'refresh')),
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL CHECK (expires_at > created_at),
    rotated_at    INTEGER,
    CHECK (kind = 'refresh' OR rotated_at IS NULL)
) STRICT;
CREATE INDEX oauth_tokens_connection ON oauth_tokens (connection_id);
