package companymcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/projects"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

func TestNew(t *testing.T) {
	good := Options{
		Server: &fakeServer{}, Repositories: &fakeRepositories{}, Tools: []string{"b", "a"}, RepoArg: "repo",
		Clock: clockAhead{}, Logger: slog.New(slog.DiscardHandler),
	}
	p, err := New(good)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	p.ToolNames()[0] = "changed"
	good.Tools[1] = "changed"
	if got := p.ToolNames(); !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("ToolNames() = %v, want the names in order", got)
	}
	tests := []struct {
		name   string
		change func(*Options)
		ok     bool
	}{
		{"no server", func(o *Options) { o.Server = nil }, false},
		{"no repositories", func(o *Options) { o.Repositories = nil }, false},
		{"no clock", func(o *Options) { o.Clock = nil }, false},
		{"no logger", func(o *Options) { o.Logger = nil }, false},
		{"tools and no argument", func(o *Options) { o.RepoArg = "" }, false},
		{"no tools and no argument", func(o *Options) { o.Tools, o.RepoArg = nil, "" }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := good
			tt.change(&o)
			if p, err := New(o); (err == nil) != tt.ok || (p != nil) != tt.ok {
				t.Errorf("New() = %v, %v", p, err)
			}
		})
	}
}

// TestCallAnswers covers what a call gives for each answer of the company MCP
// (ADR 0023 decision 7).
func TestCallAnswers(t *testing.T) {
	secret := madeUpToken()
	tests := []struct {
		name   string
		answer Answer
		text   string
		json   string
	}{
		{"text", textAnswer("package shop"), "package shop", ""},
		{"several texts", textAnswer("one", "two"), "one\ntwo", ""},
		{"secret in text", textAnswer("key " + secret), "key [REDACTED:github_token]", ""},
		{"secret across two texts", textAnswer("-----BEGIN "+"PRIVATE KEY-----\nMIIB", "q7Zp\n-----END "+"PRIVATE KEY-----"), "[REDACTED:private_key]", ""},
		{"JSON in text", textAnswer(`{ "n": 1e2, "a": "ghp` + secret[3:] + `" }`), "", `{"n":1e2,"a":"[REDACTED:github_token]"}`},
		{"structured", Answer{Structured: json.RawMessage(`{"password": "x y"}`)}, "", `{"password":"[REDACTED:secret]"}`},
		{"image", Answer{Items: []Item{{Kind: ItemImage}}}, textImage, ""},
		{"link", Answer{Items: []Item{{Kind: ItemLink}}}, textLink, ""},
		{"nothing", Answer{}, textNothing, ""},
		{"longest text in one part", textAnswer(prose(pageChars)), prose(pageChars), ""},
	}
	e := started(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e.server.call = answers(tt.answer)
			got, err := e.ask(t, "")
			if err != nil || got.Text != tt.text || string(got.JSON) != tt.json {
				t.Errorf("Call() = %q, %s, %v, want %q, %s", got.Text, got.JSON, err, tt.text, tt.json)
			}
		})
	}
}

// TestCallErrors covers the errors of a call (ADR 0023 decisions 7 and 8).
func TestCallErrors(t *testing.T) {
	marked := func(a Answer) Answer { a.IsError = true; return a }
	secret := madeUpToken()
	tests := []struct {
		name string
		call func(context.Context, string, json.RawMessage) (Answer, error)
		text string
	}{
		{"isError", answers(marked(textAnswer("no file", "key "+secret))), "no file\nkey [REDACTED:github_token]"},
		{"isError as JSON", answers(marked(textAnswer(`{"password": "a b"}`))), `{"password":"[REDACTED:secret]"}`},
		{"isError with nothing", answers(marked(Answer{})), textNothing},
		{"isError is not paged", answers(marked(textAnswer(prose(pageChars + 500)))), prose(pageChars + 500)},
		{"needs input", answers(Answer{NeedsInput: true, Items: []Item{{Kind: ItemText, Text: "who?"}}}), textNeedsInput},
		{"server error", fails(&ServerError{Message: "no file near " + secret}), textRefused + ": no file near [REDACTED:github_token]"},
		{"server error without a message", fails(&ServerError{Message: " "}), textRefused},
		{"long server error", fails(&ServerError{Message: prose(5000)}), textRefused + ": " + prose(1000)},
		{
			"server error cut at a marker", fails(&ServerError{Message: prose(990) + " " + secret}),
			textRefused + ": " + prose(990) + " ",
		},
		{"rate limit", fails(&RateLimitError{}), textRateLimit},
		{"too large", fails(&TooLargeError{}), textAnswerLarge},
	}
	e := started(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e.server.call = tt.call
			got, err := e.ask(t, "")
			wantUserError(t, got, err, tt.text)
		})
	}

	for _, want := range []error{
		&TokenError{}, &UnreachableError{}, &StatusError{Code: 500}, &AnswerError{}, &LeakError{},
		context.Canceled, context.DeadlineExceeded,
	} {
		e.server.call = fails(want)
		if got, err := e.ask(t, ""); err != want || got.Text != "" || got.JSON != nil { //nolint:errorlint // as it came
			t.Errorf("Call() = %v, %v, want %v as it came", got, err, want)
		}
	}
	if s := e.log.take(t); len(s) != 1 {
		t.Errorf("the calls logged: %q, want the line of the first list alone", s)
	}
}

// TestCallUnknownKind checks that an item of no kind is a fault and never an
// empty or half answer.
func TestCallUnknownKind(t *testing.T) {
	e := started(t)
	for _, kind := range []ItemKind{0, ItemLink + 1} {
		for _, isError := range []bool{false, true} {
			e.server.call = answers(Answer{IsError: isError, Items: []Item{{Kind: ItemText, Text: "one"}, {Kind: kind, Text: "two"}}})
			got, err := e.ask(t, "")
			var ae *AnswerError
			if !errors.As(err, &ae) || got.Text != "" {
				t.Errorf("Call() with kind %d = %q, %v, want an *AnswerError", kind, got.Text, err)
			}
		}
	}
}

// TestCallFilterFails checks that a filter that fails gives its error, wrapped,
// and no output (ADR 0012 §12).
func TestCallFilterFails(t *testing.T) {
	e := started(t)
	long := strings.Repeat("a", secretfilter.MaxInput+1)
	for name, call := range map[string]func(context.Context, string, json.RawMessage) (Answer, error){
		"text":         answers(textAnswer(long)),
		"isError":      answers(Answer{IsError: true, Items: []Item{{Kind: ItemText, Text: long}}}),
		"structured":   answers(Answer{Structured: json.RawMessage(`{"a":`)}),
		"server error": fails(&ServerError{Message: long}),
	} {
		t.Run(name, func(t *testing.T) {
			e.server.call = call
			got, err := e.ask(t, "")
			var ue *UserError
			if !errors.Is(err, secretfilter.ErrInput) || errors.As(err, &ue) || len(err.Error()) > 200 {
				t.Errorf("Call() error = %.200v, want one that wraps ErrInput", err)
			}
			if got.Text != "" || got.JSON != nil {
				t.Error("output came with the error")
			}
		})
	}
}

// TestCallPages reads a long answer in parts: the company MCP is called once
// for each and never sees result_offset (ADR 0023 decision 7).
func TestCallPages(t *testing.T) {
	secret := madeUpToken()
	// The secret lies across the end of the first part.
	text := prose(pageChars-20) + " " + secret + "\n" + prose(40_000) + secret
	masked := strings.ReplaceAll(text, secret, "[REDACTED:github_token]")
	doc := `{"rows": ["` + strings.Repeat("one zebra, ", 7000) + `", {"password": "x y"}]}`
	for _, tt := range []struct {
		name, answer, whole string
	}{
		{"text", text, masked},
		{"JSON", doc, strings.NewReplacer(`: `, `:`, `", {`, `",{`, `"x y"`, `"[REDACTED:secret]"`).Replace(doc)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := started(t)
			e.server.call = answers(textAnswer(tt.answer))
			var joined strings.Builder
			count, members := 0, ""
			for offset := 0; ; {
				got, err := e.ask(t, members)
				if err != nil || got.JSON != nil {
					t.Fatalf("Call() at %d = %s, %v, want text", offset, got.JSON, err)
				}
				count++
				part, number, more := strings.Cut(got.Text, "\n[The result goes on. Call again with the same arguments and result_offset ")
				joined.WriteString(part)
				if !more {
					break
				}
				offset += utf8.RuneCountInString(part)
				if want := asJSON(t, offset) + ".]"; number != want {
					t.Fatalf("the last line ends %q, want %q", number, want)
				}
				members = `,"result_offset":` + asJSON(t, offset)
			}
			if joined.String() != tt.whole {
				t.Error("the parts do not join to the filtered whole")
			}
			sent := e.server.calls()
			if count != 3 || len(sent) != count {
				t.Errorf("%d parts and %d calls, want 3 of each", count, len(sent))
			}
			for _, c := range sent {
				if c != (sentCall{name: "read_file", args: `{"repo":"acme/shop"}`}) {
					t.Errorf("sent %v", c)
				}
			}
		})
	}
}

// TestCallOffset covers result_offset on a short answer.
func TestCallOffset(t *testing.T) {
	e := started(t)
	e.server.call = answers(textAnswer(`{"a":1}`))
	if got, err := e.ask(t, `,"result_offset":0`); err != nil || string(got.JSON) != `{"a":1}` {
		t.Errorf("Call() at 0 = %v, %v, want the JSON", got, err)
	}
	if got, err := e.ask(t, `,"result_offset":4`); err != nil || got.Text != `:1}` || got.JSON != nil {
		t.Errorf("Call() at 4 = %v, %v, want the rest as text", got, err)
	}
	for _, offset := range []string{"7", "8"} {
		got, err := e.ask(t, `,"result_offset":`+offset)
		wantUserError(t, got, err, textPastEnd)
	}
}

// TestCallRefuses covers the checks before a call leaves, in their order (ADR
// 0023 decision 6).
func TestCallRefuses(t *testing.T) {
	e := started(t, "read_file", "not_listed")
	reads := e.repos.readCount()
	tests := []struct {
		name    string
		project int64
		tool    string
		args    string
		text    string
		reads   int
	}{
		{"no fit definition", shopID, "not_listed", `{"repo":"acme/shop"}`, textNotOffered, 0},
		{"tool that env does not name", shopID, "delete_file", `{"repo":"acme/shop"}`, textNotOffered, 0},
		{"offered name", shopID, ToolPrefix + "read_file", `{"repo":"acme/shop"}`, textNotOffered, 0},
		{"no fit definition comes first", 0, "not_listed", ``, textNotOffered, 0},
		{"project 0", 0, "read_file", `{"repo":"acme/shop"}`, textNoProject, 0},
		{"Unassigned", projects.UnassignedID, "read_file", `{"repo":"acme/shop"}`, textNoProject, 0},
		{"project without a repository", emptyID, "read_file", `{"repo":"acme/shop"}`, textNoProject, 1},
		{"repository of another project", shopID, "read_file", `{"repo":"acme/blog"}`, textRepository, 1},
		{"no arguments", shopID, "read_file", ``, textObject, 1},
		{"bad offset", shopID, "read_file", `{"repo":"acme/shop","result_offset":-1}`, textOffset, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := e.proxy.Call(t.Context(), tt.project, tt.tool, json.RawMessage(tt.args))
			wantUserError(t, got, err, tt.text)
			now := e.repos.readCount()
			if now-reads != tt.reads {
				t.Errorf("the store was read %d times, want %d", now-reads, tt.reads)
			}
			reads = now
		})
	}
	if sent := e.server.calls(); len(sent) != 0 {
		t.Errorf("refused calls were sent: %v", sent)
	}
}

// TestCallReadsRepositoriesNow checks that a call goes by the repositories of
// the moment and not by those that were listed.
func TestCallReadsRepositoriesNow(t *testing.T) {
	e := started(t)
	if len(e.definitions(t, shopID)) != 1 {
		t.Fatal("read_file is not offered")
	}
	e.repos.set(shopID, "acme/shop-api")
	got, err := e.ask(t, "")
	wantUserError(t, got, err, textRepository)
	e.repos.set(shopID)
	got, err = e.ask(t, "")
	wantUserError(t, got, err, textNoProject)
	if sent := e.server.calls(); len(sent) != 0 {
		t.Errorf("refused calls were sent: %v", sent)
	}
	e.repos.set(shopID, "acme/shop")
	if got, err := e.ask(t, ""); err != nil || got.Text != "ok" {
		t.Errorf("Call() = %v, %v, want the answer", got, err)
	}
}

// TestStoreError checks that a store that fails is an error of ours, as it
// came, and that nothing is sent.
func TestStoreError(t *testing.T) {
	e := started(t)
	e.repos.err = errors.New("disk")
	var ue *UserError
	if got, err := e.ask(t, ""); !errors.Is(err, e.repos.err) || errors.As(err, &ue) || got.Text != "" {
		t.Errorf("Call() = %v, %v, want the error of the store", got, err)
	}
	if defs, err := e.proxy.Definitions(t.Context(), shopID); !errors.Is(err, e.repos.err) || defs != nil {
		t.Errorf("Definitions() = %v, %v, want the error of the store", defs, err)
	}
	if sent := e.server.calls(); len(sent) != 0 {
		t.Errorf("sent %v", sent)
	}
}

// TestDefinitionsByProject checks that each project sees its own repositories
// and that a map is the caller's.
func TestDefinitionsByProject(t *testing.T) {
	e := started(t, "read_file", "not_listed")
	for project, want := range map[int64]string{
		shopID: `["acme/shop","acme/shop-api"]`,
		blogID: `["acme/blog"]`,
	} {
		defs := e.definitions(t, project)
		if names := slices.Collect(maps.Keys(defs)); !slices.Equal(names, []string{"read_file"}) {
			t.Fatalf("Definitions(%d) has %v, want read_file", project, names)
		}
		def := defs["read_file"]
		if def.Title != "Read a file" || !strings.HasPrefix(def.Description, "Reads one file.\n\n") {
			t.Errorf("Definitions(%d) = %q, %q", project, def.Title, def.Description)
		}
		var schema struct {
			Properties map[string]struct{ Enum json.RawMessage }
		}
		if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		if got := string(schema.Properties["repo"].Enum); got != want {
			t.Errorf("Definitions(%d) enum = %s, want %s", project, got, want)
		}
		clear(def.InputSchema)
		delete(defs, "read_file")
		if again := e.definitions(t, project); !json.Valid(again["read_file"].InputSchema) {
			t.Errorf("Definitions(%d) changed with the caller's map", project)
		}
	}
	for _, project := range []int64{0, projects.UnassignedID, emptyID, 999} {
		if defs := e.definitions(t, project); len(defs) != 0 {
			t.Errorf("Definitions(%d) = %v, want none", project, defs)
		}
	}
}
