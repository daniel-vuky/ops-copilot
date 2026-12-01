package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// Messages of the webhooks admin API. None quotes the request.
const (
	msgNotFound   = "webhook source not found"
	msgTooLarge   = "the request body is larger than 64 KiB"
	msgStalled    = "the request took too long or stopped arriving; try again"
	msgUnreadable = "the request body could not be read"
	msgMalformed  = `send one JSON object with only "last4": the last 4 characters of the URL shown, or "" when none is set`
	msgStale      = "this webhook URL was already rotated; reload to see the current one"
	msgInternal   = "internal error"
)

// States of a source in GET /api/webhooks (ADR 0012 §8).
const (
	stateSet    = "set"
	stateNotSet = "not_set"
)

// webhookHandlers serves the webhooks admin API over one monitoring.Service.
type webhookHandlers struct {
	svc       *monitoring.Service
	displayTZ string
}

// webhookJSON is one source of GET /api/webhooks (ADR 0012 §8). PathHint
// and LastAcceptedAt are null when they do not apply.
type webhookJSON struct {
	Source         string  `json:"source"`
	State          string  `json:"state"`
	PathHint       *string `json:"path_hint"`
	LastAcceptedAt *string `json:"last_accepted_at"`
}

// webhooksBody is the answer of GET /api/webhooks.
type webhooksBody struct {
	Webhooks  []webhookJSON `json:"webhooks"`
	DisplayTZ string        `json:"display_tz"`
}

// rotateRequest is the body of POST /api/webhooks/{source}. Last4 is a
// pointer so a missing or null member is told apart from "".
type rotateRequest struct {
	Last4 *string `json:"last4"`
}

// rotateBody is the answer of POST /api/webhooks/{source}: the URL, once.
type rotateBody struct {
	URL string `json:"url"`
}

// toWebhookJSON returns the JSON form of s.
func toWebhookJSON(s monitoring.SourceStatus) webhookJSON {
	j := webhookJSON{Source: string(s.Source), State: stateNotSet}
	if !s.Set {
		return j
	}
	j.State = stateSet
	hint := s.PathHint()
	j.PathHint = &hint
	if s.LastAcceptedAt != nil {
		at := s.LastAcceptedAt.UTC().Format(time.RFC3339)
		j.LastAcceptedAt = &at
	}
	return j
}

// list answers GET /api/webhooks with every source and DISPLAY_TZ.
func (hs *webhookHandlers) list(w http.ResponseWriter, r *http.Request) {
	statuses, err := hs.svc.Status(r.Context())
	if err != nil {
		fault(w, r, "list", err)
		return
	}
	out := webhooksBody{
		// Never null.
		Webhooks:  make([]webhookJSON, 0, len(statuses)),
		DisplayTZ: hs.displayTZ,
	}
	for _, s := range statuses {
		out.Webhooks = append(out.Webhooks, toWebhookJSON(s))
	}
	writeJSON(w, http.StatusOK, out)
}

// rotate answers POST /api/webhooks/{source}: it creates or rotates the
// source's URL and answers it once (ADR 0012 §8). An unknown source is
// refused before the body is read.
func (hs *webhookHandlers) rotate(w http.ResponseWriter, r *http.Request) {
	src, ok := monitoring.ParseSource(r.PathValue("source"))
	if !ok {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgNotFound)
		return
	}
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		// RequireAdmin refuses this first; kept so the handler never runs
		// without the admin's email.
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	seen, ok := readLast4(w, r)
	if !ok {
		return
	}
	url, err := hs.svc.CreateOrRotate(r.Context(), src, seen, p.Email)
	switch {
	case errors.Is(err, monitoring.ErrStale):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgStale)
	case errors.Is(err, monitoring.ErrUnknownSource):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgNotFound)
	case err != nil:
		fault(w, r, "rotate", err)
	default:
		writeJSON(w, http.StatusOK, rotateBody{URL: url})
	}
}

// readLast4 reads the body of a create or rotate, at most MaxAPIBodyBytes,
// as one rotateRequest, refusing other members and anything after the
// object, and returns its last4. It answers a refusal itself and returns
// false: 413 too_large over the bound, 400 bad_request for a stalled,
// unreadable or malformed body, or a last4 that is missing, null, or
// neither "" nor 4 base64url characters (it could never match a token).
func readLast4(w http.ResponseWriter, r *http.Request) (string, bool) {
	body, berr := httpserver.ReadSmallBody(w, r, MaxAPIBodyBytes)
	switch berr {
	case httpserver.BodyOK:
	case httpserver.BodyTooLarge:
		httpserver.WriteJSONError(w, http.StatusRequestEntityTooLarge, "too_large", msgTooLarge)
		return "", false
	case httpserver.BodyStalled:
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgStalled)
		return "", false
	default:
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgUnreadable)
		return "", false
	}
	var req rotateRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Last4 == nil || !validLast4(*req.Last4) {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return "", false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return "", false
	}
	return *req.Last4, true
}

// validLast4 reports whether s is "" or 4 base64url characters, the forms
// a token's last4 has (ADR 0012 §6).
func validLast4(s string) bool {
	if s == "" {
		return true
	}
	if len(s) != 4 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// fault logs err with the request logger and answers 500 internal with no
// detail. err comes from the service and the store, never from the request,
// and never holds a token or a URL.
func fault(w http.ResponseWriter, r *http.Request, op string, err error) {
	ctx := r.Context()
	logging.FromContext(ctx).LogAttrs(ctx, faultLevel(ctx), "webhook request failed",
		slog.String("op", op), slog.String("error", err.Error()))
	httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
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

// writeJSON writes v as JSON with status and Cache-Control: no-store. The
// /api guard sets no-store too (ADR 0007 §6); it is set here as well
// because the create or rotate answer holds the one-time URL.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
