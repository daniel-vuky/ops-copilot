package azure

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
)

// marker is planted in bad values; no error text may contain it.
const marker = "ZZMARKERZZ"

const fixtureID = "/subscriptions/00000000-0000-0000-0000-000000000000/providers/" +
	"Microsoft.AlertsManagement/alerts/6c1e9a4d-3b2f-4c8e-a7d6-5e4f3a2b1c0d"

var fixtures = []string{"fired.json", "resolved.json", "multi_target.json"}

func readFixture(tb testing.TB, name string) []byte {
	tb.Helper()
	b, err := fs.ReadFile(os.DirFS("testdata"), name)
	if err != nil {
		tb.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

// absentT marks a member that payload deletes.
type absentT struct{}

var absent = absentT{}

// payload returns a valid common-schema payload with the members in kv
// (key, value pairs) set, or deleted when the value is absent. The keys
// "schemaId" and "data" are top-level and data members; any other key is a
// member of data.essentials.
func payload(tb testing.TB, kv ...any) []byte {
	tb.Helper()
	essentials := map[string]any{
		"alertId":          "alert-1",
		"alertRule":        "Rule",
		"severity":         "Sev1",
		"monitorCondition": "Fired",
		"signalType":       "Metric",
		"alertTargetIDs":   []any{"/subscriptions/0000/resourceGroups/rg-1"},
	}
	data := map[string]any{"essentials": essentials, "alertContext": map[string]any{}}
	m := map[string]any{"schemaId": "azureMonitorCommonAlertSchema", "data": data}
	if len(kv)%2 != 0 {
		tb.Fatalf("payload: odd number of arguments")
	}
	for i := 0; i+1 < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			tb.Fatalf("payload: key %d is not a string", i)
		}
		target := essentials
		if k == "schemaId" || k == "data" {
			target = m
		}
		if _, ok := kv[i+1].(absentT); ok {
			delete(target, k)
			continue
		}
		target[k] = kv[i+1]
	}
	b, err := json.Marshal(m)
	if err != nil {
		tb.Fatalf("marshal payload: %v", err)
	}
	return b
}

// checkInvalid fails unless err is an *InvalidPayloadError for member,
// found with errors.Is and errors.As, with the exact error text.
func checkInvalid(t *testing.T, err error, member string) {
	t.Helper()
	if err == nil {
		t.Fatalf("Parse: got no error, want invalid %q", member)
	}
	if !errors.Is(err, monitoring.ErrInvalidPayload) {
		t.Errorf("errors.Is(%v, ErrInvalidPayload) = false", err)
	}
	var p *monitoring.InvalidPayloadError
	if !errors.As(err, &p) {
		t.Fatalf("errors.As(%v, *InvalidPayloadError) = false", err)
	}
	if p.Member != member {
		t.Errorf("Member = %q, want %q", p.Member, member)
	}
	if want := "monitoring: invalid alert payload: " + member; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
}

func alert(id string, sev monitoring.Severity, st monitoring.State, title string, res ...string) monitoring.Alert {
	return monitoring.Alert{IncidentID: id, Severity: sev, State: st, Title: title, Resources: res}
}

func TestParseFixtures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		file string
		want monitoring.Alert
	}{
		{"fired.json", alert(fixtureID, monitoring.SeverityHigh, monitoring.StateFiring,
			"CPU over 90%", "rg-shop")},
		{"resolved.json", alert(fixtureID, monitoring.SeverityHigh, monitoring.StateResolved,
			"CPU over 90%", "rg-shop")},
		{"multi_target.json", alert("/subscriptions/00000000-0000-0000-0000-000000000000/providers/"+
			"Microsoft.AlertsManagement/alerts/d2a7c5e3-1f4b-4a9c-8e6d-7b5c3a1f9e2d",
			monitoring.SeverityCritical, monitoring.StateFiring,
			"Storage availability below 99%", "rg-unknown", "rg-b", "rg-a")},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			t.Parallel()
			got, err := Parse(readFixture(t, tt.file))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Parse = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestParseValid(t *testing.T) {
	t.Parallel()
	id1024 := strings.Repeat("a", monitoring.MaxIncidentIDBytes)
	state64 := strings.Repeat("S", monitoring.MaxStateBytes)
	const (
		crit = monitoring.SeverityCritical
		high = monitoring.SeverityHigh
		med  = monitoring.SeverityMedium
		low  = monitoring.SeverityLow
		fire = monitoring.StateFiring
		res  = monitoring.StateResolved
	)
	tests := []struct {
		name string
		body []byte
		want monitoring.Alert
	}{
		{"Sev0", payload(t, "severity", "Sev0"), alert("alert-1", crit, fire, "Rule", "rg-1")},
		{"Sev1", payload(t, "severity", "Sev1"), alert("alert-1", high, fire, "Rule", "rg-1")},
		{"Sev2", payload(t, "severity", "Sev2"), alert("alert-1", med, fire, "Rule", "rg-1")},
		{"Sev3", payload(t, "severity", "Sev3"), alert("alert-1", low, fire, "Rule", "rg-1")},
		{"Sev4", payload(t, "severity", "Sev4"), alert("alert-1", low, fire, "Rule", "rg-1")},
		{"Fired", payload(t, "monitorCondition", "Fired"), alert("alert-1", high, fire, "Rule", "rg-1")},
		{"other condition", payload(t, "monitorCondition", "Acknowledged"),
			alert("alert-1", high, fire, "Rule", "rg-1")},
		{"Resolved", payload(t, "monitorCondition", "Resolved"), alert("alert-1", high, res, "Rule", "rg-1")},
		{"resolved", payload(t, "monitorCondition", "resolved"), alert("alert-1", high, res, "Rule", "rg-1")},
		{"RESOLVED", payload(t, "monitorCondition", "RESOLVED"), alert("alert-1", high, res, "Rule", "rg-1")},
		{"condition with long s is not folded", payload(t, "monitorCondition", "Re\u017folved"),
			alert("alert-1", high, fire, "Rule", "rg-1")},
		{"condition of 64 bytes", payload(t, "monitorCondition", state64),
			alert("alert-1", high, fire, "Rule", "rg-1")},
		{"alertId of 1024 bytes", payload(t, "alertId", id1024), alert(id1024, high, fire, "Rule", "rg-1")},
		{"alertId byte for byte", payload(t, "alertId", " /Subscriptions/AbC \t"),
			alert(" /Subscriptions/AbC \t", high, fire, "Rule", "rg-1")},
		{"alertRule absent", payload(t, "alertRule", absent), alert("alert-1", high, fire, "", "rg-1")},
		{"alertRule null", payload(t, "alertRule", nil), alert("alert-1", high, fire, "", "rg-1")},
		{"alertRule number", payload(t, "alertRule", 3), alert("alert-1", high, fire, "", "rg-1")},
		{"targets in order", payload(t, "alertTargetIDs", []any{
			"/subscriptions/0000/resourceGroups/rg-a/providers/x/y/z",
			"/subscriptions/0000/resourcegroups/RG-B",
			"/subscriptions/0000/providers/x/resourceGroups/rg-c",
			"/x/resourceGroups/rg-d",
		}), alert("alert-1", high, fire, "Rule", "rg-a", "RG-B")},
		{"target segments folded ASCII only", payload(t, "alertTargetIDs", []any{
			"/SUBSCRIPTIONS/0000/RESOURCEGROUPS/rg-up",
			"/\u017fubscriptions/0000/resourceGroups/rg-x",
			"/subscriptions/0000/re\u017fourceGroups/rg-y",
		}), alert("alert-1", high, fire, "Rule", "rg-up")},
		{"targets too short or empty", payload(t, "alertTargetIDs", []any{
			"", "/", "/subscriptions", "/subscriptions/0000/resourceGroups", "subscriptions/0000/resourceGroups/rg-z",
			"x/subscriptions/0000/resourceGroups/rg-w",
		}), alert("alert-1", high, fire, "Rule")},
		{"target with empty group kept", payload(t, "alertTargetIDs", []any{
			"/subscriptions/0000/resourceGroups//providers",
		}), alert("alert-1", high, fire, "Rule", "")},
		{"targets non-strings skipped", payload(t, "alertTargetIDs", []any{
			1, nil, "/subscriptions/0000/resourceGroups/rg-a", map[string]any{"a": "b"}, []any{"c"}, false,
		}), alert("alert-1", high, fire, "Rule", "rg-a")},
		{"targets one string", payload(t, "alertTargetIDs", "/subscriptions/0000/resourceGroups/rg-a"),
			alert("alert-1", high, fire, "Rule")},
		{"targets null", payload(t, "alertTargetIDs", nil), alert("alert-1", high, fire, "Rule")},
		{"targets number", payload(t, "alertTargetIDs", 5), alert("alert-1", high, fire, "Rule")},
		{"targets absent", payload(t, "alertTargetIDs", absent), alert("alert-1", high, fire, "Rule")},
		{"targets empty", payload(t, "alertTargetIDs", []any{}), alert("alert-1", high, fire, "Rule")},
		{"member names are case-sensitive", []byte(`{"schemaId":"azureMonitorCommonAlertSchema",` +
			`"data":{"essentials":{"alertId":"a","severity":"Sev3","monitorCondition":"Resolved",` +
			`"AlertRule":"no","AlertTargetIDs":["/subscriptions/0/resourceGroups/no"]}}}`),
			alert("a", low, res, "")},
		{"alertId with an invalid byte", []byte("{\"schemaId\":\"azureMonitorCommonAlertSchema\",\"data\":{\"essentials\":" +
			"{\"alertId\":\"a\xffb\",\"severity\":\"Sev1\",\"monitorCondition\":\"Fired\"}}}"),
			alert("a\ufffdb", high, fire, "")},
		{"alertId with a lone surrogate escape", []byte(`{"schemaId":"azureMonitorCommonAlertSchema","data":{"essentials":` +
			`{"alertId":"a\ud800b","severity":"Sev1","monitorCondition":"Fired"}}}`),
			alert("a\ufffdb", high, fire, "")},
		{"repeated member, last counts", []byte(`{"schemaId":"azureMonitorCommonAlertSchema","data":{"essentials":` +
			`{"alertId":"first","alertId":"second","severity":"Sev1","monitorCondition":"Fired"}}}`),
			alert("second", high, fire, "")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse(tt.body)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Parse = %#v, want %#v", got, tt.want)
			}
		})
	}
}

const (
	wantID        = "data.essentials.alertId"
	wantSeverity  = "data.essentials.severity"
	wantCondition = "data.essentials.monitorCondition"
)

// refusals are the invalid payloads, each with the member it names. Every
// case built with value v plants v in the bad member.
func refusals(tb testing.TB, v string) []struct {
	name   string
	body   []byte
	member string
} {
	long := func(n int) string { return v + strings.Repeat("x", n-len(v)) }
	return []struct {
		name   string
		body   []byte
		member string
	}{
		{"not JSON", []byte(v + " not json"), "body"},
		{"empty body", []byte{}, "body"},
		{"top-level array", []byte(`["` + v + `"]`), "body"},
		{"top-level string", []byte(`"` + v + `"`), "body"},
		{"top-level null", []byte(`null`), "body"},
		{"top-level number", []byte(`12`), "body"},
		{"truncated object", []byte(`{"schemaId":"` + v + `"`), "body"},
		{"trailing data", []byte(`{"schemaId":"azureMonitorCommonAlertSchema"} ` + v), "body"},
		{"schemaId missing", payload(tb, "schemaId", absent), "schemaId"},
		{"schemaId null", payload(tb, "schemaId", nil), "schemaId"},
		{"schemaId number", payload(tb, "schemaId", 1), "schemaId"},
		{"schemaId activity log", payload(tb, "schemaId", "Microsoft.Insights/activityLogs"), "schemaId"},
		{"schemaId other case", payload(tb, "schemaId", "AzureMonitorCommonAlertSchema"), "schemaId"},
		{"schemaId planted", payload(tb, "schemaId", v), "schemaId"},
		{"schemaId checked first", payload(tb, "schemaId", v, "alertId", absent, "severity", v), "schemaId"},
		{"data missing", payload(tb, "data", absent), wantID},
		{"data array", payload(tb, "data", []any{v}), wantID},
		{"essentials string", payload(tb, "data", map[string]any{"essentials": v}), wantID},
		{"essentials null", payload(tb, "data", map[string]any{"essentials": nil}), wantID},
		{"alertId missing", payload(tb, "alertId", absent), wantID},
		{"alertId null", payload(tb, "alertId", nil), wantID},
		{"alertId number", payload(tb, "alertId", 42), wantID},
		{"alertId object", payload(tb, "alertId", map[string]any{v: v}), wantID},
		{"alertId empty", payload(tb, "alertId", ""), wantID},
		{"alertId of 1025 bytes", payload(tb, "alertId", long(monitoring.MaxIncidentIDBytes+1)), wantID},
		{"severity missing", payload(tb, "severity", absent), wantSeverity},
		{"severity null", payload(tb, "severity", nil), wantSeverity},
		{"severity number", payload(tb, "severity", 0), wantSeverity},
		{"severity empty", payload(tb, "severity", ""), wantSeverity},
		{"severity Sev5", payload(tb, "severity", "Sev5"), wantSeverity},
		{"severity sev0", payload(tb, "severity", "sev0"), wantSeverity},
		{"severity SEV1", payload(tb, "severity", "SEV1"), wantSeverity},
		{"severity planted", payload(tb, "severity", v), wantSeverity},
		{"condition missing", payload(tb, "monitorCondition", absent), wantCondition},
		{"condition null", payload(tb, "monitorCondition", nil), wantCondition},
		{"condition array", payload(tb, "monitorCondition", []any{v}), wantCondition},
		{"condition empty", payload(tb, "monitorCondition", ""), wantCondition},
		{"condition of 65 bytes", payload(tb, "monitorCondition", long(monitoring.MaxStateBytes+1)),
			wantCondition},
		{"alertId checked before severity and condition",
			payload(tb, "alertId", absent, "severity", v, "monitorCondition", absent), wantID},
		{"severity checked before condition",
			payload(tb, "severity", v, "monitorCondition", absent), wantSeverity},
	}
}

func TestParseRefusals(t *testing.T) {
	t.Parallel()
	for _, tt := range refusals(t, "bad") {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse(tt.body)
			checkInvalid(t, err, tt.member)
		})
	}
}

func TestErrorsQuoteNoInput(t *testing.T) {
	t.Parallel()
	syntax := [][]byte{
		[]byte(marker + "}"),
		[]byte(`{"schemaId":"azureMonitorCommonAlertSchema",` + marker + `}`),
		[]byte(`{"schemaId":"` + marker + `"x}`),
		[]byte(`{"data":{"essentials":{"alertId":"` + marker + `" ` + marker + `}}}`),
		[]byte(`{"schemaId":"azureMonitorCommonAlertSchema","data":` + marker + `}`),
		[]byte(`["` + marker + `",}`),
		[]byte("{\"" + marker + "\x01\":1}"),
	}
	for i, body := range syntax {
		t.Run("syntax "+strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			_, err := Parse(body)
			checkInvalid(t, err, "body")
			if strings.Contains(err.Error(), marker) {
				t.Errorf("error quotes the input: %q", err.Error())
			}
		})
	}
	for _, tt := range refusals(t, marker) {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse(tt.body)
			if err == nil {
				t.Fatal("Parse: got no error")
			}
			if strings.Contains(err.Error(), marker) {
				t.Errorf("error quotes the input: %q", err.Error())
			}
		})
	}
}

func TestPartialOnError(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("i", monitoring.MaxIncidentIDBytes+1)
	tests := []struct {
		name   string
		body   []byte
		member string
		want   monitoring.Alert
	}{
		{"bad severity", payload(t, "alertRule", "Disk full", "alertId", "a-9", "severity", "Sev5"),
			wantSeverity, monitoring.Alert{IncidentID: "a-9", Title: "Disk full"}},
		{"bad condition", payload(t, "alertRule", "Disk full", "alertId", "a-9", "monitorCondition", ""),
			wantCondition, monitoring.Alert{IncidentID: "a-9", Title: "Disk full"}},
		{"bad schemaId", payload(t, "alertRule", "Disk full", "alertId", "a-9", "schemaId", "x"),
			"schemaId", monitoring.Alert{IncidentID: "a-9", Title: "Disk full"}},
		{"alertId over the bound", payload(t, "alertRule", "Disk full", "alertId", long),
			wantID, monitoring.Alert{IncidentID: long, Title: "Disk full"}},
		{"alertId missing", payload(t, "alertRule", "Disk full", "alertId", absent),
			wantID, monitoring.Alert{Title: "Disk full"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Parse(tt.body)
			checkInvalid(t, err, tt.member)
			if got.IncidentID != tt.want.IncidentID {
				t.Errorf("IncidentID = %q, want %q", got.IncidentID, tt.want.IncidentID)
			}
			if got.Title != tt.want.Title {
				t.Errorf("Title = %q, want %q", got.Title, tt.want.Title)
			}
		})
	}
}

func TestEqualFoldASCII(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b string
		want bool
	}{
		{"Resolved", "resolved", true},
		{"RESOLVED", "Resolved", true},
		{"", "", true},
		{"Resolved", "Resolve", false},
		{"Re\u017folved", "Resolved", false},
		{"\u212aEY", "KEY", false},
		{"@", "`", false},
		{"[", "{", false},
	}
	for _, tt := range tests {
		if got := equalFoldASCII(tt.a, tt.b); got != tt.want {
			t.Errorf("equalFoldASCII(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, name := range fixtures {
		b := readFixture(f, name)
		f.Add(b)
		f.Add(bytes.Replace(b, []byte(`"Sev`), []byte(`"`+marker), 1))
		f.Add(bytes.Replace(b, []byte(`"azureMonitorCommonAlertSchema"`), []byte(`"`+marker+`"`), 1))
		f.Add(bytes.Replace(b, []byte(`"alertId": "`), []byte(`"alertId": `+marker+`"`), 1))
		f.Add(append(bytes.Clone(b[:len(b)/2]), marker...))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		got, err := Parse(raw)
		if err != nil {
			if !errors.Is(err, monitoring.ErrInvalidPayload) {
				t.Errorf("error %q is not ErrInvalidPayload", err.Error())
			}
			if strings.Contains(err.Error(), marker) {
				t.Errorf("error quotes the input: %q", err.Error())
			}
			return
		}
		if got.IncidentID == "" || len(got.IncidentID) > monitoring.MaxIncidentIDBytes {
			t.Errorf("accepted incident id of %d bytes", len(got.IncidentID))
		}
		switch got.Severity {
		case monitoring.SeverityCritical, monitoring.SeverityHigh, monitoring.SeverityMedium, monitoring.SeverityLow:
		default:
			t.Errorf("accepted severity %q", got.Severity)
		}
		if got.State != monitoring.StateFiring && got.State != monitoring.StateResolved {
			t.Errorf("accepted state %q", got.State)
		}
		if !utf8.ValidString(got.IncidentID) || !utf8.ValidString(got.Title) {
			t.Error("accepted alert holds invalid UTF-8")
		}
		for _, r := range got.Resources {
			if !utf8.ValidString(r) {
				t.Error("accepted resource holds invalid UTF-8")
			}
		}
	})
}

// TestParserImports holds the package to ADR 0015 §1: its non-test files
// import the standard library and internal/monitoring only.
func TestParserImports(t *testing.T) {
	t.Parallel()
	const allowed = "github.com/daniel-vuky/ops-copilot/internal/monitoring"
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package directory: %v", err)
	}
	fset := token.NewFileSet()
	seen := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		seen++
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range f.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: import %s: %v", name, spec.Path.Value, err)
			}
			first, _, _ := strings.Cut(imp, "/")
			if imp != allowed && strings.Contains(first, ".") {
				t.Errorf("%s imports %s: only the standard library and %s are allowed", name, imp, allowed)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no non-test Go file in the package directory")
	}
}
