package nrtools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// The texts of the lookups, written out (ADR 0022 decision 4).
const (
	wantDeploymentsHead = "SELECT timestamp, eventType() AS 'event_type', entity.guid, entity.name, version, commit, " +
		"description, shortDescription, changelog, deepLink, deploymentType FROM ChangeTrackingEvent, Deployment " +
		"WHERE (eventType() = 'Deployment' OR (eventType() = 'ChangeTrackingEvent' AND category = 'Deployment'))"
	wantIncidentsHead = "SELECT timestamp, event, incidentId, title, priority, conditionName, conditionId, policyName, " +
		"policyId, entity.guid, entity.name, entity.type, targetName, nrqlQuery, operator, threshold, " +
		"thresholdDuration, thresholdOccurrences, evaluationType, openTime, closeTime, closeCause, muted, " +
		"description FROM NrAiIncident"
)

// wantTimes is the end of a lookup's NRQL for a span.
func wantTimes(since, until time.Time) string {
	return fmt.Sprintf(" SINCE %d UNTIL %d LIMIT 100", since.UnixMilli(), until.UnixMilli())
}

func TestEntitySearchText(t *testing.T) {
	tests := []struct {
		name string
		in   EntitiesInput
		want string
	}{
		{"name", EntitiesInput{Name: ptr("checkout api")}, "accountId = 4182736 AND name LIKE 'checkout api'"},
		{"name in another script", EntitiesInput{Name: ptr("thử-%;--")}, "accountId = 4182736 AND name LIKE 'thử-%;--'"},
		{"longest name", EntitiesInput{Name: ptr(strings.Repeat("a", 200))},
			"accountId = 4182736 AND name LIKE '" + strings.Repeat("a", 200) + "'"},
		{"guid", EntitiesInput{GUID: ptr(testGUID)}, "accountId = 4182736 AND id = '" + testGUID + "'"},
		{"guid of every kind of character", EntitiesInput{GUID: ptr("aZ09+/=_-")}, "accountId = 4182736 AND id = 'aZ09+/=_-'"},
		{"longest guid", EntitiesInput{GUID: ptr(strings.Repeat("a", 512))},
			"accountId = 4182736 AND id = '" + strings.Repeat("a", 512) + "'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			raw, err := newTestTools(api).Entities(context.Background(), tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(api.searches, []string{tt.want}) || len(api.queries) != 0 {
				t.Errorf("searches = %q, queries = %q, want %q", api.searches, api.queries, tt.want)
			}
			if want := `{"row_count":0,"offset":0,"rows":[]}`; string(raw) != want {
				t.Errorf("answer = %s, want %s", raw, want)
			}
		})
	}
}

func TestDeploymentsNRQL(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		in   DeploymentsInput
		want string
	}{
		{"nothing given", DeploymentsInput{}, wantDeploymentsHead + wantTimes(testNow.Add(-24*time.Hour), testNow)},
		{"all given", DeploymentsInput{EntityGUID: ptr(testGUID), Since: ptr("2026-12-01T00:00:00Z"), Until: ptr("2026-12-02T07:00:00+07:00")},
			wantDeploymentsHead + " AND entity.guid = '" + testGUID + "'" + wantTimes(since, until)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			if _, err := newTestTools(api).Deployments(context.Background(), tt.in); err != nil {
				t.Fatal(err)
			}
			wantQuery(t, api, tt.want)
		})
	}
}

func TestIncidentsNRQL(t *testing.T) {
	times := wantTimes(testNow.Add(-24*time.Hour), testNow)
	tests := []struct {
		name string
		in   IncidentsInput
		want string
	}{
		{"nothing given", IncidentsInput{}, wantIncidentsHead + times},
		{"entity", IncidentsInput{EntityGUID: ptr(testGUID)},
			wantIncidentsHead + " WHERE entity.guid = '" + testGUID + "'" + times},
		{"incident", IncidentsInput{IncidentID: ptr("0a1B-2c")}, wantIncidentsHead + " WHERE incidentId = '0a1B-2c'" + times},
		{"longest incident id", IncidentsInput{IncidentID: ptr(strings.Repeat("7", 64))},
			wantIncidentsHead + " WHERE incidentId = '" + strings.Repeat("7", 64) + "'" + times},
		{"both", IncidentsInput{EntityGUID: ptr(testGUID), IncidentID: ptr("42")},
			wantIncidentsHead + " WHERE entity.guid = '" + testGUID + "' AND incidentId = '42'" + times},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			if _, err := newTestTools(api).Incidents(context.Background(), tt.in); err != nil {
				t.Fatal(err)
			}
			wantQuery(t, api, tt.want)
		})
	}
}

// wantQuery checks the one query sent, and that it is one prepareNRQL would
// send as it is.
func wantQuery(t *testing.T, api *fakeAPI, want string) {
	t.Helper()
	if len(api.queries) != 1 || len(api.searches) != 0 {
		t.Fatalf("%d queries and %d searches, want one query", len(api.queries), len(api.searches))
	}
	if api.queries[0] != want {
		t.Errorf("query = %s\nwant    %s", api.queries[0], want)
	}
	if strings.ContainsAny(api.queries[0], "\r\n") {
		t.Error("the query has more than one line")
	}
	if q, err := prepareNRQL(api.queries[0]); err != nil || q.text != api.queries[0] || q.limitAdded {
		t.Errorf("prepareNRQL changes or refuses the query: %+v, %v", q, err)
	}
}

func TestLookupTimes(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	tests := []struct {
		name         string
		since, until *string
		from, to     string // as the answer repeats them
	}{
		{"none", nil, nil, "2026-12-15T10:30:00.123Z", "2026-12-16T10:30:00.123Z"},
		{"until alone", nil, ptr("2026-11-05T09:00:00+07:00"), "2026-11-04T02:00:00Z", "2026-11-05T02:00:00Z"},
		{"since alone", ptr("2026-12-16T00:00:00Z"), nil, "2026-12-16T00:00:00Z", "2026-12-16T10:30:00.123Z"},
		{"both", ptr("2026-12-01T00:00:00.5Z"), ptr("2026-12-01T00:00:01.0019Z"), "2026-12-01T00:00:00.5Z", "2026-12-01T00:00:01.001Z"},
		{"31 days", ptr("2026-10-01T00:00:00Z"), ptr("2026-11-01T00:00:00Z"), "2026-10-01T00:00:00Z", "2026-11-01T00:00:00Z"},
		{"before 1970", ptr("1969-12-31T00:00:00Z"), ptr("1969-12-31T12:00:00Z"), "1969-12-31T00:00:00Z", "1969-12-31T12:00:00Z"},
		{"from the epoch", ptr("1970-01-01T00:00:00Z"), ptr("1970-01-02T00:00:00Z"), "1970-01-01T00:00:00Z", "1970-01-02T00:00:00Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			tools := newTestTools(api)
			raw, err := tools.Deployments(context.Background(), DeploymentsInput{Since: tt.since, Until: tt.until})
			first := mustAnswer(t, raw, err)
			if first.Since == nil || first.Until == nil || *first.Since != tt.from || *first.Until != tt.to {
				t.Fatalf("answer = %s, want the times %s and %s", raw, tt.from, tt.to)
			}
			wantQuery(t, api, wantDeploymentsHead+wantTimes(at(tt.from), at(tt.to)))

			// The times of the answer, asked again later, are the same question.
			tools.clock = fixedClock(testNow.Add(time.Hour))
			if _, err := tools.Deployments(context.Background(), DeploymentsInput{Since: first.Since, Until: first.Until}); err != nil {
				t.Fatal(err)
			}
			if api.queries[0] != api.queries[1] {
				t.Errorf("asked again: %s\nbefore:      %s", api.queries[1], api.queries[0])
			}
			raw, err = tools.Incidents(context.Background(), IncidentsInput{Since: tt.since, Until: ptr(tt.to)})
			if doc := mustAnswer(t, raw, err); *doc.Since != tt.from || *doc.Until != tt.to {
				t.Errorf("incidents answer the times %s and %s", *doc.Since, *doc.Until)
			}
		})
	}
}

// TestRefusedInputs checks every input that is refused: no request, a fixed
// text, and nothing of the value in it.
func TestRefusedInputs(t *testing.T) {
	entities := func(in EntitiesInput) func(*Tools) (json.RawMessage, error) {
		return func(tl *Tools) (json.RawMessage, error) { return tl.Entities(context.Background(), in) }
	}
	deployments := func(in DeploymentsInput) func(*Tools) (json.RawMessage, error) {
		return func(tl *Tools) (json.RawMessage, error) { return tl.Deployments(context.Background(), in) }
	}
	incidents := func(in IncidentsInput) func(*Tools) (json.RawMessage, error) {
		return func(tl *Tools) (json.RawMessage, error) { return tl.Incidents(context.Background(), in) }
	}
	type refused struct {
		name string
		call func(*Tools) (json.RawMessage, error)
		text string
	}
	tests := []refused{
		{"neither name nor guid", entities(EntitiesInput{}), textNameOrGUID},
		{"name and guid", entities(EntitiesInput{Name: ptr("zebra"), GUID: ptr("zebra")}), textNameOrGUID},
		{"empty name", entities(EntitiesInput{Name: ptr("")}), textBadName},
		{"blank name", entities(EntitiesInput{Name: ptr("   ")}), textBadName},
		{"long name", entities(EntitiesInput{Name: ptr(strings.Repeat("a", 201))}), textBadName},
		{"long name in bytes", entities(EntitiesInput{Name: ptr(strings.Repeat("é", 101))}), textBadName},
		{"name of invalid UTF-8", entities(EntitiesInput{Name: ptr("zebra\xff")}), textBadName},
		{"empty guid", entities(EntitiesInput{GUID: ptr("")}), textBadGUID},
		{"guid with a quote", entities(EntitiesInput{GUID: ptr("zebra'")}), textBadGUID},
		{"guid with a line end", entities(EntitiesInput{GUID: ptr("zebra\n")}), textBadGUID},
		{"long guid", entities(EntitiesInput{GUID: ptr(strings.Repeat("a", 513))}), textBadGUID},
		{"entities offset", entities(EntitiesInput{Name: ptr("zebra"), Offset: ptr(-1)}), textBadOffset},

		{"deployments guid", deployments(DeploymentsInput{EntityGUID: ptr("zebra' OR '1'='1")}), textBadGUID},
		{"deployments empty guid", deployments(DeploymentsInput{EntityGUID: ptr("")}), textBadGUID},
		{"deployments offset", deployments(DeploymentsInput{Offset: ptr(-1)}), textBadOffset},
		{"deployments time", deployments(DeploymentsInput{Since: ptr("zebra")}), textBadTime},

		{"incidents guid", incidents(IncidentsInput{EntityGUID: ptr("zebra'")}), textBadGUID},
		{"incident id with a blank", incidents(IncidentsInput{IncidentID: ptr("zebra 1")}), textBadIncidentID},
		{"incident id with a quote", incidents(IncidentsInput{IncidentID: ptr("zebra'")}), textBadIncidentID},
		{"empty incident id", incidents(IncidentsInput{IncidentID: ptr("")}), textBadIncidentID},
		{"long incident id", incidents(IncidentsInput{IncidentID: ptr(strings.Repeat("7", 65))}), textBadIncidentID},
		{"incidents offset", incidents(IncidentsInput{Offset: ptr(-9)}), textBadOffset},
	}
	for _, c := range []string{"'", `"`, "`", `\`, "\x00", "\t", "\n", "\x7f", "\u0085"} {
		tests = append(tests, refused{fmt.Sprintf("name with %q", c), entities(EntitiesInput{Name: ptr("zebra" + c + "x")}), textBadName})
	}
	for _, s := range []string{"", "yesterday", "1765881000000", "2026-12-16", "2026-12-16T10:00:00", "2026-12-16 10:00:00Z",
		"2026-12-16T1:00:00Z", "2026-12-16T10:00:00,5Z", "2026-13-01T00:00:00Z", "2026-12-16T10:00:00Z' OR"} {
		tests = append(tests,
			refused{fmt.Sprintf("since %q", s), incidents(IncidentsInput{Since: ptr(s)}), textBadTime},
			refused{fmt.Sprintf("until %q", s), incidents(IncidentsInput{Until: ptr(s)}), textBadTime})
	}
	for _, span := range []struct {
		name         string
		since, until *string
		text         string
	}{
		{"since after until", ptr("2026-12-02T00:00:00Z"), ptr("2026-12-01T00:00:00Z"), textTimeOrder},
		{"since is until", ptr("2026-12-01T00:00:00Z"), ptr("2026-12-01T07:00:00+07:00"), textTimeOrder},
		{"same millisecond", ptr("2026-12-01T00:00:00.0001Z"), ptr("2026-12-01T00:00:00.0009Z"), textTimeOrder},
		{"since after now", ptr("2026-12-17T00:00:00Z"), nil, textTimeOrder},
		{"over 31 days", ptr("2026-10-01T00:00:00Z"), ptr("2026-11-01T00:00:00.001Z"), textTimeSpan},
		{"over 31 days before now", ptr("2026-11-01T00:00:00Z"), nil, textTimeSpan},
	} {
		tests = append(tests, refused{span.name, deployments(DeploymentsInput{Since: span.since, Until: span.until}), span.text})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{}
			raw, err := tt.call(newTestTools(api))
			wantUserError(t, raw, err, tt.text)
			if api.calls() != 0 {
				t.Errorf("%d requests, want none", api.calls())
			}
			if strings.Contains(err.Error(), "zebra") {
				t.Errorf("the text repeats the value: %q", err)
			}
		})
	}
}

func TestEntityRows(t *testing.T) {
	api := &fakeAPI{page: EntityPage{Count: 4, Entities: []Entity{
		{GUID: testGUID, Name: `che"ckout`, EntityType: "APM_APPLICATION_ENTITY", Domain: "APM", Type: "APPLICATION",
			AlertSeverity: "CRITICAL", AccountID: testAccount, Reporting: ptr(true)},
		{GUID: "other", Name: "zebra", AccountID: testAccount + 1, Reporting: ptr(true)},
		{Name: "password=" + testPassword, AccountID: testAccount, Reporting: ptr(false)},
		{GUID: "unknown account", Name: "zebra"},
	}}}
	raw, err := newTestTools(api).Entities(context.Background(), EntitiesInput{Name: ptr("check")})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"row_count":2,"offset":0,"rows":[{"guid":"` + testGUID + `","name":"che\"ckout",` +
		`"entity_type":"APM_APPLICATION_ENTITY","domain":"APM","type":"APPLICATION","reporting":true,` +
		`"alert_severity":"CRITICAL"},{"name":"password=[REDACTED:secret]","reporting":false}]}`
	if string(raw) != want {
		t.Errorf("answer = %s\nwant     %s", raw, want)
	}
	if again := filterAgain(t, raw); again != want {
		t.Errorf("filtered again = %s", again)
	}
}

func TestEntitiesOfOtherAccountsTakeNoOffset(t *testing.T) {
	api := &fakeAPI{page: EntityPage{Entities: []Entity{
		{Name: "a", AccountID: testAccount}, {Name: "x", AccountID: 1}, {Name: "b", AccountID: testAccount}}}}
	raw, err := newTestTools(api).Entities(context.Background(), EntitiesInput{Name: ptr("a"), Offset: ptr(1)})
	if want := `{"row_count":2,"offset":1,"rows":[{"name":"b"}]}`; err != nil || string(raw) != want {
		t.Errorf("answer = %s, %v, want %s", raw, err, want)
	}
}

func TestMoreMayExist(t *testing.T) {
	for count, want := range map[int][]string{200: nil, 201: {noteManyEntities}} {
		api := &fakeAPI{page: EntityPage{Count: count}}
		raw, err := newTestTools(api).Entities(context.Background(), EntitiesInput{Name: ptr("a")})
		if doc := mustAnswer(t, raw, err); !slices.Equal(doc.Notes, want) {
			t.Errorf("%d matches: notes = %q, want %q", count, doc.Notes, want)
		}
	}
	for count, want := range map[int][]string{99: nil, 100: {noteManyRows}} {
		api := &fakeAPI{result: NRQLResult{Rows: rawRows(slices.Repeat([]string{`{}`}, count)...)}}
		tools := newTestTools(api)
		raw, err := tools.Deployments(context.Background(), DeploymentsInput{})
		if doc := mustAnswer(t, raw, err); !slices.Equal(doc.Notes, want) || *doc.RowCount != count {
			t.Errorf("%d deployments: notes = %q, want %q", count, doc.Notes, want)
		}
		raw, err = tools.Incidents(context.Background(), IncidentsInput{Offset: ptr(98)})
		if doc := mustAnswer(t, raw, err); !slices.Equal(doc.Notes, want) || len(doc.Rows) != count-98 {
			t.Errorf("%d incidents: notes = %q, want %q", count, doc.Notes, want)
		}
	}
}

// TestLookupRowsKeepIdentifiers checks that the AS of the binary's own
// template does not switch the exemption off, and that the span comes from
// the input and New Relic's messages are left out.
func TestLookupRowsKeepIdentifiers(t *testing.T) {
	api := &fakeAPI{result: NRQLResult{
		Rows:     rawRows(`{"entity.guid":"` + testGUID + `","changelog":"` + testRandom + `"}`),
		Messages: []string{"zebra"}, Begin: 1, End: 2,
	}}
	tools := newTestTools(api)
	const want = `{"since":"2026-12-15T10:30:00.123Z","until":"2026-12-16T10:30:00.123Z","row_count":1,"offset":0,` +
		`"rows":[{"entity.guid":"` + testGUID + `","changelog":"[REDACTED:high_entropy]"}]}`
	raw, err := tools.Deployments(context.Background(), DeploymentsInput{})
	if err != nil || string(raw) != want {
		t.Errorf("deployments = %s, %v\nwant          %s", raw, err, want)
	}
	raw, err = tools.Incidents(context.Background(), IncidentsInput{})
	if err != nil || string(raw) != want {
		t.Errorf("incidents = %s, %v\nwant        %s", raw, err, want)
	}
}
