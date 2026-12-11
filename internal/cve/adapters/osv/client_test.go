package osv

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

const testUA = "ops-copilot/test"

// sleeps records the waits of a Client instead of sleeping.
type sleeps struct {
	mu sync.Mutex
	d  []time.Duration
}

func (s *sleeps) sleep(ctx context.Context, d time.Duration) error {
	s.mu.Lock()
	s.d = append(s.d, d)
	s.mu.Unlock()
	return ctx.Err()
}

func (s *sleeps) got() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.d...)
}

// testClient returns a Client aimed at a test server running h, with a
// recording sleep. Nothing reaches api.osv.dev.
func testClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server, *sleeps) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(testUA)
	c.base = srv.URL
	rec := &sleeps{}
	c.sleep = rec.sleep
	return c, srv, rec
}

// release returns a gate for blocking handlers. The test defers its
// close, which runs before the cleanups that close the servers, so
// httptest.Server.Close never waits on a blocked handler.
func release() chan struct{} { return make(chan struct{}) }

type tPackage struct {
	Name      string `json:"name"`
	Ecosystem string `json:"ecosystem"`
}

type tQuery struct {
	Package   tPackage `json:"package"`
	Version   *string  `json:"version"`
	PageToken string   `json:"page_token"`
}

type tVuln struct {
	ID       string `json:"id"`
	Modified string `json:"modified,omitempty"`
}

type tResult struct {
	Vulns         []tVuln `json:"vulns,omitempty"`
	NextPageToken string  `json:"next_page_token,omitempty"`
}

func writeJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode answer: %v", err)
	}
}

// batchServer answers querybatch with answer and records every batch.
type batchServer struct {
	t       *testing.T
	mu      sync.Mutex
	batches [][]tQuery
	answer  func(q tQuery) tResult
}

func (b *batchServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/querybatch" {
		b.t.Errorf("request %s %s, want POST /v1/querybatch", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
		return
	}
	var body struct {
		Queries []tQuery `json:"queries"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		b.t.Errorf("decode request: %v", err)
	}
	b.mu.Lock()
	b.batches = append(b.batches, body.Queries)
	b.mu.Unlock()
	res := make([]tResult, len(body.Queries))
	for i, q := range body.Queries {
		res[i] = b.answer(q)
	}
	writeJSON(b.t, w, map[string]any{"results": res})
}

func (b *batchServer) sizes() []int {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]int, len(b.batches))
	for i, q := range b.batches {
		out[i] = len(q)
	}
	return out
}

func queries(n int) []cve.Query {
	qs := make([]cve.Query, n)
	for i := range qs {
		qs[i] = cve.Query{Ecosystem: stacks.Npm, Name: fmt.Sprintf("pkg-%04d", i), Version: "1.0." + strconv.Itoa(i)}
	}
	return qs
}

func TestQueryZeroQueriesMakesNoCall(t *testing.T) {
	var calls atomic.Int32
	c, _, _ := testClient(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	got, err := c.Query(context.Background(), nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("Query(nil) = %v, %v; want empty, nil", got, err)
	}
	if calls.Load() != 0 {
		t.Fatalf("calls = %d, want 0", calls.Load())
	}
}

func TestQueryBatchesOf500InInputOrder(t *testing.T) {
	b := &batchServer{t: t, answer: func(q tQuery) tResult {
		return tResult{Vulns: []tVuln{{ID: "GHSA-" + q.Package.Name, Modified: "2026-01-01T00:00:00Z"}}}
	}}
	var headerOnce sync.Once
	c, _, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		headerOnce.Do(func() {
			if got := r.Header.Get("User-Agent"); got != testUA {
				t.Errorf("User-Agent = %q, want %q", got, testUA)
			}
			if got := r.Header.Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", got)
			}
			if got := r.Header.Get("Cookie"); got != "" {
				t.Errorf("Cookie = %q, want none", got)
			}
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("Authorization = %q, want none", got)
			}
		})
		b.handle(w, r)
	})
	qs := queries(1234)
	got, err := c.Query(context.Background(), qs)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if s := b.sizes(); fmt.Sprint(s) != "[500 500 234]" {
		t.Fatalf("batch sizes = %v, want [500 500 234]", s)
	}
	if len(got) != len(qs) {
		t.Fatalf("len(results) = %d, want %d", len(got), len(qs))
	}
	for i, q := range qs {
		if len(got[i]) != 1 || got[i][0] != "GHSA-"+q.Name {
			t.Fatalf("results[%d] = %v, want [GHSA-%s]", i, got[i], q.Name)
		}
	}
	first := b.batches[0][0]
	if first.Package.Name != "pkg-0000" || first.Package.Ecosystem != "npm" || first.Version == nil || *first.Version != "1.0.0" || first.PageToken != "" {
		t.Fatalf("first query = %+v", first)
	}
}

func TestQueryPagesWithTokenInPageOnlyBatch(t *testing.T) {
	b := &batchServer{t: t, answer: func(q tQuery) tResult {
		switch {
		case q.Package.Name == "pkg-0001" && q.PageToken == "":
			return tResult{Vulns: []tVuln{{ID: "GHSA-a"}}, NextPageToken: "tok-1"}
		case q.Package.Name == "pkg-0001" && q.PageToken == "tok-1":
			return tResult{Vulns: []tVuln{{ID: "GHSA-b"}, {ID: "GHSA-a"}}, NextPageToken: "tok-2"}
		case q.Package.Name == "pkg-0001" && q.PageToken == "tok-2":
			return tResult{Vulns: []tVuln{{ID: "PYSEC-c"}}}
		case q.PageToken != "":
			t.Errorf("unexpected token %q for %s", q.PageToken, q.Package.Name)
		}
		return tResult{Vulns: []tVuln{{ID: "GHSA-" + q.Package.Name}}}
	}}
	c, _, _ := testClient(t, b.handle)
	got, err := c.Query(context.Background(), queries(3))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if s := b.sizes(); fmt.Sprint(s) != "[3 1 1]" {
		t.Fatalf("batch sizes = %v, want [3 1 1]", s)
	}
	for i, tok := range []string{"tok-1", "tok-2"} {
		q := b.batches[i+1][0]
		if q.Package.Name != "pkg-0001" || q.PageToken != tok || q.Version == nil || *q.Version != "1.0.1" {
			t.Fatalf("page %d query = %+v", i+2, q)
		}
	}
	want := "[[GHSA-pkg-0000] [GHSA-a GHSA-b PYSEC-c] [GHSA-pkg-0002]]"
	if fmt.Sprint(got) != want {
		t.Fatalf("results = %v, want %s", got, want)
	}
}

func TestQueryPageBatchesHoldAtMost500(t *testing.T) {
	b := &batchServer{t: t, answer: func(q tQuery) tResult {
		if q.PageToken == "" {
			return tResult{Vulns: []tVuln{{ID: "GHSA-1"}}, NextPageToken: "more"}
		}
		return tResult{Vulns: []tVuln{{ID: "GHSA-2"}}}
	}}
	c, _, _ := testClient(t, b.handle)
	got, err := c.Query(context.Background(), queries(700))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if s := b.sizes(); fmt.Sprint(s) != "[500 200 500 200]" {
		t.Fatalf("batch sizes = %v, want [500 200 500 200]", s)
	}
	for i := range got {
		if fmt.Sprint(got[i]) != "[GHSA-1 GHSA-2]" {
			t.Fatalf("results[%d] = %v", i, got[i])
		}
	}
}

func TestQueryEleventhPageFails(t *testing.T) {
	b := &batchServer{t: t, answer: func(tQuery) tResult {
		return tResult{Vulns: []tVuln{{ID: "GHSA-x"}}, NextPageToken: "again"}
	}}
	c, _, _ := testClient(t, b.handle)
	_, err := c.Query(context.Background(), queries(1))
	if err == nil || err.Error() != "osv: querybatch: bad answer" {
		t.Fatalf("err = %v, want osv: querybatch: bad answer", err)
	}
	if n := len(b.sizes()); n != 10 {
		t.Fatalf("requests = %d, want 10", n)
	}
}

func TestQueryResultCountMismatchFails(t *testing.T) {
	for _, n := range []int{0, 2, 4} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			c, _, sl := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(t, w, map[string]any{"results": make([]tResult, n)})
			})
			_, err := c.Query(context.Background(), queries(3))
			if err == nil || err.Error() != "osv: querybatch: bad answer" {
				t.Fatalf("err = %v, want osv: querybatch: bad answer", err)
			}
			if len(sl.got()) != 0 {
				t.Fatalf("retried: sleeps %v", sl.got())
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		c, _, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(t, w, map[string]any{})
		})
		if _, err := c.Query(context.Background(), queries(1)); err == nil || err.Error() != "osv: querybatch: bad answer" {
			t.Fatalf("err = %v, want osv: querybatch: bad answer", err)
		}
	})
}

func TestQueryBadJSONFails(t *testing.T) {
	c, _, sl := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"vulns":[{"id":`)
	})
	_, err := c.Query(context.Background(), queries(1))
	if err == nil || err.Error() != "osv: querybatch: bad answer" {
		t.Fatalf("err = %v, want osv: querybatch: bad answer", err)
	}
	if len(sl.got()) != 0 {
		t.Fatalf("retried: sleeps %v", sl.got())
	}
}

func TestQueryDropsInvalidAndDuplicateIDs(t *testing.T) {
	b := &batchServer{t: t, answer: func(tQuery) tResult {
		return tResult{Vulns: []tVuln{
			{ID: "GHSA-ok"}, {ID: ""}, {ID: "../etc"}, {ID: "-lead"}, {ID: "has space"},
			{ID: strings.Repeat("a", 129)}, {ID: "GHSA-ok"}, {ID: "CVE-2026-0001"}, {ID: "a/b"},
		}}
	}}
	c, _, _ := testClient(t, b.handle)
	got, err := c.Query(context.Background(), queries(1))
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if fmt.Sprint(got) != "[[GHSA-ok CVE-2026-0001]]" {
		t.Fatalf("results = %v", got)
	}
}

func TestQueryRetriesThenSucceeds(t *testing.T) {
	fails := map[string]func(w http.ResponseWriter){
		"429": func(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) },
		"503": func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) },
		"500": func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) },
		"dropped": func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		},
	}
	for name, fail := range fails {
		t.Run(name, func(t *testing.T) {
			b := &batchServer{t: t, answer: func(tQuery) tResult { return tResult{Vulns: []tVuln{{ID: "GHSA-1"}}} }}
			var calls atomic.Int32
			c, _, sl := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) <= 2 {
					fail(w)
					return
				}
				b.handle(w, r)
			})
			got, err := c.Query(context.Background(), queries(1))
			if err != nil {
				t.Fatalf("Query: %v", err)
			}
			if fmt.Sprint(got) != "[[GHSA-1]]" {
				t.Fatalf("results = %v", got)
			}
			if s := fmt.Sprint(sl.got()); s != "[1s 3s]" {
				t.Fatalf("sleeps = %s, want [1s 3s]", s)
			}
			if calls.Load() != 3 {
				t.Fatalf("calls = %d, want 3", calls.Load())
			}
		})
	}
}

func TestQueryThreeFailuresFail(t *testing.T) {
	cases := map[string]struct {
		fail func(w http.ResponseWriter)
		want string
	}{
		"429": {func(w http.ResponseWriter) { w.WriteHeader(http.StatusTooManyRequests) }, "osv: querybatch: status 429"},
		"503": {func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }, "osv: querybatch: status 503"},
		"dropped": {func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}, "osv: querybatch: connection error"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			c, _, sl := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				tc.fail(w)
			})
			_, err := c.Query(context.Background(), queries(1))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %s", err, tc.want)
			}
			if calls.Load() != 3 || fmt.Sprint(sl.got()) != "[1s 3s]" {
				t.Fatalf("calls = %d, sleeps = %v; want 3, [1s 3s]", calls.Load(), sl.got())
			}
		})
	}
}

func TestQueryOtherStatusNotRetried(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusNoContent} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			var calls atomic.Int32
			c, _, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
			})
			_, err := c.Query(context.Background(), queries(1))
			if want := "osv: querybatch: status " + strconv.Itoa(code); err == nil || err.Error() != want {
				t.Fatalf("err = %v, want %s", err, want)
			}
			if calls.Load() != 1 {
				t.Fatalf("calls = %d, want 1", calls.Load())
			}
		})
	}
}

func TestQueryCancelDuringSleepReturnsAtOnce(t *testing.T) {
	var calls atomic.Int32
	c, _, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	_, err := c.Query(ctx, queries(1))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if err.Error() != "osv: querybatch: cancelled" {
		t.Fatalf("err text = %q", err.Error())
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestSleepCtxReturnsAtOnceWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("sleepCtx = %v, want context.Canceled", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("sleepCtx did not return at once")
	}
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("sleepCtx = %v, want nil", err)
	}
}

func TestQueryTooManyPairsStopsBatches(t *testing.T) {
	b := &batchServer{t: t, answer: func(q tQuery) tResult { return tResult{Vulns: []tVuln{{ID: "GHSA-" + q.Package.Name}}} }}
	c, _, _ := testClient(t, b.handle)
	c.maxPairs = 600
	_, err := c.Query(context.Background(), queries(1234))
	if !errors.Is(err, cve.ErrTooManyAdvisories) {
		t.Fatalf("err = %v, want cve.ErrTooManyAdvisories", err)
	}
	if n := len(b.sizes()); n != 2 {
		t.Fatalf("batches sent = %d, want 2", n)
	}
}

func TestQueryExactlyMaxPairsPasses(t *testing.T) {
	b := &batchServer{t: t, answer: func(q tQuery) tResult { return tResult{Vulns: []tVuln{{ID: "GHSA-" + q.Package.Name}}} }}
	c, _, _ := testClient(t, b.handle)
	c.maxPairs = 3
	if _, err := c.Query(context.Background(), queries(3)); err != nil {
		t.Fatalf("Query: %v", err)
	}
}

func TestAnswerTooLarge(t *testing.T) {
	// bigBody is valid JSON of more than n bytes.
	bigBody := func(n int) []byte {
		return []byte(`{"results":[],"id":"x","pad":"` + strings.Repeat("a", n) + `"}`)
	}
	gzipped := func(t *testing.T, w http.ResponseWriter, r *http.Request, body []byte) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Errorf("Accept-Encoding = %q, want the transport's gzip", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		zw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		_, _ = zw.Write(body)
		_ = zw.Close()
	}
	call := func(c *Client, op string) error {
		if op == "querybatch" {
			_, err := c.Query(context.Background(), queries(1))
			return err
		}
		_, _, err := c.Get(context.Background(), "x", nil)
		return err
	}
	for _, tc := range []struct {
		op    string
		limit int
	}{{"querybatch", 32 << 20}, {"vuln", 8 << 20}} {
		t.Run(tc.op+"/gzip-no-length", func(t *testing.T) {
			var calls atomic.Int32
			c, _, sl := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				gzipped(t, w, r, bigBody(tc.limit))
			})
			err := call(c, tc.op)
			if !errors.Is(err, cve.ErrAnswerTooLarge) || err.Error() != "osv: "+tc.op+": answer too large" {
				t.Fatalf("err = %v, want cve.ErrAnswerTooLarge", err)
			}
			if calls.Load() != 1 || len(sl.got()) != 0 {
				t.Fatalf("calls = %d, sleeps = %v; want 1, none", calls.Load(), sl.got())
			}
		})
		t.Run(tc.op+"/declared-length", func(t *testing.T) {
			hold := release()
			defer close(hold)
			c, _, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", strconv.Itoa(tc.limit+1))
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				select { // the body never comes: the client must not wait for it
				case <-r.Context().Done():
				case <-hold:
				}
			})
			done := make(chan error, 1)
			go func() { done <- call(c, tc.op) }()
			select {
			case err := <-done:
				if !errors.Is(err, cve.ErrAnswerTooLarge) {
					t.Fatalf("err = %v, want cve.ErrAnswerTooLarge", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("client read the body of an over-cap declared length")
			}
		})
	}
	t.Run("cap boundary", func(t *testing.T) {
		body := []byte(`{"results":[{}]}`)
		for _, tc := range []struct {
			limit int64
			ok    bool
		}{{int64(len(body)), true}, {int64(len(body)) - 1, false}} {
			c, _, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(body)
			})
			c.batchCap = tc.limit
			_, err := c.Query(context.Background(), queries(1))
			if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, cve.ErrAnswerTooLarge)) {
				t.Fatalf("cap %d: err = %v, want ok %v", tc.limit, err, tc.ok)
			}
		}
	})
	t.Run("trailing bytes past cap", func(t *testing.T) {
		c, _, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"results":[{}]}`+strings.Repeat(" ", 100))
		})
		c.batchCap = 50
		if _, err := c.Query(context.Background(), queries(1)); !errors.Is(err, cve.ErrAnswerTooLarge) {
			t.Fatalf("err = %v, want cve.ErrAnswerTooLarge", err)
		}
	})
}

func TestContentTypeMustBeJSON(t *testing.T) {
	for _, ct := range []string{"text/html", "", "application/jsonx", "text/json"} {
		t.Run(ct, func(t *testing.T) {
			var calls atomic.Int32
			c, _, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", ct)
				_, _ = io.WriteString(w, `{"id":"GHSA-1"}`)
			})
			_, _, err := c.Get(context.Background(), "GHSA-1", nil)
			if err == nil || err.Error() != "osv: vuln: bad content type" {
				t.Fatalf("err = %v, want osv: vuln: bad content type", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("calls = %d, want 1", calls.Load())
			}
		})
	}
	t.Run("charset accepted", func(t *testing.T) {
		c, _, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"id":"GHSA-1"}`)
		})
		if _, ok, err := c.Get(context.Background(), "GHSA-1", nil); err != nil || !ok {
			t.Fatalf("Get = %v, %v", ok, err)
		}
	})
}

func TestGetRequest(t *testing.T) {
	const id = "GHSA-xxxx-yyyy-zzzz"
	c, _, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.EscapedPath() != "/v1/vulns/"+id {
			t.Errorf("request %s %s, want GET /v1/vulns/%s", r.Method, r.URL.EscapedPath(), id)
		}
		if r.Header.Get("User-Agent") != testUA || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("headers = %v", r.Header)
		}
		if r.Header.Get("Content-Type") != "" {
			t.Errorf("GET Content-Type = %q, want none", r.Header.Get("Content-Type"))
		}
		writeJSON(t, w, map[string]any{"id": id, "summary": "s"})
	})
	a, ok, err := c.Get(context.Background(), id, nil)
	if err != nil || !ok || a.ID != id || a.Summary != "s" {
		t.Fatalf("Get = %+v, %v, %v", a, ok, err)
	}
}

func TestGetPathEscapesID(t *testing.T) {
	const id = "GO-2026:0001"
	c, _, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if want := "/v1/vulns/GO-2026:0001"; r.URL.EscapedPath() != want {
			t.Errorf("path = %s, want %s", r.URL.EscapedPath(), want)
		}
		writeJSON(t, w, map[string]any{"id": id})
	})
	if _, ok, err := c.Get(context.Background(), id, nil); err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
}

func TestGetInvalidIDMakesNoRequest(t *testing.T) {
	var calls atomic.Int32
	c, _, _ := testClient(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	for _, id := range []string{"", "../x", "a/b", "a?b", "a%2Fb", "-x", strings.Repeat("a", 129)} {
		a, ok, err := c.Get(context.Background(), id, nil)
		if err != nil || ok || a.ID != "" {
			t.Fatalf("Get(%q) = %+v, %v, %v; want zero, false, nil", id, a, ok, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("calls = %d, want 0", calls.Load())
	}
}

func TestGet404NotRetried(t *testing.T) {
	var calls atomic.Int32
	c, _, sl := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	})
	_, _, err := c.Get(context.Background(), "GHSA-1", nil)
	if err == nil || err.Error() != "osv: vuln: status 404" {
		t.Fatalf("err = %v, want osv: vuln: status 404", err)
	}
	if calls.Load() != 1 || len(sl.got()) != 0 {
		t.Fatalf("calls = %d, sleeps = %v", calls.Load(), sl.got())
	}
}

func TestGetRetries503(t *testing.T) {
	var calls atomic.Int32
	c, _, sl := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) <= 2 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		writeJSON(t, w, map[string]any{"id": "GHSA-1"})
	})
	if _, ok, err := c.Get(context.Background(), "GHSA-1", nil); err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
	if fmt.Sprint(sl.got()) != "[1s 3s]" {
		t.Fatalf("sleeps = %v", sl.got())
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	var followed atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, _ *http.Request) {
		followed.Add(1)
		writeJSON(t, w, map[string]any{"id": "GHSA-1"})
	})
	c, srv, _ := testClient(t, mux.ServeHTTP)
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+"/elsewhere", http.StatusFound)
	})
	_, _, err := c.Get(context.Background(), "GHSA-1", nil)
	if err == nil || err.Error() != "osv: vuln: status 302" {
		t.Fatalf("err = %v, want osv: vuln: status 302", err)
	}
	_, err = c.Query(context.Background(), queries(1))
	if err == nil || err.Error() != "osv: querybatch: status 302" {
		t.Fatalf("err = %v, want osv: querybatch: status 302", err)
	}
	if followed.Load() != 0 {
		t.Fatal("Location was followed")
	}
}

func TestGetOtherIDFails(t *testing.T) {
	c, _, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"id": "GHSA-2"})
	})
	_, _, err := c.Get(context.Background(), "GHSA-1", nil)
	if err == nil || err.Error() != "osv: vuln: bad answer" {
		t.Fatalf("err = %v, want osv: vuln: bad answer", err)
	}
}

func TestGetWithdrawn(t *testing.T) {
	for _, w := range []string{`"2026-01-01T00:00:00Z"`, `"x"`} {
		c, _, _ := testClient(t, func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(rw, `{"id":"GHSA-1","summary":"s","withdrawn":`+w+`}`)
		})
		a, ok, err := c.Get(context.Background(), "GHSA-1", nil)
		if err != nil || ok || a.ID != "" || a.Packages != nil {
			t.Fatalf("withdrawn %s: Get = %+v, %v, %v; want zero, false, nil", w, a, ok, err)
		}
	}
	for _, w := range []string{`null`, `""`} {
		c, _, _ := testClient(t, func(rw http.ResponseWriter, _ *http.Request) {
			rw.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(rw, `{"id":"GHSA-1","withdrawn":`+w+`}`)
		})
		if _, ok, err := c.Get(context.Background(), "GHSA-1", nil); err != nil || !ok {
			t.Fatalf("withdrawn %s: Get = %v, %v; want kept", w, ok, err)
		}
	}
}

func TestGetAtMostFourAtOnce(t *testing.T) {
	hold := release()
	defer close(hold)
	var inFlight, peak atomic.Int32
	c, _, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		select {
		case <-hold:
		case <-time.After(100 * time.Millisecond):
		}
		inFlight.Add(-1)
		writeJSON(t, w, map[string]any{"id": strings.TrimPrefix(r.URL.Path, "/v1/vulns/")})
	})
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			if _, ok, err := c.Get(context.Background(), "GHSA-"+strconv.Itoa(i), nil); err != nil || !ok {
				t.Errorf("Get = %v, %v", ok, err)
			}
		})
	}
	wg.Wait()
	if p := peak.Load(); p > 4 || p < 2 {
		t.Fatalf("peak in flight = %d, want 2..4", p)
	}
}

func TestGetWaitingForSlotHonoursContext(t *testing.T) {
	c, _, _ := testClient(t, func(http.ResponseWriter, *http.Request) { t.Error("request sent") })
	for range maxGets {
		c.gets <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := c.Get(ctx, "GHSA-1", nil)
	if !errors.Is(err, context.Canceled) || err.Error() != "osv: vuln: cancelled" {
		t.Fatalf("err = %v, want osv: vuln: cancelled", err)
	}
}

func TestTimeoutsCoverHeadersAndBody(t *testing.T) {
	t.Run("querybatch headers", func(t *testing.T) {
		hold := release()
		defer close(hold)
		c, _, sl := testClient(t, func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-hold:
			}
		})
		c.batchTimeout = 50 * time.Millisecond
		start := time.Now()
		_, err := c.Query(context.Background(), queries(1))
		if err == nil || err.Error() != "osv: querybatch: timeout" {
			t.Fatalf("err = %v, want osv: querybatch: timeout", err)
		}
		if el := time.Since(start); el > 5*time.Second {
			t.Fatalf("took %v: querybatch did not use batchTimeout", el)
		}
		if fmt.Sprint(sl.got()) != "[1s 3s]" {
			t.Fatalf("sleeps = %v, want [1s 3s]", sl.got())
		}
	})
	t.Run("vuln body", func(t *testing.T) {
		hold := release()
		defer close(hold)
		c, _, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":`)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-hold:
			}
		})
		c.vulnTimeout = 50 * time.Millisecond
		start := time.Now()
		_, _, err := c.Get(context.Background(), "GHSA-1", nil)
		if err == nil || err.Error() != "osv: vuln: timeout" {
			t.Fatalf("err = %v, want osv: vuln: timeout", err)
		}
		if el := time.Since(start); el > 5*time.Second {
			t.Fatalf("took %v: vuln did not use vulnTimeout", el)
		}
	})
}

func TestNewDefaults(t *testing.T) {
	c := New(testUA)
	if c.base != "https://api.osv.dev" || baseURL != "https://api.osv.dev" {
		t.Fatalf("base = %q", c.base)
	}
	if c.batchTimeout != 60*time.Second || c.vulnTimeout != 30*time.Second {
		t.Fatalf("timeouts = %v, %v; want 60s, 30s", c.batchTimeout, c.vulnTimeout)
	}
	if c.batchCap != 32<<20 || c.vulnCap != 8<<20 {
		t.Fatalf("caps = %d, %d", c.batchCap, c.vulnCap)
	}
	if c.maxPairs != cve.MaxPairs || cap(c.gets) != 4 || c.userAgent != testUA || c.sleep == nil {
		t.Fatalf("client = %+v", c)
	}
	if c.client.Jar != nil {
		t.Fatal("client has a cookie jar")
	}
	if c.client.CheckRedirect == nil || !errors.Is(c.client.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
		t.Fatal("CheckRedirect does not stop redirects")
	}
	tr, ok := c.client.Transport.(*http.Transport)
	if !ok || tr == http.DefaultTransport || tr.Proxy == nil || tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatalf("transport = %T, want a clone of the default transport", c.client.Transport)
	}
	if tr.MaxIdleConnsPerHost != maxGets {
		t.Fatalf("MaxIdleConnsPerHost = %d, want %d", tr.MaxIdleConnsPerHost, maxGets)
	}
	if fmt.Sprint(retryDelays) != "[1s 3s]" || batchSize != 500 || maxPages != 10 {
		t.Fatalf("retry delays %v, batch %d, pages %d", retryDelays, batchSize, maxPages)
	}
}

// TestErrorTextHoldsNoURLNameOrID collects every failure's error and
// checks it names neither the server, nor a package, nor an id (ADR 0020
// decision 5).
func TestErrorTextHoldsNoURLNameOrID(t *testing.T) {
	const (
		name = "secret-package-name"
		id   = "GHSA-secret-advisory"
	)
	hold := release()
	defer close(hold)
	handlers := map[string]http.HandlerFunc{
		"status": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) },
		"5xx":    func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"dropped": func(w http.ResponseWriter, _ *http.Request) {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
		},
		"type": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, "<p>"+name+id+"</p>")
		},
		"json": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"`+id+`x","results":"`+name+`"}`)
		},
		"slow": func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-hold:
			}
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://"+name+".example.com/"+id, http.StatusFound)
		},
	}
	for label, h := range handlers {
		c, srv, _ := testClient(t, h)
		c.batchTimeout, c.vulnTimeout = 50*time.Millisecond, 50*time.Millisecond
		_, qerr := c.Query(context.Background(), []cve.Query{{Ecosystem: stacks.Npm, Name: name, Version: "1.0.0"}})
		_, _, gerr := c.Get(context.Background(), id, []cve.PackageKey{{Ecosystem: stacks.Npm, Name: name}})
		for _, err := range []error{qerr, gerr} {
			if err == nil {
				t.Fatalf("%s: no error", label)
			}
			msg := err.Error()
			for _, bad := range []string{srv.URL, "127.0.0.1", "http", name, id, "osv.dev"} {
				if strings.Contains(msg, bad) {
					t.Fatalf("%s: error %q holds %q", label, msg, bad)
				}
			}
		}
	}
}

func TestRequestBodyShape(t *testing.T) {
	var raw []byte
	c, _, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		writeJSON(t, w, map[string]any{"results": []tResult{{}}})
	})
	if _, err := c.Query(context.Background(), []cve.Query{{Ecosystem: stacks.PyPI, Name: "django", Version: "4.2.0"}}); err != nil {
		t.Fatalf("Query: %v", err)
	}
	want := `{"queries":[{"package":{"name":"django","ecosystem":"PyPI"},"version":"4.2.0"}]}`
	if got := string(bytes.TrimSpace(raw)); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestCallerDeadlineNotRetried(t *testing.T) {
	var calls atomic.Int32
	c, _, sl := testClient(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := c.Query(ctx, queries(1))
	if !errors.Is(err, context.DeadlineExceeded) || err.Error() != "osv: querybatch: timeout" {
		t.Fatalf("err = %v, want osv: querybatch: timeout", err)
	}
	if len(sl.got()) != 0 || calls.Load() != 0 {
		t.Fatalf("calls = %d, sleeps = %v; want none", calls.Load(), sl.got())
	}
}
