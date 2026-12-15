package mcphttp

import (
	"net/http"
	"strings"
)

// cacheNoStore is the Cache-Control of every answer of an MCP endpoint (ADR
// 0014 decision 2, ADR 0021 decision 8).
const cacheNoStore = "no-store"

// corsPrefix starts every CORS response header; an MCP endpoint sends none
// (ADR 0014 decision 2).
const corsPrefix = "Access-Control-"

// NoStore returns w with Cache-Control: no-store set, and every
// Access-Control-* header removed, on whatever answer is written through it
// (ADR 0014 decision 2). The result keeps Flush and Unwrap, so
// http.ResponseController works on it.
func NoStore(w http.ResponseWriter) http.ResponseWriter {
	return &noStoreWriter{ResponseWriter: w}
}

// noStoreWriter sets Cache-Control: no-store, and removes any
// Access-Control-* header, at each WriteHeader and at the first Write or
// Flush, so neither the SDK, which overwrites Cache-Control, nor any other
// inner handler can send an answer without it (ADR 0014 decision 2). It
// keeps Unwrap and Flush, so http.ResponseController and the SDK's flushes
// reach the connection.
type noStoreWriter struct {
	http.ResponseWriter
	sent bool // the final header was written
}

// fixHeader sets Cache-Control: no-store and drops the CORS headers.
func (w *noStoreWriter) fixHeader() {
	h := w.Header()
	h.Set("Cache-Control", cacheNoStore)
	for k := range h {
		if len(k) > len(corsPrefix) && strings.EqualFold(k[:len(corsPrefix)], corsPrefix) {
			delete(h, k)
		}
	}
}

// WriteHeader fixes the header, then writes it. An informational (1xx)
// status leaves the final header still to come.
func (w *noStoreWriter) WriteHeader(code int) {
	if !w.sent {
		w.fixHeader()
	}
	if code >= http.StatusOK {
		w.sent = true
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write fixes the header when it is not written yet, then writes b.
func (w *noStoreWriter) Write(b []byte) (int, error) {
	if !w.sent {
		w.fixHeader()
		w.sent = true
	}
	return w.ResponseWriter.Write(b)
}

// Flush sends buffered data to the client, ignoring any error; see
// FlushError.
func (w *noStoreWriter) Flush() {
	_ = w.FlushError()
}

// FlushError fixes the header when it is not written yet, then sends
// buffered data to the client and returns any error, for
// http.ResponseController.
func (w *noStoreWriter) FlushError() error {
	if !w.sent {
		w.fixHeader()
		w.sent = true
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap returns the wrapped writer, for http.ResponseController.
func (w *noStoreWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
