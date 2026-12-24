package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// The query parameters of the read routes (ADR 0027 decisions 3 and 4).
const (
	paramFilter = "filter"
	paramOffset = "offset"
	paramRun    = "run"
)

// Fixed messages of the read routes' answers. None quotes the request.
const (
	msgStepNotFound   = "step not found"
	msgBadListQuery   = "the investigations list takes filter (all, open or failed) and offset, each at most once"
	msgBadDetailQuery = "an investigation takes run, a run number, at most once"
	msgBadStepQuery   = "a step takes no query parameter"
)

// screenHandlers serves the reads of the Investigations screen over one
// ScreenReader.
type screenHandlers struct {
	reads  investigations.ScreenReader
	screen ScreenSettings
	log    *slog.Logger
}

// list answers GET /api/investigations (ADR 0027 decision 3).
func (hs *screenHandlers) list(w http.ResponseWriter, r *http.Request) {
	if _, ok := principal(w, r); !ok {
		return
	}
	q, ok := listQuery(r.URL.RawQuery)
	if !ok {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgBadListQuery)
		return
	}
	page, err := hs.reads.List(r.Context(), q)
	if err != nil {
		fault(w, r, hs.log, msgReadFault, "list", err)
		return
	}
	writeOK(w, toList(page, hs.screen.DisplayTZ))
}

// detail answers GET /api/investigations/{id} (ADR 0027 decision 4).
func (hs *screenHandlers) detail(w http.ResponseWriter, r *http.Request) {
	if _, ok := principal(w, r); !ok {
		return
	}
	id, ok := pathID(r.PathValue("id"), 64)
	if !ok {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgInvestigationNotFound)
		return
	}
	run, ok := detailQuery(r.URL.RawQuery)
	if !ok {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgBadDetailQuery)
		return
	}
	d, found, err := hs.reads.Detail(r.Context(), id, run)
	switch {
	case err != nil:
		fault(w, r, hs.log, msgReadFault, "detail", err, slog.Int64("investigation_id", id))
	case !found:
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgInvestigationNotFound)
	default:
		writeOK(w, toDetail(d, hs.screen))
	}
}

// step answers GET /api/investigations/{id}/runs/{number}/steps/{seq} (ADR
// 0027 decision 5).
func (hs *screenHandlers) step(w http.ResponseWriter, r *http.Request) {
	if _, ok := principal(w, r); !ok {
		return
	}
	id, okID := pathID(r.PathValue("id"), 64)
	number, okNumber := pathID(r.PathValue("number"), strconv.IntSize)
	seq, okSeq := pathID(r.PathValue("seq"), strconv.IntSize)
	if !okID || !okNumber || !okSeq {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgStepNotFound)
		return
	}
	if q, err := url.ParseQuery(r.URL.RawQuery); err != nil || len(q) != 0 {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgBadStepQuery)
		return
	}
	s, found, err := hs.reads.Step(r.Context(), id, int(number), int(seq))
	switch {
	case err != nil:
		fault(w, r, hs.log, msgReadFault, "step", err, slog.Int64("investigation_id", id),
			slog.Int64("number", number), slog.Int64("seq", seq))
	case !found:
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgStepNotFound)
	default:
		writeOK(w, stepBody{DisplayTZ: hs.screen.DisplayTZ, Step: toStep(s)})
	}
}

// listQuery parses the query of the list (ADR 0027 decision 3): filter all
// (the default), open or failed, and offset a canonical decimal, each at
// most once and nothing else. It reports false for anything else.
func listQuery(rawQuery string) (investigations.ListQuery, bool) {
	q := investigations.ListQuery{Filter: investigations.FilterAll}
	params, err := url.ParseQuery(rawQuery)
	if err != nil {
		return investigations.ListQuery{}, false
	}
	for key, values := range params {
		if len(values) != 1 {
			return investigations.ListQuery{}, false
		}
		v := values[0]
		switch key {
		case paramFilter:
			switch f := investigations.ListFilter(v); f {
			case investigations.FilterAll, investigations.FilterOpen, investigations.FilterFailed:
				q.Filter = f
			default:
				return investigations.ListQuery{}, false
			}
		case paramOffset:
			if v == "0" {
				continue // the default, and the one canonical decimal pathID refuses
			}
			n, ok := pathID(v, 64)
			if !ok {
				return investigations.ListQuery{}, false
			}
			q.Offset = n
		default:
			return investigations.ListQuery{}, false
		}
	}
	return q, true
}

// detailQuery parses the query of the detail (ADR 0027 decision 4): run, a
// canonical positive decimal, at most once and nothing else. It returns 0,
// the latest run, when run is absent, and reports false for anything else.
func detailQuery(rawQuery string) (int, bool) {
	params, err := url.ParseQuery(rawQuery)
	if err != nil {
		return 0, false
	}
	run := 0
	for key, values := range params {
		if key != paramRun || len(values) != 1 {
			return 0, false
		}
		n, ok := pathID(values[0], strconv.IntSize)
		if !ok {
			return 0, false
		}
		run = int(n)
	}
	return run, true
}

// noStore serves next with Cache-Control: no-store on every answer,
// refusals included. The /api guard sets it too (ADR 0007 §6); it is set
// here as well so no answer depends on the guard for it.
func noStore(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	})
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
