-- The indexes the retention job lacked (ADR 0032 §7): each rule finds the
-- rows of a batch through an index on its time column. They are add-only:
-- no table changes. A query uses a partial one only when its WHERE clause
-- implies the condition of the index.

-- Serves the deletion of connections that expired (ADR 0032 §7).
CREATE INDEX oauth_connections_expiry ON oauth_connections (expires_at);

-- Serves the deletion of connections that were revoked (ADR 0032 §7).
CREATE INDEX oauth_connections_revoked ON oauth_connections (revoked_at) WHERE revoked_at IS NOT NULL;

-- Serves the deletion of access and refresh tokens that expired (ADR 0032
-- §7).
CREATE INDEX oauth_tokens_expiry ON oauth_tokens (expires_at);

-- Serves the deletion of API keys that were revoked (ADR 0032 §7); the
-- expired ones have api_keys_expiry (0008_api_keys.sql).
CREATE INDEX api_keys_revoked ON api_keys (revoked_at) WHERE revoked_at IS NOT NULL;

-- Serves the deletion of old notifications (ADR 0032 §7). A report goes
-- with its investigation instead, so it is left out.
CREATE INDEX notifications_created ON notifications (created_at) WHERE kind <> 'report';
