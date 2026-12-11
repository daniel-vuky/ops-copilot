// Package googlechat is the Chat Notifier of ADR 0017: it POSTs a card the
// notify domain built (JSON bytes) to one Google Chat incoming webhook.
//
// Its one http.Client has a 15 s time-out, the proxy and TLS settings of
// Go's default transport, and follows no redirect (decision 5). It reads at
// most 4 KiB of the answer and discards it. A 2xx is success; 408, 429,
// 5xx, a network error and a time-out can be retried; any other status,
// a 3xx among them, fails permanently.
//
// The webhook URL holds credentials (its key and token): it is kept as a
// config.Secret, and no error text holds it or wraps a Go error that may
// (decision 7).
package googlechat
