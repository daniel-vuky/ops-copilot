package nerdgraph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/nrtools"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// The only two GraphQL documents that are sent (ADR 0022 decision 2). Both
// only read. Use them nowhere but as the document argument of Client.send.
const (
	nrqlDocument = `query($account: Int!, $nrql: Nrql!, $timeout: Seconds) {
  actor { account(id: $account) { nrql(query: $nrql, timeout: $timeout) {
    results
    metadata { messages timeWindow { begin end } }
  } } }
}`
	entityDocument = `query($search: String!) {
  actor { entitySearch(query: $search) {
    count
    results { entities {
      guid name entityType domain type accountId reporting
      ... on AlertableEntityOutline { alertSeverity }
    } }
  } }
}`
)

const (
	graphqlPath = "/graphql"
	// maxAccountID is the largest GraphQL Int.
	maxAccountID = 1<<31 - 1
	// maxAnswerBytes caps an answer's body, after transfer decompression.
	maxAnswerBytes = 4 << 20
	// maxIdleConns is how many tool calls run at once (ADR 0021 decision 4).
	maxIdleConns = 4
)

// baseURLs are the only hosts the Client calls, by region (ADR 0022 decisions
// 2 and 8).
var baseURLs = map[string]string{
	"us": "https://api.newrelic.com",
	"eu": "https://api.eu.newrelic.com",
	"jp": "https://api.jp.newrelic.com",
}

// Options configures a Client (ADR 0022 decision 8).
type Options struct {
	Key       config.Secret // the New Relic User API key
	AccountID int64         // the one account NRQL runs on
	Region    string        // "us", "eu" or "jp"
	UserAgent string        // ops-copilot/<version>
}

// Client calls NerdGraph (ADR 0022 decision 2). It implements nrtools.API and
// is safe for concurrent use. It prints as its type name only.
type Client struct {
	client *http.Client
	// key is a pointer so that fmt, when it reaches a Client by reflection and
	// cannot call String, prints an address.
	key       *string
	accountID int64
	userAgent string
	// base is constant in production; only this package's tests change it.
	base string
}

var _ nrtools.API = (*Client)(nil)

// New returns a Client for the account and region of o. Its errors name what
// is wrong and quote no value.
func New(o Options) (*Client, error) {
	key := o.Key.Reveal()
	if key == "" {
		return nil, errors.New("nerdgraph: the key is empty")
	}
	if o.AccountID < 1 || o.AccountID > maxAccountID {
		return nil, errors.New("nerdgraph: the account id is out of range")
	}
	base, ok := baseURLs[o.Region]
	if !ok {
		return nil, errors.New("nerdgraph: the region is unknown")
	}

	var tr *http.Transport
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	}
	tr.MaxIdleConnsPerHost = maxIdleConns
	return &Client{
		client: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		key:       &key,
		accountID: o.AccountID,
		userAgent: o.UserAgent,
		base:      base,
	}, nil
}

// String returns the type name, so that no field is printed.
func (Client) String() string { return "nerdgraph.Client" }

// GoString returns the type name, so that %#v prints no field either.
func (Client) GoString() string { return "nerdgraph.Client" }

// The variables of the two documents.
type (
	nrqlVariables struct {
		Account int64  `json:"account"`
		NRQL    string `json:"nrql"`
		Timeout int    `json:"timeout"` // in seconds
	}
	entityVariables struct {
		Search string `json:"search"`
	}
)

// NRQL runs query on the configured account, with timeout in whole seconds at
// New Relic (ADR 0022 decision 2).
func (c *Client) NRQL(ctx context.Context, query string, timeout time.Duration) (nrtools.NRQLResult, error) {
	data, err := c.send(ctx, nrqlDocument, nrqlVariables{
		Account: c.accountID,
		NRQL:    query,
		Timeout: int(timeout / time.Second),
	})
	if err != nil {
		return nrtools.NRQLResult{}, err
	}
	return decodeNRQL(data)
}

// SearchEntities returns the first page of the entities search finds (ADR
// 0022 decision 2), of every account the key can read.
func (c *Client) SearchEntities(ctx context.Context, search string) (nrtools.EntityPage, error) {
	data, err := c.send(ctx, entityDocument, entityVariables{Search: search})
	if err != nil {
		return nrtools.EntityPage{}, err
	}
	return decodeEntities(data)
}

// document is the type of send's document: the constants convert to it on
// their own, a string variable does not.
type document string

// send posts doc, which is one of the two constants, with its variables, and
// returns the data member of a good answer. It is the package's only way out
// and makes one request.
func (c *Client) send(ctx context.Context, doc document, variables any) (json.RawMessage, error) {
	body, err := json.Marshal(struct {
		Query     document `json:"query"`
		Variables any      `json:"variables"`
	}{doc, variables})
	if err != nil {
		return nil, &nrtools.UnreachableError{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+graphqlPath, bytes.NewReader(body))
	if err != nil {
		return nil, &nrtools.UnreachableError{}
	}
	// No Accept-Encoding: the transport then asks for gzip and decompresses it
	// itself, and the cap below counts what comes out.
	req.Header.Set("API-Key", *c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.client.Do(req)
	if err != nil {
		// err is a *url.Error holding the URL: keep none of it.
		return nil, transportError(ctx)
	}
	// A refused answer's body is closed unread.
	defer func() { _ = resp.Body.Close() }()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests:
		return nil, &nrtools.RateLimitError{}
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, &nrtools.KeyError{}
	default:
		return nil, &nrtools.StatusError{Code: resp.StatusCode}
	}
	if mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return nil, &nrtools.AnswerError{}
	}
	if resp.ContentLength > maxAnswerBytes {
		return nil, &nrtools.TooLargeError{}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if len(raw) > maxAnswerBytes {
		return nil, &nrtools.TooLargeError{}
	}
	if err != nil {
		return nil, transportError(ctx)
	}
	return decodeEnvelope(raw)
}

// transportError reports an exchange that failed: the context's error when it
// has ended, else that New Relic is unreachable. The cause is dropped, since
// it may hold the URL.
func transportError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return &nrtools.UnreachableError{}
}
