package investigator_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/nrtools"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// Made-up values of the New Relic tests.
const (
	// nrAccount has 10 digits, so it cannot stand by chance in the 9 of the
	// fraction of a log line's time.
	nrAccount = 1987650432
	// nrGUID has the shape of an entity GUID: only the identifier exemption
	// keeps it from the entropy rule.
	nrGUID = "NDE4MjczNnxBUE18QVBQTElDQVRJT058MTM1OTI0NjgwNw"
	// nrPassword is a secret only for the name it stands under.
	nrPassword = "correct-zebra-9" //nolint:gosec // G101: made up
	nrQuery    = "SELECT count(*) FROM Transaction"
)

// The names of the New Relic tools.
const (
	nrNRQL        = "newrelic_nrql"
	nrEntities    = "newrelic_entities"
	nrDeployments = "newrelic_deployments"
	nrIncidents   = "newrelic_incidents"
)

// fakeNewRelic is an nrtools.API that answers the same to every call and
// keeps the last thing it was asked.
type fakeNewRelic struct {
	rows     []json.RawMessage
	entities []nrtools.Entity
	err      error

	asked   string
	timeout time.Duration
}

func (f *fakeNewRelic) NRQL(_ context.Context, query string, timeout time.Duration) (nrtools.NRQLResult, error) {
	f.asked, f.timeout = query, timeout
	return nrtools.NRQLResult{Rows: f.rows}, f.err
}

func (f *fakeNewRelic) SearchEntities(_ context.Context, search string) (nrtools.EntityPage, error) {
	f.asked = search
	return nrtools.EntityPage{Count: len(f.entities), Entities: f.entities}, f.err
}

// newRelicTools returns the four tools over f.
func newRelicTools(f *fakeNewRelic) []investigator.Tool {
	return investigator.NewRelicTools(nrtools.New(f, nrAccount, clock.System{}))
}

// newRelicEnv is a tool set of the New Relic tools over f, with one open run.
// It returns what calls a tool, and the log.
func newRelicEnv(t *testing.T, f *fakeNewRelic) (func(tool, args string) investigator.Answer, *bytes.Buffer) {
	t.Helper()

	log := &bytes.Buffer{}
	tools, err := investigator.NewToolset(investigator.Options{
		Logger: slog.New(slog.NewJSONHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}, newRelicTools(f)...)
	if err != nil {
		t.Fatalf("NewToolset: %v", err)
	}
	run := investigator.NewRuns().Open(t.Context(), investigator.RunInfo{ID: testRunID}, nil)
	t.Cleanup(run.Close)
	return func(tool, args string) investigator.Answer {
		return tools.Call(t.Context(), run, tool, json.RawMessage(args))
	}, log
}

// TestNewRelicToolsDeclarations checks the order, the names, the budget and
// the identifier fields of the tools, and what their descriptions tell Claude
// (ADR 0022 decisions 2 to 6).
func TestNewRelicToolsDeclarations(t *testing.T) {
	t.Parallel()

	const repeatTimes = "pass the since and until of the answer again with offset"
	want := []struct {
		name string
		says []string
	}{
		{nrNRQL, []string{"LIMIT 100", "fix the times", "SINCE and UNTIL", "not accept GraphQL"}},
		{nrEntities, []string{"exactly one of name and guid"}},
		{nrDeployments, []string{repeatTimes}},
		{nrIncidents, []string{repeatTimes, "issue id, not an incident id", "start from the entity and the time"}},
	}
	tools := newRelicTools(&fakeNewRelic{})
	if len(tools) != len(want) {
		t.Fatalf("%d tools, want %d", len(tools), len(want))
	}
	for i, w := range want {
		tool := tools[i]
		if tool.Name != w.name || tool.Title == "" {
			t.Errorf("tool %d = %q, titled %q; want %q with a title", i, tool.Name, tool.Title, w.name)
		}
		if tool.Timeout != nrtools.CallTimeout {
			t.Errorf("%s: timeout %v, want %v", w.name, tool.Timeout, nrtools.CallTimeout)
		}
		if !slices.Equal(tool.Identifiers, nrtools.Identifiers()) {
			t.Errorf("%s: identifier fields %q, want %q", w.name, tool.Identifiers, nrtools.Identifiers())
		}
		for _, s := range append(w.says, "Secrets in the answer are masked", "next_offset") {
			if !strings.Contains(tool.Description, s) {
				t.Errorf("%s: the description does not say %q: %s", w.name, s, tool.Description)
			}
		}
	}
}

// TestNewRelicToolsSchemas checks that what each schema tells Claude to send
// is what the tool decodes (ADR 0021 decision 1): every property is taken,
// and an unknown member, a missing one and a wrong type are refused without
// asking New Relic.
func TestNewRelicToolsSchemas(t *testing.T) {
	t.Parallel()

	const (
		guid  = `"entity_guid":"` + nrGUID + `"`
		since = `"since":"2026-01-30T09:00:00Z"`
		until = `"until":"2026-01-31T09:00:00Z"`
	)
	badArguments := investigator.Answer{Text: textBadArguments, Outcome: investigator.OutcomeRefused}
	for i, w := range []struct {
		name     string
		required []string
		// good has good arguments that hold the property, for each.
		good map[string]string
	}{
		{nrNRQL, []string{"query"}, map[string]string{
			"query": `{"query":"` + nrQuery + `"}`, "offset": `{"query":"` + nrQuery + `","offset":0}`,
		}},
		{nrEntities, nil, map[string]string{
			"name": `{"name":"checkout"}`, "guid": `{"guid":"` + nrGUID + `"}`, "offset": `{"name":"checkout","offset":0}`,
		}},
		{nrDeployments, nil, map[string]string{
			"entity_guid": `{` + guid + `}`, "since": `{` + since + `,` + until + `}`, "until": `{` + until + `}`,
			"offset": `{"offset":0}`,
		}},
		{nrIncidents, nil, map[string]string{
			"entity_guid": `{` + guid + `}`, "incident_id": `{"incident_id":"3f9a-17"}`,
			"since": `{` + since + `,` + until + `}`, "until": `{` + until + `}`, "offset": `{"offset":0}`,
		}},
	} {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()

			f := &fakeNewRelic{}
			call, _ := newRelicEnv(t, f)
			var schema docSchema
			if err := json.Unmarshal(newRelicTools(f)[i].InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
				t.Errorf("schema = %+v, want an object with no other property", schema)
			}
			names := slices.Sorted(maps.Keys(w.good))
			if got := slices.Sorted(maps.Keys(schema.Properties)); !slices.Equal(got, names) {
				t.Errorf("properties = %q, want %q", got, names)
			}
			if !slices.Equal(schema.Required, w.required) {
				t.Errorf("required = %q, want %q", schema.Required, w.required)
			}

			for _, name := range names {
				if a := call(w.name, w.good[name]); a.Outcome != investigator.OutcomeOK {
					t.Errorf("%s: outcome %q, %q; want ok", w.good[name], a.Outcome, a.Text)
				}
			}
			f.asked = ""
			for _, name := range names {
				kind, wrong := "string", `1`
				if name == "offset" {
					kind, wrong = "integer", `"1"`
				}
				if got := schema.Properties[name]["type"]; got != kind {
					t.Errorf("%s: type %v, want %s", name, got, kind)
				}
				var args map[string]json.RawMessage
				if err := json.Unmarshal([]byte(w.good[name]), &args); err != nil {
					t.Fatal(err)
				}
				args[name] = json.RawMessage(wrong)
				raw, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				equalAnswer(t, call(w.name, string(raw)), badArguments)
			}
			first := w.good[names[0]]
			equalAnswer(t, call(w.name, strings.TrimSuffix(first, "}")+`,"unlisted":1}`), badArguments)
			equalAnswer(t, call(w.name, first+` x`), badArguments)
			if len(w.required) > 0 {
				equalAnswer(t, call(w.name, `{}`), badArguments)
			}
			if f.asked != "" {
				t.Errorf("New Relic was asked %q for refused arguments", f.asked)
			}
		})
	}
}

// TestNewRelicToolsPassInputs checks that each argument reaches the question
// it belongs to, and that NRQL gets the budget of the tool and not that of
// the set (ADR 0022 decision 2).
func TestNewRelicToolsPassInputs(t *testing.T) {
	t.Parallel()

	const (
		times  = `"since":"2026-01-30T09:00:00Z","until":"2026-01-31T09:00:00Z"`
		millis = " SINCE 1769763600000 UNTIL 1769850000000 "
	)
	f := &fakeNewRelic{
		rows:     []json.RawMessage{json.RawMessage(`{"n":1}`), json.RawMessage(`{"n":2}`)},
		entities: []nrtools.Entity{{Name: "a", AccountID: nrAccount}, {Name: "b", AccountID: nrAccount}},
	}
	call, _ := newRelicEnv(t, f)
	for _, tt := range []struct {
		tool, args string
		asked      []string
	}{
		{nrNRQL, `{"query":"` + nrQuery + `","offset":1}`, []string{nrQuery + "\nLIMIT 100"}},
		{nrEntities, `{"name":"checkout","offset":1}`, []string{"name LIKE 'checkout'"}},
		{nrEntities, `{"guid":"` + nrGUID + `","offset":1}`, []string{"id = '" + nrGUID + "'"}},
		{nrDeployments, `{"entity_guid":"` + nrGUID + `",` + times + `,"offset":1}`,
			[]string{"FROM ChangeTrackingEvent, Deployment", "entity.guid = '" + nrGUID + "'", millis}},
		{nrIncidents, `{"entity_guid":"` + nrGUID + `","incident_id":"3f9a-17",` + times + `,"offset":1}`,
			[]string{"FROM NrAiIncident", "entity.guid = '" + nrGUID + "'", "incidentId = '3f9a-17'", millis}},
	} {
		a := call(tt.tool, tt.args)
		for _, s := range tt.asked {
			if !strings.Contains(f.asked, s) {
				t.Errorf("%s %s asked %q, want %q in it", tt.tool, tt.args, f.asked, s)
			}
		}
		var doc struct {
			Offset int               `json:"offset"`
			Rows   []json.RawMessage `json:"rows"`
		}
		if err := json.Unmarshal([]byte(a.Text), &doc); err != nil {
			t.Fatalf("%s = %q %q: %v", tt.tool, a.Outcome, a.Text, err)
		}
		if doc.Offset != 1 || len(doc.Rows) != 1 {
			t.Errorf("%s: offset %d with %d rows, want the second row of two", tt.tool, doc.Offset, len(doc.Rows))
		}
	}
	if f.timeout != 25*time.Second {
		t.Errorf("timeout at New Relic = %v, want the 25s that a budget of 30s leaves", f.timeout)
	}
}

// TestNewRelicToolsAnswers checks that a secret in a row is masked and that
// the GUID of an entity is not (ADR 0022 decisions 5 and 6).
func TestNewRelicToolsAnswers(t *testing.T) {
	t.Parallel()

	f := &fakeNewRelic{
		rows:     []json.RawMessage{json.RawMessage(`{"entity.guid":"` + nrGUID + `","password":"` + nrPassword + `"}`)},
		entities: []nrtools.Entity{{GUID: nrGUID, Name: "password=" + nrPassword, AccountID: nrAccount}},
	}
	call, _ := newRelicEnv(t, f)
	for tool, args := range map[string]string{
		nrNRQL: `{"query":"` + nrQuery + `"}`, nrEntities: `{"name":"checkout"}`, nrDeployments: `{}`, nrIncidents: `{}`,
	} {
		a := call(tool, args)
		if a.Outcome != investigator.OutcomeOK || !json.Valid([]byte(a.Text)) {
			t.Errorf("%s = %q %q, want one JSON document", tool, a.Outcome, a.Text)
		}
		if strings.Contains(a.Text, nrPassword) || !strings.Contains(a.Text, "[REDACTED:") {
			t.Errorf("%s = %q, want the password masked", tool, a.Text)
		}
		if !strings.Contains(a.Text, nrGUID) {
			t.Errorf("%s = %q, want the GUID as it is", tool, a.Text)
		}
	}
}

// TestNewRelicToolsErrors checks the outcome of each kind of error: what
// Claude can act on is refused with its text, a failed filter drops the
// result, and a fault is internal with its type in the log and nothing else
// of it (ADR 0021 decisions 3 and 5, ADR 0022 decision 7).
func TestNewRelicToolsErrors(t *testing.T) {
	t.Parallel()

	const good = `{"query":"` + nrQuery + `"}`
	dropped := investigator.Answer{Text: textDropped, Outcome: investigator.OutcomeDropped}
	failed := investigator.Answer{Text: textInternal, Outcome: investigator.OutcomeFailed}
	for _, tt := range []struct {
		name       string
		api        fakeNewRelic
		tool, args string
		want       investigator.Answer
		cause      string
	}{
		{"query against the rules", fakeNewRelic{}, nrNRQL, `{"query":"DROP everything"}`,
			investigator.Answer{Text: "The query must be NRQL and start with SELECT, FROM, SHOW or WITH", Outcome: investigator.OutcomeRefused}, ""},
		{"input against the rules", fakeNewRelic{}, nrEntities, `{}`,
			investigator.Answer{Text: "Give exactly one of name and guid", Outcome: investigator.OutcomeRefused}, ""},
		{"query refused by New Relic", fakeNewRelic{err: &nrtools.QueryError{Message: "unknown function, password=" + nrPassword}}, nrNRQL, good,
			investigator.Answer{
				Text:    "New Relic refused the query: unknown function, password=[REDACTED:secret]",
				Outcome: investigator.OutcomeRefused,
			}, ""},
		{"row that cannot be checked", fakeNewRelic{rows: []json.RawMessage{json.RawMessage(`{"a":`)}}, nrNRQL, good, dropped, ""},
		{"filter failed beside a text for Claude",
			fakeNewRelic{err: errors.Join(&nrtools.UserError{Text: "a text"}, secretfilter.ErrInternal)}, nrNRQL, good, dropped, ""},
		{"key refused", fakeNewRelic{err: &nrtools.KeyError{}}, nrNRQL, good, failed, "*nrtools.KeyError"},
		{"key refused in a search", fakeNewRelic{err: &nrtools.KeyError{}}, nrEntities, `{"name":"checkout"}`, failed, "*nrtools.KeyError"},
		{"unexpected status", fakeNewRelic{err: &nrtools.StatusError{Code: 503}}, nrIncidents, `{}`, failed, "*nrtools.StatusError"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			call, log := newRelicEnv(t, &tt.api)
			equalAnswer(t, call(tt.tool, tt.args), tt.want)
			var line map[string]any
			if err := json.Unmarshal(log.Bytes(), &line); err != nil {
				t.Fatalf("the log is not one line: %s", log)
			}
			if cause, _ := line["cause"].(string); cause != tt.cause {
				t.Errorf("logged cause = %q, want %q", cause, tt.cause)
			}
			for _, s := range []string{nrQuery, nrPassword, "new relic:", strconv.Itoa(nrAccount), "checkout"} {
				if strings.Contains(log.String(), s) {
					t.Errorf("the log holds %q: %s", s, log)
				}
			}
		})
	}
}
