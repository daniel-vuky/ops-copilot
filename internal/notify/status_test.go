package notify

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestChannels(t *testing.T) {
	t.Parallel()
	at := testNow.Add(-time.Hour)
	tests := []struct {
		name string
		row  ChannelRow
		want ChannelStatus
	}{
		{"none", ChannelRow{}, ChannelStatus{State: StatusNone}},
		{"pending first send", ChannelRow{Pending: true}, ChannelStatus{State: StatusNone, Pending: true}},
		{"working", ChannelRow{Latest: &Send{State: StateSent, Attempts: 2, UpdatedAt: at}},
			ChannelStatus{State: StatusWorking, LastAt: &at}},
		{"retrying", ChannelRow{Latest: &Send{State: StateRetrying, Attempts: 2, UpdatedAt: at}, Pending: true},
			ChannelStatus{State: StatusRetrying, FailedAttempts: 2, LastAt: &at, Pending: true}},
		{"failed", ChannelRow{Latest: &Send{State: StateFailed, Attempts: 4, UpdatedAt: at}},
			ChannelStatus{State: StatusFailed, LastAt: &at}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, false, true)
			e.repo.channelRows[Chat] = tt.row
			got, err := e.svc.Channels(t.Context())
			if err != nil {
				t.Fatalf("Channels: %v", err)
			}
			if len(got) != 2 || got[0].Channel != Email || got[1].Channel != Chat {
				t.Fatalf("Channels = %+v, want email then chat", got)
			}
			if want := (ChannelStatus{Channel: Email, State: StatusNotConfigured}); !equalStatus(got[0], want) {
				t.Errorf("email = %+v, want %+v", got[0], want)
			}
			want := tt.want
			want.Channel, want.Configured, want.Target = Chat, true, "space AAAA"
			if !equalStatus(got[1], want) {
				t.Errorf("chat = %+v, want %+v", got[1], want)
			}
		})
	}
}

func TestChannelsBothConfigured(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	got, err := e.svc.Channels(t.Context())
	if err != nil {
		t.Fatalf("Channels: %v", err)
	}
	var chans []Channel
	for _, s := range got {
		chans = append(chans, s.Channel)
		if !s.Configured || s.Target == "" || s.State != StatusNone {
			t.Errorf("status = %+v, want configured with a target and no sends", s)
		}
	}
	if !slices.Equal(chans, []Channel{Email, Chat}) {
		t.Errorf("channels = %v, want email first", chans)
	}
}

func TestChannelsStoreError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true, true)
	e.repo.channelErr = errors.New("database is locked")
	if _, err := e.svc.Channels(t.Context()); err == nil {
		t.Error("Channels = nil error, want the store error")
	}
}

func equalStatus(a, b ChannelStatus) bool {
	if (a.LastAt == nil) != (b.LastAt == nil) || (a.LastAt != nil && !a.LastAt.Equal(*b.LastAt)) {
		return false
	}
	a.LastAt, b.LastAt = nil, nil
	return a == b
}
