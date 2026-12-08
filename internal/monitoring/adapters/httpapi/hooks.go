package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// MaxHookBody is the largest alert body a hook route reads, in bytes (ADR
// 0015 §7.3, ADR 0001 §10).
const MaxHookBody = 262144

// Bounds of the hook routes (ADR 0015 §7 and §11).
const (
	// maxIngests is how many ingests run at once across both sources.
	maxIngests = 4
	// hookRetryAfter is the Retry-After, in seconds, of every 503: a
	// source retries after it instead of losing the alert.
	hookRetryAfter = 60
)

// Fixed messages of the hook error answers (ADR 0015 §11). They never
// hold any part of the request.
const (
	msgHookInvalid    = "The alert payload is not valid."
	msgHookTooLarge   = "The alert body is too large."
	msgHookUnreadable = "The alert body could not be read."
)

// Reasons of a refusal line (ADR 0015 §12): fixed words, never error text.
const (
	reasonInvalid    = "invalid"
	reasonTooLarge   = "too_large"
	reasonUnreadable = "unreadable"
	reasonStalled    = "stalled"
	reasonBusy       = "busy"
	reasonFilter     = "filter"
	reasonDeadline   = "deadline"
	reasonWriterBusy = "writer_busy"
	reasonCanceled   = "canceled"
	reasonStore      = "store"
)

// hookTimings are the waits of the hook routes; tests shorten them.
type hookTimings struct {
	// slotWait is how long a request waits for an ingest slot.
	slotWait time.Duration
	// ingestTimeout bounds Service.Ingest.
	ingestTimeout time.Duration
	// bodyBase is the BodyLimits Base of the body's read deadline.
	bodyBase time.Duration
}

// RegisterHooks mounts the two webhook routes on r, httpserver.
// HookPatternNewRelic and httpserver.HookPatternAzure (ADR 0002 §14, ADR
// 0012 §7, ADR 0015 §7). Each checks the path's token against its own
// source only, through svc.Authenticate, which reads memory only, before
// any body byte is read. A refused token (a source without a token; an
// unknown, replaced or malformed one; one of the other source) answers
// httpserver.WriteHookNotFound, the 404 the router answers for every
// other method and path under /hooks/. An authenticated request waits up
// to 3 s for one of 4 ingest slots shared by both routes, reads its body
// (at most MaxHookBody bytes, under the read deadline of ADR 0009 §2) and
// passes it to svc.Ingest under a 5 s deadline; the answers are those of
// ADR 0015 §11. Call it before the server starts.
//
// RegisterHooks panics when svc is nil: without it every alert would be
// refused as if its URL were wrong.
func RegisterHooks(r *httpserver.Router, svc *monitoring.Service) {
	registerHooks(r, svc, hookTimings{
		slotWait:      3 * time.Second,
		ingestTimeout: 5 * time.Second,
		bodyBase:      httpserver.DefaultBodyBase,
	})
}

// registerHooks is RegisterHooks with the waits of t.
func registerHooks(r *httpserver.Router, svc *monitoring.Service, t hookTimings) {
	if svc == nil {
		panic("monitoring httpapi: RegisterHooks needs the monitoring service")
	}
	// One token per running ingest, shared by both routes.
	slots := make(chan struct{}, maxIngests)
	r.Handle(httpserver.HookPatternNewRelic, hookHandler(svc, monitoring.SourceNewRelic, slots, t))
	r.Handle(httpserver.HookPatternAzure, hookHandler(svc, monitoring.SourceAzure, slots, t))
}

// hookHandler serves the webhook route of src in the order of ADR 0015 §7:
// the token, a slot of slots, the body and Ingest (ingestHandler, behind
// the body policy), then the answer is flushed, the slot released, and the
// last-used stamp runs for every authenticated request whatever its
// answer, bounded by its own 2 s (monitoring.Service.Touch). The anonymous
// path is not behind the body policy, so a refused token keeps its
// immediate 404 and reads no body byte.
//
// A request that gets no slot within t.slotWait, or ends while it waits,
// answers 503 without reading its body: Connection: close, then the read
// deadline is set to now once the answer is flushed, since net/http reads
// an unread body after the handler returns (up to 256 KiB of a declared
// length) whatever the Connection header, and a client that never sends
// the body it declared would otherwise hold the connection.
func hookHandler(svc *monitoring.Service, src monitoring.Source, slots chan struct{}, t hookTimings) http.Handler {
	// MaxDrains 0: no drain ever runs (ADR 0015 §7.3), so this Wrap has
	// no drain slots to share.
	ingest := httpserver.BodyLimits{
		DrainLimit: MaxHookBody,
		Base:       t.bodyBase,
		MinRate:    httpserver.DefaultBodyMinRate,
		MaxDrains:  0,
	}.Wrap(ingestHandler(svc, src, t.ingestTimeout))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := svc.Authenticate(src, r.PathValue("token"))
		if !ok {
			httpserver.WriteHookNotFound(w)
			return
		}
		serveInSlot(w, r, src, slots, t.slotWait, ingest)
		svc.Touch(r.Context(), id)
	})
}

// serveInSlot runs next while holding one of slots, waiting at most wait
// for it, then flushes the answer so the source never waits on the
// last-used stamp; a writer that cannot flush sends it when the handler
// returns. The slot is released when serveInSlot returns, even when next
// panics. With no slot, it answers 503 and never runs next.
func serveInSlot(w http.ResponseWriter, r *http.Request, src monitoring.Source, slots chan struct{},
	wait time.Duration, next http.Handler,
) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case slots <- struct{}{}:
	case <-timer.C:
		refuseBusy(w, r, src)
		return
	case <-r.Context().Done():
		refuseBusy(w, r, src)
		return
	}
	defer func() { <-slots }()
	next.ServeHTTP(w, r)
	_ = http.NewResponseController(w).Flush()
}

// ingestHandler reads the alert body of src and passes it to svc.Ingest
// under timeout, then answers (ADR 0015 §7.3–§7.4, §11). It runs behind
// the body policy of hookHandler.
func ingestHandler(svc *monitoring.Service, src monitoring.Source, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, berr := httpserver.ReadSmallBody(w, r, MaxHookBody)
		switch berr {
		case httpserver.BodyOK:
		case httpserver.BodyTooLarge:
			refuseTooLarge(w, r, src)
			return
		case httpserver.BodyStalled:
			logRefusal(r, src, reasonStalled)
			writeRetry(w)
			return
		default:
			logRefusal(r, src, reasonUnreadable)
			writeError(w, http.StatusBadRequest, "bad_request", msgHookUnreadable)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		_, err := svc.Ingest(ctx, src, raw)
		switch {
		case err == nil:
			h := w.Header()
			h.Set("Cache-Control", "no-store")
			h.Set("Content-Length", "0")
			w.WriteHeader(http.StatusAccepted)
		case errors.Is(err, monitoring.ErrInvalidPayload):
			var p *monitoring.InvalidPayloadError
			attrs := []slog.Attr{}
			if errors.As(err, &p) {
				attrs = append(attrs, slog.String("member", p.Member))
			}
			logRefusal(r, src, reasonInvalid, attrs...)
			writeError(w, http.StatusBadRequest, "bad_request", msgHookInvalid)
		default:
			logRefusal(r, src, refusalReason(err))
			writeRetry(w)
		}
	})
}

// refusalReason returns the reason word of an Ingest error that may pass
// on a retry (ADR 0015 §11, §12): never its text, which a log line must
// not carry.
func refusalReason(err error) string {
	switch {
	case errors.Is(err, secretfilter.ErrInternal):
		return reasonFilter
	case errors.Is(err, store.ErrWriterBusy):
		// Before the deadline: a writer still busy at the ingest deadline
		// returns both, and the busy writer is the cause.
		return reasonWriterBusy
	case errors.Is(err, context.DeadlineExceeded):
		return reasonDeadline
	case errors.Is(err, context.Canceled):
		return reasonCanceled
	default:
		return reasonStore
	}
}

// logRefusal writes the warn line of a refused authenticated request
// (ADR 0015 §12): the source and a fixed reason, plus attrs (the member of
// an invalid payload). It never logs the request path, the body or an
// error's text.
func logRefusal(r *http.Request, src monitoring.Source, reason string, attrs ...slog.Attr) {
	ctx := r.Context()
	attrs = append([]slog.Attr{slog.String("source", string(src)), slog.String("reason", reason)}, attrs...)
	logging.FromContext(ctx).LogAttrs(ctx, slog.LevelWarn, "monitoring: alert refused", attrs...)
}

// refuseBusy answers a request that got no ingest slot: 503 with
// Connection: close, then the read deadline is set to now so the unread
// body is never read (ADR 0015 §11).
func refuseBusy(w http.ResponseWriter, r *http.Request, src monitoring.Source) {
	logRefusal(r, src, reasonBusy)
	w.Header().Set("Connection", "close")
	writeRetry(w)
	stopReading(w)
}

// refuseTooLarge answers a body over MaxHookBody: 413 too_large with
// Connection: close, then the read deadline is set to now, so the rest of
// the body is never read (ADR 0015 §11). This overrides the note of
// httpserver.ReadSmallBody, which leaves the rest to net/http.
func refuseTooLarge(w http.ResponseWriter, r *http.Request, src monitoring.Source) {
	logRefusal(r, src, reasonTooLarge)
	w.Header().Set("Connection", "close")
	writeError(w, http.StatusRequestEntityTooLarge, "too_large", msgHookTooLarge)
	stopReading(w)
}

// stopReading flushes the answer, then sets the read deadline to now. A
// writer that cannot do either is left as it is.
func stopReading(w http.ResponseWriter) {
	rc := http.NewResponseController(w)
	_ = rc.Flush()
	_ = rc.SetReadDeadline(time.Now())
}

// writeRetry writes the empty 503 of a failure that may pass on a retry,
// with Retry-After: 60 (ADR 0015 §11).
func writeRetry(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Retry-After", strconv.Itoa(hookRetryAfter))
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", "0")
	w.WriteHeader(http.StatusServiceUnavailable)
}

// writeError writes the JSON error envelope of httpserver.WriteJSONError
// with Cache-Control: no-store and its Content-Length. Without a length,
// the flushed answer would be chunked and end only when the handler
// returns, so the source would wait for the last-used stamp.
func writeError(w http.ResponseWriter, status int, code, message string) {
	buf := &answerBuffer{header: http.Header{}}
	httpserver.WriteJSONError(buf, status, code, message)
	h := w.Header()
	maps.Copy(h, buf.header)
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(buf.body.Len()))
	w.WriteHeader(buf.status)
	_, _ = w.Write(buf.body.Bytes())
}

// answerBuffer is an http.ResponseWriter that keeps the answer in memory,
// for writeError.
type answerBuffer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *answerBuffer) Header() http.Header { return b.header }

func (b *answerBuffer) WriteHeader(status int) { b.status = status }

func (b *answerBuffer) Write(p []byte) (int, error) { return b.body.Write(p) }
