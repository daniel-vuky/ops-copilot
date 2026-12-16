package nerdgraph

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/nrtools"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

const (
	testUA      = "ops-copilot/test"
	testKeyTail = "MADEUPMADEUPMADEUPMADEUP"
	testKey     = "NRAK-" + testKeyTail
	testAccount = 1234567
	testQuery   = "SELECT made_up_attribute FROM MadeUpEvent"
	testSearch  = "name LIKE 'made-up-app'"
	testTimeout = 25 * time.Second

	okNRQL   = `{"data":{"actor":{"account":{"nrql":{"results":[],"metadata":null}}}}}`
	okSearch = `{"data":{"actor":{"entitySearch":{"count":0,"results":{"entities":[]}}}}}`
)

func testOptions() Options {
	return Options{Key: config.NewSecret(testKey), AccountID: testAccount, Region: "us", UserAgent: testUA}
}

// testClient returns a Client aimed at a test server running h. Nothing
// reaches New Relic.
func testClient(t *testing.T, h http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(testOptions())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	c.base = srv.URL
	return c, srv
}

// answer returns a handler that sends body with the status and JSON type.
func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// methods are the two calls of the Client, for the rules both follow.
var methods = map[string]func(context.Context, *Client) error{
	"NRQL": func(ctx context.Context, c *Client) error {
		_, err := c.NRQL(ctx, testQuery, testTimeout)
		return err
	},
	"SearchEntities": func(ctx context.Context, c *Client) error {
		_, err := c.SearchEntities(ctx, testSearch)
		return err
	},
}

// sameError reports whether got is want itself, or an error of want's type
// with the same fields, wrapped in nothing.
func sameError(got, want error) bool { return reflect.DeepEqual(got, want) }

func TestRequest(t *testing.T) {
	tests := []struct {
		method, document, answer string
		variables                map[string]any
	}{
		{"NRQL", nrqlDocument, okNRQL, map[string]any{
			"account": json.Number("1234567"), "nrql": testQuery, "timeout": json.Number("25"),
		}},
		{"SearchEntities", entityDocument, okSearch, map[string]any{"search": testSearch}},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			var calls atomic.Int32
			c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.String() != "/graphql" {
					t.Errorf("request %s %s, want POST /graphql", r.Method, r.URL)
				}
				want := map[string]string{
					"API-Key":      testKey,
					"Content-Type": "application/json",
					"Accept":       "application/json",
					"User-Agent":   testUA,
					// The transport's own, so it also decompresses.
					"Accept-Encoding": "gzip",
				}
				for name, v := range want {
					if got := r.Header.Values(name); len(got) != 1 || got[0] != v {
						t.Errorf("%s = %q, want one %q", name, got, v)
					}
				}
				for name := range r.Header {
					if name == "Content-Length" {
						continue
					}
					known := false
					for w := range want {
						known = known || http.CanonicalHeaderKey(w) == name
					}
					if !known {
						t.Errorf("unexpected header %s", name)
					}
				}
				dec := json.NewDecoder(r.Body)
				dec.UseNumber()
				var body map[string]any
				if err := dec.Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
				}
				wantBody := map[string]any{"query": tt.document, "variables": tt.variables}
				if !reflect.DeepEqual(body, wantBody) {
					t.Errorf("body = %v, want %v", body, wantBody)
				}
				answer(http.StatusOK, tt.answer)(w, r)
			})
			if err := methods[tt.method](context.Background(), c); err != nil {
				t.Fatalf("err = %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("calls = %d, want 1", calls.Load())
			}
		})
	}
}

// A value that looks like GraphQL or JSON stays the value of its variable.
func TestRequestKeepsAValueInItsVariable(t *testing.T) {
	const hostile = "\"}) { x } } mutation { y } #\n\\ %s $account <&>"
	var document, value string
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string
			Variables map[string]any
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		document = body.Query
		for _, name := range []string{"nrql", "search"} {
			if v, ok := body.Variables[name].(string); ok {
				value = v
			}
		}
		if body.Query == nrqlDocument {
			answer(http.StatusOK, okNRQL)(w, r)
			return
		}
		answer(http.StatusOK, okSearch)(w, r)
	})
	if _, err := c.NRQL(context.Background(), hostile, testTimeout); err != nil {
		t.Fatalf("NRQL: %v", err)
	}
	if document != nrqlDocument || value != hostile {
		t.Fatalf("NRQL sent document %q with value %q", document, value)
	}
	if _, err := c.SearchEntities(context.Background(), hostile); err != nil {
		t.Fatalf("SearchEntities: %v", err)
	}
	if document != entityDocument || value != hostile {
		t.Fatalf("SearchEntities sent document %q with value %q", document, value)
	}
}

// fixedClock is a clock that stands still.
type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

// Each question of nrtools.Tools goes through the real Client to a fake New
// Relic server: what the server gets is spelled out here, and the row it
// answers comes back.
func TestToolsOverClient(t *testing.T) {
	const guid = "TUFERVVQfEFQTXxBUFBMSUNBVElPTnwxMjM0NTY3"
	id, name, incident := guid, "made-up-app", "made-up-incident-1"
	since, until := "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z"
	now := fixedClock(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))

	nrqlVars := func(nrql string) map[string]any {
		return map[string]any{"account": json.Number("1234567"), "nrql": nrql, "timeout": json.Number("25")}
	}
	nrqlAnswer := func(row string) string {
		return `{"data":{"actor":{"account":{"nrql":{"results":[` + row + `],"metadata":null}}}}}`
	}
	const (
		deployment = `{"timestamp":1796083200000,"entity.guid":"` + guid + `","version":"1.2.3"}`
		event      = `{"event":"open","incidentId":"made-up-incident-1","entity.guid":"` + guid + `"}`
		count      = `{"count":42}`
	)
	tests := []struct {
		name      string
		call      func(context.Context, *nrtools.Tools) (json.RawMessage, error)
		document  string
		variables map[string]any
		answer    string
		row       string
	}{
		{
			name: "Entities",
			call: func(ctx context.Context, tools *nrtools.Tools) (json.RawMessage, error) {
				return tools.Entities(ctx, nrtools.EntitiesInput{Name: &name})
			},
			document:  entityDocument,
			variables: map[string]any{"search": "accountId = 1234567 AND name LIKE 'made-up-app'"},
			// The second is of another account, which is left out.
			answer: `{"data":{"actor":{"entitySearch":{"count":2,"results":{"entities":[
				{"guid":"` + guid + `","name":"made-up-app","entityType":"APM_APPLICATION_ENTITY","domain":"APM","type":"APPLICATION","accountId":1234567,"reporting":true,"alertSeverity":"CRITICAL"},
				{"guid":"TUFERVVQMg","name":"made-up-app","accountId":7654321}]}}}}}`,
			row: `{"guid":"` + guid + `","name":"made-up-app","entity_type":"APM_APPLICATION_ENTITY","domain":"APM","type":"APPLICATION","reporting":true,"alert_severity":"CRITICAL"}`,
		},
		{
			name: "Deployments",
			call: func(ctx context.Context, tools *nrtools.Tools) (json.RawMessage, error) {
				return tools.Deployments(ctx, nrtools.DeploymentsInput{EntityGUID: &id, Since: &since, Until: &until})
			},
			document: nrqlDocument,
			variables: nrqlVars("SELECT timestamp, eventType() AS 'event_type', entity.guid, entity.name, version, commit, " +
				"description, shortDescription, changelog, deepLink, deploymentType FROM ChangeTrackingEvent, Deployment " +
				"WHERE (eventType() = 'Deployment' OR (eventType() = 'ChangeTrackingEvent' AND category = 'Deployment')) " +
				"AND entity.guid = '" + guid + "' SINCE 1796083200000 UNTIL 1796169600000 LIMIT 100"),
			answer: nrqlAnswer(deployment),
			row:    deployment,
		},
		{
			// Without times it reads the 24 hours before the clock's now.
			name: "Incidents",
			call: func(ctx context.Context, tools *nrtools.Tools) (json.RawMessage, error) {
				return tools.Incidents(ctx, nrtools.IncidentsInput{EntityGUID: &id, IncidentID: &incident})
			},
			document: nrqlDocument,
			variables: nrqlVars("SELECT timestamp, event, incidentId, title, priority, conditionName, conditionId, policyName, " +
				"policyId, entity.guid, entity.name, entity.type, targetName, nrqlQuery, operator, threshold, thresholdDuration, " +
				"thresholdOccurrences, evaluationType, openTime, closeTime, closeCause, muted, description FROM NrAiIncident " +
				"WHERE entity.guid = '" + guid + "' AND incidentId = 'made-up-incident-1' " +
				"SINCE 1797325200000 UNTIL 1797411600000 LIMIT 100"),
			answer: nrqlAnswer(event),
			row:    event,
		},
		{
			name: "NRQL without a LIMIT",
			call: func(ctx context.Context, tools *nrtools.Tools) (json.RawMessage, error) {
				return tools.NRQL(ctx, nrtools.NRQLInput{Query: "SELECT count(*) FROM MadeUpEvent"})
			},
			document:  nrqlDocument,
			variables: nrqlVars("SELECT count(*) FROM MadeUpEvent\nLIMIT 100"),
			answer:    nrqlAnswer(count),
			row:       count,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				dec := json.NewDecoder(r.Body)
				dec.UseNumber()
				var body map[string]any
				if err := dec.Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
				}
				if body["query"] != tt.document {
					t.Errorf("document = %v, want %s", body["query"], tt.document)
				}
				if !reflect.DeepEqual(body["variables"], any(tt.variables)) {
					t.Errorf("variables = %v\nwant %v", body["variables"], tt.variables)
				}
				answer(http.StatusOK, tt.answer)(w, r)
			})
			out, err := tt.call(context.Background(), nrtools.New(c, testAccount, now))
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if calls.Load() != 1 {
				t.Errorf("calls = %d, want 1", calls.Load())
			}
			var got struct {
				Rows []json.RawMessage `json:"rows"`
			}
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("decode %s: %v", out, err)
			}
			if len(got.Rows) != 1 || string(got.Rows[0]) != tt.row {
				t.Errorf("rows = %s, want one %s", got.Rows, tt.row)
			}
		})
	}
}

func TestNewRegions(t *testing.T) {
	for region, want := range map[string]string{
		"us": "https://api.newrelic.com/graphql",
		"eu": "https://api.eu.newrelic.com/graphql",
		"jp": "https://api.jp.newrelic.com/graphql",
	} {
		o := testOptions()
		o.Region = region
		c, err := New(o)
		if err != nil {
			t.Fatalf("New(%s): %v", region, err)
		}
		if got := c.base + graphqlPath; got != want {
			t.Errorf("%s: %s, want %s", region, got, want)
		}
	}
}

func TestNewRefusesBadOptions(t *testing.T) {
	tests := map[string]func(*Options){
		"zero key":         func(o *Options) { o.Key = config.Secret{} },
		"empty key":        func(o *Options) { o.Key = config.NewSecret("") },
		"account 0":        func(o *Options) { o.AccountID = 0 },
		"account negative": func(o *Options) { o.AccountID = -7654321 },
		"account too big":  func(o *Options) { o.AccountID = 2147483648 },
		"no region":        func(o *Options) { o.Region = "" },
		"unknown region":   func(o *Options) { o.Region = "mars" },
		"upper region":     func(o *Options) { o.Region = "EU" },
	}
	for name, change := range tests {
		o := testOptions()
		change(&o)
		c, err := New(o)
		if err == nil || c != nil {
			t.Errorf("%s: New = %v, %v; want nil and an error", name, c, err)
			continue
		}
		for _, bad := range []string{testKeyTail, "7654321", "2147483648", "mars", "EU", strconv.Itoa(testAccount)} {
			if strings.Contains(err.Error(), bad) {
				t.Errorf("%s: error %q holds %q", name, err, bad)
			}
		}
	}
	for _, id := range []int64{1, 2147483647} {
		o := testOptions()
		o.AccountID = id
		if _, err := New(o); err != nil {
			t.Errorf("account %d: %v", id, err)
		}
	}
}

func TestNRQLAnswer(t *testing.T) {
	c, _ := testClient(t, answer(http.StatusOK, `{"data":{"actor":{"account":{"nrql":{
		"results":[{"n":12345678901234567890.10,"b":1},{"a":"x"}],
		"metadata":{"messages":["one","two"],"timeWindow":{"begin":1765843200000,"end":1765846800000}}}}}},"errors":[]}`))
	got, err := c.NRQL(context.Background(), testQuery, testTimeout)
	if err != nil {
		t.Fatalf("NRQL: %v", err)
	}
	want := nrtools.NRQLResult{
		Rows:     []json.RawMessage{json.RawMessage(`{"n":12345678901234567890.10,"b":1}`), json.RawMessage(`{"a":"x"}`)},
		Messages: []string{"one", "two"},
		Begin:    1765843200000,
		End:      1765846800000,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NRQL = %+v, want %+v", got, want)
	}
}

func TestNRQLAnswerWithoutMetadata(t *testing.T) {
	for _, meta := range []string{``, `,"metadata":null`, `,"metadata":{}`, `,"metadata":{"messages":null,"timeWindow":null}`, `,"metadata":{"timeWindow":{"begin":null}}`} {
		c, _ := testClient(t, answer(http.StatusOK, `{"errors":null,"data":{"actor":{"account":{"nrql":{"results":[{"a":1}]`+meta+`}}}}}`))
		got, err := c.NRQL(context.Background(), testQuery, testTimeout)
		if err != nil {
			t.Fatalf("%s: %v", meta, err)
		}
		if len(got.Rows) != 1 || len(got.Messages) != 0 || got.Begin != 0 || got.End != 0 {
			t.Fatalf("%s: NRQL = %+v", meta, got)
		}
	}
}

func TestSearchEntitiesAnswer(t *testing.T) {
	c, _ := testClient(t, answer(http.StatusOK, `{"data":{"actor":{"entitySearch":{"count":321,"results":{"entities":[
		{"guid":"TUFERVVQMQ","name":"made-up-app","entityType":"APM_APPLICATION_ENTITY","domain":"APM","type":"APPLICATION","accountId":1234567,"reporting":false,"alertSeverity":"CRITICAL"},
		{"guid":"TUFERVVQMg","name":"made-up-host","entityType":"INFRASTRUCTURE_HOST_ENTITY","domain":"INFRA","type":"HOST","accountId":7,"reporting":null}
	]}}}}}`))
	got, err := c.SearchEntities(context.Background(), testSearch)
	if err != nil {
		t.Fatalf("SearchEntities: %v", err)
	}
	no := false
	want := nrtools.EntityPage{Count: 321, Entities: []nrtools.Entity{
		{GUID: "TUFERVVQMQ", Name: "made-up-app", EntityType: "APM_APPLICATION_ENTITY", Domain: "APM", Type: "APPLICATION", AlertSeverity: "CRITICAL", AccountID: 1234567, Reporting: &no},
		{GUID: "TUFERVVQMg", Name: "made-up-host", EntityType: "INFRASTRUCTURE_HOST_ENTITY", Domain: "INFRA", Type: "HOST", AccountID: 7},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SearchEntities = %+v, want %+v", got, want)
	}
}

// failures are the answers both methods judge alike, in the order of the
// contract. Every body holds the key, the query and the search text, which no
// error may repeat.
var failures = []struct {
	name   string
	status int
	ctype  string
	body   string
	want   error
}{
	{"429", 429, "application/json", badKeyBody, &nrtools.RateLimitError{}},
	{"401", 401, "application/json", echo, &nrtools.KeyError{}},
	{"403", 403, "text/html", echo, &nrtools.KeyError{}},
	{"201", 201, "application/json", okNRQL, &nrtools.StatusError{Code: 201}},
	{"400", 400, "application/json", badKeyBody, &nrtools.StatusError{Code: 400}},
	{"500", 500, "text/html", echo, &nrtools.StatusError{Code: 500}},
	{"503", 503, "application/json", echo, &nrtools.StatusError{Code: 503}},
	{"html", 200, "text/html", badKeyBody, &nrtools.AnswerError{}},
	{"text", 200, "text/plain", okNRQL, &nrtools.AnswerError{}},
	{"bad content type", 200, ";", okNRQL, &nrtools.AnswerError{}},
	{"empty body", 200, "application/json", "", &nrtools.AnswerError{}},
	{"not JSON", 200, "application/json", echo, &nrtools.AnswerError{}},
	{"data after the answer", 200, "application/json", okNRQL + okSearch, &nrtools.AnswerError{}},
	{"array", 200, "application/json", `[` + echoJSON + `]`, &nrtools.AnswerError{}},
	{"errors of another shape", 200, "application/json", `{"errors":` + echoJSON + `}`, &nrtools.AnswerError{}},

	{"bad key", 200, "application/json", badKeyBody, &nrtools.KeyError{}},
	{"bad key after a query error", 200, "application/json",
		`{"errors":[{"message":"m","path":["actor","account","nrql"],"extensions":{"errorClass":"TIMEOUT"}},{"extensions":{"error_code":"BAD_API_KEY"}}]}`,
		&nrtools.KeyError{}},
	{"bad key beside data of another shape", 200, "application/json",
		`{"data":[1],"errors":[{"extensions":{"error_code":"BAD_API_KEY"}}]}`, &nrtools.KeyError{}},

	{"query error", 200, "application/json",
		`{"data":{"actor":{"account":{"nrql":null}}},"errors":[
			{"message":"made-up syntax error","path":["actor","account","nrql"],"extensions":{"errorClass":"INVALID_INPUT"}},
			{"message":"second","path":["actor",0,"nrql","results",12]}]}`,
		&nrtools.QueryError{Message: "made-up syntax error"}},
	{"query error beside good data", 200, "application/json",
		`{"errors":[{"message":"made-up","path":["nrql"],"extensions":null}],` + okNRQL[1:], &nrtools.QueryError{Message: "made-up"}},
	{"query timeout", 200, "application/json",
		`{"errors":[{"message":"m","path":["actor","account","nrql"]},{"message":` + echoJSON + `,"path":["actor","account","nrql"],"extensions":{"errorClass":"TIMEOUT"}}]}`,
		&nrtools.QueryTimeoutError{}},
	{"other error", 200, "application/json",
		`{"errors":[{"message":` + echoJSON + `,"path":["actor","account"]}]}`, &nrtools.AnswerError{}},
	{"error without a path", 200, "application/json",
		`{"errors":[{"message":` + echoJSON + `}]}`, &nrtools.AnswerError{}},
	{"null error", 200, "application/json", `{"errors":[null]}`, &nrtools.AnswerError{}},
	{"timeout elsewhere", 200, "application/json",
		`{"errors":[{"path":["actor","entitySearch"],"extensions":{"errorClass":"TIMEOUT"}}]}`, &nrtools.AnswerError{}},
	{"query error and another", 200, "application/json",
		`{"errors":[{"message":"m","path":["actor","account","nrql"],"extensions":{"errorClass":"TIMEOUT"}},{"message":` + echoJSON + `,"path":["actor"]}]}`,
		&nrtools.AnswerError{}},
	{"another error and a query error", 200, "application/json",
		`{"errors":[{"message":` + echoJSON + `,"path":["actor"]},{"message":"m","path":["actor","account","nrql"]}]}`,
		&nrtools.AnswerError{}},
	{"path element only like nrql", 200, "application/json",
		`{"errors":[{"message":"m","path":["actor","nrqlx"]}]}`, &nrtools.AnswerError{}},
	{"error beside good data", 200, "application/json",
		`{"errors":[{"message":"m","path":["actor"]}],` + okNRQL[1:], &nrtools.AnswerError{}},

	{"no data", 200, "application/json", `{}`, &nrtools.AnswerError{}},
	{"null", 200, "application/json", `null`, &nrtools.AnswerError{}},
	{"null data", 200, "application/json", `{"data":null}`, &nrtools.AnswerError{}},
	{"data of another shape", 200, "application/json", `{"data":` + echoJSON + `}`, &nrtools.AnswerError{}},
	{"null actor", 200, "application/json", `{"data":{"actor":null}}`, &nrtools.AnswerError{}},
	{"empty actor", 200, "application/json", `{"data":{"actor":{}}}`, &nrtools.AnswerError{}},
}

const (
	echo       = testKey + " " + testQuery + " " + testSearch
	echoJSON   = `"` + echo + `"`
	badKeyBody = `{"errors":[{"message":` + echoJSON + `,"extensions":{"error_code":"BAD_API_KEY"}}]}`
)

func TestFailures(t *testing.T) {
	for _, tt := range failures {
		for method, call := range methods {
			t.Run(tt.name+"/"+method, func(t *testing.T) {
				var calls atomic.Int32
				c, srv := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", tt.ctype)
					w.WriteHeader(tt.status)
					_, _ = io.WriteString(w, tt.body)
				})
				err := call(context.Background(), c)
				if !sameError(err, tt.want) {
					t.Fatalf("err = %#v, want %#v", err, tt.want)
				}
				if calls.Load() != 1 {
					t.Errorf("calls = %d, want 1: nothing is retried", calls.Load())
				}
				checkNoLeak(t, srv, err)
			})
		}
	}
}

func TestMissingParts(t *testing.T) {
	tests := map[string][]string{
		"NRQL": {
			`{"account":null}`,
			`{"account":{}}`,
			`{"account":{"nrql":null}}`,
			`{"account":{"nrql":{}}}`,
			`{"account":{"nrql":{"results":null}}}`,
			`{"account":{"nrql":{"results":{}}}}`,
			`{"entitySearch":{"count":0,"results":{"entities":[]}}}`,
		},
		"SearchEntities": {
			`{"entitySearch":null}`,
			`{"entitySearch":{}}`,
			`{"entitySearch":{"count":1}}`,
			`{"entitySearch":{"count":1,"results":null}}`,
			`{"entitySearch":{"count":1,"results":{}}}`,
			`{"entitySearch":{"count":1,"results":{"entities":null}}}`,
			`{"entitySearch":{"count":null,"results":{"entities":[]}}}`,
			`{"entitySearch":{"count":"1","results":{"entities":[]}}}`,
			`{"account":{"nrql":{"results":[]}}}`,
		},
	}
	for method, actors := range tests {
		for _, actor := range actors {
			c, _ := testClient(t, answer(http.StatusOK, `{"data":{"actor":`+actor+`}}`))
			if err := methods[method](context.Background(), c); !sameError(err, &nrtools.AnswerError{}) {
				t.Errorf("%s %s: err = %#v, want AnswerError", method, actor, err)
			}
		}
	}
}

func TestMissingContentType(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Content-Type"] = nil
		_, _ = io.WriteString(w, okNRQL)
	})
	if err := methods["NRQL"](context.Background(), c); !sameError(err, &nrtools.AnswerError{}) {
		t.Fatalf("err = %#v, want AnswerError", err)
	}
}

// padded returns a good NRQL answer of exactly n bytes.
func padded(n int) []byte {
	return append([]byte(okNRQL), bytes.Repeat([]byte(" "), n-len(okNRQL))...)
}

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	return buf.Bytes()
}

func TestAnswerCap(t *testing.T) {
	const limit = 4 << 20
	// Over the cap and not JSON: the size is judged first.
	notJSON := bytes.Repeat([]byte("x"), limit+1)
	tests := []struct {
		name          string
		body          []byte
		gzip, chunked bool
		want          error
	}{
		{"at the cap", padded(limit), false, false, nil},
		{"over the cap", padded(limit + 1), false, false, &nrtools.TooLargeError{}},
		{"over the cap, not JSON", notJSON, false, false, &nrtools.TooLargeError{}},
		{"chunked at the cap", padded(limit), false, true, nil},
		{"chunked over the cap", padded(limit + 1), false, true, &nrtools.TooLargeError{}},
		{"gzip at the cap", padded(limit), true, false, nil},
		{"gzip over the cap", padded(limit + 1), true, false, &nrtools.TooLargeError{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := tt.body
			if tt.gzip {
				if body = gzipped(t, body); len(body) > 64<<10 {
					t.Fatalf("gzip body is %d bytes, want a small one", len(body))
				}
			}
			c, _ := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if tt.gzip {
					w.Header().Set("Content-Encoding", "gzip")
				}
				if tt.chunked {
					_ = http.NewResponseController(w).Flush()
				} else {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				}
				_, _ = w.Write(body)
			})
			_, err := c.NRQL(context.Background(), testQuery, testTimeout)
			if tt.want == nil && err != nil || tt.want != nil && !sameError(err, tt.want) {
				t.Fatalf("err = %#v, want %#v", err, tt.want)
			}
		})
	}
}

// A declared length over the cap is refused without a read of the body, which
// this server never sends.
func TestDeclaredLengthOverCapIsNotRead(t *testing.T) {
	for method, call := range methods {
		c, srv := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", strconv.Itoa(4<<20+1))
			_ = http.NewResponseController(w).Flush()
		})
		var reads atomic.Int32
		c.client.Transport = readHook{c.client.Transport, func() { reads.Add(1) }}
		err := call(context.Background(), c)
		if !sameError(err, &nrtools.TooLargeError{}) {
			t.Errorf("%s: err = %#v, want TooLargeError", method, err)
		}
		if reads.Load() != 0 {
			t.Errorf("%s: the body was read %d times, want 0", method, reads.Load())
		}
		checkNoLeak(t, srv, err)
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		for method, call := range methods {
			var second atomic.Int32
			other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { second.Add(1) }))
			c, srv := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/graphql", status)
			})
			err := call(context.Background(), c)
			other.Close()
			if !sameError(err, &nrtools.StatusError{Code: status}) {
				t.Errorf("%s %d: err = %#v, want StatusError", method, status, err)
			}
			if second.Load() != 0 {
				t.Errorf("%s %d: the second server got %d requests, want 0", method, status, second.Load())
			}
			checkNoLeak(t, srv, err)
		}
	}
}

func TestUnreachable(t *testing.T) {
	handlers := map[string]http.HandlerFunc{
		"closed before an answer": func(w http.ResponseWriter, _ *http.Request) {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
		},
		"broken off in the body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", strconv.Itoa(len(okNRQL)+10))
			_, _ = io.WriteString(w, okNRQL)
		},
	}
	for name, h := range handlers {
		for method, call := range methods {
			var calls atomic.Int32
			c, srv := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				h(w, r)
			})
			err := call(context.Background(), c)
			if !sameError(err, &nrtools.UnreachableError{}) {
				t.Errorf("%s, %s: err = %#v, want UnreachableError", name, method, err)
			}
			if calls.Load() != 1 {
				t.Errorf("%s, %s: calls = %d, want 1", name, method, calls.Load())
			}
			checkNoLeak(t, srv, err)
		}
	}
	c, srv := testClient(t, answer(http.StatusOK, okNRQL))
	srv.Close()
	err := methods["NRQL"](context.Background(), c)
	if !sameError(err, &nrtools.UnreachableError{}) {
		t.Errorf("no server: err = %#v, want UnreachableError", err)
	}
	checkNoLeak(t, srv, err)
}

// readHook is a transport that calls onRead before each read of a body, so a
// test knows the client is past the headers.
type readHook struct {
	next   http.RoundTripper
	onRead func()
}

func (h readHook) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := h.next.RoundTrip(r)
	if err == nil {
		resp.Body = hookedBody{resp.Body, h.onRead}
	}
	return resp, err
}

type hookedBody struct {
	io.ReadCloser
	onRead func()
}

func (b hookedBody) Read(p []byte) (int, error) {
	b.onRead()
	return b.ReadCloser.Read(p)
}

func TestContextEnds(t *testing.T) {
	// block waits until the client has gone, which it does when its context
	// ends, so closing the server never waits on it.
	block := func(r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}
	// Each phase returns a Client whose call gets no further than the phase,
	// and calls reached there.
	phases := map[string]func(t *testing.T, reached func()) (*Client, *httptest.Server){
		"waiting for headers": func(t *testing.T, reached func()) (*Client, *httptest.Server) {
			return testClient(t, func(_ http.ResponseWriter, r *http.Request) {
				reached()
				block(r)
			})
		},
		"in the body": func(t *testing.T, reached func()) (*Client, *httptest.Server) {
			c, srv := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, okNRQL[:10])
				_ = http.NewResponseController(w).Flush()
				block(r)
			})
			c.client.Transport = readHook{c.client.Transport, reached}
			return c, srv
		},
	}
	for name, phase := range phases {
		for method, call := range methods {
			t.Run(name+"/"+method, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c, srv := phase(t, cancel)
				err := call(ctx, c)
				if !sameError(err, context.Canceled) {
					t.Fatalf("cancelled: err = %#v, want context.Canceled", err)
				}
				checkNoLeak(t, srv, err)

				// No check that the phase is reached: on a slow machine the
				// deadline may pass first, and the error is the same.
				ctx, cancel = context.WithTimeout(context.Background(), 200*time.Millisecond)
				defer cancel()
				c, srv = phase(t, func() {})
				err = call(ctx, c)
				if !sameError(err, context.DeadlineExceeded) {
					t.Fatalf("deadline: err = %#v, want context.DeadlineExceeded", err)
				}
				checkNoLeak(t, srv, err)
			})
		}
	}
}

func TestContextEndedBeforeSendsNothing(t *testing.T) {
	for method, call := range methods {
		var calls atomic.Int32
		c, _ := testClient(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := call(ctx, c); !sameError(err, context.Canceled) {
			t.Errorf("%s: err = %#v, want context.Canceled", method, err)
		}
		if calls.Load() != 0 {
			t.Errorf("%s: calls = %d, want 0", method, calls.Load())
		}
	}
}

// checkNoLeak fails when a printed form of err holds the key, the query, the
// search text or where the request went, or when err wraps another error.
func checkNoLeak(t *testing.T, srv *httptest.Server, err error) {
	t.Helper()
	if err == nil {
		t.Error("no error to check")
		return
	}
	if inner := errors.Unwrap(err); inner != nil {
		t.Errorf("error wraps %v", inner)
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		text := fmt.Sprintf(verb, err)
		for _, bad := range []string{testKeyTail, testQuery, testSearch, host, "127.0.0.1", "http", "graphql", "newrelic.com"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s of the error, %q, holds %q", verb, text, bad)
			}
		}
	}
}

func TestClientPrintsNoKey(t *testing.T) {
	c, err := New(testOptions())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	holder := struct {
		c   *Client
		v   Client
		api nrtools.API
	}{c, *c, c}
	for _, v := range []any{c, *c, &c, holder, &holder, testOptions()} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x"} {
			text := fmt.Sprintf(verb, v)
			if strings.Contains(text, testKeyTail) || strings.Contains(text, fmt.Sprintf("%x", testKeyTail)) {
				t.Errorf("%s of %T holds the key: %s", verb, v, text)
			}
		}
	}
	if got := c.String() + " " + c.GoString(); got != "nerdgraph.Client nerdgraph.Client" {
		t.Errorf("String and GoString = %q", got)
	}
}

func TestDocumentsOnlyRead(t *testing.T) {
	for name, doc := range map[string]string{"nrql": nrqlDocument, "entity": entityDocument} {
		if !strings.HasPrefix(doc, "query(") {
			t.Errorf("%s: the document does not start with query(", name)
		}
		for _, bad := range []string{"mutation", "subscription", "%"} {
			if strings.Contains(strings.ToLower(doc), bad) {
				t.Errorf("%s: the document holds %q", name, bad)
			}
		}
	}
}

// documents are the constants that may be sent.
var documents = map[string]bool{"nrqlDocument": true, "entityDocument": true}

// selectorCounts are the selectors the package holds a fixed number of times:
// one way out, taken twice, one look at the key and one use of it.
var selectorCounts = map[string]int{
	"send": 2, "NewRequestWithContext": 1, "Do": 1, "NewRequest": 0, "RoundTrip": 0,
	"Reveal": 1, "key": 1,
}

// sourceProblems returns how files break the rule that only the two
// constants, unchanged, are sent (ADR 0022 decision 2), and what is in
// selectorCounts.
func sourceProblems(fset *token.FileSet, files []*ast.File) []string {
	var out []string
	allowed := make(map[*ast.Ident]bool)
	declared := make(map[string]int)
	count := make(map[string]int)
	inspect := func(visit func(ast.Node)) {
		for _, f := range files {
			ast.Inspect(f, func(n ast.Node) bool {
				visit(n)
				return true
			})
		}
	}
	inspect(func(n ast.Node) {
		switch n := n.(type) {
		case *ast.GenDecl:
			if n.Tok != token.CONST {
				return
			}
			for _, s := range n.Specs {
				spec, ok := s.(*ast.ValueSpec)
				if !ok || len(spec.Names) != 1 || len(spec.Values) != 1 {
					continue
				}
				if _, literal := spec.Values[0].(*ast.BasicLit); literal && documents[spec.Names[0].Name] {
					allowed[spec.Names[0]] = true
					declared[spec.Names[0].Name]++
				}
			}
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "send" {
				return
			}
			if len(n.Args) == 3 {
				if id, ok := n.Args[1].(*ast.Ident); ok && documents[id.Name] {
					allowed[id] = true
					return
				}
			}
			out = append(out, fset.Position(n.Pos()).String()+": send without one of the constants as its document")
		}
	})
	inspect(func(n ast.Node) {
		switch n := n.(type) {
		case *ast.Ident:
			if documents[n.Name] && !allowed[n] {
				out = append(out, fset.Position(n.Pos()).String()+": "+n.Name+" is used other than as the document of send")
			}
		case *ast.SelectorExpr:
			count[n.Sel.Name]++
		}
	})
	for name := range documents {
		if declared[name] != 1 {
			out = append(out, fmt.Sprintf("%s is declared as a literal constant %d times, want 1", name, declared[name]))
		}
	}
	for name, want := range selectorCounts {
		if count[name] != want {
			out = append(out, fmt.Sprintf("%s is used %d times, want %d", name, count[name], want))
		}
	}
	return out
}

// parseSource parses the package's non-test files, with extra as one more
// file when it is not empty.
func parseSource(t *testing.T, extra string) (*token.FileSet, []*ast.File) {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read the package: %v", err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	add := func(name string, src any) {
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, f)
	}
	for _, e := range entries {
		if name := e.Name(); strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			add(name, nil)
		}
	}
	if len(files) != 3 {
		t.Fatalf("parsed %d files, want client.go, decode.go and doc.go", len(files))
	}
	if extra != "" {
		add("extra.go", "package nerdgraph\n"+extra)
	}
	return fset, files
}

func TestSourceSendsOnlyTheConstants(t *testing.T) {
	if got := sourceProblems(parseSource(t, "")); len(got) != 0 {
		t.Fatalf("problems:\n%s", strings.Join(got, "\n"))
	}
	for name, extra := range map[string]string{
		"joined":       `var d = nrqlDocument + " x"`,
		"formatted":    `func f(c *Client) { fmt.Sprintf(nrqlDocument, 1) }`,
		"copied":       `const d = entityDocument`,
		"shadowed":     `func f(c *Client) { nrqlDocument := "x"; _ = nrqlDocument }`,
		"other text":   `func f(c *Client) { c.send(nil, "mutation { x }", nil) }`,
		"joined send":  `func f(c *Client) { c.send(nil, nrqlDocument+"x", nil) }`,
		"third send":   `func f(c *Client) { c.send(nil, nrqlDocument, nil) }`,
		"method value": `func f(c *Client) { g := c.send; g(nil, "x", nil) }`,
		"own request":  `func f(c *Client) { http.NewRequestWithContext(nil, "", "", nil) }`,
		"old request":  `func f() { http.NewRequest("", "", nil) }`,
		"transport":    `func f(c *Client) { c.client.Transport.RoundTrip(nil) }`,
		"key read":     `func f(c *Client) { _ = *c.key }`,
		"second key":   `func f(o Options) string { return o.Key.Reveal() }`,
	} {
		if got := sourceProblems(parseSource(t, extra)); len(got) == 0 {
			t.Errorf("%s: no problem found", name)
		}
	}
}
