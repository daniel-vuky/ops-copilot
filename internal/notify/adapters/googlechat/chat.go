package googlechat

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// Limits of ADR 0017 decision 5.
const (
	clientTimeout  = 15 * time.Second
	maxAnswerBytes = 4 << 10
	contentType    = "application/json; charset=UTF-8"
	// chatHost is the only host a webhook may name (ADR 0017 decision 3).
	chatHost = "chat.googleapis.com"
)

// Options configures a Notifier.
type Options struct {
	// Transport carries the requests; nil means a clone of Go's default
	// transport. Only tests set it.
	Transport http.RoundTripper
}

// Notifier posts built Chat messages to one incoming webhook. It is safe
// for concurrent use.
type Notifier struct {
	webhook config.Secret
	target  string
	client  *http.Client
}

var _ notify.Notifier = (*Notifier)(nil)

// New returns a Notifier for webhook, the GOOGLE_CHAT_WEBHOOK_URL that
// config checked, and space, its non-secret space id. It checks again that
// the webhook is https on chat.googleapis.com (port 443). Its errors are
// fixed text and never hold the webhook.
func New(webhook config.Secret, space string, o Options) (*Notifier, error) {
	raw := webhook.Reveal()
	if raw == "" {
		return nil, errors.New("googlechat: webhook URL not set")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" ||
		len(u.Hostname()) != len(chatHost) || !strings.EqualFold(u.Hostname(), chatHost) ||
		(u.Port() != "" && u.Port() != "443") {
		return nil, errors.New("googlechat: webhook URL invalid")
	}
	if space == "" {
		return nil, errors.New("googlechat: space not set")
	}
	tr := o.Transport
	if tr == nil {
		def, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			return nil, errors.New("googlechat: default transport replaced")
		}
		tr = def.Clone()
	}
	return &Notifier{
		webhook: webhook,
		target:  "space " + space,
		client: &http.Client{
			Transport: tr,
			Timeout:   clientTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Channel returns notify.Chat.
func (n *Notifier) Channel() notify.Channel { return notify.Chat }

// Target returns "space <space>" (ADR 0017 decision 4).
func (n *Notifier) Target() string { return n.target }

// Send POSTs d.Body to the webhook. It never returns a refusal.
func (n *Notifier) Send(ctx context.Context, d notify.Delivery) ([]notify.Refusal, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.webhook.Reveal(), bytes.NewReader(d.Body))
	if err != nil {
		return nil, fail("chat: request failed: invalid request", true)
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := n.client.Do(req)
	if err != nil {
		// err is a *url.Error holding the webhook URL: keep none of it.
		return nil, transportError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))

	code := resp.StatusCode
	switch {
	case code >= 200 && code < 300:
		return nil, nil
	case code == http.StatusRequestTimeout, code == http.StatusTooManyRequests, code >= 500 && code < 600:
		return nil, fail("chat: answered "+strconv.Itoa(code), false)
	default:
		return nil, fail("chat: answered "+strconv.Itoa(code), true)
	}
}

// transportError maps an error of the request to a retryable *SendError
// with a fixed text.
func transportError(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil && !errors.Is(cerr, context.DeadlineExceeded) {
		return fail("chat: request failed: cancelled", false)
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return fail("chat: request failed: timeout", false)
	}
	return fail("chat: request failed: connection error", false)
}

// fail returns a *notify.SendError as an error, so a caller never holds a
// typed-nil *SendError.
func fail(text string, permanent bool) error {
	return &notify.SendError{Text: text, Permanent: permanent}
}
