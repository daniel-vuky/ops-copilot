package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// Fixed messages of the answers. None quotes the request.
const (
	msgInvestigationNotFound = "investigation not found"
	msgRunNotFound           = "run not found"
	msgRunActive             = "this investigation already has a run queued or investigating; wait for it to end or stop it"
	msgRunEnded              = "this run has already ended"
	msgNotResendable         = "only the latest finished run with a report can be resent"
	msgSendPending           = "this report is still being sent; resend it once the current sends have ended"
	msgNoChannel             = "nobody would get this report: no channel is configured, or the project has no recipients"
	msgInternal              = "internal error"
)

// Messages of the fault lines: one for the POST routes, one for the reads
// of the screen.
const (
	msgRunFault  = "investigations: run request failed"
	msgReadFault = "investigations: read request failed"
)

// handlers serves the investigation runs API over one Runs.
type handlers struct {
	runs Runs
	log  *slog.Logger
}

// runJSON is the run of every 202 answer (ADR 0024 §9).
type runJSON struct {
	ID     int64  `json:"id"`
	Number int    `json:"number"`
	State  string `json:"state"`
}

// runBody is the 202 answer of the POST routes.
type runBody struct {
	Run runJSON `json:"run"`
}

// rerun answers POST /api/investigations/{id}/runs (ADR 0024 §9). The body
// is never read.
func (hs *handlers) rerun(w http.ResponseWriter, r *http.Request) {
	p, ok := principal(w, r)
	if !ok {
		return
	}
	id, ok := pathID(r.PathValue("id"), 64)
	if !ok {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgInvestigationNotFound)
		return
	}
	run, err := hs.runs.Rerun(r.Context(), id, p.Email)
	switch {
	case errors.Is(err, investigations.ErrNotFound):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgInvestigationNotFound)
	case errors.Is(err, investigations.ErrConflict):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgRunActive)
	case err != nil:
		fault(w, r, hs.log, msgRunFault, "rerun", err, slog.Int64("investigation_id", id))
	default:
		writeRun(w, run)
	}
}

// stop answers POST /api/investigations/{id}/runs/{number}/stop (ADR 0024
// §10). The body is never read.
func (hs *handlers) stop(w http.ResponseWriter, r *http.Request) {
	p, ok := principal(w, r)
	if !ok {
		return
	}
	id, okID := pathID(r.PathValue("id"), 64)
	number, okNumber := pathID(r.PathValue("number"), strconv.IntSize)
	if !okID || !okNumber {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgRunNotFound)
		return
	}
	run, err := hs.runs.Stop(r.Context(), id, int(number), p.Email)
	switch {
	case errors.Is(err, investigations.ErrNotFound):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgRunNotFound)
	case errors.Is(err, investigations.ErrConflict):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgRunEnded)
	case err != nil:
		fault(w, r, hs.log, msgRunFault, "stop", err, slog.Int64("investigation_id", id), slog.Int64("number", number))
	default:
		writeRun(w, run)
	}
}

// resend answers POST /api/investigations/{id}/runs/{number}/resend (ADR
// 0030 §6). The body is never read.
func (hs *handlers) resend(w http.ResponseWriter, r *http.Request) {
	p, ok := principal(w, r)
	if !ok {
		return
	}
	id, okID := pathID(r.PathValue("id"), 64)
	number, okNumber := pathID(r.PathValue("number"), strconv.IntSize)
	if !okID || !okNumber {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgRunNotFound)
		return
	}
	run, err := hs.runs.Resend(r.Context(), id, int(number), p.Email)
	switch {
	case errors.Is(err, investigations.ErrNotFound):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgRunNotFound)
	case errors.Is(err, investigations.ErrNotResendable):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgNotResendable)
	case errors.Is(err, investigations.ErrSendPending):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgSendPending)
	case errors.Is(err, investigations.ErrNoChannel):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgNoChannel)
	case err != nil:
		fault(w, r, hs.log, msgRunFault, "resend", err, slog.Int64("investigation_id", id), slog.Int64("number", number))
	default:
		writeRun(w, run)
	}
}

// principal returns the Principal the /api guard put in the context, or
// answers 500 internal for a route mounted outside the guard.
func principal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
	}
	return p, ok
}

// pathID parses raw as a positive decimal number written the one way
// strconv.FormatInt writes it: no sign, no leading zero, within bitSize
// bits (64 for an id, strconv.IntSize for a run number, an int). No
// investigation or run has any other id, so the caller answers anything
// else as it answers an unknown one.
func pathID(raw string, bitSize int) (int64, bool) {
	id, err := strconv.ParseInt(raw, 10, bitSize)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, false
	}
	return id, true
}

// fault logs a failed request to log as msg, one of the fixed fault
// messages, with op, ids, the request id and what err is, and answers 500
// internal with no detail. Of err only its class and the type of its root
// cause are logged, as ADR 0021 decision 5 logs a fault: its text may hold
// an adapter's (ADR 0024 §16), and nothing from the request but the parsed
// ids is written (ADR 0013 §9).
func fault(w http.ResponseWriter, r *http.Request, log *slog.Logger, msg, op string, err error, ids ...slog.Attr) {
	ctx := r.Context()
	attrs := make([]slog.Attr, 0, len(ids)+4)
	attrs = append(attrs, slog.String("op", op))
	attrs = append(attrs, ids...)
	attrs = append(attrs, slog.String("class", faultClass(err)), slog.String("cause", causeType(err)))
	if reqID := logging.RequestID(ctx); reqID != "" {
		attrs = append(attrs, slog.String("request_id", reqID))
	}
	log.LogAttrs(ctx, faultLevel(ctx), msg, attrs...)
	httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
}

// Fault classes of a fault line: fixed names, never error text.
const (
	classWriterBusy = "writer_busy"
	classDeadline   = "deadline"
	classCanceled   = "canceled"
	classOther      = "other"
)

// faultClass returns the fixed class of err.
func faultClass(err error) string {
	switch {
	case errors.Is(err, store.ErrWriterBusy):
		return classWriterBusy
	case errors.Is(err, context.DeadlineExceeded):
		return classDeadline
	case errors.Is(err, context.Canceled):
		return classCanceled
	default:
		return classOther
	}
}

// causeType returns the type of err's root cause, following Unwrap. It is
// all a fault line says of the error itself (ADR 0021 decision 5).
func causeType(err error) string {
	name := fmt.Sprintf("%T", err)
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(next) {
		name = fmt.Sprintf("%T", next)
	}
	return name
}

// faultLevel is the level of a fault met while serving a request with ctx:
// error, or debug once ctx has ended, since a client that went away is not
// a fault of the server.
func faultLevel(ctx context.Context) slog.Level {
	if ctx.Err() != nil {
		return slog.LevelDebug
	}
	return slog.LevelError
}

// writeRun writes the 202 answer holding run, with Cache-Control:
// no-store. The /api guard sets no-store too (ADR 0007 §6); it is set here
// as well so the answer never depends on the guard for it.
func writeRun(w http.ResponseWriter, run investigations.Run) {
	body, err := json.Marshal(runBody{Run: runJSON{ID: run.ID, Number: run.Number, State: string(run.State)}})
	if err != nil {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write(body)
}
