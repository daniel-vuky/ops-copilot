package zerowire

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/cve"
)

const testUA = "ops-copilot/test"

// testFeed returns a Feed aimed at a test server running h. Nothing
// reaches the real feed.
func testFeed(t *testing.T, h http.HandlerFunc) (*Feed, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	f := New(testUA)
	f.url = srv.URL + "/zero-wire/feed"
	return f, srv
}

// release returns a gate for blocking handlers. The test defers its
// close, which runs before the cleanups that close the servers.
func release() chan struct{} { return make(chan struct{}) }

func fixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/feed.xml")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func serve(body []byte, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(body)
	}
}

func wantFeedError(t *testing.T, err error, outcome, class string) cve.FeedError {
	t.Helper()
	var fe *cve.FeedError
	if !errors.As(err, &fe) {
		t.Fatalf("err = %v (%T), want *cve.FeedError", err, err)
	}
	if fe.Outcome != outcome || fe.Class != class {
		t.Fatalf("outcome %q class %q, want %q %q", fe.Outcome, fe.Class, outcome, class)
	}
	if fe.Error() != "zero wire: "+outcome {
		t.Fatalf("Error() = %q", fe.Error())
	}
	return *fe
}

func TestFetchFixture(t *testing.T) {
	body := fixture(t)
	var calls atomic.Int32
	var bad atomic.Value
	f, _ := testFeed(t, func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		switch {
		case r.Method != http.MethodGet || r.URL.Path != "/zero-wire/feed" || r.URL.RawQuery != "":
			bad.Store("request " + r.Method + " " + r.URL.String())
		case r.Header.Get("User-Agent") != testUA:
			bad.Store("User-Agent " + r.Header.Get("User-Agent"))
		case len(r.Cookies()) != 0 || r.Header.Get("Cookie") != "":
			bad.Store("cookies sent on call " + strconv.Itoa(int(n)))
		case r.Header.Get("Authorization") != "":
			bad.Store("credentials sent")
		}
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc", Path: "/"}) //nolint:gosec // G124: not Secure, so a cookie jar would send it back over plain HTTP
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		_, _ = w.Write(body)
	})
	for range 2 {
		res, err := f.Fetch(context.Background())
		if err != nil {
			t.Fatalf("Fetch: %v", err)
		}
		if res.Kept != 2 || res.Dropped != 3 || res.Pairs != 4 || len(res.Briefings) != 2 {
			t.Fatalf("result %+v", res)
		}
	}
	if v := bad.Load(); v != nil {
		t.Fatal(v)
	}
}

func TestFetchStatus(t *testing.T) {
	for _, code := range []int{http.StatusNoContent, http.StatusNotModified, http.StatusNotFound, http.StatusTooManyRequests, http.StatusInternalServerError} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			f, _ := testFeed(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/rss+xml")
				w.WriteHeader(code)
			})
			_, err := f.Fetch(context.Background())
			wantFeedError(t, err, "status", "")
		})
	}
}

func TestFetchDoesNotFollowRedirects(t *testing.T) {
	body := fixture(t)
	var followed atomic.Int32
	f, _ := testFeed(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			followed.Add(1)
			serve(body, "application/rss+xml")(w, r)
			return
		}
		http.Redirect(w, r, "/moved", http.StatusMovedPermanently)
	})
	_, err := f.Fetch(context.Background())
	wantFeedError(t, err, "status", "")
	if followed.Load() != 0 {
		t.Fatal("the redirect was followed")
	}
}

func TestFetchContentType(t *testing.T) {
	body := fixture(t)
	for _, ct := range []string{"application/rss+xml", "application/rss+xml; charset=utf-8", "application/xml", "text/xml; charset=UTF-8", "Application/RSS+XML"} {
		t.Run("accepts "+ct, func(t *testing.T) {
			f, _ := testFeed(t, serve(body, ct))
			if _, err := f.Fetch(context.Background()); err != nil {
				t.Fatalf("Fetch: %v", err)
			}
		})
	}
	for _, ct := range []string{"text/html", "text/html; charset=utf-8", "application/atom+xml", "application/json", "text/plain", "", "application/rss+xml; charset"} {
		t.Run("refuses "+ct, func(t *testing.T) {
			f, _ := testFeed(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["Content-Type"] = []string{ct}
				_, _ = w.Write(body)
			})
			_, err := f.Fetch(context.Background())
			wantFeedError(t, err, "content_type", "")
		})
	}
}

// padded returns the fixture with white space before </channel> so it is
// exactly n bytes.
func padded(t *testing.T, n int) []byte {
	t.Helper()
	b := fixture(t)
	i := bytes.LastIndex(b, []byte("</channel>"))
	pad := n - len(b)
	if pad < 0 {
		t.Fatalf("fixture longer than %d", n)
	}
	out := make([]byte, 0, n)
	out = append(out, b[:i]...)
	out = append(out, bytes.Repeat([]byte(" "), pad)...)
	return append(out, b[i:]...)
}

func TestFetchSizeCap(t *testing.T) {
	const capBytes = 4 << 20
	t.Run("declared over the cap fails before reading", func(t *testing.T) {
		hold := release()
		defer close(hold)
		f, _ := testFeed(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/rss+xml")
			w.Header().Set("Content-Length", strconv.Itoa(capBytes+1))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<rss>"))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-hold:
			}
		})
		start := time.Now()
		_, err := f.Fetch(context.Background())
		wantFeedError(t, err, "too_large", "")
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("took %v: the body was read", d)
		}
	})
	t.Run("declared at the cap passes", func(t *testing.T) {
		body := padded(t, capBytes)
		f, _ := testFeed(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/rss+xml")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body)
		})
		res, err := f.Fetch(context.Background())
		if err != nil || res.Kept != 2 {
			t.Fatalf("Fetch: %+v, %v", res, err)
		}
	})
	for _, n := range []int{capBytes, capBytes + 1} {
		t.Run("chunked "+strconv.Itoa(n), func(t *testing.T) {
			body := padded(t, n)
			f, _ := testFeed(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/rss+xml")
				for i := 0; i < len(body); i += 64 << 10 {
					_, _ = w.Write(body[i:min(i+64<<10, len(body))])
					w.(http.Flusher).Flush()
				}
			})
			res, err := f.Fetch(context.Background())
			if n == capBytes {
				if err != nil || res.Kept != 2 {
					t.Fatalf("Fetch: %+v, %v", res, err)
				}
				return
			}
			wantFeedError(t, err, "too_large", "")
		})
	}
	t.Run("over the cap after the end of rss", func(t *testing.T) {
		body := append(fixture(t), bytes.Repeat([]byte(" "), capBytes)...)
		f, _ := testFeed(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write(body[:len(body)/2])
			w.(http.Flusher).Flush()
			_, _ = w.Write(body[len(body)/2:])
		})
		_, err := f.Fetch(context.Background())
		wantFeedError(t, err, "too_large", "")
	})
	t.Run("gzip over the cap once decompressed", func(t *testing.T) {
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		_, _ = zw.Write(padded(t, capBytes+1))
		_ = zw.Close()
		f, _ := testFeed(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/rss+xml")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(gz.Len()))
			_, _ = w.Write(gz.Bytes())
		})
		_, err := f.Fetch(context.Background())
		wantFeedError(t, err, "too_large", "")
	})
}

func TestFetchParseOutcomes(t *testing.T) {
	cases := map[string]string{
		"parse":    "<!DOCTYPE rss>" + feedXML(good("a", "CVE-2026-1234").xml()),
		"no_items": feedXML(tItem{title: "bare"}.xml()),
	}
	for outcome, body := range cases {
		t.Run(outcome, func(t *testing.T) {
			f, _ := testFeed(t, serve([]byte(body), "text/xml"))
			res, err := f.Fetch(context.Background())
			fe := wantFeedError(t, err, outcome, "")
			if res.Briefings != nil || res.Kept != 0 {
				t.Fatalf("a failure returned %+v", res)
			}
			if outcome == "no_items" && fe.Dropped != 1 {
				t.Fatalf("counts %+v", fe)
			}
		})
	}
	t.Run("parse failure keeps the counts reached", func(t *testing.T) {
		full := feedXML(good("a", "CVE-2026-1234").xml(), good("b", "CVE-2026-5678").xml())
		f, _ := testFeed(t, serve([]byte(full[:strings.LastIndex(full, "<item>")+8]), "text/xml"))
		res, err := f.Fetch(context.Background())
		fe := wantFeedError(t, err, "parse", "")
		if fe.Kept != 1 || fe.Pairs != 1 || res.Briefings != nil {
			t.Fatalf("counts %+v, result %+v", fe, res)
		}
	})
}

func TestFetchNetworkClasses(t *testing.T) {
	t.Run("timeout before the headers", func(t *testing.T) {
		hold := release()
		defer close(hold)
		f, _ := testFeed(t, func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-hold:
			}
		})
		f.timeout = 50 * time.Millisecond
		_, err := f.Fetch(context.Background())
		wantFeedError(t, err, "network", "timeout")
	})
	t.Run("timeout covers the body", func(t *testing.T) {
		hold := release()
		defer close(hold)
		f, _ := testFeed(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(`<rss version="2.0"><channel>`))
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-hold:
			}
		})
		f.timeout = 50 * time.Millisecond
		_, err := f.Fetch(context.Background())
		wantFeedError(t, err, "network", "timeout")
	})
	t.Run("cancelled context", func(t *testing.T) {
		hold := release()
		defer close(hold)
		started := make(chan struct{})
		f, _ := testFeed(t, func(_ http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-r.Context().Done():
			case <-hold:
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-started
			cancel()
		}()
		_, err := f.Fetch(ctx)
		wantFeedError(t, err, "network", "other")
	})
	t.Run("context cancelled before the call", func(t *testing.T) {
		var calls atomic.Int32
		f, _ := testFeed(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := f.Fetch(ctx)
		wantFeedError(t, err, "network", "other")
		if n := calls.Load(); n != 0 {
			t.Fatalf("server got %d calls, want 0", n)
		}
	})
	t.Run("refused", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		u := srv.URL
		srv.Close()
		f := New(testUA)
		f.url = u + "/zero-wire/feed"
		_, err := f.Fetch(context.Background())
		wantFeedError(t, err, "network", "refused")
	})
	t.Run("tls", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(serve(fixture(t), "application/rss+xml"))
		srv.Config.ErrorLog = log.New(io.Discard, "", 0)
		srv.StartTLS()
		t.Cleanup(srv.Close)
		f := New(testUA)
		f.url = srv.URL + "/zero-wire/feed"
		_, err := f.Fetch(context.Background())
		wantFeedError(t, err, "network", "tls")
	})
	t.Run("short body", func(t *testing.T) {
		f, _ := testFeed(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/rss+xml")
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte(`<rss version="2.0"><channel>`))
		})
		_, err := f.Fetch(context.Background())
		wantFeedError(t, err, "network", "other")
	})
}

func TestNetClass(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancel2 := context.WithTimeout(context.Background(), -time.Second)
	defer cancel2()
	wrap := func(err error) error { return &url.Error{Op: "Get", URL: "https://example.com", Err: err} }
	cases := []struct {
		name      string
		ctx, rctx context.Context
		err       error
		want      string
	}{
		{"dns", live, live, wrap(&net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}), "dns"},
		{"refused", live, live, wrap(&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}), "refused"},
		{"tls unknown authority", live, live, wrap(x509.UnknownAuthorityError{}), "tls"},
		{"tls hostname", live, live, wrap(x509.HostnameError{Host: "example.com"}), "tls"},
		{"tls remote alert", live, live, wrap(&net.OpError{Op: "remote error", Err: errors.New("tls: protocol version not supported")}), "tls"},
		{"tls local alert", live, live, wrap(&net.OpError{Op: "local error", Err: errors.New("tls: handshake failure")}), "tls"},
		{"own deadline", live, expired, wrap(context.DeadlineExceeded), "timeout"},
		{"net timeout", live, live, wrap(timeoutErr{}), "timeout"},
		{"cancelled job", cancelled, cancelled, wrap(context.Canceled), "other"},
		{"cancelled job wins over a dns error", cancelled, cancelled, wrap(&net.DNSError{Err: "x"}), "other"},
		{"anything else", live, live, errors.New("boom"), "other"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := netClass(c.ctx, c.rctx, c.err); got != c.want {
				t.Fatalf("netClass = %q, want %q", got, c.want)
			}
		})
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestNewDefaults(t *testing.T) {
	f := New(testUA)
	if FeedURL != "https://radar.cloudflare.com/zero-wire/feed" || f.url != FeedURL {
		t.Fatalf("url = %q, FeedURL = %q", f.url, FeedURL)
	}
	if f.timeout != 10*time.Second || maxBodyBytes != 4<<20 || f.userAgent != testUA {
		t.Fatalf("feed = %+v, cap %d", f, maxBodyBytes)
	}
	if f.client.Jar != nil || f.client.Timeout != 0 {
		t.Fatal("client has a cookie jar or its own timeout")
	}
	if f.client.CheckRedirect == nil || !errors.Is(f.client.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
		t.Fatal("CheckRedirect does not stop redirects")
	}
	tr, ok := f.client.Transport.(*http.Transport)
	if !ok || tr == http.DefaultTransport || tr.Proxy == nil || tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatalf("transport = %T, want a clone of the default transport", f.client.Transport)
	}
}

// TestErrorTextHoldsNoFeedText checks that no failure's error names the
// server or holds feed text (ADR 0018 decision 12).
func TestErrorTextHoldsNoFeedText(t *testing.T) {
	bodies := []string{
		"<!DOCTYPE secret-slug>",
		feedXML(tItem{title: "secret-title CVE-2026-4242"}.xml()),
		feedXML(good("secret-slug", "CVE-2026-4242").xml())[:300],
	}
	for _, b := range bodies {
		f, srv := testFeed(t, serve([]byte(b), "text/xml"))
		_, err := f.Fetch(context.Background())
		if err == nil {
			t.Fatalf("no error for %q", b)
		}
		msg := fmt.Sprint(err)
		for _, bad := range []string{srv.URL, "127.0.0.1", "secret", "CVE-2026-4242", "zero-wire/feed"} {
			if strings.Contains(msg, bad) {
				t.Fatalf("error %q holds %q", msg, bad)
			}
		}
		if errors.Unwrap(err) != nil {
			t.Fatalf("error %q wraps %v", msg, errors.Unwrap(err))
		}
	}
}
