package mcphttp_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/mcphttp"
)

// maxBody is the body bound of an MCP endpoint (ADR 0014 decision 2).
const maxBody = 64 << 10

// errNet stands for a net error whose text names an address.
var errNet = errors.New("read tcp 127.0.0.1:80: i/o timeout")

// closeRecorder is a request body that records its Close.
type closeRecorder struct {
	io.Reader
	closed bool
}

func (c *closeRecorder) Close() error {
	c.closed = true
	return nil
}

// TestPeekBody checks what passes and what is refused, with the exact
// answer, and that a body that passes is read back whole.
func TestPeekBody(t *testing.T) {
	t.Parallel()

	if mcphttp.MaxBody != maxBody {
		t.Fatalf("MaxBody = %d, want %d", mcphttp.MaxBody, maxBody)
	}
	const (
		batch    = `{"error":{"code":"bad_request","message":"JSON-RPC batches are not accepted"}}`
		stalled  = `{"error":{"code":"bad_request","message":"the request body stopped arriving"}}`
		tooLarge = `{"error":{"code":"too_large","message":"the request body is over 64 KiB"}}`
	)
	stall := func(s string) io.Reader { return io.MultiReader(strings.NewReader(s), iotest.ErrReader(errNet)) }
	tests := []struct {
		name string
		body io.Reader
		// want is what a body that passes reads back as.
		want string
		// wantStatus and wantAnswer are set for a refusal.
		wantStatus int
		wantAnswer string
	}{
		{name: "object", body: strings.NewReader(`{"a":[1]}`), want: `{"a":[1]}`},
		{name: "object after blanks", body: strings.NewReader(" \r\n\t{}"), want: " \r\n\t{}"},
		{name: "object after many blanks", body: strings.NewReader(strings.Repeat(" ", 10_000) + "{}"),
			want: strings.Repeat(" ", 10_000) + "{}"},
		{name: "one byte at a time", body: iotest.OneByteReader(strings.NewReader("  {}")), want: "  {}"},
		{name: "data with EOF", body: iotest.DataErrReader(strings.NewReader("{}")), want: "{}"},
		{name: "not json", body: strings.NewReader("hello ["), want: "hello ["},
		{name: "empty", body: strings.NewReader("")},
		{name: "only blanks", body: strings.NewReader(" \n"), want: " \n"},
		{name: "blanks up to the bound", body: strings.NewReader(strings.Repeat(" ", maxBody)), want: strings.Repeat(" ", maxBody)},
		{name: "blanks over the bound", body: strings.NewReader(strings.Repeat(" ", maxBody+1)),
			wantStatus: http.StatusRequestEntityTooLarge, wantAnswer: tooLarge},
		{name: "batch", body: strings.NewReader("[{}]"), wantStatus: http.StatusBadRequest, wantAnswer: batch},
		{name: "batch after many blanks", body: strings.NewReader(strings.Repeat("\n", 10_000) + "["),
			wantStatus: http.StatusBadRequest, wantAnswer: batch},
		{name: "stalled at once", body: stall(""), wantStatus: http.StatusBadRequest, wantAnswer: stalled},
		{name: "stalled after blanks", body: stall("  "), wantStatus: http.StatusBadRequest, wantAnswer: stalled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			in := &closeRecorder{Reader: tt.body}
			body, ok := mcphttp.PeekBody(rec, in)
			if tt.wantStatus != 0 {
				if ok || body != nil {
					t.Error("the body passed, want a refusal")
				}
				if rec.Code != tt.wantStatus || rec.Body.String() != tt.wantAnswer {
					t.Errorf("answer = %d %s, want %d %s", rec.Code, rec.Body, tt.wantStatus, tt.wantAnswer)
				}
				return
			}
			if !ok {
				t.Fatalf("refused with %d %s, want a pass", rec.Code, rec.Body)
			}
			if rec.Body.Len() != 0 || len(rec.Header()) != 0 {
				t.Errorf("a body that passed wrote %v %s", rec.Header(), rec.Body)
			}
			got, err := io.ReadAll(body)
			if err != nil || string(got) != tt.want {
				t.Errorf("read back %d bytes (%v), want the %d sent", len(got), err, len(tt.want))
			}
			if err := body.Close(); err != nil || !in.closed {
				t.Errorf("Close = %v, request body closed %v; want nil and true", err, in.closed)
			}
		})
	}
}

// TestPeekBodyNil checks that a nil body is an empty one.
func TestPeekBodyNil(t *testing.T) {
	t.Parallel()

	body, ok := mcphttp.PeekBody(httptest.NewRecorder(), nil)
	if !ok {
		t.Fatal("a nil body was refused")
	}
	if got, err := io.ReadAll(body); len(got) != 0 || err != nil {
		t.Errorf("read %q, %v; want nothing", got, err)
	}
}

// TestPeekBodyLaterErrors checks the read errors after the peek: the bound
// stays *http.MaxBytesError, so the SDK answers 413, and any other error is
// the fixed one, without the net error (ADR 0009 §2).
func TestPeekBodyLaterErrors(t *testing.T) {
	t.Parallel()

	t.Run("over the bound", func(t *testing.T) {
		t.Parallel()

		body, ok := mcphttp.PeekBody(httptest.NewRecorder(), io.NopCloser(strings.NewReader("{"+strings.Repeat("a", maxBody))))
		if !ok {
			t.Fatal("refused, want a pass")
		}
		got, err := io.ReadAll(body)
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) || len(got) != maxBody {
			t.Errorf("read %d bytes, %v; want %d and *http.MaxBytesError", len(got), err, maxBody)
		}
	})
	t.Run("stalled", func(t *testing.T) {
		t.Parallel()

		in := io.NopCloser(io.MultiReader(strings.NewReader(`{"a"`), iotest.ErrReader(errNet)))
		body, ok := mcphttp.PeekBody(httptest.NewRecorder(), in)
		if !ok {
			t.Fatal("refused, want a pass")
		}
		got, err := io.ReadAll(body)
		if err == nil || err.Error() != "body stopped arriving" || errors.Is(err, errNet) || string(got) != `{"a"` {
			t.Errorf("read %q, %v; want the bytes sent and the fixed error", got, err)
		}
	})
}
