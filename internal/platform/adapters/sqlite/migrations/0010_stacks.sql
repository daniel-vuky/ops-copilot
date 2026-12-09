-- Declared stacks (ADR 0016 decision 2): the packages a project declares
-- through uploaded lockfiles and manifests, and by hand. The uploaded bytes
-- are never stored. Row ids use AUTOINCREMENT so an id held by a client
-- never names a later row. SQLite's length() of a TEXT value stops at its
-- first NUL, so every TEXT column bounded by length() also refuses NUL
-- (instr(x, char(0)) = 0). The service checks the full rules of ADR 0016
-- decisions 3 to 6 and 12; these CHECKs are the backstop. "Unassigned"
-- (id 1) has no stack (decision 13). Projects have no delete; the cascades
-- keep a future one simple.

-- One row per uploaded file of a project, at most one per name: a
-- re-upload deletes the row (its packages cascade) and inserts a new one
-- in the same Write (decision 11). package_count is the number of its
-- packages; guessed is 1 when at least one of them is guessed. The unique
-- (project_id, name) constraint also serves the foreign key and the read
-- of a project's files by name.
CREATE TABLE stack_files (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id    INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    name          TEXT    NOT NULL CHECK (name IN ('composer.lock', 'composer.json', 'package-lock.json', 'package.json',
                                                   'pnpm-lock.yaml', 'yarn.lock', 'go.mod', 'requirements.txt')),
    ecosystem     TEXT    NOT NULL CHECK (ecosystem IN ('npm', 'Packagist', 'Go', 'PyPI')),
    package_count INTEGER NOT NULL CHECK (package_count >= 0),
    guessed       INTEGER NOT NULL CHECK (guessed IN (0, 1)),
    uploaded_at   INTEGER NOT NULL,
    CHECK (project_id <> 1),
    UNIQUE (project_id, name)
) STRICT;

-- One row per declared package: a file's package (file_id set) or a hand
-- entry (file_id NULL). Names and versions are normalised by the service
-- (decision 6). version '' means unknown, a guessed range with no lower
-- bound (decision 5), so only a file's package may have it; Other is for
-- hand entries only, and a hand entry is never guessed (decision 12).
-- Package ids change on every re-upload; nothing keys on them.
CREATE TABLE stack_packages (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    project_id INTEGER NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    file_id    INTEGER REFERENCES stack_files (id) ON DELETE CASCADE,
    ecosystem  TEXT    NOT NULL CHECK (ecosystem IN ('npm', 'Packagist', 'Go', 'PyPI', 'Other')),
    name       TEXT    NOT NULL CHECK (length(CAST(name AS BLOB)) BETWEEN 1 AND 512 AND instr(name, char(0)) = 0),
    version    TEXT    NOT NULL CHECK (length(CAST(version AS BLOB)) <= 128 AND instr(version, char(0)) = 0),
    guessed    INTEGER NOT NULL CHECK (guessed IN (0, 1)),
    created_at INTEGER NOT NULL,
    CHECK (ecosystem <> 'Other' OR file_id IS NULL),
    CHECK (guessed = 0 OR file_id IS NOT NULL),
    CHECK (version <> '' OR guessed = 1),
    CHECK (project_id <> 1)
) STRICT;
-- Serves the cascade from stack_files.
CREATE INDEX stack_packages_file ON stack_packages (file_id);
-- Keeps hand entries unique per project and serves their read, in
-- ecosystem, name and version order, and their count.
CREATE UNIQUE INDEX stack_packages_hand ON stack_packages (project_id, ecosystem, name, version) WHERE file_id IS NULL;
