package anthropicapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// testKey is a visibly made-up API key.
const testKey = "sk-ant-test-not-a-real-key-000"

// fakeAPI is a Messages API over HTTP. It plays its replies one after another
// and keeps what it was asked. A request it has no reply for fails the test.
type fakeAPI struct {
	URL string

	t        *testing.T
	mu       sync.Mutex
	replies  []reply
	requests []apiRequest
}

// apiRequest is one request the fake got.
type apiRequest struct {
	Path   string
	Header http.Header
	Body   []byte
}

// reply is one response: a status, headers and the parts of a body, each
// flushed as it is written.
type reply struct {
	Status int               // 200 when it is 0
	Header map[string]string // the content type is an event stream unless it is set
	Parts  []part
	// Cut closes the connection after the last part, without ending the
	// response; with no part and no status, before the response begins.
	Cut bool
}

// part is one piece of a body. When Wait is set, the fake waits for it to
// close, or for the client to go away, before it writes Data.
type part struct {
	Data string
	Wait <-chan struct{}
}

// newFakeAPI starts a fake that ends with the test.
func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	f := &fakeAPI{t: t}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

// Play adds replies to those that are still to be played.
func (f *fakeAPI) Play(replies ...reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies = append(f.replies, replies...)
}

// Requests returns what the fake was asked so far.
func (f *fakeAPI) Requests() []apiRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]apiRequest(nil), f.requests...)
}

// next keeps req and takes the reply to it.
func (f *fakeAPI) next(req apiRequest) (reply, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	if len(f.replies) == 0 {
		return reply{}, false
	}
	r := f.replies[0]
	f.replies = f.replies[1:]
	return r, true
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Errorf("fake API: read the request: %v", err)
	}
	rep, ok := f.next(apiRequest{Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
	if !ok {
		f.t.Errorf("fake API: no reply for a request to %s", r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if rep.Cut && len(rep.Parts) == 0 && rep.Status == 0 {
		panic(http.ErrAbortHandler)
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	for name, value := range rep.Header {
		w.Header().Set(name, value)
	}
	if rep.Status != 0 {
		w.WriteHeader(rep.Status)
	}
	rc := http.NewResponseController(w)
	_ = rc.Flush() // a client that went away is the test's business
	for _, p := range rep.Parts {
		if p.Wait != nil {
			select {
			case <-p.Wait:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = io.WriteString(w, p.Data)
		_ = rc.Flush()
	}
	if rep.Cut {
		panic(http.ErrAbortHandler)
	}
}

// fakeAnswer is an answer of the model.
type fakeAnswer struct {
	Blocks []fakeBlock
	Stop   string // the stop reason
	// Details is the JSON of stop_details, null when it is empty.
	Details string
	Usage   fakeUsage
}

// fakeUsage is the usage of an answer.
type fakeUsage struct{ Input, CacheCreation, CacheRead, Output int64 }

// fakeBlock is a content block: how it starts and the deltas that follow.
type fakeBlock struct {
	Start  string
	Deltas []string
}

// textBlock is a text streamed in the given pieces.
func textBlock(pieces ...string) fakeBlock {
	b := fakeBlock{Start: `{"type":"text","text":""}`}
	for _, p := range pieces {
		b.Deltas = append(b.Deltas, `{"type":"text_delta","text":`+quoted(p)+`}`)
	}
	return b
}

// thinkingBlock is a thinking block with its signature.
func thinkingBlock(text, signature string) fakeBlock {
	return fakeBlock{
		Start: `{"type":"thinking","thinking":"","signature":""}`,
		Deltas: []string{
			`{"type":"thinking_delta","thinking":` + quoted(text) + `}`,
			`{"type":"signature_delta","signature":` + quoted(signature) + `}`,
		},
	}
}

// callBlock is a tool call whose input is streamed in the given pieces.
func callBlock(id, name string, input ...string) fakeBlock {
	b := fakeBlock{Start: `{"type":"tool_use","id":` + quoted(id) + `,"name":` + quoted(name) + `,"input":{}}`}
	for _, p := range input {
		b.Deltas = append(b.Deltas, `{"type":"input_json_delta","partial_json":`+quoted(p)+`}`)
	}
	return b
}

// Parts returns the events of the answer, one part each.
func (a fakeAnswer) Parts() []part {
	u := a.Usage
	parts := []part{event("message_start", fmt.Sprintf(
		`{"type":"message_start","message":{"id":"msg_test","type":"message","role":"assistant","model":"claude-test","content":[],`+
			`"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":1}}}`,
		u.Input, u.CacheCreation, u.CacheRead))}
	for i, b := range a.Blocks {
		parts = append(parts, blockStart(i, b))
		for _, d := range b.Deltas {
			parts = append(parts, blockDelta(i, d))
		}
		parts = append(parts, blockStop(i))
	}
	details := a.Details
	if details == "" {
		details = "null"
	}
	return append(parts,
		event("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%s,"stop_sequence":null,"stop_details":%s},"usage":{"output_tokens":%d}}`,
			quoted(a.Stop), details, u.Output)),
		event("message_stop", `{"type":"message_stop"}`),
	)
}

// Reply returns the answer as a whole response with the given request id.
func (a fakeAnswer) Reply(requestID string) reply {
	return reply{Header: map[string]string{"Request-Id": requestID}, Parts: a.Parts()}
}

// blockStart, blockDelta and blockStop are the events of the block at
// index i. blockStart sends no delta of b.
func blockStart(i int, b fakeBlock) part {
	return event("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":%s}`, i, b.Start))
}

func blockDelta(i int, delta string) part {
	return event("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, i, delta))
}

func blockStop(i int) part {
	return event("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, i))
}

// event is one event of a stream.
func event(name, data string) part {
	return part{Data: "event: " + name + "\ndata: " + data + "\n\n"}
}

// errorBody is the body the API gives with an error.
func errorBody(kind, message string) string {
	return `{"type":"error","error":{"type":` + quoted(kind) + `,"message":` + quoted(message) + `}}`
}

// errorReply is a response with an error status. Header adds to its headers.
func errorReply(status int, kind, message string, header map[string]string) reply {
	h := map[string]string{"Content-Type": "application/json"}
	for name, value := range header {
		h[name] = value
	}
	return reply{Status: status, Header: h, Parts: []part{{Data: errorBody(kind, message)}}}
}

// quoted returns s as a JSON string.
func quoted(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// sentBody is the body of a request, decoded.
type sentBody struct {
	Model     string        `json:"model"`
	MaxTokens int64         `json:"max_tokens"`
	System    []sentBlock   `json:"system"`
	Tools     []sentTool    `json:"tools"`
	Messages  []sentMessage `json:"messages"`
}

// sentTool is a tool as a request lists it.
type sentTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

// sentMessage is a message of a request.
type sentMessage struct {
	Role    string      `json:"role"`
	Content []sentBlock `json:"content"`
}

// sentBlock is a block of a message, of the system text or of a tool result.
type sentBlock struct {
	Type      string      `json:"type"`
	Text      string      `json:"text"`
	Thinking  string      `json:"thinking"`
	Signature string      `json:"signature"`
	ToolUseID string      `json:"tool_use_id"`
	IsError   bool        `json:"is_error"`
	Content   []sentBlock `json:"content"`
}

// Bodies returns the bodies of the requests so far, decoded.
func (f *fakeAPI) Bodies() []sentBody {
	f.t.Helper()
	var out []sentBody
	for i, req := range f.Requests() {
		var body sentBody
		if err := json.Unmarshal(req.Body, &body); err != nil {
			f.t.Fatalf("the body of request %d: %v", i+1, err)
		}
		out = append(out, body)
	}
	return out
}
