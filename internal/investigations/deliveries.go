package investigations

import (
	"context"
	"slices"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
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

// DeliveryState is what the delivery panel shows of one channel (ADR 0030
// §7).
type DeliveryState string

// The delivery states. DeliveryRetrying, DeliverySent, DeliveryFailed and
// DeliverySkipped are the send states of the same name.
const (
	// DeliveryWaiting is a queued send, or an open run whose end will queue
	// one.
	DeliveryWaiting  DeliveryState = "waiting"
	DeliveryRetrying DeliveryState = "retrying"
	DeliverySent     DeliveryState = "sent"
	DeliveryFailed   DeliveryState = "failed"
	DeliverySkipped  DeliveryState = "skipped"
	// DeliveryNotConfigured is a channel with no Notifier.
	DeliveryNotConfigured DeliveryState = "not_configured"
	// DeliveryNoRecipients is email while the run is open and its project
	// has no recipient.
	DeliveryNoRecipients DeliveryState = "no_recipients"
	// DeliveryNotSent is a final run with no send on the channel.
	DeliveryNotSent DeliveryState = "not_sent"
)

// ChannelDelivery is the delivery of a run's report on one channel (ADR
// 0030 §7).
type ChannelDelivery struct {
	Channel notify.Channel
	// Target is the Notifier's non-secret target, "" when the channel is
	// not configured.
	Target string
	// Recipients are the send's; with no send, email has the project's
	// current ones while the run is open. Recipients and Skipped are never
	// nil.
	Recipients []string
	Skipped    []notify.Skipped
	State      DeliveryState
	// Attempts is the send's, 0 with no send.
	Attempts int
	// At is when the send last changed; nil for DeliveryWaiting and with no
	// send.
	At *time.Time
}

// ChannelDeliveries returns what the panel shows of each channel, email
// then chat, for a run in state run with delivery d (ADR 0030 §7).
// channels are the configured ones. The state is the first that applies:
// that of the send, DeliveryNotConfigured, what an open run will do, else
// DeliveryNotSent.
func ChannelDeliveries(run RunState, d DeliveryView, channels []notify.ChannelTarget) []ChannelDelivery {
	out := make([]ChannelDelivery, 0, len(notify.Channels))
	for _, ch := range notify.Channels {
		c := ChannelDelivery{Channel: ch, Recipients: []string{}, Skipped: []notify.Skipped{}}
		target := slices.IndexFunc(channels, func(t notify.ChannelTarget) bool { return t.Channel == ch })
		if target >= 0 {
			c.Target = channels[target].Target
		}
		if ch == notify.Email && !run.Final() {
			c.Recipients = append(c.Recipients, d.ProjectRecipients...)
		}
		send := slices.IndexFunc(d.Sends, func(s SendView) bool { return s.Channel == ch })
		switch {
		case send >= 0:
			c.setSend(d.Sends[send])
		case target < 0:
			c.State = DeliveryNotConfigured
		case run.Final():
			c.State = DeliveryNotSent
		case ch == notify.Email && len(d.ProjectRecipients) == 0:
			c.State = DeliveryNoRecipients
		default:
			c.State = DeliveryWaiting
		}
		out = append(out, c)
	}
	return out
}

// setSend fills c from its channel's send.
func (c *ChannelDelivery) setSend(s SendView) {
	c.Recipients = append([]string{}, s.Recipients...)
	c.Skipped = append(c.Skipped, s.Skipped...)
	c.Attempts = s.Attempts
	if s.State == notify.StateQueued {
		c.State = DeliveryWaiting
		return
	}
	c.State = DeliveryState(s.State)
	c.At = &s.UpdatedAt
}
