package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

const (
	// clientName is what the server is told of who asks.
	clientName = "ops-copilot"
	// maxIdleConns is how many sessions run at once: the tool calls of ADR
	// 0021 decision 4 and the list of the refresh loop.
	maxIdleConns = 5
	// maxHeaderBytes caps the headers of an answer; Go allows 10 MiB.
	maxHeaderBytes = 64 << 10
	// closeWait is how long what is sent after a call may take (ADR 0023
	// decision 8).
	closeWait = 2 * time.Second
)

// sdkErrors are the errors that the SDK makes itself with the Go type of a
// JSON-RPC error of the server: the connection is closed or closing, and the
// request was rejected by the transport. The last two are in a package of the
// SDK that cannot be imported, so they are told by their codes.
var sdkErrors = []error{
	mcp.ErrConnectionClosed,
	&jsonrpc.Error{Code: -32004},
	&jsonrpc.Error{Code: -32005},
}

// errPages reports a list that goes on after maxPages.
var errPages = errors.New("mcpclient: too many pages")

// Options configures a Client (ADR 0023 decisions 2 and 8).
type Options struct {
	URL       string        // COMPANY_MCP_URL
	Token     config.Secret // COMPANY_MCP_TOKEN
	UserAgent string        // ops-copilot/<version>
	Version   string        // what the server is told in the handshake
}

// Client calls the company MCP (ADR 0023 decision 8). It implements
// companymcp.Server and is safe for concurrent use. It prints as its type name
// only.
type Client struct {
	client *mcp.Client
	// base is an *http.Transport; only this package's tests change it.
	base http.RoundTripper
	// endpoint and token are pointers, and url is a function, so that fmt, when
	// it reaches a Client by reflection and cannot call String, prints an
	// address. url gives endpoint parsed once, as net/http parses it.
	endpoint, token *string
	url             func() *url.URL
	userAgent       string
	closeWait       time.Duration
}

var _ companymcp.Server = (*Client)(nil)

// New returns a Client for the server of o. Its errors name what is wrong and
// quote no value.
func New(o Options) (*Client, error) {
	token := o.Token.Reveal()
	if token == "" {
		return nil, errors.New("mcpclient: the token is empty")
	}
	u, err := url.Parse(o.URL)
	if err != nil {
		// err quotes the URL: keep none of it.
		return nil, errors.New("mcpclient: the URL cannot be parsed")
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, errors.New("mcpclient: the URL is not https with a host and no user info")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("mcpclient: the URL has a query or a fragment")
	}

	var tr *http.Transport
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	}
	tr.MaxIdleConnsPerHost = maxIdleConns
	tr.MaxResponseHeaderBytes = maxHeaderBytes

	client := mcp.NewClient(&mcp.Implementation{Name: clientName, Version: o.Version}, &mcp.ClientOptions{
		// Not nil, which would announce roots.
		Capabilities:   &mcp.ClientCapabilities{},
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	})
	client.AddSendingMiddleware(uncached)
	return &Client{
		client:    client,
		base:      tr,
		endpoint:  &o.URL,
		token:     &token,
		url:       func() *url.URL { return u },
		userAgent: o.UserAgent,
		closeWait: closeWait,
	}, nil
}

// String returns the type name, so that no field is printed.
func (Client) String() string { return "mcpclient.Client" }

// GoString returns the type name, so that %#v prints no field either.
func (Client) GoString() string { return "mcpclient.Client" }

// uncached makes the SDK ask for every page of tools/list. From a cached page
// whose cursor leads to itself the list inside CallTool would go round for
// ever, with no request that a bound or the end of the context could stop.
func uncached(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		res, err := next(ctx, method, req)
		if page, ok := res.(*mcp.ListToolsResult); ok && page != nil {
			page.TTLMs = 0
		}
		return res, err
	}
}

// ListTools returns every page of the tool list (ADR 0023 decision 4), but for
// the tools that the SDK leaves out.
func (c *Client) ListTools(ctx context.Context) ([]companymcp.ServerTool, error) {
	var listed []*mcp.Tool
	err := c.ask(ctx, func(ctx context.Context, cs *mcp.ClientSession) error {
		cursor := ""
		for range maxPages {
			page, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
			if err != nil {
				return err
			}
			listed = append(listed, page.Tools...)
			if cursor = page.NextCursor; cursor == "" {
				return nil
			}
		}
		return errPages
	})
	if err != nil {
		return nil, err
	}
	return convertTools(listed, *c.token)
}

// CallTool calls the tool name with args, which it sends as they are. The SDK
// may list the tools and send the call once more when the server says that a
// header does not match (ADR 0023 decision 8).
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (companymcp.Answer, error) {
	var result *mcp.CallToolResult
	err := c.ask(ctx, func(ctx context.Context, cs *mcp.ClientSession) (err error) {
		result, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		return err
	})
	if err != nil {
		return companymcp.Answer{}, err
	}
	return convertAnswer(result, *c.token)
}

// ask runs question in a session of its own. It is the package's only way out.
// It returns when ctx ends, or closeWait later at most. Its error is judged:
// nothing of the SDK's is left in it.
func (c *Client) ask(ctx context.Context, question func(context.Context, *mcp.ClientSession) error) error {
	if err := ended(ctx); err != nil {
		return err
	}
	callCtx, stop := context.WithCancel(ctx)
	t := newSessionTransport(callCtx, stop, c)
	defer t.end()

	cs, err := c.client.Connect(callCtx, &mcp.StreamableClientTransport{
		Endpoint: *c.endpoint,
		HTTPClient: &http.Client{
			Transport: t,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		DisableStandaloneSSE: true,
		MaxRetries:           -1, // none; 0 would be 5
		MaxEventSize:         maxAnswerBytes,
	}, nil)
	if err != nil {
		return judge(ctx, err, t.record(), *c.token) // Connect has closed the session
	}
	defer func() {
		// The call is over: end what still runs of it, or the close would wait
		// for it. An error of the close changes nothing.
		stop()
		_ = cs.Close()
	}()
	if err := question(callCtx, cs); err != nil {
		return judge(ctx, err, t.record(), *c.token)
	}
	return nil
}

// judge turns an error of the SDK into one of companymcp's or the context's
// (ADR 0023 decision 8). What the transport recorded for the last request
// decides. err is read only when that got a whole 2xx answer, and then only to
// find a JSON-RPC error of the server.
func judge(ctx context.Context, err error, last exchange, token string) error {
	if ctxErr := ended(ctx); ctxErr != nil {
		return ctxErr
	}
	switch {
	case last.outcome == noAnswer:
		return &companymcp.UnreachableError{}
	case last.outcome == tooLarge:
		return &companymcp.TooLargeError{}
	case last.outcome == overBound:
		return &companymcp.AnswerError{}
	case last.status == http.StatusUnauthorized, last.status == http.StatusForbidden:
		return &companymcp.TokenError{}
	case last.status == http.StatusTooManyRequests:
		return &companymcp.RateLimitError{}
	case !last.ok():
		return &companymcp.StatusError{Code: last.status}
	}
	for _, own := range sdkErrors {
		if errors.Is(err, own) {
			return &companymcp.AnswerError{}
		}
	}
	var refused *jsonrpc.Error
	if !errors.As(err, &refused) {
		return &companymcp.AnswerError{}
	}
	if holdsToken(refused.Message, token) {
		return &companymcp.LeakError{}
	}
	return &companymcp.ServerError{Message: refused.Message}
}

// ended returns the context's error when it has ended. A connection can fail
// at the deadline a moment before the context says so.
func ended(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}
