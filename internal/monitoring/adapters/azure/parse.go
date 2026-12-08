package azure

import (
	"encoding/json"
	"strings"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
)

// The members an error names (ADR 0015 §12): fixed text, never a value.
const (
	memberBody      = "body"
	memberSchemaID  = "schemaId"
	memberAlertID   = "data.essentials.alertId"
	memberSeverity  = "data.essentials.severity"
	memberCondition = "data.essentials.monitorCondition"
)

// commonSchema is the only schemaId accepted, matched exactly (ADR 0015
// §5).
const commonSchema = "azureMonitorCommonAlertSchema"

// conditionResolved is the one resolved monitorCondition, ASCII case
// ignored (ADR 0015 §5).
const conditionResolved = "Resolved"

// The two ARM id segments that make segment 4 a resource group name, ASCII
// case ignored (ADR 0015 §5).
const (
	segSubscriptions  = "subscriptions"
	segResourceGroups = "resourceGroups"
)

// severities maps each severity, matched exactly, to its severity (ADR
// 0001 §8, ADR 0015 §5).
var severities = [...]struct {
	name     string
	severity monitoring.Severity
}{
	{"Sev0", monitoring.SeverityCritical},
	{"Sev1", monitoring.SeverityHigh},
	{"Sev2", monitoring.SeverityMedium},
	{"Sev3", monitoring.SeverityLow},
	{"Sev4", monitoring.SeverityLow},
}

// Parse reads an Azure Monitor common alert schema payload (ADR 0015 §5
// and §6). It is a monitoring.Parser: the checks run in the order body,
// schemaId, alertId, severity, monitorCondition; IncidentID and Title are
// filled whenever the body is a JSON object and those members are strings,
// even alongside an error. No json error is returned or wrapped, since its
// text can quote the input (ADR 0015 §12).
func Parse(raw []byte) (monitoring.Alert, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || body == nil {
		return monitoring.Alert{}, invalid(memberBody)
	}
	essentials := object(object(body["data"])["essentials"])

	var a monitoring.Alert
	a.Title, _ = stringMember(essentials["alertRule"])
	id, idOK := stringMember(essentials["alertId"])
	a.IncidentID = id

	if schema, ok := stringMember(body["schemaId"]); !ok || schema != commonSchema {
		return a, invalid(memberSchemaID)
	}
	if !idOK || id == "" || len(id) > monitoring.MaxIncidentIDBytes {
		return a, invalid(memberAlertID)
	}

	name, _ := stringMember(essentials["severity"])
	sev, ok := severity(name)
	if !ok {
		return a, invalid(memberSeverity)
	}

	cond, ok := stringMember(essentials["monitorCondition"])
	if !ok || cond == "" || len(cond) > monitoring.MaxStateBytes {
		return a, invalid(memberCondition)
	}

	a.Severity = sev
	a.State = monitoring.StateFiring
	if equalFoldASCII(cond, conditionResolved) {
		a.State = monitoring.StateResolved
	}
	a.Resources = resourceGroups(essentials["alertTargetIDs"])
	return a, nil
}

// invalid returns the error that names member.
func invalid(member string) error {
	return &monitoring.InvalidPayloadError{Member: member}
}

// severity maps a severity name, matched exactly, to its severity.
func severity(name string) (monitoring.Severity, bool) {
	for _, s := range severities {
		if name == s.name {
			return s.severity, true
		}
	}
	return "", false
}

// resourceGroups returns the resource group names of alertTargetIDs, an
// array of ARM ids in the alert's order whose non-string elements are
// skipped. Any other value, null and absence give none (ADR 0015 §5, §6).
func resourceGroups(raw json.RawMessage) []string {
	var ids []json.RawMessage
	if raw == nil || json.Unmarshal(raw, &ids) != nil {
		return nil
	}
	var names []string
	for _, e := range ids {
		id, ok := stringMember(e)
		if !ok {
			continue
		}
		if name, ok := resourceGroup(id); ok {
			names = append(names, name)
		}
	}
	return names
}

// resourceGroup returns segment 4 of an ARM id split at "/" when segment 0
// is empty, segment 1 is "subscriptions" and segment 3 is "resourceGroups",
// both ASCII case ignored (ADR 0015 §5).
func resourceGroup(id string) (string, bool) {
	// At most 6 parts: segments 0 to 4, then the rest of the id.
	seg := strings.SplitN(id, "/", 6)
	if len(seg) < 5 || seg[0] != "" ||
		!equalFoldASCII(seg[1], segSubscriptions) || !equalFoldASCII(seg[3], segResourceGroups) {
		return "", false
	}
	return seg[4], true
}

// object returns raw as a JSON object's members; absent, null and any
// other type give nil, from which every lookup is absent.
func object(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if raw == nil || json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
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
