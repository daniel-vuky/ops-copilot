package osv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

// The OSV calls of ADR 0020 decision 5.
const (
	// baseURL is the only host the Client calls; it is never configurable.
	baseURL   = "https://api.osv.dev"
	batchPath = "/v1/querybatch"
	vulnPath  = "/v1/vulns/"

	// batchSize is the most queries in one querybatch request.
	batchSize = 500
	// maxPages is the most pages read for one query.
	maxPages = 10
	// maxGets is the most vuln requests in flight at once.
	maxGets = 4

	batchTimeout = 60 * time.Second
	vulnTimeout  = 30 * time.Second
	// maxBatchBytes and maxVulnBytes cap one answer's body, after any
	// transfer decompression.
	maxBatchBytes = 32 << 20
	maxVulnBytes  = 8 << 20
	// maxStatusDrain is how much of a refused answer's body is read so the
	// connection can be reused.
	maxStatusDrain = 4 << 10

	opBatch = "querybatch"
	opVuln  = "vuln"
)

// retryDelays are the waits before the second and third tries of a
// request that met a network error, 429 or 5xx.
var retryDelays = [...]time.Duration{1 * time.Second, 3 * time.Second}

// errOverCap is returned by capReader past its cap; callers report it as
// cve.ErrAnswerTooLarge.
var errOverCap = errors.New("over cap")

// Client queries OSV (ADR 0020 decision 5). It implements cve.Advisories
// and is safe for concurrent use.
type Client struct {
	client    *http.Client
	userAgent string

	// The fields below are constants in production; only this package's
	// tests change them.
	base         string
	sleep        func(ctx context.Context, d time.Duration) error
	batchTimeout time.Duration
	vulnTimeout  time.Duration
	batchCap     int64
	vulnCap      int64
	maxPairs     int

	// gets holds one token per vuln request in flight.
	gets chan struct{}
}

var _ cve.Advisories = (*Client)(nil)

// New returns a Client for https://api.osv.dev that sends userAgent
// (ops-copilot/<version>) as its User-Agent.
func New(userAgent string) *Client {
	var tr *http.Transport
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	}
	// Up to maxGets requests run at once; keep that many idle connections.
	tr.MaxIdleConnsPerHost = maxGets
	return &Client{
		client: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		userAgent:    userAgent,
		base:         baseURL,
		sleep:        sleepCtx,
		batchTimeout: batchTimeout,
		vulnTimeout:  vulnTimeout,
		batchCap:     maxBatchBytes,
		vulnCap:      maxVulnBytes,
		maxPairs:     cve.MaxPairs,
		gets:         make(chan struct{}, maxGets),
	}
}

// sleepCtx waits d, or returns ctx's error as soon as ctx is done.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// The querybatch request and answer; nothing else is decoded.
type (
	batchRequest struct {
		Queries []batchQuery `json:"queries"`
	}
	batchQuery struct {
		Package   batchPackage `json:"package"`
		Version   string       `json:"version"`
		PageToken string       `json:"page_token,omitempty"`
	}
	batchPackage struct {
		Name      string `json:"name"`
		Ecosystem string `json:"ecosystem"`
	}
	batchAnswer struct {
		Results []batchResult `json:"results"`
	}
	batchResult struct {
		Vulns []struct {
			ID string `json:"id"`
		} `json:"vulns"`
		NextPageToken string `json:"next_page_token"`
	}
)

// page is one query to send: its index in Query's input, its page token
// ("" for the first page) and its page number.
type page struct {
	index int
	token string
	n     int
}

// Query returns, per query and in the order of qs, the distinct valid
// advisory ids OSV returned (ADR 0020 decision 5). It sends the queries in
// batches of at most 500, then the queries that answered a page token in
// page-only batches, at most 10 pages per query.
func (c *Client) Query(ctx context.Context, qs []cve.Query) ([][]string, error) {
	out := make([][]string, len(qs))
	if len(qs) == 0 {
		return out, nil
	}
	todo := make([]page, len(qs))
	for i := range qs {
		todo[i] = page{index: i, n: 1}
	}
	pairs := 0
	for len(todo) > 0 {
		var next []page
		for start := 0; start < len(todo); start += batchSize {
			chunk := todo[start:min(start+batchSize, len(todo))]
			results, err := c.batch(ctx, qs, chunk)
			if err != nil {
				return nil, err
			}
			for i, r := range results {
				p := chunk[i]
				if pairs, err = c.keepIDs(out, p.index, r, pairs); err != nil {
					return nil, err
				}
				if r.NextPageToken != "" {
					if p.n == maxPages {
						return nil, fail(opBatch, "bad answer", nil)
					}
					next = append(next, page{index: p.index, token: r.NextPageToken, n: p.n + 1})
				}
			}
		}
		todo = next
	}
	return out, nil
}

// keepIDs appends to out[i] the valid ids of r it does not hold yet and
// returns the running count of kept pairs, failing once it passes
// maxPairs.
func (c *Client) keepIDs(out [][]string, i int, r batchResult, pairs int) (int, error) {
	if len(r.Vulns) == 0 {
		return pairs, nil
	}
	seen := make(map[string]struct{}, len(out[i])+len(r.Vulns))
	for _, id := range out[i] {
		seen[id] = struct{}{}
	}
	for _, v := range r.Vulns {
		if !cve.ValidID(v.ID) {
			continue
		}
		if _, dup := seen[v.ID]; dup {
			continue
		}
		seen[v.ID] = struct{}{}
		out[i] = append(out[i], v.ID)
		if pairs++; pairs > c.maxPairs {
			return pairs, fail(opBatch, "too many advisories", cve.ErrTooManyAdvisories)
		}
	}
	return pairs, nil
}

// batch sends one querybatch request for chunk and returns its results,
// exactly one per query.
func (c *Client) batch(ctx context.Context, qs []cve.Query, chunk []page) ([]batchResult, error) {
	req := batchRequest{Queries: make([]batchQuery, len(chunk))}
	for i, p := range chunk {
		q := qs[p.index]
		req.Queries[i] = batchQuery{
			Package:   batchPackage{Name: q.Name, Ecosystem: string(q.Ecosystem)},
			Version:   q.Version,
			PageToken: p.token,
		}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fail(opBatch, "invalid request", nil)
	}
	ans, err := send[batchAnswer](ctx, c, opBatch, http.MethodPost, c.base+batchPath, body, c.batchTimeout, c.batchCap)
	if err != nil {
		return nil, err
	}
	if len(ans.Results) != len(chunk) {
		return nil, fail(opBatch, "bad answer", nil)
	}
	return ans.Results, nil
}

// Get reads advisory id and keeps what ADR 0020 decision 6 says, for each
// of pkgs. An id failing cve.ValidID makes no request and, like a
// withdrawn record, gives false. At most maxGets run at once.
func (c *Client) Get(ctx context.Context, id string, pkgs []cve.PackageKey) (cve.Advisory, bool, error) {
	if !cve.ValidID(id) {
		return cve.Advisory{}, false, nil
	}
	select {
	case c.gets <- struct{}{}:
	case <-ctx.Done():
		return cve.Advisory{}, false, ctxError(opVuln, ctx.Err())
	}
	defer func() { <-c.gets }()

	rec, err := send[record](ctx, c, opVuln, http.MethodGet, c.base+vulnPath+url.PathEscape(id), nil, c.vulnTimeout, c.vulnCap)
	if err != nil {
		return cve.Advisory{}, false, err
	}
	if rec.ID != id {
		return cve.Advisory{}, false, fail(opVuln, "bad answer", nil)
	}
	if rec.withdrawn() {
		return cve.Advisory{}, false, nil
	}
	return keep(rec, pkgs), true, nil
}

// send makes one request, retrying a network error, 429 or 5xx up to
// twice after retryDelays, and decodes a good answer into a T.
func send[T any](ctx context.Context, c *Client, op, method, target string, body []byte, timeout time.Duration, limit int64) (T, error) {
	var zero T
	for try := 0; ; try++ {
		v, retry, err := try1[T](ctx, c, op, method, target, body, timeout, limit)
		if err == nil {
			return v, nil
		}
		if cerr := ctx.Err(); cerr != nil {
			return zero, ctxError(op, cerr)
		}
		if !retry || try == len(retryDelays) {
			return zero, err
		}
		if serr := c.sleep(ctx, retryDelays[try]); serr != nil {
			if cerr := ctx.Err(); cerr != nil {
				serr = cerr
			}
			return zero, ctxError(op, serr)
		}
	}
}

// try1 makes one request under its own timeout, which covers the body. It
// reports whether a failure may be retried.
func try1[T any](ctx context.Context, c *Client, op, method, target string, body []byte, timeout time.Duration, limit int64) (T, bool, error) {
	var v T
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(rctx, method, target, rd)
	if err != nil {
		return v, false, fail(op, "invalid request", nil)
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		// err is a *url.Error holding the URL: keep none of it.
		return v, true, netError(rctx, op, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if code := resp.StatusCode; code != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxStatusDrain))
		retry := code == http.StatusTooManyRequests || code >= 500 && code < 600
		return v, retry, fail(op, "status "+strconv.Itoa(code), nil)
	}
	if mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return v, false, fail(op, "bad content type", nil)
	}
	if resp.ContentLength > limit {
		return v, false, fail(op, "answer too large", cve.ErrAnswerTooLarge)
	}
	cr := &capReader{r: resp.Body, left: limit}
	err = json.NewDecoder(cr).Decode(&v)
	if err == nil {
		// The rest of the body is read and discarded within the cap.
		_, err = io.Copy(io.Discard, cr)
	}
	switch {
	case err == nil:
		return v, false, nil
	case cr.over:
		return v, false, fail(op, "answer too large", cve.ErrAnswerTooLarge)
	case cr.err != nil:
		return v, true, netError(rctx, op, cr.err)
	default:
		return v, false, fail(op, "bad answer", nil)
	}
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

// osvError is an error of fixed text that may wrap a sentinel or a
// context error (ADR 0020 decision 5).
type osvError struct {
	text  string
	cause error
}

func (e *osvError) Error() string { return e.text }
func (e *osvError) Unwrap() error { return e.cause }

// fail returns "osv: <op>: <what>", wrapping cause.
func fail(op, what string, cause error) error {
	return &osvError{text: "osv: " + op + ": " + what, cause: cause}
}

// ctxError reports the caller's context ending: cancelled, or timeout
// past its deadline. It wraps err for errors.Is.
func ctxError(op string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fail(op, "timeout", err)
	}
	return fail(op, "cancelled", err)
}

// netError reports a failed exchange whose caller context is still live:
// timeout when the request's own deadline passed or err is a network
// timeout, else connection error. err is never kept: it may hold the URL.
func netError(rctx context.Context, op string, err error) error {
	var ne net.Error
	if errors.Is(rctx.Err(), context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
		return fail(op, "timeout", nil)
	}
	return fail(op, "connection error", nil)
}
