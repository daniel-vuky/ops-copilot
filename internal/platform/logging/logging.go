// Package logging builds the JSON logger used across the binary and carries a
// request-scoped logger and request id through a context.
package logging

import (
	"io"
	"log/slog"
	"time"
)

// New returns a logger that writes one JSON object per record to w and drops
// records below level. The time field is always rendered in UTC as RFC 3339
// with nanoseconds, whatever the record's zone. Every string and any-kind
// value, the message included, passes redactHooks, so a webhook token never
// reaches a log line (ADR 0012 §9, ADR 0002 §14); this covers the
// *log.Logger that slog.NewLogLogger builds on the handler for
// http.Server.ErrorLog.
func New(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: replaceAttr,
	}))
}

// replaceAttr composes the UTC time rewrite with the hooks redaction.
func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	return redactHooks(groups, utcTime(groups, a))
}

// utcTime renders the built-in time attribute in UTC.
func utcTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
		a.Value = slog.StringValue(a.Value.Time().UTC().Format(time.RFC3339Nano))
	}
	return a
}
