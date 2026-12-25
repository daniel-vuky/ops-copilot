package notify

import (
	"context"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// Send is one row of notification_sends (ADR 0017 decision 8): one
// notification on one channel.
type Send struct {
	ID             int64
	NotificationID int64
	Channel        Channel
	// Recipients are the addresses queued, [] for Chat.
	Recipients []string
	// Skipped are the recipients left out by the latest attempt.
	Skipped    []Skipped
	State      State
	Attempts   int
	LastError  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	FinishedAt *time.Time
}

// SendUpdate changes a send that is not final.
type SendUpdate struct {
	ID int64
	// State is the new state; "" keeps the stored one.
	State State
	// Attempts is the number of attempts started; always written.
	Attempts int
	// Skipped replaces skipped_recipients; nil keeps them and an empty,
	// non-nil slice stores [].
	Skipped []Skipped
	// LastError replaces last_error; nil keeps it.
	LastError *string
	// At is the new updated_at, and finished_at when State is final.
	At time.Time
}

// ChannelRow is what the channel status of ADR 0017 decision 18 is read
// from.
type ChannelRow struct {
	// Latest is the channel's newest send in sent, retrying or failed, or
	// nil.
	Latest *Send
	// Pending reports whether the channel has a send queued or retrying.
	Pending bool
}

// Loaded is a send with its notification.
type Loaded struct {
	Send                  Send
	Notification          Notification
	NotificationCreatedAt time.Time
}

// Repository stores notifications and their sends. Its writes run inside
// a store.Transactor Write, with that Write's ctx; with a context that
// carries no write transaction they fail with store.ErrNoWriteTx.
type Repository interface {
	// InsertNotification stores n, created at at, and returns its id.
	InsertNotification(ctx context.Context, n Notification, at time.Time) (int64, error)
	// InsertSend stores a queued send of notificationID on ch to
	// recipients ([] for Chat) and returns its id.
	InsertSend(ctx context.Context, notificationID int64, ch Channel, recipients []string, at time.Time) (int64, error)
	// LoadSend returns send id with its notification, and false when there
	// is no such send.
	LoadSend(ctx context.Context, id int64) (Loaded, bool, error)
	// UpdateSend applies u only when the send exists and is not final, and
	// reports whether it did.
	UpdateSend(ctx context.Context, u SendUpdate) (bool, error)
	// ChannelState returns what the status of ch is read from.
	ChannelState(ctx context.Context, ch Channel) (ChannelRow, error)
	// DeleteReports deletes the notifications of ids that are of kind
	// KindReport, with their sends. An id of another kind or with no
	// notification is passed over; no ids is no error.
	DeleteReports(ctx context.Context, ids []int64) error
}

// Enqueuer queues jobs; *jobs.Scheduler satisfies it. Enqueue runs inside
// the caller's Write, with its ctx.
type Enqueuer interface {
	Enqueue(ctx context.Context, kind string, payload []byte, opts ...jobs.EnqueueOption) (int64, error)
}
