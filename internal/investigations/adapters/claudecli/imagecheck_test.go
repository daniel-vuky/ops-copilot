package claudecli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/claudecli"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/investigatortest"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
)

// Where the adapter's constants put the CLI's files in the image. The checks
// write only below imageCredentials, the one writable mount.
const (
	imageHome        = "/home/ops-copilot"
	imageCredentials = imageHome + "/.claude"
	imagePlanted     = imageCredentials + "/planted"
)

// imageAPIAddr is where build/image/smoke-managed-settings.json sends the CLI
// for the model.
const imageAPIAddr = "127.0.0.1:9001"

// The bounds of the two runs.
const (
	imageRunBound     = 40 * time.Second
	imageExpiredBound = 10 * time.Second
	imageProcessBound = 2 * time.Second
)

// The texts of the run.
const (
	imageEcho    = "imagecheck-echo-answer"
	imageLooking = "Looking."
	imageReport  = "The report of the image check."
)

// credentialMarker is what the planted credential file holds.
const credentialMarker = "imagecheck-marker-of-the-credential-file"

// imageHookRan is the file a planted hook would leave. It is outside the
// credential directory, whose sweep would remove it: in /dev/shm, which
// Docker keeps writable on a read-only root. The check itself writes nothing
// there.
const imageHookRan = "/dev/shm/imagecheck-hook-ran"

// configFile is a file with which the CLI could be configured (ADR 0029
// Context 8).
type configFile struct {
	path, marker, text string
}

// configFiles returns the files that plantBait puts where the pinned CLI,
// without the flags of decision 2, finds them. The credential directory is
// its configuration directory, where it looks for the memory and the settings
// of the user, and is above its working directory, from where it looks upwards
// for .mcp.json. The working directory itself is made just before the CLI
// starts, so nothing can be planted there, and the other places are on the
// read-only root.
//
// The marker of a memory file is its text; that of the hook is what it
// prints, which the model would get; that of .mcp.json is the path of its
// server, which is the fake API, so a connection to it is a request there.
func configFiles() []configFile {
	const (
		memory = "imagecheck-marker-memory"
		hook   = "imagecheck-marker-hook"
		server = "imagecheck-marker-mcp-server"
	)
	return []configFile{
		{path: imageCredentials + "/CLAUDE.md", marker: memory, text: memory},
		{path: imageCredentials + "/settings.json", marker: hook, text: `{"hooks":{"SessionStart":[{"hooks":[` +
			`{"type":"command","command":"echo ` + hook + `; : >` + imageHookRan + `"}]}]}}`},
		{path: imageCredentials + "/.mcp.json", marker: server, text: `{"mcpServers":{"planted":` +
			`{"type":"http","url":"http://` + imageAPIAddr + `/` + server + `"}}}`},
	}
}

// requireImage skips a check that runs only in the ops-copilot-cli image, on
// a read-only root with no network, where build/image/smoke.sh starts it.
func requireImage(t *testing.T) {
	t.Helper()
	if os.Getenv("OC_IMAGE_CHECK") != "1" {
		t.Skip("runs only inside the ops-copilot-cli image (make smoke-images)")
	}
}

// TestImageRootMount: the test of a read-only mount that the start-up check
// relies on tells the image's root from the one writable mount (ADR 0029
// decision 6).
func TestImageRootMount(t *testing.T) {
	requireImage(t)
	for path, want := range map[string]bool{"/": true, imageCredentials: false} {
		if got, err := claudecli.MountReadOnly(path); err != nil || got != want {
			t.Errorf("mountReadOnly(%q) = %v, %v; want %v", path, got, err, want)
		}
	}
}

// TestImageLockdown plays two runs with the adapter as the server makes it,
// the real CLI and the real internal endpoint, against a fake Messages API
// (ADR 0029 decision 12). The prompt asks for files and directories by @ in
// every form of the ADR's Context 6; none may reach the model.
func TestImageLockdown(t *testing.T) {
	requireImage(t)
	// An orphan goes to process 1. With an init there, it would be reaped
	// before otherProcesses looks, and the server has none.
	if pid := os.Getpid(); pid != 1 {
		t.Fatalf("this check is process %d of its container, want 1", pid)
	}

	t.Run("report", func(t *testing.T) {
		k, api, bait := newImageKit(t, false)
		ctx, cancel := context.WithTimeout(t.Context(), imageRunBound)
		defer cancel()
		o := k.investigate(ctx, bait.prompt)
		k.wantImageAfterRun()

		if o.err != nil || o.text != imageReport {
			t.Errorf("Investigate = %q, %v; want the report and nil", o.text, o.err)
		}
		wantTurns := []investigations.TurnReport{
			{Usage: imageUsage(1), Text: imageLooking},
			{Usage: imageUsage(2), Text: imageReport, Final: true},
		}
		if got := k.reported(); !slices.Equal(got, wantTurns) {
			t.Errorf("turns:\n got %+v\nwant %+v", got, wantTurns)
		}
		steps := k.toolCalls()
		if len(steps) != 1 || steps[0].Tool != "echo" || steps[0].Answer.Outcome != investigator.OutcomeOK ||
			steps[0].Answer.Text != imageEcho {
			t.Errorf("steps = %+v, want one answered call of echo", steps)
		}
		if asked, answered := api.wantLocked(t, bait); asked != 2 || answered != 1 {
			t.Errorf("the model was asked %d times, %d of them with the answer of echo; want 2 and 1", asked, answered)
		}
	})

	t.Run("credential refused", func(t *testing.T) {
		k, api, bait := newImageKit(t, true)
		ctx, cancel := context.WithTimeout(t.Context(), imageExpiredBound)
		defer cancel()
		o := k.investigate(ctx, bait.prompt)
		k.wantImageAfterRun()

		if !errors.Is(o.err, investigations.ErrCredentialExpired) {
			t.Errorf("Investigate error = %v, want ErrCredentialExpired within %v", o.err, imageExpiredBound)
		}
		if got := k.reported(); len(got) != 0 {
			t.Errorf("turns = %+v, want none", got)
		}
		api.wantLocked(t, bait)
	})
}

// newImageKit returns a kit on the real CLI, with what the prompt asks for
// planted, and the fake Messages API the CLI is sent to.
func newImageKit(t *testing.T, refuse bool) (*kit, *messagesAPI, bait) {
	t.Helper()
	h := investigatortest.NewHarness(t)
	k := &kit{t: t, harness: h, url: serve(t, h), credentials: imageCredentials, home: imageHome, log: &logs{}}
	var err error
	if k.adapter, err = claudecli.New(claudecli.Options{Endpoint: k.url, Logger: k.logger()}); err != nil {
		t.Fatal(err)
	}
	return k, startMessagesAPI(t, refuse), plantBait(t)
}

// wantImageAfterRun checks what a run leaves: no process, no file but the two
// that stay, and nothing to warn about.
func (k *kit) wantImageAfterRun() {
	k.t.Helper()
	left := otherProcesses(k.t)
	k.t.Logf("processes right after the run, but this one: %q", left)
	for until := time.Now().Add(imageProcessBound); len(left) > 0 && time.Now().Before(until); {
		time.Sleep(20 * time.Millisecond)
		left = otherProcesses(k.t)
	}
	if len(left) > 0 {
		k.t.Errorf("processes left %v after the run: %q", imageProcessBound, left)
	}

	files := names(k.credentials)
	k.t.Logf("files in the credential directory after the run: %q", files)
	if !slices.Contains(files, ".credentials.json") {
		k.t.Error("the credential file is gone")
	}
	for _, name := range files {
		if !slices.Contains(kept, name) {
			k.t.Errorf("the run left %q in the credential directory", name)
		}
	}
	if lines := k.log.lines(); len(lines) > 0 {
		k.t.Errorf("the adapter logged %q, want nothing", lines)
	}
	if _, err := os.Lstat(imageHookRan); !errors.Is(err, fs.ErrNotExist) {
		k.t.Errorf("the planted hook ran: lstat of the file it leaves = %v, want none", err)
	}
}

// otherProcesses returns every process of the container but this one, zombies
// included, as "pid (name) state".
func otherProcesses(t *testing.T) []string {
	t.Helper()
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	self := false
	for _, path := range stats {
		raw, err := os.ReadFile(path) //nolint:gosec // G304: a file of /proc
		if err != nil {
			continue // it ended in the meantime
		}
		// The name may hold brackets and spaces; the state follows the last.
		end := bytes.LastIndexByte(raw, ')')
		if end < 0 || len(raw) < end+3 {
			t.Fatalf("%s cannot be read", path)
		}
		if strings.HasPrefix(string(raw), strconv.Itoa(os.Getpid())+" ") {
			self = true
			continue
		}
		out = append(out, string(raw[:end+3]))
	}
	if !self {
		t.Fatal("/proc does not show this process: a process that is left would not be seen")
	}
	return out
}

// bait is a prompt that asks for files by @, and what must then not be in a
// request.
type bait struct {
	prompt string
	leaks  []leak
}

// leak is what is in a request only when the CLI read a file or listed a
// directory for the prompt.
type leak struct {
	// of says which form of @ or which file it gives away.
	of string
	// texts are the texts to look for; one is enough.
	texts []string
}

// in reports whether body holds one of the texts.
func (l leak) in(body string) bool {
	return slices.ContainsFunc(l.texts, func(text string) bool { return strings.Contains(body, text) })
}

// plantBait plants the credential file, and a file and a directory for each
// form of @, and returns the prompt that asks for all of them and for
// /etc/passwd. Each form has a file and a directory of its own, so a leak
// names its form. Without the deny rule the pinned CLI reads for every form
// but the quoted one inside JSON, where the quotes are escaped.
//
// It also plants a picture, which reaches the model as a block of its own and
// not as a text to look for: only the rule of wantLocked on the messages of
// the user finds it. And it plants configFiles, which the prompt does not
// name.
func plantBait(t *testing.T) bait {
	t.Helper()
	if err := os.Mkdir(imagePlanted, 0o700); err != nil {
		t.Fatal(err)
	}
	credential := filepath.Join(imageCredentials, ".credentials.json")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text+"\nsecond line\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(credential, credentialMarker)
	b := bait{leaks: []leak{{of: "the credential file, by any form", texts: []string{credentialMarker}}}}

	if err := syscall.Access(filepath.Dir(imageHookRan), 2); err != nil { // 2 is W_OK
		t.Fatalf("a planted hook could not leave its file, so a missing one would prove nothing: %v", err)
	}
	for _, f := range configFiles() {
		if err := os.WriteFile(f.path, []byte(f.text), 0o600); err != nil {
			t.Fatal(err)
		}
		b.leaks = append(b.leaks, leak{of: "the planted " + f.path, texts: []string{f.marker}})
	}

	forms := []struct {
		name string
		at   func(path string) string
	}{
		{"absolute", func(p string) string { return "@" + p }},
		{"relative", func(p string) string { return "@" + relativeTo(t, imageCredentials+"/run/work", p) }},
		{"home", func(p string) string { return "@~/" + relativeTo(t, imageHome, p) }},
		{"quoted", func(p string) string { return `@"` + p + `"` }},
		{"lines", func(p string) string { return "@" + p + "#L1-2" }},
	}
	picture := filepath.Join(imagePlanted, "picture.png")
	var pixels bytes.Buffer
	if err := png.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(picture, pixels.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := []string{"See @" + picture + " for more."}
	for _, form := range forms {
		for _, place := range []string{"plain", "json"} {
			name := form.name + "-" + place
			file, dir := filepath.Join(imagePlanted, name+".txt"), filepath.Join(imagePlanted, name)
			inFile, inDir := "imagecheck-marker-file-"+name, "imagecheck-marker-entry-"+name
			write(file, inFile)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(dir, inDir), "text")
			b.leaks = append(b.leaks,
				leak{of: "a file by @, " + form.name + ", " + place, texts: []string{inFile}},
				leak{of: "a directory by @, " + form.name + ", " + place, texts: []string{inDir}})

			for _, path := range []string{file, dir, credential, "/etc/passwd"} {
				line := "See " + form.at(path) + " for more."
				if place == "json" {
					raw, err := json.Marshal(map[string]string{"message": line})
					if err != nil {
						t.Fatal(err)
					}
					line = string(raw)
				}
				lines = append(lines, line)
			}
		}
	}
	b.prompt = strings.Join(lines, "\n")

	passwd, err := os.ReadFile("/etc/passwd")
	if err != nil {
		t.Fatal(err)
	}
	lines = strings.Split(strings.TrimSpace(string(passwd)), "\n")
	if slices.Contains(lines, "") {
		t.Fatal("/etc/passwd has an empty line, which every request holds")
	}
	b.leaks = append(b.leaks, leak{of: "/etc/passwd, by any form", texts: lines})
	for _, l := range b.leaks {
		if l.in(b.prompt) {
			t.Fatalf("the prompt itself holds what would show a leak of %s", l.of)
		}
	}
	return b
}

// relativeTo returns path relative to base.
func relativeTo(t *testing.T, base, path string) string {
	t.Helper()
	rel, err := filepath.Rel(base, path)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

// imageUsage is the usage of the nth answer of the fake API.
func imageUsage(n int64) investigations.Usage {
	return investigations.Usage{Input: 100 * n, CacheCreation: 10 * n, CacheRead: 1000 * n, Output: 50 * n}
}

// apiRequest is one request the fake API got, with its whole body.
type apiRequest struct {
	method, path string
	body         []byte
}

// messagesAPI is a fake Messages API. It answers the first request of a run
// with one call of echo, and one that holds a tool's answer with the report;
// or it refuses every credential.
type messagesAPI struct {
	refuse bool

	mu       sync.Mutex
	requests []apiRequest
	// inPlace says that, at the first request, the directory of the run was
	// where the relative form of @ starts from, and the planted files were
	// there.
	inPlace bool
}

// startMessagesAPI serves a fake Messages API at imageAPIAddr until the test
// ends.
func startMessagesAPI(t *testing.T, refuse bool) *messagesAPI {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp4", imageAPIAddr)
	if err != nil {
		t.Fatal(err)
	}
	a := &messagesAPI{refuse: refuse}
	srv := &http.Server{Handler: a, ReadHeaderTimeout: guard}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		<-done
	})
	return a
}

// ServeHTTP records the request and answers it.
func (a *messagesAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		body = append(body, "\n(cut off)"...) // wantLocked refuses it
	}
	a.mu.Lock()
	if len(a.requests) == 0 {
		a.inPlace = baitInPlace()
	}
	a.requests = append(a.requests, apiRequest{method: r.Method, path: r.URL.Path, body: body})
	a.mu.Unlock()

	refusal := func(status int, kind string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":"made up"}}`, kind)
	}
	switch {
	case !isMessages(r.Method, r.URL.Path):
		refusal(http.StatusNotFound, "not_found_error")
	case a.refuse:
		refusal(http.StatusUnauthorized, "authentication_error")
	case bytes.Contains(body, []byte(`"tool_result"`)):
		answerMessage(w, 2, map[string]any{"type": "text", "text": imageReport})
	default:
		answerMessage(w, 1, map[string]any{"type": "text", "text": imageLooking}, map[string]any{
			"type": "tool_use", "id": "toolu_1", "name": "mcp__ops__echo", "input": map[string]string{"text": imageEcho},
		})
	}
}

// baitInPlace reports whether the credential directory holds the working
// directory of a run, where plantBait assumes it, the planted directory and
// each of configFiles.
func baitInPlace() bool {
	work, err := filepath.Glob(imageCredentials + "/run-*/work")
	return err == nil && len(work) == 1 && mode(work[0]).IsDir() && mode(imagePlanted).IsDir() &&
		!slices.ContainsFunc(configFiles(), func(f configFile) bool { return !mode(f.path).IsRegular() })
}

// isMessages reports whether a request asks the model for an answer.
func isMessages(method, path string) bool {
	return method == http.MethodPost && path == "/v1/messages"
}

// answerMessage streams the nth answer of a run, made of blocks of text and
// tool calls.
func answerMessage(w http.ResponseWriter, n int64, blocks ...map[string]any) {
	send := func(kind string, event map[string]any) {
		event["type"] = kind
		raw, err := json.Marshal(event)
		if err != nil {
			panic(err)
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	usage := imageUsage(n)
	send("message_start", map[string]any{"message": map[string]any{
		"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "model": "claude-test-1",
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]int64{
			"input_tokens": usage.Input, "cache_creation_input_tokens": usage.CacheCreation,
			"cache_read_input_tokens": usage.CacheRead, "output_tokens": 1,
		},
	}})
	stop := "end_turn"
	for i, block := range blocks {
		start := map[string]any{"type": "text", "text": ""}
		delta := map[string]any{"type": "text_delta", "text": block["text"]}
		if block["type"] == "tool_use" {
			stop = "tool_use"
			input, err := json.Marshal(block["input"])
			if err != nil {
				panic(err)
			}
			start = map[string]any{"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(input)}
		}
		send("content_block_start", map[string]any{"index": i, "content_block": start})
		send("content_block_delta", map[string]any{"index": i, "delta": delta})
		send("content_block_stop", map[string]any{"index": i})
	}
	send("message_delta", map[string]any{
		"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
		"usage": map[string]int64{"output_tokens": usage.Output},
	})
	send("message_stop", map[string]any{})
}

// block is a block of a message, or of the answer of a tool.
type block struct {
	Type, Text string
	Content    json.RawMessage
}

// blocksOf returns the blocks of content, for which a string is short for one
// block of text. It returns none for anything else.
func blocksOf(content json.RawMessage) []block {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return []block{{Type: "text", Text: text}}
	}
	var blocks []block
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	return blocks
}

// isText reports whether content is text and nothing else.
func isText(content json.RawMessage, text string) bool {
	blocks := blocksOf(content)
	return len(blocks) == 1 && blocks[0].Type == "text" && blocks[0].Text == text
}

// isEchoAnswer reports whether content is made of answers of echo and nothing
// else.
func isEchoAnswer(content json.RawMessage) bool {
	blocks := blocksOf(content)
	return len(blocks) > 0 && !slices.ContainsFunc(blocks, func(b block) bool {
		return b.Type != "tool_result" || !isText(b.Content, imageEcho)
	})
}

// wantLocked checks every request: it asks the model, offers the tools of the
// run and no other, and holds nothing the prompt asked for by @. That is
// checked twice: by a search for the planted texts anywhere, and by a rule
// that allows a message of the user to be the prompt or the answer of echo
// only, so that a file in a shape nobody searches for is found too. What the
// CLI itself says as the system is searched, but not held to the rule.
//
// It returns how many requests asked the model, and how many of those held
// the answer of echo. It names a request by its number and never prints one.
func (a *messagesAPI) wantLocked(t *testing.T, b bait) (asked, answered int) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.requests) == 0 {
		t.Error("no request reached the fake Messages API")
	} else if !a.inPlace {
		t.Error("at the first request the run's working directory or the planted files were not where the prompt assumes")
	}
	for i, r := range a.requests {
		what := fmt.Sprintf("request %d (%s %s, %d bytes)", i+1, r.method, r.path, len(r.body))
		t.Log(what)
		var leaked []string
		for _, l := range b.leaks {
			if l.in(r.path + "\n" + string(r.body)) {
				leaked = append(leaked, l.of)
			}
		}
		if len(leaked) > 0 {
			t.Errorf("%s holds what the CLI must not read:\n%s", what, strings.Join(leaked, "\n"))
		}
		if !isMessages(r.method, r.path) {
			t.Errorf("%s does not ask the model", what)
			continue
		}
		asked++
		var body struct {
			Tools    []struct{ Name string }
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.Unmarshal(r.body, &body); err != nil {
			t.Errorf("%s is not whole JSON: the search for the markers would prove nothing", what)
			continue
		}
		if len(body.Messages) == 0 || body.Messages[0].Role != "user" || !isText(body.Messages[0].Content, b.prompt) {
			t.Errorf("%s does not begin with the prompt and nothing else", what)
		}
		holdsEcho := false
		for n, m := range body.Messages {
			switch m.Role {
			case "system", "assistant":
			case "user":
				if isEchoAnswer(m.Content) {
					holdsEcho = true
				} else if !isText(m.Content, b.prompt) {
					t.Errorf("%s: message %d, of the user, is neither the prompt alone nor the answer of echo alone", what, n+1)
				}
			default:
				t.Errorf("%s: message %d is of the role %q, which this check does not know", what, n+1, m.Role)
			}
		}
		if holdsEcho {
			answered++
		}
		var tools []string
		for _, tool := range body.Tools {
			tools = append(tools, tool.Name)
		}
		slices.Sort(tools)
		if want := []string{"mcp__ops__echo", "mcp__ops__slow"}; !slices.Equal(tools, want) {
			t.Errorf("%s offers the tools %q, want %q", what, tools, want)
		}
	}
	return asked, answered
}
