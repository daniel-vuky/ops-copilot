// Package azure reads the Azure Monitor common alert schema payload of ADR
// 0015 §5 and §6: schemaId and data.essentials' alertId, severity,
// monitorCondition, alertRule and alertTargetIDs. Parse is the
// monitoring.Parser of the azure source.
//
// It imports the standard library and internal/monitoring only (ADR 0015
// §1), and its errors name at most a member, never input text (ADR 0015
// §12).
package azure
