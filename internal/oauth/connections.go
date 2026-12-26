package oauth

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// Timings of the last-used stamp of a connection (ADR 0014 decision 5).
const (
	// touchEvery is the throttle period of last_used_at per connection.
	touchEvery = time.Minute
	// touchTimeout bounds the stamp's own Write (store.LastUsed).
	touchTimeout = 2 * time.Second
)

// ConnectionView is one live connection as Settings lists it (ADR 0014
// decision 9).
type ConnectionView struct {
	ID int64
	// App is the client's registered name, "" when it gave none. It is
	// shown as text only (ADR 0014 decision 11).
	App string
	// RedirectHost and Loopback are RedirectDisplay of the connection's
	// redirect URI: its host[:port] in lower case and whether the host is
	// this computer.
	RedirectHost string
	Loopback     bool
	// Email is the person the connection acts for.
	Email     string
	CreatedAt time.Time
	ExpiresAt time.Time
	// LastUsedAt is the last request /mcp served with one of its tokens,
	// at most a minute stale; nil when never used.
	LastUsedAt *time.Time
}

// CheckAccessToken checks token, an access token sent to /mcp, by ADR 0011
// §15 (clarifying ADR 0002 §12, ADR 0014 decision 4): its kind is access;
// it is unexpired; its connection is neither revoked nor expired; the
// connection's resource is PUBLIC_URL + "/mcp"; and the allowlist admits
// the person with the hd of the sign-in (ADR 0007 §1), which also gives
// the role. It returns the person and the connection's id, for
// TouchConnection.
//
// Any refusal is ErrRefused, which never says which check failed; a value
// that is not 43 base64url characters is refused without a store read. A
// store failure returns a wrapped error that is not ErrRefused. The token
// never enters an error or a log line (ADR 0011 §17).
func (s *Service) CheckAccessToken(ctx context.Context, token string) (auth.Principal, int64, error) {
	if !auth.ValidToken(token) {
		return auth.Principal{}, 0, ErrRefused
	}
	now := s.clock.Now()
	tok, found, err := s.repo.TokenByHash(ctx, auth.HashToken(token))
	if err != nil {
		return auth.Principal{}, 0, fmt.Errorf("oauth: check access token: %w", err)
	}
	if !found || tok.Kind != KindAccess || !now.Before(tok.ExpiresAt) {
		return auth.Principal{}, 0, ErrRefused
	}
	conn, found, err := s.repo.ConnectionByID(ctx, tok.ConnectionID)
	if err != nil {
		return auth.Principal{}, 0, fmt.Errorf("oauth: check access token: %w", err)
	}
	if !found || conn.RevokedAt != nil || !now.Before(conn.ExpiresAt) || conn.Resource != s.Resource() {
		return auth.Principal{}, 0, ErrRefused
	}
	role, err := s.allowlist.Check(conn.Email, conn.HostedDomain)
	if err != nil {
		return auth.Principal{}, 0, ErrRefused
	}
	return auth.Principal{Email: conn.Email, HostedDomain: conn.HostedDomain, Role: role}, conn.ID, nil
}

// Connections returns the live connections p may see, newest first (ADR
// 0014 decision 9): for an admin everyone's, for anyone else their own.
// Live means neither revoked nor expired (ADR 0014 decision 8). A
// non-admin without an email sees none.
func (s *Service) Connections(ctx context.Context, p auth.Principal) ([]ConnectionView, error) {
	email := p.Email
	if p.Role == auth.RoleAdmin {
		email = ""
	} else if email == "" {
		return nil, nil
	}
	views, err := s.repo.ListConnections(ctx, email, s.clock.Now())
	if err != nil {
		return nil, fmt.Errorf("oauth: list connections: %w", err)
	}
	return views, nil
}

// RevokeOwned revokes connection id for p, from Settings (ADR 0014
// decision 9, applying ADR 0011 §3). A member may revoke their own
// connections, an admin anyone's. The owner check and the revocation run
// in one Write; revokeConnection, which joins it, sets revoked_at, deletes
// the connection's tokens and drops its grace entries.
//
// It is idempotent: a connection p may revoke that is already revoked or
// has expired returns nil and changes nothing. An unknown id, and for a
// member another person's connection, is ErrNotFound, so a member learns
// nothing of other people's connections. A store failure returns a wrapped
// error and changes nothing.
func (s *Service) RevokeOwned(ctx context.Context, p auth.Principal, id int64) error {
	if id <= 0 {
		return ErrNotFound
	}
	now := s.clock.Now()
	var notFound bool
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		notFound = false
		conn, found, err := s.repo.ConnectionByID(ctx, id)
		if err != nil {
			return err
		}
		if !found || (p.Role != auth.RoleAdmin && (p.Email == "" || conn.Email != p.Email)) {
			notFound = true
			return nil
		}
		if conn.RevokedAt != nil || !now.Before(conn.ExpiresAt) {
			return nil
		}
		return s.revokeConnection(ctx, conn.ID, now)
	})
	if err != nil {
		return fmt.Errorf("oauth: revoke owned connection: %w", err)
	}
	if notFound {
		return ErrNotFound
	}
	return nil
}

// TouchConnection stamps the last request /mcp served for connection id,
// the id CheckAccessToken returned, at most once a minute per connection,
// keyed "oauthconn:<id>" (ADR 0014 decision 5). An id of 0 or less does
// nothing.
//
// Call it after the answer is flushed, outside any Write: inside one it
// logs and does nothing, since a nested stamp could roll back the caller's
// transaction. The stamp runs its own Write, bounded by 2 s and not
// cancelled with ctx; a failure is logged and ignored, as a missed stamp
// must not fail the request. A failure is tried again on the connection's
// next request, except store.ErrWriterBusy: the minute counts as stamped,
// so while one long write holds the writer, requests on the connection do
// not each wait up to 2 s for it. The stamp skips a revoked connection.
func (s *Service) TouchConnection(ctx context.Context, id int64) {
	if id <= 0 {
		return
	}
	if store.InWrite(ctx) {
		s.log.Error("oauth: connection last-use stamp skipped: called inside a write transaction",
			"connection_id", id)
		return
	}
	key := "oauthconn:" + strconv.FormatInt(id, 10)
	err := s.lastUsed.Touch(ctx, key, func(ctx context.Context, at time.Time) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), touchTimeout)
		defer cancel()
		err := s.tx.Write(ctx, func(ctx context.Context) error {
			return s.repo.SetConnectionLastUsed(ctx, id, at, at.Add(-touchEvery))
		})
		if errors.Is(err, store.ErrWriterBusy) {
			// Done for this minute: the connection is tried again a
			// minute later.
			s.log.Warn("oauth: connection last-use stamp skipped: writer busy", "connection_id", id, "err", err)
			return nil
		}
		return err
	})
	if err != nil {
		s.log.Warn("oauth: connection last-use stamp failed", "connection_id", id, "err", err)
	}
}
