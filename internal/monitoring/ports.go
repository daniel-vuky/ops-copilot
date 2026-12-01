package monitoring

import (
	"context"
	"time"
)

// Token is one stored webhook token (ADR 0012 §5): never the token
// itself, only its SHA-256 hash and its last 4 characters for display.
type Token struct {
	// ID is the row id, which is never reused. The last-used throttle is
	// keyed by it ("webhook:<id>").
	ID     int64
	Source Source
	// Hash is the SHA-256 of the token's text (auth.HashToken).
	Hash []byte
	// Last4 is the token's last 4 characters, shown in Settings.
	Last4     string
	CreatedAt time.Time
	// CreatedBy is the email of the admin who created or rotated it.
	CreatedBy string
	// ReplacedAt is set when a rotation replaced the token; nil for the
	// current token of its source.
	ReplacedAt *time.Time
	// LastUsedAt is the time of the last authenticated request, written at
	// most once a minute (ADR 0012 §7).
	LastUsedAt *time.Time
}

// Repository keeps the webhook tokens of ADR 0012 §5. Replace and
// MarkUsed must run inside a store.Transactor Write, with that Write's ctx
// (ADR 0005 §2). Current runs inside a Write too when given its ctx, and
// then sees its uncommitted rows. A read that finds nothing returns false
// and no error.
type Repository interface {
	// Current returns src's current token: its row without ReplacedAt.
	Current(ctx context.Context, src Source) (Token, bool, error)
	// Replace sets ReplacedAt to t.CreatedAt on t.Source's current row, if
	// there is one, and inserts t as the source's new current row, in the
	// caller's Write (ADR 0012 §5). It returns the new row's id. t.ID,
	// t.ReplacedAt and t.LastUsedAt are ignored. It refuses a zero
	// CreatedAt.
	Replace(ctx context.Context, t Token) (int64, error)
	// MarkUsed sets LastUsedAt of row id to at, only if the row is not
	// replaced and its LastUsedAt is unset or not after notAfter (ADR 0012
	// §7). Anything else changes nothing and is not an error.
	MarkUsed(ctx context.Context, id int64, at, notAfter time.Time) error
}
