package httpserver

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// bodyWait bounds every wait in the body limit tests that is not itself the
// subject of an assertion.
const bodyWait = 10 * time.Second

// refusalJSON is the answer of refuse to every request with a body.
const refusalJSON = `{"error":{"code":"unauthorized","message":"sign in"}}`

// refuse answers a GET with "ok" and every other request with a JSON 401,
// without reading the body, like the /api guard refusing an expired session.
func refuse(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, "ok")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, refusalJSON)
}

// bodyServer is a real TCP server around BodyLimits.Wrap that reports what
// the middleware did with each body.
type bodyServer struct {
	srv      *httptest.Server
	reports  chan bodyReport
	drains   chan struct{}
	returned chan struct{}
}

// startBodyServer serves l.Wrap(h) on a loopback port until the test ends.
func startBodyServer(t *testing.T, l BodyLimits, h http.Handler) *bodyServer {
	t.Helper()
	bs := &bodyServer{
		reports:  make(chan bodyReport, 16),
		drains:   make(chan struct{}, 16),
		returned: make(chan struct{}, 16),
	}
	l.observe = func(r bodyReport) { bs.reports <- r }
	l.onDrain = func() { bs.drains <- struct{}{} }
	wrapped := l.Wrap(h)
	bs.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { bs.returned <- struct{}{} }()
		wrapped.ServeHTTP(w, r)
	}))
	bs.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	bs.srv.Start()
	t.Cleanup(bs.srv.Close)
	return bs
}

// dial opens a raw connection to the server, closed at cleanup.
func (bs *bodyServer) dial(t *testing.T) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", bs.srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.SetDeadline(time.Now().Add(bodyWait)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	return c
}

// report waits for the middleware's report of the next body.
func (bs *bodyServer) report(t *testing.T) bodyReport {
	t.Helper()
	select {
	case r := <-bs.reports:
		return r
	case <-time.After(bodyWait):
		t.Fatal("no body report")
		return bodyReport{}
	}
}

// noReport fails when the middleware reported a body.
func (bs *bodyServer) noReport(t *testing.T) {
	t.Helper()
	select {
	case r := <-bs.reports:
		t.Errorf("unexpected body report %+v", r)
	default:
	}
}

// requestHead returns the head of a request to /api/x with extra header lines.
func requestHead(method string, lines ...string) string {
	var b strings.Builder
	b.WriteString(method + " /api/x HTTP/1.1\r\nHost: test\r\n")
	for _, l := range lines {
		b.WriteString(l + "\r\n")
	}
	b.WriteString("\r\n")
	return b.String()
}

// chunk encodes p as one chunk of a chunked body.
func chunk(p []byte) []byte {
	return append(fmt.Appendf(nil, "%x\r\n", len(p)), append(p, "\r\n"...)...)
}

// lastChunk ends a chunked body.
const lastChunk = "0\r\n\r\n"

// chunked encodes p as a whole chunked body of chunks of at most size bytes.
func chunked(p []byte, size int) []byte {
	var b bytes.Buffer
	for len(p) > 0 {
		n := min(size, len(p))
		b.Write(chunk(p[:n]))
		p = p[n:]
	}
	b.WriteString(lastChunk)
	return b.Bytes()
}

// write writes s to c and fails the test on error.
func write(t *testing.T, c net.Conn, s ...[]byte) {
	t.Helper()
	for _, p := range s {
		if _, err := c.Write(p); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
}

// readResponse reads one response and its whole body from br.
func readResponse(t *testing.T, br *bufio.Reader) (*http.Response, string) {
	t.Helper()
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	_ = resp.Body.Close()
	return resp, string(b)
}

// checkRefusal checks that resp is the JSON 401 of refuse, and whether the
// server closes the connection after it.
func checkRefusal(t *testing.T, resp *http.Response, body string, wantClose bool) {
	t.Helper()
	if resp.StatusCode != http.StatusUnauthorized || body != refusalJSON {
		t.Errorf("response = %d %q, want 401 %q", resp.StatusCode, body, refusalJSON)
	}
	if resp.Close != wantClose {
		t.Errorf("response Close = %v, want %v", resp.Close, wantClose)
	}
}

// checkReuse sends a GET on the same connection and checks its answer.
func checkReuse(t *testing.T, c net.Conn, br *bufio.Reader) {
	t.Helper()
	write(t, c, []byte(requestHead(http.MethodGet)))
	resp, body := readResponse(t, br)
	if resp.StatusCode != http.StatusOK || body != "ok" {
		t.Errorf("second request = %d %q, want 200 \"ok\"", resp.StatusCode, body)
	}
}

// checkReport compares a body report with want.
func checkReport(t *testing.T, got, want bodyReport) {
	t.Helper()
	if got != want {
		t.Errorf("report = %+v, want %+v", got, want)
	}
}

// trickle writes one byte of p, then one more every interval, until stop
// closes or a write fails. It returns a channel closed when it ends.
func trickle(c net.Conn, interval time.Duration, p []byte, stop <-chan struct{}) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			if _, err := c.Write(p); err != nil {
				return
			}
			select {
			case <-stop:
				return
			case <-tick.C:
			}
		}
	}()
	return done
}

func TestBodyLimitsDrainsRefusedBody(t *testing.T) {
	t.Parallel()

	const size = 5 << 20
	body := bytes.Repeat([]byte("a"), size)
	limits := BodyLimits{DrainLimit: 8 << 20, Base: 10 * time.Second, MinRate: 1 << 20, MaxDrains: 2}
	tests := []struct {
		name    string
		head    string
		payload []byte
		window  time.Duration
	}{
		{
			name:    "content-length",
			head:    requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", size)),
			payload: body,
			window:  15 * time.Second,
		},
		{
			name:    "chunked",
			head:    requestHead(http.MethodPost, "Transfer-Encoding: chunked"),
			payload: chunked(body, 32<<10),
			window:  18 * time.Second,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bs := startBodyServer(t, limits, http.HandlerFunc(refuse))
			c := bs.dial(t)
			// The whole body goes out before the answer is read, like a
			// client that does not read while it sends.
			write(t, c, []byte(tt.head), tt.payload)
			br := bufio.NewReader(c)
			resp, got := readResponse(t, br)
			checkRefusal(t, resp, got, false)
			checkReport(t, bs.report(t), bodyReport{window: tt.window, drained: size, complete: true})
			checkReuse(t, c, br)
			bs.noReport(t)
		})
	}
}

func TestBodyLimitsOverLimit(t *testing.T) {
	t.Parallel()

	const limit = 1 << 20
	limits := BodyLimits{DrainLimit: limit, Base: 10 * time.Second, MinRate: 1 << 20, MaxDrains: 2}

	t.Run("chunked", func(t *testing.T) {
		t.Parallel()

		bs := startBodyServer(t, limits, http.HandlerFunc(refuse))
		c := bs.dial(t)
		payload := append([]byte(requestHead(http.MethodPost, "Transfer-Encoding: chunked")),
			chunked(bytes.Repeat([]byte("a"), 4<<20), 32<<10)...)
		wrote := make(chan struct{})
		go func() {
			defer close(wrote)
			_, _ = c.Write(payload) // fails once the server closes
		}()
		resp, got := readResponse(t, bufio.NewReader(c))
		checkRefusal(t, resp, got, true)
		checkReport(t, bs.report(t), bodyReport{
			window:  11 * time.Second,
			drained: limit + 1,
			cut:     true,
		})
		_ = c.Close()
		<-wrote
	})

	t.Run("declared length", func(t *testing.T) {
		t.Parallel()

		bs := startBodyServer(t, limits, http.HandlerFunc(refuse))
		c := bs.dial(t)
		write(t, c, []byte(requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", 2*limit))),
			bytes.Repeat([]byte("a"), 64<<10))
		resp, got := readResponse(t, bufio.NewReader(c))
		checkRefusal(t, resp, got, true)
		// Over the drain limit, the deadline is Base only and no drain runs.
		checkReport(t, bs.report(t), bodyReport{window: 10 * time.Second, skip: skipOverLimit, cut: true})
	})
}

func TestBodyLimitsChunkedOverLimitTrickle(t *testing.T) {
	t.Parallel()

	const (
		limit = 64 << 10
		base  = 100 * time.Millisecond
	)
	// The uncut deadline would be base + limit/MinRate = 4.1 s.
	limits := BodyLimits{DrainLimit: limit, Base: base, MinRate: 16 << 10, MaxDrains: 2}
	bs := startBodyServer(t, limits, http.HandlerFunc(refuse))
	c := bs.dial(t)

	start := time.Now()
	write(t, c, []byte(requestHead(http.MethodPost, "Transfer-Encoding: chunked")),
		chunk(bytes.Repeat([]byte("a"), limit+1024)))
	stop := make(chan struct{})
	trickled := trickle(c, 10*time.Millisecond, chunk([]byte("b")), stop)
	resp, got := readResponse(t, bufio.NewReader(c))
	elapsed := time.Since(start)
	close(stop)
	<-trickled

	checkRefusal(t, resp, got, true)
	if elapsed > 5*base {
		t.Errorf("answer after %v, want within %v", elapsed, 5*base)
	}
	checkReport(t, bs.report(t), bodyReport{
		window:  base + 4*time.Second,
		drained: limit + 1,
		cut:     true,
	})
}

func TestBodyLimitsStalledBody(t *testing.T) {
	t.Parallel()

	const size = 64 << 10
	// window = 100 ms + 64 KiB / (1 MiB/s) = 162.5 ms
	const window = 162500 * time.Microsecond
	type readResult struct {
		err     error
		elapsed time.Duration
	}
	results := make(chan readResult, 1)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		_, err := io.ReadAll(r.Body)
		results <- readResult{err: err, elapsed: time.Since(start)}
		w.WriteHeader(http.StatusBadRequest)
	})
	limits := BodyLimits{DrainLimit: 1 << 20, Base: 100 * time.Millisecond, MinRate: 1 << 20, MaxDrains: 2}
	bs := startBodyServer(t, limits, h)
	c := bs.dial(t)
	write(t, c, []byte(requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", size))),
		bytes.Repeat([]byte("a"), 1024))

	var res readResult
	select {
	case res = <-results:
	case <-time.After(bodyWait):
		t.Fatal("the handler's read did not end")
	}
	if !errors.Is(res.err, os.ErrDeadlineExceeded) {
		t.Errorf("read error = %v, want os.ErrDeadlineExceeded", res.err)
	}
	if res.elapsed < window/2 || res.elapsed > 5*window {
		t.Errorf("read failed after %v, want about %v", res.elapsed, window)
	}
	resp, _ := readResponse(t, bufio.NewReader(c))
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
	checkReport(t, bs.report(t), bodyReport{window: window, skip: skipReadError, cut: true})
}

func TestBodyLimitsSlowSteadyBody(t *testing.T) {
	t.Parallel()

	const (
		base    = 50 * time.Millisecond
		minRate = 64 << 10
		size    = 200 << 10
		piece   = 8 << 10
		// 8 KiB every 15.625 ms is 512 KiB/s, 8 times MinRate; the
		// transfer takes about 390 ms, well over 5 times Base.
		interval = 15625 * time.Microsecond
	)
	type readResult struct {
		n       int
		err     error
		elapsed time.Duration
	}
	results := make(chan readResult, 1)
	h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		start := time.Now()
		b, err := io.ReadAll(r.Body)
		results <- readResult{n: len(b), err: err, elapsed: time.Since(start)}
	})
	limits := BodyLimits{DrainLimit: 1 << 20, Base: base, MinRate: minRate, MaxDrains: 2}
	bs := startBodyServer(t, limits, h)
	c := bs.dial(t)
	write(t, c, []byte(requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", size))))
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for sent := 0; sent < size; sent += piece {
		<-tick.C
		write(t, c, bytes.Repeat([]byte("a"), piece))
	}

	res := <-results
	if res.err != nil || res.n != size {
		t.Errorf("handler read %d bytes, %v; want %d, nil", res.n, res.err, size)
	}
	if res.elapsed < 5*base {
		t.Fatalf("transfer took %v, the test needs at least %v", res.elapsed, 5*base)
	}
	resp, _ := readResponse(t, bufio.NewReader(c))
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	// window = 50 ms + 200 KiB / (64 KiB/s) = 3.175 s
	checkReport(t, bs.report(t), bodyReport{window: base + 3125*time.Millisecond, skip: skipEOF})
}

func TestBodyLimitsNoBodyNoDeadline(t *testing.T) {
	t.Parallel()

	const base = 50 * time.Millisecond
	tests := []struct {
		name string
		head string
	}{
		{name: "GET", head: requestHead(http.MethodGet)},
		{name: "POST with Content-Length 0", head: requestHead(http.MethodPost, "Content-Length: 0")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cancelled := make(chan bool, 1)
			h := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
					cancelled <- true
				case <-time.After(5 * base):
					cancelled <- false
				}
			})
			limits := BodyLimits{DrainLimit: 1 << 20, Base: base, MinRate: 1 << 20, MaxDrains: 2}
			bs := startBodyServer(t, limits, h)
			c := bs.dial(t)
			write(t, c, []byte(tt.head))
			resp, _ := readResponse(t, bufio.NewReader(c))
			if resp.StatusCode != http.StatusOK {
				t.Errorf("status = %d, want 200", resp.StatusCode)
			}
			if <-cancelled {
				t.Error("the handler's context was cancelled")
			}
			bs.noReport(t)
		})
	}
}

func TestBodyLimitsNoDrainCutsDeadline(t *testing.T) {
	t.Parallel()

	const base = 100 * time.Millisecond
	// MaxDrains 0: no slot is ever free. The uncut chunked deadline would be
	// base + 1 MiB / (1 KiB/s) = 1024.1 s.
	limits := BodyLimits{DrainLimit: 1 << 20, Base: base, MinRate: 1 << 10, MaxDrains: 0}
	bs := startBodyServer(t, limits, http.HandlerFunc(refuse))
	c := bs.dial(t)

	start := time.Now()
	write(t, c, []byte(requestHead(http.MethodPost, "Transfer-Encoding: chunked")),
		chunk(bytes.Repeat([]byte("a"), 1024)))
	stop := make(chan struct{})
	trickled := trickle(c, 10*time.Millisecond, chunk([]byte("b")), stop)
	resp, got := readResponse(t, bufio.NewReader(c))
	elapsed := time.Since(start)
	close(stop)
	<-trickled

	checkRefusal(t, resp, got, true)
	if elapsed > 5*base {
		t.Errorf("answer after %v, want within %v", elapsed, 5*base)
	}
	checkReport(t, bs.report(t), bodyReport{window: base + 1024*time.Second, skip: skipNoSlot, cut: true})
}

func TestBodyLimitsTrickleReleasesSlot(t *testing.T) {
	t.Parallel()

	const (
		base = 100 * time.Millisecond
		size = 16 << 10
		// window = 100 ms + 16 KiB / (64 KiB/s), for the request and the drain
		window = 350 * time.Millisecond
	)
	limits := BodyLimits{DrainLimit: 1 << 20, Base: base, MinRate: 64 << 10, MaxDrains: 1}
	bs := startBodyServer(t, limits, http.HandlerFunc(refuse))
	head := []byte(requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", size)))

	// A client trickling far below MinRate holds the only drain until the
	// drain deadline, then the connection closes.
	c := bs.dial(t)
	start := time.Now()
	write(t, c, head, bytes.Repeat([]byte("a"), 1024))
	stop := make(chan struct{})
	trickled := trickle(c, 20*time.Millisecond, []byte("b"), stop)
	select {
	case <-bs.drains:
	case <-time.After(bodyWait):
		t.Fatal("no drain started")
	}

	// While the drain holds the only slot, another refusal is not drained.
	// Its whole body is sent, so net/http reads it and keeps the connection.
	held := bs.dial(t)
	write(t, held, head, bytes.Repeat([]byte("a"), size))
	resp, got := readResponse(t, bufio.NewReader(held))
	checkRefusal(t, resp, got, false)
	checkReport(t, bs.report(t), bodyReport{window: window, skip: skipNoSlot, cut: true})

	resp, got = readResponse(t, bufio.NewReader(c))
	elapsed := time.Since(start)
	close(stop)
	<-trickled

	checkRefusal(t, resp, got, true)
	if elapsed < window-50*time.Millisecond || elapsed > 5*window {
		t.Errorf("answer after %v, want about %v", elapsed, window)
	}
	rep := bs.report(t)
	if rep.drained < 1024 || rep.drained >= size || rep.complete || !rep.cut || rep.skip != skipNone || rep.window != window {
		t.Errorf("report = %+v, want a drain of 1 KiB to 16 KiB that ended early, window %v", rep, window)
	}

	// The slot was released: the next refusal is drained again.
	c2 := bs.dial(t)
	write(t, c2, head, bytes.Repeat([]byte("a"), size))
	br := bufio.NewReader(c2)
	resp, got = readResponse(t, br)
	checkRefusal(t, resp, got, false)
	checkReport(t, bs.report(t), bodyReport{window: window, drained: size, complete: true})
	checkReuse(t, c2, br)
}

func TestBodyLimitsExpectContinue(t *testing.T) {
	t.Parallel()

	const size = 1 << 20
	limits := BodyLimits{DrainLimit: 2 << 20, Base: 10 * time.Second, MinRate: 1 << 20, MaxDrains: 2}
	head := []byte(requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", size), "Expect: 100-continue"))

	t.Run("refused unread", func(t *testing.T) {
		t.Parallel()

		bs := startBodyServer(t, limits, http.HandlerFunc(refuse))
		c := bs.dial(t)
		write(t, c, head) // the body is sent only after 100 Continue
		resp, got := readResponse(t, bufio.NewReader(c))
		checkRefusal(t, resp, got, true)
		checkReport(t, bs.report(t), bodyReport{window: 11 * time.Second, skip: skipExpectContinue, cut: true})
	})

	t.Run("refused after a read", func(t *testing.T) {
		t.Parallel()

		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				var b [1]byte
				_, _ = io.ReadFull(r.Body, b[:]) // sends 100 Continue
			}
			refuse(w, r)
		})
		bs := startBodyServer(t, limits, h)
		c := bs.dial(t)
		write(t, c, head)
		br := bufio.NewReader(c)
		resp, _ := readResponse(t, br)
		if resp.StatusCode != http.StatusContinue {
			t.Fatalf("status = %d, want 100", resp.StatusCode)
		}
		write(t, c, bytes.Repeat([]byte("a"), size))
		resp, got := readResponse(t, br)
		checkRefusal(t, resp, got, false)
		checkReport(t, bs.report(t), bodyReport{window: 11 * time.Second, drained: size - 1, complete: true})
		checkReuse(t, c, br)
	})
}

func TestBodyLimitsSkips(t *testing.T) {
	t.Parallel()

	const size = 64 << 10
	closed := make(chan struct{})
	close(closed)
	limits := BodyLimits{DrainLimit: 1 << 20, Base: 10 * time.Second, MinRate: 1 << 20, MaxDrains: 1}
	// window = 10 s + 64 KiB / (1 MiB/s)
	const window = 10*time.Second + 62500*time.Microsecond
	sized := []byte(requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", size)))
	payload := bytes.Repeat([]byte("a"), size)

	writeN := func(n int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write(bytes.Repeat([]byte("x"), n))
		}
	}
	tests := []struct {
		name       string
		limits     func(BodyLimits) BodyLimits
		handler    http.HandlerFunc
		request    [][]byte
		wantStatus int
		want       bodyReport
	}{
		{
			name: "flushed",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				w.(http.Flusher).Flush()
			},
			request:    [][]byte{sized, payload},
			wantStatus: http.StatusUnauthorized,
			// The answer started: net/http read the body itself.
			want: bodyReport{window: window, skip: skipFlushed},
		},
		{
			name: "flushed through ResponseController",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_ = http.NewResponseController(w).Flush()
			},
			request:    [][]byte{sized, payload},
			wantStatus: http.StatusUnauthorized,
			want:       bodyReport{window: window, skip: skipFlushed},
		},
		{
			name:       "wrote 2049 bytes",
			handler:    writeN(2049),
			request:    [][]byte{sized, payload},
			wantStatus: http.StatusUnauthorized,
			// The answer started: net/http read the body itself.
			want: bodyReport{window: window, skip: skipWritten},
		},
		{
			name:       "wrote 2048 bytes",
			handler:    writeN(2048),
			request:    [][]byte{sized, payload},
			wantStatus: http.StatusUnauthorized,
			// Not drained, but still buffered: the deadline is cut.
			want: bodyReport{window: window, skip: skipWritten, cut: true},
		},
		{
			name:       "wrote 2047 bytes",
			handler:    writeN(2047),
			request:    [][]byte{sized, payload},
			wantStatus: http.StatusUnauthorized,
			want:       bodyReport{window: window, drained: size, complete: true},
		},
		{
			name: "read error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.WriteHeader(http.StatusBadRequest)
			},
			request: [][]byte{
				[]byte(requestHead(http.MethodPost, "Transfer-Encoding: chunked")),
				[]byte("zz\r\n"),
			},
			wantStatus: http.StatusBadRequest,
			want:       bodyReport{window: 11 * time.Second, skip: skipReadError, cut: true},
		},
		{
			name: "closed",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_ = r.Body.Close()
				refuse(w, r)
			},
			request:    [][]byte{sized, payload},
			wantStatus: http.StatusUnauthorized,
			want:       bodyReport{window: window, skip: skipClosed},
		},
		{
			name: "read to the end",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.WriteHeader(http.StatusUnauthorized)
			},
			request:    [][]byte{sized, payload},
			wantStatus: http.StatusUnauthorized,
			want:       bodyReport{window: window, skip: skipEOF},
		},
		{
			name: "read past the drain limit",
			limits: func(l BodyLimits) BodyLimits {
				l.DrainLimit = 32 << 10
				return l
			},
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.CopyN(io.Discard, r.Body, 32<<10+1)
				w.WriteHeader(http.StatusRequestEntityTooLarge)
			},
			request: [][]byte{
				[]byte(requestHead(http.MethodPost, "Transfer-Encoding: chunked")),
				chunked(payload, 8<<10),
			},
			wantStatus: http.StatusRequestEntityTooLarge,
			// window = 10 s + 32 KiB / (1 MiB/s)
			want: bodyReport{window: 10*time.Second + 31250*time.Microsecond, skip: skipOverLimit, cut: true},
		},
		{
			name: "no free slot",
			limits: func(l BodyLimits) BodyLimits {
				l.MaxDrains = 0
				return l
			},
			handler:    refuse,
			request:    [][]byte{sized, payload},
			wantStatus: http.StatusUnauthorized,
			want:       bodyReport{window: window, skip: skipNoSlot, cut: true},
		},
		{
			name: "shutting down",
			limits: func(l BodyLimits) BodyLimits {
				l.Done = closed
				return l
			},
			handler:    refuse,
			request:    [][]byte{sized, payload},
			wantStatus: http.StatusUnauthorized,
			want:       bodyReport{window: window, skip: skipDone, cut: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			l := limits
			if tt.limits != nil {
				l = tt.limits(l)
			}
			bs := startBodyServer(t, l, tt.handler)
			c := bs.dial(t)
			write(t, c, tt.request...)
			resp, _ := readResponse(t, bufio.NewReader(c))
			if resp.StatusCode != tt.wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
			}
			checkReport(t, bs.report(t), tt.want)
		})
	}
}

func TestBodyLimitsPanicNotDrained(t *testing.T) {
	t.Parallel()

	const size = 64 << 10
	limits := BodyLimits{DrainLimit: 1 << 20, Base: 10 * time.Second, MinRate: 1 << 20, MaxDrains: 1}
	bs := startBodyServer(t, limits, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	c := bs.dial(t)
	write(t, c, []byte(requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", size))),
		bytes.Repeat([]byte("a"), size))
	if _, err := http.ReadResponse(bufio.NewReader(c), nil); err == nil {
		t.Error("got a response, want the connection dropped")
	}
	checkReport(t, bs.report(t), bodyReport{window: 10*time.Second + 62500*time.Microsecond, skip: skipPanic, cut: true})
}

func TestBodyLimitsDoneStopsDrain(t *testing.T) {
	t.Parallel()

	const (
		read = 64 << 10
		// 192 KiB stay unread, under the 256 KiB net/http reads itself, so
		// net/http would read on under any deadline left after the drain.
		size = 256 << 10
		// The drain deadline would be 30 s + 192 KiB / (1 MiB/s).
		margin = 5 * time.Second
	)
	done := make(chan struct{})
	limits := BodyLimits{DrainLimit: 1 << 20, Base: 30 * time.Second, MinRate: 1 << 20, MaxDrains: 1, Done: done}
	bs := startBodyServer(t, limits, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.CopyN(io.Discard, r.Body, read)
		refuse(w, r)
	}))
	c := bs.dial(t)
	write(t, c, []byte(requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", size))),
		bytes.Repeat([]byte("a"), read))
	select {
	case <-bs.drains:
	case <-time.After(bodyWait):
		t.Fatal("no drain started")
	}

	start := time.Now()
	close(done)
	shutdown := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), bodyWait)
		defer cancel()
		shutdown <- bs.srv.Config.Shutdown(ctx)
	}()
	resp, got := readResponse(t, bufio.NewReader(c))
	checkRefusal(t, resp, got, true)
	select {
	case <-bs.returned:
	case <-time.After(margin):
		t.Fatal("the middleware did not return")
	}
	select {
	case err := <-shutdown:
		if err != nil {
			t.Errorf("Shutdown = %v", err)
		}
	case <-time.After(margin):
		t.Fatal("Shutdown did not complete")
	}
	if elapsed := time.Since(start); elapsed > margin {
		t.Errorf("Shutdown took %v, want within %v", elapsed, margin)
	}
	checkReport(t, bs.report(t), bodyReport{window: 30*time.Second + 250*time.Millisecond, cut: true})
}

// deadlineWriter is a ResponseWriter that records the read deadlines set
// through http.ResponseController.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *deadlineWriter) SetReadDeadline(t time.Time) error {
	w.deadlines = append(w.deadlines, t)
	return nil
}

// TestBodyLimitsStopAfterDrainEnd checks that a Done closing once the
// drain's read has reached the end of the body sets no deadline: net/http's
// background read has started by then, and a deadline would cancel the
// connection's context.
func TestBodyLimitsStopAfterDrainEnd(t *testing.T) {
	t.Parallel()

	const rest = "the rest of the body"
	w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
	d := &readDeadline{rc: http.NewResponseController(w)}
	body := &countingBody{ReadCloser: io.NopCloser(strings.NewReader(rest))}
	m := &bodyLimiter{limits: BodyLimits{
		DrainLimit: 1 << 20, Base: time.Second, MinRate: 1 << 20,
		// Done closes, and its goroutine stops the drain, right after the
		// drain's last read.
		afterDrainRead: d.stopDrain,
	}}
	n, complete := m.drain(d, int64(len(rest)), body)
	if n != int64(len(rest)) || !complete {
		t.Errorf("drain() = %d, %v, want %d, true", n, complete, len(rest))
	}
	// Only the drain's own deadline was set.
	if len(w.deadlines) != 1 {
		t.Errorf("read deadlines set: %v, want only the drain's", w.deadlines)
	}
}

func TestBodyLimitsRecorder(t *testing.T) {
	t.Parallel()

	limits := BodyLimits{DrainLimit: 1 << 20, Base: 10 * time.Second, MinRate: 1 << 20, MaxDrains: 1}
	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    bodyReport
	}{
		{
			name:    "drained",
			handler: refuse,
			// window = 10 s + 10 B / (1 MiB/s), rounded down to the nanosecond
			want: bodyReport{window: 10*time.Second + 9536*time.Nanosecond, drained: 10, complete: true},
		},
		{
			name: "flushed",
			handler: func(w http.ResponseWriter, r *http.Request) {
				refuse(w, r)
				w.(http.Flusher).Flush()
			},
			want: bodyReport{window: 10*time.Second + 9536*time.Nanosecond, skip: skipFlushed},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var got []bodyReport
			l := limits
			l.observe = func(r bodyReport) { got = append(got, r) }
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/x", strings.NewReader("0123456789"))
			l.Wrap(tt.handler).ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized || rec.Body.String() != refusalJSON {
				t.Errorf("response = %d %q, want 401 %q", rec.Code, rec.Body.String(), refusalJSON)
			}
			if len(got) != 1 {
				t.Fatalf("got %d reports, want 1", len(got))
			}
			checkReport(t, got[0], tt.want)
		})
	}
}

func TestBodyLimitsDeadline(t *testing.T) {
	t.Parallel()

	const mib = 1 << 20
	prod := func(drainLimit int64) BodyLimits {
		return BodyLimits{
			DrainLimit: drainLimit,
			Base:       DefaultBodyBase,
			MinRate:    DefaultBodyMinRate,
			MaxDrains:  DefaultMaxDrains,
		}
	}
	tests := []struct {
		name     string
		limits   BodyLimits
		declared int64
		want     time.Duration
	}{
		// 1 KiB at 128 KiB/s is 7.8125 ms.
		{name: "small body", limits: prod(21 * mib), declared: 1024, want: 30*time.Second + 7812500*time.Nanosecond},
		{name: "default document bound", limits: prod(21 * mib), declared: 21 * mib, want: 198 * time.Second},
		{name: "unknown length", limits: prod(21 * mib), declared: -1, want: 198 * time.Second},
		{name: "declared over the limit", limits: prod(21 * mib), declared: 21*mib + 1, want: 30 * time.Second},
		{name: "document bound at the cap", limits: prod(101 * mib), declared: 101 * mib, want: 838 * time.Second},
		{name: "no drain limit", limits: prod(0), declared: -1, want: 30 * time.Second},
		{name: "saturates", limits: prod(math.MaxInt64 - 1), declared: -1, want: time.Duration(math.MaxInt64)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := tt.limits.bodyWindow(tt.declared); got != tt.want {
				t.Errorf("bodyWindow(%d) = %v, want %v", tt.declared, got, tt.want)
			}
		})
	}
}

func TestBodyLimitsDefaults(t *testing.T) {
	t.Parallel()

	if DefaultBodyBase != 30*time.Second || DefaultBodyMinRate != 128<<10 || DefaultMaxDrains != 16 {
		t.Errorf("defaults = %v, %d, %d; want 30s, %d, 16 (ADR 0009)",
			DefaultBodyBase, DefaultBodyMinRate, DefaultMaxDrains, 128<<10)
	}
}

func TestBodyLimitsWrapPanics(t *testing.T) {
	t.Parallel()

	valid := BodyLimits{DrainLimit: 0, Base: time.Second, MinRate: 1, MaxDrains: 0}
	tests := []struct {
		name   string
		change func(*BodyLimits)
		panics bool
	}{
		{name: "zero drain limit and drains", change: func(*BodyLimits) {}},
		{name: "zero Base", change: func(l *BodyLimits) { l.Base = 0 }, panics: true},
		{name: "negative Base", change: func(l *BodyLimits) { l.Base = -time.Second }, panics: true},
		{name: "zero MinRate", change: func(l *BodyLimits) { l.MinRate = 0 }, panics: true},
		{name: "negative MinRate", change: func(l *BodyLimits) { l.MinRate = -1 }, panics: true},
		{name: "negative DrainLimit", change: func(l *BodyLimits) { l.DrainLimit = -1 }, panics: true},
		{name: "largest DrainLimit", change: func(l *BodyLimits) { l.DrainLimit = math.MaxInt64 }, panics: true},
		{name: "DrainLimit below the largest", change: func(l *BodyLimits) { l.DrainLimit = math.MaxInt64 - 1 }},
		{name: "negative MaxDrains", change: func(l *BodyLimits) { l.MaxDrains = -1 }, panics: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			l := valid
			tt.change(&l)
			defer func() {
				if got := recover() != nil; got != tt.panics {
					t.Errorf("Wrap panicked = %v, want %v", got, tt.panics)
				}
			}()
			l.Wrap(http.NotFoundHandler())
		})
	}
}

func TestBodyLimitsNoCutAfterAnswerStarted(t *testing.T) {
	t.Parallel()

	const (
		base = 50 * time.Millisecond
		size = 1 << 10
	)
	// window = 50 ms + 1 KiB / (1 MiB/s)
	const window = base + 976562*time.Nanosecond
	tests := []struct {
		name  string
		start func(http.ResponseWriter)
		skip  skipReason
	}{
		{name: "flushed", start: func(w http.ResponseWriter) { w.(http.Flusher).Flush() }, skip: skipFlushed},
		{name: "wrote 4096 bytes", start: func(w http.ResponseWriter) {
			_, _ = w.Write(bytes.Repeat([]byte("x"), 4096))
		}, skip: skipWritten},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cancelled := make(chan bool, 1)
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					select {
					case <-r.Context().Done():
						cancelled <- true
					case <-time.After(5 * base):
						cancelled <- false
					}
					return
				}
				// The answer starts without reading the body, so net/http
				// reads the 1 KiB itself, then the handler outlives the
				// first deadline.
				w.WriteHeader(http.StatusUnauthorized)
				tt.start(w)
				time.Sleep(5 * window)
			})
			limits := BodyLimits{DrainLimit: 1 << 20, Base: base, MinRate: 1 << 20, MaxDrains: 1}
			bs := startBodyServer(t, limits, h)
			c := bs.dial(t)
			write(t, c, []byte(requestHead(http.MethodPost, fmt.Sprintf("Content-Length: %d", size))),
				bytes.Repeat([]byte("a"), size))
			br := bufio.NewReader(c)
			resp, _ := readResponse(t, br)
			if resp.StatusCode != http.StatusUnauthorized || resp.Close {
				t.Fatalf("response = %d, Close %v; want 401, Close false", resp.StatusCode, resp.Close)
			}
			checkReport(t, bs.report(t), bodyReport{window: window, skip: tt.skip})

			// The connection was kept: a later request on it must keep a
			// live context.
			write(t, c, []byte(requestHead(http.MethodGet)))
			resp, _ = readResponse(t, br)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("second request status = %d, want 200", resp.StatusCode)
			}
			if <-cancelled {
				t.Error("the second request's context was cancelled")
			}
		})
	}
}
