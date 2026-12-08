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

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// Fixed messages of the answers. None quotes the request.
const (
	msgNotFound   = "project not found"
	msgTooLarge   = "the request body is larger than 64 KiB"
	msgStalled    = "the request took too long or stopped arriving; try again"
	msgUnreadable = "the request body could not be read"
	msgMalformed  = "send one JSON object with only the members this route takes, of the right types"
	msgBuiltin    = "the Unassigned project cannot be renamed and has no New Relic apps, resource groups or repositories"
	msgInternal   = "internal error"
)

// fieldLabels names each field of projects in messages.
var fieldLabels = map[string]string{
	projects.FieldName:           "project name",
	projects.FieldNewRelicApps:   "New Relic app",
	projects.FieldResourceGroups: "resource group",
	projects.FieldRepositories:   "repository",
	projects.FieldRecipients:     "report recipient",
}

// handlers serves the project routes over one projects.Service.
type handlers struct {
	svc *projects.Service
}

// coreRequest is the body of POST /api/projects and PUT /api/projects/{id}.
// Every member is required; a missing or null one is refused, so a client
// that leaves a list out never clears it by accident.
type coreRequest struct {
	Name           *string   `json:"name"`
	NewRelicApps   *[]string `json:"newrelic_apps"`
	ResourceGroups *[]string `json:"resource_groups"`
}

// repositoriesRequest is the body of PUT /api/projects/{id}/repositories.
type repositoriesRequest struct {
	Repositories *[]string `json:"repositories"`
}

// recipientsRequest is the body of PUT /api/projects/{id}/recipients.
type recipientsRequest struct {
	Recipients *[]string `json:"recipients"`
}

// summaryJSON is one project of GET /api/projects.
type summaryJSON struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	Builtin            bool   `json:"builtin"`
	NewRelicAppCount   int    `json:"newrelic_app_count"`
	ResourceGroupCount int    `json:"resource_group_count"`
	RepositoryCount    int    `json:"repository_count"`
	RecipientCount     int    `json:"recipient_count"`
	AlertCount         int    `json:"alert_count"`
}

// listBody is the answer of GET /api/projects.
type listBody struct {
	Projects []summaryJSON `json:"projects"`
}

// projectJSON is the project of every other answer, with all its lists.
type projectJSON struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	Builtin        bool     `json:"builtin"`
	NewRelicApps   []string `json:"newrelic_apps"`
	ResourceGroups []string `json:"resource_groups"`
	Repositories   []string `json:"repositories"`
	Recipients     []string `json:"recipients"`
	CreatedAt      string   `json:"created_at"`
	UpdatedAt      string   `json:"updated_at"`
}

// toJSON returns the JSON form of p: lists never null, times in UTC.
func toJSON(p projects.Project) projectJSON {
	return projectJSON{
		ID:             p.ID,
		Name:           p.Name,
		Builtin:        p.Builtin,
		NewRelicApps:   nonNil(p.NewRelicApps),
		ResourceGroups: nonNil(p.ResourceGroups),
		Repositories:   nonNil(p.Repositories),
		Recipients:     nonNil(p.Recipients),
		CreatedAt:      p.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:      p.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// nonNil returns s, or an empty list for nil, so the JSON is [] not null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// list answers GET /api/projects.
func (hs *handlers) list(w http.ResponseWriter, r *http.Request) {
	all, err := hs.svc.List(r.Context())
	if err != nil {
		fail(w, r, "list", err)
		return
	}
	out := listBody{Projects: make([]summaryJSON, 0, len(all))}
	for _, s := range all {
		out.Projects = append(out.Projects, summaryJSON{
			ID:                 s.ID,
			Name:               s.Name,
			Builtin:            s.Builtin,
			NewRelicAppCount:   s.NewRelicApps,
			ResourceGroupCount: s.ResourceGroups,
			RepositoryCount:    s.Repositories,
			RecipientCount:     s.Recipients,
			AlertCount:         s.AlertCount,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// get answers GET /api/projects/{id}.
func (hs *handlers) get(w http.ResponseWriter, r *http.Request) {
	id, ok := projectID(w, r)
	if !ok {
		return
	}
	p, err := hs.svc.Get(r.Context(), id)
	if err != nil {
		fail(w, r, "get", err)
		return
	}
	writeJSON(w, http.StatusOK, toJSON(p))
}

// create answers POST /api/projects: 201 and the new project.
func (hs *handlers) create(w http.ResponseWriter, r *http.Request) {
	c, ok := readCore(w, r)
	if !ok {
		return
	}
	p, err := hs.svc.Create(r.Context(), c)
	if err != nil {
		fail(w, r, "create", err)
		return
	}
	writeJSON(w, http.StatusCreated, toJSON(p))
}

// updateCore answers PUT /api/projects/{id}: 200 and the project.
func (hs *handlers) updateCore(w http.ResponseWriter, r *http.Request) {
	id, ok := projectID(w, r)
	if !ok {
		return
	}
	c, ok := readCore(w, r)
	if !ok {
		return
	}
	p, err := hs.svc.UpdateCore(r.Context(), id, c)
	if err != nil {
		fail(w, r, "update core", err)
		return
	}
	writeJSON(w, http.StatusOK, toJSON(p))
}

// setRepositories answers PUT /api/projects/{id}/repositories (admins
// only, through RequireAdmin): 200 and the project.
func (hs *handlers) setRepositories(w http.ResponseWriter, r *http.Request) {
	id, ok := projectID(w, r)
	if !ok {
		return
	}
	var req repositoriesRequest
	if !readBody(w, r, &req, projects.FieldRepositories) {
		return
	}
	if req.Repositories == nil {
		missing(w, projects.FieldRepositories)
		return
	}
	p, err := hs.svc.SetRepositories(r.Context(), id, *req.Repositories)
	if err != nil {
		fail(w, r, "set repositories", err)
		return
	}
	writeJSON(w, http.StatusOK, toJSON(p))
}

// setRecipients answers PUT /api/projects/{id}/recipients (admins only,
// through RequireAdmin): 200 and the project.
func (hs *handlers) setRecipients(w http.ResponseWriter, r *http.Request) {
	id, ok := projectID(w, r)
	if !ok {
		return
	}
	var req recipientsRequest
	if !readBody(w, r, &req, projects.FieldRecipients) {
		return
	}
	if req.Recipients == nil {
		missing(w, projects.FieldRecipients)
		return
	}
	p, err := hs.svc.SetRecipients(r.Context(), id, *req.Recipients)
	if err != nil {
		fail(w, r, "set recipients", err)
		return
	}
	writeJSON(w, http.StatusOK, toJSON(p))
}

// readCore reads a coreRequest, or answers 400 and returns false when a
// member is missing or the body is refused.
func readCore(w http.ResponseWriter, r *http.Request) (projects.Core, bool) {
	var req coreRequest
	if !readBody(w, r, &req, projects.FieldName, projects.FieldNewRelicApps, projects.FieldResourceGroups) {
		return projects.Core{}, false
	}
	switch {
	case req.Name == nil:
		missing(w, projects.FieldName)
	case req.NewRelicApps == nil:
		missing(w, projects.FieldNewRelicApps)
	case req.ResourceGroups == nil:
		missing(w, projects.FieldResourceGroups)
	default:
		return projects.Core{Name: *req.Name, NewRelicApps: *req.NewRelicApps, ResourceGroups: *req.ResourceGroups}, true
	}
	return projects.Core{}, false
}

// readBody reads r's body, at most MaxBodyBytes, as one JSON object into
// dst. The object's members must be among members, spelled exactly (no
// case folding) and each at most once; anything after the object is
// refused. It answers the refusal itself and returns false: 413 too_large
// over the bound, 400 bad_request for a stalled, unreadable or malformed
// body, including one that is not an object (such as null). The caller
// checks that the required members are there and not null.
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

// missing answers 400 bad_request for a required member that is absent or
// null.
func missing(w http.ResponseWriter, field string) {
	writeFieldError(w, http.StatusBadRequest, errorDetail{
		Code:    "bad_request",
		Message: fmt.Sprintf("send %s as a JSON %s", field, kindOf(field)),
		Field:   field,
	})
}

// kindOf is the JSON type of a request member.
func kindOf(field string) string {
	if field == projects.FieldName {
		return "string"
	}
	return "list of strings"
}

// projectID returns the {id} of the path, or answers 404 when it is not a
// positive decimal number written the one way strconv.FormatInt writes it,
// as no project has such an id (ADR 0012 §4).
func projectID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgNotFound)
		return 0, false
	}
	return id, true
}

// fail answers err with the envelope of ADR 0007 §6 and the codes of ADR
// 0007 §6 and ADR 0008 (ADR 0012 §4). An InvalidError or DuplicateError
// answers with its field and entry and is never logged, since it quotes
// user input. Any error it does not know is a fault: it is logged with the
// request logger and answered 500 internal, with no detail.
func fail(w http.ResponseWriter, r *http.Request, op string, err error) {
	var (
		inv *projects.InvalidError
		dup *projects.DuplicateError
	)
	switch {
	case errors.As(err, &dup):
		writeFieldError(w, http.StatusConflict, errorDetail{
			Code: "duplicate", Message: duplicateMessage(dup), Field: dup.Field, Entry: dup.Entry,
		})
	case errors.As(err, &inv):
		writeFieldError(w, http.StatusBadRequest, errorDetail{
			Code: "bad_request", Message: invalidMessage(inv), Field: inv.Field, Entry: inv.Entry,
		})
	case errors.Is(err, projects.ErrBuiltin):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgBuiltin)
	case errors.Is(err, projects.ErrNotFound):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", msgNotFound)
	default:
		ctx := r.Context()
		logging.FromContext(ctx).LogAttrs(ctx, faultLevel(ctx), "project request failed",
			slog.String("op", op), slog.String("error", err.Error()))
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
	}
}

// invalidMessage names the refused entry, when there is one, and the rule
// it breaks.
func invalidMessage(inv *projects.InvalidError) string {
	if inv.Entry == "" {
		return inv.Reason
	}
	return fmt.Sprintf("%s %q: %s", label(inv.Field), inv.Entry, inv.Reason)
}

// duplicateMessage names the entry and the project that owns it.
func duplicateMessage(dup *projects.DuplicateError) string {
	if dup.Field == projects.FieldName {
		return fmt.Sprintf("project name %q is taken by project %q", dup.Entry, dup.Project)
	}
	return fmt.Sprintf("%s %q already belongs to project %q", label(dup.Field), dup.Entry, dup.Project)
}

// label is the name of field in messages.
func label(field string) string {
	if l, ok := fieldLabels[field]; ok {
		return l
	}
	return field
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

// errorBody is the error envelope of ADR 0007 §6 with the members this
// adapter adds inside "error".
type errorBody struct {
	Error errorDetail `json:"error"`
}

// errorDetail is the inside of errorBody: code and message as
// httpserver.WriteJSONError writes them, plus the request member the error
// is about and the refused value, each left out when empty.
type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
	Entry   string `json:"entry,omitempty"`
}

// writeFieldError writes status with d in the error envelope, as
// httpserver.WriteJSONError does.
func writeFieldError(w http.ResponseWriter, status int, d errorDetail) {
	body, err := json.Marshal(errorBody{Error: d})
	if err != nil {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
		return
	}
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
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
