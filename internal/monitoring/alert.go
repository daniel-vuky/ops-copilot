package monitoring

import (
	"errors"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// Severity is the severity an alert payload reports, mapped one to one
// from the source's own values (ADR 0001 §8, ADR 0015 §4–§5). It is
// investigations.Severity, re-exported so that the payload parsers import
// only this package (ADR 0015 §1).
type Severity = investigations.Severity

// State is the state an alert payload reports (ADR 0015 §4–§5). It is
// investigations.State, re-exported for the same reason as Severity.
type State = investigations.State

// The four severities, re-exported from investigations.
const (
	SeverityCritical = investigations.SeverityCritical
	SeverityHigh     = investigations.SeverityHigh
	SeverityMedium   = investigations.SeverityMedium
	SeverityLow      = investigations.SeverityLow
)

// The two states, re-exported from investigations.
const (
	StateFiring   = investigations.StateFiring
	StateResolved = investigations.StateResolved
)

// Bounds on the required string members of a payload (ADR 0015 §4–§5).
const (
	// MaxIncidentIDBytes bounds the incident id.
	MaxIncidentIDBytes = 1024
	// MaxStateBytes bounds the state (New Relic state, Azure
	// monitorCondition).
	MaxStateBytes = 64
)

// Alert is what a Parser reads from one alert payload (ADR 0015 §4–§6).
type Alert struct {
	// IncidentID is the source's incident id, byte for byte: never
	// trimmed or case folded (ADR 0015 §8). It is the decoded JSON string:
	// encoding/json reads a byte that is not valid UTF-8, or a lone
	// surrogate escape, as U+FFFD, so it is always valid UTF-8.
	IncidentID string
	Severity   Severity
	State      State
	// Title is empty when the payload has none.
	Title string
	// Resources are the resource names in the alert's own order, nil when
	// there are none: New Relic entity names or Azure resource group names.
	Resources []string
}

// Parser reads one source's alert payload (ADR 0015 §1). Its checks run
// in the order body, schemaId (Azure only), incident id, severity, state,
// and the first failure is returned as an *InvalidPayloadError. Whenever
// the body is a JSON object, IncidentID and Title are filled when those
// members are JSON strings, even over a bound or alongside an error.
// When a member is repeated, the last one counts. A Parser never returns
// text taken from raw in an error (ADR 0015 §12).
type Parser func(raw []byte) (Alert, error)

// ErrInvalidPayload matches every error a Parser returns: the payload is
// not JSON or breaks ADR 0015 §6, so the same body fails again.
var ErrInvalidPayload = errors.New("monitoring: invalid alert payload")

// InvalidPayloadError names the payload member that made a payload
// invalid, never its value (ADR 0015 §12). errors.Is matches it with
// ErrInvalidPayload.
type InvalidPayloadError struct {
	// Member is a fixed member path such as "id" or
	// "data.essentials.severity", or "body" when the body is not a JSON
	// object.
	Member string
}

// Error returns "monitoring: invalid alert payload: " followed by Member.
func (e *InvalidPayloadError) Error() string {
	return ErrInvalidPayload.Error() + ": " + e.Member
}

// Is reports whether target is ErrInvalidPayload.
func (e *InvalidPayloadError) Is(target error) bool {
	return target == ErrInvalidPayload
}
