// Package sqlite stores the clients, codes, connections and tokens of
// internal/oauth in SQLite, on the oauth_clients, oauth_codes,
// oauth_connections and oauth_tokens tables of migration 0005 (ADR 0011
// §3).
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	platformsqlite "github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
)

var _ oauth.Repository = (*Store)(nil)

// maxRedirectURIBytes is the bound on each registered redirect URI (ADR
// 0011 §3). The schema checks the count of URIs but cannot read the
// elements of the JSON array, so the adapter checks each one.
const maxRedirectURIBytes = 2048

// The columns each scan helper reads, in its order.
const (
	clientColumns = `id, client_id, secret_hash, auth_method, name, redirect_uris, created_at, completed_at`
	codeColumns   = `code_hash, client_row_id, redirect_uri, code_challenge, resource, scope, email, hosted_domain,
	created_at, expires_at, used_at`
	connectionColumns = `id, client_row_id, code_hash, redirect_uri, email, hosted_domain, resource, scope,
	created_at, expires_at, revoked_at, last_used_at`
	tokenColumns = `token_hash, connection_id, kind, created_at, expires_at, rotated_at` //nolint:gosec // G101: column names, not a credential
)

// Store implements oauth.Repository. Writes use the write transaction of
// the caller's Write (ADR 0005 §2); reads run in the caller's Write if ctx
// carries one, else on the reader pool.
type Store struct {
	db *platformsqlite.DB
}

// NewStore returns an OAuth repository on db.
func NewStore(db *platformsqlite.DB) *Store {
	return &Store{db: db}
}

// InsertClient implements oauth.Repository. The count, the eviction and
// the insert run in the caller's Write, so concurrent registrations never
// push the incomplete clients past maxIncomplete (ADR 0011 §9). The schema
// refuses a malformed client_id, one already used, an unknown AuthMethod,
// a secret hash that does not match the method, a name over 100
// characters and a redirect URI list that is not 1 to 10 URIs.
func (s *Store) InsertClient(ctx context.Context, c oauth.Client, maxIncomplete int) (bool, error) {
	if maxIncomplete < 1 {
		return false, errors.New("oauth store: insert client: maxIncomplete must be at least 1")
	}
	if c.CreatedAt.IsZero() {
		return false, errors.New("oauth store: insert client: CreatedAt must be set")
	}
	if c.CompletedAt != nil {
		return false, errors.New("oauth store: insert client: a new client must not be completed")
	}
	for _, u := range c.RedirectURIs {
		if len(u) > maxRedirectURIBytes {
			return false, errors.New("oauth store: insert client: a redirect URI is longer than 2048 bytes")
		}
	}
	uris, err := json.Marshal(c.RedirectURIs)
	if err != nil {
		return false, fmt.Errorf("oauth store: insert client: %w", err)
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("oauth store: insert client: %w", err)
	}

	var incomplete int
	err = q.QueryRowContext(ctx, "SELECT count(*) FROM oauth_clients WHERE completed_at IS NULL").Scan(&incomplete)
	if err != nil {
		return false, fmt.Errorf("oauth store: insert client: %w", err)
	}
	evicted := false
	if excess := incomplete - maxIncomplete + 1; excess > 0 {
		// The oldest incomplete clients go, with their codes and
		// connections by cascade; (created_at, id) breaks ties.
		_, err := q.ExecContext(ctx, `DELETE FROM oauth_clients WHERE id IN (
			SELECT id FROM oauth_clients WHERE completed_at IS NULL ORDER BY created_at, id LIMIT ?)`, excess)
		if err != nil {
			return false, fmt.Errorf("oauth store: insert client: evict: %w", err)
		}
		evicted = true
	}

	_, err = q.ExecContext(ctx, `INSERT INTO oauth_clients
		(client_id, secret_hash, auth_method, name, redirect_uris, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		c.ClientID, nullBytes(c.SecretHash), string(c.AuthMethod), c.Name, string(uris), c.CreatedAt)
	if err != nil {
		return false, fmt.Errorf("oauth store: insert client: %w", err)
	}
	return evicted, nil
}

// ClientByID implements oauth.Repository.
func (s *Store) ClientByID(ctx context.Context, clientID string) (oauth.Client, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+clientColumns+" FROM oauth_clients WHERE client_id = ?", clientID)
	return found(scanClient(row))("client by id")
}

// ClientByRowID implements oauth.Repository.
func (s *Store) ClientByRowID(ctx context.Context, id int64) (oauth.Client, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx, "SELECT "+clientColumns+" FROM oauth_clients WHERE id = ?", id)
	return found(scanClient(row))("client by row id")
}

// InsertCode implements oauth.Repository. The schema refuses a hash that
// is not 32 bytes or is already used, an unknown client, a malformed
// challenge, a scope other than docs:read and an ExpiresAt not after
// CreatedAt.
func (s *Store) InsertCode(ctx context.Context, c oauth.Code) error {
	if c.CreatedAt.IsZero() || c.ExpiresAt.IsZero() {
		return errors.New("oauth store: insert code: CreatedAt and ExpiresAt must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("oauth store: insert code: %w", err)
	}
	_, err = q.ExecContext(ctx, "INSERT INTO oauth_codes ("+codeColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.Hash, c.ClientRowID, c.RedirectURI, c.Challenge, c.Resource, c.Scope, c.Email, nullString(c.HostedDomain),
		c.CreatedAt, c.ExpiresAt, nullTime(c.UsedAt))
	if err != nil {
		return fmt.Errorf("oauth store: insert code: %w", err)
	}
	return nil
}

// CodeByHash implements oauth.Repository.
func (s *Store) CodeByHash(ctx context.Context, hash []byte) (oauth.Code, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx, "SELECT "+codeColumns+" FROM oauth_codes WHERE code_hash = ?", hash)
	return found(scanCode(row))("code by hash")
}

// UseCode implements oauth.Repository with the conditional UPDATE of ADR
// 0011 §11, so of two exchanges of one code exactly one sees true.
func (s *Store) UseCode(ctx context.Context, hash []byte, at time.Time) (bool, error) {
	return s.changedOne(ctx, "use code", at,
		"UPDATE oauth_codes SET used_at = ? WHERE code_hash = ? AND used_at IS NULL", at, hash)
}

// CreateConnection implements oauth.Repository. The schema refuses an
// unknown client, a code hash that is not 32 bytes or already has a
// connection, a scope other than docs:read and an ExpiresAt not after
// CreatedAt.
func (s *Store) CreateConnection(ctx context.Context, c oauth.Connection) (int64, error) {
	if c.CreatedAt.IsZero() || c.ExpiresAt.IsZero() {
		return 0, errors.New("oauth store: create connection: CreatedAt and ExpiresAt must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("oauth store: create connection: %w", err)
	}
	res, err := q.ExecContext(ctx, `INSERT INTO oauth_connections
		(client_row_id, code_hash, redirect_uri, email, hosted_domain, resource, scope,
		 created_at, expires_at, revoked_at, last_used_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ClientRowID, c.CodeHash, c.RedirectURI, c.Email, nullString(c.HostedDomain), c.Resource, c.Scope,
		c.CreatedAt, c.ExpiresAt, nullTime(c.RevokedAt), nullTime(c.LastUsedAt))
	if err != nil {
		return 0, fmt.Errorf("oauth store: create connection: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("oauth store: create connection: %w", err)
	}
	return id, nil
}

// ConnectionByCode implements oauth.Repository.
func (s *Store) ConnectionByCode(ctx context.Context, hash []byte) (oauth.Connection, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+connectionColumns+" FROM oauth_connections WHERE code_hash = ?", hash)
	return found(scanConnection(row))("connection by code")
}

// ConnectionByID implements oauth.Repository.
func (s *Store) ConnectionByID(ctx context.Context, id int64) (oauth.Connection, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx,
		"SELECT "+connectionColumns+" FROM oauth_connections WHERE id = ?", id)
	return found(scanConnection(row))("connection by id")
}

// RevokeConnection implements oauth.Repository: the store's half of
// "Revoking a connection" in ADR 0011 §3. Both statements run in the
// caller's Write, so a token is never left on a revoked connection.
func (s *Store) RevokeConnection(ctx context.Context, id int64, at time.Time) error {
	if at.IsZero() {
		return errors.New("oauth store: revoke connection: at must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("oauth store: revoke connection: %w", err)
	}
	_, err = q.ExecContext(ctx, "UPDATE oauth_connections SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", at, id)
	if err != nil {
		return fmt.Errorf("oauth store: revoke connection: %w", err)
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM oauth_tokens WHERE connection_id = ?", id); err != nil {
		return fmt.Errorf("oauth store: revoke connection: delete tokens: %w", err)
	}
	return nil
}

// ListConnections implements oauth.Repository. For one person it reads
// through oauth_connections_email (ADR 0011 §3). The redirect URI is read
// only to derive RedirectHost and Loopback; it is not returned.
func (s *Store) ListConnections(ctx context.Context, email string, now time.Time) ([]oauth.ConnectionView, error) {
	if now.IsZero() {
		return nil, errors.New("oauth store: list connections: now must be set")
	}
	query := `SELECT c.id, cl.name, c.redirect_uri, c.email, c.created_at, c.expires_at, c.last_used_at
		FROM oauth_connections c JOIN oauth_clients cl ON cl.id = c.client_row_id
		WHERE c.revoked_at IS NULL AND c.expires_at > ?`
	args := []any{now}
	if email != "" {
		query += " AND c.email = ?"
		args = append(args, email)
	}
	query += " ORDER BY c.created_at DESC, c.id DESC"
	rows, err := s.db.Querier(ctx).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("oauth store: list connections: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var views []oauth.ConnectionView
	for rows.Next() {
		var (
			v                oauth.ConnectionView
			redirect         string
			created, expires int64
			lastUsed         sql.NullInt64
		)
		if err := rows.Scan(&v.ID, &v.App, &redirect, &v.Email, &created, &expires, &lastUsed); err != nil {
			return nil, fmt.Errorf("oauth store: list connections: %w", err)
		}
		v.RedirectHost, v.Loopback = oauth.RedirectDisplay(redirect)
		v.CreatedAt = fromMilli(created)
		v.ExpiresAt = fromMilli(expires)
		v.LastUsedAt = fromNullMilli(lastUsed)
		views = append(views, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("oauth store: list connections: %w", err)
	}
	return views, nil
}

// SetConnectionLastUsed implements oauth.Repository with the guarded
// UPDATE of store.LastUsed, which keeps the once-a-minute bound across
// restarts (ADR 0014 decision 5, as ADR 0012 §7 stamps webhook tokens).
func (s *Store) SetConnectionLastUsed(ctx context.Context, id int64, at, notAfter time.Time) error {
	if at.IsZero() || notAfter.IsZero() {
		return errors.New("oauth store: set connection last used: at and notAfter must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("oauth store: set connection last used: %w", err)
	}
	_, err = q.ExecContext(ctx, `UPDATE oauth_connections SET last_used_at = ?
		WHERE id = ? AND revoked_at IS NULL AND (last_used_at IS NULL OR last_used_at <= ?)`,
		at, id, notAfter)
	if err != nil {
		return fmt.Errorf("oauth store: set connection last used: %w", err)
	}
	return nil
}

// InsertToken implements oauth.Repository. The schema refuses a hash that
// is not 32 bytes or is already used, an unknown connection, an unknown
// kind, a rotated access token and an ExpiresAt not after CreatedAt.
func (s *Store) InsertToken(ctx context.Context, t oauth.Token) error {
	if t.CreatedAt.IsZero() || t.ExpiresAt.IsZero() {
		return errors.New("oauth store: insert token: CreatedAt and ExpiresAt must be set")
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("oauth store: insert token: %w", err)
	}
	_, err = q.ExecContext(ctx, "INSERT INTO oauth_tokens ("+tokenColumns+") VALUES (?, ?, ?, ?, ?, ?)",
		t.Hash, t.ConnectionID, string(t.Kind), t.CreatedAt, t.ExpiresAt, nullTime(t.RotatedAt))
	if err != nil {
		return fmt.Errorf("oauth store: insert token: %w", err)
	}
	return nil
}

// TokenByHash implements oauth.Repository.
func (s *Store) TokenByHash(ctx context.Context, hash []byte) (oauth.Token, bool, error) {
	row := s.db.Querier(ctx).QueryRowContext(ctx, "SELECT "+tokenColumns+" FROM oauth_tokens WHERE token_hash = ?", hash)
	return found(scanToken(row))("token by hash")
}

// RotateRefresh implements oauth.Repository with the conditional UPDATE of
// ADR 0011 §12.
func (s *Store) RotateRefresh(ctx context.Context, hash []byte, at time.Time) (bool, error) {
	return s.changedOne(ctx, "rotate refresh", at,
		"UPDATE oauth_tokens SET rotated_at = ? WHERE token_hash = ? AND kind = 'refresh' AND rotated_at IS NULL",
		at, hash)
}

// DeleteAccessTokens implements oauth.Repository.
func (s *Store) DeleteAccessTokens(ctx context.Context, connectionID int64) error {
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return fmt.Errorf("oauth store: delete access tokens: %w", err)
	}
	_, err = q.ExecContext(ctx, "DELETE FROM oauth_tokens WHERE connection_id = ? AND kind = 'access'", connectionID)
	if err != nil {
		return fmt.Errorf("oauth store: delete access tokens: %w", err)
	}
	return nil
}

// MarkCompleted implements oauth.Repository.
func (s *Store) MarkCompleted(ctx context.Context, clientRowID int64, at time.Time) error {
	_, err := s.changedOne(ctx, "mark completed", at,
		"UPDATE oauth_clients SET completed_at = ? WHERE id = ? AND completed_at IS NULL", at, clientRowID)
	return err
}

// DeleteStaleClients implements oauth.Repository. It reads the clients to
// delete through oauth_clients_incomplete.
func (s *Store) DeleteStaleClients(ctx context.Context, before time.Time) (int, error) {
	return s.deleteBefore(ctx, "delete stale clients", before,
		"DELETE FROM oauth_clients WHERE completed_at IS NULL AND created_at < ?")
}

// DeleteExpiredCodes implements oauth.Repository. It reads the codes to
// delete through oauth_codes_expiry.
func (s *Store) DeleteExpiredCodes(ctx context.Context, before time.Time) (int, error) {
	return s.deleteBefore(ctx, "delete expired codes", before, "DELETE FROM oauth_codes WHERE expires_at < ?")
}

// changedOne runs a conditional UPDATE of one row in the caller's Write
// and reports whether it changed the row. at is the time it writes, which
// must be set.
func (s *Store) changedOne(ctx context.Context, op string, at time.Time, query string, args ...any) (bool, error) {
	if at.IsZero() {
		return false, fmt.Errorf("oauth store: %s: at must be set", op)
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return false, fmt.Errorf("oauth store: %s: %w", op, err)
	}
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("oauth store: %s: %w", op, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("oauth store: %s: %w", op, err)
	}
	return n == 1, nil
}

// deleteBefore runs a DELETE bound to before in the caller's Write and
// returns how many rows it deleted. before must be set.
func (s *Store) deleteBefore(ctx context.Context, op string, before time.Time, query string) (int, error) {
	if before.IsZero() {
		return 0, fmt.Errorf("oauth store: %s: before must be set", op)
	}
	q, err := s.db.WriteTx(ctx)
	if err != nil {
		return 0, fmt.Errorf("oauth store: %s: %w", op, err)
	}
	res, err := q.ExecContext(ctx, query, before)
	if err != nil {
		return 0, fmt.Errorf("oauth store: %s: %w", op, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("oauth store: %s: %w", op, err)
	}
	return int(n), nil
}

// found turns the result of a one-row scan into the (value, ok, error) of
// a Repository read: sql.ErrNoRows is false with no error, and any other
// error is wrapped with op.
func found[T any](v T, err error) func(op string) (T, bool, error) {
	return func(op string) (T, bool, error) {
		var zero T
		if errors.Is(err, sql.ErrNoRows) {
			return zero, false, nil
		}
		if err != nil {
			return zero, false, fmt.Errorf("oauth store: %s: %w", op, err)
		}
		return v, true, nil
	}
}

// scanner is a *sql.Row or *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// scanClient reads one row of clientColumns.
func scanClient(s scanner) (oauth.Client, error) {
	var (
		c         oauth.Client
		method    string
		uris      string
		created   int64
		completed sql.NullInt64
	)
	if err := s.Scan(&c.RowID, &c.ClientID, &c.SecretHash, &method, &c.Name, &uris, &created, &completed); err != nil {
		return oauth.Client{}, err
	}
	if err := json.Unmarshal([]byte(uris), &c.RedirectURIs); err != nil {
		return oauth.Client{}, fmt.Errorf("redirect_uris: %w", err)
	}
	c.AuthMethod = oauth.AuthMethod(method)
	c.CreatedAt = fromMilli(created)
	c.CompletedAt = fromNullMilli(completed)
	return c, nil
}

// scanCode reads one row of codeColumns.
func scanCode(s scanner) (oauth.Code, error) {
	var (
		c                oauth.Code
		hd               sql.NullString
		created, expires int64
		used             sql.NullInt64
	)
	err := s.Scan(&c.Hash, &c.ClientRowID, &c.RedirectURI, &c.Challenge, &c.Resource, &c.Scope, &c.Email, &hd,
		&created, &expires, &used)
	if err != nil {
		return oauth.Code{}, err
	}
	c.HostedDomain = hd.String
	c.CreatedAt = fromMilli(created)
	c.ExpiresAt = fromMilli(expires)
	c.UsedAt = fromNullMilli(used)
	return c, nil
}

// scanConnection reads one row of connectionColumns.
func scanConnection(s scanner) (oauth.Connection, error) {
	var (
		c                 oauth.Connection
		hd                sql.NullString
		created, expires  int64
		revoked, lastUsed sql.NullInt64
	)
	err := s.Scan(&c.ID, &c.ClientRowID, &c.CodeHash, &c.RedirectURI, &c.Email, &hd, &c.Resource, &c.Scope,
		&created, &expires, &revoked, &lastUsed)
	if err != nil {
		return oauth.Connection{}, err
	}
	c.HostedDomain = hd.String
	c.CreatedAt = fromMilli(created)
	c.ExpiresAt = fromMilli(expires)
	c.RevokedAt = fromNullMilli(revoked)
	c.LastUsedAt = fromNullMilli(lastUsed)
	return c, nil
}

// scanToken reads one row of tokenColumns.
func scanToken(s scanner) (oauth.Token, error) {
	var (
		t                oauth.Token
		kind             string
		created, expires int64
		rotated          sql.NullInt64
	)
	if err := s.Scan(&t.Hash, &t.ConnectionID, &kind, &created, &expires, &rotated); err != nil {
		return oauth.Token{}, err
	}
	t.Kind = oauth.TokenKind(kind)
	t.CreatedAt = fromMilli(created)
	t.ExpiresAt = fromMilli(expires)
	t.RotatedAt = fromNullMilli(rotated)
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

// nullTime binds *t, or NULL when t is nil.
func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// nullString binds v, or NULL when v is "".
func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// nullBytes binds b, or NULL when b is empty.
func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}
