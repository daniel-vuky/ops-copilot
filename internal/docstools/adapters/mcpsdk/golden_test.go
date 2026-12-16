package mcpsdk_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/daniel-vuky/ops-copilot/internal/docstools/adapters/mcpsdk"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
)

// update rewrites the golden file instead of comparing with it. Use it only
// for an intended change of what public /mcp answers.
var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// goldenPublicAnswers holds the answers TestPublicAnswersGolden compares.
const goldenPublicAnswers = "public_answers.golden"

// The parts of a log line that differ from run to run or from build to
// build: its time, and the functions, files and lines of a stack.
var (
	logTime  = regexp.MustCompile(`"time":"[^"]*",`)
	logStack = regexp.MustCompile(`"stack":"(?:[^"\\]|\\.)+"`)
)

// TestPublicAnswersGolden pins what public /mcp answers, byte for byte, and
// the log lines it writes, so code it shares with the internal endpoint
// (ADR 0021 decision 8) can change without changing it: status, headers
// without Date, framing and body of each kind of answer.
func TestPublicAnswersGolden(t *testing.T) {
	t.Parallel()

	token := []string{"Authorization: Bearer " + testToken}
	toolCall := func(tool, args string) string {
		return `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`
	}
	const toolsList = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	panicSearch := func(context.Context, string) ([]knowledge.Hit, error) { panic(errors.New("tool fault")) }
	panicList := func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				panic("list fault")
			}
			return next(ctx, method, req)
		}
	}

	tests := []struct {
		name   string
		header []string // header lines besides those the SDK requires
		body   string
		// missing is how many bytes of the declared length never arrive.
		missing int
		search  func(context.Context, string) ([]knowledge.Hit, error)
		extra   []mcp.Middleware
	}{
		{name: "initialize", header: token, body: `{"jsonrpc":"2.0","id":1,"method":"initialize","params":` +
			`{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"golden","version":"0"}}}`},
		{name: "initialized notification", header: token, body: `{"jsonrpc":"2.0","method":"notifications/initialized"}`},
		{name: "tools/list", header: token, body: toolsList},
		{name: "search_docs", header: token, body: toolCall("search_docs", `{"query":"restart worker"}`)},
		{name: "search_docs refused", header: token, body: toolCall("search_docs", `{"query":"restart","limit":21}`)},
		{name: "search_docs wrong type", header: token, body: toolCall("search_docs", `{"query":"restart","limit":"5"}`)},
		{name: "get_doc", header: token, body: toolCall("get_doc", `{"doc":1}`)},
		{name: "get_doc refused", header: token, body: toolCall("get_doc", `{"doc":99}`)},
		{name: "get_doc missing doc", header: token, body: toolCall("get_doc", `{"page":1}`)},
		{name: "panic in a tool", header: token, body: toolCall("search_docs", `{"query":"restart"}`), search: panicSearch},
		{name: "panic in another method", header: token, body: toolsList, extra: []mcp.Middleware{panicList}},
		{name: "batch", header: token, body: "[" + toolsList + "]"},
		{name: "blanks over 64 KiB", header: token, body: strings.Repeat(" ", maxBody+1)},
		{name: "object over 64 KiB", header: token, body: "{" + strings.Repeat(" ", maxBody)},
		{name: "stalled before the first byte", header: token, missing: 100},
		{name: "stalled after the first byte", header: token, body: `{"jsonrpc"`, missing: 100},
		{name: "no credential", body: toolsList},
		{name: "other origin", header: append([]string{"Origin: https://evil.example.test"}, token...), body: toolsList},
	}

	var got bytes.Buffer
	for _, tt := range tests {
		s := newServer(t, &portDocs{search: tt.search}, func(o *mcpsdk.HandlerOptions) {
			if tt.missing > 0 {
				smallBodyWindow(&o.Middleware)
			}
		}, tt.extra...)
		fmt.Fprintf(&got, "=== %s\n", tt.name)
		dumpAnswer(t, &got, s.url, tt.header, tt.body, len(tt.body)+tt.missing)
		logs := logTime.ReplaceAllString(s.logs.String(), "")
		fmt.Fprintf(&got, "--- log\n%s", logStack.ReplaceAllString(logs, `"stack":"STACK"`))
	}

	path := filepath.Join("testdata", goldenPublicAnswers)
	if *update {
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(got.Bytes(), want) {
		return
	}
	gotLines, wantLines := strings.Split(got.String(), "\n"), strings.Split(string(want), "\n")
	for i := range min(len(gotLines), len(wantLines)) {
		if gotLines[i] != wantLines[i] {
			t.Fatalf("%s line %d:\n got %.2000q\nwant %.2000q", path, i+1, gotLines[i], wantLines[i])
		}
	}
	t.Fatalf("got %d lines, %s has %d", len(gotLines), path, len(wantLines))
}

// dumpAnswer posts body with the declared length to url and writes the
// answer to out: the status, the header lines in order without Date, the
// framing and the body.
func dumpAnswer(t *testing.T, out *bytes.Buffer, url string, header []string, body string, length int) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	lines := append([]string{
		"POST /mcp HTTP/1.1",
		"Host: ops.example.test",
		"Content-Type: application/json",
		"Accept: application/json, text/event-stream",
		fmt.Sprintf("Content-Length: %d", length),
	}, header...)
	if _, err := io.WriteString(conn, strings.Join(lines, "\r\n")+"\r\n\r\n"+body); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	fmt.Fprintf(out, "%s %s\n", resp.Proto, resp.Status)
	var head []string
	for k, vals := range resp.Header {
		if k == "Date" {
			continue
		}
		for _, v := range vals {
			head = append(head, k+": "+v)
		}
	}
	slices.Sort(head)
	for _, l := range head {
		fmt.Fprintln(out, l)
	}
	fmt.Fprintf(out, "(length %d, transfer encoding %v, close %v)\n%s\n",
		resp.ContentLength, resp.TransferEncoding, resp.Close, answer)
}
