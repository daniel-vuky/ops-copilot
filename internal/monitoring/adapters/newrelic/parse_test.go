package newrelic

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
)

// marker is planted in bad values; no error text may contain it.
const marker = "ZZMARKERZZ"

const fixtureID = "9f1c2b7e-4d3a-4e8b-9c6d-1a2b3c4d5e6f"

var fixtures = []string{"activated.json", "closed.json", "multi_entity.json"}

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

// payload returns a valid payload with the members in kv (key, value pairs)
// set, or deleted when the value is absent.
func payload(tb testing.TB, kv ...any) []byte {
	tb.Helper()
	m := map[string]any{
		"id":               "inc-1",
		"title":            "Title",
		"priority":         "HIGH",
		"state":            "ACTIVATED",
		"impactedEntities": []any{"app-1"},
		"totalIncidents":   1,
	}
	if len(kv)%2 != 0 {
		tb.Fatalf("payload: odd number of arguments")
	}
	for i := 0; i+1 < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			tb.Fatalf("payload: key %d is not a string", i)
		}
		if _, ok := kv[i+1].(absentT); ok {
			delete(m, k)
			continue
		}
		m[k] = kv[i+1]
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

func TestParseFixtures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		file string
		want monitoring.Alert
	}{
		{"activated.json", monitoring.Alert{
			IncidentID: fixtureID,
			Severity:   monitoring.SeverityHigh,
			State:      monitoring.StateFiring,
			Title:      "High error rate on checkout",
			Resources:  []string{"checkout-api"},
		}},
		{"closed.json", monitoring.Alert{
			IncidentID: fixtureID,
			Severity:   monitoring.SeverityHigh,
			State:      monitoring.StateResolved,
			Title:      "High error rate on checkout",
			Resources:  []string{"checkout-api"},
		}},
		{"multi_entity.json", monitoring.Alert{
			IncidentID: "0b7d4e21-8a3c-4f5e-b6d7-2c3e4f5a6b7c",
			Severity:   monitoring.SeverityCritical,
			State:      monitoring.StateFiring,
			Title:      "Latency above threshold on three apps",
			Resources:  []string{"unknown-app", "app-b", "app-a"},
		}},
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
	tests := []struct {
		name string
		body []byte
		want monitoring.Alert
	}{
		{"state ACTIVATED", payload(t, "state", "ACTIVATED"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"state CREATED", payload(t, "state", "CREATED"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"state ACKNOWLEDGED", payload(t, "state", "ACKNOWLEDGED"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"state DEACTIVATED", payload(t, "state", "DEACTIVATED"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"state CLOSED", payload(t, "state", "CLOSED"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateResolved, "Title", "app-1")},
		{"state closed", payload(t, "state", "closed"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateResolved, "Title", "app-1")},
		{"state ClOsEd", payload(t, "state", "ClOsEd"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateResolved, "Title", "app-1")},
		{"state with long s is not folded", payload(t, "state", "CLO\u017fED"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"state CLOSED with space is firing", payload(t, "state", "CLOSED "),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"state of 64 bytes", payload(t, "state", state64),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"priority CRITICAL", payload(t, "priority", "CRITICAL"),
			alert("inc-1", monitoring.SeverityCritical, monitoring.StateFiring, "Title", "app-1")},
		{"priority high", payload(t, "priority", "high"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"priority Medium", payload(t, "priority", "Medium"),
			alert("inc-1", monitoring.SeverityMedium, monitoring.StateFiring, "Title", "app-1")},
		{"priority low", payload(t, "priority", "low"),
			alert("inc-1", monitoring.SeverityLow, monitoring.StateFiring, "Title", "app-1")},
		{"id of 1024 bytes", payload(t, "id", id1024),
			alert(id1024, monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"id byte for byte", payload(t, "id", "  Inc-\u00c9 \t"),
			alert("  Inc-\u00c9 \t", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "app-1")},
		{"title absent", payload(t, "title", absent),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "", "app-1")},
		{"title null", payload(t, "title", nil),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "", "app-1")},
		{"title number", payload(t, "title", 7),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "", "app-1")},
		{"title object", payload(t, "title", map[string]any{"a": "b"}),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "", "app-1")},
		{"entities one string", payload(t, "impactedEntities", "solo-app"),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "solo-app")},
		{"entities non-strings skipped", payload(t, "impactedEntities",
			[]any{"a", 1, nil, true, map[string]any{"x": "y"}, []any{"z"}, "b"}),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", "a", "b")},
		{"entities kept as given", payload(t, "impactedEntities", []any{" a ", "", "a"}),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title", " a ", "", "a")},
		{"entities empty array", payload(t, "impactedEntities", []any{}),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title")},
		{"entities null", payload(t, "impactedEntities", nil),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title")},
		{"entities number", payload(t, "impactedEntities", 5),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title")},
		{"entities object", payload(t, "impactedEntities", map[string]any{"a": "b"}),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title")},
		{"entities absent", payload(t, "impactedEntities", absent),
			alert("inc-1", monitoring.SeverityHigh, monitoring.StateFiring, "Title")},
		{"member names are case-sensitive", []byte(
			`{"id":"inc-1","priority":"LOW","state":"CLOSED","Title":"no","ImpactedEntities":["no"]}`),
			alert("inc-1", monitoring.SeverityLow, monitoring.StateResolved, "")},
		{"id with an invalid byte", []byte("{\"id\":\"a\xffb\",\"priority\":\"HIGH\",\"state\":\"ACTIVATED\"}"),
			alert("a\ufffdb", monitoring.SeverityHigh, monitoring.StateFiring, "")},
		{"id with a lone surrogate escape", []byte(`{"id":"a\ud800b","priority":"HIGH","state":"ACTIVATED"}`),
			alert("a\ufffdb", monitoring.SeverityHigh, monitoring.StateFiring, "")},
		{"repeated member, last counts", []byte(`{"id":"first","id":"second","priority":"HIGH","state":"ACTIVATED"}`),
			alert("second", monitoring.SeverityHigh, monitoring.StateFiring, "")},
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

func alert(id string, sev monitoring.Severity, st monitoring.State, title string, res ...string) monitoring.Alert {
	return monitoring.Alert{IncidentID: id, Severity: sev, State: st, Title: title, Resources: res}
}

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
		{"truncated object", []byte(`{"id":"` + v + `"`), "body"},
		{"trailing data", []byte(`{"id":"inc-1"} ` + v), "body"},
		{"id missing", payload(tb, "id", absent, "title", v), "id"},
		{"id null", payload(tb, "id", nil), "id"},
		{"id number", payload(tb, "id", 42), "id"},
		{"id object", payload(tb, "id", map[string]any{v: v}), "id"},
		{"id empty", payload(tb, "id", ""), "id"},
		{"id of 1025 bytes", payload(tb, "id", long(monitoring.MaxIncidentIDBytes+1)), "id"},
		{"priority missing", payload(tb, "priority", absent), "priority"},
		{"priority null", payload(tb, "priority", nil), "priority"},
		{"priority number", payload(tb, "priority", 1), "priority"},
		{"priority empty", payload(tb, "priority", ""), "priority"},
		{"priority P1", payload(tb, "priority", "P1"), "priority"},
		{"priority planted", payload(tb, "priority", v), "priority"},
		{"priority with long s", payload(tb, "priority", "HIGH\u017f"), "priority"},
		{"priority with space", payload(tb, "priority", " HIGH"), "priority"},
		{"state missing", payload(tb, "state", absent), "state"},
		{"state null", payload(tb, "state", nil), "state"},
		{"state array", payload(tb, "state", []any{v}), "state"},
		{"state empty", payload(tb, "state", ""), "state"},
		{"state of 65 bytes", payload(tb, "state", long(monitoring.MaxStateBytes+1)), "state"},
		{"id checked before priority and state",
			payload(tb, "id", absent, "priority", v, "state", absent), "id"},
		{"priority checked before state", payload(tb, "priority", v, "state", absent), "priority"},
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
		[]byte(`{"id":"inc-1",` + marker + `}`),
		[]byte(`{"id":"` + marker + `"x}`),
		[]byte(`{"title":"` + marker + `" ` + marker + `}`),
		[]byte(`{"id":"inc-1","priority":"HIGH","state":"x","title":` + marker + `}`),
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
		{"bad priority", payload(t, "title", "Disk full", "id", "inc-9", "priority", "P1"),
			"priority", monitoring.Alert{IncidentID: "inc-9", Title: "Disk full"}},
		{"bad state", payload(t, "title", "Disk full", "id", "inc-9", "state", ""),
			"state", monitoring.Alert{IncidentID: "inc-9", Title: "Disk full"}},
		{"id over the bound", payload(t, "title", "Disk full", "id", long),
			"id", monitoring.Alert{IncidentID: long, Title: "Disk full"}},
		{"id missing", payload(t, "title", "Disk full", "id", absent),
			"id", monitoring.Alert{Title: "Disk full"}},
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
		{"CLOSED", "closed", true},
		{"ClOsEd", "CLOSED", true},
		{"", "", true},
		{"CLOSED", "CLOSE", false},
		{"CLO\u017fED", "CLOSED", false},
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
		f.Add(bytes.Replace(b, []byte(fixtureID), []byte(marker), 1))
		f.Add(bytes.Replace(b, []byte(`"HIGH"`), []byte(`"`+marker+`"`), 1))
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
	checkParserImports(t, ".")
}

func checkParserImports(t *testing.T, dir string) {
	t.Helper()
	const allowed = "github.com/daniel-vuky/ops-copilot/internal/monitoring"
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	fset := token.NewFileSet()
	seen := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		seen++
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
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
		t.Fatalf("no non-test Go file in %s", dir)
	}
}
