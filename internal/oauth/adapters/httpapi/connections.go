package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// Route patterns of the connections API (ADR 0014 decision 9).
const (
	connectionsPattern      = "GET /api/connections"
	revokeConnectionPattern = "POST /api/connections/{id}/revoke"
)

// Messages of the connections API. None quotes the request.
const (
	msgConnectionNotFound = "connection not found"
	msgInternal           = "internal error"
)

// apiMux is where the connections API is mounted: the inner mux behind the
// /api guard (the sign-in adapter's Handlers).
type apiMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// registerConnectionRoutes mounts the MCP connections API on h, behind its
// guard (ADR 0014 decision 9, applying ADR 0011 §3). displayTZ is
// DISPLAY_TZ, returned beside the items (ADR 0001 §2). Any signed-in person
// may call both routes: a member for their own connections, an admin for
// everyone's.
//
// The guard (ADR 0007 §6) has already checked the session, the allowlist
// and, on the POST, the CSRF token, and put the Principal in the request
// context; the /api body policy (ADR 0009) around it bounds the body,
// which the revoke route never reads. Every answer carries Cache-Control:
// no-store.
//
// # GET /api/connections
//
// 200 with the live connections the caller may see (neither revoked nor
// expired), newest first, and DISPLAY_TZ. Times are RFC 3339 in UTC;
// last_used_at is null when the connection was never used. app is the
// client's registered name, "" when it gave none, and is shown as text
// only (ADR 0014 decision 11). No token, hash, client id or full redirect
// URI is returned.
//
//	{"connections": [
//	  {"id": 7, "app": "Claude Code", "redirect_host": "127.0.0.1:53172",
//	   "loopback": true, "email": "ana@example.com",
//	   "created_at": "2026-12-01T09:00:00Z", "last_used_at": null,
//	   "expires_at": "2026-12-31T09:00:00Z"}],
//	 "display_tz": "Asia/Ho_Chi_Minh"}
//
// # POST /api/connections/{id}/revoke
//
// 204 with no body once the connection is revoked: its tokens are deleted
// and its grace entries dropped, so its access token is refused on the
// next request. It is idempotent: a connection the caller may revoke that
// is already revoked or expired answers 204 and changes nothing.
//
// # Errors
//
// The envelope of ADR 0007 §6, with no new code:
//
//   - 404 not_found: an unknown id, an id that is not a positive decimal
//     number written the canonical way, and for a member another person's
//     connection. All answer the same bytes, so a member learns nothing of
//     other people's connections.
//   - 500 internal: anything else, logged without the request's values.
func registerConnectionRoutes(h apiMux, svc *oauth.Service, displayTZ string) {
	c := &connectionHandlers{svc: svc, displayTZ: displayTZ}
	h.HandleAPI(connectionsPattern, http.HandlerFunc(c.list))
	h.HandleAPI(revokeConnectionPattern, http.HandlerFunc(c.revoke))
}

// connectionHandlers serves the connections API over one oauth.Service.
type connectionHandlers struct {
	svc       *oauth.Service
	displayTZ string
}

// connectionJSON is one item of GET /api/connections (ADR 0014 decision
// 9): exactly these members.
type connectionJSON struct {
	ID           int64   `json:"id"`
	App          string  `json:"app"`
	RedirectHost string  `json:"redirect_host"`
	Loopback     bool    `json:"loopback"`
	Email        string  `json:"email"`
	CreatedAt    string  `json:"created_at"`
	LastUsedAt   *string `json:"last_used_at"`
	ExpiresAt    string  `json:"expires_at"`
}

// connectionsBody is the answer of GET /api/connections.
type connectionsBody struct {
	Connections []connectionJSON `json:"connections"`
	DisplayTZ   string           `json:"display_tz"`
}

// toConnectionJSON returns the JSON form of v.
func toConnectionJSON(v oauth.ConnectionView) connectionJSON {
	j := connectionJSON{
		ID:           v.ID,
		App:          v.App,
		RedirectHost: v.RedirectHost,
		Loopback:     v.Loopback,
		Email:        v.Email,
		CreatedAt:    rfc3339(v.CreatedAt),
		ExpiresAt:    rfc3339(v.ExpiresAt),
	}
	if v.LastUsedAt != nil {
		at := rfc3339(*v.LastUsedAt)
		j.LastUsedAt = &at
	}
	return j
}

// rfc3339 formats t as RFC 3339 in UTC.
func rfc3339(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// list answers GET /api/connections with the connections the caller may
// see and DISPLAY_TZ.
func (c *connectionHandlers) list(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		// The guard puts the Principal there; kept so the handler never
		// lists without knowing for whom.
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	views, err := c.svc.Connections(r.Context(), p)
	if err != nil {
		apiFault(w, r, "list connections", err)
		return
	}
	out := connectionsBody{
		// Never null.
		Connections: make([]connectionJSON, 0, len(views)),
		DisplayTZ:   c.displayTZ,
	}
	for _, v := range views {
		out.Connections = append(out.Connections, toConnectionJSON(v))
	}
	writeAPIJSON(w, http.StatusOK, out)
}

// revoke answers POST /api/connections/{id}/revoke (ADR 0014 decision 9).
func (c *connectionHandlers) revoke(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	id, ok := connectionID(r)
	if !ok {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgConnectionNotFound)
		return
	}
	err := c.svc.RevokeOwned(r.Context(), p, id)
	switch {
	case errors.Is(err, oauth.ErrNotFound):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgConnectionNotFound)
	case err != nil:
		apiFault(w, r, "revoke connection", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// connectionID returns the {id} of r's path when it is a positive decimal
// number written the one way strconv.FormatInt writes it; no connection
// has any other id.
func connectionID(r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, false
	}
	return id, true
}

// apiFault logs err with the request logger and answers 500 internal with
// no detail. err comes from the service and the store, never from the
// request, and holds no token (ADR 0011 §17).
func apiFault(w http.ResponseWriter, r *http.Request, op string, err error) {
	ctx := r.Context()
	logging.FromContext(ctx).LogAttrs(context.WithoutCancel(ctx), faultLevel(ctx), "connection request failed",
		slog.String("op", op), slog.String("error", err.Error()))
	httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
}

// writeAPIJSON writes v as JSON with status. The /api guard sets
// Cache-Control: no-store (ADR 0007 §6).
func writeAPIJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	w.Header().Set("Content-Type", contentTypeJSON)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
