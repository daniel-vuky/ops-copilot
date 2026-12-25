-- The deliveries of a run's report (ADR 0030 §5): one row for the send at
-- the run's end and one for each resend by a member. A run that ended
-- before this migration has no row until a member resends its report. Row
-- ids use AUTOINCREMENT, so the highest id of a run is always its latest
-- delivery.
--
-- notification_id becomes NULL when the notification is deleted by its
-- retention (SU-12), so the record of who resent the report, and when,
-- outlives it. requested_by is the email of the member who resent it, NULL
-- for the send at the run's end; the service sets it from the session, so
-- its CHECK is the backstop.
CREATE TABLE investigation_deliveries (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id          INTEGER NOT NULL REFERENCES investigation_runs (id) ON DELETE CASCADE,
    notification_id INTEGER REFERENCES notifications (id) ON DELETE SET NULL,
    requested_by    TEXT    CHECK (requested_by IS NULL OR (requested_by <> '' AND instr(requested_by, char(0)) = 0)),
    created_at      INTEGER NOT NULL
) STRICT;
-- Serves the run's foreign key and its cascade, and the run's latest
-- delivery.
CREATE INDEX investigation_deliveries_run ON investigation_deliveries (run_id, id);
-- Serves the notification's foreign key, so its delete finds the rows to
-- set to NULL.
CREATE INDEX investigation_deliveries_notification ON investigation_deliveries (notification_id);
-- Allows one automatic delivery per run.
CREATE UNIQUE INDEX investigation_deliveries_automatic ON investigation_deliveries (run_id) WHERE requested_by IS NULL;
