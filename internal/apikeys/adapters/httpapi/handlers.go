package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// Fixed messages of the answers. None quotes the request.
const (
	msgNotFound   = "API key not found"
	msgTooLarge   = "the request body is larger than 4 KiB"
	msgStalled    = "the request took too long or stopped arriving; try again"
	msgUnreadable = "the request body could not be read"
	msgMalformed  = `send one JSON object with only "name" (a string) and "expires_in_days" (a whole number)`
	msgBadText    = "the request body holds text that is not valid Unicode"
	msgInternal   = "internal error"
)

// msgTooMany is the message of the 409 duplicate past apikeys.MaxLive live
// keys: this adapter's own fixed text, not the domain error's.
var msgTooMany = fmt.Sprintf("you already have %d live API keys, the most allowed; revoke one first", apikeys.MaxLive)

// handlers serves the API key routes over one apikeys.Service.
type handlers struct {
	svc       *apikeys.Service
	displayTZ string
}

// createRequest is the body of POST /api/keys. Both members are pointers
// so a missing or null member is told apart from "" and 0.
type createRequest struct {
	Name          *string `json:"name"`
	ExpiresInDays *int    `json:"expires_in_days"`
}

// keyJSON is one key of GET /api/keys and the core of the create answer
// (ADR 0014 decision 8): never the key's hash nor its hosted domain.
// LastUsedAt is null when the key was never used.
type keyJSON struct {
	ID         int64   `json:"id"`
	Name       string  `json:"name"`
	Owner      string  `json:"owner"`
	Prefix     string  `json:"prefix"`
	Scope      string  `json:"scope"`
	CreatedAt  string  `json:"created_at"`
	LastUsedAt *string `json:"last_used_at"`
	ExpiresAt  string  `json:"expires_at"`
}

// listBody is the answer of GET /api/keys.
type listBody struct {
	Keys      []keyJSON `json:"keys"`
	DisplayTZ string    `json:"display_tz"`
}

// createdBody is the answer of POST /api/keys: the key's members and the
// full key, the only time it is returned.
type createdBody struct {
	keyJSON
	Key string `json:"key"`
}

// toJSON returns the JSON form of k, times in UTC.
func toJSON(k apikeys.Key) keyJSON {
	j := keyJSON{
		ID:        k.ID,
		Name:      k.Name,
		Owner:     k.Owner,
		Prefix:    k.Prefix,
		Scope:     k.Scope,
		CreatedAt: formatTime(k.CreatedAt),
		ExpiresAt: formatTime(k.ExpiresAt),
	}
	if k.LastUsedAt != nil {
		at := formatTime(*k.LastUsedAt)
		j.LastUsedAt = &at
	}
	return j
}

// formatTime is t in RFC 3339, in UTC.
func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// list answers GET /api/keys with the live keys the caller may see and
// DISPLAY_TZ.
func (hs *handlers) list(w http.ResponseWriter, r *http.Request) {
	p, ok := principal(w, r)
	if !ok {
		return
	}
	keys, err := hs.svc.List(r.Context(), p)
	if err != nil {
		fail(w, r, "list", err)
		return
	}
	out := listBody{
		// Never null.
		Keys:      make([]keyJSON, 0, len(keys)),
		DisplayTZ: hs.displayTZ,
	}
	for _, k := range keys {
		out.Keys = append(out.Keys, toJSON(k))
	}
	writeJSON(w, http.StatusOK, out)
}

// create answers POST /api/keys: 201 with the key, once.
func (hs *handlers) create(w http.ResponseWriter, r *http.Request) {
	p, ok := principal(w, r)
	if !ok {
		return
	}
	var req createRequest
	if !readBody(w, r, &req, apikeys.FieldName, apikeys.FieldExpiresInDays) {
		return
	}
	if req.Name == nil || req.ExpiresInDays == nil {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return
	}
	k, key, err := hs.svc.Create(r.Context(), p, *req.Name, *req.ExpiresInDays)
	if err != nil {
		fail(w, r, "create", err)
		return
	}
	writeJSON(w, http.StatusCreated, createdBody{keyJSON: toJSON(k), Key: key})
}

// revoke answers POST /api/keys/{id}/revoke: 204 with no body. It never
// reads the request body.
func (hs *handlers) revoke(w http.ResponseWriter, r *http.Request) {
	p, ok := principal(w, r)
	if !ok {
		return
	}
	id, ok := keyID(w, r)
	if !ok {
		return
	}
	if err := hs.svc.Revoke(r.Context(), p, id); err != nil {
		fail(w, r, "revoke", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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

// keyID returns the {id} of the path, or answers 404 when it is not a
// positive decimal number written the one way strconv.FormatInt writes it,
// as no key has such an id. The answer is the one an unknown id gets.
func keyID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgNotFound)
		return 0, false
	}
	return id, true
}

// readBody reads r's body, at most MaxBodyBytes, as one JSON object into
// dst. The object's members must be among members, spelled exactly (no
// case folding) and each at most once; anything after the object is
// refused. A body that is not valid UTF-8, or escapes a UTF-16 surrogate
// without its pair, is refused too: encoding/json would replace either
// with U+FFFD and store a name nobody typed. It answers the refusal itself
// and returns false: 413 too_large over the bound, 400 bad_request for a
// stalled, unreadable or malformed body, including one that is not an
// object (such as null). The caller checks that the required members are
// there and not null.
func readBody(w http.ResponseWriter, r *http.Request, dst any, members ...string) bool {
	body, berr := httpserver.ReadSmallBody(w, r, MaxBodyBytes)
	switch berr {
	case httpserver.BodyOK:
	case httpserver.BodyTooLarge:
		httpserver.WriteJSONError(w, http.StatusRequestEntityTooLarge, "too_large", msgTooLarge)
		return false
	case httpserver.BodyStalled:
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgStalled)
		return false
	default:
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgUnreadable)
		return false
	}
	if !utf8.Valid(body) || !pairedSurrogates(body) {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgBadText)
		return false
	}
	if !exactMembers(body, members) {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return false
	}
	return true
}

// exactMembers reports whether body is one JSON object whose member
// names, after unescaping, are each one of allowed, spelled exactly, and
// appear at most once. encoding/json alone would match names ignoring case
// and keep the last of duplicate names; this walk refuses both before
// decoding. Values are only skipped here; decoding checks their types.
func exactMembers(body []byte, allowed []string) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool, len(allowed))
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return false
		}
		name, ok := tok.(string)
		if !ok || !slices.Contains(allowed, name) || seen[name] {
			return false
		}
		seen[name] = true
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return false
		}
	}
	tok, err := dec.Token()
	return err == nil && tok == json.Delim('}')
}

// fail answers err with the envelope of ADR 0007 §6 and the codes of ADR
// 0007 §6, 0008 and 0012 §8 (ADR 0014 decision 8). An InvalidError
// answers 400 with its fixed reason, which never quotes the input, and is
// not logged. ErrTooMany answers 409 duplicate with this adapter's own
// fixed message. Any error it does not know is a fault: it is logged with
// the request logger and answered 500 internal, with no detail. The
// service's errors never hold a key.
func fail(w http.ResponseWriter, r *http.Request, op string, err error) {
	var inv *apikeys.InvalidError
	switch {
	case errors.As(err, &inv):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", inv.Reason)
	case errors.Is(err, apikeys.ErrTooMany):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgTooMany)
	case errors.Is(err, apikeys.ErrNotFound):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgNotFound)
	default:
		ctx := r.Context()
		logging.FromContext(ctx).LogAttrs(ctx, faultLevel(ctx), "API key request failed",
			slog.String("op", op), slog.String("error", err.Error()))
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
	}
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
// because the create answer holds the one-time key (ADR 0014 decision 8).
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

// pairedSurrogates reports whether every \u escape of a UTF-16 surrogate in
// body is part of a pair: a high surrogate (D800–DBFF) followed at once by
// an escaped low one (DC00–DFFF). A backslash appears in valid JSON only
// inside a string, where it starts an escape, so walking the escapes left
// to right needs no string state; "\\" is skipped whole, so the text
// "\\ud800" is an escaped backslash and "ud800", not an escape. A body that
// is not JSON at all is left for the decoder to refuse.
func pairedSurrogates(body []byte) bool {
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' {
			continue
		}
		u, ok := escapedUnit(body, i)
		if !ok {
			i++ // a two-byte escape such as \\ or \"
			continue
		}
		switch {
		case u >= 0xD800 && u <= 0xDBFF:
			lo, ok := escapedUnit(body, i+6)
			if !ok || lo < 0xDC00 || lo > 0xDFFF {
				return false
			}
			i += 11
		case u >= 0xDC00 && u <= 0xDFFF:
			return false
		default:
			i += 5
		}
	}
	return true
}

// escapedUnit returns the UTF-16 code unit of the \u escape at body[i:],
// and false when body[i:] does not start with a backslash, "u" and four
// hex digits.
func escapedUnit(body []byte, i int) (uint16, bool) {
	if i+6 > len(body) || body[i] != '\\' || body[i+1] != 'u' {
		return 0, false
	}
	var u uint16
	for _, c := range body[i+2 : i+6] {
		var d byte
		switch {
		case c >= '0' && c <= '9':
			d = c - '0'
		case c >= 'a' && c <= 'f':
			d = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			d = c - 'A' + 10
		default:
			return 0, false
		}
		u = u<<4 | uint16(d)
	}
	return u, true
}
