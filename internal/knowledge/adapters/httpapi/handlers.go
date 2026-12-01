// Package httpapi is the HTTP adapter of the document library (ADR 0008):
// GET and POST /api/documents, PUT /api/documents/{id}/file and DELETE
// /api/documents/{id}; and of document search and reading (ADR 0010 §4 and
// §7): GET /api/documents/search, GET /api/documents/{id} and GET
// /api/documents/{id}/text. The routes are mounted behind the single /api
// guard (ADR 0007 §6), which has already checked the session, the
// allowlist and the CSRF token, set Cache-Control: no-store and put the
// Principal in the request context.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// Route patterns of this package.
const (
	listPattern    = "GET /api/documents"
	uploadPattern  = "POST /api/documents"
	replacePattern = "PUT /api/documents/{id}/file"
	deletePattern  = "DELETE /api/documents/{id}"
	// searchPattern is a literal segment, so the mux prefers it to
	// documentPattern and "search" is never read as a document number.
	searchPattern   = "GET /api/documents/search"
	documentPattern = "GET /api/documents/{id}"
	textPattern     = "GET /api/documents/{id}/text"
)

// positionMessage answers a text read whose start is not in the document
// or is not a number (ADR 0010 §7), instead of the upload message of fail.
const positionMessage = "That position is not in this document."

// fileField is the form name of the one multipart part that holds the file.
const fileField = "file"

// errStalled is a request body that took too long or stopped arriving: its
// read passed the read deadline of the /api body policy (ADR 0009 §2). It
// is a knowledge.ErrBadRequest, answered with its own message and no code of
// its own.
var errStalled = fmt.Errorf("httpapi: the upload took too long or stopped arriving: %w", knowledge.ErrBadRequest)

// mb is the unit of DOCUMENT_MAX_FILE_MB and DOCUMENT_MAX_TOTAL_MB (ADR
// 0008: 2^20 bytes).
const mb = 1 << 20

// APIMux is where the routes are mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// handlers serves the document routes over one knowledge.Service.
type handlers struct {
	svc       *knowledge.Service
	displayTZ string
}

// Register mounts the document routes on h, behind its guard. displayTZ is
// DISPLAY_TZ, returned by GET /api/documents so the UI shows dates in that
// zone (ADR 0001 §2).
func Register(h APIMux, svc *knowledge.Service, displayTZ string) {
	hs := &handlers{svc: svc, displayTZ: displayTZ}
	h.HandleAPI(listPattern, http.HandlerFunc(hs.list))
	h.HandleAPI(uploadPattern, http.HandlerFunc(hs.upload))
	h.HandleAPI(replacePattern, http.HandlerFunc(hs.replace))
	h.HandleAPI(deletePattern, http.HandlerFunc(hs.remove))
	h.HandleAPI(searchPattern, http.HandlerFunc(hs.search))
	h.HandleAPI(documentPattern, http.HandlerFunc(hs.document))
	h.HandleAPI(textPattern, http.HandlerFunc(hs.text))
}

// documentJSON is one document of the /api/documents answers. The web
// client's DocumentJSON (web/src/api/types.ts) has the same fields.
type documentJSON struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	Type           string `json:"type"`
	SizeBytes      int64  `json:"size_bytes"`
	State          string `json:"state"`
	FailureReason  string `json:"failure_reason,omitempty"`
	UploadedAt     string `json:"uploaded_at"`
	UploadedBy     string `json:"uploaded_by"`
	UploadedByName string `json:"uploaded_by_name"`
	// ChunkCount is the number of search chunks of an indexed document,
	// 0 in every other state (ADR 0010 §5).
	ChunkCount int64 `json:"chunk_count"`
}

// detailJSON is the document of GET /api/documents/{id}: its documentJSON
// and, for a deleted one, when it was deleted, in UTC.
type detailJSON struct {
	documentJSON
	DeletedAt string `json:"deleted_at,omitempty"`
}

// documentBody is the answer of GET /api/documents/{id}.
type documentBody struct {
	Document  detailJSON `json:"document"`
	DisplayTZ string     `json:"display_tz"`
}

// segmentJSON is one run of a hit's snippet; mark is true for a run that
// matched the query.
type segmentJSON struct {
	Text string `json:"text"`
	Mark bool   `json:"mark"`
}

// hitJSON is one hit of GET /api/documents/search (ADR 0010 §4). Start and
// end are the byte range of the chunk in its page's text, the start a
// reader opens at.
type hitJSON struct {
	DocumentID int64         `json:"document_id"`
	Name       string        `json:"name"`
	Type       string        `json:"type"`
	Page       int           `json:"page"`
	Section    string        `json:"section"`
	Start      int           `json:"start"`
	End        int           `json:"end"`
	Snippet    []segmentJSON `json:"snippet"`
	Score      float64       `json:"score"`
}

// hitsBody is the answer of GET /api/documents/search.
type hitsBody struct {
	Hits []hitJSON `json:"hits"`
}

// cursorJSON is the start of a text read: a page and a byte offset in its
// text (ADR 0010 §7).
type cursorJSON struct {
	Page   int `json:"page"`
	Offset int `json:"offset"`
}

// partJSON is one part of a text read, a run of one page's text.
type partJSON struct {
	Page   int    `json:"page"`
	Title  string `json:"title"`
	Offset int    `json:"offset"`
	Text   string `json:"text"`
}

// textBody is the answer of GET /api/documents/{id}/text: the parts and
// the start of the next read, null at the end.
type textBody struct {
	Parts []partJSON  `json:"parts"`
	Next  *cursorJSON `json:"next"`
}

// usageJSON is the library's size and its limits, in bytes.
type usageJSON struct {
	UsedBytes    int64 `json:"used_bytes"`
	LimitBytes   int64 `json:"limit_bytes"`
	MaxFileBytes int64 `json:"max_file_bytes"`
}

// listJSON is the answer of GET /api/documents.
type listJSON struct {
	Documents []documentJSON `json:"documents"`
	Usage     usageJSON      `json:"usage"`
	DisplayTZ string         `json:"display_tz"`
}

// toJSON returns the JSON form of d. The failure reason is sent only for a
// failed document, and the upload time in UTC.
func toJSON(d knowledge.Document) documentJSON {
	j := documentJSON{
		ID:             d.ID,
		Name:           d.Name,
		Type:           string(d.Type),
		SizeBytes:      d.SizeBytes,
		State:          string(d.State),
		UploadedAt:     d.UploadedAt.UTC().Format(time.RFC3339),
		UploadedBy:     d.UploadedBy,
		UploadedByName: d.UploadedByName,
		ChunkCount:     d.ChunkCount,
	}
	if d.State == knowledge.StateFailed {
		j.FailureReason = d.FailureReason
	}
	return j
}

// list answers GET /api/documents with the live documents, newest first,
// the library's usage and the display zone.
func (hs *handlers) list(w http.ResponseWriter, r *http.Request) {
	docs, usage, err := hs.svc.List(r.Context())
	if err != nil {
		hs.fail(w, r, "list", err)
		return
	}
	out := listJSON{
		// Never null, even with no document.
		Documents: make([]documentJSON, 0, len(docs)),
		Usage: usageJSON{
			UsedBytes:    usage.UsedBytes,
			LimitBytes:   usage.LimitBytes,
			MaxFileBytes: usage.MaxFileBytes,
		},
		DisplayTZ: hs.displayTZ,
	}
	for _, d := range docs {
		out.Documents = append(out.Documents, toJSON(d))
	}
	writeJSON(w, http.StatusOK, out)
}

// upload answers POST /api/documents: 201 and the new document.
func (hs *handlers) upload(w http.ResponseWriter, r *http.Request) {
	p, ok := principal(w, r)
	if !ok {
		return
	}
	hs.withFile(w, r, "upload", func(name string, body io.Reader) (knowledge.Document, error) {
		return hs.svc.Upload(r.Context(), p, name, body, r.ContentLength)
	}, http.StatusCreated)
}

// replace answers PUT /api/documents/{id}/file: 200 and the document, which
// keeps its number (ADR 0008 §2).
func (hs *handlers) replace(w http.ResponseWriter, r *http.Request) {
	p, ok := principal(w, r)
	if !ok {
		return
	}
	id, ok := docID(w, r)
	if !ok {
		return
	}
	hs.withFile(w, r, "replace", func(name string, body io.Reader) (knowledge.Document, error) {
		return hs.svc.Replace(r.Context(), p, id, name, body, r.ContentLength)
	}, http.StatusOK)
}

// remove answers DELETE /api/documents/{id}: 204.
func (hs *handlers) remove(w http.ResponseWriter, r *http.Request) {
	p, ok := principal(w, r)
	if !ok {
		return
	}
	id, ok := docID(w, r)
	if !ok {
		return
	}
	if err := hs.svc.Delete(r.Context(), p, id); err != nil {
		hs.fail(w, r, "delete", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// search answers GET /api/documents/search?q= with at most 20 hits, best
// first (ADR 0010 §4). A missing or blank q, or one that gives no phrase,
// answers no hits.
func (hs *handlers) search(w http.ResponseWriter, r *http.Request) {
	hits, err := hs.svc.Search(r.Context(), r.URL.Query().Get("q"))
	if err != nil {
		hs.fail(w, r, "search", err)
		return
	}
	out := hitsBody{Hits: make([]hitJSON, 0, len(hits))}
	for _, h := range hits {
		j := hitJSON{
			DocumentID: h.DocumentID,
			Name:       h.Name,
			Type:       string(h.Type),
			Page:       h.Page,
			Section:    h.Section,
			Start:      h.Start,
			End:        h.End,
			Snippet:    make([]segmentJSON, 0, len(h.Snippet)),
			Score:      h.Score,
		}
		for _, s := range h.Snippet {
			j.Snippet = append(j.Snippet, segmentJSON{Text: s.Text, Mark: s.Mark})
		}
		out.Hits = append(out.Hits, j)
	}
	writeJSON(w, http.StatusOK, out)
}

// document answers GET /api/documents/{id} with the document, live or
// deleted, and the display zone; 404 not_found for an unknown one.
func (hs *handlers) document(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	d, err := hs.svc.Document(r.Context(), id)
	if err != nil {
		hs.fail(w, r, "document", err)
		return
	}
	j := detailJSON{documentJSON: toJSON(d)}
	if d.DeletedAt != nil {
		j.DeletedAt = d.DeletedAt.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, documentBody{Document: j, DisplayTZ: hs.displayTZ})
}

// text answers GET /api/documents/{id}/text?page=&offset= with up to
// knowledge.MaxTextPart bytes of the document's text from that start (ADR
// 0010 §7). No page starts at the first stored page. A deleted document,
// or one without stored text, answers no parts. A start that is not a
// number, an explicit page below 1, an offset without a page, and a start
// that is not in the text are refused with 400 bad_request and
// positionMessage; an unknown document is 404 not_found. A start that
// cannot be read is refused before the document is looked up, so such a
// request is 400 even for a document without text, and for an unknown one.
func (hs *handlers) text(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	from, ok := textCursor(r)
	if !ok {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", positionMessage)
		return
	}
	parts, next, err := hs.svc.Text(r.Context(), id, from, knowledge.MaxTextPart)
	if errors.Is(err, knowledge.ErrBadRequest) {
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", positionMessage)
		return
	}
	if err != nil {
		hs.fail(w, r, "text", err)
		return
	}
	out := textBody{Parts: make([]partJSON, 0, len(parts))}
	for _, p := range parts {
		out.Parts = append(out.Parts, partJSON{Page: p.Page, Title: p.Title, Offset: p.Offset, Text: p.Text})
	}
	if next != nil {
		out.Next = &cursorJSON{Page: next.Page, Offset: next.Offset}
	}
	writeJSON(w, http.StatusOK, out)
}

// textCursor reads the start of a text read from the page and offset
// parameters of r. Without page it is the zero cursor, the first stored
// page, and an offset other than 0 is refused. A parameter that is not a
// canonical decimal integer (no sign, no leading zero, as docID), a page
// below 1 and a negative offset are refused; the service refuses a start
// that is not in the text.
func textCursor(r *http.Request) (knowledge.TextCursor, bool) {
	q := r.URL.Query()
	var from knowledge.TextCursor
	if q.Has("offset") {
		n, ok := canonicalInt(q.Get("offset"))
		if !ok || n < 0 {
			return knowledge.TextCursor{}, false
		}
		from.Offset = n
	}
	if !q.Has("page") {
		return from, from.Offset == 0
	}
	n, ok := canonicalInt(q.Get("page"))
	if !ok || n < 1 {
		return knowledge.TextCursor{}, false
	}
	from.Page = n
	return from, true
}

// canonicalInt parses raw as a decimal int written the one way
// strconv.Itoa writes it.
func canonicalInt(raw string) (int, bool) {
	n, err := strconv.Atoi(raw)
	if err != nil || strconv.Itoa(n) != raw {
		return 0, false
	}
	return n, true
}

// withFile reads the multipart body of an upload or a replacement, streams
// its file part to save, and answers status and the document it returns.
//
// A declared length over the service's MaxBodyBytes (the file limit plus
// 1 MiB) is refused with 413 too_large before the body is read. The body is
// bounded at that length (http.MaxBytesReader) and read as a stream, never
// parsed into memory or temporary files. A request that is not multipart,
// has no "file" part, or whose body is malformed or cut short is refused
// with 400 bad_request; one that passes the bound is 413 too_large. A body
// that arrives too slowly or stops arriving fails at the read deadline of
// the /api body policy and is refused with 400 bad_request and its own
// message (ADR 0009 §2).
// The first "file" part wins; later parts are ignored.
//
// A refusal sent before the whole body is read, such as a deleted
// document's or a wrong type's, reaches a client that sends everything
// before reading only because the body policy around /api reads and
// discards the rest of the body. Its drain limit is MaxBodyBytes, so a
// declared length over the bound gets its 413 and the connection closes
// (ADR 0009 §3).
func (hs *handlers) withFile(w http.ResponseWriter, r *http.Request, op string,
	save func(name string, body io.Reader) (knowledge.Document, error), status int,
) {
	bound := hs.svc.MaxBodyBytes()
	if r.ContentLength > bound {
		hs.fail(w, r, op, knowledge.ErrTooLarge)
		return
	}
	bounded := http.MaxBytesReader(w, r.Body, bound)
	// wire records the body's own first failure under the multipart
	// parser, which can hide it: a read that stops inside a part's header
	// line comes out as a malformed header (bufio.Reader.ReadLine returns
	// the partial line and drops the error).
	wire := &markedReader{r: bounded}
	r.Body = readCloser{Reader: wire, Closer: bounded}

	part, err := filePart(r)
	if err != nil {
		if wire.err != nil {
			err = bodyError(wire.err)
		}
		hs.fail(w, r, op, err)
		return
	}
	body := &markedReader{r: part}
	d, err := save(part.FileName(), body)
	if err != nil && body.err != nil {
		// A read of the part failed: the body broke the bound or the
		// multipart framing, took too long or stopped arriving, or the
		// client went away. That, preferring the body's own failure, not
		// the service's wrapped read error, is the answer. A stalled read
		// also cancelled r.Context(), so nothing here may rely on it.
		err = bodyError(body.err)
		if wire.err != nil {
			err = bodyError(wire.err)
		}
	}
	if err != nil {
		hs.fail(w, r, op, err)
		return
	}
	writeJSON(w, status, toJSON(d))
}

// filePart returns the first part of r's multipart body whose form name is
// "file", skipping any other part. It returns knowledge.ErrBadRequest when
// the body is not multipart, is malformed or has no such part,
// knowledge.ErrTooLarge when it passes the bound, and errStalled when it
// stops arriving.
func filePart(r *http.Request) (*multipart.Part, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, knowledge.ErrBadRequest
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, knowledge.ErrBadRequest
			}
			return nil, bodyError(err)
		}
		if part.FormName() == fileField {
			return part, nil
		}
	}
}

// bodyError maps a failed read of the request body: past the bound is
// knowledge.ErrTooLarge, past the read deadline errStalled, anything else
// knowledge.ErrBadRequest.
func bodyError(err error) error {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return knowledge.ErrTooLarge
	case errors.Is(err, os.ErrDeadlineExceeded):
		return errStalled
	default:
		return knowledge.ErrBadRequest
	}
}

// markedReader records the first error of its reader other than io.EOF, so
// the handler can tell a broken request body from a fault of the upload
// folder, which the BlobStore reports the same way, and see a failure of
// the body that the multipart parser hides.
type markedReader struct {
	r   io.Reader
	err error
}

func (m *markedReader) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && m.err == nil {
		m.err = err
	}
	return n, err
}

// readCloser joins a Reader and the Closer of the body it reads.
type readCloser struct {
	io.Reader
	io.Closer
}

// principal returns the person the guard signed in, or answers 500 when
// the route was mounted outside the guard.
func principal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", "internal error")
	}
	return p, ok
}

// docID returns the {id} of the path, or answers 404 when it is not a
// positive decimal number, as no document has such a number.
func docID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", "document not found")
		return 0, false
	}
	return id, true
}

// fail answers err with the error envelope of ADR 0007 §6 and the codes of
// ADR 0008. Any error it does not know is a fault: it is logged with the
// request logger and answered 500 internal, with no detail, since its text
// may name paths of the upload folder.
func (hs *handlers) fail(w http.ResponseWriter, r *http.Request, op string, err error) {
	var dup *knowledge.DuplicateError
	switch {
	case errors.As(err, &dup):
		httpserver.WriteJSONError(w, http.StatusConflict, "duplicate", duplicateMessage(dup))
	case errors.Is(err, errStalled):
		// Before ErrBadRequest, which it wraps.
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request",
			"the upload took too long or stopped arriving; try again")
	case errors.Is(err, knowledge.ErrBadRequest):
		httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request",
			"send one file, in a multipart part named file, with a valid name")
	case errors.Is(err, knowledge.ErrUnsupportedType):
		httpserver.WriteJSONError(w, http.StatusUnsupportedMediaType, "unsupported_type",
			"only Markdown, PDF, DOCX and draw.io files can be added")
	case errors.Is(err, knowledge.ErrTooLarge):
		httpserver.WriteJSONError(w, http.StatusRequestEntityTooLarge, "too_large",
			"larger than the "+formatMB(hs.svc.MaxFileBytes())+" MB limit for one file")
	case errors.Is(err, knowledge.ErrQuotaExceeded):
		httpserver.WriteJSONError(w, http.StatusRequestEntityTooLarge, "quota_exceeded",
			"would take the library over its "+formatMB(hs.svc.MaxTotalBytes())+" MB limit")
	case errors.Is(err, knowledge.ErrNotFound):
		httpserver.WriteJSONError(w, http.StatusNotFound, "not_found", "document not found")
	default:
		ctx := r.Context()
		logging.FromContext(ctx).LogAttrs(ctx, faultLevel(ctx), "document request failed",
			slog.String("op", op), slog.String("error", err.Error()))
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", "internal error")
	}
}

// duplicateMessage names the live document that holds the same bytes, and
// for a failed one points to Replace, which retries its extraction (ADR
// 0008 §2 and §3).
func duplicateMessage(dup *knowledge.DuplicateError) string {
	msg := fmt.Sprintf("already in the library as doc %d", dup.DocID)
	if dup.Failed {
		msg += fmt.Sprintf("; use Replace on doc %d to try again", dup.DocID)
	}
	return msg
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
		httpserver.WriteJSONError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
