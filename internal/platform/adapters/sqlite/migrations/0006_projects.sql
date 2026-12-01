-- Projects (ADR 0001 §7, ADR 0012 §1): what an alert is matched against,
-- who receives reports and which repositories an investigation may read.
-- Every child table cascades on delete and has an index on project_id.
-- Name columns use NOCASE, which folds ASCII letters only, so names that
-- differ only in ASCII case collide and names that differ in non-ASCII
-- case do not (ADR 0004 §2). SQLite's length() of a TEXT value stops at its
-- first NUL, so every TEXT column bounded by length() also refuses NUL
-- (instr(x, char(0)) = 0). The service checks the full rules of ADR 0012
-- §2; these CHECKs are the backstop.

-- Projects. builtin is 1 only for "Unassigned", which this migration
-- inserts with id 1 and both times 0: the row predates any clock, and
-- ADR 0005 §1 forbids time defaults. Names are unique ignoring ASCII case.
CREATE TABLE projects (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT    NOT NULL COLLATE NOCASE CHECK (length(name) BETWEEN 1 AND 100 AND instr(name, char(0)) = 0),
    builtin    INTEGER NOT NULL CHECK (builtin IN (0, 1)),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    CHECK ((builtin = 1) = (id = 1))
) STRICT;
CREATE UNIQUE INDEX projects_name ON projects (name COLLATE NOCASE);
INSERT INTO projects (id, name, builtin, created_at, updated_at) VALUES (1, 'Unassigned', 1, 0, 0);

-- New Relic app names: each unique across all projects, ignoring ASCII
-- case (ADR 0004 §2, ADR 0012 §1). Rows keep the order they were saved in
-- (rowid).
CREATE TABLE project_newrelic_apps (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name       TEXT    NOT NULL COLLATE NOCASE CHECK (length(name) BETWEEN 1 AND 255 AND instr(name, char(0)) = 0)
) STRICT;
CREATE UNIQUE INDEX project_newrelic_apps_name ON project_newrelic_apps (name COLLATE NOCASE);
CREATE INDEX project_newrelic_apps_project ON project_newrelic_apps (project_id);

-- Azure resource groups: each unique across all projects, ignoring ASCII
-- case (ADR 0004 §2, ADR 0012 §1).
CREATE TABLE project_resource_groups (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name       TEXT    NOT NULL COLLATE NOCASE CHECK (length(name) BETWEEN 1 AND 90 AND instr(name, char(0)) = 0)
) STRICT;
CREATE UNIQUE INDEX project_resource_groups_name ON project_resource_groups (name COLLATE NOCASE);
CREATE INDEX project_resource_groups_project ON project_resource_groups (project_id);

-- Repositories on the company MCP: exact, unique per project. The unique
-- index also serves the foreign key.
CREATE TABLE project_repositories (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    repo       TEXT    NOT NULL CHECK (length(CAST(repo AS BLOB)) BETWEEN 3 AND 255 AND instr(repo, char(0)) = 0
                                       AND repo NOT GLOB '*[^A-Za-z0-9._/-]*')
) STRICT;
CREATE UNIQUE INDEX project_repositories_repo ON project_repositories (project_id, repo);

-- Report recipients, stored as NormalizeEmail returns them, unique per
-- project. The length bound mirrors sessions (0002_auth.sql) and must move
-- with it. The unique index also serves the foreign key.
CREATE TABLE project_recipients (
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    email      TEXT    NOT NULL CHECK (length(email) BETWEEN 3 AND 254 AND instr(email, char(0)) = 0)
) STRICT;
CREATE UNIQUE INDEX project_recipients_email ON project_recipients (project_id, email);
