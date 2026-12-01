// Package sqlite stores the webhook tokens of internal/monitoring in
// SQLite, on the webhook_tokens table of migration 0007 (ADR 0012 §5).
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

var _ monitoring.Repository = (*Store)(nil)

// tokenColumns are the columns scanToken reads, in its order.
const tokenColumns = `id, source, token_hash, last4, created_at, created_by, replaced_at, last_used_at` //nolint:gosec // G101: column names, not a credential

// Store implements monitoring.Repository. Writes use the write transaction
// of the caller's Write (ADR 0005 §2); reads run in the caller's Write if
// ctx carries one, else on the reader pool.
type Store struct {
	db *platformsqlite.DB
}

// NewStore returns a webhook token repository on db.
func NewStore(db *platformsqlite.DB) *Store {
	return &Store{db: db}
}

// Current implements monitoring.Repository through the partial unique
// index webhook_tokens_current.
func (s *Store) Current(ctx context.Context, src monitoring.Source) (monitoring.Token, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+tokenColumns+" FROM webhook_tokens WHERE source = ? AND replaced_at IS NULL", string(src))
	t, err := scanToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return monitoring.Token{}, false, nil
	}
	if err != nil {
		return monitoring.Token{}, false, fmt.Errorf("monitoring store: current %s token: %w", src, err)
	}
	return t, true, nil
}

// Replace implements monitoring.Repository: both statements run in the
// caller's Write, so a source never has two current rows, nor none
// between them (ADR 0012 §5). The schema refuses an unknown source, a hash
// that is not 32 bytes or already used, a malformed last4 and a created_by
// outside 3 to 254 characters.
func (s *Store) Replace(ctx context.Context, t monitoring.Token) (int64, error) {
	if t.CreatedAt.IsZero() {
		return 0, errors.New("monitoring store: replace token: CreatedAt must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("monitoring store: replace token: %w", err)
	}
	_, err = q.ExecContext(ctx,
		"UPDATE webhook_tokens SET replaced_at = ? WHERE source = ? AND replaced_at IS NULL",
		t.CreatedAt, string(t.Source))
	if err != nil {
		return 0, fmt.Errorf("monitoring store: replace token: %w", err)
	}
	res, err := q.ExecContext(ctx, `INSERT INTO webhook_tokens
		(source, token_hash, last4, created_at, created_by)
		VALUES (?, ?, ?, ?, ?)`,
		string(t.Source), t.Hash, t.Last4, t.CreatedAt, t.CreatedBy)
	if err != nil {
		return 0, fmt.Errorf("monitoring store: replace token: insert: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("monitoring store: replace token: %w", err)
	}
	return id, nil
}

// MarkUsed implements monitoring.Repository with the guarded UPDATE of
// store.LastUsed, which also keeps the once-a-minute bound across
// restarts (ADR 0012 §7).
func (s *Store) MarkUsed(ctx context.Context, id int64, at, notAfter time.Time) error {
	if at.IsZero() {
		return errors.New("monitoring store: mark token used: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("monitoring store: mark token used: %w", err)
	}
	_, err = q.ExecContext(ctx, `UPDATE webhook_tokens SET last_used_at = ?
		WHERE id = ? AND replaced_at IS NULL AND (last_used_at IS NULL OR last_used_at <= ?)`,
		at, id, notAfter)
	if err != nil {
		return fmt.Errorf("monitoring store: mark token used: %w", err)
	}
	return nil
}

// scanner is a *sql.Row or *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// scanToken reads one row of tokenColumns.
func scanToken(s scanner) (monitoring.Token, error) {
	var (
		t                  monitoring.Token
		src                string
		created            int64
		replaced, lastUsed sql.NullInt64
	)
	if err := s.Scan(&t.ID, &src, &t.Hash, &t.Last4, &created, &t.CreatedBy, &replaced, &lastUsed); err != nil {
		return monitoring.Token{}, err
	}
	t.Source = monitoring.Source(src)
	t.CreatedAt = fromMilli(created)
	t.ReplacedAt = fromNullMilli(replaced)
	t.LastUsedAt = fromNullMilli(lastUsed)
	return t, nil
}

// fromMilli converts a stored time (ADR 0005 §1).
func fromMilli(v int64) time.Time {
	return time.UnixMilli(v).UTC()
}

// fromNullMilli converts a stored time that may be NULL.
func fromNullMilli(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMilli(v.Int64)
	return &t
}
