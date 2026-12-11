package httpapi_test

import (
	"encoding/json"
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
	"github.com/daniel-vuky/ops-copilot/internal/serverconfig"
	"github.com/daniel-vuky/ops-copilot/internal/serverconfig/adapters/httpapi"
)

// apiMux is the APIMux of these tests: a plain mux, as the inner mux behind
// the /api guard.
type apiMux struct{ mux *http.ServeMux }

func (m apiMux) HandleAPI(pattern string, h http.Handler) { m.mux.Handle(pattern, h) }

// serve registers v and answers one request of method to the route.
func serve(t *testing.T, v serverconfig.View, method string) *httptest.ResponseRecorder {
	t.Helper()
	m := apiMux{mux: http.NewServeMux()}
	httpapi.Register(m, v)
	rec := httptest.NewRecorder()
	m.mux.ServeHTTP(rec, httptest.NewRequest(method, "/api/settings/server", nil))
	return rec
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
}

// rowMembers are the JSON members of the answer, exactly: those of
// rowFields, sorted.
var rowMembers = func() []string {
	var members []string
	for _, r := range rowFields {
		members = append(members, r.member)
	}
	slices.Sort(members)
	return members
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

	rec := serve(t, serverconfig.FromConfig(cfg), http.MethodGet)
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
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %q: %v", body, err)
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
	rec := serve(t, serverconfig.FromConfig(config.Config{}), http.MethodGet)
	want := `{"allowed_people":0,"allowed_domains":[],"admins":[]}`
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
	want := `{"allowed_people":2,"allowed_domains":[],"admins":[]}`
	if got := rec.Body.String(); got != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestOnlyGetAndHeadAreServed(t *testing.T) {
	v := serverconfig.FromConfig(config.Config{AllowedEmails: []string{"a@example.com"}})
	if rec := serve(t, v, http.MethodHead); rec.Code != http.StatusOK {
		t.Errorf("HEAD status %d, want 200", rec.Code)
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if rec := serve(t, v, m); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s status %d, want 405", m, rec.Code)
		}
	}
}
