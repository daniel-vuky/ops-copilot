package nrtools

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

func TestIdentifiers(t *testing.T) {
	want := []string{"traceId", "trace.id", "guid", "entityGuid", "entity.guid"}
	got := Identifiers()
	if !slices.Equal(got, want) {
		t.Fatalf("Identifiers() = %q, want %q", got, want)
	}
	got[0] = "changed"
	if !slices.Equal(Identifiers(), want) {
		t.Error("a caller can change the list")
	}
}

func TestNRQL(t *testing.T) {
	api := &fakeAPI{result: NRQLResult{
		Rows:     rawRows(`{"count": 3}`, `{"count": 4}`),
		Messages: []string{"slow"}, Begin: 1_765_000_000_000, End: 1_765_000_000_250,
	}}
	raw, err := newTestTools(api).NRQL(context.Background(), NRQLInput{Query: "SELECT count(*) FROM Log", Offset: ptr(1)})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"since":"2025-12-06T05:46:40Z","until":"2025-12-06T05:46:40.25Z","messages":["slow"],"notes":["` + noteLimit +
		`"],"row_count":2,"offset":1,"rows":[{"count":4}]}`
	if string(raw) != want {
		t.Errorf("answer = %s\nwant     %s", raw, want)
	}
	if want := []string{"SELECT count(*) FROM Log\nLIMIT 100"}; !slices.Equal(api.queries, want) {
		t.Errorf("queries = %q, want %q", api.queries, want)
	}
}

// TestNRQLNotes also checks that times New Relic does not give are left out
// and that 100 rows of a query of Claude's need no note.
func TestNRQLNotes(t *testing.T) {
	for query, want := range map[string][]string{
		"SELECT * FROM Log LIMIT 100":         nil,
		"SELECT * FROM Log":                   {noteLimit},
		"SELECT a AS 'b' FROM Log LIMIT 100":  {noteRenames},
		"SELECT a AS b FROM Log":              {noteLimit, noteRenames},
		"SELECT * FROM Log WHERE m = ' AS '":  {noteLimit},
		"SHOW EVENT TYPES SINCE 2 hours ago ": nil,
	} {
		api := &fakeAPI{result: NRQLResult{Rows: rawRows(slices.Repeat([]string{`{}`}, 100)...)}}
		raw, err := newTestTools(api).NRQL(context.Background(), NRQLInput{Query: query})
		doc := mustAnswer(t, raw, err)
		if !slices.Equal(doc.Notes, want) || doc.Since != nil || doc.Until != nil || doc.Messages != nil {
			t.Errorf("%s: answer = %.200s, want notes %q and no times", query, raw, want)
		}
	}
}

func TestNRQLRefused(t *testing.T) {
	for _, tt := range []struct {
		name string
		in   NRQLInput
		text string
	}{
		{"GraphQL", NRQLInput{Query: "{ actor { user { name } } }"}, textQueryStart},
		{"delete", NRQLInput{Query: "DELETE FROM zebra"}, textQueryDelete},
		{"semicolon", NRQLInput{Query: "SELECT 1;"}, textQuerySemicolon},
		{"empty", NRQLInput{}, textQueryStart},
		{"offset", NRQLInput{Query: "SELECT 1", Offset: ptr(-1)}, textBadOffset},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			raw, err := newTestTools(api).NRQL(context.Background(), tt.in)
			wantUserError(t, raw, err, tt.text)
			if api.calls() != 0 {
				t.Errorf("%d requests, want none", api.calls())
			}
		})
	}
}

// TestRowsMasked checks what is masked in a row, and that the exemption goes
// with the word AS in the query (ADR 0022 decision 6).
func TestRowsMasked(t *testing.T) {
	for _, id := range []string{testGUID, testTraceID} {
		got, err := secretfilter.Text(id, secretfilter.Options{ToolOutput: true})
		if err != nil || got != "[REDACTED:high_entropy]" {
			t.Fatalf("the sample %s is not one the filter masks: %q, %v", id, got, err)
		}
	}
	row := `{"password":"` + testPassword + `","note":"` + testRandom + `","m":"key ` + testToken + ` end","traceId":"` +
		testTraceID + `","trace.id":"` + testTraceID + `","guid":"` + testGUID + `","entityGuid":"` + testGUID +
		`","entity":{"guid":"` + testGUID + `"}}`
	const head = `{"password":"[REDACTED:secret]","note":"[REDACTED:high_entropy]","m":"key [REDACTED:newrelic_key] end",`
	const masked = `"[REDACTED:high_entropy]"`
	kept := head + `"traceId":"` + testTraceID + `","trace.id":"` + testTraceID + `","guid":"` + testGUID +
		`","entityGuid":"` + testGUID + `","entity":{"guid":"` + testGUID + `"}}`
	gone := head + `"traceId":` + masked + `,"trace.id":` + masked + `,"guid":` + masked + `,"entityGuid":` + masked +
		`,"entity":{"guid":` + masked + `}}`

	for query, want := range map[string]string{
		"SELECT * FROM Span LIMIT 1":                   kept,
		"SELECT secret AS 'traceId' FROM Span LIMIT 1": gone,
		"SELECT a as b FROM Span LIMIT 1":              gone,
	} {
		api := &fakeAPI{result: NRQLResult{Rows: rawRows(row)}}
		raw, err := newTestTools(api).NRQL(context.Background(), NRQLInput{Query: query})
		doc := mustAnswer(t, raw, err)
		if len(doc.Rows) != 1 || string(doc.Rows[0]) != want {
			t.Errorf("%s: rows = %s\nwant %s", query, doc.Rows, want)
		}
		if again := filterAgain(t, raw); again != string(raw) {
			t.Errorf("%s: a second pass changes the answer to %s", query, again)
		}
	}
}

// TestErrors checks what Claude is told of each error of the port.
func TestErrors(t *testing.T) {
	calls := map[string]func(*Tools) (json.RawMessage, error){
		"nrql": func(tl *Tools) (json.RawMessage, error) {
			return tl.NRQL(context.Background(), NRQLInput{Query: "SELECT 1"})
		},
		"entities": func(tl *Tools) (json.RawMessage, error) {
			return tl.Entities(context.Background(), EntitiesInput{Name: ptr("a")})
		},
		"deployments": func(tl *Tools) (json.RawMessage, error) {
			return tl.Deployments(context.Background(), DeploymentsInput{})
		},
		"incidents": func(tl *Tools) (json.RawMessage, error) {
			return tl.Incidents(context.Background(), IncidentsInput{})
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			for _, tt := range []struct {
				err  error
				text string
			}{
				{&QueryError{Message: "unknown function zebra()"}, "New Relic refused the query: unknown function zebra()"},
				{&QueryTimeoutError{}, textQueryTimeout},
				{&RateLimitError{}, textRateLimit},
				{&TooLargeError{}, textAnswerLarge},
			} {
				raw, err := call(newTestTools(&fakeAPI{err: tt.err}))
				wantUserError(t, raw, err, tt.text)
			}
			for _, want := range []error{&KeyError{}, &UnreachableError{}, &StatusError{Code: 503}, &AnswerError{},
				context.Canceled, context.DeadlineExceeded} {
				raw, err := call(newTestTools(&fakeAPI{err: want}))
				if err != want || raw != nil { //nolint:errorlint // it must come as it is
					t.Errorf("err = %v, want %v as it came", err, want)
				}
			}
		})
	}
}

// TestQueryErrorMessage checks that New Relic's message is filtered whole and
// then cut, so a cut in the middle of a secret shows no piece of it.
func TestQueryErrorMessage(t *testing.T) {
	const prefix = "New Relic refused the query: "
	fill := strings.Repeat("a ", 490)
	tests := []struct{ name, message, want string }{
		{"a secret across the cut", fill + testToken + " tail", fill},
		{"a password across the cut", fill + "password=" + testPassword + testPassword, fill + "password="},
		{"a high-entropy string", "near " + testRandom, "near [REDACTED:high_entropy]"},
		{"long", strings.Repeat("é", 5000), strings.Repeat("é", 1000)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := newTestTools(&fakeAPI{err: &QueryError{Message: tt.message}}).NRQL(
				context.Background(), NRQLInput{Query: "SELECT 1"})
			wantUserError(t, raw, err, prefix+tt.want)
			if n := utf8.RuneCountInString(err.Error()); n > len(prefix)+1000 {
				t.Errorf("the text has %d characters", n)
			}
		})
	}

	raw, err := newTestTools(&fakeAPI{err: &QueryError{Message: strings.Repeat("a", secretfilter.MaxInput+1)}}).NRQL(
		context.Background(), NRQLInput{Query: "SELECT 1"})
	var ue *UserError
	if raw != nil || !errors.Is(err, secretfilter.ErrInput) || errors.As(err, &ue) {
		t.Errorf("err = %.100v, want one that wraps ErrInput and is no *UserError", err)
	}
}

// TestCutQueryErrorIsStable checks that the filter of Toolset.Call finds
// nothing more to mask in a message cut right after the name of a secret.
func TestCutQueryErrorIsStable(t *testing.T) {
	for _, tt := range cutSecrets {
		t.Run(tt.name, func(t *testing.T) {
			fill := strings.Repeat("a ", (995-len(tt.name))/2)
			raw, err := newTestTools(&fakeAPI{err: &QueryError{Message: fill + tt.name + tt.secret + " tail"}}).NRQL(
				context.Background(), NRQLInput{Query: "SELECT 1"})
			wantUserError(t, raw, err, textQueryRefused+fill+tt.left)
			again, ferr := secretfilter.Text(err.Error(), secretfilter.Options{ToolOutput: true})
			if ferr != nil || again != err.Error() {
				t.Errorf("a second pass changes the text to %q, %v", again, ferr)
			}
		})
	}
}

func TestFilterFailureDropsAnswer(t *testing.T) {
	api := &fakeAPI{result: NRQLResult{Rows: rawRows(`zebra`)}}
	raw, err := newTestTools(api).NRQL(context.Background(), NRQLInput{Query: "SELECT 1"})
	if raw != nil || !errors.Is(err, secretfilter.ErrInput) || strings.Contains(err.Error(), "zebra") {
		t.Errorf("answer = %q, err = %v, want no answer and an error that wraps ErrInput", raw, err)
	}
}

func TestNRQLTimeout(t *testing.T) {
	for _, tt := range []struct {
		left, want time.Duration
		ok         bool
	}{
		{math.MaxInt64, 25 * time.Second, true},
		{30 * time.Second, 25 * time.Second, true},
		{28 * time.Second, 25 * time.Second, true},
		{27999 * time.Millisecond, 24 * time.Second, true},
		{12 * time.Second, 9 * time.Second, true},
		{8 * time.Second, 5 * time.Second, true},
		{7900 * time.Millisecond, 0, false},
		{0, 0, false},
		{-time.Minute, 0, false},
		{math.MinInt64, 0, false},
	} {
		if got, ok := nrqlTimeout(tt.left); got != tt.want || ok != tt.ok {
			t.Errorf("nrqlTimeout(%v) = %v, %v, want %v, %v", tt.left, got, ok, tt.want, tt.ok)
		}
	}
}

// TestTimeoutOfCalls checks every tool that calls API.NRQL with the budget it
// has left.
func TestTimeoutOfCalls(t *testing.T) {
	calls := map[string]func(context.Context, *Tools) (json.RawMessage, error){
		"nrql": func(ctx context.Context, tl *Tools) (json.RawMessage, error) {
			return tl.NRQL(ctx, NRQLInput{Query: "SELECT 1"})
		},
		"deployments": func(ctx context.Context, tl *Tools) (json.RawMessage, error) {
			return tl.Deployments(ctx, DeploymentsInput{})
		},
		"incidents": func(ctx context.Context, tl *Tools) (json.RawMessage, error) {
			return tl.Incidents(ctx, IncidentsInput{})
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			api := &fakeAPI{}
			tools := newTestTools(api)
			if _, err := call(context.Background(), tools); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), CallTimeout)
			defer cancel()
			if _, err := call(ctx, tools); err != nil {
				t.Fatal(err)
			}
			if want := []time.Duration{25 * time.Second, 25 * time.Second}; !slices.Equal(api.timeouts, want) {
				t.Errorf("timeouts = %v, want %v", api.timeouts, want)
			}

			short, cancelShort := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancelShort()
			raw, err := call(short, tools)
			wantUserError(t, raw, err, "The server is busy; try again")
			if api.calls() != 2 {
				t.Errorf("%d requests, want none with 6 seconds left", api.calls()-2)
			}
		})
	}
}

// TestFixedTexts checks that the secret filter changes no text of the
// package's own.
func TestFixedTexts(t *testing.T) {
	for _, text := range []string{
		noteLimit, noteRenames, noteManyRows, noteManyEntities,
		textQueryLong, textQueryStart, textQueryDelete, textQuerySemicolon, textQueryUnclosed, textQueryBrackets,
		textQueryCharacter, textBadOffset, textNameOrGUID, textBadName, textBadGUID, textBadIncidentID, textBadTime,
		textTimeOrder, textTimeSpan, textBusy, textQueryRefused, textQueryTimeout, textRateLimit, textAnswerLarge,
	} {
		got, err := secretfilter.Text(text, secretfilter.Options{ToolOutput: true})
		if err != nil || got != text {
			t.Errorf("the filter changes %q to %q, %v", text, got, err)
		}
	}
}
