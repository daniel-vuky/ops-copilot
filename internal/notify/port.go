package notify

import "context"

// Notifier carries built messages on one channel (ADR 0017 decision 2). A
// channel whose variables are not set has no Notifier.
type Notifier interface {
	// Channel is the channel this Notifier sends on.
	Channel() Channel
	// Target is the non-secret target Settings shows (decision 4).
	Target() string
	// Send transports d. It returns the recipients refused with a 5xx,
	// with or without an error: all refused gives every address and a
	// permanent *SendError; a later 4xx RCPT gives the 5xx ones so far and
	// a retryable *SendError. The error is nil only when the server
	// accepted the message, and otherwise a *SendError.
	Send(ctx context.Context, d Delivery) ([]Refusal, error)
}
