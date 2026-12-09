package httpserver

import (
	"errors"
	"io"
	"net/http"
)

// The ways an upload body can fail, for the caller to answer in its own
// format.
var (
	// ErrUploadMalformed is a body that is not multipart, is malformed or
	// cut short, or has no part of the expected name; the caller answers
	// 400.
	ErrUploadMalformed = errors.New("httpserver: the upload is not a well-formed multipart body with the expected part")
	// ErrUploadTooLarge is a body over its bound, declared or read; the
	// caller answers 413.
	ErrUploadTooLarge = errors.New("httpserver: the upload is over its bound")
	// ErrUploadStalled is a body that missed its read deadline (ADR 0009
	// §2); the caller answers 400 with its own message.
	ErrUploadStalled = errors.New("httpserver: the upload took too long or stopped arriving")
)

// Upload is the one part of a multipart body that holds a file, read as a
// stream: it is never parsed into memory or temporary files. Only
// OpenUpload makes a usable Upload; Err of any other is nil.
type Upload struct {
	// Name is the part's file name, as Part.FileName returns it (a base
	// name, or "" when the part has none). It comes from the client.
	Name string
	// Body reads the part. Read it once, then call Err when the reader
	// that consumed it failed.
	Body io.Reader

	// wire records the request body's own first failure, under the
	// multipart parser; part records the first failure of the part's read.
	wire *markedReader
	part *markedReader
}

// OpenUpload reads the multipart body of r up to the first part whose form
// name is field, skipping any other part, and returns it. Later parts are
// never read.
//
// A declared length over bound is refused with ErrUploadTooLarge before the
// body is read. Otherwise the body is bounded at bound bytes
// (http.MaxBytesReader) and replaces r.Body. On failure OpenUpload returns
// nil and, when a read of the body itself failed, ErrUploadTooLarge for a
// body past the bound or ErrUploadStalled for one past its read deadline,
// else ErrUploadMalformed: the body is not multipart (as
// Request.MultipartReader sees it: form-data or mixed), is malformed or cut
// short, or has no part named field. The body's own failure wins over what
// the multipart parser reports, since the parser can hide it: a read that
// stops inside a part's header line comes out as a malformed header
// (bufio.Reader.ReadLine returns the partial line and drops the error).
//
// It writes nothing; the caller answers.
func OpenUpload(w http.ResponseWriter, r *http.Request, bound int64, field string) (*Upload, error) {
	if r.ContentLength > bound {
		return nil, ErrUploadTooLarge
	}
	bounded := http.MaxBytesReader(w, r.Body, bound)
	wire := &markedReader{r: bounded}
	r.Body = readCloser{Reader: wire, Closer: bounded}

	mr, err := r.MultipartReader()
	if err != nil {
		return nil, ErrUploadMalformed
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			if wire.err != nil {
				return nil, uploadError(wire.err)
			}
			return nil, ErrUploadMalformed
		}
		if part.FormName() == field {
			body := &markedReader{r: part}
			return &Upload{Name: part.FileName(), Body: body, wire: wire, part: body}, nil
		}
	}
}

// Err returns how a read of Body failed: ErrUploadTooLarge for a body past
// its bound, ErrUploadStalled for one past its read deadline,
// ErrUploadMalformed for one that broke the multipart framing, was cut short
// or failed otherwise. The request body's own first failure wins over the
// part's, which the multipart parser may have changed. It returns nil when
// no read of Body failed, so a caller asks only when the reader that
// consumed Body returned an error: Err then tells a broken request body from
// a fault of the consumer itself.
//
// A read past the deadline also cancels the request's context, so nothing
// that answers it may rely on r.Context().
func (u *Upload) Err() error {
	if u.part == nil || u.part.err == nil {
		return nil
	}
	if u.wire != nil && u.wire.err != nil {
		return uploadError(u.wire.err)
	}
	return uploadError(u.part.err)
}

// uploadError classifies a failed read of the request body: past the bound
// is ErrUploadTooLarge, past the read deadline ErrUploadStalled, anything
// else ErrUploadMalformed.
func uploadError(err error) error {
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return ErrUploadTooLarge
	case isDeadline(err):
		return ErrUploadStalled
	default:
		return ErrUploadMalformed
	}
}

// markedReader records the first error of its reader other than io.EOF.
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
