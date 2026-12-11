package httpapi

import (
	"net/http"

	authhttp "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// MaxTestBodyBytes is the most bytes of a POST /api/notifications/test
// body (ADR 0017 decision 18, the JSON body bound of ADR 0012 §4).
const MaxTestBodyBytes = 64 << 10

// Route patterns of the notifications API (ADR 0017 decision 18).
const (
	channelsPattern = "GET /api/notifications/channels"
	testPattern     = "POST /api/notifications/test"
)

// APIMux is where the routes are mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Register mounts the notifications API on h, behind its guard. The
// channels route serves any member; the test route sits behind
// authhttp.RequireAdmin, so a member gets 403 forbidden (ADR 0002 §3).
// displayTZ is DISPLAY_TZ, returned with the channels so Settings shows
// last_at in that zone (ADR 0001 §2). Call it before the server starts.
// Every answer carries Cache-Control: no-store.
//
// # GET /api/notifications/channels
//
// 200 with both channels, email first, and DISPLAY_TZ. Every member is
// always present. target is the channel's non-secret target (ADR 0017
// decision 4), null when the channel is not configured. state is working,
// retrying, failed or none, from the channel's latest send in sent,
// retrying or failed, or not_configured. failed_attempts is the attempts
// that failed so far of a retrying send, else 0. last_at is that send's
// updated_at, RFC 3339 in UTC, or null. pending is true while a send on the
// channel is queued or retrying.
//
//	{"channels": [
//	  {"channel": "email", "configured": true,
//	   "target": "smtp.example.com:587 · ops@example.com", "state": "retrying",
//	   "failed_attempts": 2, "last_at": "2026-12-01T09:30:00Z", "pending": true},
//	  {"channel": "chat", "configured": false, "target": null,
//	   "state": "not_configured", "failed_attempts": 0, "last_at": null,
//	   "pending": false}],
//	 "display_tz": "Asia/Ho_Chi_Minh"}
//
// # POST /api/notifications/test
//
// Queues the test message of ADR 0017 decision 17 on one channel: by email
// to the admin who asked, or to the Chat space. The body is one JSON
// object of at most MaxTestBodyBytes with exactly one member, channel,
// spelled exactly and given once: "email" or "chat".
//
//	{"channel": "email"}
//
// 202 with the id of the queued send:
//
//	{"send_id": 42}
//
// # Errors
//
// The envelope of ADR 0007 §6 and the codes of ADR 0007 §6, 0008 and 0012
// §8, with no new code:
//
//   - 400 bad_request: a body that is not one JSON object, has a member
//     other than channel (in any case, or twice), data after the object, or
//     channel missing, null, not a string, or neither "email" nor "chat";
//     a stalled or unreadable body; an admin whose email is not a valid
//     address (notify.InvalidError).
//   - 403 forbidden: a member, on the test route.
//   - 409 duplicate: the channel is not configured, or a test send on it is
//     still queued or retrying.
//   - 413 too_large: a body over MaxTestBodyBytes.
//   - 500 internal: anything else, logged without the request's values.
//
// Register panics when svc is nil.
func Register(h APIMux, svc *notify.Service, displayTZ string) {
	if svc == nil {
		panic("notify httpapi: Register needs the notify service")
	}
	hs := &handlers{svc: svc, displayTZ: displayTZ}
	h.HandleAPI(channelsPattern, http.HandlerFunc(hs.channels))
	h.HandleAPI(testPattern, authhttp.RequireAdmin(http.HandlerFunc(hs.test)))
}
