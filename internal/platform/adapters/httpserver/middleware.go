package httpserver

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

const (
	// requestIDHeader is the response header that carries the request id.
	requestIDHeader = "X-Request-Id"
	// accessLogMessage is the message of every access-log line.
	accessLogMessage = "http request"
	// maxLoggedPath is the most bytes of a request path the access log keeps.
	maxLoggedPath = 1024
	// redactedMark replaces the webhook token, and anything else after the
	// hooks segment, in the access log (ADR 0013 §8).
	redactedMark = "[redacted]"
	// redactedHooksPath replaces a webhook path in the access log when the
	// request matched no hook route, since the webhook token is part of the
	// path (ADR 0002 §14, ADR 0013 §8).
	redactedHooksPath = "/hooks/" + redactedMark
	// contentSecurityPolicy is the Content-Security-Policy of ADR 0002 §6,
	// sent on every response.
	contentSecurityPolicy = "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
)

// The two routes every open page polls (ADR 0031 decision 2), registered by
// the overview adapter behind the /api guard, which copies the pattern the
// request matched there back to the request the access log reads.
const (
	overviewStatusPattern    = "GET /api/status"
	overviewDashboardPattern = "GET /api/dashboard"
)

// requestID gives each request a fresh random id, sets it on the response and
// puts it, with a logger that carries it, into the request context. The
// incoming X-Request-Id header is ignored. This is the only layer that calls
// WithContext: the inner layers share one *http.Request, so the access log
// can read the Pattern the mux sets on it.
func requestID(base *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		w.Header().Set(requestIDHeader, id)
		ctx := logging.WithLogger(r.Context(), base.With(slog.String("request_id", id)))
		ctx = logging.WithRequestID(ctx, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// securityHeaders sets Content-Security-Policy (ADR 0002 §6),
// X-Content-Type-Options: nosniff and Referrer-Policy: same-origin on the
// response before next runs, so every response that passes through the chain
// carries them: handler output, ServeMux redirects and 404s, and the 500 of
// recoverPanic. Errors net/http writes before any handler runs (such as 400
// for a malformed request or 431 for oversized headers) never reach the chain
// and carry none of them.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

// noStorePaths sets Cache-Control: no-store before next runs on every request
// whose path is /api, /oauth or /.well-known, or under one of them, as the
// mux routes it (ADR 0007 §6, ADR 0037 decision 7), so the responses the
// router makes itself there carry it too: the redirect of the bare path, the
// mux's path-cleaning redirects, the JSON 404 and the recovered 500. A
// handler may still replace it.
func noStorePaths(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isNoStorePath(r.Method, r.URL.EscapedPath()) {
			w.Header().Set("Cache-Control", cacheNoStore)
		}
		next.ServeHTTP(w, r)
	})
}

// newRequestID returns 16 random bytes as 32 lowercase hex characters.
func newRequestID() string {
	var b [16]byte
	// crypto/rand.Read never returns an error: it crashes the program instead.
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// accessLog writes one line per request once the inner handler is done, even
// when it panics. A complete 200 from a polled route (accessLevel) is logged at
// debug level, every other response at info level. A line written while a panic
// is passing through (such as a re-panicked http.ErrAbortHandler) carries
// aborted=true, and status 0 when no response was started.
func accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &responseWriter{ResponseWriter: w}
		completed := false
		defer func() {
			status := rw.status
			if !rw.wroteHeader && completed {
				// net/http sends 200 when a handler returns without writing.
				// When a panic passes with nothing written, no response is
				// sent at all, so status stays 0.
				status = http.StatusOK
			}
			attrs := []slog.Attr{
				slog.String("method", r.Method),
				slog.String("route", r.Pattern),
				slog.String("path", logPath(requestTargetPath(r), r.URL.Path, r.Pattern)),
				slog.Int("status", status),
				slog.Int64("bytes", rw.bytes),
				slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
			}
			if !completed {
				// The inner handler did not return: a panic is passing through.
				attrs = append(attrs, slog.Bool("aborted", true))
			}
			logging.FromContext(r.Context()).LogAttrs(r.Context(), accessLevel(r.Pattern, status, completed), accessLogMessage, attrs...)
		}()
		next.ServeHTTP(rw, r)
		completed = true
	})
}

// accessLevel returns the level of the access-log line of a request that
// matched pattern and was answered with status: debug for a 200 from
// /healthz, GET /api/status or GET /api/dashboard, so that polling does not
// push other lines out of the host's log (ADR 0031 decision 2), else info. A
// request whose handler did not return (completed is false) is info whatever
// its status.
func accessLevel(pattern string, status int, completed bool) slog.Level {
	if !completed || status != http.StatusOK {
		return slog.LevelInfo
	}
	switch pattern {
	case healthzPattern, overviewStatusPattern, overviewDashboardPattern:
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

// logPath returns the form of a request path that may be logged, given the
// route pattern the request matched. Any path that is, or may be routed or
// redirected to, a webhook, or that names one in any case or encoding, is
// redacted: to "/hooks/<source>/[redacted]" when pattern is one of the two
// hook routes, and to redactedHooksPath otherwise (ADR 0013 §8). A path
// names one when "hooks", in any ASCII case and after percent-decoding up to
// the process logger's bound, is a whole word of it (logging.HasHooksWord):
// raw is already decoded once, so a whitespace, quote, '?' or '#' in it would
// otherwise end the process logger's redaction before the token, which is why
// no other log line may write a request path (ADR 0013 §9). The rule is
// broad on purpose: it also redacts paths such as /api/hooks, which the route
// field still identifies. Other paths have every run of 43 or more
// base64url characters (a webhook token's length) replaced with "[redacted]"
// (ADR 0013 §8), looked for in target, the path part of the request target
// as received (requestTargetPath), where '%' also counts as a run character
// (logging.RedactTargetTokenRuns), and again after each round of decoding
// (logging.RedactTokenRuns), so a token sent to a near miss such as
// /hook/azure<token>, /hook/azure/%<token> or /x/%ab%31<rest> is not
// logged. They are cleaned and only then made valid UTF-8 and cut to
// maxLoggedPath bytes, so the cut never leaves a shorter run of a token.
func logPath(target, raw, pattern string) string {
	clean := cleanPath(raw)
	if clean == "/hooks" || strings.HasPrefix(clean, "/hooks/") || logging.HasHooksWord(raw) {
		switch pattern {
		case HookPatternNewRelic:
			return "/hooks/newrelic/" + redactedMark
		case HookPatternAzure:
			return "/hooks/azure/" + redactedMark
		default:
			return redactedHooksPath
		}
	}
	// Stage 0 of the token-run mask is the target as received, where '%'
	// also counts as a run character (ADR 0013 §8): net/http's decode may
	// already have eaten a token's hex digits into one byte behind a stray
	// '%'. When the target holds a run, the target itself goes through the
	// mask's stages; otherwise r.URL.Path does, which is the target decoded
	// once. A run at any decoded stage is a run at least as long in the
	// target, so only one of the two is needed.
	var logged string
	if logging.HasTargetTokenRun(target) {
		logged = cleanPath(logging.RedactTargetTokenRuns(target))
	} else {
		logged = logging.RedactTokenRuns(clean)
	}
	return truncateUTF8(strings.ToValidUTF8(logged, "�"), maxLoggedPath)
}

// requestTargetPath returns the path part of the request target as the
// client sent it, before net/http decodes it: stage 0 of the token-run mask of
// ADR 0013 §8. It is r.RequestURI cut at '?'; for an absolute-form target
// ("http://host/path") it is the part after the authority, or "" when there
// is none. When RequestURI is empty, or is neither form (such as "*",
// "foo:/path" or a CONNECT "host:port/path"), it falls back to the path
// net/http parsed: r.URL.RawPath when set, else r.URL.EscapedPath().
func requestTargetPath(r *http.Request) string {
	target, _, _ := strings.Cut(r.RequestURI, "?")
	switch {
	case strings.HasPrefix(target, "/"):
		return target
	case target == "":
	default:
		if scheme, rest, ok := strings.Cut(target, "://"); ok && scheme != "" && !strings.Contains(scheme, "/") {
			if i := strings.IndexByte(rest, '/'); i >= 0 {
				return rest[i:]
			}
			return ""
		}
	}
	// RawPath is the path exactly as received whenever that is not the
	// default encoding of Path, valid encoding or not; EscapedPath would
	// re-encode a path that is not a valid encoding (a '{', say) from the
	// decoded Path and drop a stray '%' that stage 0 must count.
	if r.URL.RawPath != "" {
		return r.URL.RawPath
	}
	return r.URL.EscapedPath()
}

// truncateUTF8 cuts the valid UTF-8 string s to at most n bytes without
// splitting a rune.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// recoverPanic turns a panic in next into a logged error and, when the
// response has not started, a 500: JSON on machine-facing paths, text on UI
// paths. When the response has started, it panics with http.ErrAbortHandler
// after logging, so net/http drops the connection instead of ending a
// truncated body as if it were complete. http.ErrAbortHandler from next is
// re-panicked unlogged, as net/http expects.
func recoverPanic(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(v)
			}
			logging.FromContext(r.Context()).LogAttrs(r.Context(), slog.LevelError, "panic serving request",
				slog.String("panic", fmt.Sprint(v)),
				slog.String("stack", string(debug.Stack())),
			)
			if headerWritten(w) {
				panic(http.ErrAbortHandler)
			}
			// Drop headers that described the content the handler meant to
			// send, and keep the error out of caches. The security headers
			// set by securityHeaders are left in place on purpose.
			h := w.Header()
			for _, k := range []string{"Content-Encoding", "Content-Length", "ETag", "Last-Modified"} {
				h.Del(k)
			}
			h.Set("Cache-Control", "no-store")
			if isMachinePath(cleanPath(r.URL.Path)) {
				WriteJSONError(w, http.StatusInternalServerError, "internal", "internal error")
				return
			}
			http.Error(w, "internal error", http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

// headerWritten reports whether the response headers of w have been sent.
// A writer that is not a *responseWriter is assumed unsent.
func headerWritten(w http.ResponseWriter) bool {
	rw, ok := w.(*responseWriter)
	return ok && rw.wroteHeader
}

// responseWriter records the status, the body size and whether the headers
// were sent, for the access log and the recover layer.
type responseWriter struct {
	http.ResponseWriter
	status      int
	bytes       int64
	wroteHeader bool
}

// WriteHeader passes every call on, then records the first final status.
// Informational 1xx codes other than 101 are passed on but not recorded,
// since the final status follows them. The call is delegated first, so an
// invalid code panics before any state changes and the recover layer can
// still answer 500.
func (w *responseWriter) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	if !w.wroteHeader && (code > 199 || code == http.StatusSwitchingProtocols) {
		w.status = code
		w.wroteHeader = true
	}
}

// Write sends the body, recording an implicit 200 on the first call.
func (w *responseWriter) Write(b []byte) (int, error) {
	w.markWritten()
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Flush sends buffered data to the client, ignoring any error; see FlushError.
func (w *responseWriter) Flush() {
	_ = w.FlushError()
}

// FlushError sends buffered data to the client and returns any error, for
// http.ResponseController. A successful flush sends the headers too, so it
// records an implicit 200 when no status was written.
func (w *responseWriter) FlushError() error {
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
		return fmt.Errorf("flush response: %w", err)
	}
	w.markWritten()
	return nil
}

// Unwrap returns the wrapped writer, for http.ResponseController.
func (w *responseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// markWritten records an implicit 200 when no status was written yet.
func (w *responseWriter) markWritten() {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
}
