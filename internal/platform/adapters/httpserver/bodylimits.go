package httpserver

import (
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Production values of BodyLimits (ADR 0009 §2 and §3). Changing them needs a
// new ADR.
const (
	// DefaultBodyBase is the time every request body gets on top of its
	// length at DefaultBodyMinRate.
	DefaultBodyBase = 30 * time.Second
	// DefaultBodyMinRate is the rate in bytes per second a body must sustain.
	DefaultBodyMinRate = 128 << 10
	// DefaultMaxDrains is the most drains of refused bodies that run at once.
	DefaultMaxDrains = 16
)

// responseBufferSize is how many response body bytes net/http buffers before
// it sends the header (bufferBeforeChunkingSize in Go 1.27). A handler that
// wrote fewer and did not flush has sent nothing yet.
const responseBufferSize = 2048

// BodyLimits is the body policy of ADR 0009 for the whole /api tree, wrapped
// outside the /api guard (ADR 0007 §6). It checks no credential and decides
// no answer.
//
// A request with a body (a Content-Length other than 0, or a chunked body)
// gets a read deadline of now + Base + n/MinRate, where n is the declared
// length when it is at most DrainLimit, DrainLimit when the length is
// unknown, and 0 when the declared length is over DrainLimit. net/http clears
// the deadline once the last byte of the body is read. A request without a
// body gets no deadline, since a read deadline would cancel its context while
// its handler runs. A body read that times out fails with an error matching
// os.ErrDeadlineExceeded and also cancels the request context.
//
// When the handler returns without reading the whole body, and the answer
// has not started (no flush, fewer than 2,048 bytes written), the body did
// not fail, the request did not ask for 100 Continue with a body the handler
// never read, neither the declared length nor the bytes read exceed
// DrainLimit, and one of MaxDrains slots is free, the rest of the body is
// read and discarded before net/http sends the answer, so the connection
// survives and a client that sends its whole body before reading gets the
// answer. The drain reads at most DrainLimit minus the bytes read, plus one
// byte, under a deadline of now + Base + remaining/MinRate, and stops at once
// when Done closes. Drained bytes are never kept. When no drain runs, or a
// drain ends before the body, the read deadline is cut to at most now + Base
// (now when Done is closed), and net/http handles the rest of the body as
// usual: it reads at most 256 KiB and closes the connection when more is
// left. A panicking handler is never drained.
//
// An anonymous client can therefore hold one connection and goroutine for at
// most Base + DrainLimit/MinRate while a drain runs (about 198 s with the
// defaults and a 21 MiB DrainLimit), and Base once no drain runs; MaxDrains
// caps the drains, not the held connections.
//
// DrainLimit is not a body limit: each route still bounds its own body. It
// must be the largest body bound of any /api route, since it also sizes the
// deadline: a route accepting a body above it gets only Base for the whole
// body and no drain.
type BodyLimits struct {
	// DrainLimit is the most bytes of a body the deadline accounts for and
	// a drain reads; 0 or more.
	DrainLimit int64
	// Base is the time every body gets on top of its length at MinRate;
	// DefaultBodyBase in production. It must be positive.
	Base time.Duration
	// MinRate is the rate in bytes per second a body must sustain;
	// DefaultBodyMinRate in production. It must be positive.
	MinRate int64
	// MaxDrains is the most drains that run at once; DefaultMaxDrains in
	// production. 0 means no drain ever runs.
	MaxDrains int
	// Done is closed when the server shuts down: drains in flight stop and
	// no new drain starts. nil means never.
	Done <-chan struct{}

	// observe, when set (tests only), receives what the middleware did
	// with each request body.
	observe func(bodyReport)
	// onDrain, when set (tests only), runs when a drain starts.
	onDrain func()
}

// skipReason says why no drain ran for a body.
type skipReason string

// Reasons a body is not drained.
const (
	skipNone           skipReason = ""                // a drain ran
	skipEOF            skipReason = "eof"             // the handler read the whole body
	skipReadError      skipReason = "read_error"      // a read of the body failed
	skipFlushed        skipReason = "flushed"         // the handler flushed the answer
	skipWritten        skipReason = "written"         // the handler wrote enough to send the header
	skipExpectContinue skipReason = "expect_continue" // 100 Continue was asked and never sent
	skipOverLimit      skipReason = "over_limit"      // the declared length or the bytes read exceed DrainLimit
	skipDone           skipReason = "done"            // the server is shutting down
	skipNoSlot         skipReason = "no_slot"         // MaxDrains drains are running
	skipPanic          skipReason = "panic"           // the handler panicked
)

// bodyReport is what the middleware did with one request body, for tests.
type bodyReport struct {
	window   time.Duration // the first read deadline, from the start of the request
	skip     skipReason    // why no drain ran, or skipNone
	drained  int64         // bytes the drain read and discarded
	complete bool          // the drain reached the end of the body
	cut      bool          // the read deadline was cut after the handler
}

// Wrap returns next behind the body policy. It panics when Base or MinRate
// is not positive, or DrainLimit or MaxDrains is negative.
func (l BodyLimits) Wrap(next http.Handler) http.Handler {
	if l.Base <= 0 || l.MinRate <= 0 || l.DrainLimit < 0 || l.MaxDrains < 0 {
		panic(fmt.Sprintf("httpserver: invalid BodyLimits: Base %v, MinRate %d, DrainLimit %d, MaxDrains %d",
			l.Base, l.MinRate, l.DrainLimit, l.MaxDrains))
	}
	return &bodyLimiter{limits: l, next: next, slots: make(chan struct{}, l.MaxDrains)}
}

// bodyWindow returns how long a body of the declared length (-1 when
// unknown) may take to arrive.
func (l BodyLimits) bodyWindow(declared int64) time.Duration {
	switch {
	case declared < 0:
		return l.window(l.DrainLimit)
	case declared > l.DrainLimit:
		return l.Base
	default:
		return l.window(declared)
	}
}

// window returns Base + n/MinRate, exact to the nanosecond and saturated at
// the largest Duration.
func (l BodyLimits) window(n int64) time.Duration {
	const maxDuration = time.Duration(math.MaxInt64)
	n = max(n, 0)
	secs, rest := n/l.MinRate, n%l.MinRate
	if secs >= int64((maxDuration-l.Base)/time.Second) {
		return maxDuration
	}
	// 0 <= rest < MinRate (Wrap checked MinRate > 0), so the 128-bit
	// rest·10⁹ divided by MinRate is below 10⁹: the conversions are exact.
	hi, lo := bits.Mul64(uint64(rest), uint64(time.Second))               // #nosec G115 -- rest >= 0
	frac, _ := bits.Div64(hi, lo, uint64(l.MinRate))                      // #nosec G115 -- MinRate > 0
	return l.Base + time.Duration(secs)*time.Second + time.Duration(frac) // #nosec G115 -- frac < 1e9
}

// bodyLimiter is the handler Wrap returns.
type bodyLimiter struct {
	limits BodyLimits
	next   http.Handler
	slots  chan struct{} // one token per running drain
}

// ServeHTTP sets the read deadline, runs the handler, then drains the body
// or cuts the deadline. The request's Body is replaced in place, so the
// layers outside keep seeing the Pattern the inner handlers set.
func (m *bodyLimiter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength == 0 {
		m.next.ServeHTTP(w, r)
		return
	}
	l := m.limits
	rep := bodyReport{window: l.bodyWindow(r.ContentLength)}
	d := &readDeadline{rc: http.NewResponseController(w)}
	d.set(time.Now().Add(rep.window))
	body := &countingBody{ReadCloser: r.Body}
	r.Body = body
	bw := &bodyWriter{ResponseWriter: w}

	completed := false
	defer func() {
		if !completed {
			// A panic is passing through: never drain, only bound what
			// net/http may still read.
			rep.skip = skipPanic
			rep.cut = m.cut(d, body, r.ContentLength, false)
		}
		if l.observe != nil {
			l.observe(rep)
		}
	}()
	m.next.ServeHTTP(bw, r)
	completed = true

	rep.skip = m.skip(r, body, bw)
	if rep.skip == skipNone {
		select {
		case m.slots <- struct{}{}:
			rep.drained, rep.complete = m.drain(d, r.ContentLength, body)
			<-m.slots
		default:
			rep.skip = skipNoSlot
		}
	}
	if !rep.complete {
		rep.cut = m.cut(d, body, r.ContentLength, rep.skip == skipDone)
	}
}

// skip returns why the body must not be drained, or skipNone.
func (m *bodyLimiter) skip(r *http.Request, body *countingBody, bw *bodyWriter) skipReason {
	l := m.limits
	switch {
	case body.atEOF(r.ContentLength):
		return skipEOF
	case body.err != nil:
		return skipReadError
	case bw.flushed:
		return skipFlushed
	case bw.written >= responseBufferSize:
		return skipWritten
	case !body.called && expectsContinue(r):
		// net/http never asked for the body and closes the connection.
		return skipExpectContinue
	case r.ContentLength > l.DrainLimit || body.n > l.DrainLimit:
		return skipOverLimit
	}
	select {
	case <-l.Done:
		return skipDone
	default:
		return skipNone
	}
}

// drain reads and discards the rest of the body, at most DrainLimit minus
// the bytes read plus one byte, under its own deadline, until the body ends,
// a read fails or Done closes. It reports the bytes discarded and whether
// the body reached its end.
func (m *bodyLimiter) drain(d *readDeadline, declared int64, body *countingBody) (int64, bool) {
	l := m.limits
	remaining := l.DrainLimit - body.n
	if declared > 0 {
		remaining = declared - body.n
	}
	d.set(time.Now().Add(l.window(remaining)))
	if l.onDrain != nil {
		l.onDrain()
	}
	if l.Done != nil {
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			select {
			case <-l.Done:
				d.set(time.Now()) // fails the read in progress at once
			case <-stop:
			}
		})
		defer wg.Wait()
		defer close(stop)
	}
	// Read the wrapped body directly, so body.n keeps counting what the
	// handler read. Errors only end the drain.
	n, err := io.CopyN(io.Discard, body.ReadCloser, l.DrainLimit-body.n+1)
	return n, errors.Is(err, io.EOF)
}

// cut bounds what net/http may still read of a body that is not at its end:
// the read deadline becomes the earlier of the one last set and now + Base,
// or now when stopNow is set. It reports whether it set a deadline.
func (m *bodyLimiter) cut(d *readDeadline, body *countingBody, declared int64, stopNow bool) bool {
	if body.atEOF(declared) {
		// net/http cleared the deadline at the end of the body; setting
		// one now would cancel the request context.
		return false
	}
	limit := time.Now()
	if !stopNow {
		limit = limit.Add(m.limits.Base)
	}
	d.cut(limit)
	return true
}

// expectsContinue reports whether r asked for 100 Continue.
func expectsContinue(r *http.Request) bool {
	for v := range strings.SplitSeq(r.Header.Get("Expect"), ",") {
		if strings.EqualFold(strings.TrimSpace(v), "100-continue") {
			return true
		}
	}
	return false
}

// readDeadline sets the connection's read deadline and remembers the last
// one set.
type readDeadline struct {
	rc   *http.ResponseController
	mu   sync.Mutex
	last time.Time // zero until a deadline was set
}

// set sets the read deadline to t. A writer that cannot set one, such as
// httptest.ResponseRecorder (http.ErrNotSupported), or a closed connection
// leaves nothing to bound, so the error is dropped.
func (d *readDeadline) set(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.setLocked(t)
}

// cut sets the read deadline to the earlier of limit and the last deadline.
func (d *readDeadline) cut(limit time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.last.IsZero() && d.last.Before(limit) {
		limit = d.last
	}
	d.setLocked(limit)
}

// setLocked sets the read deadline; d.mu must be held.
func (d *readDeadline) setLocked(t time.Time) {
	if err := d.rc.SetReadDeadline(t); err != nil {
		return
	}
	d.last = t
}

// countingBody counts the bytes read from a request body and records its end
// and its first failure.
type countingBody struct {
	io.ReadCloser
	n      int64 // bytes read
	called bool  // Read was called, which sends 100 Continue when asked
	eof    bool  // a read returned io.EOF
	err    error // the first read error other than io.EOF
}

// Read reads from the body and records the outcome.
func (b *countingBody) Read(p []byte) (int, error) {
	b.called = true
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	switch {
	case err == nil:
	case errors.Is(err, io.EOF):
		b.eof = true
	case b.err == nil:
		b.err = err
	}
	return n, err
}

// atEOF reports whether the whole body was read.
func (b *countingBody) atEOF(declared int64) bool {
	return b.eof || (declared > 0 && b.n >= declared)
}

// bodyWriter records whether the handler flushed and how many body bytes it
// wrote.
type bodyWriter struct {
	http.ResponseWriter
	written int64
	flushed bool
}

// Write sends the body and counts the bytes written.
func (w *bodyWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.written += int64(n)
	return n, err
}

// Flush sends buffered data to the client, ignoring any error; see FlushError.
func (w *bodyWriter) Flush() {
	_ = w.FlushError()
}

// FlushError records the flush, then sends buffered data to the client and
// returns any error, for http.ResponseController.
func (w *bodyWriter) FlushError() error {
	w.flushed = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap returns the wrapped writer, for http.ResponseController.
func (w *bodyWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
