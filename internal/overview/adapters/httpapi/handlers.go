package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/overview"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/platform/store"
)

// Fixed messages of the answers. None quotes the request.
const (
	msgInternal = "internal error"
	msgBadQuery = "this route takes no query parameter"
)

// msgFault is the fixed message of a fault line.
const msgFault = "overview: request failed"

// handlers serves both routes over one Service.
type handlers struct {
	svc *overview.Service
	log *slog.Logger
}

// status answers GET /api/status (ADR 0031 decision 3).
func (hs *handlers) status(w http.ResponseWriter, r *http.Request) {
	s, err := hs.svc.Status(r.Context())
	if err != nil {
		hs.fault(w, r, err)
		return
	}
	writeOK(w, toStatus(s))
}

// dashboard answers GET /api/dashboard (ADR 0031 decision 4).
func (hs *handlers) dashboard(w http.ResponseWriter, r *http.Request) {
	d, err := hs.svc.Dashboard(r.Context())
	if err != nil {
		hs.fault(w, r, err)
		return
	}
	writeOK(w, toDashboard(d))
}

// checked serves next under the common rules of both routes (ADR 0031
// decision 2). Every answer, refusals included, carries Cache-Control:
// no-store; the /api guard sets it too (ADR 0007 §6), and it is set here as
// well so no answer depends on the guard for it. A request without the
// Principal the guard puts in the context, on a route mounted outside it,
// answers 500 internal, and one with a query parameter 400 bad_request;
// next sees neither.
func checked(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := auth.PrincipalFrom(r.Context()); !ok {
			httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
			return
		}
		if q, err := url.ParseQuery(r.URL.RawQuery); err != nil || len(q) != 0 {
			httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgBadQuery)
			return
		}
		next(w, r)
	})
}

// fault logs a failed read with the name of its part, the request id and
// what err is, and answers 500 internal with no detail. Of err only its
// class and the type of its root cause are logged, never its text, which
// may hold an adapter's (ADR 0031 decision 2, ADR 0027 decision 2).
func (hs *handlers) fault(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	attrs := make([]slog.Attr, 0, 4)
	if partErr, ok := errors.AsType[*overview.PartError](err); ok {
		attrs = append(attrs, slog.String("part", partErr.Part))
	}
	attrs = append(attrs, slog.String("class", faultClass(err)), slog.String("cause", causeType(err)))
	if reqID := logging.RequestID(ctx); reqID != "" {
		attrs = append(attrs, slog.String("request_id", reqID))
	}
	// A client that went away is not a fault of the server.
	level := slog.LevelError
	if ctx.Err() != nil {
		level = slog.LevelDebug
	}
	hs.log.LogAttrs(ctx, level, msgFault, attrs...)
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

// writeOK writes v as the JSON of a 200 answer.
func writeOK(w http.ResponseWriter, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
