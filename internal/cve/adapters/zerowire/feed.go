package zerowire

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// FeedURL is the only URL the Feed calls (ADR 0018 decisions 3 and 5); it
// is never configurable.
const FeedURL = "https://radar.cloudflare.com/zero-wire/feed"

// The bounds of the call (ADR 0018 decision 5).
const (
	// fetchTimeout covers the whole call, body included.
	fetchTimeout = 10 * time.Second
	// maxBodyBytes caps the declared and the read body, after any
	// transfer decompression.
	maxBodyBytes = 4 << 20
	// maxStatusDrain is how much of a refused answer's body is read so the
	// connection can be reused.
	maxStatusDrain = 4 << 10
)

// The outcomes and network classes of a failed fetch (ADR 0018 decision
// 12).
const (
	outcomeNetwork     = "network"
	outcomeStatus      = "status"
	outcomeContentType = "content_type"
	outcomeTooLarge    = "too_large"
	outcomeParse       = "parse"
	outcomeNoItems     = "no_items"

	classTimeout = "timeout"
	classDNS     = "dns"
	classTLS     = "tls"
	classRefused = "refused"
	classOther   = "other"
)

// errOverCap is returned by capReader past its cap; Fetch reports it as
// too_large.
var errOverCap = errors.New("over cap")

// Feed reads the Zero Wire feed (ADR 0018 decision 5). It implements
// cve.Briefings and is safe for concurrent use.
type Feed struct {
	client    *http.Client
	userAgent string

	// url and timeout are constants in production; only this package's
	// tests change them.
	url     string
	timeout time.Duration
}

var _ cve.Briefings = (*Feed)(nil)

// New returns a Feed for FeedURL that sends userAgent
// (ops-copilot/<version>) as its User-Agent.
func New(userAgent string) *Feed {
	var tr *http.Transport
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	}
	return &Feed{
		client: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		userAgent: userAgent,
		url:       FeedURL,
		timeout:   fetchTimeout,
	}
}

// Fetch reads the feed once and returns its kept briefings (ADR 0018
// decisions 5 and 6). Every error is a *cve.FeedError carrying the counts
// reached; a failure returns no briefings.
func (f *Feed) Fetch(ctx context.Context) (cve.FeedResult, error) {
	rctx, cancel := context.WithTimeout(ctx, f.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(rctx, http.MethodGet, f.url, nil)
	if err != nil {
		return cve.FeedResult{}, &cve.FeedError{Outcome: outcomeNetwork, Class: classOther}
	}
	req.Header.Set("User-Agent", f.userAgent)
	req.Header.Set("Accept", "application/rss+xml, application/xml;q=0.9, text/xml;q=0.8")
	resp, err := f.client.Do(req)
	if err != nil {
		// err is a *url.Error holding the URL: keep none of it.
		return cve.FeedResult{}, &cve.FeedError{Outcome: outcomeNetwork, Class: netClass(ctx, rctx, err)}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxStatusDrain))
		return cve.FeedResult{}, &cve.FeedError{Outcome: outcomeStatus}
	}
	if !acceptedType(resp.Header.Get("Content-Type")) {
		return cve.FeedResult{}, &cve.FeedError{Outcome: outcomeContentType}
	}
	if resp.ContentLength > maxBodyBytes {
		return cve.FeedResult{}, &cve.FeedError{Outcome: outcomeTooLarge}
	}

	cr := &capReader{r: resp.Body, left: maxBodyBytes}
	res, ferr := parse(cr)
	if ferr == nil {
		// What follows the end of rss is read and discarded within the
		// cap; a failure shows in cr.
		_, _ = io.Copy(io.Discard, cr)
	}
	counts := res
	if ferr != nil {
		counts = cve.FeedResult{Kept: ferr.Kept, Dropped: ferr.Dropped, Pairs: ferr.Pairs}
	}
	switch {
	case cr.over:
		return cve.FeedResult{}, failure(outcomeTooLarge, "", counts)
	case cr.err != nil:
		return cve.FeedResult{}, failure(outcomeNetwork, netClass(ctx, rctx, cr.err), counts)
	case ferr != nil:
		return cve.FeedResult{}, ferr
	}
	return res, nil
}

// failure returns a FeedError of outcome and class with the counts of c.
func failure(outcome, class string, c cve.FeedResult) *cve.FeedError {
	return &cve.FeedError{Outcome: outcome, Class: class, Kept: c.Kept, Dropped: c.Dropped, Pairs: c.Pairs}
}

// acceptedType reports whether a Content-Type header parses to one of the
// three media types ADR 0018 decision 5 accepts.
func acceptedType(header string) bool {
	mt, _, err := mime.ParseMediaType(header)
	if err != nil {
		return false
	}
	switch mt {
	case "application/rss+xml", "application/xml", "text/xml":
		return true
	}
	return false
}

// netClass names a failed exchange's network class (ADR 0018 decision
// 12): other when the caller's context was cancelled, timeout when the
// call's own deadline (rctx) or the caller's passed or err is a network
// timeout, then dns, tls, refused or other from err's chain. err is never
// kept: it may hold the URL.
func netClass(ctx, rctx context.Context, err error) string {
	if errors.Is(ctx.Err(), context.Canceled) {
		return classOther
	}
	var ne net.Error
	if errors.Is(rctx.Err(), context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
		return classTimeout
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return classDNS
	}
	if isTLS(err) {
		return classTLS
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return classRefused
	}
	return classOther
}

// isTLS reports whether err comes from the TLS handshake or certificate
// verification, an alert either side sent included.
func isTLS(err error) bool {
	var (
		verify    *tls.CertificateVerificationError
		header    tls.RecordHeaderError
		alert     tls.AlertError
		authority x509.UnknownAuthorityError
		hostname  x509.HostnameError
		invalid   x509.CertificateInvalidError
	)
	if errors.As(err, &verify) || errors.As(err, &header) || errors.As(err, &alert) ||
		errors.As(err, &authority) || errors.As(err, &hostname) || errors.As(err, &invalid) {
		return true
	}
	// Over TCP, crypto/tls reports an alert sent or received as a
	// *net.OpError with one of these ops; tls.AlertError is QUIC only.
	var op *net.OpError
	return errors.As(err, &op) && (op.Op == "remote error" || op.Op == "local error")
}

// capReader reads r up to left bytes and fails with errOverCap past them.
// It records whether r itself failed, so a broken connection is told from
// a bad body.
type capReader struct {
	r    io.Reader
	left int64
	over bool
	err  error
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.over {
		return 0, errOverCap
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	if int64(n) > c.left {
		c.over = true
		return 0, errOverCap
	}
	c.left -= int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		c.err = err
	}
	return n, err
}
