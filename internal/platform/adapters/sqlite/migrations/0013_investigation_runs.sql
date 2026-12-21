-- Investigation runs and their steps (ADR 0024 §5). A run is one
-- investigation of an alert event by the investigator: run 1 is queued by
-- the ingest that opens the investigation (origin alert), later runs by a
-- member who runs it again (origin rerun, requested_by their email). The
-- state of an investigation is the state of its run with the highest
-- number (ADR 0024 §6). Row ids use AUTOINCREMENT so an id held elsewhere
-- (a job payload, a link) never names a later row. Every TEXT column
-- refuses NUL (instr(x, char(0)) = 0); the run service replaces NUL and
-- invalid UTF-8 with U+FFFD before it stores model or tool text, so these
-- CHECKs are the backstop.
--
-- alert_event_id references alert_events with no ON DELETE action: the
-- investigation's cascade removes its events and its runs in the same
-- statement, and an event a run names cannot be deleted on its own.
-- job_id has no foreign key, since finished job rows may be deleted (#50);
-- it is NULL for a skipped run. stopped_by and stop_requested_at are set
-- together, once, when a member asks to stop; a stop that loses the race
-- leaves them on a run that ends otherwise. tokens, turns and running_ms
-- are the recorded spend. started_at is the start of the first attempt;
-- finished_at is set exactly when the state is final, and end_reason only
-- then. summary, finding, fix and fix_kind are the report, provisional
-- while the run is not final (ADR 0024 §12.4); fix_kind is set exactly
-- with fix.
CREATE TABLE investigation_runs (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    investigation_id  INTEGER NOT NULL REFERENCES investigations (id) ON DELETE CASCADE,
    number            INTEGER NOT NULL CHECK (number >= 1),
    alert_event_id    INTEGER NOT NULL REFERENCES alert_events (id),
    origin            TEXT    NOT NULL CHECK (origin IN ('alert', 'rerun')),
    requested_by      TEXT    CHECK (requested_by IS NULL OR instr(requested_by, char(0)) = 0),
    state             TEXT    NOT NULL CHECK (state IN ('queued', 'investigating', 'reported', 'failed', 'stopped', 'skipped')),
    end_reason        TEXT    CHECK (end_reason IS NULL OR end_reason IN ('queue_full', 'budget_tokens', 'budget_turns',
                                     'budget_time', 'filter_failed', 'investigator_off', 'investigator_failed',
                                     'credential_expired')),
    job_id            INTEGER,
    stopped_by        TEXT    CHECK (stopped_by IS NULL OR instr(stopped_by, char(0)) = 0),
    stop_requested_at INTEGER,
    tokens            INTEGER NOT NULL DEFAULT 0 CHECK (tokens >= 0),
    turns             INTEGER NOT NULL DEFAULT 0 CHECK (turns >= 0),
    running_ms        INTEGER NOT NULL DEFAULT 0 CHECK (running_ms >= 0),
    created_at        INTEGER NOT NULL,
    started_at        INTEGER,
    finished_at       INTEGER,
    summary           TEXT    CHECK (summary IS NULL OR instr(summary, char(0)) = 0),
    finding           TEXT    CHECK (finding IS NULL OR instr(finding, char(0)) = 0),
    fix               TEXT    CHECK (fix IS NULL OR instr(fix, char(0)) = 0),
    fix_kind          TEXT    CHECK (fix_kind IS NULL OR fix_kind IN ('text', 'diff')),
    steps_omitted     INTEGER NOT NULL DEFAULT 0 CHECK (steps_omitted >= 0),
    CHECK ((fix IS NULL) = (fix_kind IS NULL)),
    CHECK ((origin = 'rerun') = (requested_by IS NOT NULL)),
    CHECK ((stopped_by IS NULL) = (stop_requested_at IS NULL)),
    CHECK ((state IN ('reported', 'failed', 'stopped', 'skipped')) = (finished_at IS NOT NULL)),
    CHECK (end_reason IS NULL OR state IN ('reported', 'failed', 'stopped', 'skipped'))
) STRICT;
-- Serves the foreign key, "the latest run" and the next number.
CREATE UNIQUE INDEX investigation_runs_number ON investigation_runs (investigation_id, number);
-- Serves the foreign key, so the investigation's cascade finds the runs
-- naming each deleted event.
CREATE INDEX investigation_runs_event ON investigation_runs (alert_event_id);
-- Serves the start-up reset (ADR 0024 §12.6) and the runs left open. A
-- query uses it only when its WHERE clause repeats this condition.
CREATE INDEX investigation_runs_open ON investigation_runs (state) WHERE state IN ('queued', 'investigating');

-- One row per tool call a run's attempt kept (ADR 0024 §12.3); a new
-- attempt deletes the earlier one's. tool, arguments and answer are
-- already cleaned, filtered and cut by the recorder; outcome is one of the
-- seven outcomes of ADR 0021 §3. seq numbers the steps of a run from 1.
CREATE TABLE investigation_steps (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id      INTEGER NOT NULL REFERENCES investigation_runs (id) ON DELETE CASCADE,
    seq         INTEGER NOT NULL CHECK (seq >= 1),
    tool        TEXT    NOT NULL CHECK (instr(tool, char(0)) = 0),
    arguments   TEXT    NOT NULL CHECK (instr(arguments, char(0)) = 0),
    outcome     TEXT    NOT NULL CHECK (outcome IN ('ok', 'refused', 'busy', 'cancelled', 'ended', 'dropped', 'failed')),
    answer      TEXT    NOT NULL CHECK (instr(answer, char(0)) = 0),
    duration_ms INTEGER NOT NULL CHECK (duration_ms >= 0),
    called_at   INTEGER NOT NULL
) STRICT;
-- Serves the foreign key, the steps of a run in order and the next seq.
CREATE UNIQUE INDEX investigation_steps_seq ON investigation_steps (run_id, seq);
