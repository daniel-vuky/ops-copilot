package anthropicapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

const testUserAgent = "ops-copilot/test"

func newTestClient(f *fakeAPI) *client { return newClient(testKey, testUserAgent, f.URL) }

func testParams() anthropic.MessageNewParams {
	return anthropic.MessageNewParams{
		Model:     "claude-test",
		MaxTokens: 100,
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock("hello"))},
	}
}

func ignoreText(string) {}

// asFailure returns err as the *failure that ask promises.
func asFailure(t *testing.T, err error) *failure {
	t.Helper()
	fail, ok := err.(*failure) //nolint:errorlint // ask promises the type itself, not one that wraps it
	if !ok || fail == nil {
		t.Fatalf("ask gave %T (%v), want a *failure", err, err)
	}
	return fail
}

// sampledProvider is a tracer provider whose spans carry a sampled context.
type sampledProvider struct{ noop.TracerProvider }

func (sampledProvider) Tracer(string, ...trace.TracerOption) trace.Tracer { return sampledTracer{} }

type sampledTracer struct{ noop.Tracer }

func (sampledTracer) Start(ctx context.Context, _ string, _ ...trace.SpanStartOption) (context.Context, trace.Span) {
	ctx = trace.ContextWithSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{1},
		SpanID:     trace.SpanID{1},
		TraceFlags: trace.FlagsSampled,
	}))
	return ctx, trace.SpanFromContext(ctx)
}

// TestAskRequest is not parallel: it registers OpenTelemetry's globals, which
// cannot be put back, for the rest of the package's tests.
func TestAskRequest(t *testing.T) {
	otel.SetTracerProvider(sampledProvider{})
	otel.SetTextMapPropagator(propagation.TraceContext{})

	f := newFakeAPI(t)
	f.Play(fakeAnswer{Blocks: []fakeBlock{textBlock("hi")}, Stop: "end_turn"}.Reply(""))
	if _, err := newTestClient(f).ask(t.Context(), testParams(), ignoreText); err != nil {
		t.Fatalf("ask: %v", err)
	}

	reqs := f.Requests()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	req := reqs[0]
	if req.Path != "/v1/messages" {
		t.Errorf("path = %q", req.Path)
	}
	if got := req.Header.Values("Authorization"); len(got) != 1 || got[0] != "Bearer "+testKey {
		t.Errorf("Authorization = %q", got)
	}
	if got := req.Header.Values("User-Agent"); len(got) != 1 || got[0] != testUserAgent {
		t.Errorf("User-Agent = %q", got)
	}
	for _, name := range []string{"anthropic-beta", "traceparent"} {
		if got := req.Header.Values(name); len(got) != 0 {
			t.Errorf("%s = %q, want none", name, got)
		}
	}
	if !bytes.Contains(req.Body, []byte(`"stream":true`)) {
		t.Errorf("the body does not ask for a stream: %s", req.Body)
	}
}

// TestAskIgnoresTheEnvironment is not parallel: it sets the environment.
func TestAskIgnoresTheEnvironment(t *testing.T) {
	ask := func() apiRequest {
		t.Helper()
		f := newFakeAPI(t)
		f.Play(fakeAnswer{Blocks: []fakeBlock{textBlock("hi")}, Stop: "end_turn"}.Reply(""))
		if _, err := newTestClient(f).ask(t.Context(), testParams(), ignoreText); err != nil {
			t.Fatalf("ask: %v", err)
		}
		reqs := f.Requests()
		if len(reqs) != 1 {
			t.Fatalf("got %d requests, want 1", len(reqs))
		}
		return reqs[0]
	}

	for _, name := range []string{
		"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_PROFILE",
	} {
		t.Setenv(name, "")
	}
	without := ask()

	other := newFakeAPI(t) // it has no reply, so a request to it fails the test
	t.Setenv("ANTHROPIC_BASE_URL", other.URL)
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test-not-a-real-key-env")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "sk-ant-test-not-a-real-key-token")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Env: leaked")
	t.Setenv("ANTHROPIC_PROFILE", "leaked")
	with := ask()

	if !reflect.DeepEqual(with, without) {
		t.Errorf("the request with the environment set\n%+v\ndiffers from the one without\n%+v", with, without)
	}
}

func TestAskFailures(t *testing.T) {
	t.Parallel()

	const sentinel = "sentinel"
	leak := map[string]string{"X-Leak": sentinel, "Request-Id": "req_abc123"}
	status := func(code int, kind string, more ...string) reply {
		h := maps.Clone(leak)
		for i := 0; i < len(more); i += 2 {
			h[more[i]] = more[i+1]
		}
		return errorReply(code, kind, sentinel, h)
	}
	stream := func(cut bool, parts ...part) reply { return reply{Header: leak, Parts: parts, Cut: cut} }
	times := func(n int, r reply) []reply {
		var out []reply
		for range n {
			out = append(out, r)
		}
		return out
	}
	// begun is an answer whose text has begun, and pad 4 KiB of comments.
	begun := fakeAnswer{Blocks: []fakeBlock{textBlock("so far")}}.Parts()[:3]
	pad := part{Data: strings.Repeat(": "+strings.Repeat("x", 61)+"\n", 64)}

	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	for _, p := range append(begun[:3:3], pad) {
		if _, err := zw.Write([]byte(p.Data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	const lowBody = 2048
	if zipped.Len() >= lowBody {
		t.Fatalf("the compressed body has %d bytes, too many for the test", zipped.Len())
	}
	gzipped := stream(false, part{Data: zipped.String()})
	gzipped.Header = maps.Clone(leak)
	gzipped.Header["Content-Encoding"] = "gzip"

	const soon = "Retry-After-Ms"
	bigError := status(400, "invalid_request_error")
	bigError.Parts = append(bigError.Parts, pad)
	tests := []struct {
		name      string
		replies   []reply
		change    func(*client)
		kind      failureKind
		status    int
		apiType   string
		permanent bool
		text      string // what onText got last
	}{
		{name: "400", replies: times(1, status(400, "invalid_request_error")), kind: failStatus, status: 400, apiType: "invalid_request_error", permanent: true},
		{name: "401", replies: times(1, status(401, "authentication_error")), kind: failStatus, status: 401, apiType: "authentication_error", permanent: true},
		{name: "403", replies: times(1, status(403, "permission_error")), kind: failStatus, status: 403, apiType: "permission_error", permanent: true},
		{name: "404", replies: times(1, status(404, "not_found_error")), kind: failStatus, status: 404, apiType: "not_found_error", permanent: true},
		{name: "413", replies: times(1, status(413, "request_too_large")), kind: failStatus, status: 413, apiType: "other", permanent: true},
		{name: "418", replies: times(1, status(418, sentinel)), kind: failStatus, status: 418, apiType: "other", permanent: true},
		{name: "408", replies: times(3, status(408, "timeout_error", soon, "1")), kind: failStatus, status: 408, apiType: "timeout_error"},
		{name: "409", replies: times(3, status(409, "conflict_error", soon, "1")), kind: failStatus, status: 409, apiType: "conflict_error"},
		{name: "429", replies: times(3, status(429, "rate_limit_error", soon, "1")), kind: failStatus, status: 429, apiType: "rate_limit_error"},
		{name: "500", replies: times(3, status(500, "api_error", soon, "1")), kind: failStatus, status: 500, apiType: "api_error"},
		{name: "529", replies: times(3, status(529, "overloaded_error", soon, "1")), kind: failStatus, status: 529, apiType: "overloaded_error"},
		{name: "503 not to be tried again", replies: times(1, status(503, "api_error", "X-Should-Retry", "false")), kind: failStatus, status: 503, apiType: "api_error"},
		{
			// The API's header wins over the status for the SDK's retries, not
			// for what the status means.
			name:    "400 to be tried again",
			replies: times(3, status(400, "invalid_request_error", soon, "1", "X-Should-Retry", "true")),
			kind:    failStatus, status: 400, apiType: "invalid_request_error", permanent: true,
		},
		{
			// The status says enough: the body that broke off does not matter.
			name:    "error status with a body over the limit",
			replies: []reply{bigError},
			change:  func(c *client) { c.maxBody = lowBody },
			kind:    failStatus, status: 400, apiType: "other", permanent: true,
		},
		{
			name:    "error status that is not JSON",
			replies: []reply{{Status: 403, Header: map[string]string{"Content-Type": "text/html"}, Parts: []part{{Data: "<p>" + sentinel}}}},
			kind:    failStatus, status: 403, apiType: "other", permanent: true,
		},
		{
			name:    "error status with JSON that is no object",
			replies: []reply{{Status: 403, Header: map[string]string{"Content-Type": "application/json"}, Parts: []part{{Data: `["` + sentinel + `"]`}}}},
			kind:    failStatus, status: 403, apiType: "other", permanent: true,
		},
		{
			name:    "error status with no body",
			replies: []reply{{Status: 401}},
			kind:    failStatus, status: 401, apiType: "other", permanent: true,
		},
		{
			// The fake has no second reply, so following it fails the test.
			name:    "redirect",
			replies: []reply{{Status: 307, Header: map[string]string{"Location": "/" + sentinel, "Request-Id": "req_abc123"}}},
			kind:    failNotAStream, status: 307,
		},
		{
			name:    "HTML",
			replies: []reply{{Header: map[string]string{"Content-Type": "text/html"}, Parts: []part{{Data: "<p>" + sentinel}}}},
			kind:    failNotAStream, status: 200,
		},
		{
			name:    "error event",
			replies: times(1, stream(false, append(begun[:3:3], event("error", errorBody("overloaded_error", sentinel)))...)),
			kind:    failStream, status: 200, apiType: "overloaded_error", text: "so far",
		},
		{
			name:    "error event of an unknown type",
			replies: times(1, stream(false, event("error", errorBody(sentinel, sentinel)))),
			kind:    failStream, status: 200, apiType: "other",
		},
		{
			name:    "error event that is not JSON",
			replies: times(1, stream(false, event("error", sentinel))),
			kind:    failStream, status: 200, apiType: "other",
		},
		{
			name:    "event that is not JSON",
			replies: times(1, stream(false, append(begun[:3:3], event("content_block_delta", `{"`+sentinel))...)),
			kind:    failStream, status: 200, text: "so far",
		},
		{
			name:    "event out of place",
			replies: times(1, stream(false, begun[0], event("content_block_stop", `{"type":"content_block_stop","index":7}`))),
			kind:    failStream, status: 200,
		},
		{
			name:    "second message_start",
			replies: times(1, stream(false, append(begun[:3:3], begun[0], event("message_stop", `{"type":"message_stop"}`))...)),
			kind:    failStream, status: 200, text: "so far",
		},
		{
			name:    "message_start after a block",
			replies: times(1, stream(false, begun[1], begun[2], begun[0], event("message_stop", `{"type":"message_stop"}`))),
			kind:    failStream, status: 200, text: "so far",
		},
		{
			name:    "no message_stop",
			replies: times(1, stream(false, begun...)),
			kind:    failIncomplete, status: 200, text: "so far",
		},
		{
			name:    "no message_start",
			replies: times(1, stream(false, event("message_stop", `{"type":"message_stop"}`))),
			kind:    failIncomplete, status: 200,
		},
		{
			name:    "closed before the response",
			replies: []reply{{Cut: true}},
			change:  func(c *client) { c.maxRetries = 0 },
			kind:    failConnection,
		},
		{
			name:    "closed in the middle of the stream",
			replies: times(1, stream(true, begun...)),
			kind:    failConnection, status: 200, text: "so far",
		},
		{
			name:    "body over the limit",
			replies: times(1, stream(false, append(begun[:3:3], pad)...)),
			change:  func(c *client) { c.maxBody = lowBody },
			kind:    failTooLarge, status: 200, text: "so far",
		},
		{
			name:    "body over the limit once decompressed",
			replies: times(1, gzipped),
			change:  func(c *client) { c.maxBody = lowBody },
			kind:    failTooLarge, status: 200, text: "so far",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newFakeAPI(t)
			f.Play(tt.replies...)
			c := newTestClient(f)
			if tt.change != nil {
				tt.change(c)
			}
			var text string
			_, err := c.ask(t.Context(), testParams(), func(s string) { text = s })

			fail := asFailure(t, err)
			if fail.kind != tt.kind || fail.status != tt.status || fail.apiType != tt.apiType {
				t.Errorf("kind, status, type = %q, %d, %q, want %q, %d, %q",
					fail.kind, fail.status, fail.apiType, tt.kind, tt.status, tt.apiType)
			}
			if fail.category != "" {
				t.Errorf("category = %q, want none without a refusal", fail.category)
			}
			if fail.permanent != tt.permanent || errors.Is(err, investigations.ErrPermanent) != tt.permanent {
				t.Errorf("permanent = %v, errors.Is = %v, want %v", fail.permanent, errors.Is(err, investigations.ErrPermanent), tt.permanent)
			}
			if n := len(f.Requests()); n != len(tt.replies) {
				t.Errorf("got %d requests, want %d", n, len(tt.replies))
			}
			if text != tt.text {
				t.Errorf("onText got %q last, want %q", text, tt.text)
			}
			for _, s := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
				if s == "" || strings.Contains(s, sentinel) || strings.Contains(s, testKey) {
					t.Errorf("the error's text is %q", s)
				}
			}
		})
	}
}

// TestAskBodyAtTheLimit checks that a body of exactly the limit is read.
func TestAskBodyAtTheLimit(t *testing.T) {
	t.Parallel()

	whole := fakeAnswer{Blocks: []fakeBlock{textBlock("hi")}, Stop: "end_turn"}.Reply("")
	var size int64
	for _, p := range whole.Parts {
		size += int64(len(p.Data))
	}
	f := newFakeAPI(t)
	f.Play(whole, whole)
	c := newTestClient(f)
	c.maxBody = size
	if _, err := c.ask(t.Context(), testParams(), ignoreText); err != nil {
		t.Errorf("a body of the limit: %v", err)
	}
	c.maxBody = size - 1
	_, err := c.ask(t.Context(), testParams(), ignoreText)
	if fail := asFailure(t, err); fail.kind != failTooLarge {
		t.Errorf("a body one byte longer: kind = %q", fail.kind)
	}
}

func TestAskContextEnds(t *testing.T) {
	t.Parallel()

	begun := fakeAnswer{Blocks: []fakeBlock{textBlock("so far")}}.Parts()[:3]

	// ended runs ask and checks that it returns soon after stop is called.
	ended := func(t *testing.T, ctx context.Context, f *fakeAPI, stopped <-chan time.Time, onText func(string)) {
		t.Helper()
		_, err := newTestClient(f).ask(ctx, testParams(), onText)
		select {
		case at := <-stopped:
			if took := time.Since(at); took > time.Second {
				t.Errorf("ask returned %v after the context ended", took)
			}
		default:
			t.Error("ask returned before the context ended")
		}
		if fail := asFailure(t, err); fail.permanent {
			t.Error("the failure is permanent")
		}
		if n := len(f.Requests()); n != 1 {
			t.Errorf("got %d requests, want 1", n)
		}
	}

	t.Run("between two events", func(t *testing.T) {
		t.Parallel()

		f := newFakeAPI(t)
		f.Play(reply{Parts: append(begun[:3:3], part{Wait: make(chan struct{})})})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stopped := make(chan time.Time, 1)
		ended(t, ctx, f, stopped, func(string) {
			stopped <- time.Now()
			cancel()
		})
	})
	t.Run("before a retry", func(t *testing.T) {
		t.Parallel()

		f := newFakeAPI(t)
		f.Play(errorReply(429, "rate_limit_error", "slow down", map[string]string{"Retry-After": "60"}))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stopped := make(chan time.Time, 1)
		go func() {
			// The wait begins right after the one request.
			for len(f.Requests()) == 0 && ctx.Err() == nil {
				time.Sleep(5 * time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond)
			stopped <- time.Now()
			cancel()
		}()
		ended(t, ctx, f, stopped, ignoreText)
	})
}

func TestClientLimits(t *testing.T) {
	t.Parallel()

	t.Run("transport", func(t *testing.T) {
		t.Parallel()

		hc := newHTTPClient()
		tr, ok := hc.Transport.(*http.Transport)
		if !ok || tr == http.DefaultTransport {
			t.Fatalf("the transport is %T, want a clone of the default one", hc.Transport)
		}
		if tr.Proxy == nil {
			t.Error("the proxy of the environment is not used")
		}
		if tr.ResponseHeaderTimeout != 2*time.Minute {
			t.Errorf("ResponseHeaderTimeout = %v", tr.ResponseHeaderTimeout)
		}
		if tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify {
			t.Error("TLS is not verified")
		}
		if hc.CheckRedirect == nil || !errors.Is(hc.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
			t.Error("redirects are followed")
		}
	})
	t.Run("constants", func(t *testing.T) {
		t.Parallel()

		if apiBaseURL != "https://api.anthropic.com" {
			t.Errorf("apiBaseURL = %q", apiBaseURL)
		}
		c := newClient(testKey, testUserAgent, apiBaseURL)
		if c.maxBody != 16<<20 || c.maxRetries != 2 || c.idleLimit != 5*time.Minute {
			t.Errorf("maxBody, maxRetries, idleLimit = %d, %d, %v", c.maxBody, c.maxRetries, c.idleLimit)
		}
		for _, format := range []string{"%v", "%+v", "%#v"} {
			if strings.Contains(fmt.Sprintf(format, c), testKey) {
				t.Errorf("%s of a client shows the key", format)
			}
		}
	})
	t.Run("no retry", func(t *testing.T) {
		t.Parallel()

		f := newFakeAPI(t)
		f.Play(errorReply(500, "api_error", "no", nil))
		c := newTestClient(f)
		c.maxRetries = 0
		_, err := c.ask(t.Context(), testParams(), ignoreText)
		if fail := asFailure(t, err); fail.kind != failStatus || fail.status != 500 {
			t.Errorf("kind, status = %q, %d", fail.kind, fail.status)
		}
		if n := len(f.Requests()); n != 1 {
			t.Errorf("got %d requests, want 1", n)
		}
	})
	t.Run("idle stream", func(t *testing.T) {
		t.Parallel()

		f := newFakeAPI(t)
		begun := fakeAnswer{}.Parts()[:1]
		f.Play(reply{Parts: append(begun[:1:1], part{Wait: make(chan struct{})})})
		c := newTestClient(f)
		c.idleLimit = 50 * time.Millisecond
		start := time.Now()
		_, err := c.ask(t.Context(), testParams(), ignoreText)
		if took := time.Since(start); took > time.Second {
			t.Errorf("ask returned after %v", took)
		}
		if fail := asFailure(t, err); fail.kind != failConnection || fail.permanent {
			t.Errorf("kind, permanent = %q, %v", fail.kind, fail.permanent)
		}
		if n := len(f.Requests()); n != 1 {
			t.Errorf("got %d requests, want 1", n)
		}
	})
}
