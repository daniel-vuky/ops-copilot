package googlechat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

const (
	testSpace   = "AAAAtestSpace"
	testKey     = "KEY-SECRET-91c2"
	testToken   = "TOKEN-SECRET-5d0e"
	webhookPath = "/v1/spaces/" + testSpace + "/messages"
	testWebhook = "https://chat.googleapis.com" + webhookPath + "?key=" + testKey + "&token=" + testToken
)

var testBody = []byte(`{"cardsV2":[{"cardId":"n","card":{"header":{"title":"Test <b>"}}}],"fallbackText":"Test"}`)

// rewrite sends every request to the test server, keeping the path and
// query, through the server's own TLS client. It counts the answer bytes
// the Notifier reads.
type rewrite struct {
	base http.RoundTripper
	addr string
	read *atomic.Int64
}

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.URL.Host = r.addr
	out.Host = r.addr
	resp, err := r.base.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	resp.Body = &countingBody{ReadCloser: resp.Body, n: r.read}
	return resp, nil
}

type countingBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// server starts a TLS test server running h and returns a Notifier that
// reaches it, as the port, and the count of answer bytes read.
func server(t *testing.T, h http.HandlerFunc) (notify.Notifier, *httptest.Server, *atomic.Int64) {
	t.Helper()
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	read := new(atomic.Int64)
	n, err := New(config.NewSecret(testWebhook), testSpace, Options{
		Transport: rewrite{base: ts.Client().Transport, addr: ts.Listener.Addr().String(), read: read},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return n, ts, read
}

func send(n notify.Notifier) ([]notify.Refusal, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return n.Send(ctx, notify.Delivery{SendID: 3, Body: testBody})
}

// wantSendError checks err is a *SendError with the given permanence and
// text, and that no form of it holds the webhook, its key or its token.
func wantSendError(t *testing.T, err error, permanent bool, text string) {
	t.Helper()
	var se *notify.SendError
	if !errors.As(err, &se) || se == nil {
		t.Fatalf("error = %#v, want *notify.SendError", err)
	}
	if se.Permanent != permanent {
		t.Errorf("Permanent = %v, want %v (text %q)", se.Permanent, permanent, se.Text)
	}
	if text != "" && se.Text != text {
		t.Errorf("text = %q, want %q", se.Text, text)
	}
	checkSecretFree(t, err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err))
}

func checkSecretFree(t *testing.T, texts ...string) {
	t.Helper()
	for _, s := range texts {
		for _, bad := range []string{testKey, testToken, "googleapis", testSpace, "127.0.0.1", "https"} {
			if strings.Contains(s, bad) {
				t.Errorf("error text %q holds %q", s, bad)
			}
		}
	}
}

func TestSendPostsExactBody(t *testing.T) {
	var got struct {
		method, ctype, path, query string
		body                       []byte
	}
	n, _, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		got.method, got.ctype = r.Method, r.Header.Get("Content-Type")
		got.path, got.query = r.URL.Path, r.URL.RawQuery
		got.body, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"name":"spaces/x/messages/y"}`)
	})

	refused, err := send(n)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if refused != nil {
		t.Errorf("refused = %v, want nil", refused)
	}
	if got.method != http.MethodPost {
		t.Errorf("method = %q", got.method)
	}
	if got.ctype != "application/json; charset=UTF-8" {
		t.Errorf("Content-Type = %q", got.ctype)
	}
	if got.path != webhookPath || got.query != "key="+testKey+"&token="+testToken {
		t.Errorf("URL = %q?%q", got.path, got.query)
	}
	if !bytes.Equal(got.body, testBody) {
		t.Errorf("body = %q, want %q", got.body, testBody)
	}
}

func TestSendStatuses(t *testing.T) {
	tests := []struct {
		status    int
		ok        bool
		permanent bool
	}{
		{200, true, false},
		{204, true, false},
		{400, false, true},
		{403, false, true},
		{404, false, true},
		{408, false, false},
		{429, false, false},
		{500, false, false},
		{503, false, false},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.status), func(t *testing.T) {
			n, _, _ := server(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, testWebhook)
			})
			_, err := send(n)
			if tt.ok {
				if err != nil {
					t.Fatalf("Send: %v", err)
				}
				return
			}
			wantSendError(t, err, tt.permanent, fmt.Sprintf("chat: answered %d", tt.status))
		})
	}
}

func TestSendRedirectNotFollowed(t *testing.T) {
	var followed atomic.Int64
	n, _, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed.Add(1)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	})

	_, err := send(n)
	wantSendError(t, err, true, "chat: answered 302")
	if followed.Load() != 0 {
		t.Error("the redirect was followed")
	}
}

func TestSendTransportError(t *testing.T) {
	n, ts, _ := server(t, func(http.ResponseWriter, *http.Request) {})
	ts.Close()

	_, err := send(n)
	wantSendError(t, err, false, "chat: request failed: connection error")
}

// hang returns a handler that answers nothing until the client goes away
// or the test ends.
// t.Context ends before the cleanups run, so the server's Close does not
// wait on the handler.
func hang(t *testing.T) http.HandlerFunc {
	done := t.Context().Done()
	return func(_ http.ResponseWriter, r *http.Request) {
		// Reading the body lets the server notice the client going away.
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}
}

func TestSendTimeout(t *testing.T) {
	n, _, _ := server(t, hang(t))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := n.Send(ctx, notify.Delivery{Body: testBody})
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Send took %v", d)
	}
	wantSendError(t, err, false, "chat: request failed: timeout")
}

func TestSendCancelled(t *testing.T) {
	n, _, _ := server(t, hang(t))

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err := n.Send(ctx, notify.Delivery{Body: testBody})
	wantSendError(t, err, false, "chat: request failed: cancelled")
}

func TestSendReadsAtMost4KiB(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 1<<20)
	n, _, read := server(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(big)
	})

	if _, err := send(n); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := read.Load(); got > 4<<10 {
		t.Errorf("read %d answer bytes, want at most 4096", got)
	}
}

func TestClientSettings(t *testing.T) {
	n, err := New(config.NewSecret(testWebhook), testSpace, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if n.client.Timeout != 15*time.Second {
		t.Errorf("Timeout = %v, want 15s", n.client.Timeout)
	}
	if n.client.CheckRedirect == nil {
		t.Error("CheckRedirect not set")
	}
	tr, ok := n.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport = %T, want the adapter's own *http.Transport", n.client.Transport)
	}
	if tr.Proxy == nil {
		t.Error("Transport.Proxy is nil, want the proxy from the environment")
	}
	// Clone fills TLSClientConfig with the HTTP/2 NextProtos only; it must
	// change no verification, root or version setting.
	if c := tr.TLSClientConfig; c != nil && (c.InsecureSkipVerify || c.RootCAs != nil ||
		len(c.Certificates) != 0 || c.VerifyPeerCertificate != nil || c.VerifyConnection != nil ||
		c.MinVersion != 0 || c.MaxVersion != 0 || c.ServerName != "") {
		t.Errorf("Transport.TLSClientConfig changes Go's default TLS settings: %+v", c)
	}
	if n.client.Transport == http.DefaultTransport {
		t.Error("Transport is the shared http.DefaultTransport")
	}
}

func TestTargetAndChannel(t *testing.T) {
	n, err := New(config.NewSecret(testWebhook), testSpace, Options{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var p notify.Notifier = n
	if got := p.Target(); got != "space "+testSpace {
		t.Errorf("Target() = %q", got)
	}
	if p.Channel() != notify.Chat {
		t.Errorf("Channel() = %q", p.Channel())
	}
}

func TestNewRefuses(t *testing.T) {
	const invalid = "googlechat: webhook URL invalid"
	tests := []struct {
		name    string
		webhook config.Secret
		space   string
		want    string
	}{
		{"zero webhook", config.Secret{}, testSpace, "googlechat: webhook URL not set"},
		{"empty webhook", config.NewSecret(""), testSpace, "googlechat: webhook URL not set"},
		{"not https", config.NewSecret("http://chat.googleapis.com" + webhookPath + "?key=" + testKey + "&token=" + testToken), testSpace, invalid},
		{"unparsable", config.NewSecret("https://chat.googleapis.com/%zz?key=" + testKey + "&token=" + testToken), testSpace, invalid},
		{"no host", config.NewSecret("https://" + webhookPath + "?key=" + testKey + "&token=" + testToken), testSpace, invalid},
		{"empty space", config.NewSecret(testWebhook), "", "googlechat: space not set"},
		{"other host", config.NewSecret("https://chat.example.com" + webhookPath + "?key=" + testKey + "&token=" + testToken), testSpace, invalid},
		{"look-alike host", config.NewSecret("https://chat.googleapis.com.evil.example" + webhookPath + "?key=" + testKey + "&token=" + testToken), testSpace, invalid},
		// U+017F (long s) case-folds to "s", so EqualFold alone accepts it.
		{"long s host", config.NewSecret("https://chat.googleapi\u017f.com" + webhookPath + "?key=" + testKey + "&token=" + testToken), testSpace, invalid},
		{"other port", config.NewSecret("https://chat.googleapis.com:8443" + webhookPath + "?key=" + testKey + "&token=" + testToken), testSpace, invalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, err := New(tt.webhook, tt.space, Options{})
			if err == nil {
				t.Fatalf("New = %v, nil; want %q", n, tt.want)
			}
			if err.Error() != tt.want {
				t.Errorf("error = %q, want %q", err, tt.want)
			}
			checkSecretFree(t, err.Error(), fmt.Sprintf("%+v", err))
		})
	}
}

func TestNewAcceptsHostIgnoringCase(t *testing.T) {
	for _, raw := range []string{
		"https://CHAT.GoogleAPIs.com" + webhookPath + "?key=" + testKey + "&token=" + testToken,
		"https://chat.googleapis.com:443" + webhookPath + "?key=" + testKey + "&token=" + testToken,
	} {
		if _, err := New(config.NewSecret(raw), testSpace, Options{}); err != nil {
			t.Errorf("New = %v, want nil", err)
		}
	}
}
