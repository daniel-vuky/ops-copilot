// Package sqlite stores the documents of internal/knowledge and their
// extracted pages in SQLite, on the documents and document_pages tables of
// migration 0003 (ADR 0001 §9, ADR 0008).
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

var _ knowledge.Repository = (*Documents)(nil)

// pageBatch is the most page rows one INSERT writes.
const pageBatch = 100

// docColumns are the columns scanDoc reads, in its order.
const docColumns = `id, name, type, size_bytes, hash, state, failure_reason, text_bytes, job_id,
	uploaded_at, uploaded_by, uploaded_by_name, deleted_at, deleted_by`

// Documents implements knowledge.Repository. Writes use the write
// transaction of the caller's Write (ADR 0005 §2); reads run in the
// caller's Write if ctx carries one, else on the reader pool.
type Documents struct {
	db *platformsqlite.DB
}

// NewDocuments returns a document repository on db.
func NewDocuments(db *platformsqlite.DB) *Documents {
	return &Documents{db: db}
}

// Insert implements knowledge.Repository. The unique index on live hashes
// refuses a second live document with d.Hash.
func (r *Documents) Insert(ctx context.Context, d knowledge.Document) (int64, error) {
	if d.UploadedAt.IsZero() {
		return 0, errors.New("documents store: insert: UploadedAt must be set")
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("documents store: insert: %w", err)
	}
	var deletedAt any
	if d.DeletedAt != nil {
		deletedAt = *d.DeletedAt
	}
	res, err := q.ExecContext(ctx, `INSERT INTO documents
		(name, type, size_bytes, hash, state, failure_reason, text_bytes, job_id,
		 uploaded_at, uploaded_by, uploaded_by_name, deleted_at, deleted_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.Name, string(d.Type), d.SizeBytes, d.Hash, string(d.State), nullString(d.FailureReason), d.TextBytes,
		nullID(d.JobID), d.UploadedAt, d.UploadedBy, d.UploadedByName, deletedAt, nullString(d.DeletedBy))
	if err != nil {
		return 0, fmt.Errorf("documents store: insert: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("documents store: insert: %w", err)
	}
	return id, nil
}

// Get implements knowledge.Repository.
func (r *Documents) Get(ctx context.Context, id int64) (knowledge.Document, error) {
	row := r.db.Querier(ctx).QueryRowContext(ctx, "SELECT "+docColumns+" FROM documents WHERE id = ?", id)
	d, err := scanDoc(row)
	if errors.Is(err, sql.ErrNoRows) {
		return knowledge.Document{}, knowledge.ErrNotFound
	}
	if err != nil {
		return knowledge.Document{}, fmt.Errorf("documents store: get: %w", err)
	}
	return d, nil
}

// LiveByHash implements knowledge.Repository.
func (r *Documents) LiveByHash(ctx context.Context, hash string) (knowledge.Document, bool, error) {
	row := r.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+docColumns+" FROM documents WHERE hash = ? AND deleted_at IS NULL", hash)
	d, err := scanDoc(row)
	if errors.Is(err, sql.ErrNoRows) {
		return knowledge.Document{}, false, nil
	}
	if err != nil {
		return knowledge.Document{}, false, fmt.Errorf("documents store: live by hash: %w", err)
	}
	return d, true, nil
}

// ListLive implements knowledge.Repository.
func (r *Documents) ListLive(ctx context.Context) ([]knowledge.Document, error) {
	rows, err := r.db.Querier(ctx).QueryContext(ctx, "SELECT "+docColumns+
		" FROM documents WHERE deleted_at IS NULL ORDER BY uploaded_at DESC, id DESC")
	if err != nil {
		return nil, fmt.Errorf("documents store: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []knowledge.Document{}
	for rows.Next() {
		d, err := scanDoc(rows)
		if err != nil {
			return nil, fmt.Errorf("documents store: list: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("documents store: list: %w", err)
	}
	return out, nil
}

// LiveBytes implements knowledge.Repository.
func (r *Documents) LiveBytes(ctx context.Context) (int64, error) {
	n, err := r.sumLive(ctx, "size_bytes")
	if err != nil {
		return 0, fmt.Errorf("documents store: live bytes: %w", err)
	}
	return n, nil
}

// LiveTextBytes implements knowledge.Repository.
func (r *Documents) LiveTextBytes(ctx context.Context) (int64, error) {
	n, err := r.sumLive(ctx, "text_bytes")
	if err != nil {
		return 0, fmt.Errorf("documents store: live text bytes: %w", err)
	}
	return n, nil
}

// sumLive sums column, a constant of this file, over the live documents.
func (r *Documents) sumLive(ctx context.Context, column string) (int64, error) {
	var n int64
	err := r.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT COALESCE(SUM("+column+"), 0) FROM documents WHERE deleted_at IS NULL").Scan(&n)
	return n, err
}

// UpdateFile implements knowledge.Repository. It also clears the current
// job: the caller queues the new extraction and records it with SetJob in
// the same Write.
func (r *Documents) UpdateFile(ctx context.Context, d knowledge.Document) error {
	if d.UploadedAt.IsZero() {
		return errors.New("documents store: update file: UploadedAt must be set")
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("documents store: update file: %w", err)
	}
	res, err := q.ExecContext(ctx, `UPDATE documents
		SET name = ?, type = ?, size_bytes = ?, hash = ?, state = ?, failure_reason = NULL, text_bytes = 0,
		    job_id = NULL, uploaded_at = ?, uploaded_by = ?, uploaded_by_name = ?
		WHERE id = ? AND deleted_at IS NULL`,
		d.Name, string(d.Type), d.SizeBytes, d.Hash, string(knowledge.StateExtracting),
		d.UploadedAt, d.UploadedBy, d.UploadedByName, d.ID)
	if err != nil {
		return fmt.Errorf("documents store: update file: %w", err)
	}
	return liveRowChanged(res, "update file")
}

// SetJob implements knowledge.Repository. A job id is always positive.
func (r *Documents) SetJob(ctx context.Context, id, jobID int64) error {
	if jobID <= 0 {
		return fmt.Errorf("documents store: set job: job id %d is not positive", jobID)
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("documents store: set job: %w", err)
	}
	res, err := q.ExecContext(ctx, "UPDATE documents SET job_id = ? WHERE id = ? AND deleted_at IS NULL", jobID, id)
	if err != nil {
		return fmt.Errorf("documents store: set job: %w", err)
	}
	return liveRowChanged(res, "set job")
}

// MarkExtracted implements knowledge.Repository. The conditional UPDATE
// runs first, so the pages are touched only when it matched the row. On an
// error the row and pages may be partly written; the caller must return it
// so the Write rolls back.
func (r *Documents) MarkExtracted(ctx context.Context, id, jobID int64, hash string, pages []knowledge.Page,
	state knowledge.State, textBytes int64,
) (bool, error) {
	if state != knowledge.StateExtracted && state != knowledge.StateNoText {
		return false, fmt.Errorf("documents store: mark extracted: state %q is not extracted or no_text", state)
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("documents store: mark extracted: %w", err)
	}
	ok, err := markCurrent(ctx, q, id, jobID, hash, "text_bytes = ?", string(state), textBytes)
	if err != nil || !ok {
		if err != nil {
			err = fmt.Errorf("documents store: mark extracted: %w", err)
		}
		return false, err
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM document_pages WHERE hash = ?", hash); err != nil {
		return false, fmt.Errorf("documents store: mark extracted: delete pages: %w", err)
	}
	if err := insertPageBatches(ctx, q, hash, pages); err != nil {
		return false, fmt.Errorf("documents store: mark extracted: insert pages: %w", err)
	}
	return true, nil
}

// MarkFailed implements knowledge.Repository. An empty reason is refused:
// the schema stores no reason as NULL, never as "".
func (r *Documents) MarkFailed(ctx context.Context, id, jobID int64, hash, reason string) (bool, error) {
	if reason == "" {
		return false, errors.New("documents store: mark failed: reason must be set")
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("documents store: mark failed: %w", err)
	}
	ok, err := markCurrent(ctx, q, id, jobID, hash, "failure_reason = ?", string(knowledge.StateFailed), reason)
	if err != nil {
		return false, fmt.Errorf("documents store: mark failed: %w", err)
	}
	return ok, nil
}

// markCurrent sets state and one more column (set, with its value) on
// document id, only while it is live, holds hash, is extracting and has
// jobID as its current job (ADR 0008 §8). It reports whether it matched.
func markCurrent(ctx context.Context, q platformsqlite.Querier, id, jobID int64, hash, set, state string,
	value any,
) (bool, error) {
	res, err := q.ExecContext(ctx, `UPDATE documents SET state = ?, `+set+`
		WHERE id = ? AND job_id = ? AND hash = ? AND state = ? AND deleted_at IS NULL`,
		state, value, id, jobID, hash, string(knowledge.StateExtracting))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// insertPageBatches inserts pages of hash in multi-row INSERTs of up to
// pageBatch rows each.
func insertPageBatches(ctx context.Context, q platformsqlite.Querier, hash string, pages []knowledge.Page) error {
	for start := 0; start < len(pages); start += pageBatch {
		if err := insertPages(ctx, q, hash, pages[start:min(start+pageBatch, len(pages))]); err != nil {
			return err
		}
	}
	return nil
}

// insertPages inserts pages of hash in one multi-row INSERT, and nothing
// when pages is empty. A page with no title stores NULL.
func insertPages(ctx context.Context, q platformsqlite.Querier, hash string, pages []knowledge.Page) error {
	if len(pages) == 0 {
		return nil
	}
	args := make([]any, 0, 4*len(pages))
	for _, p := range pages {
		args = append(args, hash, p.Number, nullString(p.Title), p.Text)
	}
	query := "INSERT INTO document_pages (hash, page, title, text) VALUES (?, ?, ?, ?)" +
		strings.Repeat(", (?, ?, ?, ?)", len(pages)-1)
	_, err := q.ExecContext(ctx, query, args...)
	return err
}

// MarkDeleted implements knowledge.Repository.
func (r *Documents) MarkDeleted(ctx context.Context, id int64, at time.Time, by string) error {
	if at.IsZero() {
		return errors.New("documents store: mark deleted: at must be set")
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("documents store: mark deleted: %w", err)
	}
	res, err := q.ExecContext(ctx,
		"UPDATE documents SET deleted_at = ?, deleted_by = ? WHERE id = ? AND deleted_at IS NULL", at, by, id)
	if err != nil {
		return fmt.Errorf("documents store: mark deleted: %w", err)
	}
	return liveRowChanged(res, "mark deleted")
}

// DeletePages implements knowledge.Repository.
func (r *Documents) DeletePages(ctx context.Context, hash string) error {
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("documents store: delete pages: %w", err)
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM document_pages WHERE hash = ?", hash); err != nil {
		return fmt.Errorf("documents store: delete pages: %w", err)
	}
	return nil
}

// LiveHashes implements knowledge.Repository.
func (r *Documents) LiveHashes(ctx context.Context) (map[string]struct{}, error) {
	rows, err := r.db.Querier(ctx).QueryContext(ctx, "SELECT hash FROM documents WHERE deleted_at IS NULL")
	if err != nil {
		return nil, fmt.Errorf("documents store: live hashes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]struct{})
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, fmt.Errorf("documents store: live hashes: %w", err)
		}
		out[h] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("documents store: live hashes: %w", err)
	}
	return out, nil
}

// liveRowChanged returns knowledge.ErrNotFound when an UPDATE of one live
// document matched no row.
func liveRowChanged(res sql.Result, op string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("documents store: %s: %w", op, err)
	}
	if n == 0 {
		return knowledge.ErrNotFound
	}
	return nil
}

// scanner is a *sql.Row or *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// scanDoc reads one row of docColumns.
func scanDoc(s scanner) (knowledge.Document, error) {
	var (
		d                 knowledge.Document
		typ, state        string
		reason, deletedBy sql.NullString
		jobID, deletedAt  sql.NullInt64
		uploadedAt        int64
	)
	err := s.Scan(&d.ID, &d.Name, &typ, &d.SizeBytes, &d.Hash, &state, &reason, &d.TextBytes, &jobID,
		&uploadedAt, &d.UploadedBy, &d.UploadedByName, &deletedAt, &deletedBy)
	if err != nil {
		return knowledge.Document{}, err
	}
	d.Type = knowledge.Type(typ)
	d.State = knowledge.State(state)
	d.FailureReason = reason.String
	d.JobID = jobID.Int64
	d.UploadedAt = time.UnixMilli(uploadedAt).UTC()
	if deletedAt.Valid {
		t := time.UnixMilli(deletedAt.Int64).UTC()
		d.DeletedAt = &t
	}
	d.DeletedBy = deletedBy.String
	return d, nil
}

// nullString binds v, or NULL when v is "".
func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// nullID binds id, or NULL when id is 0 (no job yet).
func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}
