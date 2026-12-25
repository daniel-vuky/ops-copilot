package investigations_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// The states and fields are those of ADR 0030 §7, the first that applies.
func TestChannelDeliveries(t *testing.T) {
	t.Parallel()

	const emailTarget, chatTarget = "smtp.example.test:587 · ops@example.test", "space AAAA"
	var (
		emailOn = notify.ChannelTarget{Channel: notify.Email, Target: emailTarget}
		chatOn  = notify.ChannelTarget{Channel: notify.Chat, Target: chatTarget}
		both    = []notify.ChannelTarget{emailOn, chatOn}

		at      = time.Date(2026, 12, 25, 2, 36, 0, 0, time.UTC)
		sentTo  = []string{"a@example.test", "b@example.test"}
		leftOut = []notify.Skipped{{Email: "b@example.test", Reason: notify.ReasonNotAllowed}}
		// current are the project's recipients, never those of a send.
		current = []string{"new@example.test"}
	)
	// none is channel ch in state with no send.
	none := func(ch notify.Channel, target string, state investigations.DeliveryState) investigations.ChannelDelivery {
		return investigations.ChannelDelivery{
			Channel: ch, Target: target, Recipients: []string{}, Skipped: []notify.Skipped{}, State: state,
		}
	}
	// toCurrent is d with the project's recipients.
	toCurrent := func(d investigations.ChannelDelivery) investigations.ChannelDelivery {
		d.Recipients = current
		return d
	}

	type testCase struct {
		name     string
		run      investigations.RunState
		view     investigations.DeliveryView
		channels []notify.ChannelTarget
		want     []investigations.ChannelDelivery
	}
	tests := []testCase{
		{"final, no send", investigations.RunReported, investigations.DeliveryView{}, both, []investigations.ChannelDelivery{
			none(notify.Email, emailTarget, investigations.DeliveryNotSent),
			none(notify.Chat, chatTarget, investigations.DeliveryNotSent),
		}},
		{"final, nothing configured", investigations.RunFailed, investigations.DeliveryView{}, nil,
			[]investigations.ChannelDelivery{
				none(notify.Email, "", investigations.DeliveryNotConfigured),
				none(notify.Chat, "", investigations.DeliveryNotConfigured),
			}},
		{"final, only chat configured", investigations.RunStopped, investigations.DeliveryView{},
			[]notify.ChannelTarget{chatOn}, []investigations.ChannelDelivery{
				none(notify.Email, "", investigations.DeliveryNotConfigured),
				none(notify.Chat, chatTarget, investigations.DeliveryNotSent),
			}},
		{"queued run with recipients", investigations.RunQueued,
			investigations.DeliveryView{ProjectRecipients: current}, both, []investigations.ChannelDelivery{
				toCurrent(none(notify.Email, emailTarget, investigations.DeliveryWaiting)),
				none(notify.Chat, chatTarget, investigations.DeliveryWaiting),
			}},
		{"investigating run with no recipient", investigations.RunInvestigating,
			investigations.DeliveryView{ProjectRecipients: []string{}}, both, []investigations.ChannelDelivery{
				none(notify.Email, emailTarget, investigations.DeliveryNoRecipients),
				none(notify.Chat, chatTarget, investigations.DeliveryWaiting),
			}},
		{"open run, nothing configured", investigations.RunQueued,
			investigations.DeliveryView{ProjectRecipients: current}, nil, []investigations.ChannelDelivery{
				toCurrent(none(notify.Email, "", investigations.DeliveryNotConfigured)),
				none(notify.Chat, "", investigations.DeliveryNotConfigured),
			}},
		{"open run with no recipient, nothing configured", investigations.RunQueued,
			investigations.DeliveryView{}, nil, []investigations.ChannelDelivery{
				none(notify.Email, "", investigations.DeliveryNotConfigured),
				none(notify.Chat, "", investigations.DeliveryNotConfigured),
			}},
		{"a send with nil lists", investigations.RunReported,
			investigations.DeliveryView{Sends: []investigations.SendView{
				{Channel: notify.Chat, State: notify.StateSent, Attempts: 1, UpdatedAt: at},
			}}, both, []investigations.ChannelDelivery{
				none(notify.Email, emailTarget, investigations.DeliveryNotSent),
				{Channel: notify.Chat, Target: chatTarget, Recipients: []string{}, Skipped: []notify.Skipped{},
					State: investigations.DeliverySent, Attempts: 1, At: &at},
			}},
		{"a send comes before the state of an open run", investigations.RunInvestigating,
			investigations.DeliveryView{ProjectRecipients: current, Sends: []investigations.SendView{
				{Channel: notify.Email, Recipients: sentTo, State: notify.StateSent, Attempts: 1, UpdatedAt: at},
			}}, both, []investigations.ChannelDelivery{
				{Channel: notify.Email, Target: emailTarget, Recipients: sentTo, Skipped: []notify.Skipped{},
					State: investigations.DeliverySent, Attempts: 1, At: &at},
				none(notify.Chat, chatTarget, investigations.DeliveryWaiting),
			}},
	}
	// Every state of a send on every channel, on one still configured and
	// on one that no longer is.
	for _, st := range []struct {
		state    notify.State
		attempts int
		want     investigations.DeliveryState
		at       *time.Time
	}{
		{notify.StateQueued, 0, investigations.DeliveryWaiting, nil},
		{notify.StateRetrying, 2, investigations.DeliveryRetrying, &at},
		{notify.StateSent, 1, investigations.DeliverySent, &at},
		{notify.StateFailed, 6, investigations.DeliveryFailed, &at},
		{notify.StateSkipped, 1, investigations.DeliverySkipped, &at},
	} {
		for i, target := range both {
			send := investigations.SendView{
				Channel: target.Channel, Recipients: sentTo, Skipped: leftOut,
				State: st.state, Attempts: st.attempts, UpdatedAt: at,
			}
			wantSend := investigations.ChannelDelivery{
				Channel: target.Channel, Target: target.Target, Recipients: sentTo, Skipped: leftOut,
				State: st.want, Attempts: st.attempts, At: st.at,
			}
			view := investigations.DeliveryView{Sends: []investigations.SendView{send}}
			name := string(target.Channel) + " " + string(st.state)

			want := []investigations.ChannelDelivery{
				none(notify.Email, emailTarget, investigations.DeliveryNotSent),
				none(notify.Chat, chatTarget, investigations.DeliveryNotSent),
			}
			want[i] = wantSend
			tests = append(tests, testCase{name, investigations.RunReported, view, both, want})

			want = []investigations.ChannelDelivery{
				none(notify.Email, "", investigations.DeliveryNotConfigured),
				none(notify.Chat, "", investigations.DeliveryNotConfigured),
			}
			wantSend.Target = ""
			want[i] = wantSend
			tests = append(tests, testCase{name + ", no longer configured", investigations.RunReported, view, nil, want})
		}
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// DeepEqual also tells a nil list from an empty one.
			if got := investigations.ChannelDeliveries(tc.run, tc.view, tc.channels); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ChannelDeliveries =\n%+v, want\n%+v", got, tc.want)
			}
		})
	}
}
