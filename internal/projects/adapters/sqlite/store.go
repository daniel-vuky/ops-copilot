// Package sqlite stores the projects of internal/projects in SQLite, on
// the projects, project_newrelic_apps, project_resource_groups,
// project_repositories and project_recipients tables of migration 0006
// (ADR 0012 §1).
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	msqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

var _ projects.Repository = (*Store)(nil)

// list is one child table of a project. Its table and column names are
// fixed here and never come from input.
type list struct {
	table  string
	column string
	// field is the projects.Field constant the list is named by in errors.
	field string
	// global is true when each value is unique across all projects
	// (ADR 0004 §2), so a unique violation is another project's name.
	global bool
}

// The child tables of migration 0006.
var (
	newRelicApps   = list{table: "project_newrelic_apps", column: "name", field: projects.FieldNewRelicApps, global: true}
	resourceGroups = list{table: "project_resource_groups", column: "name", field: projects.FieldResourceGroups, global: true}
	repositories   = list{table: "project_repositories", column: "repo", field: projects.FieldRepositories}
	recipients     = list{table: "project_recipients", column: "email", field: projects.FieldRecipients}
)

// summaryQuery lists the projects with their lists' counts and their
// investigations' count from grouped subqueries (ADR 0012 §1, ADR 0015
// §13): "Unassigned" first, then by name with the column's NOCASE
// collation, then by id.
const summaryQuery = `SELECT p.id, p.name, p.builtin,
	coalesce(a.n, 0), coalesce(g.n, 0), coalesce(r.n, 0), coalesce(e.n, 0), coalesce(i.n, 0)
FROM projects p
LEFT JOIN (SELECT project_id, count(*) AS n FROM project_newrelic_apps GROUP BY project_id) a ON a.project_id = p.id
LEFT JOIN (SELECT project_id, count(*) AS n FROM project_resource_groups GROUP BY project_id) g ON g.project_id = p.id
LEFT JOIN (SELECT project_id, count(*) AS n FROM project_repositories GROUP BY project_id) r ON r.project_id = p.id
LEFT JOIN (SELECT project_id, count(*) AS n FROM project_recipients GROUP BY project_id) e ON e.project_id = p.id
LEFT JOIN (SELECT project_id, count(*) AS n FROM investigations GROUP BY project_id) i ON i.project_id = p.id
ORDER BY p.builtin DESC, p.name, p.id`

// Store implements projects.Repository. Writes use the write transaction
// of the caller's Write (ADR 0005 §2); reads run in the caller's Write if
// ctx carries one, else on the reader pool.
type Store struct {
	db *platformsqlite.DB
}

// NewStore returns a projects repository on db.
func NewStore(db *platformsqlite.DB) *Store {
	return &Store{db: db}
}

// List implements projects.Repository.
func (s *Store) List(ctx context.Context) ([]projects.Summary, error) {
	rows, err := s.db.Querier(ctx).QueryContext(ctx, summaryQuery)
	if err != nil {
		return nil, fmt.Errorf("projects store: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []projects.Summary
	for rows.Next() {
		var p projects.Summary
		err := rows.Scan(&p.ID, &p.Name, &p.Builtin,
			&p.NewRelicApps, &p.ResourceGroups, &p.Repositories, &p.Recipients, &p.AlertCount)
		if err != nil {
			return nil, fmt.Errorf("projects store: list: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("projects store: list: %w", err)
	}
	return out, nil
}

// Get implements projects.Repository. It reads the project row and then
// each list in saved order, all from one state: in the caller's Write when
// ctx carries one, else in one read transaction on the reader pool, whose
// WAL snapshot no concurrent Write changes.
func (s *Store) Get(ctx context.Context, id int64) (projects.Project, bool, error) {
	if q, err := s.db.WriteTx(ctx); err == nil {
		return readProject(ctx, q, id)
	}
	tx, err := s.db.Reader().BeginTx(ctx, nil)
	if err != nil {
		return projects.Project{}, false, fmt.Errorf("projects store: get: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return readProject(ctx, tx, id)
}

// readProject reads project id with q.
func readProject(ctx context.Context, q platformsqlite.Querier, id int64) (projects.Project, bool, error) {
	var (
		p                projects.Project
		created, updated int64
	)
	err := q.QueryRowContext(ctx,
		"SELECT id, name, builtin, created_at, updated_at FROM projects WHERE id = ?", id,
	).Scan(&p.ID, &p.Name, &p.Builtin, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return projects.Project{}, false, nil
	}
	if err != nil {
		return projects.Project{}, false, fmt.Errorf("projects store: get: %w", err)
	}
	p.CreatedAt = fromMilli(created)
	p.UpdatedAt = fromMilli(updated)
	for _, l := range []struct {
		list
		dst *[]string
	}{
		{newRelicApps, &p.NewRelicApps},
		{resourceGroups, &p.ResourceGroups},
		{repositories, &p.Repositories},
		{recipients, &p.Recipients},
	} {
		values, err := readList(ctx, q, l.list, id)
		if err != nil {
			return projects.Project{}, false, fmt.Errorf("projects store: get: %w", err)
		}
		*l.dst = values
	}
	return p, true, nil
}

// FindOwner implements projects.Repository with one lookup on the unique
// NOCASE index of the kind's table (ADR 0012 §1, ADR 0015 §10). It runs in
// the caller's Write when ctx carries one, else on the reader pool.
func (s *Store) FindOwner(ctx context.Context, kind projects.ResourceKind, name string) (int64, bool, error) {
	var l list
	switch kind {
	case projects.KindNewRelicApp:
		l = newRelicApps
	case projects.KindResourceGroup:
		l = resourceGroups
	default:
		return 0, false, fmt.Errorf("projects store: find owner: unknown resource kind %d", kind)
	}
	var id int64
	err := s.db.Querier(ctx).QueryRowContext(ctx, findOwnerQuery(l), name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("projects store: find owner: %w", err)
	}
	return id, true, nil
}

// findOwnerQuery is the lookup of FindOwner on l: one search of the
// unique NOCASE index of its name column.
func findOwnerQuery(l list) string {
	return "SELECT project_id FROM " + l.table + " WHERE " + l.column + " = ?"
}

// Insert implements projects.Repository.
func (s *Store) Insert(ctx context.Context, c projects.Core, at time.Time) (int64, error) {
	if at.IsZero() {
		return 0, errors.New("projects store: insert: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("projects store: insert: %w", err)
	}
	res, err := q.ExecContext(ctx,
		"INSERT INTO projects (name, builtin, created_at, updated_at) VALUES (?, 0, ?, ?)", c.Name, at, at)
	if err != nil {
		return 0, nameError(ctx, q, "insert", c.Name, 0, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("projects store: insert: %w", err)
	}
	if err := replaceCore(ctx, q, id, c); err != nil {
		return 0, fmt.Errorf("projects store: insert: %w", err)
	}
	return id, nil
}

// UpdateCore implements projects.Repository.
func (s *Store) UpdateCore(ctx context.Context, id int64, c projects.Core, at time.Time) error {
	if at.IsZero() {
		return errors.New("projects store: update core: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("projects store: update core: %w", err)
	}
	res, err := q.ExecContext(ctx, "UPDATE projects SET name = ?, updated_at = ? WHERE id = ?", c.Name, at, id)
	if err != nil {
		return nameError(ctx, q, "update core", c.Name, id, err)
	}
	if err := mustChangeOne(res); err != nil {
		return fmt.Errorf("projects store: update core: %w", err)
	}
	if err := replaceCore(ctx, q, id, c); err != nil {
		return fmt.Errorf("projects store: update core: %w", err)
	}
	return nil
}

// SetRepositories implements projects.Repository.
func (s *Store) SetRepositories(ctx context.Context, id int64, repos []string, at time.Time) error {
	return s.setList(ctx, "set repositories", repositories, id, repos, at)
}

// SetRecipients implements projects.Repository.
func (s *Store) SetRecipients(ctx context.Context, id int64, emails []string, at time.Time) error {
	return s.setList(ctx, "set recipients", recipients, id, emails, at)
}

// setList sets the UpdatedAt of project id to at and replaces its list l
// with values, in the caller's Write.
func (s *Store) setList(ctx context.Context, op string, l list, id int64, values []string, at time.Time) error {
	if at.IsZero() {
		return fmt.Errorf("projects store: %s: at must be set", op)
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("projects store: %s: %w", op, err)
	}
	res, err := q.ExecContext(ctx, "UPDATE projects SET updated_at = ? WHERE id = ?", at, id)
	if err != nil {
		return fmt.Errorf("projects store: %s: %w", op, err)
	}
	if err := mustChangeOne(res); err != nil {
		return fmt.Errorf("projects store: %s: %w", op, err)
	}
	if err := replaceList(ctx, q, l, id, values); err != nil {
		return fmt.Errorf("projects store: %s: %w", op, err)
	}
	return nil
}

// replaceCore replaces the New Relic apps and resource groups of project
// id.
func replaceCore(ctx context.Context, q platformsqlite.Querier, id int64, c projects.Core) error {
	if err := replaceList(ctx, q, newRelicApps, id, c.NewRelicApps); err != nil {
		return err
	}
	return replaceList(ctx, q, resourceGroups, id, c.ResourceGroups)
}

// replaceList deletes the rows of l for project id and inserts values in
// order, so rowid keeps the saved order. A value of a global list that
// another project owns fails with *projects.DuplicateError, found from the
// unique index's violation (ADR 0012 §4). At most projects.MaxEntries
// values are inserted, one statement each.
func replaceList(ctx context.Context, q platformsqlite.Querier, l list, id int64, values []string) error {
	if _, err := q.ExecContext(ctx, "DELETE FROM "+l.table+" WHERE project_id = ?", id); err != nil {
		return fmt.Errorf("replace %s: %w", l.table, err)
	}
	insert := "INSERT INTO " + l.table + " (project_id, " + l.column + ") VALUES (?, ?)"
	for _, v := range values {
		_, err := q.ExecContext(ctx, insert, id, v)
		if err == nil {
			continue
		}
		if l.global && isUniqueViolation(err) {
			owner, ok, lookupErr := ownerOf(ctx, q, l, v)
			if lookupErr != nil {
				return fmt.Errorf("replace %s: %w", l.table, errors.Join(err, lookupErr))
			}
			if ok {
				return projects.NewDuplicateError(l.field, v, owner)
			}
		}
		return fmt.Errorf("replace %s: %w", l.table, err)
	}
	return nil
}

// readList returns the values of l for project id in saved order, never
// nil.
func readList(ctx context.Context, q platformsqlite.Querier, l list, id int64) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT "+l.column+" FROM "+l.table+" WHERE project_id = ? ORDER BY rowid", id)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", l.table, err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("read %s: %w", l.table, err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", l.table, err)
	}
	return out, nil
}

// ownerOf returns the name of the project whose list l holds v, compared
// with the column's NOCASE collation.
func ownerOf(ctx context.Context, q platformsqlite.Querier, l list, v string) (string, bool, error) {
	var name string
	err := q.QueryRowContext(ctx, "SELECT p.name FROM "+l.table+" t JOIN projects p ON p.id = t.project_id WHERE t."+
		l.column+" = ?", v).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return name, true, nil
}

// nameError maps the error of writing project name name: a unique
// violation by another project (not self) becomes *projects.DuplicateError
// naming it (ADR 0012 §4); anything else is wrapped with op.
func nameError(ctx context.Context, q platformsqlite.Querier, op, name string, self int64, err error) error {
	if isUniqueViolation(err) {
		var owner string
		lookupErr := q.QueryRowContext(ctx, "SELECT name FROM projects WHERE name = ? AND id != ?", name, self).
			Scan(&owner)
		if lookupErr == nil {
			return projects.NewDuplicateError(projects.FieldName, name, owner)
		}
		if !errors.Is(lookupErr, sql.ErrNoRows) {
			err = errors.Join(err, lookupErr)
		}
	}
	return fmt.Errorf("projects store: %s: %w", op, err)
}

// isUniqueViolation reports whether err is SQLite's
// SQLITE_CONSTRAINT_UNIQUE.
func isUniqueViolation(err error) bool {
	var se *msqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}

// mustChangeOne returns projects.ErrNotFound unless res changed a row.
func mustChangeOne(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return projects.ErrNotFound
	}
	return nil
}

// fromMilli converts a stored time (ADR 0005 §1).
func fromMilli(v int64) time.Time {
	return time.UnixMilli(v).UTC()
}
