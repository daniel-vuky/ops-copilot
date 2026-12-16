package mcphttp_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/mcphttp"
)

// TestNoStore checks that every way to start an answer carries
// Cache-Control: no-store, whatever the handler set, and no CORS header.
func TestNoStore(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		write func(t *testing.T, w http.ResponseWriter)
		want  int
	}{
		{name: "write header", want: http.StatusAccepted, write: func(_ *testing.T, w http.ResponseWriter) {
			w.WriteHeader(http.StatusAccepted)
		}},
		{name: "write", want: http.StatusOK, write: func(_ *testing.T, w http.ResponseWriter) {
			_, _ = io.WriteString(w, "{}")
		}},
		{name: "flush", want: http.StatusOK, write: func(t *testing.T, w http.ResponseWriter) {
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush: %v", err)
			}
		}},
		{name: "flusher", want: http.StatusOK, write: func(t *testing.T, w http.ResponseWriter) {
			f, ok := w.(http.Flusher)
			if !ok {
				t.Fatal("the writer is not an http.Flusher")
			}
			f.Flush()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			w := mcphttp.NoStore(rec)
			w.Header().Set("Cache-Control", "max-age=60")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header()["access-control-expose-headers"] = []string{"Mcp-Session-Id"}
			w.Header().Set("X-Other", "kept")
			tt.write(t, w)

			res := rec.Result()
			if res.StatusCode != tt.want {
				t.Errorf("status = %d, want %d", res.StatusCode, tt.want)
			}
			if got := res.Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			for k := range res.Header {
				if strings.HasPrefix(strings.ToLower(k), "access-control-") {
					t.Errorf("the answer carries the CORS header %s", k)
				}
			}
			if res.Header.Get("X-Other") != "kept" {
				t.Error("an unrelated header was lost")
			}
		})
	}
}

// TestNoStoreAfterInformational checks that a 1xx status does not count as
// the final header: the one that follows is fixed too.
func TestNoStoreAfterInformational(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		w := mcphttp.NoStore(rw)
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Cache-Control", "max-age=60")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	res, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if got := res.Header.Get("Cache-Control"); res.StatusCode != http.StatusOK || got != "no-store" {
		t.Errorf("status = %d, Cache-Control = %q; want 200 and no-store", res.StatusCode, got)
	}
}

// TestNoStoreUnwrap checks that http.ResponseController reaches the wrapped
// writer.
func TestNoStoreUnwrap(t *testing.T) {
	t.Parallel()

	rec := httptest.NewRecorder()
	u, ok := mcphttp.NoStore(rec).(interface{ Unwrap() http.ResponseWriter })
	if !ok || u.Unwrap() != http.ResponseWriter(rec) {
		t.Error("the writer does not unwrap to the one it was given")
	}
}
