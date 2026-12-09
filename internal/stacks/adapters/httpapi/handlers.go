package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// fileField is the form name of the one multipart part that holds the file
// (ADR 0008 §6, ADR 0016 decision 14).
const fileField = "file"

// mb is the unit of STACK_MAX_FILE_MB (2^20 bytes).
const mb = 1 << 20

// Fixed messages of the answers. None quotes the request.
const (
	msgProjectNotFound = "project not found"
	msgFileNotFound    = "project or stack file not found"
	msgPackageNotFound = "project or package not found"
	msgUnassigned      = "the Unassigned project has no stack"
	msgBusy            = "the server is busy reading other stack files; try again in a few seconds"
	msgTooManyEntries  = "a project can list at most 500 packages by hand"
	msgDuplicate       = "that package and version are already listed"
	msgStalled         = "the upload took too long or stopped arriving; try again"
	msgMalformedUpload = "send one file, in a multipart part named file"
	msgGoSum           = "; go.sum lists modules that are never built; upload go.mod"
	msgHandTooLarge    = "the request body is larger than 4 KiB"
	msgHandStalled     = "the request took too long or stopped arriving; try again"
	msgHandUnreadable  = "the request body could not be read"
	msgHandMalformed   = "send one JSON object with ecosystem, name and version, each a string"
	msgInternal        = "internal error"
	// msgParseFault is logged in place of the text of an error that is or
	// wraps a *stacks.ParseError, which no fault should be.
	msgParseFault = "stacks: a refused file reached the fault path"
)

// msgUnsupported lists the accepted names, in the order of
// stacks.FileNames (ADR 0016 decision 3).
var msgUnsupported = func() string {
	names := make([]string, len(stacks.FileNames))
	for i, n := range stacks.FileNames {
		names[i] = string(n)
	}
	last := len(names) - 1
	return "only " + strings.Join(names[:last], ", ") + " and " + names[last] + " can be uploaded"
}()

// The outcome of an upload refused before it reaches the service, for its
// log line.
const (
	outcomeNotFound    = "not_found"
	outcomeUnassigned  = "unassigned"
	outcomeTooLarge    = "too_large"
	outcomeStalled     = "stalled"
	outcomeMalformed   = "malformed"
	outcomeUnsupported = "unsupported_type"
)

// Errors of the upload body, which fail answers with their own message.
var (
	errStalled         = errors.New("httpapi: the upload took too long or stopped arriving")
	errMalformedUpload = errors.New("httpapi: the upload is not a well-formed multipart body with a file part")
)

// handlers serves the stack routes over one stacks.Service.
type handlers struct {
	svc       *stacks.Service
	displayTZ string
}

// stackJSON is the answer of every route. The web client's Stack
// (web/src/api/types.ts) has the same fields.
type stackJSON struct {
	PackageCount int           `json:"package_count"`
	DisplayTZ    string        `json:"display_tz"`
	Files        []fileJSON    `json:"files"`
	Packages     []packageJSON `json:"packages"`
}

// fileJSON is one uploaded file of a stack.
type fileJSON struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Ecosystem    string `json:"ecosystem"`
	PackageCount int    `json:"package_count"`
	Guessed      bool   `json:"guessed"`
	UploadedAt   string `json:"uploaded_at"`
}

// packageJSON is one hand entry of a stack.
type packageJSON struct {
	ID        int64  `json:"id"`
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Scanned   bool   `json:"scanned"`
}

// handRequest is the body of POST /api/projects/{id}/stack/packages. Every
// member is required; a missing or null one is refused.
type handRequest struct {
	Ecosystem *string `json:"ecosystem"`
	Name      *string `json:"name"`
	Version   *string `json:"version"`
}

// toJSON returns the JSON form of s: lists never null, times in UTC.
func (hs *handlers) toJSON(s stacks.Stack) stackJSON {
	out := stackJSON{
		PackageCount: s.PackageCount,
		DisplayTZ:    hs.displayTZ,
		Files:        make([]fileJSON, 0, len(s.Files)),
		Packages:     make([]packageJSON, 0, len(s.Packages)),
	}
	for _, f := range s.Files {
		out.Files = append(out.Files, fileJSON{
			ID:           f.ID,
			Name:         string(f.Name),
			Ecosystem:    string(f.Ecosystem),
			PackageCount: f.PackageCount,
			Guessed:      f.Guessed,
			UploadedAt:   f.UploadedAt.UTC().Format(time.RFC3339),
		})
	}
	for _, p := range s.Packages {
		out.Packages = append(out.Packages, packageJSON{
			ID:        p.ID,
			Ecosystem: string(p.Ecosystem),
			Name:      p.Name,
			Version:   p.Version,
			Scanned:   p.Ecosystem.Scanned(),
		})
	}
	return out
}

// stack answers GET /api/projects/{id}/stack.
func (hs *handlers) stack(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id", msgProjectNotFound)
	if !ok {
		return
	}
	s, err := hs.svc.Stack(r.Context(), id)
	if err != nil {
		hs.fail(w, r, "stack", msgProjectNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, hs.toJSON(s))
}

// upload answers POST /api/projects/{id}/stack/files: 200 and the stack.
//
// It judges the request in the order of ADR 0016 decision 9 (see the
// package doc), so a request reaches the parse slot only once its project,
// declared length, part header and file name are accepted. The part is
// counted while the service reads it: past the file limit the read fails
// with stacks.ErrTooLarge.
//
// When the service fails, the answer is the first of: the part over the
// file limit (413), a failed read of the body (Upload.Err: 413 past the
// bound, 400 stalled or malformed), the service's own error. A stalled
// read also cancelled r.Context(), so nothing here relies on it.
//
// A refusal sent before the whole body is read reaches a client that sends
// everything before reading only because the body policy around /api
// drains the rest; its drain limit is at least MaxBodyBytes (ADR 0009 §3).
func (hs *handlers) upload(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id", msgProjectNotFound)
	if !ok {
		return
	}
	if err := hs.svc.CheckWritable(r.Context(), id); err != nil {
		switch {
		case errors.Is(err, stacks.ErrNotFound):
			logRefusal(r, id, outcomeNotFound)
		case errors.Is(err, stacks.ErrUnassigned):
			logRefusal(r, id, outcomeUnassigned)
		}
		hs.fail(w, r, "upload", msgProjectNotFound, err)
		return
	}
	u, err := httpserver.OpenUpload(w, r, hs.svc.MaxBodyBytes(), fileField)
	if err != nil {
		err = bodyError(err)
		logRefusal(r, id, bodyOutcome(err))
		hs.fail(w, r, "upload", msgProjectNotFound, err)
		return
	}
	name, ok := stacks.LookupFileName(u.Name)
	if !ok {
		logRefusal(r, id, outcomeUnsupported)
		msg := msgUnsupported
		if u.Name == "go.sum" {
			msg += msgGoSum
		}
		httpserver.WriteJSONError(w, http.StatusUnsupportedMediaType, "unsupported_type", msg)
		return
	}
	part := &countingReader{r: u.Body, left: hs.svc.MaxFileBytes()}
	s, err := hs.svc.Upload(r.Context(), id, name, part)
	if err != nil {
		if part.over {
			err = stacks.ErrTooLarge
		} else if uerr := u.Err(); uerr != nil {
			err = bodyError(uerr)
		}
		hs.fail(w, r, "upload", msgProjectNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, hs.toJSON(s))
}

// removeFile answers DELETE /api/projects/{id}/stack/files/{fileID}: 200
// and the stack.
func (hs *handlers) removeFile(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id", msgProjectNotFound)
	if !ok {
		return
	}
	fileID, ok := pathID(w, r, "fileID", msgFileNotFound)
	if !ok {
		return
	}
	s, err := hs.svc.RemoveFile(r.Context(), id, fileID)
	if err != nil {
		hs.fail(w, r, "remove file", msgFileNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, hs.toJSON(s))
}

// addPackage answers POST /api/projects/{id}/stack/packages: 201 and the
// stack.
func (hs *handlers) addPackage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id", msgProjectNotFound)
	if !ok {
		return
	}
	req, ok := readHand(w, r)
	if !ok {
		return
	}
	s, err := hs.svc.AddPackage(r.Context(), id, *req.Ecosystem, *req.Name, *req.Version)
	if err != nil {
		hs.fail(w, r, "add package", msgProjectNotFound, err)
		return
	}
	writeJSON(w, http.StatusCreated, hs.toJSON(s))
}

// removePackage answers DELETE /api/projects/{id}/stack/packages/{packageID}:
// 200 and the stack.
func (hs *handlers) removePackage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id", msgProjectNotFound)
	if !ok {
		return
	}
	entryID, ok := pathID(w, r, "packageID", msgPackageNotFound)
	if !ok {
		return
	}
	s, err := hs.svc.RemovePackage(r.Context(), id, entryID)
	if err != nil {
		hs.fail(w, r, "remove package", msgPackageNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, hs.toJSON(s))
}

// readHand reads the body of a hand entry: one JSON object of at most
// stacks.MaxHandBody whose members are exactly ecosystem, name and version,
// each a string, spelled exactly and each once, with nothing after it. It
// answers the refusal itself and returns false: 413 too_large over the
// bound, 400 bad_request for anything else.
func readHand(w http.ResponseWriter, r *http.Request) (handRequest, bool) {
	body, berr := httpserver.ReadSmallBody(w, r, stacks.MaxHandBody)
	switch berr {
	case httpserver.BodyOK:
	case httpserver.BodyTooLarge:
		httpserver.WriteJSONError(w, http.StatusRequestEntityTooLarge, "too_large", msgHandTooLarge)
		return handRequest{}, false
	case httpserver.BodyStalled:
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgHandStalled)
		return handRequest{}, false
	default:
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgHandUnreadable)
		return handRequest{}, false
	}
	var req handRequest
	if !decodeExact(body, &req, "ecosystem", "name", "version") ||
		req.Ecosystem == nil || req.Name == nil || req.Version == nil {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgHandMalformed)
		return handRequest{}, false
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
// Values are only skipped here; decoding checks their types.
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

// pathID returns the path value key, or answers 404 not_found with
// notFound when it is not a positive decimal number written the one way
// strconv.FormatInt writes it, as no project, file or entry has such an id
// (ADR 0016 decision 14).
func pathID(w http.ResponseWriter, r *http.Request, key, notFound string) (int64, bool) {
	raw := r.PathValue(key)
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", notFound)
		return 0, false
	}
	return id, true
}

// bodyError maps an upload error of httpserver.OpenUpload or Upload.Err to
// the error fail answers: past the bound is stacks.ErrTooLarge, past the
// read deadline errStalled, anything else errMalformedUpload.
func bodyError(err error) error {
	switch {
	case errors.Is(err, httpserver.ErrUploadTooLarge):
		return stacks.ErrTooLarge
	case errors.Is(err, httpserver.ErrUploadStalled):
		return errStalled
	default:
		return errMalformedUpload
	}
}

// bodyOutcome names an error of bodyError for the refusal's log line.
func bodyOutcome(err error) string {
	switch {
	case errors.Is(err, stacks.ErrTooLarge):
		return outcomeTooLarge
	case errors.Is(err, errStalled):
		return outcomeStalled
	default:
		return outcomeMalformed
	}
}

// logRefusal writes the one info line of an upload refused before it
// reaches the service: the project and a fixed outcome, never the client's
// file name or anything from the body (ADR 0016 decision 15).
func logRefusal(r *http.Request, projectID int64, outcome string) {
	ctx := r.Context()
	logging.FromContext(ctx).LogAttrs(ctx, slog.LevelInfo, "stacks: upload refused",
		slog.Int64("project_id", projectID), slog.String("outcome", outcome))
}

// fail answers err with the envelope of ADR 0007 §6 and the codes of ADR
// 0007, ADR 0008 and ADR 0016 decision 10; notFound is the message of a
// 404. Any error it does not know is a fault: it is logged at error with
// the request logger and op, and answered 500 internal with no detail. The
// logged text is the error's own, from the store or a transaction, except
// for an error that is or wraps a *stacks.ParseError, which gets a fixed
// text.
func (hs *handlers) fail(w http.ResponseWriter, r *http.Request, op, notFound string, err error) {
	var (
		pe  *stacks.ParseError
		inv *stacks.InvalidEntryError
	)
	switch {
	case errors.Is(err, stacks.ErrNotFound):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", notFound)
	case errors.Is(err, stacks.ErrUnassigned):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgUnassigned)
	case errors.Is(err, stacks.ErrBusy):
		httpserver.WriteBusy(w, stacks.SlotWait, msgBusy)
	case errors.Is(err, stacks.ErrTooLarge):
		httpserver.WriteJSONError(w, http.StatusRequestEntityTooLarge, "too_large",
			"larger than the "+formatMB(hs.svc.MaxFileBytes())+" MB limit for one stack file")
	case errors.Is(err, errStalled):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgStalled)
	case errors.Is(err, errMalformedUpload):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgMalformedUpload)
	case errors.As(err, &pe):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", pe.Message())
	case errors.As(err, &inv):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", inv.Reason)
	case errors.Is(err, stacks.ErrTooManyEntries):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgTooManyEntries)
	case errors.Is(err, stacks.ErrDuplicate):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", msgDuplicate)
	default:
		ctx := r.Context()
		logging.FromContext(ctx).LogAttrs(ctx, faultLevel(ctx), "stack request failed",
			slog.String("op", op), slog.String("error", faultText(err)))
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", msgInternal)
	}
}

// faultText is the logged text of a fault: the error's own, or a fixed
// text when it is or wraps a *stacks.ParseError.
func faultText(err error) string {
	var pe *stacks.ParseError
	if errors.As(err, &pe) {
		return msgParseFault
	}
	return err.Error()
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

// formatMB returns b in MB (2^20 bytes), without trailing zeros.
func formatMB(b int64) string {
	return strconv.FormatFloat(float64(b)/mb, 'f', -1, 64)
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

// countingReader reads at most left bytes of r; the read that would pass
// them fails with stacks.ErrTooLarge and sets over, so the handler can
// tell a file over the limit from any other failure of the service (ADR
// 0016 decision 7).
type countingReader struct {
	r    io.Reader
	left int64
	over bool
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.over {
		return 0, stacks.ErrTooLarge
	}
	if len(p) == 0 {
		return 0, nil
	}
	// One byte more than allowed tells a file of exactly the limit from
	// a larger one.
	if int64(len(p))-1 > c.left {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	if int64(n) > c.left {
		c.over = true
		n = int(c.left)
		c.left = 0
		return n, stacks.ErrTooLarge
	}
	c.left -= int64(n)
	return n, err
}
