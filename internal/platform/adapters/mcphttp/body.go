package mcphttp

import (
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// MaxBody is the bound of an MCP request body, in bytes (ADR 0014 decision
// 2, ADR 0021 decision 8): PeekBody reads through it, and an endpoint gives
// it to its read deadline and to the SDK's MaxRequestBodyBytes.
const MaxBody int64 = 64 << 10

// peekChunk is how many bytes the batch peek reads at a time.
const peekChunk = 512

// The fixed answers of PeekBody. None echoes the request.
const (
	msgBatch    = "JSON-RPC batches are not accepted"
	msgStalled  = "the request body stopped arriving"
	msgTooLarge = "the request body is over 64 KiB"
)

// errBodyStopped replaces any read error of a request body other than
// io.EOF and *http.MaxBytesError, so the SDK's 400 text never holds a net
// error or an address (ADR 0009 §2).
var errBodyStopped = errors.New("body stopped arriving")

// PeekBody reads body through the MaxBody bound up to its first non-blank
// byte (ADR 0014 decision 2). It returns the body the next handler reads
// (the peeked bytes, then the rest through the same bound), or answers the
// refusal on w and returns false: 400 for a batch or a body that stopped
// arriving, 413 for more than MaxBody blank bytes. An empty or all-blank
// body passes, and a nil body is an empty one. A later read error other
// than io.EOF and *http.MaxBytesError reads as "body stopped arriving".
func PeekBody(w http.ResponseWriter, body io.ReadCloser) (io.ReadCloser, bool) {
	if body == nil {
		body = http.NoBody
	}
	limited := http.MaxBytesReader(w, body, MaxBody)
	var peeked []byte
	chunk := make([]byte, peekChunk)
	for {
		n, err := limited.Read(chunk)
		if i := firstNonBlank(chunk[:n]); i >= 0 {
			if chunk[i] == '[' {
				httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgBatch)
				return nil, false
			}
			peeked = append(peeked, chunk[:n]...)
			break
		}
		peeked = append(peeked, chunk[:n]...)
		if err == nil {
			continue
		}
		var tooLarge *http.MaxBytesError
		switch {
		case errors.Is(err, io.EOF):
		case errors.As(err, &tooLarge):
			httpserver.WriteJSONError(w, http.StatusRequestEntityTooLarge, "too_large", msgTooLarge)
			return nil, false
		default:
			httpserver.WriteJSONError(w, http.StatusBadRequest, "bad_request", msgStalled)
			return nil, false
		}
		break
	}
	return &peekedBody{r: io.MultiReader(bytes.NewReader(peeked), limited), c: limited}, true
}

// firstNonBlank returns the index of the first byte of b that is not JSON
// whitespace, or -1.
func firstNonBlank(b []byte) int {
	for i, c := range b {
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return i
		}
	}
	return -1
}

// peekedBody is the body the next handler reads after the peek. A read
// error other than io.EOF and *http.MaxBytesError becomes errBodyStopped.
type peekedBody struct {
	r io.Reader
	c io.Closer
}

// Read reads the peeked bytes, then the rest of the body.
func (b *peekedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == nil || errors.Is(err, io.EOF) {
		return n, err
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return n, err
	}
	return n, errBodyStopped
}

// Close closes the request body.
func (b *peekedBody) Close() error {
	return b.c.Close()
}
