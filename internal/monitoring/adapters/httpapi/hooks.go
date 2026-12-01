package httpapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// hookRetryAfter is the Retry-After of an accepted hook request until UC-13
// adds ingest: a source retries after it instead of losing the alert (ADR
// 0012 §7).
const hookRetryAfter = 60

// RegisterHooks mounts the two webhook routes on r, httpserver.
// HookPatternNewRelic and httpserver.HookPatternAzure (ADR 0002 §14, ADR
// 0012 §7). Each checks the path's token against its own source only,
// through svc.Authenticate, which reads memory only, before any body byte is
// read. A refused token (a source without a token; an unknown, replaced or
// malformed one; one of the other source) answers httpserver.
// WriteHookNotFound, the 404 the router answers for every other method and
// path under /hooks/. Call it before the server starts.
//
// RegisterHooks panics when svc is nil: without it every alert would be
// refused as if its URL were wrong.
func RegisterHooks(r *httpserver.Router, svc *monitoring.Service) {
	if svc == nil {
		panic("monitoring httpapi: RegisterHooks needs the monitoring service")
	}
	r.Handle(httpserver.HookPatternNewRelic, hookHandler(svc, monitoring.SourceNewRelic))
	r.Handle(httpserver.HookPatternAzure, hookHandler(svc, monitoring.SourceAzure))
}

// hookHandler serves the webhook route of src (ADR 0012 §7). It never reads
// the request body. Until UC-13 adds ingest, an accepted request answers
// 503 with Retry-After: 60 and Connection: close, so the source retries.
// The response is flushed, then the read deadline is set to now: net/http
// reads an unread body after the handler returns (up to 256 KiB of a
// declared length) whatever the Connection header, and a client that never
// sends the body it declared would otherwise hold the connection. The
// last-used stamp then runs, bounded by its own 2 s
// (monitoring.Service.Touch). Nothing here logs: the access log records the
// request with its token redacted (ADR 0012 §9).
func hookHandler(svc *monitoring.Service, src monitoring.Source) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := svc.Authenticate(src, r.PathValue("token"))
		if !ok {
			httpserver.WriteHookNotFound(w)
			return
		}
		h := w.Header()
		h.Set("Retry-After", strconv.Itoa(hookRetryAfter))
		h.Set("Connection", "close")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Length", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
		// Send the answer now, so the source never waits on the stamp's
		// Write. A writer that cannot flush sends it when the handler
		// returns, at most Touch's bound later. Then stop the post-handler
		// body read; a writer that cannot set a deadline is left as it is.
		rc := http.NewResponseController(w)
		_ = rc.Flush()
		_ = rc.SetReadDeadline(time.Now())
		svc.Touch(r.Context(), id)
	})
}
