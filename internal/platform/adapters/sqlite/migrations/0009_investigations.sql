-- Investigations and their alert events (ADR 0015 §2–§3). An authenticated
-- webhook call from New Relic or Azure Monitor opens an investigation or
-- attaches an event to the newest one with the same dedupe_key opened in
-- the last 24 hours (ADR 0015 §8–§9). Row ids use AUTOINCREMENT so an id
-- held elsewhere (a run, a report link) never names a later row. SQLite's
-- length() of a TEXT value stops at its first NUL, so every TEXT column
-- bounded by length() also refuses NUL (instr(x, char(0)) = 0).
--
-- title and incident_ref come from the filtered payload, with control and
-- separator characters replaced and cut by the ingest service (ADR 0012
-- §11, ADR 0015 §7); these CHECKs are the backstop. title is at most 200
-- characters and incident_ref at most 256 bytes; both may be empty.
-- dedupe_key is hex(SHA-256(source || 0x00 || incident id)) over the raw
-- id. severity follows the latest event. alert_resolved_at is NULL while
-- the alert fires. project_id does not cascade: projects have no delete.
CREATE TABLE investigations (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id        INTEGER NOT NULL REFERENCES projects (id),
    source            TEXT    NOT NULL CHECK (source IN ('newrelic', 'azure')),
    dedupe_key        TEXT    NOT NULL CHECK (length(dedupe_key) = 64 AND dedupe_key NOT GLOB '*[^0-9a-f]*'
                                              AND instr(dedupe_key, char(0)) = 0),
    severity          TEXT    NOT NULL CHECK (severity IN ('critical', 'high', 'medium', 'low')),
    title             TEXT    NOT NULL CHECK (length(title) <= 200 AND instr(title, char(0)) = 0),
    incident_ref      TEXT    NOT NULL CHECK (length(CAST(incident_ref AS BLOB)) <= 256 AND instr(incident_ref, char(0)) = 0),
    opened_at         INTEGER NOT NULL,
    last_event_at     INTEGER NOT NULL,
    alert_resolved_at INTEGER
) STRICT;
-- Serves the dedupe lookup: dedupe_key = ? AND opened_at >= ?, newest first.
CREATE INDEX investigations_dedupe ON investigations (dedupe_key, opened_at);
-- Serves the foreign key and the alert count of each project (ADR 0015 §13).
CREATE INDEX investigations_project ON investigations (project_id);
-- Serves the investigation list and retention.
CREATE INDEX investigations_opened ON investigations (opened_at);

-- One row per accepted event of an investigation, the first included.
-- payload is the filtered JSON of the event, kept for the first 100 event
-- rows of an investigation only, counted over all its rows so retention
-- never reopens the bound (ADR 0015 §3); it is NULL past that bound and
-- after retention (SU-12). payload has no length CHECK: the filter's output
-- can be longer than its input.
CREATE TABLE alert_events (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    investigation_id INTEGER NOT NULL REFERENCES investigations (id) ON DELETE CASCADE,
    state            TEXT    NOT NULL CHECK (state IN ('firing', 'resolved')),
    severity         TEXT    NOT NULL CHECK (severity IN ('critical', 'high', 'medium', 'low')),
    received_at      INTEGER NOT NULL,
    payload          TEXT    CHECK (payload IS NULL OR instr(payload, char(0)) = 0)
) STRICT;
-- Serves the foreign key and the payload bound's count (ADR 0015 §9).
CREATE INDEX alert_events_investigation ON alert_events (investigation_id);
-- Serves payload retention (SU-12).
CREATE INDEX alert_events_payload_received ON alert_events (received_at) WHERE payload IS NOT NULL;
