package notify_test

import (
	"errors"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

func TestParseChannel(t *testing.T) {
	t.Parallel()
	for _, ch := range notify.Channels {
		got, ok := notify.ParseChannel(string(ch))
		if !ok || got != ch {
			t.Errorf("ParseChannel(%q) = %q, %v; want %q, true", ch, got, ok, ch)
		}
	}
	if len(notify.Channels) != 2 || notify.Channels[0] != notify.Email || notify.Channels[1] != notify.Chat {
		t.Errorf("Channels = %v, want [email chat]", notify.Channels)
	}
	for _, s := range []string{"", "Email", "CHAT", " email", "sms"} {
		if got, ok := notify.ParseChannel(s); ok || got != "" {
			t.Errorf("ParseChannel(%q) = %q, %v; want \"\", false", s, got, ok)
		}
	}
}

func TestValidKind(t *testing.T) {
	t.Parallel()
	for _, k := range []string{notify.KindTest, notify.KindCVE, notify.KindQueueFull, notify.KindReport, notify.KindAdmin} {
		if !notify.ValidKind(k) {
			t.Errorf("ValidKind(%q) = false, want true", k)
		}
	}
	for _, k := range []string{"", "Test", "other"} {
		if notify.ValidKind(k) {
			t.Errorf("ValidKind(%q) = true, want false", k)
		}
	}
}

func TestValidSeverity(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", "critical", "high", "medium", "low"} {
		if !notify.ValidSeverity(s) {
			t.Errorf("ValidSeverity(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"High", "info", " low"} {
		if notify.ValidSeverity(s) {
			t.Errorf("ValidSeverity(%q) = true, want false", s)
		}
	}
}

func TestStateFinal(t *testing.T) {
	t.Parallel()
	tests := map[notify.State]bool{
		notify.StateQueued:   false,
		notify.StateRetrying: false,
		notify.StateSent:     true,
		notify.StateFailed:   true,
		notify.StateSkipped:  true,
	}
	for s, want := range tests {
		if got := s.Final(); got != want {
			t.Errorf("%q.Final() = %v, want %v", s, got, want)
		}
	}
}

func TestSendError(t *testing.T) {
	t.Parallel()
	var err error = &notify.SendError{Text: "smtp: STARTTLS not offered", Permanent: true}
	if err.Error() != "smtp: STARTTLS not offered" {
		t.Errorf("Error() = %q", err)
	}
	var se *notify.SendError
	if !errors.As(err, &se) || !se.Permanent {
		t.Errorf("errors.As = %v, %+v; want a permanent *SendError", se != nil, se)
	}
}
