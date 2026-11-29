package auth

import (
	"context"
	"errors"
	"time"
)

// ErrSessionNotFound reports that no session matches: the id is unknown,
// malformed or expired.
var ErrSessionNotFound = errors.New("auth: session not found")

// Session is a stored web session (ADR 0002 §5, ADR 0007 §4). Only the
// SHA-256 of the 43-character cookie value is kept; the raw id exists only
// in the person's cookie.
type Session struct {
	// IDHash is HashToken of the session cookie value: 32 bytes.
	IDHash []byte
	Email  string
	Name   string
	// HostedDomain is the hd claim at sign-in, empty for an account outside
	// Google Workspace.
	HostedDomain string
	CreatedAt    time.Time
	// ExpiresAt is 7 days after CreatedAt; a session is never extended.
	ExpiresAt time.Time
}

// SessionStore keeps web sessions. CreateSession and DeleteSession write and
// must run inside a store.Transactor Write.
type SessionStore interface {
	// CreateSession inserts s.
	CreateSession(ctx context.Context, s Session) error
	// SessionByHash returns the session whose IDHash is idHash and that has
	// not expired at now. It returns ErrSessionNotFound when there is none;
	// any other error is a store error.
	SessionByHash(ctx context.Context, idHash []byte, now time.Time) (Session, error)
	// DeleteSession deletes the session whose IDHash is idHash. Deleting a
	// missing session is not an error.
	DeleteSession(ctx context.Context, idHash []byte) error
}
