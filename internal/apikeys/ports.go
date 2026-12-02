package apikeys

import (
	"context"
	"time"
)

// Repository keeps the API keys of ADR 0014 decision 8. Insert, Revoke and
// MarkUsed must run inside a store.Transactor Write, with that Write's ctx
// (ADR 0005 §2). The reads run inside a Write too when given its ctx, and
// then see its uncommitted rows. A read that finds nothing returns false
// and no error.
//
// A key is live at now when it is not revoked and its ExpiresAt is after
// now. The repository adds no rule beyond the schema: the Service checks
// names, expiries, owners and the cap.
type Repository interface {
	// CountLive returns how many of owner's keys are live at now.
	CountLive(ctx context.Context, owner string, now time.Time) (int, error)
	// Insert stores k with hash, the SHA-256 of the full key, and returns
	// its id, which is never reused. k.ID and k.LastUsedAt are ignored.
	Insert(ctx context.Context, k Key, hash []byte) (int64, error)
	// Get returns key id whether live or not.
	Get(ctx context.Context, id int64) (Key, bool, error)
	// List returns the keys live at now, of owner or of everyone when
	// owner is "", newest first. The list is never nil.
	List(ctx context.Context, owner string, now time.Time) ([]Key, error)
	// LiveByHash returns the key whose hash is hash, if it is live at now.
	LiveByHash(ctx context.Context, hash []byte, now time.Time) (Key, bool, error)
	// Revoke sets the revocation time of key id to at, if the key is live
	// at at. Anything else, an unknown id included, changes nothing and is
	// not an error.
	Revoke(ctx context.Context, id int64, at time.Time) error
	// MarkUsed sets LastUsedAt of key id to at, only if the key is not
	// revoked and its LastUsedAt is unset or not after notAfter (the guard
	// of store.LastUsed). Anything else changes nothing and is not an
	// error.
	MarkUsed(ctx context.Context, id int64, at, notAfter time.Time) error
}
