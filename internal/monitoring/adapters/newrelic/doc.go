// Package newrelic reads the New Relic workflow webhook payload of ADR
// 0015 §4 and §6: the default template's id, priority, state, title and
// impactedEntities. Parse is the monitoring.Parser of the newrelic source.
//
// It imports the standard library and internal/monitoring only (ADR 0015
// §1), and its errors name at most a member, never input text (ADR 0015
// §12).
package newrelic
