package notify

// Channel is a notification channel (ADR 0017 decision 2).
type Channel string

// The channels.
const (
	Email Channel = "email"
	Chat  Channel = "chat"
)

// Channels lists every channel, email first, in the order Settings and the
// API show them.
var Channels = []Channel{Email, Chat}

// ParseChannel returns the channel named exactly s, and false for any other
// text.
func ParseChannel(s string) (Channel, bool) {
	for _, ch := range Channels {
		if string(ch) == s {
			return ch, true
		}
	}
	return "", false
}

// Notification kinds (ADR 0017 decision 8). The domain checks them, not a
// SQL CHECK, so a new kind needs no migration.
const (
	KindTest      = "test"
	KindCVE       = "cve"
	KindQueueFull = "queue_full"
	KindReport    = "report"
	KindAdmin     = "admin"
)

// ValidKind reports whether k is one of the notification kinds.
func ValidKind(k string) bool {
	switch k {
	case KindTest, KindCVE, KindQueueFull, KindReport, KindAdmin:
		return true
	}
	return false
}

// ValidSeverity reports whether s is a severity of ADR 0001 §8, or "" for
// none.
func ValidSeverity(s string) bool {
	switch s {
	case "", "critical", "high", "medium", "low":
		return true
	}
	return false
}

// Notification is one message to send (ADR 0017 decision 10). "" in
// Severity, Project, LinkPath and CreatedBy is stored as SQL NULL.
type Notification struct {
	Kind      string
	Title     string
	Severity  string
	Project   string
	Summary   string
	LinkPath  string
	CreatedBy string
}

// Bounds of ADR 0017 decisions 10 and 16, in bytes unless named otherwise.
// Each text bound includes the "..." of a cut.
const (
	MaxTitleBytes    = 200
	MaxProjectBytes  = 400
	MaxSummaryBytes  = 4000
	MaxRecipients    = 50
	MaxLinkPathBytes = 200
)

// Delivery is what a Notifier carries: the built message bytes and, for
// email, the recipients (nil for Chat).
type Delivery struct {
	SendID     int64
	Recipients []string
	Body       []byte
}

// Refusal is a recipient the mail server refused with a 5xx, and its reply
// code, such as "550 5.1.1" (ADR 0017 decision 6).
type Refusal struct {
	Email string
	Code  string
}

// SendError is the only error a Notifier returns. Text is built from fixed
// phrases and status codes only (ADR 0017 decision 7); Permanent says that
// no retry can help.
type SendError struct {
	Text      string
	Permanent bool
}

// Error returns the fixed text of the failure.
func (e *SendError) Error() string { return e.Text }

// State is the state of one send (ADR 0017 decision 9).
type State string

// The send states. Sent, failed and skipped are final.
const (
	StateQueued   State = "queued"
	StateRetrying State = "retrying"
	StateSent     State = "sent"
	StateFailed   State = "failed"
	StateSkipped  State = "skipped"
)

// Final reports whether s never changes again.
func (s State) Final() bool {
	return s == StateSent || s == StateFailed || s == StateSkipped
}

// Skipped is a recipient left out of a send, stored in skipped_recipients
// (ADR 0017 decision 8). Reason is ReasonNotAllowed, ReasonInvalid,
// ReasonRefused or the reply code of a Refusal.
type Skipped struct {
	Email  string `json:"email"`
	Reason string `json:"reason"`
}

// Reasons a recipient is skipped, other than an SMTP reply code.
const (
	ReasonNotAllowed = "not_allowed"
	ReasonInvalid    = "invalid"
	ReasonRefused    = "refused"
)
