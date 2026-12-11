-- Notifications and their sends (ADR 0017 decisions 8 and 9). A
-- notification is one message; a send is that message on one channel,
-- moved through its states by the notify.send job. Row ids use
-- AUTOINCREMENT so an id held elsewhere (a job payload, a later delivery
-- panel) never names a later row. Rows are kept until a later ADR sets
-- their retention (SU-12).
--
-- The domain checks every value before it is written (ADR 0017 decision
-- 10); these CHECKs are the backstop. SQLite's length() of a TEXT value
-- stops at its first NUL, so bounds use length(CAST(x AS BLOB)), the byte
-- length. Text a caller passes to Queue (title, project, summary,
-- created_by) and last_error, which may hold the text of a panic, accept
-- NUL: Queue never refuses text, and a CHECK failing in the caller's or
-- the scheduler's Write would roll it back. created_by has no CHECK at
-- all for the same reason. The other TEXT columns refuse NUL.

-- kind is checked by the domain against its list, not here, so a new kind
-- needs no migration; this CHECK only keeps it a short lower-case name.
-- title, project and summary are cut by Queue to 200, 400 and 4,000
-- bytes. "" in severity, project, link_path and created_by is stored as
-- NULL; created_by is NULL for the system.
CREATE TABLE notifications (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    kind       TEXT    NOT NULL CHECK (length(CAST(kind AS BLOB)) BETWEEN 1 AND 32 AND kind NOT GLOB '*[^a-z_]*'
                                       AND instr(kind, char(0)) = 0),
    title      TEXT    NOT NULL CHECK (length(CAST(title AS BLOB)) BETWEEN 1 AND 200),
    severity   TEXT    CHECK (severity IS NULL OR severity IN ('critical', 'high', 'medium', 'low')),
    project    TEXT    CHECK (project IS NULL OR length(CAST(project AS BLOB)) <= 400),
    summary    TEXT    NOT NULL CHECK (length(CAST(summary AS BLOB)) <= 4000),
    link_path  TEXT    CHECK (link_path IS NULL OR (length(CAST(link_path AS BLOB)) <= 200
                                                    AND substr(link_path, 1, 1) = '/'
                                                    AND instr(link_path, char(0)) = 0)),
    created_at INTEGER NOT NULL,
    created_by TEXT
) STRICT;

-- recipients is the JSON array of addresses queued ([] for Chat);
-- skipped_recipients the JSON array of {"email", "reason"} the latest
-- attempt left out. sent, failed and skipped are final: finished_at is
-- set exactly then. last_error is cut to 1 KiB by the domain.
CREATE TABLE notification_sends (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    notification_id    INTEGER NOT NULL REFERENCES notifications (id) ON DELETE CASCADE,
    channel            TEXT    NOT NULL CHECK (channel IN ('email', 'chat')),
    recipients         TEXT    NOT NULL CHECK (json_valid(recipients) AND json_type(recipients) = 'array'
                                               AND instr(recipients, char(0)) = 0),
    skipped_recipients TEXT    NOT NULL CHECK (json_valid(skipped_recipients)
                                               AND json_type(skipped_recipients) = 'array'
                                               AND instr(skipped_recipients, char(0)) = 0),
    state              TEXT    NOT NULL CHECK (state IN ('queued', 'retrying', 'sent', 'failed', 'skipped')),
    attempts           INTEGER NOT NULL CHECK (attempts >= 0),
    last_error         TEXT    CHECK (last_error IS NULL OR length(CAST(last_error AS BLOB)) <= 1024),
    created_at         INTEGER NOT NULL,
    updated_at         INTEGER NOT NULL,
    finished_at        INTEGER,
    CHECK ((finished_at IS NULL) = (state IN ('queued', 'retrying')))
) STRICT;
-- Serves the foreign key and its cascade.
CREATE INDEX notification_sends_notification ON notification_sends (notification_id);
-- Serves a channel's newest send in sent, retrying or failed (decision 18).
CREATE INDEX notification_sends_latest ON notification_sends (channel, updated_at DESC, id DESC)
    WHERE state IN ('sent', 'retrying', 'failed');
-- Serves whether a channel has a send queued or retrying (decision 18).
CREATE INDEX notification_sends_pending ON notification_sends (channel) WHERE state IN ('queued', 'retrying');
