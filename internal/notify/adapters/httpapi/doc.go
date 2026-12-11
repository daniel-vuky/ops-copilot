// Package httpapi is the HTTP adapter of the notify domain (ADR 0017
// decision 18): GET /api/notifications/channels, which shows every member
// each channel's state, and POST /api/notifications/test, which lets an
// admin queue a test send on one channel.
//
// The routes are mounted behind the single /api guard (ADR 0007 §6), which
// has already checked the session, the allowlist and the CSRF token, set
// Cache-Control: no-store and put the Principal in the request context;
// the /api body policy (ADR 0009) around the guard gives each body its
// read deadline. The test body bound, MaxTestBodyBytes, is below that
// policy's drain limit.
//
// No answer and no log line holds SMTP_PASSWORD, the Chat webhook URL, its
// key or token, a recipient or message text (ADR 0017 decision 18): the
// channels answer carries only each Notifier's non-secret target (decision
// 4), and a fault is logged with the service's error, whose text is built
// from fixed phrases and never quotes row data.
package httpapi
