package notify

import (
	"context"
	"fmt"
	"time"
)

// Channel states of ADR 0017 decision 18.
const (
	StatusWorking       = "working"
	StatusRetrying      = "retrying"
	StatusFailed        = "failed"
	StatusNone          = "none"
	StatusNotConfigured = "not_configured"
)

// ChannelStatus is what Settings shows of one channel (ADR 0017 decision
// 18).
type ChannelStatus struct {
	Channel    Channel
	Configured bool
	// Target is the Notifier's non-secret target, "" when not configured.
	Target string
	// State is one of the Status constants.
	State string
	// FailedAttempts is the attempts of a retrying send, else 0.
	FailedAttempts int
	// LastAt is the latest send's updated_at, nil when there is none.
	LastAt *time.Time
	// Pending reports a send queued or retrying on the channel.
	Pending bool
}

// ChannelTarget is a configured channel and its Notifier's non-secret
// target (ADR 0017 decision 4).
type ChannelTarget struct {
	Channel Channel
	Target  string
}

// Targets returns the configured channels with their targets, email first.
// It is never nil and reads nothing from the store.
func (s *Service) Targets() []ChannelTarget {
	out := make([]ChannelTarget, 0, len(Channels))
	for _, ch := range Channels {
		if n := s.notifiers[ch]; n != nil {
			out = append(out, ChannelTarget{Channel: ch, Target: n.Target()})
		}
	}
	return out
}

// Channels returns the status of every channel, email first. A channel
// without a Notifier is not_configured and is not read from the store.
func (s *Service) Channels(ctx context.Context) ([]ChannelStatus, error) {
	out := make([]ChannelStatus, 0, len(Channels))
	for _, ch := range Channels {
		n := s.notifiers[ch]
		if n == nil {
			out = append(out, ChannelStatus{Channel: ch, State: StatusNotConfigured})
			continue
		}
		row, err := s.repo.ChannelState(ctx, ch)
		if err != nil {
			return nil, fmt.Errorf("notify: read %s state: %w", ch, err)
		}
		st := ChannelStatus{Channel: ch, Configured: true, Target: n.Target(), State: StatusNone, Pending: row.Pending}
		if l := row.Latest; l != nil {
			switch l.State {
			case StateSent:
				st.State = StatusWorking
			case StateRetrying:
				st.State = StatusRetrying
				st.FailedAttempts = l.Attempts
			case StateFailed:
				st.State = StatusFailed
			}
			if st.State != StatusNone {
				at := l.UpdatedAt
				st.LastAt = &at
			}
		}
		out = append(out, st)
	}
	return out, nil
}
