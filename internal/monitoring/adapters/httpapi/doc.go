// Package httpapi is the HTTP adapter of the monitoring domain: the two
// webhook routes New Relic and Azure Monitor post to (ADR 0002 §14, ADR
// 0012 §7), and the admin API of the webhook URLs (ADR 0012 §8).
//
// The hook routes check the path's token in memory through
// monitoring.Service.Authenticate before any body byte is read, and refuse
// every unknown request with httpserver.WriteHookNotFound, so an anonymous
// request never reads the database and every refusal looks the same. An
// authenticated request takes one of 4 ingest slots, reads its body (at
// most MaxHookBody bytes) and passes it to monitoring.Service.Ingest,
// which opens or updates an investigation (ADR 0015 §7, §11). The handler
// does transport only: the token, the slot, the body, the status and the
// last-used stamp.
package httpapi
