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
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// Messages of the notifications API. None quotes the request.
const (
	msgTooLarge      = "the request body is larger than 64 KiB"
	msgStalled       = "the request took too long or stopped arriving; try again"
	msgUnreadable    = "the request body could not be read"
	msgMalformed     = `send one JSON object with only "channel": "email" or "chat"`
	msgNotConfigured = "this channel is not configured"
	msgTestActive    = "a test send on this channel is still queued or retrying; wait for it to finish"
	msgInternal      = "internal error"
)

// handlers serves the notifications API over one notify.Service.
type handlers struct {
	svc       *notify.Service
	displayTZ string
}

// channelJSON is one channel of GET /api/notifications/channels (ADR 0017
// decision 18). Target and LastAt are null when they do not apply.
type channelJSON struct {
	Channel        string  `json:"channel"`
	Configured     bool    `json:"configured"`
	Target         *string `json:"target"`
	State          string  `json:"state"`
	FailedAttempts int     `json:"failed_attempts"`
	LastAt         *string `json:"last_at"`
	Pending        bool    `json:"pending"`
}

// channelsBody is the answer of GET /api/notifications/channels.
type channelsBody struct {
	Channels  []channelJSON `json:"channels"`
	DisplayTZ string        `json:"display_tz"`
}

// testRequest is the body of POST /api/notifications/test. Channel is a
// pointer so a missing or null member is told apart from "".
type testRequest struct {
	Channel *string `json:"channel"`
}

// testBody is the answer of POST /api/notifications/test.
type testBody struct {
	SendID int64 `json:"send_id"`
}

// toChannelJSON returns the JSON form of s.
func toChannelJSON(s notify.ChannelStatus) channelJSON {
	j := channelJSON{
		Channel:        string(s.Channel),
		Configured:     s.Configured,
		State:          s.State,
		FailedAttempts: s.FailedAttempts,
		Pending:        s.Pending,
	}
	if s.Configured {
		target := s.Target
		j.Target = &target
	}
	if s.LastAt != nil {
		at := s.LastAt.UTC().Format(time.RFC3339)
		j.LastAt = &at
	}
	return j
}

// channels answers GET /api/notifications/channels with both channels and
// DISPLAY_TZ.
func (hs *handlers) channels(w http.ResponseWriter, r *http.Request) {
	statuses, err := hs.svc.Channels(r.Context())
	if err != nil {
		fault(w, r, "channels", err)
		return
	}
	out := channelsBody{
		// Never null.
		Channels:  make([]channelJSON, 0, len(statuses)),
		DisplayTZ: hs.displayTZ,
	}
	for _, s := range statuses {
		out.Channels = append(out.Channels, toChannelJSON(s))
	}
	writeJSON(w, http.StatusOK, out)
}

// test answers POST /api/notifications/test: it queues the test message on
// the body's channel for the admin who asked (ADR 0017 decisions 11, 17).
func (hs *handlers) test(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		// RequireAdmin refuses this first; kept so the handler never runs
		// without the admin's email.
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	ch, ok := readChannel(w, r)
	if !ok {
		return
	}
	id, err := hs.svc.QueueTest(r.Context(), ch, p.Email)
	var inv *notify.InvalidError
	switch {
	case errors.As(err, &inv):
		// A fixed phrase naming the field, never data.
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", inv.Reason)
	case errors.Is(err, notify.ErrNotConfigured):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgNotConfigured)
	case errors.Is(err, notify.ErrTestActive):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgTestActive)
	case err != nil:
		fault(w, r, "test", err)
	default:
		writeJSON(w, http.StatusAccepted, testBody{SendID: id})
	}
}

// readChannel reads the body of a test send, at most MaxTestBodyBytes, as
// one testRequest whose only member is channel, spelled exactly and given
// once, with nothing after the object, and returns its channel. It answers
// a refusal itself and returns false: 413 too_large over the bound, 400
// bad_request for a stalled, unreadable or malformed body, or a channel
// that is missing, null, not a string, or neither "email" nor "chat".
func readChannel(w http.ResponseWriter, r *http.Request) (notify.Channel, bool) {
	body, berr := httpserver.ReadSmallBody(w, r, MaxTestBodyBytes)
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
	if !onlyChannelMember(body) {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return "", false
	}
	var req testRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Channel == nil {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return "", false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return "", false
	}
	ch, ok := notify.ParseChannel(*req.Channel)
	if !ok {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return "", false
	}
	return ch, true
}

// onlyChannelMember reports whether body is one JSON object whose member
// names, after unescaping, are each "channel", spelled exactly, at most
// once. encoding/json alone would match names ignoring case and keep the
// last of duplicate names; this walk refuses both before decoding. Values
// are only skipped here; decoding checks their types.
func onlyChannelMember(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := false
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		if name, ok := tok.(string); !ok || name != "channel" || seen {
			return false
		}
		seen = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return false
		}
	}
	tok, err := dec.Token()
	return err == nil && tok == json.Delim('}')
}

// fault logs err with the request logger and answers 500 internal with no
// detail. err comes from the service and the store, never from the request,
// and its text never holds a recipient, message text or a URL.
func fault(w http.ResponseWriter, r *http.Request, op string, err error) {
	ctx := r.Context()
	logging.FromContext(ctx).LogAttrs(ctx, faultLevel(ctx), "notification request failed",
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
// /api guard sets no-store too (ADR 0007 §6); it is set here as well so
// the answer never depends on the guard for it.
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
