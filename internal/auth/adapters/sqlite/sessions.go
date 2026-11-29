// Package sqlite stores the web sessions of internal/auth in SQLite, on the
// sessions table of migration 0002 (ADR 0002 §5, ADR 0007 §4).
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

var _ auth.SessionStore = (*SessionStore)(nil)

// SessionStore implements auth.SessionStore. Writes use the write
// transaction of the caller's Write (ADR 0005 §2); SessionByHash reads in
// the caller's Write if ctx carries one, else from the reader pool.
type SessionStore struct {
	db *platformsqlite.DB
}

// NewSessionStore returns a session store on db.
func NewSessionStore(db *platformsqlite.DB) *SessionStore {
	return &SessionStore{db: db}
}

// CreateSession implements auth.SessionStore. The schema refuses an
// IDHash that is not 32 bytes, an id already used, and an ExpiresAt not
// after CreatedAt.
func (s *SessionStore) CreateSession(ctx context.Context, sess auth.Session) error {
	if sess.CreatedAt.IsZero() || sess.ExpiresAt.IsZero() {
		return errors.New("sessions store: create: CreatedAt and ExpiresAt must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("sessions store: create: %w", err)
	}
	_, err = q.ExecContext(ctx, `INSERT INTO sessions
		(id_hash, email, name, hosted_domain, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		sess.IDHash, sess.Email, sess.Name, nullString(sess.HostedDomain), sess.CreatedAt, sess.ExpiresAt)
	if err != nil {
		return fmt.Errorf("sessions store: create: %w", err)
	}
	return nil
}

// SessionByHash implements auth.SessionStore. A session is valid while now
// is before its ExpiresAt.
func (s *SessionStore) SessionByHash(ctx context.Context, idHash []byte, now time.Time) (auth.Session, error) {
	if now.IsZero() {
		return auth.Session{}, errors.New("sessions store: get: now must be set")
	}
	var (
		sess             auth.Session
		hd               sql.NullString
		created, expires int64
	)
	err := s.db.Querier(ctx).QueryRowContext(ctx, `SELECT id_hash, email, name, hosted_domain, created_at, expires_at
		FROM sessions WHERE id_hash = ? AND expires_at > ?`, idHash, now).
		Scan(&sess.IDHash, &sess.Email, &sess.Name, &hd, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return auth.Session{}, auth.ErrSessionNotFound
	}
	if err != nil {
		return auth.Session{}, fmt.Errorf("sessions store: get: %w", err)
	}
	sess.HostedDomain = hd.String
	sess.CreatedAt = time.UnixMilli(created).UTC()
	sess.ExpiresAt = time.UnixMilli(expires).UTC()
	return sess, nil
}

// DeleteSession implements auth.SessionStore.
func (s *SessionStore) DeleteSession(ctx context.Context, idHash []byte) error {
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("sessions store: delete: %w", err)
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM sessions WHERE id_hash = ?", idHash); err != nil {
		return fmt.Errorf("sessions store: delete: %w", err)
	}
	return nil
}

// nullString binds v, or NULL when v is "".
func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}
