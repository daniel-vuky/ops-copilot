package httpserver

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"strings"
	"testing"
	"time"
)

// uploadBound is the body bound of the upload tests.
const uploadBound = 64 << 10

// formPart is one part of a test multipart body.
type formPart struct {
	field    string
	filename string
	content  []byte
}

// formBody returns a multipart/form-data body of parts and its Content-Type.
func formBody(t *testing.T, parts ...formPart) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		cd := `form-data; name="` + p.field + `"`
		if p.filename != "" {
			cd += `; filename="` + p.filename + `"`
		}
		w, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Disposition": {cd},
			"Content-Type":        {"application/octet-stream"},
		})
		if err != nil {
			t.Fatalf("CreatePart: %v", err)
		}
		if _, err := w.Write(p.content); err != nil {
			t.Fatalf("write part: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

// uploadRequest returns a POST whose body is body and whose Content-Type is
// ct. A declared length of -1 is a chunked body.
func uploadRequest(body io.Reader, ct string, declared int64) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/upload", body)
	if ct != "" {
		r.Header.Set("Content-Type", ct)
	}
	r.ContentLength = declared
	return r
}

// errStall is a read past its deadline, as the read deadline of the /api
// body policy (ADR 0009 §2) reports it.
var errStall = fmt.Errorf("read tcp: %w", os.ErrDeadlineExceeded)

// stalled returns a reader of the first n bytes of b that then fails as a
// read past its deadline.
func stalled(b []byte, n int) io.Reader {
	return io.MultiReader(bytes.NewReader(b[:n]), errReader{err: errStall})
}

// fileLineAt returns where the Content-Disposition line of the part named
// "file" starts in b.
func fileLineAt(b []byte) int {
	at := bytes.Index(b, []byte(`name="file"`))
	return bytes.LastIndex(b[:at], []byte("\r\n")) + 2
}

// cutInHeader is how far into the file part's Content-Disposition line the
// header-line cases cut it: after "Content", so the cut line has no colon.
const cutInHeader = len("Content")

// headerLineBody returns a body of a "pad" part and a "file" part in which
// byte at, the first byte past a bound of that many bytes, falls inside the
// name of the file part's Content-Disposition header.
func headerLineBody(t *testing.T, at int) ([]byte, string) {
	t.Helper()
	file := formPart{field: "file", filename: "a.md", content: []byte("a")}
	probe, _ := formBody(t, formPart{field: "pad"}, file)
	pad := at - fileLineAt(probe) - cutInHeader
	body, ct := formBody(t, formPart{field: "pad", content: bytes.Repeat([]byte("p"), pad)}, file)
	if start := fileLineAt(body); start+cutInHeader != at || !bytes.HasPrefix(body[start:], []byte("Content-Disposition: ")) {
		t.Fatalf("byte %d is not inside the file part's Content-Disposition name", at)
	}
	return body, ct
}

// A declared length over the bound is refused before the body is read.
func TestOpenUploadDeclaredLengthOverBound(t *testing.T) {
	t.Parallel()

	flag := &readFlag{}
	_, ct := formBody(t)
	u, err := OpenUpload(httptest.NewRecorder(), uploadRequest(flag, ct, uploadBound+1), uploadBound, "file")
	if u != nil || !errors.Is(err, ErrUploadTooLarge) {
		t.Errorf("OpenUpload = %v, %v; want nil, ErrUploadTooLarge", u, err)
	}
	if flag.read {
		t.Error("the body was read")
	}
}

// A chunked body that passes the bound is refused as too large wherever the
// bound falls: in a part skipped before the file part, in the file part's
// header line (which the multipart parser reports as a malformed header),
// or inside the file part (seen through Err).
func TestUploadChunkedOverBound(t *testing.T) {
	t.Parallel()

	before, beforeCT := formBody(t,
		formPart{field: "pad", content: bytes.Repeat([]byte("p"), uploadBound+1)},
		formPart{field: "file", filename: "a.md", content: []byte("a")})
	header, headerCT := headerLineBody(t, uploadBound)
	for _, tc := range []struct {
		name string
		body []byte
		ct   string
	}{
		{"before the file part", before, beforeCT},
		{"in the file part's header line", header, headerCT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := uploadRequest(bytes.NewReader(tc.body), tc.ct, -1)
			u, err := OpenUpload(httptest.NewRecorder(), r, uploadBound, "file")
			if u != nil || !errors.Is(err, ErrUploadTooLarge) {
				t.Errorf("OpenUpload = %v, %v; want nil, ErrUploadTooLarge", u, err)
			}
		})
	}

	t.Run("in the file part", func(t *testing.T) {
		t.Parallel()
		body, ct := formBody(t,
			formPart{field: "pad", content: bytes.Repeat([]byte("p"), 1<<10)},
			formPart{field: "file", filename: "a.md", content: bytes.Repeat([]byte("a"), uploadBound)})
		u, err := OpenUpload(httptest.NewRecorder(), uploadRequest(bytes.NewReader(body), ct, -1), uploadBound, "file")
		if err != nil {
			t.Fatalf("OpenUpload: %v", err)
		}
		if _, err := io.Copy(io.Discard, u.Body); err == nil {
			t.Fatal("reading the part passed the bound without an error")
		}
		if err := u.Err(); !errors.Is(err, ErrUploadTooLarge) {
			t.Errorf("Err = %v, want ErrUploadTooLarge", err)
		}
	})
}

// A body that stops arriving before the file part is opened is refused as
// stalled, even when the stall cuts a header line, which the multipart
// parser reports as a malformed header.
func TestOpenUploadStalled(t *testing.T) {
	t.Parallel()

	body, ct := formBody(t, formPart{field: "file", filename: "a.md", content: bytes.Repeat([]byte("a"), 4<<10)})
	boundaryEnd := bytes.Index(body, []byte("\r\n")) + 2
	header, headerCT := headerLineBody(t, 8<<10)
	for _, tc := range []struct {
		name string
		body io.Reader
		ct   string
	}{
		{"in the boundary line", stalled(body, 10), ct},
		{"in the part headers", stalled(body, boundaryEnd+10), ct},
		{"in the file part's header line", stalled(header, 8<<10), headerCT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := OpenUpload(httptest.NewRecorder(), uploadRequest(tc.body, tc.ct, -1), uploadBound, "file")
			if u != nil || !errors.Is(err, ErrUploadStalled) {
				t.Errorf("OpenUpload = %v, %v; want nil, ErrUploadStalled", u, err)
			}
		})
	}
}

// A body that stops arriving inside the file part fails the read of Body,
// and Err says it stalled.
func TestUploadStalledInsideThePart(t *testing.T) {
	t.Parallel()

	body, ct := formBody(t, formPart{field: "file", filename: "a.md", content: bytes.Repeat([]byte("a"), 32<<10)})
	headersEnd := bytes.Index(body, []byte("\r\n\r\n")) + 4
	u, err := OpenUpload(httptest.NewRecorder(), uploadRequest(stalled(body, headersEnd+16<<10), ct, -1), uploadBound, "file")
	if err != nil {
		t.Fatalf("OpenUpload: %v", err)
	}
	if err := u.Err(); err != nil {
		t.Errorf("Err before the part is read = %v, want nil", err)
	}
	if _, err := io.Copy(io.Discard, u.Body); err == nil {
		t.Fatal("reading a stalled part gave no error")
	}
	if err := u.Err(); !errors.Is(err, ErrUploadStalled) {
		t.Errorf("Err = %v, want ErrUploadStalled", err)
	}
}

// A part named otherwise before the file part is skipped, and the first
// part named field is the one returned; a whole read leaves Err nil.
func TestOpenUploadPartChoice(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		parts       []formPart
		wantName    string
		wantContent string
	}{
		{"other part before the file", []formPart{
			{field: "note", content: []byte("not the file")},
			{field: "file", filename: "a.md", content: []byte("aaa")},
		}, "a.md", "aaa"},
		{"first file part wins", []formPart{
			{field: "file", filename: "b.md", content: []byte("bbbb")},
			{field: "file", filename: "c.md", content: []byte("ccccc")},
		}, "b.md", "bbbb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, ct := formBody(t, tc.parts...)
			r := uploadRequest(bytes.NewReader(body), ct, int64(len(body)))
			u, err := OpenUpload(httptest.NewRecorder(), r, uploadBound, "file")
			if err != nil {
				t.Fatalf("OpenUpload: %v", err)
			}
			got, err := io.ReadAll(u.Body)
			if err != nil {
				t.Fatalf("read Body: %v", err)
			}
			if u.Name != tc.wantName || string(got) != tc.wantContent {
				t.Errorf("upload %q with %q, want %q with %q", u.Name, got, tc.wantName, tc.wantContent)
			}
			if err := u.Err(); err != nil {
				t.Errorf("Err = %v, want nil", err)
			}
		})
	}
}

// A body that is not multipart, is malformed or has no part named field is
// refused as malformed.
func TestOpenUploadMalformed(t *testing.T) {
	t.Parallel()

	noFile, noFileCT := formBody(t, formPart{field: "other", filename: "a.md", content: []byte("x")})
	full, _ := formBody(t, formPart{field: "file", filename: "a.md", content: []byte("x")})
	_, otherCT := formBody(t)
	for _, tc := range []struct {
		name string
		body string
		ct   string
	}{
		{"not multipart", `{"name":"a.md"}`, "application/json"},
		{"no content type", "x", ""},
		{"empty multipart", "", otherCT},
		{"no file part", string(noFile), noFileCT},
		{"wrong boundary", string(full), otherCT},
		{"no boundary", string(full), "multipart/form-data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := uploadRequest(strings.NewReader(tc.body), tc.ct, int64(len(tc.body)))
			u, err := OpenUpload(httptest.NewRecorder(), r, uploadBound, "file")
			if u != nil || !errors.Is(err, ErrUploadMalformed) {
				t.Errorf("OpenUpload = %v, %v; want nil, ErrUploadMalformed", u, err)
			}
		})
	}
}

// A body cut short inside the file part fails the read of Body, and Err
// says it is malformed.
func TestUploadCutShortInsideThePart(t *testing.T) {
	t.Parallel()

	body, ct := formBody(t, formPart{field: "file", filename: "a.md", content: bytes.Repeat([]byte("x"), 4096)})
	aborted := body[:len(body)/2]
	u, err := OpenUpload(httptest.NewRecorder(), uploadRequest(bytes.NewReader(aborted), ct, -1), uploadBound, "file")
	if err != nil {
		t.Fatalf("OpenUpload: %v", err)
	}
	if _, err := io.Copy(io.Discard, u.Body); err == nil {
		t.Fatal("reading a part cut short gave no error")
	}
	if err := u.Err(); !errors.Is(err, ErrUploadMalformed) {
		t.Errorf("Err = %v, want ErrUploadMalformed", err)
	}
}

func TestWriteBusy(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		retryAfter time.Duration
		want       string
	}{
		{5 * time.Second, "5"},
		{300 * time.Millisecond, "1"},
		{1500 * time.Millisecond, "2"},
		{0, "1"},
	} {
		rec := httptest.NewRecorder()
		WriteBusy(rec, tc.retryAfter, "too many uploads at once; try again")
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%v: status = %d, want 503", tc.retryAfter, rec.Code)
		}
		if got := rec.Header().Get("Retry-After"); got != tc.want {
			t.Errorf("%v: Retry-After = %q, want %q", tc.retryAfter, got, tc.want)
		}
		if got := rec.Header().Get("Content-Type"); got != jsonType {
			t.Errorf("%v: Content-Type = %q, want %q", tc.retryAfter, got, jsonType)
		}
		want := `{"error":{"code":"busy","message":"too many uploads at once; try again"}}`
		if got := body(t, rec); got != want {
			t.Errorf("%v: body = %q, want %q", tc.retryAfter, got, want)
		}
	}
}

// Err prefers the request body's own failure to the part's, and is nil
// when the part's read did not fail or the Upload was not made by
// OpenUpload.
func TestUploadErr(t *testing.T) {
	t.Parallel()

	tooLarge := &http.MaxBytesError{Limit: uploadBound}
	other := io.ErrUnexpectedEOF
	for _, tc := range []struct {
		name string
		u    *Upload
		want error
	}{
		{"wire too large, part other", &Upload{wire: &markedReader{err: tooLarge}, part: &markedReader{err: other}}, ErrUploadTooLarge},
		{"wire failed, part did not", &Upload{wire: &markedReader{err: tooLarge}, part: &markedReader{}}, nil},
		{"wire clean, part other", &Upload{wire: &markedReader{}, part: &markedReader{err: other}}, ErrUploadMalformed},
		{"wire deadline, part other", &Upload{wire: &markedReader{err: errStall}, part: &markedReader{err: other}}, ErrUploadStalled},
		{"part only, wire nil", &Upload{part: &markedReader{err: errStall}}, ErrUploadStalled},
		{"zero Upload", &Upload{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.u.Err(); !errors.Is(got, tc.want) || (tc.want == nil && got != nil) {
				t.Errorf("Err = %v, want %v", got, tc.want)
			}
		})
	}
}
