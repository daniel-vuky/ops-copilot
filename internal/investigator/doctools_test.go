package investigator_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// docSecret is an invented password in document 1.
const docSecret = "made-up-Pa55-word-1" // #nosec G101 -- invented for the test

// docText is the one page of document 1.
const docText = "# Restart\nRestart the worker.\npassword = \"" + docSecret + "\"\nThen check the queue.\n"

// library is a docstools.FilteredDocs that holds document 1 and finds it
// twice for every query. It keeps what it was asked.
type library struct {
	name    string // of document 1
	findErr error
	query   string
	from    knowledge.TextCursor
}

func (l *library) Search(_ context.Context, q string) ([]knowledge.Hit, error) {
	l.query = q
	hit := knowledge.Hit{
		DocumentID: 1, Name: l.name, Type: knowledge.TypeMarkdown, Page: 1, Section: "Restart",
		Start: 0, End: len(docText), Snippet: []knowledge.Segment{{Text: "worker", Mark: true}},
	}
	return []knowledge.Hit{hit, hit}, l.findErr
}

func (l *library) Document(_ context.Context, id int64) (knowledge.Document, error) {
	if id != 1 {
		return knowledge.Document{}, knowledge.ErrNotFound
	}
	return knowledge.Document{ID: 1, Name: l.name, Type: knowledge.TypeMarkdown, State: knowledge.StateIndexed}, nil
}

func (l *library) Text(_ context.Context, _ int64, from knowledge.TextCursor, _ int,
) ([]knowledge.TextPart, *knowledge.TextCursor, error) {
	l.from = from
	if from.Page > 1 || from.Offset > len(docText) {
		return nil, nil, knowledge.ErrBadRequest
	}
	return []knowledge.TextPart{{Page: 1, Offset: from.Offset, Text: docText[from.Offset:]}}, nil, nil
}

func (l *library) TextAround(_ context.Context, _ int64, from, to knowledge.TextCursor, _ int,
) (knowledge.TextWindow, error) {
	return knowledge.TextWindow{Text: docText, Start: from.Offset, End: to.Offset}, nil
}

// docEnv is a tool set of the document tools over l, with one open run.
func docEnv(t *testing.T, l *library) func(tool, args string) investigator.Answer {
	t.Helper()

	tools, err := investigator.NewToolset(investigator.Options{Logger: slog.New(slog.DiscardHandler)},
		investigator.DocumentTools(docstools.NewFiltered(l))...)
	if err != nil {
		t.Fatalf("NewToolset: %v", err)
	}
	run := investigator.NewRuns().Open(t.Context(), investigator.RunInfo{ID: testRunID}, nil)
	t.Cleanup(run.Close)
	return func(tool, args string) investigator.Answer {
		return tools.Call(t.Context(), run, tool, json.RawMessage(args))
	}
}

// docSchema is the part of a tool's input schema the tests read.
type docSchema struct {
	Type                 string                    `json:"type"`
	Properties           map[string]map[string]any `json:"properties"`
	Required             []string                  `json:"required"`
	AdditionalProperties *bool                     `json:"additionalProperties"`
}

// TestDocumentToolsSchemas checks that what each schema tells Claude to send
// is what the tool decodes (ADR 0021 decision 1): every property is taken,
// and an unknown member, a missing one and a wrong type are refused.
func TestDocumentToolsSchemas(t *testing.T) {
	t.Parallel()

	tools := investigator.DocumentTools(docstools.NewFiltered(&library{name: "runbook.md"}))
	want := []struct {
		name       string
		properties []string
		required   string
		sample     map[string]string // a good value of each property
	}{
		{"search_docs", []string{"limit", "query"}, "query", map[string]string{"query": `"worker"`, "limit": `2`}},
		{"get_doc", []string{"doc", "offset", "page"}, "doc", map[string]string{"doc": `1`, "page": `1`, "offset": `0`}},
	}
	if len(tools) != len(want) {
		t.Fatalf("%d tools, want %d", len(tools), len(want))
	}
	for i, w := range want {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()

			tool := tools[i]
			if tool.Name != w.name || tool.Title == "" || !strings.Contains(tool.Description, "masked") {
				t.Errorf("tool = %q, %q, %q; want %q with a title and a description that says secrets are masked",
					tool.Name, tool.Title, tool.Description, w.name)
			}
			if len(tool.Identifiers) != 0 {
				t.Errorf("identifier fields = %q, want none", tool.Identifiers)
			}
			var schema docSchema
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
				t.Errorf("schema = %s, want an object with no other property", tool.InputSchema)
			}
			if got := slices.Sorted(maps.Keys(schema.Properties)); !slices.Equal(got, w.properties) {
				t.Errorf("properties = %q, want %q", got, w.properties)
			}
			if !slices.Equal(schema.Required, []string{w.required}) {
				t.Errorf("required = %q, want %q only", schema.Required, w.required)
			}

			call := docEnv(t, &library{name: "runbook.md"})
			member := func(name, value string) string { return fmt.Sprintf("%q:%s", name, value) }
			required := member(w.required, w.sample[w.required])
			for _, name := range w.properties {
				args := "{" + required + "}"
				if name != w.required {
					args = "{" + required + "," + member(name, w.sample[name]) + "}"
				}
				if a := call(w.name, args); a.Outcome != investigator.OutcomeOK {
					t.Errorf("%s: outcome %q, %q; want ok", args, a.Outcome, a.Text)
				}
				wrong := `"1"`
				if schema.Properties[name]["type"] == "string" {
					wrong = `1`
				}
				args = strings.Replace(args, member(name, w.sample[name]), member(name, wrong), 1)
				equalAnswer(t, call(w.name, args),
					investigator.Answer{Text: textBadArguments, Outcome: investigator.OutcomeRefused})
			}
			for _, args := range []string{`{}`, `{` + required + `,"unlisted":1}`, `{` + required + `} x`} {
				equalAnswer(t, call(w.name, args),
					investigator.Answer{Text: textBadArguments, Outcome: investigator.OutcomeRefused})
			}
		})
	}
}

// TestDocumentToolsPassInputs checks that each argument reaches the library
// as it was given.
func TestDocumentToolsPassInputs(t *testing.T) {
	t.Parallel()

	l := &library{name: "runbook.md"}
	call := docEnv(t, l)

	var hits struct {
		Hits []json.RawMessage `json:"hits"`
	}
	a := call("search_docs", `{"query":"the worker","limit":1}`)
	if err := json.Unmarshal([]byte(a.Text), &hits); err != nil {
		t.Fatalf("search_docs = %q: %v", a.Text, err)
	}
	if l.query != "the worker" || len(hits.Hits) != 1 {
		t.Errorf("query %q and %d hits, want the query as given and the limit of 1", l.query, len(hits.Hits))
	}
	call("get_doc", `{"doc":1}`)
	if l.from != (knowledge.TextCursor{}) {
		t.Errorf("start = %+v, want the first page", l.from)
	}
	call("get_doc", `{"doc":1,"page":1,"offset":10}`)
	if want := (knowledge.TextCursor{Page: 1, Offset: 10}); l.from != want {
		t.Errorf("start = %+v, want %+v", l.from, want)
	}
}

// TestDocumentToolsAnswers checks that an answer is the JSON document of
// docstools.Filtered, filtered once more by the tool set, so an invented
// secret shows as a marker (ADR 0021 decision 11).
func TestDocumentToolsAnswers(t *testing.T) {
	t.Parallel()

	l := &library{name: "runbook.md"}
	filtered := docstools.NewFiltered(l)
	call := docEnv(t, l)
	search, err := filtered.SearchDocs(t.Context(), docstools.SearchInput{Query: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := filtered.GetDoc(t.Context(), docstools.GetDocInput{Doc: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		tool, args string
		raw        json.RawMessage
	}{
		{"search_docs", `{"query":"worker"}`, search},
		{"get_doc", `{"doc":1}`, doc},
	} {
		want, err := secretfilter.JSON(tt.raw, secretfilter.Options{ToolOutput: true})
		if err != nil {
			t.Fatal(err)
		}
		a := call(tt.tool, tt.args)
		equalAnswer(t, a, investigator.Answer{Text: string(want), Outcome: investigator.OutcomeOK})
		if strings.Contains(a.Text, docSecret) || !strings.Contains(a.Text, "[REDACTED:") {
			t.Errorf("%s = %q, want the password masked", tt.tool, a.Text)
		}
	}
}

// TestDocumentToolsErrors checks the outcome of each kind of error: what
// docstools says to a person is refused with its text, a failed filter drops
// the result, and a fault stays internal (ADR 0021 decision 3).
func TestDocumentToolsErrors(t *testing.T) {
	t.Parallel()

	const fault = "fault-sentinel"
	unfilterable := strings.Repeat("a", secretfilter.MaxInput+1)
	for _, tt := range []struct {
		name       string
		library    library
		tool, args string
		want       investigator.Answer
	}{
		{"empty query", library{}, "search_docs", `{"query":" "}`,
			investigator.Answer{Text: "The query is empty; give one or more words to search for", Outcome: investigator.OutcomeRefused}},
		{"limit out of range", library{}, "search_docs", `{"query":"worker","limit":21}`,
			investigator.Answer{Text: "The limit must be between 1 and 20", Outcome: investigator.OutcomeRefused}},
		{"unknown document", library{}, "get_doc", `{"doc":99}`,
			investigator.Answer{Text: "No document 99", Outcome: investigator.OutcomeRefused}},
		{"filter failed in search_docs", library{name: unfilterable}, "search_docs", `{"query":"worker"}`,
			investigator.Answer{Text: textDropped, Outcome: investigator.OutcomeDropped}},
		{"filter failed in get_doc", library{name: unfilterable}, "get_doc", `{"doc":1}`,
			investigator.Answer{Text: textDropped, Outcome: investigator.OutcomeDropped}},
		{"filter failed beside a text for a person",
			library{findErr: errors.Join(&docstools.UserError{Text: "a text"}, secretfilter.ErrInternal)},
			"search_docs", `{"query":"worker"}`,
			investigator.Answer{Text: textDropped, Outcome: investigator.OutcomeDropped}},
		{"library fault", library{findErr: errors.New(fault)}, "search_docs", `{"query":"worker"}`,
			investigator.Answer{Text: textInternal, Outcome: investigator.OutcomeFailed}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			equalAnswer(t, docEnv(t, &tt.library)(tt.tool, tt.args), tt.want)
		})
	}
}
