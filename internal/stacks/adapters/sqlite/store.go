// Package sqlite stores the declared stacks of internal/stacks in SQLite,
// on the stack_files and stack_packages tables of migration 0010 (ADR 0016
// decision 2).
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	msqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

var _ stacks.Repository = (*Store)(nil)

// insertBatch is the most rows one INSERT INTO stack_packages writes (ADR
// 0016 decision 11).
const insertBatch = 100

// packageColumns is the number of values each stack_packages row binds.
const packageColumns = 7

// readFilesQuery lists a project's files by name.
const readFilesQuery = `SELECT id, name, ecosystem, package_count, guessed, uploaded_at
FROM stack_files WHERE project_id = ? ORDER BY name`

// readHandEntriesQuery lists a project's hand entries by ecosystem, name
// and version, in the order of the stack_packages_hand index.
const readHandEntriesQuery = `SELECT id, ecosystem, name, version, created_at
FROM stack_packages WHERE project_id = ? AND file_id IS NULL ORDER BY ecosystem, name, version`

// countHandEntriesQuery counts a project's hand entries on the
// stack_packages_hand index.
const countHandEntriesQuery = `SELECT count(*) FROM stack_packages WHERE project_id = ? AND file_id IS NULL`

// scanPackagesQuery lists every package of every project with its
// source, in the order stacks.Repository.ScanPackages documents.
const scanPackagesQuery = `SELECT p.project_id, p.ecosystem, p.name, p.version, p.guessed,
	coalesce(f.name, '` + stacks.SourceByHand + `') AS source
FROM stack_packages AS p LEFT JOIN stack_files AS f ON f.id = p.file_id
ORDER BY p.project_id, p.ecosystem, p.name, p.version, source`

// Store implements stacks.Repository. Writes use the write transaction of
// the caller's Write (ADR 0005 §2); reads run in the caller's Write if ctx
// carries one, else on the reader pool. No write touches the projects
// table (ADR 0016 decision 11).
type Store struct {
	db *platformsqlite.DB
}

// NewStore returns a stacks repository on db.
func NewStore(db *platformsqlite.DB) *Store {
	return &Store{db: db}
}

// Read implements stacks.Repository. It reads the files and the hand
// entries from one state: in the caller's Write when ctx carries one, else
// in one read transaction on the reader pool, whose WAL snapshot no
// concurrent Write changes.
func (s *Store) Read(ctx context.Context, projectID int64) (stacks.Stack, error) {
	if q, err := s.db.WriteTx(ctx); err == nil {
		return readStack(ctx, q, projectID)
	}
	tx, err := s.db.Reader().BeginTx(ctx, nil)
	if err != nil {
		return stacks.Stack{}, fmt.Errorf("stacks store: read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return readStack(ctx, tx, projectID)
}

// readStack reads the stack of projectID with q.
func readStack(ctx context.Context, q platformsqlite.Querier, projectID int64) (stacks.Stack, error) {
	files, err := readFiles(ctx, q, projectID)
	if err != nil {
		return stacks.Stack{}, fmt.Errorf("stacks store: read: %w", err)
	}
	hand, err := readHandEntries(ctx, q, projectID)
	if err != nil {
		return stacks.Stack{}, fmt.Errorf("stacks store: read: %w", err)
	}
	total := len(hand)
	for _, f := range files {
		total += f.PackageCount
	}
	return stacks.Stack{PackageCount: total, Files: files, Packages: hand}, nil
}

// readFiles returns the files of projectID by name, never nil.
func readFiles(ctx context.Context, q platformsqlite.Querier, projectID int64) ([]stacks.File, error) {
	rows, err := q.QueryContext(ctx, readFilesQuery, projectID)
	if err != nil {
		return nil, fmt.Errorf("files: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []stacks.File{}
	for rows.Next() {
		var (
			f             stacks.File
			name, eco     string
			uploaded      int64
			nameOK, ecoOK bool
		)
		if err := rows.Scan(&f.ID, &name, &eco, &f.PackageCount, &f.Guessed, &uploaded); err != nil {
			return nil, fmt.Errorf("files: %w", err)
		}
		f.Name, nameOK = stacks.LookupFileName(name)
		f.Ecosystem, ecoOK = stacks.ParseEcosystem(eco)
		if !nameOK || !ecoOK {
			return nil, fmt.Errorf("files: file %d has an unknown name or ecosystem", f.ID)
		}
		f.UploadedAt = fromMilli(uploaded)
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("files: %w", err)
	}
	return out, nil
}

// readHandEntries returns the hand entries of projectID by ecosystem, name
// and version, never nil.
func readHandEntries(ctx context.Context, q platformsqlite.Querier, projectID int64) ([]stacks.HandEntry, error) {
	rows, err := q.QueryContext(ctx, readHandEntriesQuery, projectID)
	if err != nil {
		return nil, fmt.Errorf("hand entries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []stacks.HandEntry{}
	for rows.Next() {
		var (
			h       stacks.HandEntry
			eco     string
			created int64
			ok      bool
		)
		if err := rows.Scan(&h.ID, &eco, &h.Name, &h.Version, &created); err != nil {
			return nil, fmt.Errorf("hand entries: %w", err)
		}
		if h.Ecosystem, ok = stacks.ParseEcosystem(eco); !ok {
			return nil, fmt.Errorf("hand entries: entry %d has an unknown ecosystem", h.ID)
		}
		h.CreatedAt = fromMilli(created)
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hand entries: %w", err)
	}
	return out, nil
}

// ScanPackages implements stacks.Repository. Outside a Write it reads in
// one read transaction on the reader pool, so the whole scan sees one WAL
// snapshot. A stored ecosystem or file name the domain does not know
// fails the scan; no error quotes row data.
func (s *Store) ScanPackages(ctx context.Context, fn func(stacks.ScanPackage) error) error {
	if q, err := s.db.WriteTx(ctx); err == nil {
		return scanPackages(ctx, q, fn)
	}
	tx, err := s.db.Reader().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("stacks store: scan packages: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return scanPackages(ctx, tx, fn)
}

// scanPackages streams the rows of scanPackagesQuery to fn with q. fn's
// error is returned as it is; any other is wrapped.
func scanPackages(ctx context.Context, q platformsqlite.Querier, fn func(stacks.ScanPackage) error) (err error) {
	rows, err := q.QueryContext(ctx, scanPackagesQuery)
	if err != nil {
		return fmt.Errorf("stacks store: scan packages: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("stacks store: scan packages: %w", cerr)
		}
	}()
	for rows.Next() {
		var (
			p           stacks.ScanPackage
			eco, source string
			ok          bool
		)
		if err := rows.Scan(&p.ProjectID, &eco, &p.Name, &p.Version, &p.Guessed, &source); err != nil {
			return fmt.Errorf("stacks store: scan packages: %w", err)
		}
		if p.Ecosystem, ok = stacks.ParseEcosystem(eco); !ok {
			return fmt.Errorf("stacks store: scan packages: a package of project %d has an unknown ecosystem",
				p.ProjectID)
		}
		if p.Source, ok = scanSource(source); !ok {
			return fmt.Errorf("stacks store: scan packages: a package of project %d has an unknown file name",
				p.ProjectID)
		}
		if err := fn(p); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("stacks store: scan packages: %w", err)
	}
	return nil
}

// scanSource returns the domain's constant for a stored source: an
// accepted file name or stacks.SourceByHand.
func scanSource(s string) (string, bool) {
	if s == stacks.SourceByHand {
		return stacks.SourceByHand, true
	}
	name, ok := stacks.LookupFileName(s)
	return string(name), ok
}

// ReplaceFile implements stacks.Repository.
func (s *Store) ReplaceFile(ctx context.Context, projectID int64, name stacks.FileName, pkgs []stacks.Package,
	at time.Time,
) error {
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("stacks store: replace file: %w", err)
	}
	if err := replaceFile(ctx, q, projectID, name, pkgs, at); err != nil {
		return fmt.Errorf("stacks store: replace file: %w", err)
	}
	return nil
}

// replaceFile deletes the file name of projectID, whose packages cascade,
// then inserts the new file and pkgs with q, in statements of at most
// insertBatch rows.
func replaceFile(ctx context.Context, q platformsqlite.Querier, projectID int64, name stacks.FileName,
	pkgs []stacks.Package, at time.Time,
) error {
	if at.IsZero() {
		return errors.New("at must be set")
	}
	eco := name.Ecosystem()
	if eco == "" {
		return errors.New("unknown file name")
	}
	guessed := false
	for _, p := range pkgs {
		if p.Guessed {
			guessed = true
			break
		}
	}
	if _, err := q.ExecContext(ctx,
		"DELETE FROM stack_files WHERE project_id = ? AND name = ?", projectID, string(name)); err != nil {
		return fmt.Errorf("delete the old file: %w", err)
	}
	res, err := q.ExecContext(ctx,
		"INSERT INTO stack_files (project_id, name, ecosystem, package_count, guessed, uploaded_at) VALUES (?, ?, ?, ?, ?, ?)",
		projectID, string(name), string(eco), len(pkgs), guessed, at)
	if err != nil {
		return fmt.Errorf("insert the file: %w", err)
	}
	fileID, err := res.LastInsertId()
	if err != nil {
		return fmt.Errorf("insert the file: %w", err)
	}
	args := make([]any, 0, min(len(pkgs), insertBatch)*packageColumns)
	for start := 0; start < len(pkgs); start += insertBatch {
		batch := pkgs[start:min(start+insertBatch, len(pkgs))]
		args = args[:0]
		for _, p := range batch {
			args = append(args, projectID, fileID, string(p.Ecosystem), p.Name, p.Version, p.Guessed, at)
		}
		if _, err := q.ExecContext(ctx, insertPackagesSQL(len(batch)), args...); err != nil {
			return fmt.Errorf("insert packages: %w", err)
		}
	}
	return nil
}

// fullBatchSQL is the statement of a full batch, built once.
var fullBatchSQL = buildInsertPackagesSQL(insertBatch)

// insertPackagesSQL returns the INSERT INTO stack_packages statement for n
// rows, 1 <= n <= insertBatch.
func insertPackagesSQL(n int) string {
	if n == insertBatch {
		return fullBatchSQL
	}
	return buildInsertPackagesSQL(n)
}

// buildInsertPackagesSQL builds the INSERT INTO stack_packages statement
// for n rows of packageColumns bound values each.
func buildInsertPackagesSQL(n int) string {
	const row = "(?, ?, ?, ?, ?, ?, ?)"
	var b strings.Builder
	b.WriteString("INSERT INTO stack_packages (project_id, file_id, ecosystem, name, version, guessed, created_at) VALUES ")
	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(row)
	}
	return b.String()
}

// RemoveFile implements stacks.Repository. The file's packages cascade.
func (s *Store) RemoveFile(ctx context.Context, projectID, fileID int64) (bool, error) {
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("stacks store: remove file: %w", err)
	}
	res, err := q.ExecContext(ctx, "DELETE FROM stack_files WHERE id = ? AND project_id = ?", fileID, projectID)
	if err != nil {
		return false, fmt.Errorf("stacks store: remove file: %w", err)
	}
	return changedOne(res, "remove file")
}

// CountHandEntries implements stacks.Repository.
func (s *Store) CountHandEntries(ctx context.Context, projectID int64) (int, error) {
	var n int
	if err := s.db.Querier(ctx).QueryRowContext(ctx, countHandEntriesQuery, projectID).Scan(&n); err != nil {
		return 0, fmt.Errorf("stacks store: count hand entries: %w", err)
	}
	return n, nil
}

// AddHandEntry implements stacks.Repository. A unique violation of
// stack_packages_hand gives stacks.ErrDuplicate.
func (s *Store) AddHandEntry(ctx context.Context, projectID int64, p stacks.Package, at time.Time) error {
	if at.IsZero() {
		return errors.New("stacks store: add hand entry: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("stacks store: add hand entry: %w", err)
	}
	_, err = q.ExecContext(ctx,
		"INSERT INTO stack_packages (project_id, file_id, ecosystem, name, version, guessed, created_at) "+
			"VALUES (?, NULL, ?, ?, ?, ?, ?)",
		projectID, string(p.Ecosystem), p.Name, p.Version, p.Guessed, at)
	if isUniqueViolation(err) {
		return fmt.Errorf("stacks store: add hand entry: %w", stacks.ErrDuplicate)
	}
	if err != nil {
		return fmt.Errorf("stacks store: add hand entry: %w", err)
	}
	return nil
}

// RemoveHandEntry implements stacks.Repository. A file's package is not a
// hand entry and is never removed here.
func (s *Store) RemoveHandEntry(ctx context.Context, projectID, entryID int64) (bool, error) {
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("stacks store: remove hand entry: %w", err)
	}
	res, err := q.ExecContext(ctx,
		"DELETE FROM stack_packages WHERE id = ? AND project_id = ? AND file_id IS NULL", entryID, projectID)
	if err != nil {
		return false, fmt.Errorf("stacks store: remove hand entry: %w", err)
	}
	return changedOne(res, "remove hand entry")
}

// changedOne reports whether res changed a row.
func changedOne(res sql.Result, op string) (bool, error) {
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("stacks store: %s: %w", op, err)
	}
	return n > 0, nil
}

// isUniqueViolation reports whether err is SQLite's
// SQLITE_CONSTRAINT_UNIQUE.
func isUniqueViolation(err error) bool {
	var se *msqlite.Error
	return errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}

// fromMilli converts a stored time (ADR 0005 §1).
func fromMilli(v int64) time.Time {
	return time.UnixMilli(v).UTC()
}
