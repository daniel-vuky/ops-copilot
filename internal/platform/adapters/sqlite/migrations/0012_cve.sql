-- CVE scans and findings (ADR 0020 decision 15) and the Zero Wire
-- briefings they are matched against (ADR 0018 decision 7). Row ids use
-- AUTOINCREMENT so an id held by a client or a job never names a later
-- row. SQLite's length() of a TEXT value stops at its first NUL, so bounds
-- use length(CAST(x AS BLOB)), the byte length, and every bounded TEXT
-- column also refuses NUL (instr(x, char(0)) = 0). The domain checks every
-- value before it is written; these CHECKs are the backstop. Findings in
-- every state and scan rows are kept (ADR 0020 decision 12).

-- One row per scan job that finished: ok from the results Write (decision
-- 11), failed from the OnFailed hook (decision 14). job_id has no foreign
-- key, since job retention may delete job rows (ADR 0006 §9); its unique
-- constraint keeps one row per job and serves the hook's lookup. The
-- counts are set exactly when the scan is ok.
CREATE TABLE cve_scans (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id         INTEGER NOT NULL UNIQUE,
    started_at     INTEGER NOT NULL,
    finished_at    INTEGER NOT NULL,
    outcome        TEXT    NOT NULL CHECK (outcome IN ('ok', 'failed')),
    projects       INTEGER CHECK (projects IS NULL OR projects >= 0),
    packages       INTEGER CHECK (packages IS NULL OR packages >= 0),
    advisories     INTEGER CHECK (advisories IS NULL OR advisories >= 0),
    new_count      INTEGER CHECK (new_count IS NULL OR new_count >= 0),
    resolved_count INTEGER CHECK (resolved_count IS NULL OR resolved_count >= 0),
    CHECK (outcome <> 'failed' OR (projects IS NULL AND packages IS NULL AND advisories IS NULL
                                   AND new_count IS NULL AND resolved_count IS NULL)),
    CHECK (outcome <> 'ok' OR (projects IS NOT NULL AND packages IS NOT NULL AND advisories IS NOT NULL
                               AND new_count IS NOT NULL AND resolved_count IS NOT NULL))
) STRICT;

-- One row per (project, ecosystem, package, advisory_id) (decision 9).
-- Scanned ecosystems only; package is a stack package name (ADR 0016
-- decision 6). aliases is a JSON array; summary is cut by the domain to
-- 300 bytes plus its ellipsis; source is a stack file name or "by_hand";
-- fixed is a version from OSV, at most 128 bytes like installed;
-- ignored_by is the member's email, at most 254 bytes. The state
-- columns follow decision 12: an open row has no resolved_at, a resolved
-- row has one, an ignored row may keep it; the ignore columns are set
-- exactly on an ignored row. The unique constraint serves the cascade from
-- projects and the read of a package's findings; cve_findings_state
-- serves the list filters.
CREATE TABLE cve_findings (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id        INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    ecosystem         TEXT    NOT NULL CHECK (ecosystem IN ('npm', 'Packagist', 'Go', 'PyPI')),
    package           TEXT    NOT NULL CHECK (length(CAST(package AS BLOB)) BETWEEN 1 AND 512
                                              AND instr(package, char(0)) = 0),
    advisory_id       TEXT    NOT NULL CHECK (length(CAST(advisory_id AS BLOB)) BETWEEN 1 AND 128
                                              AND instr(advisory_id, char(0)) = 0),
    aliases           TEXT    NOT NULL CHECK (json_valid(aliases) AND json_type(aliases) = 'array'
                                              AND instr(aliases, char(0)) = 0),
    summary           TEXT    NOT NULL CHECK (length(CAST(summary AS BLOB)) <= 400 AND instr(summary, char(0)) = 0),
    severity          TEXT    NOT NULL CHECK (severity IN ('critical', 'high', 'medium', 'low')),
    installed         TEXT    NOT NULL CHECK (length(CAST(installed AS BLOB)) <= 128 AND instr(installed, char(0)) = 0),
    guessed           INTEGER NOT NULL CHECK (guessed IN (0, 1)),
    source            TEXT    NOT NULL CHECK (length(CAST(source AS BLOB)) BETWEEN 1 AND 64
                                              AND instr(source, char(0)) = 0),
    fixed             TEXT    CHECK (fixed IS NULL OR (length(CAST(fixed AS BLOB)) BETWEEN 1 AND 128
                                                       AND instr(fixed, char(0)) = 0)),
    state             TEXT    NOT NULL CHECK (state IN ('open', 'resolved', 'ignored')),
    first_seen_at     INTEGER NOT NULL,
    new_scan_id       INTEGER NOT NULL REFERENCES cve_scans (id),
    last_seen_scan_id INTEGER NOT NULL REFERENCES cve_scans (id),
    resolved_at       INTEGER,
    ignored_at        INTEGER,
    ignored_by        TEXT    CHECK (ignored_by IS NULL OR (length(CAST(ignored_by AS BLOB)) BETWEEN 1 AND 254
                                                            AND instr(ignored_by, char(0)) = 0)),
    ignore_reason     TEXT    CHECK (ignore_reason IS NULL OR (length(CAST(ignore_reason AS BLOB)) BETWEEN 1 AND 500
                                                               AND instr(ignore_reason, char(0)) = 0)),
    updated_at        INTEGER NOT NULL,
    CHECK (state <> 'open' OR resolved_at IS NULL),
    CHECK (state <> 'resolved' OR resolved_at IS NOT NULL),
    CHECK ((state = 'ignored') = (ignored_at IS NOT NULL)),
    CHECK ((state = 'ignored') = (ignored_by IS NOT NULL)),
    CHECK ((state = 'ignored') = (ignore_reason IS NOT NULL)),
    UNIQUE (project_id, ecosystem, package, advisory_id)
) STRICT;
CREATE INDEX cve_findings_state ON cve_findings (state, project_id);

-- The CVE-shaped ids of a finding (ADR 0018 decision 7): its advisory id
-- when CVE-shaped, then those among its aliases, upper case, the first 20.
-- A CVE-shaped id is CVE-, four digits, -, then four to seven digits
-- (ADR 0018 decision 6). The primary key serves the cascade.
CREATE TABLE finding_cves (
    finding_id INTEGER NOT NULL REFERENCES cve_findings (id) ON DELETE CASCADE,
    cve_id     TEXT    NOT NULL CHECK (length(CAST(cve_id AS BLOB)) BETWEEN 13 AND 16 AND instr(cve_id, char(0)) = 0
                                       AND cve_id GLOB 'CVE-[0-9][0-9][0-9][0-9]-[0-9][0-9][0-9][0-9]*'
                                       AND substr(cve_id, 14) NOT GLOB '*[^0-9]*'),
    PRIMARY KEY (finding_id, cve_id)
) STRICT, WITHOUT ROWID;

-- The briefings of the latest successful Zero Wire fetch (ADR 0018
-- decisions 6 and 8): every row is replaced by each successful fetch.
-- reviewed_at is the item's pubDate instant. The title is cleaned and cut
-- by the domain to 300 bytes plus its ellipsis.
CREATE TABLE zero_wire_briefings (
    slug        TEXT    NOT NULL PRIMARY KEY CHECK (length(CAST(slug AS BLOB)) BETWEEN 1 AND 128
                                                    AND instr(slug, char(0)) = 0
                                                    AND slug GLOB '[a-z0-9]*'
                                                    AND slug NOT GLOB '*[^a-z0-9-]*'),
    title       TEXT    NOT NULL CHECK (length(CAST(title AS BLOB)) BETWEEN 1 AND 400 AND instr(title, char(0)) = 0),
    reviewed_at INTEGER NOT NULL,
    fetched_at  INTEGER NOT NULL
) STRICT;

-- The CVE ids each briefing names (ADR 0018 decision 7). The primary key
-- serves the match from a finding's CVE ids; zero_wire_cves_slug serves
-- the cascade from a briefing.
CREATE TABLE zero_wire_cves (
    cve_id TEXT NOT NULL CHECK (length(CAST(cve_id AS BLOB)) BETWEEN 13 AND 16 AND instr(cve_id, char(0)) = 0
                                AND cve_id GLOB 'CVE-[0-9][0-9][0-9][0-9]-[0-9][0-9][0-9][0-9]*'
                                AND substr(cve_id, 14) NOT GLOB '*[^0-9]*'),
    slug   TEXT NOT NULL REFERENCES zero_wire_briefings (slug) ON DELETE CASCADE,
    PRIMARY KEY (cve_id, slug)
) STRICT, WITHOUT ROWID;
CREATE INDEX zero_wire_cves_slug ON zero_wire_cves (slug);

-- The not-scanned note of the CVE screen (ADR 0020 decisions 15 and 16):
-- hand entries of ecosystem Other and packages of unknown version (ADR
-- 0016 decision 2 leaves UC-16's indexes to UC-16).
CREATE INDEX stack_packages_not_scanned ON stack_packages (project_id) WHERE ecosystem = 'Other' OR version = '';
