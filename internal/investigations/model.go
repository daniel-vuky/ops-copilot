package investigations

import "time"

// Severity is the severity of an alert event, and of an investigation,
// which follows its latest event (ADR 0001 §8, ADR 0015 §2).
type Severity string

// The four severities, in decreasing order.
const (
	SeverityCritical Severity = "critical"
	SeverityHigh     Severity = "high"
	SeverityMedium   Severity = "medium"
	SeverityLow      Severity = "low"
)

// State is the state an alert event reports (ADR 0015 §4–§5).
type State string

// The two states of an alert event.
const (
	StateFiring   State = "firing"
	StateResolved State = "resolved"
)

// MaxStoredPayloads is how many events of one investigation keep their
// payload, counted over all its event rows, so retention never reopens the
// bound; later events are recorded with no payload (ADR 0015 §3).
const MaxStoredPayloads = 100

// Investigation is one investigation record (ADR 0015 §2).
type Investigation struct {
	ID int64
	// ProjectID is the matched project, or projects.UnassignedID.
	ProjectID int64
	// Source is the alert source: "newrelic" or "azure".
	Source string
	// DedupeKey is hex(SHA-256(source + "\x00" + incident id)) over the
	// raw incident id: 64 lower-case hex characters (ADR 0015 §8).
	DedupeKey string
	// Severity follows the investigation's latest event.
	Severity Severity
	// Title (at most 200 characters) and IncidentRef (at most 256 bytes)
	// come from the filtered payload and may be empty (ADR 0012 §11).
	Title       string
	IncidentRef string
	// OpenedAt is when the first event was received; LastEventAt when the
	// latest one was.
	OpenedAt    time.Time
	LastEventAt time.Time
	// AlertResolvedAt is when a resolved event first marked the alert
	// resolved, or nil while it fires (ADR 0015 §9).
	AlertResolvedAt *time.Time
}

// Event is one alert event of an investigation (ADR 0015 §2).
type Event struct {
	State    State
	Severity Severity
	// At is when the event was received.
	At time.Time
	// Payload is the filtered JSON of the event. A nil Payload stores
	// NULL.
	Payload []byte
}
