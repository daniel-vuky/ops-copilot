// Package sqlite stores the API keys of internal/apikeys in SQLite, on the
// api_keys table of migration 0008 (ADR 0014 decision 8).
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

var _ apikeys.Repository = (*Store)(nil)

// keyColumns are the columns scanKey reads, in its order. The hash is
// never read back.
const keyColumns = `id, name, owner, hosted_domain, prefix, scope, created_at, expires_at, last_used_at`

// live is the SQL condition of a key live at the bound time (ADR 0014
// decision 8): not revoked and not expired.
const live = `revoked_at IS NULL AND expires_at > ?`

// Store implements apikeys.Repository. Writes use the write transaction of
// the caller's Write (ADR 0005 §2); reads run in the caller's Write if ctx
// carries one, else on the reader pool.
type Store struct {
	db *platformsqlite.DB
}

// NewStore returns an API key repository on db.
func NewStore(db *platformsqlite.DB) *Store {
	return &Store{db: db}
}

// CountLive implements apikeys.Repository through the index on owner.
func (s *Store) CountLive(ctx context.Context, owner string, now time.Time) (int, error) {
	var n int
	err := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT count(*) FROM api_keys WHERE owner = ? AND "+live, owner, now).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("apikeys store: count live keys: %w", err)
	}
	return n, nil
}

// Insert implements apikeys.Repository. The schema refuses a hash that is
// not 32 bytes or already stored, a malformed prefix, a name outside 1 to
// 100 characters, an owner or hosted domain out of bounds, another scope,
// and an expiry not after creation. An empty HostedDomain is stored as
// NULL.
func (s *Store) Insert(ctx context.Context, k apikeys.Key, hash []byte) (int64, error) {
	if k.CreatedAt.IsZero() || k.ExpiresAt.IsZero() {
		return 0, errors.New("apikeys store: insert key: CreatedAt and ExpiresAt must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("apikeys store: insert key: %w", err)
	}
	var hd sql.NullString
	if k.HostedDomain != "" {
		hd = sql.NullString{String: k.HostedDomain, Valid: true}
	}
	res, err := q.ExecContext(ctx, `INSERT INTO api_keys
		(key_hash, prefix, name, owner, hosted_domain, scope, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		hash, k.Prefix, k.Name, k.Owner, hd, k.Scope, k.CreatedAt, k.ExpiresAt)
	if err != nil {
		return 0, fmt.Errorf("apikeys store: insert key: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("apikeys store: insert key: %w", err)
	}
	return id, nil
}

// Get implements apikeys.Repository.
func (s *Store) Get(ctx context.Context, id int64) (apikeys.Key, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx, "SELECT "+keyColumns+" FROM api_keys WHERE id = ?", id)
	k, err := scanKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return apikeys.Key{}, false, nil
	}
	if err != nil {
		return apikeys.Key{}, false, fmt.Errorf("apikeys store: get key: %w", err)
	}
	return k, true, nil
}

// List implements apikeys.Repository: newest first, the id breaking ties.
func (s *Store) List(ctx context.Context, owner string, now time.Time) ([]apikeys.Key, error) {
	query := "SELECT " + keyColumns + " FROM api_keys WHERE " + live
	args := []any{now}
	if owner != "" {
		query += " AND owner = ?"
		args = append(args, owner)
	}
	query += " ORDER BY created_at DESC, id DESC"
	rows, err := s.db.Querier(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("apikeys store: list keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	keys := []apikeys.Key{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, fmt.Errorf("apikeys store: list keys: %w", err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("apikeys store: list keys: %w", err)
	}
	return keys, nil
}

// LiveByHash implements apikeys.Repository through the unique index on
// key_hash.
func (s *Store) LiveByHash(ctx context.Context, hash []byte, now time.Time) (apikeys.Key, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+keyColumns+" FROM api_keys WHERE key_hash = ? AND "+live, hash, now)
	k, err := scanKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return apikeys.Key{}, false, nil
	}
	if err != nil {
		return apikeys.Key{}, false, fmt.Errorf("apikeys store: find key: %w", err)
	}
	return k, true, nil
}

// Revoke implements apikeys.Repository: the guard leaves a revoked or
// expired key as it is, so a second revoke keeps the first time.
func (s *Store) Revoke(ctx context.Context, id int64, at time.Time) error {
	if at.IsZero() {
		return errors.New("apikeys store: revoke key: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("apikeys store: revoke key: %w", err)
	}
	if _, err := q.ExecContext(ctx, "UPDATE api_keys SET revoked_at = ? WHERE id = ? AND "+live, at, id, at); err != nil {
		return fmt.Errorf("apikeys store: revoke key: %w", err)
	}
	return nil
}

// MarkUsed implements apikeys.Repository with the guarded UPDATE of
// store.LastUsed, which also keeps the once-a-minute bound across
// restarts (ADR 0014 decision 5).
func (s *Store) MarkUsed(ctx context.Context, id int64, at, notAfter time.Time) error {
	if at.IsZero() {
		return errors.New("apikeys store: mark key used: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("apikeys store: mark key used: %w", err)
	}
	_, err = q.ExecContext(ctx, `UPDATE api_keys SET last_used_at = ?
		WHERE id = ? AND revoked_at IS NULL AND (last_used_at IS NULL OR last_used_at <= ?)`,
		at, id, notAfter)
	if err != nil {
		return fmt.Errorf("apikeys store: mark key used: %w", err)
	}
	return nil
}

// scanner is a *sql.Row or *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// scanKey reads one row of keyColumns.
func scanKey(s scanner) (apikeys.Key, error) {
	var (
		k                apikeys.Key
		hd               sql.NullString
		created, expires int64
		lastUsed         sql.NullInt64
	)
	if err := s.Scan(&k.ID, &k.Name, &k.Owner, &hd, &k.Prefix, &k.Scope, &created, &expires, &lastUsed); err != nil {
		return apikeys.Key{}, err
	}
	k.HostedDomain = hd.String
	k.CreatedAt = fromMilli(created)
	k.ExpiresAt = fromMilli(expires)
	if lastUsed.Valid {
		t := fromMilli(lastUsed.Int64)
		k.LastUsedAt = &t
	}
	return k, nil
}

// fromMilli converts a stored time (ADR 0005 §1).
func fromMilli(v int64) time.Time {
	return time.UnixMilli(v).UTC()
}
