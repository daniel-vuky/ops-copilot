package anthropicapi

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// apiBaseURL is the only host the adapter calls (ADR 0033 decision 2).
const apiBaseURL = "https://api.anthropic.com"

// The limits of a request (ADR 0033 decision 2).
const (
	// maxRetries is how often the SDK tries a request again, before the
	// stream begins.
	maxRetries = 2
	// idleLimit is how long a stream may send nothing.
	idleLimit = 5 * time.Minute
	// headerLimit is how long a response may take to begin.
	headerLimit = 2 * time.Minute
	// maxBody caps a response's body in bytes, after decompression.
	maxBody = 16 << 20
)

// client asks the Messages API. It is safe for concurrent use once its fields
// are set. It keeps the key only inside the SDK's options, which are
// functions, so no print of a client shows it.
type client struct {
	messages anthropic.MessageService

	// The limits as each ask reads them; only this package's tests change them.
	maxBody    int64
	maxRetries int
	idleLimit  time.Duration
}

// newClient returns a client that sends key and userAgent to baseURL. It is
// built from these options only: NewMessageService, unlike the SDK's
// NewClient, reads nothing from the environment, and WithoutOpenTelemetry
// keeps the SDK's tracing from doing so (ADR 0033 decision 2).
func newClient(key, userAgent, baseURL string) *client {
	return &client{
		messages: anthropic.NewMessageService(
			option.WithBaseURL(baseURL),
			option.WithAPIKey(key),
			option.WithHTTPClient(newHTTPClient()),
			option.WithHeader("User-Agent", userAgent),
			option.WithoutOpenTelemetry(),
		),
		maxBody:    maxBody,
		maxRetries: maxRetries,
		idleLimit:  idleLimit,
	}
}

// newHTTPClient returns an HTTP client with a clone of the default transport,
// so the proxy variables of the host apply, that follows no redirect.
func newHTTPClient() *http.Client {
	var tr *http.Transport
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	}
	tr.ResponseHeaderTimeout = headerLimit
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ask sends one request and reads its answer to the end. onText gets the whole
// text of the answer so far each time it grows, also when the answer then
// fails. The error is always a *failure. When ctx ends, ask soon returns one
// whose kind says nothing: the caller reads ctx.
func (c *client) ask(ctx context.Context, params anthropic.MessageNewParams, onText func(text string)) (answer, error) {
	var (
		resp *http.Response // the last one, nil when there was none
		body *cappedBody    // of the last response
	)
	stream := c.messages.NewStreaming(ctx, params,
		option.WithMaxRetries(c.maxRetries),
		option.WithStreamIdleTimeout(c.idleLimit),
		option.WithResponseInto(&resp),
		option.WithMiddleware(func(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
			res, err := next(req)
			if res != nil && res.Body != nil {
				body = capBody(res.Body, c.maxBody)
				res.Body = body
			}
			return res, err
		}),
	)
	defer func() { _ = stream.Close() }()

	fail := &failure{kind: failConnection, requestID: requestID(resp)}
	if resp != nil {
		fail.status = resp.StatusCode
	}
	if stream.Err() == nil && !isEventStream(resp) {
		// The SDK reports no error for these: it would read no event.
		fail.kind = failNotAStream
		return answer{}, fail
	}

	a, err := readAnswer(stream, onText)
	if err == nil {
		a.requestID = fail.requestID
		return a, nil
	}

	// err may hold the API's message or the key: only its class is kept.
	var apiErr *anthropic.Error
	isAPIErr := errors.As(err, &apiErr)
	if isAPIErr {
		fail.apiType = knownErrorType(apiErr.Type())
	}
	switch {
	case fail.status >= http.StatusBadRequest:
		// The status decides, not the type of err: a body the SDK cannot decode
		// gives no *anthropic.Error.
		fail.kind = failStatus
		fail.permanent = permanentStatus(fail.status)
		if !isAPIErr {
			fail.apiType = otherName
		}
	case isAPIErr:
		fail.kind = failStream // an error event
	case errors.Is(err, errIncomplete):
		fail.kind = failIncomplete
	case resp == nil:
		// No response: a connection error, or the end of ctx.
	case body != nil && body.err != nil:
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(body.err, &tooLarge) {
			fail.kind = failTooLarge
		}
	default:
		// The body was read well, so it is an event that makes no sense.
		fail.kind = failStream
	}
	return answer{}, fail
}

// isEventStream reports whether resp is a 200 with an event stream.
func isEventStream(resp *http.Response) bool {
	if resp == nil || resp.StatusCode != http.StatusOK {
		return false
	}
	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return err == nil && mt == "text/event-stream"
}

// cappedBody is a response body that fails with an *http.MaxBytesError past
// its limit. It keeps the error that ended the reading, which tells a body
// that broke off from one that cannot be decoded.
type cappedBody struct {
	io.ReadCloser
	err error
}

// capBody returns body with a limit in bytes. The transport has decompressed
// it by then, so the limit counts what comes out.
func capBody(body io.ReadCloser, limit int64) *cappedBody {
	return &cappedBody{ReadCloser: http.MaxBytesReader(nil, body, limit)}
}

func (b *cappedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}
	return n, err
}
