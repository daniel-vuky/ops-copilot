package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// maxIgnoreBody bounds the JSON body of an ignore (ADR 0020 decision 16).
const maxIgnoreBody = 4 << 10

// The list parameters (ADR 0020 decision 16).
const (
	paramState    = "state"
	paramProject  = "project"
	paramZeroWire = "zero_wire"
	paramOffset   = "offset"
)

// Fixed messages of the answers. None quotes the request.
const (
	msgFindingNotFound = "finding not found"
	msgProjectNotFound = "project not found"
	msgBadQuery        = "the findings list takes state (open, new or ignored), project, zero_wire=1 and offset, each at most once"
	msgTooLarge        = "the request body is larger than 4 KiB"
	msgStalled         = "the request took too long or stopped arriving; try again"
	msgUnreadable      = "the request body could not be read"
	msgMalformed       = "send one JSON object with reason, a string"
	msgBadReason       = "the reason must be 1 to 500 bytes of text on one line, without control characters"
	msgScanActive      = "a scan is already queued or running"
	msgInternal        = "internal error"
)

// handlers serves the CVE routes over one cve.Service.
type handlers struct {
	svc       *cve.Service
	displayTZ string
}

// ignoreRequest is the body of an ignore. Its one member is required; a
// missing or null one is refused.
type ignoreRequest struct {
	Reason *string `json:"reason"`
}

// list answers GET /api/cve/findings.
func (hs *handlers) list(w http.ResponseWriter, r *http.Request) {
	f, ok := listFilter(r.URL.RawQuery)
	if !ok {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgBadQuery)
		return
	}
	res, err := hs.svc.List(r.Context(), f)
	if err != nil {
		fail(w, r, "list", msgProjectNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, toList(res, hs.displayTZ, hs.svc.ZeroWireEnabled(), f.Offset == 0))
}

// finding answers GET /api/cve/findings/{id}.
func (hs *handlers) finding(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	f, err := hs.svc.Finding(r.Context(), id)
	if err != nil {
		fail(w, r, "finding", msgFindingNotFound, err)
		return
	}
	at, fetched, err := hs.svc.LastFetched(r.Context())
	if err != nil {
		fail(w, r, "finding", msgFindingNotFound, err)
		return
	}
	zw := findingZeroWire{Enabled: hs.svc.ZeroWireEnabled()}
	if fetched {
		zw.FetchedAt = optTime(&at)
	}
	writeJSON(w, http.StatusOK, oneFindingJSON{DisplayTZ: hs.displayTZ, Finding: toFinding(f), ZeroWire: zw})
}

// ignore answers POST /api/cve/findings/{id}/ignore: 200 and the finding.
func (hs *handlers) ignore(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	req, ok := readIgnore(w, r)
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	f, err := hs.svc.Ignore(r.Context(), id, p.Email, *req.Reason)
	if err != nil {
		fail(w, r, "ignore", msgFindingNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, changedJSON{DisplayTZ: hs.displayTZ, Finding: toFinding(f)})
}

// reopen answers POST /api/cve/findings/{id}/reopen: 200 and the finding.
// It reads no body.
func (hs *handlers) reopen(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	f, err := hs.svc.Reopen(r.Context(), id)
	if err != nil {
		fail(w, r, "reopen", msgFindingNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, changedJSON{DisplayTZ: hs.displayTZ, Finding: toFinding(f)})
}

// scan answers POST /api/cve/scan: 202 and {}, or 409 duplicate while a
// scan is queued or running (ADR 0020 decision 2). It reads no body.
func (hs *handlers) scan(w http.ResponseWriter, r *http.Request) {
	if err := hs.svc.ScanNow(r.Context()); err != nil {
		fail(w, r, "scan", msgFindingNotFound, err)
		return
	}
	writeJSON(w, http.StatusAccepted, struct{}{})
}

// projects answers GET /api/cve/projects.
func (hs *handlers) projects(w http.ResponseWriter, r *http.Request) {
	pcs, err := hs.svc.ProjectCounts(r.Context())
	if err != nil {
		fail(w, r, "projects", msgProjectNotFound, err)
		return
	}
	out := projectsJSON{Projects: make([]projectCountJSON, 0, len(pcs))}
	for _, pc := range pcs {
		out.Projects = append(out.Projects, projectCountJSON{ProjectID: pc.ProjectID, Open: pc.Open, New: pc.New})
	}
	writeJSON(w, http.StatusOK, out)
}

// listFilter parses the query of the list (ADR 0020 decision 16): state
// open (the default), new or ignored; project a canonical positive
// decimal; zero_wire only "1"; offset a canonical decimal; each at most
// once and nothing else. It reports false for anything else.
func listFilter(rawQuery string) (cve.ListFilter, bool) {
	f := cve.ListFilter{State: cve.FilterOpen}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return cve.ListFilter{}, false
	}
	for key, values := range q {
		if len(values) != 1 {
			return cve.ListFilter{}, false
		}
		v := values[0]
		switch key {
		case paramState:
			switch v {
			case cve.FilterOpen, cve.FilterNew, cve.FilterIgnored:
				f.State = v
			default:
				return cve.ListFilter{}, false
			}
		case paramProject:
			id, ok := canonical(v)
			if !ok || id == 0 {
				return cve.ListFilter{}, false
			}
			f.ProjectID = id
		case paramZeroWire:
			if v != "1" {
				return cve.ListFilter{}, false
			}
			f.ZeroWire = true
		case paramOffset:
			n, ok := canonical(v)
			if !ok {
				return cve.ListFilter{}, false
			}
			f.Offset = int(n)
		default:
			return cve.ListFilter{}, false
		}
	}
	return f, true
}

// canonical parses s, a non-negative decimal written the one way
// strconv.FormatInt writes it (no sign, no leading zero), and reports
// whether it is one.
func canonical(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != s {
		return 0, false
	}
	return n, true
}

// pathID returns the finding id of the path, or answers 404 not_found when
// it is not a canonical positive decimal, as no finding has such an id
// (ADR 0020 decision 16).
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := canonical(r.PathValue("id"))
	if !ok || id == 0 {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgFindingNotFound)
		return 0, false
	}
	return id, true
}

// readIgnore reads the body of an ignore: one JSON object of at most
// maxIgnoreBody whose one member is reason, a string, spelled exactly and
// once, with nothing after it. It answers the refusal itself and returns
// false: 413 too_large over the bound, 400 bad_request for anything else.
func readIgnore(w http.ResponseWriter, r *http.Request) (ignoreRequest, bool) {
	body, berr := httpserver.ReadSmallBody(w, r, maxIgnoreBody)
	switch berr {
	case httpserver.BodyOK:
	case httpserver.BodyTooLarge:
		httpserver.WriteJSONError(w, http.StatusRequestEntityTooLarge, "too_large", msgTooLarge)
		return ignoreRequest{}, false
	case httpserver.BodyStalled:
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgStalled)
		return ignoreRequest{}, false
	default:
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgUnreadable)
		return ignoreRequest{}, false
	}
	var req ignoreRequest
	if !decodeExact(body, &req, "reason") || req.Reason == nil {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformed)
		return ignoreRequest{}, false
	}
	return req, true
}

// decodeExact decodes body, one JSON object whose members are each one of
// members, spelled exactly and at most once, into dst, and reports whether
// it could. Anything after the object fails.
func decodeExact(body []byte, dst any, members ...string) bool {
	if !exactMembers(body, members) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return false
	}
	_, err := dec.Token()
	return errors.Is(err, io.EOF)
}

// exactMembers reports whether body is one JSON object whose member names,
// after unescaping, are each one of allowed, spelled exactly, and appear at
// most once. encoding/json alone would match names ignoring case and keep
// the last of duplicate names; this walk refuses both before decoding.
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
		if !ok || seen[name] || !slices.Contains(allowed, name) {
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
// 0020 decision 16; notFound is the message of a 404. Any error it does
// not know is a fault: it is logged at error with the request logger, op
// and the error's text, and answered 500 internal with no detail. The
// service's error texts hold no package, advisory, project name, reason
// or email (ADR 0020 decision 17).
func fail(w http.ResponseWriter, r *http.Request, op, notFound string, err error) {
	switch {
	case errors.Is(err, cve.ErrNotFound):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", notFound)
	case errors.Is(err, cve.ErrBadReason):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgBadReason)
	case errors.Is(err, cve.ErrScanActive):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgScanActive)
	default:
		ctx := r.Context()
		logging.FromContext(ctx).LogAttrs(ctx, faultLevel(ctx), "cve request failed",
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

// writeJSON writes v as JSON with status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// signedIn serves next only with a Principal in the context, which the
// /api guard puts there, and answers 500 internal for a route mounted
// outside the guard.
func signedIn(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := auth.PrincipalFrom(r.Context()); !ok {
			httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
			return
		}
		next(w, r)
	})
}
