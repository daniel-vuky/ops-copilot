package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
)

// rawWait bounds every read and write of the raw client below.
const rawWait = 20 * time.Second

// serveHTTP serves newHTTPHandler(d) on a plain HTTP test server, with the
// system clock, a discarding logger and a ready /healthz, and returns its
// address.
func serveHTTP(t *testing.T, d httpDeps) string {
	t.Helper()
	ready := &httpserver.Readiness{}
	ready.SetReady(true)
	d.Config = e2eConfig()
	d.DB = openE2EDB(t)
	d.Provider = newFakeIDP()
	d.Clock = clock.System{}
	d.Logger = slog.New(slog.DiscardHandler)
	d.Ready = ready
	h, err := newHTTPHandler(d)
	if err != nil {
		t.Fatalf("newHTTPHandler: %v", err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// outcome is what became of a refused upload's connection.
type outcome int

// The outcomes of refusedUpload.
const (
	kept           outcome = iota // the 401 arrived and the connection served the next request
	writeFailed                   // the server stopped reading the body
	readFailed                    // the 401 never arrived
	announcedClose                // the 401 arrived with Connection: close
	wrongStatus                   // an answer other than the guard's 401
	nextFailed                    // the 401 arrived but the next request failed
)

// String names o in test failures.
func (o outcome) String() string {
	return [...]string{"kept", "write failed", "read failed", "announced close", "wrong status", "next failed"}[o]
}

// refusedUpload sends an anonymous POST /api/documents with a body of n
// bytes from a client that writes the whole request before it reads, as a
// browser may while it uploads, then GET /healthz on the same connection.
// It returns what became of the connection and a detail for failures.
func refusedUpload(t *testing.T, addr string, n int) (outcome, string) {
	t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(rawWait)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	br := bufio.NewReader(conn)
	head := fmt.Sprintf("POST /api/documents HTTP/1.1\r\nHost: ops.example.test\r\n"+
		"Content-Type: application/octet-stream\r\nContent-Length: %d\r\n\r\n", n)
	if _, err := conn.Write(append([]byte(head), bytes.Repeat([]byte("x"), n)...)); err != nil {
		return writeFailed, err.Error()
	}
	status, closing, err := readAnswer(br)
	switch {
	case err != nil:
		return readFailed, err.Error()
	case status != http.StatusUnauthorized:
		return wrongStatus, fmt.Sprintf("status %d, want 401", status)
	case closing:
		return announcedClose, ""
	}
	if _, err := io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: ops.example.test\r\n\r\n"); err != nil {
		return nextFailed, err.Error()
	}
	status, _, err = readAnswer(br)
	if err != nil || status != http.StatusOK {
		return nextFailed, fmt.Sprintf("status %d, error %v", status, err)
	}
	return kept, ""
}

// readAnswer reads one answer and its body, and reports its status and
// whether the server announced it closes the connection.
func readAnswer(br *bufio.Reader) (int, bool, error) {
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = res.Body.Close() }()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return 0, false, err
	}
	return res.StatusCode, res.Close, nil
}

// The /api tree is wrapped in the body policy of ADR 0009: a refused body
// up to the drain limit is read and discarded, so the guard's answer
// reaches a client that sends everything before reading, and the
// connection survives. The drain limit is the documents' body bound, or
// the multipart slack alone without a library, and a closed Stopping stops
// the drains.
func TestAPIBodyPolicyWired(t *testing.T) {
	const maxFile = 1 << 20
	stopped := make(chan struct{})
	close(stopped)
	docs := knowledge.NewService(knowledge.ServiceDeps{MaxFileBytes: maxFile, MaxTotalBytes: 10 * maxFile})
	withDocs := serveHTTP(t, httpDeps{Knowledge: docs})
	withoutDocs := serveHTTP(t, httpDeps{})
	stopping := serveHTTP(t, httpDeps{Knowledge: docs, Stopping: stopped})

	for _, tc := range []struct {
		name string
		addr string
		n    int
		kept bool
	}{
		{"documents bound", withDocs, maxFile + knowledge.BodySlack, true},
		{"past the documents bound", withDocs, maxFile + knowledge.BodySlack + 1, false},
		{"slack without a library", withoutDocs, knowledge.BodySlack, true},
		{"past the slack without a library", withoutDocs, knowledge.BodySlack + 1, false},
		{"stopping", stopping, 512 << 10, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, detail := refusedUpload(t, tc.addr, tc.n)
			// Without a drain, net/http answers with Connection: close or,
			// depending on the socket buffers, resets the connection first;
			// anything else is a failure.
			closed := got == writeFailed || got == readFailed || got == announcedClose
			if tc.kept && got != kept || !tc.kept && !closed {
				t.Errorf("%d bytes: %v (%s), want kept %v", tc.n, got, detail, tc.kept)
			}
		})
	}
}

// The drain limit is the largest /api body bound (ADR 0009 §3, ADR 0016
// decision 7): the stack upload bound when STACK_MAX_FILE_MB is above
// DOCUMENT_MAX_FILE_MB, else the documents bound.
func TestAPIBodyDrainLimitFollowsStacks(t *testing.T) {
	const (
		docFile   = 1 << 20
		stackFile = 3 << 20
		bigDoc    = 4 << 20
	)
	cfg := e2eConfig()
	cfg.DocumentMaxFileBytes = docFile
	cfg.StackMaxFileBytes = stackFile
	db := openE2EDB(t)
	stackSvc := newStacksService(cfg, db, clock.System{}, slog.New(slog.DiscardHandler),
		newProjectsService(cfg, db, clock.System{}))
	if got := stackSvc.MaxFileBytes(); got != stackFile {
		t.Fatalf("stack service MaxFileBytes %d, want STACK_MAX_FILE_MB's %d", got, stackFile)
	}
	docs := knowledge.NewService(knowledge.ServiceDeps{MaxFileBytes: docFile, MaxTotalBytes: 10 * docFile})
	bigDocs := knowledge.NewService(knowledge.ServiceDeps{MaxFileBytes: bigDoc, MaxTotalBytes: 10 * bigDoc})
	stackAbove := serveHTTP(t, httpDeps{Knowledge: docs, Stacks: stackSvc})
	docsAbove := serveHTTP(t, httpDeps{Knowledge: bigDocs, Stacks: stackSvc})

	for _, tc := range []struct {
		name string
		addr string
		n    int
		kept bool
	}{
		{"stack bound", stackAbove, stackFile + stacks.BodySlack, true},
		{"past the stack bound", stackAbove, stackFile + stacks.BodySlack + 1, false},
		{"documents bound above the stack's", docsAbove, bigDoc + knowledge.BodySlack, true},
		{"past the documents bound above the stack's", docsAbove, bigDoc + knowledge.BodySlack + 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, detail := refusedUpload(t, tc.addr, tc.n)
			closed := got == writeFailed || got == readFailed || got == announcedClose
			if tc.kept && got != kept || !tc.kept && !closed {
				t.Errorf("%d bytes: %v (%s), want kept %v", tc.n, got, detail, tc.kept)
			}
		})
	}
}
