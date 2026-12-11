package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// msgInternal is the message of a 500 answer. It quotes nothing.
const msgInternal = "internal error"

// serverBody is the answer of GET /api/settings/server: one member per row
// of serverconfig.View and no other member (ADR 0019 decision 2). A ticket
// that adds a row adds its member here and to the adapter test's row list.
type serverBody struct {
	AllowedPeople  int      `json:"allowed_people"`
	AllowedDomains []string `json:"allowed_domains"`
	Admins         []string `json:"admins"`
}

// writeJSON writes v as JSON with status and Cache-Control: no-store. The
// /api guard sets no-store too (ADR 0007 §6); it is set here as well so the
// answer never depends on the guard for it.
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
