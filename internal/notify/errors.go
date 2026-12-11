package notify

import (
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Errors of the Service. Their texts are fixed.
var (
	// ErrNotConfigured: the channel has no Notifier (HTTP 409).
	ErrNotConfigured = errors.New("notify: channel not configured")
	// ErrTestActive: a test send on the channel is still queued or
	// retrying (HTTP 409).
	ErrTestActive = errors.New("notify: a test send is already active")
)

// InvalidError is a notification Queue refuses (ADR 0017 decision 10).
// Reason is a fixed phrase naming the field; it never holds data.
type InvalidError struct {
	Reason string
}

// Error returns the fixed text of the refusal.
func (e *InvalidError) Error() string { return "notify: invalid notification: " + e.Reason }

// Fixed texts of a failed attempt (ADR 0017 decisions 7 and 13).
const (
	textBadPayload    = "malformed payload"
	textSendMissing   = "send not found"
	textNotConfigured = "channel not configured"
	textSanitiser     = "sanitiser failed"
	textTooLarge      = "message too large"
	textBuild         = "message build failed"
	textSendFailed    = "send failed"
	textWithheld      = "error text withheld"
)

// Bounds of a stored error text: the raw text is cut to maxRawError before
// it is scrubbed and to maxErrorBytes after (ADR 0006 §7, ADR 0017
// decision 7).
const (
	maxRawError   = 16 << 10
	maxErrorBytes = 1 << 10
)

// errorText returns raw ready to store as last_error (ADR 0017 decision
// 7): cut to 16 KiB as valid UTF-8, U+0000 turned into U+FFFD, URLs cut to
// scheme and host by jobs.ScrubURLs, passed through the secret filter with
// no exemption ("error text withheld" when it fails), then cut to 1 KiB.
func (s *Service) errorText(raw string) string {
	t := strings.ReplaceAll(cutError(raw, maxRawError), "\x00", "\uFFFD")
	out, err := s.filter(jobs.ScrubURLs(t), secretfilter.Options{})
	if err != nil {
		return textWithheld
	}
	return cutError(out, maxErrorBytes)
}

// cutError cuts s to at most n bytes of valid UTF-8, without "...": s is
// first cut to n+utf8.UTFMax bytes, invalid bytes become U+FFFD, then the
// cut moves back to the start of a rune.
func cutError(s string, n int) string {
	if len(s) > n+utf8.UTFMax {
		s = s[:n+utf8.UTFMax]
	}
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}
