package investigations

import (
	"context"
	"time"
)

// Repository keeps the investigations and alert events of ADR 0015 §2.
// Open and Attach must run inside a store.Transactor Write, with that
// Write's ctx (ADR 0005 §2), and fail with an error wrapping
// store.ErrNoWriteTx outside one. The reads run inside a Write too when
// given its ctx, and then see its uncommitted rows. The repository adds no
// rule of its own beyond the schema and the payload bound; errors never
// include the values they were given.
type Repository interface {
	// FindRecent returns the newest investigation with dedupe_key equal to
	// dedupeKey and opened_at at or after since (ORDER BY opened_at DESC,
	// id DESC LIMIT 1), or false and no error when there is none
	// (ADR 0015 §8).
	FindRecent(ctx context.Context, dedupeKey string, since time.Time) (Investigation, bool, error)
	// Open stores inv as a new investigation with first as its first
	// event, and returns its id and the first event's id, neither ever
	// reused (ADR 0024 §7). first is a firing event: only a firing event
	// opens an investigation (ADR 0015 §9). It ignores inv.ID and
	// inv.AlertResolvedAt and leaves alert_resolved_at NULL; the caller
	// sets OpenedAt and LastEventAt.
	Open(ctx context.Context, inv Investigation, first Event) (id, firstEventID int64, err error)
	// Attach records ev as an event of investigation id and applies it
	// (ADR 0015 §9, first bullet): ev keeps its payload only while the
	// investigation has fewer than MaxStoredPayloads event rows before the
	// insert (§3); the investigation's last_event_at and severity are set
	// from ev; a resolved event sets alert_resolved_at to ev.At when it is
	// unset, and a firing event clears it. An id with no row fails.
	Attach(ctx context.Context, id int64, ev Event) error
	// Get returns investigation id, or false and no error when there is
	// none.
	Get(ctx context.Context, id int64) (Investigation, bool, error)
}
