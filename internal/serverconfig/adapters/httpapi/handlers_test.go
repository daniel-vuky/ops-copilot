package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/serverconfig"
	"github.com/daniel-vuky/ops-copilot/internal/serverconfig/adapters/httpapi"
)

// apiMux is the APIMux of these tests: a plain mux, as the inner mux behind
// the /api guard.
type apiMux struct{ mux *http.ServeMux }

func (m apiMux) HandleAPI(pattern string, h http.Handler) { m.mux.Handle(pattern, h) }

// testTZ is the DISPLAY_TZ of the tests that do not use a sentinel.
const testTZ = "Asia/Ho_Chi_Minh"

// testMaxWaiting is the waiting bound the tests pass to FromConfig beside
// the configuration, as cmd/ops-copilot passes investigations.MaxWaitingRuns.
const testMaxWaiting = 20

// testInvestigator is the investigator the tests that are not about its row
// pass to FromConfig: none, which the answer shows as off.
var testInvestigator = serverconfig.Investigator{}

// emptyInvestigationRows are the Investigator, Model, Budget per run and
// Concurrency members of the answer for testInvestigator, an empty
// config.Config and testMaxWaiting.
const emptyInvestigationRows = `"investigator":{"mode":"off","cli_version":null},` +
	`"model":"","budget":{"tokens":0,"turns":0,"minutes":0},` +
	`"concurrency":{"running":0,"waiting":20},`

// lastFetched is the last Zero Wire fetch the fake port reports.
var lastFetched = time.Date(2026, 12, 10, 23, 0, 7, 0, time.UTC)

// fakeStatus is the serverconfig.ZeroWireStatus port: it answers at, ok
// and err, and counts its calls.
type fakeStatus struct {
	at    time.Time
	ok    bool
	err   error
	calls int
}

func (f *fakeStatus) LastFetched(context.Context) (time.Time, bool, error) {
	f.calls++
	return f.at, f.ok, f.err
}

// serve registers v with no Zero Wire port and testTZ and answers one
// request of method to the route.
func serve(t *testing.T, v serverconfig.View, method string) *httptest.ResponseRecorder {
	t.Helper()
	rec, _ := serveWith(t, v, nil, testTZ, method)
	return rec
}

// serveWith registers v, zw and displayTZ and answers one request of method
// to the route, with a request logger in the context as the router puts
// it there; it returns the answer and what was logged.
func serveWith(t *testing.T, v serverconfig.View, zw serverconfig.ZeroWireStatus, displayTZ, method string) (
	*httptest.ResponseRecorder, string,
) {
	t.Helper()
	m := apiMux{mux: http.NewServeMux()}
	httpapi.Register(m, v, zw, displayTZ)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	req := httptest.NewRequest(method, "/api/settings/server", nil)
	req = req.WithContext(logging.WithLogger(req.Context(), logger))
	rec := httptest.NewRecorder()
	m.mux.ServeHTTP(rec, req)
	return rec, logs.String()
}

// row is one row of the view: the JSON member it feeds, and whether the
// answer shows the field's values as they are. A row that shows a
// derivation (a count, whether a credential is set) is not verbatim, so its
// raw values stay under the leak check.
type row struct {
	member   string
	verbatim bool
}

// rowFields are the config.Config fields that are rows of the view (ADR
// 0019 decision 4). A ticket that adds a row adds its field here, with
// verbatim false unless the answer shows the value itself.
var rowFields = map[string]row{
	"AllowedEmails":  {member: "allowed_people", verbatim: false},
	"AllowedDomains": {member: "allowed_domains", verbatim: true},
	"AdminEmails":    {member: "admins", verbatim: true},
	// The Investigator row shows the mode the runs have, passed to
	// FromConfig, and never INVESTIGATOR itself (ADR 0029 decision 13). The
	// CLI version is a build constant, not a field.
	"Investigator": {member: "investigator", verbatim: false},
	// The Company MCP row says whether the token is set and counts the
	// tools; it shows neither value (ADR 0023 decision 10).
	"CompanyMCPToken": {member: "company_mcp", verbatim: false},
	"CompanyMCPTools": {member: "company_mcp", verbatim: false},
	"ZeroWireEnabled": {member: "zero_wire", verbatim: true},
	// The Model, Budget per run and Concurrency rows show their values as
	// they are (ADR 0024 decision 15). The waiting bound is a build
	// constant, not a field.
	"Model":                    {member: "model", verbatim: true},
	"InvestigationMaxTokens":   {member: "budget", verbatim: true},
	"InvestigationMaxTurns":    {member: "budget", verbatim: true},
	"InvestigationMaxMinutes":  {member: "budget", verbatim: true},
	"InvestigationConcurrency": {member: "concurrency", verbatim: true},
	// DisplayTZ is the expected member of ADR 0019 decision 2, added with
	// the first row that holds a time (ADR 0020 decision 22).
	"DisplayTZ": {member: "display_tz", verbatim: true},
}

// rowMembers are the JSON members of the answer, exactly: those of
// rowFields, sorted, each once: a row may show more than one field.
var rowMembers = func() []string {
	var members []string
	for _, r := range rowFields {
		members = append(members, r.member)
	}
	slices.Sort(members)
	return slices.Compact(members)
}()

var (
	secretType   = reflect.TypeFor[config.Secret]()
	locationType = reflect.TypeFor[*time.Location]()
	levelType    = reflect.TypeFor[slog.Level]()
)

// sentinelConfig fills every field of config.Config by reflection with a
// distinct sentinel and returns the config and the sentinels of each field
// by name. Strings are ASCII letters and digits only, so JSON escaping
// cannot hide one; numbers have at least 7 digits; a bool is true and has
// no sentinel (ADR 0020 decision 22). A field of a kind it does not know
// fails the test, so a new field is never left out.
func sentinelConfig(t *testing.T) (config.Config, map[string][]string) {
	t.Helper()
	var cfg config.Config
	v := reflect.ValueOf(&cfg).Elem()
	typ := v.Type()
	sentinels := make(map[string][]string, typ.NumField())
	for i := range typ.NumField() {
		f := typ.Field(i)
		fv := v.Field(i)
		s := fmt.Sprintf("Snt%02dq%sZx", i, strings.ToLower(f.Name))
		n := int64(7300001 + i*1013)
		switch {
		case f.Type == secretType:
			fv.Set(reflect.ValueOf(config.NewSecret(s)))
			sentinels[f.Name] = []string{s}
		case f.Type == locationType:
			fv.Set(reflect.ValueOf(time.FixedZone(s, 0)))
			sentinels[f.Name] = []string{s}
		case f.Type == levelType:
			// A level prints as a number or as its name ("ERROR+<n-8>").
			fv.SetInt(n)
			sentinels[f.Name] = []string{strconv.FormatInt(n, 10), slog.Level(n).String()}
		case f.Type.Kind() == reflect.Int, f.Type.Kind() == reflect.Int64:
			fv.SetInt(n)
			sentinels[f.Name] = []string{strconv.FormatInt(n, 10)}
		case f.Type.Kind() == reflect.String:
			fv.SetString(s)
			sentinels[f.Name] = []string{s}
		case f.Type.Kind() == reflect.Bool:
			// A bool has no value to spot in the answer: it is filled
			// true and carries no sentinel; a row test asserts its row
			// for both values (ADR 0020 decision 22, amending 0019
			// decision 4).
			fv.SetBool(true)
			sentinels[f.Name] = nil
		case f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.String:
			list := []string{s + "a0", s + "b1", s + "c2"}
			fv.Set(reflect.ValueOf(list))
			sentinels[f.Name] = list
		default:
			t.Fatalf("config.Config.%s has type %s, which this test does not know how to fill: "+
				"add a case so its value is checked against the answer (ADR 0019 decision 4)", f.Name, f.Type)
		}
	}
	for name := range rowFields {
		if _, ok := sentinels[name]; !ok {
			t.Fatalf("row field %s is not a field of config.Config", name)
		}
	}
	return cfg, sentinels
}

// TestAnswerHoldsOnlyTheRows is the test of ADR 0019 decision 4: no value
// of config.Config but the rows reaches the answer.
func TestAnswerHoldsOnlyTheRows(t *testing.T) {
	cfg, sentinels := sentinelConfig(t)
	// The admins are a subset of the allowed emails (ADR 0002 §1); the
	// other allowed emails must not appear.
	cfg.AdminEmails = []string{cfg.AllowedEmails[0]}
	sentinels["AdminEmails"] = cfg.AdminEmails

	zw := &fakeStatus{at: lastFetched, ok: true}
	inv := serverconfig.Investigator{Mode: "cli", CLIVersion: "2.1.326"}
	rec, _ := serveWith(t, serverconfig.FromConfig(cfg, testMaxWaiting, inv), zw, cfg.DisplayTZ, http.MethodGet)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200; body %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()

	var members map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &members); err != nil {
		t.Fatalf("body %q is not one JSON object: %v", body, err)
	}
	var got []string
	for k := range members {
		got = append(got, k)
	}
	slices.Sort(got)
	if !slices.Equal(got, rowMembers) {
		t.Errorf("members = %q, want exactly %q", got, rowMembers)
	}

	var answer struct {
		AllowedPeople  int      `json:"allowed_people"`
		AllowedDomains []string `json:"allowed_domains"`
		Admins         []string `json:"admins"`
		Investigator   struct {
			Mode       string  `json:"mode"`
			CLIVersion *string `json:"cli_version"`
		} `json:"investigator"`
		Model  string `json:"model"`
		Budget struct {
			Tokens  int64 `json:"tokens"`
			Turns   int   `json:"turns"`
			Minutes int   `json:"minutes"`
		} `json:"budget"`
		Concurrency struct {
			Running int `json:"running"`
			Waiting int `json:"waiting"`
		} `json:"concurrency"`
		CompanyMCP struct {
			TokenSet     bool `json:"token_set"`
			AllowedTools int  `json:"allowed_tools"`
		} `json:"company_mcp"`
		ZeroWire struct {
			Enabled       bool    `json:"enabled"`
			LastFetchedAt *string `json:"last_fetched_at"`
		} `json:"zero_wire"`
		DisplayTZ string `json:"display_tz"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	// ZeroWireEnabled is filled true (ADR 0020 decision 22); its row for
	// false is TestZeroWireRow's.
	if !answer.ZeroWire.Enabled || answer.ZeroWire.LastFetchedAt == nil ||
		*answer.ZeroWire.LastFetchedAt != "2026-12-10T23:00:07Z" {
		t.Errorf("zero_wire = %+v, want enabled and last fetched 2026-12-10T23:00:07Z", answer.ZeroWire)
	}
	if !answer.CompanyMCP.TokenSet || answer.CompanyMCP.AllowedTools != len(cfg.CompanyMCPTools) {
		t.Errorf("company_mcp = %+v, want token set and %d tools", answer.CompanyMCP, len(cfg.CompanyMCPTools))
	}
	if answer.Investigator.Mode != inv.Mode || answer.Investigator.CLIVersion == nil ||
		*answer.Investigator.CLIVersion != inv.CLIVersion {
		t.Errorf("investigator = %+v, want mode %s and version %s", answer.Investigator, inv.Mode, inv.CLIVersion)
	}
	if answer.Model != cfg.Model {
		t.Errorf("model = %q, want %q", answer.Model, cfg.Model)
	}
	if answer.Budget.Tokens != cfg.InvestigationMaxTokens || answer.Budget.Turns != cfg.InvestigationMaxTurns ||
		answer.Budget.Minutes != cfg.InvestigationMaxMinutes {
		t.Errorf("budget = %+v, want %d tokens, %d turns, %d min", answer.Budget,
			cfg.InvestigationMaxTokens, cfg.InvestigationMaxTurns, cfg.InvestigationMaxMinutes)
	}
	if answer.Concurrency.Running != cfg.InvestigationConcurrency || answer.Concurrency.Waiting != testMaxWaiting {
		t.Errorf("concurrency = %+v, want %d running, %d waiting", answer.Concurrency,
			cfg.InvestigationConcurrency, testMaxWaiting)
	}
	if answer.DisplayTZ != cfg.DisplayTZ {
		t.Errorf("display_tz = %q, want %q", answer.DisplayTZ, cfg.DisplayTZ)
	}
	if answer.AllowedPeople != len(cfg.AllowedEmails) {
		t.Errorf("allowed_people = %d, want %d", answer.AllowedPeople, len(cfg.AllowedEmails))
	}
	if !slices.Equal(answer.AllowedDomains, cfg.AllowedDomains) {
		t.Errorf("allowed_domains = %q, want %q", answer.AllowedDomains, cfg.AllowedDomains)
	}
	if !slices.Equal(answer.Admins, cfg.AdminEmails) {
		t.Errorf("admins = %q, want %q", answer.Admins, cfg.AdminEmails)
	}

	for name, values := range sentinels {
		if r, ok := rowFields[name]; ok && r.verbatim {
			continue
		}
		for _, s := range values {
			// The admins are shown as the admins row (ADR 0019 decision 2).
			if name == "AllowedEmails" && slices.Contains(cfg.AdminEmails, s) {
				continue
			}
			if strings.Contains(body, s) {
				t.Errorf("the answer holds the value of config.Config.%s (%s): %s", name, s, body)
			}
		}
	}
}

func TestEmptyListsAreEmptyArrays(t *testing.T) {
	rec := serve(t, serverconfig.FromConfig(config.Config{}, testMaxWaiting, testInvestigator), http.MethodGet)
	want := `{"allowed_people":0,"allowed_domains":[],"admins":[],` + emptyInvestigationRows +
		`"company_mcp":{"token_set":false,"allowed_tools":0},` +
		`"zero_wire":{"enabled":false,"last_fetched_at":null},"display_tz":"Asia/Ho_Chi_Minh"}`
	if got := rec.Body.String(); got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
}

func TestNilViewListsAreEmptyArrays(t *testing.T) {
	rec := serve(t, serverconfig.View{AllowedPeople: 2}, http.MethodGet)
	want := `{"allowed_people":2,"allowed_domains":[],"admins":[],` +
		`"investigator":{"mode":"off","cli_version":null},` +
		`"model":"","budget":{"tokens":0,"turns":0,"minutes":0},"concurrency":{"running":0,"waiting":0},` +
		`"company_mcp":{"token_set":false,"allowed_tools":0},` +
		`"zero_wire":{"enabled":false,"last_fetched_at":null},"display_tz":"Asia/Ho_Chi_Minh"}`
	if got := rec.Body.String(); got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestOnlyGetAndHeadAreServed(t *testing.T) {
	v := serverconfig.FromConfig(config.Config{AllowedEmails: []string{"a@example.com"}}, testMaxWaiting, testInvestigator)
	if rec := serve(t, v, http.MethodHead); rec.Code != http.StatusOK {
		t.Errorf("HEAD status %d, want 200", rec.Code)
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if rec := serve(t, v, m); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s status %d, want 405", m, rec.Code)
		}
	}
}

// TestCompanyMCPRow is the Company MCP row of ADR 0023 decision 10: whether
// the token is set and how many tools are allowed, before zero_wire. The
// whole answer is compared, so the URL, the repository argument, the token
// and the tool names are in no row.
func TestCompanyMCPRow(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.Config
		want string
	}{
		{"unset", config.Config{}, `{"token_set":false,"allowed_tools":0}`},
		{"no tools", config.Config{
			CompanyMCPURL:   "https://mcp.example.com/mcp",
			CompanyMCPToken: config.NewSecret(strings.Repeat("ab1", 8)),
		}, `{"token_set":true,"allowed_tools":0}`},
		{"two tools", config.Config{
			CompanyMCPURL:     "https://mcp.example.com/mcp",
			CompanyMCPToken:   config.NewSecret(strings.Repeat("ab1", 8)),
			CompanyMCPTools:   []string{"get_file", "list_commits"},
			CompanyMCPRepoArg: "repository",
		}, `{"token_set":true,"allowed_tools":2}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serve(t, serverconfig.FromConfig(tt.cfg, testMaxWaiting, testInvestigator), http.MethodGet)
			want := `{"allowed_people":0,"allowed_domains":[],"admins":[],` + emptyInvestigationRows +
				`"company_mcp":` + tt.want +
				`,"zero_wire":{"enabled":false,"last_fetched_at":null},"display_tz":"Asia/Ho_Chi_Minh"}`
			if rec.Code != http.StatusOK || rec.Body.String() != want {
				t.Errorf("status %d, body %s; want 200 %s", rec.Code, rec.Body, want)
			}
		})
	}
}

// TestInvestigationRows are the Model, Budget per run and Concurrency rows
// of ADR 0024 decision 15, after admins and before company_mcp, in the
// panel's order (ADR 0019 decision 1); waiting is the bound passed to
// FromConfig.
func TestInvestigationRows(t *testing.T) {
	cfg := config.Config{
		Investigator:             "cli",
		Model:                    "claude-opus-5-5",
		InvestigationMaxTokens:   200000,
		InvestigationMaxTurns:    30,
		InvestigationMaxMinutes:  10,
		InvestigationConcurrency: 2,
	}
	tests := []struct {
		name       string
		maxWaiting int
		wantWait   string
	}{
		{"the build constant", testMaxWaiting, "20"},
		{"another bound", 7, "7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serve(t, serverconfig.FromConfig(cfg, tt.maxWaiting, testInvestigator), http.MethodGet)
			want := `{"allowed_people":0,"allowed_domains":[],"admins":[],` +
				`"investigator":{"mode":"off","cli_version":null},"model":"claude-opus-5-5",` +
				`"budget":{"tokens":200000,"turns":30,"minutes":10},` +
				`"concurrency":{"running":2,"waiting":` + tt.wantWait + `},` +
				`"company_mcp":{"token_set":false,"allowed_tools":0},` +
				`"zero_wire":{"enabled":false,"last_fetched_at":null},"display_tz":"Asia/Ho_Chi_Minh"}`
			if rec.Code != http.StatusOK || rec.Body.String() != want {
				t.Errorf("status %d, body %s; want 200 %s", rec.Code, rec.Body, want)
			}
		})
	}
}

// TestInvestigatorRow is the Investigator row of ADR 0029 decision 13,
// between admins and model: both keys always, cli_version null in every mode
// but cli, and the mode passed to FromConfig, whatever INVESTIGATOR says.
func TestInvestigatorRow(t *testing.T) {
	tests := []struct {
		mode string
		want string
	}{
		{"cli", `{"mode":"cli","cli_version":"2.1.326"}`},
		{"api", `{"mode":"api","cli_version":null}`},
		{"off", `{"mode":"off","cli_version":null}`},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			inv := serverconfig.Investigator{Mode: tt.mode, CLIVersion: "2.1.326"}
			rec := serve(t, serverconfig.FromConfig(config.Config{Investigator: "cli"}, testMaxWaiting, inv), http.MethodGet)
			want := `"admins":[],"investigator":` + tt.want + `,"model":`
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("status %d, body %s; want 200 with %s", rec.Code, rec.Body, want)
			}
		})
	}
}

// TestInvestigatorRowOfAnyView: the row keeps to ADR 0029 decision 13 for a
// View that FromConfig did not build: no mode is off, and only cli has a
// version.
func TestInvestigatorRowOfAnyView(t *testing.T) {
	tests := []struct {
		name string
		inv  serverconfig.Investigator
		want string
	}{
		{"cli", serverconfig.Investigator{Mode: "cli", CLIVersion: "x"}, `{"mode":"cli","cli_version":"x"}`},
		{"cli, no version", serverconfig.Investigator{Mode: "cli"}, `{"mode":"cli","cli_version":null}`},
		{"api with a version", serverconfig.Investigator{Mode: "api", CLIVersion: "x"}, `{"mode":"api","cli_version":null}`},
		{"no mode, with a version", serverconfig.Investigator{CLIVersion: "x"}, `{"mode":"off","cli_version":null}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serve(t, serverconfig.View{Investigator: tt.inv}, http.MethodGet)
			want := `"admins":[],"investigator":` + tt.want + `,"model":`
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
				t.Errorf("status %d, body %s; want 200 with %s", rec.Code, rec.Body, want)
			}
		})
	}
}

// TestZeroWireRow is the Zero Wire row of ADR 0020 decision 21, for both
// values of the bool (decision 22): the port is read only when Zero Wire
// is on; last_fetched_at is null when off, never fetched, or with no port.
func TestZeroWireRow(t *testing.T) {
	const rest = `{"allowed_people":0,"allowed_domains":[],"admins":[],` + emptyInvestigationRows +
		`"company_mcp":{"token_set":false,"allowed_tools":0},"zero_wire":`
	tests := []struct {
		name      string
		enabled   bool
		port      *fakeStatus
		wantCalls int
		wantZW    string
	}{
		{"on, fetched", true, &fakeStatus{at: lastFetched, ok: true}, 1,
			`{"enabled":true,"last_fetched_at":"2026-12-10T23:00:07Z"}`},
		{"on, never fetched", true, &fakeStatus{}, 1, `{"enabled":true,"last_fetched_at":null}`},
		{"on, no port", true, nil, 0, `{"enabled":true,"last_fetched_at":null}`},
		{"off", false, &fakeStatus{at: lastFetched, ok: true}, 0, `{"enabled":false,"last_fetched_at":null}`},
		{"off, no port", false, nil, 0, `{"enabled":false,"last_fetched_at":null}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := serverconfig.FromConfig(config.Config{ZeroWireEnabled: tt.enabled}, testMaxWaiting, testInvestigator)
			if v.ZeroWireEnabled != tt.enabled {
				t.Fatalf("FromConfig: ZeroWireEnabled = %v, want %v", v.ZeroWireEnabled, tt.enabled)
			}
			// A nil *fakeStatus must reach Register as a nil interface,
			// as cmd/ops-copilot wires it.
			var zw serverconfig.ZeroWireStatus
			if tt.port != nil {
				zw = tt.port
			}
			rec, _ := serveWith(t, v, zw, testTZ, http.MethodGet)
			want := rest + tt.wantZW + `,"display_tz":"Asia/Ho_Chi_Minh"}`
			if rec.Code != http.StatusOK || rec.Body.String() != want {
				t.Errorf("status %d, body %s; want 200 %s", rec.Code, rec.Body, want)
			}
			if tt.port != nil && tt.port.calls != tt.wantCalls {
				t.Errorf("port called %d times, want %d", tt.port.calls, tt.wantCalls)
			}
		})
	}
}

// TestZeroWirePortError: a failing port answers 500 internal, with no
// partial answer, and its error is logged (ADR 0019 decision 1).
func TestZeroWirePortError(t *testing.T) {
	zw := &fakeStatus{err: errors.New("cve: last fetched: invented store failure")}
	v := serverconfig.FromConfig(config.Config{ZeroWireEnabled: true, AdminEmails: []string{"a@example.test"}}, testMaxWaiting, testInvestigator)
	rec, logs := serveWith(t, v, zw, testTZ, http.MethodGet)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, body %s; want 500", rec.Code, rec.Body)
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error.Code != "internal" {
		t.Errorf("body %s, want the internal error envelope", rec.Body)
	}
	if strings.Contains(rec.Body.String(), "a@example.test") {
		t.Errorf("the refusal holds a row: %s", rec.Body)
	}
	if !strings.Contains(logs, "invented store failure") || !strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("the port error is not logged at error: %q", logs)
	}
	if strings.Contains(logs, "/api/settings/server") {
		t.Errorf("the log holds the request path: %q", logs)
	}
}

// TestZeroWirePortErrorAfterClientLeft: a port error met after the client
// went away is logged at debug, not error, since it is not a fault of the
// server; the answer is still 500 internal.
func TestZeroWirePortErrorAfterClientLeft(t *testing.T) {
	zw := &fakeStatus{err: context.Canceled}
	m := apiMux{mux: http.NewServeMux()}
	httpapi.Register(m, serverconfig.FromConfig(config.Config{ZeroWireEnabled: true}, testMaxWaiting, testInvestigator), zw, testTZ)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx, cancel := context.WithCancel(logging.WithLogger(context.Background(), logger))
	cancel()
	rec := httptest.NewRecorder()
	m.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings/server", nil).WithContext(ctx))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status %d, want 500", rec.Code)
	}
	if !strings.Contains(logs.String(), `"level":"DEBUG"`) || strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Errorf("logs %q, want one debug line and no error line", logs.String())
	}
}
