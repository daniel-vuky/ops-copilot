// Package sqlite stores the documents of internal/knowledge, their
// extracted pages and their search chunks in SQLite, on the documents,
// document_pages and document_chunks tables and the document_chunks_fts
// index of migrations 0003 and 0004 (ADR 0001 §9, ADR 0008, ADR 0010).
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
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

// hitMarkers are U+0002 and U+0003, which mark hits in snippets and so
// never appear in a stored folded text (ADR 0010 §3).
const hitMarkers = "\x02\x03"

// docColumns are the columns scanDoc reads, in its order.
const docColumns = `id, name, type, size_bytes, hash, state, failure_reason, text_bytes, chunk_count, job_id,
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
		(name, type, size_bytes, hash, state, failure_reason, text_bytes, chunk_count, job_id,
		 uploaded_at, uploaded_by, uploaded_by_name, deleted_at, deleted_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.Name, string(d.Type), d.SizeBytes, d.Hash, string(d.State), nullString(d.FailureReason), d.TextBytes,
		d.ChunkCount, nullID(d.JobID), d.UploadedAt, d.UploadedBy, d.UploadedByName, deletedAt, nullString(d.DeletedBy))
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

// Totals implements knowledge.Repository. It scans the live documents, as
// ListLive does (ADR 0031 decision 13).
func (r *Documents) Totals(ctx context.Context) (knowledge.Totals, error) {
	var t knowledge.Totals
	err := r.db.Querier(ctx).QueryRowContext(ctx, `SELECT count(*), COALESCE(SUM(size_bytes), 0),
		count(*) FILTER (WHERE state = ?)
		FROM documents WHERE deleted_at IS NULL`, string(knowledge.StateNoText)).
		Scan(&t.Count, &t.SizeBytes, &t.WithoutText)
	if err != nil {
		return knowledge.Totals{}, fmt.Errorf("documents store: totals: %w", err)
	}
	return t, nil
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
// the same Write. The chunk count goes back to 0 with the state, as the
// schema requires (ADR 0010 §5).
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
		    chunk_count = 0, job_id = NULL, uploaded_at = ?, uploaded_by = ?, uploaded_by_name = ?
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
// runs first, so the pages are touched only when it matched the row. Each
// page's headings are stored as JSON beside it (ADR 0010 §1). On an error
// the row and pages may be partly written; the caller must return it so
// the Write rolls back.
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
	ok, err := markCurrent(ctx, q, id, jobID, hash, fromExtracting, "state = ?, text_bytes = ?", string(state), textBytes)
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
// the schema stores no reason as NULL, never as "". Once the row is marked,
// the pages and chunks of hash are deleted whatever the earlier state: a
// failed document holds no text (ADR 0010 §5), and an extracting one has
// none to lose. On an error after the UPDATE the caller must return it so
// the Write rolls back.
func (r *Documents) MarkFailed(ctx context.Context, id, jobID int64, hash, reason string) (bool, error) {
	if reason == "" {
		return false, errors.New("documents store: mark failed: reason must be set")
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("documents store: mark failed: %w", err)
	}
	ok, err := markCurrent(ctx, q, id, jobID, hash, fromExtractingOrExtracted,
		"state = ?, failure_reason = ?, text_bytes = 0", string(knowledge.StateFailed), reason)
	if err != nil || !ok {
		if err != nil {
			err = fmt.Errorf("documents store: mark failed: %w", err)
		}
		return false, err
	}
	if err := deleteText(ctx, q, hash); err != nil {
		return false, fmt.Errorf("documents store: mark failed: %w", err)
	}
	return true, nil
}

// States from which the conditional writes move a document on: extraction
// records its result only while extracting; a failure is recorded while
// extracting or extracted; indexing records its end only while extracted
// (ADR 0008 §8, ADR 0010 §5).
var (
	fromExtracting            = []knowledge.State{knowledge.StateExtracting}
	fromExtractingOrExtracted = []knowledge.State{knowledge.StateExtracting, knowledge.StateExtracted}
	fromExtracted             = []knowledge.State{knowledge.StateExtracted}
)

// markCurrent applies set, a SET list of this file with its args, to
// document id, only while it is live, holds hash, is in one of states and
// has jobID as its current job (ADR 0008 §8, ADR 0010 §5). It reports
// whether it matched. It refuses an empty states, which no row could match.
func markCurrent(ctx context.Context, q platformsqlite.Querier, id, jobID int64, hash string,
	states []knowledge.State, set string, args ...any,
) (bool, error) {
	if len(states) == 0 {
		return false, errors.New("no state to move from")
	}
	args = append(args, id, jobID, hash)
	for _, s := range states {
		args = append(args, string(s))
	}
	res, err := q.ExecContext(ctx, `UPDATE documents SET `+set+`
		WHERE id = ? AND job_id = ? AND hash = ? AND state IN (?`+strings.Repeat(", ?", len(states)-1)+`)
		  AND deleted_at IS NULL`, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// StillIndexing implements knowledge.Repository. It reads on the Write's
// transaction, so its answer holds for the writes that follow it there.
func (r *Documents) StillIndexing(ctx context.Context, id, jobID int64, hash string) (bool, error) {
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("documents store: still indexing: %w", err)
	}
	var ok bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM documents
		WHERE id = ? AND job_id = ? AND hash = ? AND state = ? AND deleted_at IS NULL)`,
		id, jobID, hash, string(knowledge.StateExtracted)).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("documents store: still indexing: %w", err)
	}
	return ok, nil
}

// MarkIndexed implements knowledge.Repository.
func (r *Documents) MarkIndexed(ctx context.Context, id, jobID int64, hash string, count int64) (bool, error) {
	if count < 0 {
		return false, fmt.Errorf("documents store: mark indexed: chunk count %d is negative", count)
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("documents store: mark indexed: %w", err)
	}
	ok, err := markCurrent(ctx, q, id, jobID, hash, fromExtracted, "state = ?, chunk_count = ?",
		string(knowledge.StateIndexed), count)
	if err != nil {
		return false, fmt.Errorf("documents store: mark indexed: %w", err)
	}
	return ok, nil
}

// InsertChunks implements knowledge.Repository. The chunks go in one
// multi-row INSERT; the schema's trigger indexes each row. The markers are
// checked here first, so a refusal names the chunk; the schema refuses
// them too.
func (r *Documents) InsertChunks(ctx context.Context, hash string, chunks []knowledge.Chunk) error {
	if len(chunks) > knowledge.ChunkBatch {
		return fmt.Errorf("documents store: insert chunks: %d chunks, at most %d per call", len(chunks),
			knowledge.ChunkBatch)
	}
	for _, c := range chunks {
		if strings.ContainsAny(c.Body, hitMarkers) || strings.ContainsAny(c.FoldedTitle, hitMarkers) {
			return fmt.Errorf("documents store: insert chunks: chunk %d holds a snippet marker", c.Seq)
		}
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("documents store: insert chunks: %w", err)
	}
	if len(chunks) == 0 {
		return nil
	}
	const cols = 11
	args := make([]any, 0, cols*len(chunks))
	for _, c := range chunks {
		args = append(args, hash, c.Seq, c.Page, c.FirstSection, c.LastSection, c.Section,
			nullString(c.SectionTitle), c.Start, c.End, c.FoldedTitle, c.Body)
	}
	const row = "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	query := `INSERT INTO document_chunks
		(hash, seq, page, first_section, last_section, section, section_title, start_byte, end_byte, title, body)
		VALUES ` + row + strings.Repeat(", "+row, len(chunks)-1)
	if _, err := q.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("documents store: insert chunks: %w", err)
	}
	return nil
}

// DeleteChunks implements knowledge.Repository. The schema's trigger
// removes each chunk's index rows.
func (r *Documents) DeleteChunks(ctx context.Context, hash string) error {
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("documents store: delete chunks: %w", err)
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM document_chunks WHERE hash = ?", hash); err != nil {
		return fmt.Errorf("documents store: delete chunks: %w", err)
	}
	return nil
}

// deleteText deletes the pages and the chunks of hash.
func deleteText(ctx context.Context, q platformsqlite.Querier, hash string) error {
	if _, err := q.ExecContext(ctx, "DELETE FROM document_pages WHERE hash = ?", hash); err != nil {
		return fmt.Errorf("delete pages: %w", err)
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM document_chunks WHERE hash = ?", hash); err != nil {
		return fmt.Errorf("delete chunks: %w", err)
	}
	return nil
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
// when pages is empty. A page with no title or no headings stores NULL.
func insertPages(ctx context.Context, q platformsqlite.Querier, hash string, pages []knowledge.Page) error {
	if len(pages) == 0 {
		return nil
	}
	args := make([]any, 0, 5*len(pages))
	for _, p := range pages {
		headings, err := encodeHeadings(p.Headings)
		if err != nil {
			return fmt.Errorf("page %d: %w", p.Number, err)
		}
		args = append(args, hash, p.Number, nullString(p.Title), p.Text, headings)
	}
	query := "INSERT INTO document_pages (hash, page, title, text, headings) VALUES (?, ?, ?, ?, ?)" +
		strings.Repeat(", (?, ?, ?, ?, ?)", len(pages)-1)
	_, err := q.ExecContext(ctx, query, args...)
	return err
}

// storedHeading is one heading in the JSON of document_pages.headings
// (ADR 0010 §1).
type storedHeading struct {
	Offset int    `json:"offset"`
	Level  int    `json:"level"`
	Title  string `json:"title"`
}

// encodeHeadings binds hs as their JSON array, or NULL when there are none.
func encodeHeadings(hs []knowledge.Heading) (any, error) {
	if len(hs) == 0 {
		return nil, nil
	}
	out := make([]storedHeading, len(hs))
	for i, h := range hs {
		out[i] = storedHeading(h)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encode headings: %w", err)
	}
	return string(b), nil
}

// decodeHeadings reads the JSON of document_pages.headings; NULL gives nil.
func decodeHeadings(raw sql.NullString) ([]knowledge.Heading, error) {
	if !raw.Valid {
		return nil, nil
	}
	var stored []storedHeading
	if err := json.Unmarshal([]byte(raw.String), &stored); err != nil {
		return nil, fmt.Errorf("decode headings: %w", err)
	}
	if len(stored) == 0 {
		return nil, nil
	}
	out := make([]knowledge.Heading, len(stored))
	for i, h := range stored {
		out[i] = knowledge.Heading(h)
	}
	return out, nil
}

// Pages implements knowledge.Repository.
func (r *Documents) Pages(ctx context.Context, hash string) ([]knowledge.Page, error) {
	rows, err := r.db.Querier(ctx).QueryContext(ctx,
		"SELECT page, title, text, headings FROM document_pages WHERE hash = ? ORDER BY page", hash)
	if err != nil {
		return nil, fmt.Errorf("documents store: pages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []knowledge.Page{}
	for rows.Next() {
		var (
			p        knowledge.Page
			title    sql.NullString
			headings sql.NullString
		)
		if err := rows.Scan(&p.Number, &title, &p.Text, &headings); err != nil {
			return nil, fmt.Errorf("documents store: pages: %w", err)
		}
		p.Title = title.String
		if p.Headings, err = decodeHeadings(headings); err != nil {
			return nil, fmt.Errorf("documents store: pages: page %d: %w", p.Number, err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("documents store: pages: %w", err)
	}
	return out, nil
}

// MarkDeleted implements knowledge.Repository. It sets the chunk count to
// 0 in the same UPDATE: the caller's Write deletes the chunks with the
// pages (ADR 0010 §5 and §6).
func (r *Documents) MarkDeleted(ctx context.Context, id int64, at time.Time, by string) error {
	if at.IsZero() {
		return errors.New("documents store: mark deleted: at must be set")
	}
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("documents store: mark deleted: %w", err)
	}
	res, err := q.ExecContext(ctx,
		"UPDATE documents SET deleted_at = ?, deleted_by = ?, chunk_count = 0 WHERE id = ? AND deleted_at IS NULL",
		at, by, id)
	if err != nil {
		return fmt.Errorf("documents store: mark deleted: %w", err)
	}
	return liveRowChanged(res, "mark deleted")
}

// DeletePages implements knowledge.Repository. It deletes the chunks of
// hash too, and the schema's trigger their index rows (ADR 0010 §6).
func (r *Documents) DeletePages(ctx context.Context, hash string) error {
	q, err := r.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("documents store: delete pages: %w", err)
	}
	if err := deleteText(ctx, q, hash); err != nil {
		return fmt.Errorf("documents store: delete pages: %w", err)
	}
	return nil
}

// NeedsExtractJob implements knowledge.Repository.
func (r *Documents) NeedsExtractJob(ctx context.Context) ([]knowledge.Document, error) {
	rows, err := r.db.Querier(ctx).QueryContext(ctx, "SELECT "+docColumns+
		" FROM documents WHERE state IN (?, ?) AND deleted_at IS NULL ORDER BY id",
		string(knowledge.StateExtracting), string(knowledge.StateExtracted))
	if err != nil {
		return nil, fmt.Errorf("documents store: needs extract job: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []knowledge.Document{}
	for rows.Next() {
		d, err := scanDoc(rows)
		if err != nil {
			return nil, fmt.Errorf("documents store: needs extract job: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("documents store: needs extract job: %w", err)
	}
	return out, nil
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
	err := s.Scan(&d.ID, &d.Name, &typ, &d.SizeBytes, &d.Hash, &state, &reason, &d.TextBytes, &d.ChunkCount, &jobID,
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
