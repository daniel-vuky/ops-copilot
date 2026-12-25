-- The indexes of the dashboard's polled reads (ADR 0031 decision 13). They
-- are add-only: no table changes.

-- Serves the firing events of the last 24 hours and the newest ones
-- (ADR 0031 decisions 5 and 9) without reading an event row. A query uses
-- it only when its WHERE clause repeats this condition.
CREATE INDEX alert_events_firing ON alert_events (received_at, investigation_id) WHERE state = 'firing';

-- Serves the counts of the New findings, by scan, state and severity, and
-- the findings of the newest scans (ADR 0031 decisions 3, 7 and 9), and
-- the foreign key new_scan_id.
CREATE INDEX cve_findings_new ON cve_findings (new_scan_id, state, severity);
