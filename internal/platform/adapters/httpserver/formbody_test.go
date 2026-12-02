package httpserver

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

func TestOAuthBodyLimits(t *testing.T) {
	t.Parallel()

	got := OAuthBodyLimits(DefaultBodyBase, DefaultBodyMinRate)
	want := BodyLimits{Base: DefaultBodyBase, MinRate: DefaultBodyMinRate, DrainLimit: 16 << 10, MaxDrains: 0}
	if got.Base != want.Base || got.MinRate != want.MinRate || got.DrainLimit != want.DrainLimit ||
		got.MaxDrains != want.MaxDrains || got.Done != nil {
		t.Errorf("OAuthBodyLimits = %+v, want %+v", got, want)
	}
	if OAuthMaxBody != 16<<10 {
		t.Errorf("OAuthMaxBody = %d, want %d (ADR 0011 §2)", OAuthMaxBody, 16<<10)
	}

	// n is taken as the 16 KiB limit: 30 s + 16 KiB / (128 KiB/s).
	const maxWindow = 30*time.Second + 125*time.Millisecond
	tests := []struct {
		name     string
		declared int64
		want     time.Duration
	}{
		{name: "small body", declared: 1024, want: 30*time.Second + 7812500*time.Nanosecond},
		{name: "at the limit", declared: 16 << 10, want: maxWindow},
		{name: "unknown length", declared: -1, want: maxWindow},
		{name: "over the limit", declared: 16<<10 + 1, want: 30 * time.Second},
		{name: "huge", declared: 1 << 40, want: 30 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := got.bodyWindow(tt.declared)
			if w != tt.want {
				t.Errorf("bodyWindow(%d) = %v, want %v", tt.declared, w, tt.want)
			}
			if w > maxWindow {
				t.Errorf("bodyWindow(%d) = %v, over the 16 KiB window %v", tt.declared, w, maxWindow)
			}
		})
	}
}

// errReader fails every read with err.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

// timeoutError is a net.Error that timed out, as a connection read past its
// deadline reports.
type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

var _ net.Error = timeoutError{}

func TestReadSmallBody(t *testing.T) {
	t.Parallel()

	const limit = 16
	full := strings.Repeat("a", limit)
	tests := []struct {
		name     string
		body     io.Reader
		declared int64 // set when not 0
		want     BodyError
		wantBody string
	}{
		{name: "empty", body: http.NoBody, want: BodyOK, wantBody: ""},
		{name: "at the limit", body: strings.NewReader(full), want: BodyOK, wantBody: full},
		{name: "one byte over", body: strings.NewReader(full + "b"), want: BodyTooLarge},
		{name: "declared over", body: strings.NewReader("x"), declared: limit + 1, want: BodyTooLarge},
		{name: "deadline", body: errReader{fmt.Errorf("read: %w", os.ErrDeadlineExceeded)}, want: BodyStalled},
		{name: "context deadline", body: errReader{context.DeadlineExceeded}, want: BodyStalled},
		{name: "net timeout", body: errReader{timeoutError{}}, want: BodyStalled},
		{name: "other error", body: errReader{errors.New("connection reset")}, want: BodyUnreadable},
		{name: "unexpected EOF", body: errReader{io.ErrUnexpectedEOF}, want: BodyUnreadable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequest(http.MethodPost, "/oauth/test", tt.body)
			if tt.declared != 0 {
				req.ContentLength = tt.declared
			}
			b, got := ReadSmallBody(httptest.NewRecorder(), req, limit)
			if got != tt.want {
				t.Errorf("ReadSmallBody error = %v, want %v", got, tt.want)
			}
			if tt.want == BodyOK && string(b) != tt.wantBody {
				t.Errorf("ReadSmallBody body = %q, want %q", b, tt.wantBody)
			}
			if tt.want != BodyOK && b != nil {
				t.Errorf("ReadSmallBody body = %q, want nil on %v", b, got)
			}
		})
	}
}

func TestBodyErrorString(t *testing.T) {
	t.Parallel()

	for e, want := range map[BodyError]string{
		BodyOK:         "ok",
		BodyTooLarge:   "too_large",
		BodyStalled:    "stalled",
		BodyUnreadable: "unreadable",
		BodyError(99):  "BodyError(99)",
	} {
		if got := e.String(); got != want {
			t.Errorf("BodyError(%d).String() = %q, want %q", int(e), got, want)
		}
	}
}

// formResult is what the /oauth/test stub saw.
type formResult struct {
	err     BodyError
	n       int
	elapsed time.Duration
}

// startOAuthBodyServer serves a real Router on a loopback port with a stub
// POST /oauth/test behind l.Wrap. The stub reads its body with ReadSmallBody
// unless the request has an X-Skip-Read header, reports what it saw, and
// answers in its own format: 200, 413 or 400, or 429 when it skipped the
// read.
func startOAuthBodyServer(t *testing.T, l BodyLimits) (*bodyServer, <-chan formResult) {
	t.Helper()
	bs := &bodyServer{
		reports: make(chan bodyReport, 16),
		drains:  make(chan struct{}, 16),
	}
	results := make(chan formResult, 16)
	l.observe = func(r bodyReport) { bs.reports <- r }
	l.onDrain = func() { bs.drains <- struct{}{} }
	stub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Skip-Read") != "" {
			results <- formResult{}
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		start := time.Now()
		b, berr := ReadSmallBody(w, r, OAuthMaxBody)
		results <- formResult{err: berr, n: len(b), elapsed: time.Since(start)}
		switch berr {
		case BodyOK:
			w.WriteHeader(http.StatusOK)
		case BodyTooLarge:
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	router := NewRouter(logging.New(io.Discard, slog.LevelDebug), nil, nil, nil, nil)
	router.Handle("POST /oauth/test", l.Wrap(stub))
	bs.srv = httptest.NewUnstartedServer(router)
	bs.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	bs.srv.Start()
	t.Cleanup(bs.srv.Close)
	return bs, results
}

// oauthHead returns the head of a POST /oauth/test with extra header lines.
func oauthHead(lines ...string) []byte {
	var b strings.Builder
	b.WriteString("POST /oauth/test HTTP/1.1\r\nHost: test\r\n")
	for _, l := range lines {
		b.WriteString(l + "\r\n")
	}
	b.WriteString("\r\n")
	return []byte(b.String())
}

func TestOAuthBodyLimitsThroughRouter(t *testing.T) {
	t.Parallel()

	const (
		base    = 100 * time.Millisecond
		minRate = 1 << 20
		over    = 17 << 10
	)
	// window(n) = base + n / (1 MiB/s); 16 KiB is 15.625 ms.
	limitWindow := base + 15625*time.Microsecond
	small := bytes.Repeat([]byte("a"), 1024)
	tests := []struct {
		name       string
		request    [][]byte
		stall      bool // the body is left incomplete
		wantErr    BodyError
		wantN      int
		wantStatus int
		want       bodyReport
	}{
		{
			name:       "at the limit",
			request:    [][]byte{oauthHead(fmt.Sprintf("Content-Length: %d", OAuthMaxBody)), bytes.Repeat([]byte("a"), int(OAuthMaxBody))},
			wantErr:    BodyOK,
			wantN:      int(OAuthMaxBody),
			wantStatus: http.StatusOK,
			want:       bodyReport{window: limitWindow, skip: skipEOF},
		},
		{
			name:       "17 KiB declared",
			request:    [][]byte{oauthHead(fmt.Sprintf("Content-Length: %d", over)), bytes.Repeat([]byte("a"), over)},
			wantErr:    BodyTooLarge,
			wantStatus: http.StatusRequestEntityTooLarge,
			// Over the limit, the deadline is Base only.
			want: bodyReport{window: base, skip: skipOverLimit, cut: true},
		},
		{
			name:       "17 KiB chunked",
			request:    [][]byte{oauthHead("Transfer-Encoding: chunked"), chunked(bytes.Repeat([]byte("a"), over), 4<<10)},
			wantErr:    BodyTooLarge,
			wantStatus: http.StatusRequestEntityTooLarge,
			want:       bodyReport{window: limitWindow, skip: skipOverLimit, cut: true},
		},
		{
			name:       "stalled",
			request:    [][]byte{oauthHead("Content-Length: 8192"), small},
			stall:      true,
			wantErr:    BodyStalled,
			wantStatus: http.StatusBadRequest,
			// 8 KiB at 1 MiB/s is 7.8125 ms.
			want: bodyReport{window: base + 7812500*time.Nanosecond, skip: skipReadError, cut: true},
		},
		{
			name:       "refused unread",
			request:    [][]byte{oauthHead("Content-Length: 1024", "X-Skip-Read: 1"), small},
			wantStatus: http.StatusTooManyRequests,
			// A drain would run under 0009; with no slot it never does.
			want: bodyReport{window: base + 976562*time.Nanosecond, skip: skipNoSlot, cut: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bs, results := startOAuthBodyServer(t, OAuthBodyLimits(base, minRate))
			c := bs.dial(t)
			write(t, c, tt.request...)

			var res formResult
			select {
			case res = <-results:
			case <-time.After(bodyWait):
				t.Fatal("the stub did not run")
			}
			if res.err != tt.wantErr || res.n != tt.wantN {
				t.Errorf("stub saw %v with %d bytes, want %v with %d", res.err, res.n, tt.wantErr, tt.wantN)
			}
			if tt.stall && (res.elapsed < tt.want.window/2 || res.elapsed > base+2*time.Second) {
				t.Errorf("stalled read ended after %v, want between %v and %v",
					res.elapsed, tt.want.window/2, base+2*time.Second)
			}
			resp, _ := readResponse(t, bufio.NewReader(c))
			if resp.StatusCode != tt.wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
			}
			rep := bs.report(t)
			checkReport(t, rep, tt.want)
			if rep.drained != 0 {
				t.Errorf("drained %d bytes, want 0", rep.drained)
			}
			select {
			case <-bs.drains:
				t.Error("a drain started (ADR 0011 §2: no drain)")
			default:
			}
		})
	}
}
