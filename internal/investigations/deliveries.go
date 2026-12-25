package investigations

import (
	"context"
	"time"
)

// NewDelivery is one send of a run's report to record (ADR 0030 §5).
type NewDelivery struct {
	RunID int64
	// NotificationID is the notification queued for it in the same Write.
	NotificationID int64
	// RequestedBy is the email of the member who resent the report; "" is
	// the automatic send at the run's end, stored NULL. A run has at most
	// one automatic delivery.
	RequestedBy string
	At          time.Time
}

// DeliveryRepository keeps the deliveries of the runs' reports (ADR 0030
// §5) and answers what a resend checks (§6). InsertDelivery must run
// inside a store.Transactor Write, with that Write's ctx (ADR 0005 §2),
// and fails with an error wrapping store.ErrNoWriteTx outside one. Reads
// run inside a Write too when given its ctx, and then see its uncommitted
// rows. Errors never include the values they were given.
type DeliveryRepository interface {
	// InsertDelivery records one send of a run's report, in the caller's
	// Write. An unknown run or notification, a zero At and a second
	// automatic delivery of the run fail.
	InsertDelivery(ctx context.Context, d NewDelivery) error
	// LatestFinishedRun returns the investigation's run with the highest
	// number among those reported, failed or stopped that have a summary,
	// or false and no error when there is none.
	LatestFinishedRun(ctx context.Context, investigationID int64) (Run, bool, error)
	// SendPending reports whether a send of run runID's latest delivery is
	// queued or retrying. It is false for a run with no delivery and for a
	// delivery whose notification is gone.
	SendPending(ctx context.Context, runID int64) (bool, error)
}
