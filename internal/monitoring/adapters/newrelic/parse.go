package newrelic

import (
	"encoding/json"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
)

// The members an error names (ADR 0015 §12): fixed text, never a value.
const (
	memberBody     = "body"
	memberID       = "id"
	memberPriority = "priority"
	memberState    = "state"
)

// stateClosed is the one resolved state, ASCII case ignored (ADR 0015 §4).
const stateClosed = "CLOSED"

// priorities maps each priority, upper-cased, to its severity (ADR 0001
// §8, ADR 0015 §4).
var priorities = [...]struct {
	name     string
	severity monitoring.Severity
}{
	{"CRITICAL", monitoring.SeverityCritical},
	{"HIGH", monitoring.SeverityHigh},
	{"MEDIUM", monitoring.SeverityMedium},
	{"LOW", monitoring.SeverityLow},
}

// Parse reads a New Relic workflow webhook payload (ADR 0015 §4 and §6).
// It is a monitoring.Parser: the checks run in the order body, id,
// priority, state; IncidentID and Title are filled whenever the body is a
// JSON object and those members are strings, even alongside an error. No
// json error is returned or wrapped, since its text can quote the input
// (ADR 0015 §12).
func Parse(raw []byte) (monitoring.Alert, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return monitoring.Alert{}, invalid(memberBody)
	}

	var a monitoring.Alert
	a.Title, _ = stringMember(body["title"])
	id, ok := stringMember(body["id"])
	a.IncidentID = id
	if !ok || id == "" || len(id) > monitoring.MaxIncidentIDBytes {
		return a, invalid(memberID)
	}

	priority, _ := stringMember(body["priority"])
	sev, ok := severity(priority)
	if !ok {
		return a, invalid(memberPriority)
	}

	state, ok := stringMember(body["state"])
	if !ok || state == "" || len(state) > monitoring.MaxStateBytes {
		return a, invalid(memberState)
	}

	a.Severity = sev
	a.State = monitoring.StateFiring
	if equalFoldASCII(state, stateClosed) {
		a.State = monitoring.StateResolved
	}
	a.Resources = entities(body["impactedEntities"])
	return a, nil
}

// invalid returns the error that names member.
func invalid(member string) error {
	return &monitoring.InvalidPayloadError{Member: member}
}

// severity maps a priority, ASCII case ignored, to its severity.
func severity(priority string) (monitoring.Severity, bool) {
	for _, p := range priorities {
		if equalFoldASCII(priority, p.name) {
			return p.severity, true
		}
	}
	return "", false
}

// entities returns the resource names of impactedEntities: an array of
// strings, whose other elements are skipped, or one string. Any other
// value, null and absence give none (ADR 0015 §4, §6).
func entities(raw json.RawMessage) []string {
	if s, ok := stringMember(raw); ok {
		return []string{s}
	}
	var elems []json.RawMessage
	if raw == nil || json.Unmarshal(raw, &elems) != nil {
		return nil
	}
	var names []string
	for _, e := range elems {
		if s, ok := stringMember(e); ok {
			names = append(names, s)
		}
	}
	return names
}

// stringMember returns raw as a string when it is a JSON string; absent,
// null and any other type give false.
func stringMember(raw json.RawMessage) (string, bool) {
	if raw == nil {
		return "", false
	}
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil {
		return "", false
	}
	return *s, true
}

// equalFoldASCII reports whether a and b are equal with ASCII letters'
// case ignored. Unlike strings.EqualFold it folds no other character, so
// U+017F and U+212A never match "s" and "k".
func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

// lowerASCII returns c lower-cased when it is an ASCII capital letter.
func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}
