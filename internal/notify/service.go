package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// The test message of ADR 0017 decision 17.
const (
	TestTitle    = "Test notification"
	TestSummary  = "This is a test message from Ops Copilot, sent from Settings by an admin."
	TestLinkPath = "/settings"
)

// ServiceDeps are what a Service is built from.
type ServiceDeps struct {
	// Repo stores notifications and sends; required.
	Repo Repository
	// Tx runs the Writes the Repository writes in (ADR 0005 §2); required.
	Tx store.Transactor
	// Clock gives every stored time; nil means clock.System.
	Clock clock.Clock
	// Jobs queues the notify.send jobs; required.
	Jobs Enqueuer
	// Notifiers holds at most one Notifier per channel. A channel without
	// one is not configured.
	Notifiers []Notifier
	// ReceivesMail reports whether an address may still receive mail
	// (Allowlist.ReceivesMail, ADR 0012 §3); required.
	ReceivesMail func(string) bool
	// PublicURL is the canonical PUBLIC_URL, the only origin a message may
	// link to.
	PublicURL string
	// MailFrom is SMTP_FROM; required with an email Notifier.
	MailFrom string
	// Logger receives one line per attempt; nil means slog.Default(). No
	// recipient, message text, URL or reply text ever reaches it.
	Logger *slog.Logger
}

// Service queues notifications and sends them as notify.send jobs (ADR
// 0017 decisions 10–13), and reports each channel's state (decision 18).
type Service struct {
	repo         Repository
	tx           store.Transactor
	clock        clock.Clock
	jobs         Enqueuer
	notifiers    map[Channel]Notifier
	receivesMail func(string) bool
	publicURL    string
	host         string
	mailFrom     string
	log          *slog.Logger

	// filter is secretfilter.Text; tests replace it.
	filter func(string, secretfilter.Options) (string, error)
	// buildChat is BuildChat; tests replace it.
	buildChat func(Message) ([]byte, error)
}

// NewService returns a Service on d. It refuses a missing Repo, Tx, Jobs
// or ReceivesMail, a nil Notifier, a Notifier of an unknown channel, two
// Notifiers of one channel, a PublicURL that is not canonical and an email
// Notifier without a valid MailFrom.
func NewService(d ServiceDeps) (*Service, error) {
	switch {
	case d.Repo == nil:
		return nil, errors.New("notify: nil repository")
	case d.Tx == nil:
		return nil, errors.New("notify: nil transactor")
	case d.Jobs == nil:
		return nil, errors.New("notify: nil enqueuer")
	case d.ReceivesMail == nil:
		return nil, errors.New("notify: nil ReceivesMail")
	}
	host, err := PublicHost(d.PublicURL)
	if err != nil {
		return nil, errors.New("notify: PUBLIC_URL is not canonical")
	}
	notifiers := make(map[Channel]Notifier, len(d.Notifiers))
	for _, n := range d.Notifiers {
		if n == nil {
			return nil, errors.New("notify: nil notifier")
		}
		ch, ok := ParseChannel(string(n.Channel()))
		if !ok {
			return nil, errors.New("notify: notifier of an unknown channel")
		}
		if _, dup := notifiers[ch]; dup {
			return nil, fmt.Errorf("notify: two notifiers for %s", ch)
		}
		notifiers[ch] = n
	}
	if notifiers[Email] != nil && !ValidAddress(d.MailFrom) {
		return nil, errors.New("notify: email notifier without a valid mail from address")
	}
	if d.Clock == nil {
		d.Clock = clock.System{}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{
		repo:         d.Repo,
		tx:           d.Tx,
		clock:        d.Clock,
		jobs:         d.Jobs,
		notifiers:    notifiers,
		receivesMail: d.ReceivesMail,
		publicURL:    d.PublicURL,
		host:         host,
		mailFrom:     d.MailFrom,
		log:          d.Logger,
		filter:       secretfilter.Text,
		buildChat:    BuildChat,
	}, nil
}

// Queue stores n and one send per configured channel, and queues a
// notify.send job for each (ADR 0017 decision 10). It returns the
// notification's id.
//
// Call it inside a store.Transactor Write, with that Write's ctx; outside
// one it fails with an error matching store.ErrNoWriteTx before anything
// is read or written. It does not run the secret filter: the caller passes
// fixed text or text that already passed it.
//
// Text is never refused for length or encoding: invalid UTF-8 becomes
// U+FFFD, then title, project and summary are cut to 200, 400 and 4,000
// bytes, ending in "..." when cut. It returns an *InvalidError, before any
// write, for an unknown kind, an empty title, a severity outside the four
// values, a bad link path, a recipient NormalizeEmail refuses, or more
// than MaxRecipients recipients after normalising and deduplication. Email
// gets a send only with at least one recipient, Chat whenever configured;
// with no channel configured only the notification is stored. After a
// store or Enqueue error the caller must return that error from its Write.
func (s *Service) Queue(ctx context.Context, n Notification, recipients []string) (int64, error) {
	if !store.InWrite(ctx) {
		return 0, fmt.Errorf("notify: queue: %w", store.ErrNoWriteTx)
	}
	n, err := normalizeNotification(n)
	if err != nil {
		return 0, err
	}
	rcpts, err := normalizeRecipients(recipients)
	if err != nil {
		return 0, err
	}

	now := s.clock.Now()
	nid, err := s.repo.InsertNotification(ctx, n, now)
	if err != nil {
		return 0, fmt.Errorf("notify: store notification: %w", err)
	}
	for _, ch := range Channels {
		if s.notifiers[ch] == nil {
			continue
		}
		to := []string{}
		if ch == Email {
			if len(rcpts) == 0 {
				continue
			}
			to = rcpts
		}
		if _, err := s.addSend(ctx, nid, ch, to); err != nil {
			return 0, err
		}
	}
	return nid, nil
}

// QueueTest stores the test notification of ADR 0017 decision 17 and one
// send of it on ch, in its own Write, and returns the send's id. Email goes
// to adminEmail only; Chat to the space. It returns ErrNotConfigured, before
// any Write, when ch has no Notifier, and ErrTestActive, with the Write
// rolled back, while a test send on ch is still queued or running.
func (s *Service) QueueTest(ctx context.Context, ch Channel, adminEmail string) (int64, error) {
	if s.notifiers[ch] == nil {
		return 0, ErrNotConfigured
	}
	admin, ok := auth.NormalizeEmail(adminEmail)
	if !ok {
		return 0, &InvalidError{Reason: "admin email is not a valid address"}
	}
	to := []string{}
	if ch == Email {
		to = []string{admin}
	}
	n := Notification{
		Kind:      KindTest,
		Title:     TestTitle,
		Summary:   TestSummary,
		LinkPath:  TestLinkPath,
		CreatedBy: admin,
	}
	var id int64
	err := s.tx.Write(ctx, func(ctx context.Context) error {
		nid, err := s.repo.InsertNotification(ctx, n, s.clock.Now())
		if err != nil {
			return fmt.Errorf("notify: store notification: %w", err)
		}
		id, err = s.addSend(ctx, nid, ch, to, jobs.UniqueKey("test:"+string(ch)))
		return err
	})
	if errors.Is(err, jobs.ErrAlreadyActive) {
		return 0, ErrTestActive
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}

// DeleteReports deletes the report notifications of ids with their sends,
// in the caller's Write: a report goes with its investigation and in no
// other way (ADR 0032 §6). An id of another kind or with no notification is
// passed over. Outside a Write it fails with an error matching
// store.ErrNoWriteTx.
func (s *Service) DeleteReports(ctx context.Context, ids []int64) error {
	if err := s.repo.DeleteReports(ctx, ids); err != nil {
		return fmt.Errorf("notify: delete reports: %w", err)
	}
	return nil
}

// sendPayload is the payload of a notify.send job.
type sendPayload struct {
	SendID int64 `json:"send_id"`
}

// addSend stores a send of notification nid on ch and queues its job.
func (s *Service) addSend(ctx context.Context, nid int64, ch Channel, to []string, opts ...jobs.EnqueueOption) (int64, error) {
	id, err := s.repo.InsertSend(ctx, nid, ch, to, s.clock.Now())
	if err != nil {
		return 0, fmt.Errorf("notify: store %s send: %w", ch, err)
	}
	payload, err := json.Marshal(sendPayload{SendID: id})
	if err != nil {
		return 0, fmt.Errorf("notify: encode payload: %w", err)
	}
	if _, err := s.jobs.Enqueue(ctx, SendKindName, payload, opts...); err != nil {
		return 0, fmt.Errorf("notify: enqueue %s send: %w", ch, err)
	}
	return id, nil
}

// normalizeNotification checks n and returns it with its text made valid
// UTF-8 and cut to its bounds (ADR 0017 decision 10).
func normalizeNotification(n Notification) (Notification, error) {
	switch {
	case !ValidKind(n.Kind):
		return n, &InvalidError{Reason: "unknown kind"}
	case n.Title == "":
		return n, &InvalidError{Reason: "empty title"}
	case !ValidSeverity(n.Severity):
		return n, &InvalidError{Reason: "unknown severity"}
	case n.LinkPath != "" && !ValidLinkPath(n.LinkPath):
		return n, &InvalidError{Reason: "invalid link path"}
	}
	n.Title = cutBytes(validUTF8(n.Title), MaxTitleBytes)
	n.Project = cutBytes(validUTF8(n.Project), MaxProjectBytes)
	n.Summary = cutBytes(validUTF8(n.Summary), MaxSummaryBytes)
	n.CreatedBy = validUTF8(n.CreatedBy)
	return n, nil
}

// normalizeRecipients returns recipients normalised by NormalizeEmail and
// deduplicated, first occurrence first.
func normalizeRecipients(recipients []string) ([]string, error) {
	out := make([]string, 0, len(recipients))
	seen := make(map[string]bool, len(recipients))
	for _, r := range recipients {
		norm, ok := auth.NormalizeEmail(r)
		if !ok {
			return nil, &InvalidError{Reason: "invalid recipient"}
		}
		if seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	if len(out) > MaxRecipients {
		return nil, &InvalidError{Reason: "too many recipients"}
	}
	return out, nil
}

// validUTF8 returns s with each byte of an invalid UTF-8 sequence replaced
// by U+FFFD, as a range loop decodes it.
func validUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		b.WriteRune(r) // an invalid byte decodes as utf8.RuneError
	}
	return b.String()
}
