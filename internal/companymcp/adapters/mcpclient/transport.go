package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

// The bounds of one session (ADR 0023 decisions 4 and 8).
const (
	// maxAnswerBytes caps an answer's body after decompression, and the
	// bodies of all pages of tools/list together.
	maxAnswerBytes = 4 << 20
	// maxPages is how many pages of tools/list are asked for.
	maxPages = 20
	// maxRequests is how many requests a session sends: 4 for the handshake,
	// the call and its retry, the pages, the close, and a few answers to
	// requests of the server.
	maxRequests = 32
)

// The JSON-RPC methods that the transport tells apart.
const (
	methodListTools = "tools/list"
	methodCancelled = "notifications/cancelled"
)

// The errors of the transport. They reach the SDK only.
var (
	errNotSent  = errors.New("mcpclient: request not sent")
	errTooLarge = errors.New("mcpclient: answer too large")
)

// outcome says what became of a request.
type outcome uint8

const (
	// noAnswer: no response came, or it broke off.
	noAnswer outcome = iota
	// answered: a response came, with the status of the exchange.
	answered
	// tooLarge: a 2xx response was over its bound.
	tooLarge
	// overBound: the request was one too many and was not sent.
	overBound
)

// exchange is one request and what became of it.
type exchange struct {
	outcome outcome
	status  int
}

// ok reports whether a 2xx response came, and whole as far as it was read.
func (x exchange) ok() bool { return x.outcome == answered && x.status/100 == 2 }

// sessionTransport is the http.RoundTripper of one session. Every request of
// the SDK passes it, so it holds the rules of ADR 0023 decision 8 that the SDK
// does not know, and records what the SDK's errors do not tell.
type sessionTransport struct {
	base      http.RoundTripper
	url       *url.URL
	token     *string // a pointer for the reason given at Client
	userAgent string
	closeWait time.Duration

	// call ends with the call; stop ends it early.
	call context.Context
	stop context.CancelFunc
	// listBytes is what is left of the bound that the answers to tools/list
	// share, below 0 once it is passed.
	listBytes atomic.Int64

	mu          sync.Mutex // guards what follows
	sent, pages int
	last        *exchange // of the last request that record names
	spent       bool      // the session needed more than maxRequests
	// late bounds what is sent after the call. It is nil until then.
	late     context.Context
	stopLate context.CancelFunc
}

// newSessionTransport returns the transport of a session of c for the call
// with the context call, which stop ends.
func newSessionTransport(call context.Context, stop context.CancelFunc, c *Client) *sessionTransport {
	t := &sessionTransport{
		base:      c.base,
		url:       c.url(),
		token:     c.token,
		userAgent: c.userAgent,
		closeWait: c.closeWait,
		call:      call,
		stop:      stop,
		last:      &exchange{},
	}
	t.listBytes.Store(maxAnswerBytes)
	return t
}

// RoundTrip sends req with the token when it may be sent. The answer's body
// ends with the call and at its bound, and must be closed.
func (t *sessionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	method := rpcMethod(req)
	x, err := t.admit(req, method)
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close() // a RoundTripper closes it in every case
		}
		return nil, err
	}

	ctx, end := t.bound(req)
	own := req.Clone(ctx)
	own.Header.Set("Authorization", "Bearer "+*t.token)
	own.Header.Set("User-Agent", t.userAgent)
	resp, err := t.base.RoundTrip(own)
	if err != nil {
		end()
		return nil, err
	}
	t.mu.Lock()
	x.outcome, x.status = answered, resp.StatusCode
	t.mu.Unlock()

	left := &t.listBytes
	if method != methodListTools {
		left = new(atomic.Int64)
		left.Store(maxAnswerBytes)
	}
	resp.Body = &boundedBody{body: resp.Body, left: left, end: end, failed: func(o outcome) { t.fail(x, o) }}
	return resp, nil
}

// admit counts a request and returns its exchange, or an error when it must
// not be sent.
func (t *sessionTransport) admit(req *http.Request, method string) (*exchange, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	x := &exchange{}
	// The record is that of the last request of the call itself. The close and
	// the notice of a cancel come after it, and an answer to a request of the
	// server may run beside it: none of them says what became of the call.
	if method != "" && method != methodCancelled {
		t.last = x
	}
	switch {
	case !t.isOwn(req.URL):
		return nil, errNotSent
	case t.sent == maxRequests:
		// The SDK does not give a call up when an answer of its own to the
		// server fails, so the call is ended here.
		t.spent = true
		t.stop()
		return nil, errNotSent
	case method == methodListTools && t.pages == maxPages:
		x.outcome = overBound
		return nil, errNotSent
	}
	t.sent++
	if method == methodListTools {
		t.pages++
	}
	return x, nil
}

// isOwn reports whether u is the configured URL.
func (t *sessionTransport) isOwn(u *url.URL) bool {
	sameOrigin := u.Scheme == t.url.Scheme && u.Host == t.url.Host && u.User == nil
	hasQuery := u.RawQuery != "" || u.ForceQuery
	return sameOrigin && !hasQuery && u.Opaque == "" && u.EscapedPath() == t.url.EscapedPath()
}

// bound returns the context of a request, which ends with the call. One that
// is sent after the call, and the close of the session, end closeWait after the
// first of them was sent. The SDK would give each 5 seconds. end frees the
// context.
func (t *sessionTransport) bound(req *http.Request) (ctx context.Context, end func()) {
	limit := t.call
	if req.Method == http.MethodDelete || t.call.Err() != nil {
		limit = t.lateContext()
	}
	ctx, cancel := context.WithCancel(req.Context())
	stop := context.AfterFunc(limit, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// lateContext returns the one context of all requests after the call.
func (t *sessionTransport) lateContext() context.Context {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.late == nil {
		t.late, t.stopLate = context.WithTimeout(context.WithoutCancel(t.call), t.closeWait)
	}
	return t.late
}

// end ends what is still open, once the session is closed.
func (t *sessionTransport) end() {
	t.stop()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopLate != nil {
		t.stopLate()
	}
}

// fail records that the body of a 2xx answer could not be read to its end. The
// first reason stays, and so does another status, which says more.
func (t *sessionTransport) fail(x *exchange, o outcome) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if x.ok() {
		x.outcome = o
	}
}

// record returns what became of the last request of the call.
func (t *sessionTransport) record() exchange {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.spent {
		return exchange{outcome: overBound}
	}
	return *t.last
}

// rpcMethod returns the JSON-RPC method of a request, "" when it has none: an
// answer to the server, or no POST. Older protocols do not send it as a header.
func rpcMethod(req *http.Request) string {
	if req.GetBody == nil {
		return ""
	}
	body, err := req.GetBody()
	if err != nil {
		return ""
	}
	defer func() { _ = body.Close() }()
	var message struct {
		Method string `json:"method"`
	}
	if err := json.NewDecoder(body).Decode(&message); err != nil {
		return ""
	}
	return message.Method
}

// boundedBody is the body of an answer. Reading stops with an error once left
// is used up.
type boundedBody struct {
	body   io.ReadCloser
	left   *atomic.Int64
	end    func()
	failed func(outcome)
}

// Read reads from the body. It gives nothing of the part that passes the bound.
func (b *boundedBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if b.left.Add(-int64(n)) < 0 {
		b.failed(tooLarge)
		return 0, errTooLarge
	}
	if err != nil && !errors.Is(err, io.EOF) {
		b.failed(noAnswer)
	}
	return n, err
}

// Close closes the body and frees the context of its request.
func (b *boundedBody) Close() error {
	defer b.end()
	return b.body.Close()
}
