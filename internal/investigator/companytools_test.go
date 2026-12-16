package investigator_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// The projects of the company MCP tests. The run of newEnv is one of shopID.
const (
	shopID = 7
	blogID = 8
)

// companyPassword is a secret only for the name it stands under.
const companyPassword = "correct-zebra-9" //nolint:gosec // G101: made up

// companyRead is a call of company_read_file that passes the check for shopID.
const companyRead = `{"repo":"acme/shop","path":"main.go"}`

// fakeCompany is the company MCP and the store of the projects' repositories.
// Its server lists read_file and search_docs, and answers the same to every
// call. Only the test's goroutine reaches what is kept here.
type fakeCompany struct {
	answer companymcp.Answer
	err    error
	repos  map[int64][]string
	// reposErr fails every read of the store.
	reposErr error

	reads      int // of the store
	name, args string
	budget     time.Duration // what was left of it when the call arrived
}

func (f *fakeCompany) ListTools(context.Context) ([]companymcp.ServerTool, error) {
	schema := json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string"},"path":{"type":"string"}}}`)
	return []companymcp.ServerTool{
		{Name: "read_file", Title: "Read a file", Description: "Reads one file.", InputSchema: schema, ReadOnly: true},
		{Name: "search_docs", Title: "Search", Description: "Searches the wiki.", InputSchema: schema, ReadOnly: true},
		{Name: "not_wanted", Title: "Other", Description: "Is not allowed.", InputSchema: schema, ReadOnly: true},
	}, nil
}

func (f *fakeCompany) CallTool(ctx context.Context, name string, args json.RawMessage) (companymcp.Answer, error) {
	f.name, f.args = name, string(args)
	if deadline, ok := ctx.Deadline(); ok {
		f.budget = time.Until(deadline)
	}
	return f.answer, f.err
}

func (f *fakeCompany) Repositories(_ context.Context, projectID int64) ([]string, error) {
	f.reads++
	return f.repos[projectID], f.reposErr
}

// companyText is an answer of one text.
func companyText(s string) companymcp.Answer {
	return companymcp.Answer{Items: []companymcp.Item{{Kind: companymcp.ItemText, Text: s}}}
}

// companyTools returns the tools read_file, search_docs and gone, which the
// company MCP does not have, over a proxy that has asked f for its list.
func companyTools(t *testing.T, f *fakeCompany) []investigator.Tool {
	t.Helper()

	if f.repos == nil {
		f.repos = map[int64][]string{shopID: {"acme/shop", "acme/shop-api"}, blogID: {"acme/blog"}}
	}
	proxy, err := companymcp.New(companymcp.Options{
		Server: f, Repositories: f, Tools: []string{"read_file", "search_docs", "gone"}, RepoArg: "repo",
		Clock: clock.System{}, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("companymcp.New: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- proxy.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run() = %v, want nil", err)
		}
	})
	if defs, err := proxy.Definitions(t.Context(), shopID); err != nil || len(defs) != 2 {
		t.Fatalf("the proxy offers %d tools, error %v; want 2", len(defs), err)
	}
	return investigator.CompanyTools(proxy)
}

// companyEnv is newEnv with the company tools over f.
func companyEnv(t *testing.T, f *fakeCompany) *env {
	t.Helper()
	return newEnv(t, investigator.Options{}, companyTools(t, f)...)
}

// tool calls the tool name with args in the env's run.
func (e *env) tool(name, args string) investigator.Answer {
	return e.tools.Call(e.ctx, e.run, name, json.RawMessage(args))
}

// TestCompanyToolsDeclarations checks the names, the budget and the one source
// of the tools, and that they describe nothing themselves (ADR 0023 decisions
// 3, 5 and 8).
func TestCompanyToolsDeclarations(t *testing.T) {
	t.Parallel()

	if tools := investigator.CompanyTools(nil); tools != nil {
		t.Errorf("CompanyTools(nil) = %d tools, want nil", len(tools))
	}

	want := []string{"company_read_file", "company_search_docs", "company_gone"}
	tools := companyTools(t, &fakeCompany{})
	if len(tools) != len(want) {
		t.Fatalf("%d tools, want %d", len(tools), len(want))
	}
	for i, tool := range tools {
		if tool.Name != want[i] {
			t.Errorf("tool %d = %q, want %q", i, tool.Name, want[i])
		}
		if tool.Timeout != 30*time.Second {
			t.Errorf("%s: timeout %v, want 30s", tool.Name, tool.Timeout)
		}
		if tool.Source == nil || tool.Source != tools[0].Source {
			t.Errorf("%s: the source is nil or not that of the first tool", tool.Name)
		}
		if tool.Title != "" || tool.Description != "" || tool.InputSchema != nil || tool.Identifiers != nil {
			t.Errorf("%s = %+v, want no title, description, schema or identifier field", tool.Name, tool)
		}
	}
}

// TestCompanyToolsListing checks what each project is offered, beside the
// document tools: the fit tools under their prefixed names, with the project's
// repositories, and none for "Unassigned" (ADR 0023 decisions 3 and 5).
func TestCompanyToolsListing(t *testing.T) {
	t.Parallel()

	f := &fakeCompany{answer: companyText("from the company")}
	tools := append(investigator.DocumentTools(docstools.NewFiltered(&library{name: "runbook.md"})), companyTools(t, f)...)
	e := newEnv(t, investigator.Options{}, tools...)

	own := []string{"search_docs", "get_doc"}
	all := append(slices.Clone(own), "company_read_file", "company_search_docs")
	for _, tt := range []struct {
		name    string
		project int64
		want    []string
		repos   []any
		reads   int
	}{
		{"shop", shopID, all, []any{"acme/shop", "acme/shop-api"}, 1},
		{"blog", blogID, all, []any{"acme/blog"}, 1},
		{"unknown project", 99, own, nil, 1},
		{"unassigned", projects.UnassignedID, own, nil, 0},
		{"no project", 0, own, nil, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := e.runs.Open(t.Context(), investigator.RunInfo{ID: testRunID, ProjectID: tt.project}, nil)
			defer run.Close()
			f.reads = 0
			infos := e.tools.Tools(t.Context(), run)
			if got := names(infos); !slices.Equal(got, tt.want) {
				t.Fatalf("offered %q, want %q", got, tt.want)
			}
			if f.reads != tt.reads {
				t.Errorf("the repositories were read %d times, want %d", f.reads, tt.reads)
			}
			titles := map[string][2]string{
				"company_read_file":   {"Read a file", "Reads one file."},
				"company_search_docs": {"Search", "Searches the wiki."},
			}
			for _, info := range infos[len(own):] {
				want := titles[info.Name]
				if info.Title != want[0] || !strings.HasPrefix(info.Description, want[1]) {
					t.Errorf("%s = %q, %q; want %q", info.Name, info.Title, info.Description, want)
				}
				var schema docSchema
				if err := json.Unmarshal(info.InputSchema, &schema); err != nil {
					t.Fatal(err)
				}
				if enum, _ := schema.Properties["repo"]["enum"].([]any); !slices.Equal(enum, tt.repos) {
					t.Errorf("%s: repositories %q, want %q", info.Name, enum, tt.repos)
				}
				if schema.Properties["result_offset"] == nil {
					t.Errorf("%s: the schema has no result_offset: %s", info.Name, info.InputSchema)
				}
			}
		})
	}

	if a := e.tool("company_search_docs", companyRead); a.Text != "from the company" || f.name != "search_docs" {
		t.Errorf("company_search_docs = %q, the company MCP was asked for %q; want its search_docs", a.Text, f.name)
	}
	f.name = ""
	if a := e.tool("search_docs", `{"query":"worker"}`); a.IsError() || f.name != "" {
		t.Errorf("search_docs = %q, the company MCP was asked for %q; want our own tool", a.Outcome, f.name)
	}
}

// TestCompanyToolsListingFails checks that a store that fails costs the run
// its company tools only, with the type of the cause in the log and nothing it
// said (ADR 0023 decision 5).
func TestCompanyToolsListingFails(t *testing.T) {
	t.Parallel()

	f := &fakeCompany{}
	e := newEnv(t, investigator.Options{}, append(companyTools(t, f), declared("lookup"))...)
	f.reposErr = causeError{}
	if got := names(e.tools.Tools(e.ctx, e.run)); !slices.Equal(got, []string{"lookup"}) {
		t.Errorf("offered %q, want lookup only", got)
	}
	log := e.log.String()
	if strings.Count(log, "\n") != 1 || !strings.Contains(log, `"cause":"investigator_test.causeError"`) {
		t.Errorf("log = %s, want one line with the type of the cause", log)
	}
	if strings.Contains(log, causeError{}.Error()) {
		t.Errorf("the log holds the text of the error: %s", log)
	}
}

// TestCompanyToolsAnswers checks what reaches the company MCP, that its text
// is filtered as text and its JSON as JSON, and what the step holds (ADR 0021
// decision 3, ADR 0023 decisions 6 to 8).
func TestCompanyToolsAnswers(t *testing.T) {
	t.Parallel()

	const masked = "[REDACTED:secret]"
	for _, tt := range []struct {
		name   string
		answer companymcp.Answer
		want   string
	}{
		{"text", companyText("max_tokens: 4096\npassword=" + companyPassword), "max_tokens: " + masked + "\npassword=" + masked},
		// As text, the number would be masked too.
		{"text that is JSON", companyText(`{"max_tokens": 4096, "password": "` + companyPassword + `"}`),
			`{"max_tokens":4096,"password":"` + masked + `"}`},
		{"structured content", companymcp.Answer{Structured: json.RawMessage(`{"max_tokens":4096}`)}, `{"max_tokens":4096}`},
		{"nothing", companymcp.Answer{}, "[The company MCP gave an empty answer.]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeCompany{answer: tt.answer}
			e := companyEnv(t, f)
			got := e.tool("company_read_file", `{"repo":"acme/shop","path":"password=`+companyPassword+`","result_offset":0}`)
			want := investigator.Answer{Text: tt.want, Outcome: investigator.OutcomeOK}
			equalAnswer(t, got, want)
			if sent := `{"path":"password=` + companyPassword + `","repo":"acme/shop"}`; f.name != "read_file" || f.args != sent {
				t.Errorf("the company MCP got %q %s, want read_file %s", f.name, f.args, sent)
			}
			// More than the set's 10 seconds, so the tool has its own.
			if f.budget <= 20*time.Second || f.budget > 30*time.Second {
				t.Errorf("the call had %v left, want a little under 30s", f.budget)
			}
			args := `{"repo":"acme/shop","path":"password=` + masked + `","result_offset":0}`
			if len(e.steps) != 1 {
				t.Fatalf("%d steps, want 1", len(e.steps))
			}
			if s := e.steps[0]; s.Tool != "company_read_file" || s.Arguments != args || s.Answer != want {
				t.Errorf("step = %q %s %q, want company_read_file %s %q", s.Tool, s.Arguments, s.Answer, args, want)
			}
		})
	}
}

// TestCompanyToolsErrors checks the outcome of each kind of error: what Claude
// can act on is refused with its text, a failed filter drops the result, and a
// fault is internal with its type in the log and nothing else of it (ADR 0021
// decisions 3 and 5, ADR 0023 decision 8).
func TestCompanyToolsErrors(t *testing.T) {
	t.Parallel()

	refused := func(text string) investigator.Answer {
		return investigator.Answer{Text: text, Outcome: investigator.OutcomeRefused}
	}
	dropped := investigator.Answer{Text: textDropped, Outcome: investigator.OutcomeDropped}
	failed := investigator.Answer{Text: textInternal, Outcome: investigator.OutcomeFailed}
	isError := companyText("no such file, password=" + companyPassword)
	isError.IsError = true
	for _, tt := range []struct {
		name       string
		company    fakeCompany
		reposErr   error
		tool, args string
		want       investigator.Answer
		cause      string
		sent       bool
	}{
		{name: "repository of another project", args: `{"repo":"acme/blog"}`,
			want: refused("The repository argument must be exactly one of the repositories in the tool's input schema")},
		{name: "no arguments",
			want: refused("The arguments must be one JSON object in valid UTF-8, with no member given twice")},
		{name: "tool that is not fit", tool: "company_gone", args: companyRead,
			want: refused("The company MCP does not offer this tool now")},
		{name: "answer marked as an error", company: fakeCompany{answer: isError}, args: companyRead, sent: true,
			want: refused("no such file, password=[REDACTED:secret]")},
		{name: "call refused", company: fakeCompany{err: &companymcp.ServerError{Message: "bad path, password=" + companyPassword}},
			args: companyRead, sent: true, want: refused("The company MCP refused the call: bad path, password=[REDACTED:secret]")},
		{name: "answer that cannot be checked", company: fakeCompany{answer: companymcp.Answer{Structured: json.RawMessage(`{"a":`)}},
			args: companyRead, sent: true, want: dropped},
		{name: "filter failed beside a text for Claude",
			company: fakeCompany{err: errors.Join(&companymcp.UserError{Text: "a text"}, secretfilter.ErrInternal)},
			args:    companyRead, sent: true, want: dropped},
		{name: "token refused", company: fakeCompany{err: &companymcp.TokenError{}}, args: companyRead, sent: true,
			want: failed, cause: "*companymcp.TokenError"},
		{name: "unexpected status", company: fakeCompany{err: &companymcp.StatusError{Code: 503}}, args: companyRead, sent: true,
			want: failed, cause: "*companymcp.StatusError"},
		{name: "store failed", reposErr: causeError{}, args: companyRead,
			want: failed, cause: "investigator_test.causeError"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := companyEnv(t, &tt.company)
			tt.company.reposErr = tt.reposErr
			tool := tt.tool
			if tool == "" {
				tool = "company_read_file"
			}
			equalAnswer(t, e.tool(tool, tt.args), tt.want)
			if sent := tt.company.name != ""; sent != tt.sent {
				t.Errorf("the call was sent: %t, want %t", sent, tt.sent)
			}
			var line map[string]any
			if err := json.Unmarshal(e.log.Bytes(), &line); err != nil {
				t.Fatalf("the log is not one line: %s", e.log.String())
			}
			if cause, _ := line["cause"].(string); cause != tt.cause || line["tool"] != tool {
				t.Errorf("logged %v with the cause %q, want %s with %q", line["tool"], cause, tool, tt.cause)
			}
			for _, s := range []string{"acme", "main.go", companyPassword, "company mcp:", causeError{}.Error()} {
				if strings.Contains(e.log.String(), s) {
					t.Errorf("the log holds %q: %s", s, e.log.String())
				}
			}
		})
	}
}

// TestCompanyToolsChecksProject checks that a call is judged by the project of
// its own run, also where the tool was not offered (ADR 0023 decision 6).
func TestCompanyToolsChecksProject(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		project int64
		repo    string
		want    investigator.Outcome
	}{
		{"its repository", blogID, "acme/blog", investigator.OutcomeOK},
		{"another project's", blogID, "acme/shop", investigator.OutcomeRefused},
		{"unassigned", projects.UnassignedID, "acme/shop", investigator.OutcomeRefused},
		{"no project", 0, "acme/shop", investigator.OutcomeRefused},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeCompany{answer: companyText("ok")}
			e := companyEnv(t, f)
			run := e.runs.Open(t.Context(), investigator.RunInfo{ID: testRunID, ProjectID: tt.project}, nil)
			a := e.tools.Call(t.Context(), run, "company_read_file", json.RawMessage(`{"repo":"`+tt.repo+`"}`))
			if a.Outcome != tt.want {
				t.Errorf("answer = %q %q, want %q", a.Outcome, a.Text, tt.want)
			}
			if sent := f.name != ""; sent != (tt.want == investigator.OutcomeOK) {
				t.Errorf("the call was sent: %t", sent)
			}
		})
	}
}

// goesOnLine is the last line of a part that another follows.
var goesOnLine = regexp.MustCompile(`\n\[The result goes on\. Call again with the same arguments and result_offset (\d+)\.\]$`)

// TestCompanyToolsPaging reads a long JSON answer to its end. Its numbers
// under max_tokens stay in the whole answer, which is filtered as JSON, and
// are masked in a part, which is text. So each part grows in Toolset.Call, and
// must still keep its last line (ADR 0023 decision 7).
func TestCompanyToolsPaging(t *testing.T) {
	t.Parallel()

	const rows = 400
	var b strings.Builder
	for i := range rows {
		sep := ","
		if i == 0 {
			sep = "["
		}
		fmt.Fprintf(&b, `%s{"row":"row %03d","max_tokens":%d,"note":"%s"}`, sep, i, i%10, strings.Repeat("the worker ran; ", 7))
	}
	b.WriteString("]")
	document := b.String()
	if len(document) < 60_000 {
		t.Fatalf("the document has %d characters, want 60,000 or more", len(document))
	}

	e := companyEnv(t, &fakeCompany{answer: companyText(document)})
	var read strings.Builder
	offset := 0
	for part := 1; ; part++ {
		if part > 10 {
			t.Fatal("no end after 10 parts")
		}
		a := e.tool("company_read_file", fmt.Sprintf(`{"repo":"acme/shop","result_offset":%d}`, offset))
		if a.Outcome != investigator.OutcomeOK {
			t.Fatalf("part %d = %q %q", part, a.Outcome, a.Text)
		}
		if strings.Contains(a.Text, "[The result was cut") {
			t.Errorf("part %d was cut by the tool set: %q", part, a.Text[len(a.Text)-200:])
		}
		if !strings.Contains(a.Text, `"max_tokens":[REDACTED:secret]`) {
			t.Errorf("part %d has no masked number, so it did not grow", part)
		}
		line := goesOnLine.FindStringSubmatch(a.Text)
		if line == nil {
			read.WriteString(a.Text)
			if part == 1 {
				t.Error("the answer came in one part")
			}
			break
		}
		read.WriteString(strings.TrimSuffix(a.Text, line[0]))
		next, err := strconv.Atoi(line[1])
		if err != nil || next <= offset {
			t.Fatalf("part %d goes on at %q, after %d", part, line[1], offset)
		}
		offset = next
	}

	// But for the numbers, the parts are the document.
	number := regexp.MustCompile(`"max_tokens":(\[REDACTED:secret\])?\d?`)
	got, want := number.ReplaceAllString(read.String(), ""), number.ReplaceAllString(document, "")
	if got != want {
		t.Errorf("the parts have %d characters without the numbers and do not join to the document's %d", len(got), len(want))
	}
}
