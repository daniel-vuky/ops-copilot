package httpapi

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
)

// Route patterns of the investigation runs API (ADR 0024 §9, §10; ADR 0030
// §6) and of the Investigations screen's reads (ADR 0027 decisions 3 to 5).
const (
	rerunPattern  = "POST /api/investigations/{id}/runs"
	stopPattern   = "POST /api/investigations/{id}/runs/{number}/stop"
	resendPattern = "POST /api/investigations/{id}/runs/{number}/resend"

	listPattern   = "GET /api/investigations"
	detailPattern = "GET /api/investigations/{id}"
	stepPattern   = "GET /api/investigations/{id}/runs/{number}/steps/{seq}"
)

// APIMux is where the routes are mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Runs is the part of investigations.RunService the routes call. Each
// method does its work in one Write and fails with an error wrapping
// investigations.ErrNotFound when the investigation or run is unknown.
// Rerun and Stop fail with one wrapping investigations.ErrConflict when it
// is in the wrong state; Resend with one wrapping
// investigations.ErrNotResendable, ErrSendPending or ErrNoChannel.
type Runs interface {
	Rerun(ctx context.Context, investigationID int64, email string) (investigations.Run, error)
	Stop(ctx context.Context, investigationID int64, number int, email string) (investigations.Run, error)
	Resend(ctx context.Context, investigationID int64, number int, email string) (investigations.Run, error)
}

// Register mounts the investigation runs API on h, behind its guard (ADR
// 0024 §14). logger receives the fault lines. A request without a
// Principal, on a route mounted outside the guard, answers 500 internal.
// Call it before the server starts. Every answer carries Cache-Control:
// no-store.
//
// # POST /api/investigations/{id}/runs
//
// Runs the investigation again for the member who asked (ADR 0024 §9). 202
// with the new run; its state is queued, or skipped when the queue is full.
//
//	{"run": {"id": 41, "number": 2, "state": "queued"}}
//
// # POST /api/investigations/{id}/runs/{number}/stop
//
// Asks to stop run {number} of the investigation (ADR 0024 §10). 202 with
// the run in the state the stop left it: stopped, or still investigating
// while its running attempt is being cancelled.
//
//	{"run": {"id": 41, "number": 2, "state": "stopped"}}
//
// # POST /api/investigations/{id}/runs/{number}/resend
//
// Sends the report of run {number} again, to the project's current
// recipients and the Chat space (ADR 0030 §6). Only the latest finished run
// with a report can be resent. 202 with the run, which does not change.
//
//	{"run": {"id": 41, "number": 2, "state": "reported"}}
//
// # Errors
//
// The envelope of ADR 0007 §6 with the codes of ADR 0024 §14, no new code:
//
//   - 404 not_found: an {id} or {number} that is not a positive decimal
//     number written without sign or leading zero, or one that is unknown:
//     the same bytes for each route.
//   - 405 method_not_allowed: any method but POST (from the mux).
//   - 409 duplicate: run again while the latest run is queued or
//     investigating; stop on a run that is neither (ADR 0012 §8); resend
//     of a run that is not the latest finished one with a report, while a
//     send of it is pending, or when no channel would get it, each with its
//     own message (ADR 0030 §6).
//   - 500 internal: anything else, logged with the ids only.
//
// Register panics when runs or logger is nil.
func Register(h APIMux, runs Runs, logger *slog.Logger) {
	if runs == nil {
		panic("investigations httpapi: Register needs the run service")
	}
	if logger == nil {
		panic("investigations httpapi: Register needs a logger")
	}
	hs := &handlers{runs: runs, log: logger}
	h.HandleAPI(rerunPattern, http.HandlerFunc(hs.rerun))
	h.HandleAPI(stopPattern, http.HandlerFunc(hs.stop))
	h.HandleAPI(resendPattern, http.HandlerFunc(hs.resend))
}

// ScreenSettings is what the Investigations screen shows of the server's
// configuration (ADR 0027 decision 11): its current settings, not values
// recorded on a run.
type ScreenSettings struct {
	// Mode is cli or api, or "" when this binary has no adapter for
	// INVESTIGATOR; the detail answers "" as "off".
	Mode string
	// Model is MODEL.
	Model string
	// Budget is the budget of a run; its Time is answered in whole minutes.
	Budget investigations.Budget
	// DisplayTZ is DISPLAY_TZ, answered in every 200.
	DisplayTZ string
	// Channels are the configured notification channels with their
	// non-secret targets, which the delivery of a run shows (ADR 0030 §7).
	// Empty means none is configured.
	Channels []notify.ChannelTarget
}

// RegisterScreen mounts the reads of the Investigations screen on h, behind
// its guard (ADR 0027 decisions 2 to 5). They serve any member, read no
// body and write nothing. logger receives the fault lines. Each handler
// first asks for the Principal, so a request without one, on a route
// mounted outside the guard, answers 500 internal and reads nothing. Call
// it before the server starts.
//
// Every answer carries Cache-Control: no-store and every 200 display_tz.
// Times are RFC 3339 in UTC; what is unset is null; a list is never null.
//
// # GET /api/investigations
//
// One page of at most 100 investigations, the latest opened first (ADR 0027
// decision 3). filter is all (the default), open or failed; offset is a
// decimal number, 0 by default. state and latest_run are null when the
// investigation has no run.
//
//	{"display_tz": "Asia/Ho_Chi_Minh",
//	 "counts": {"all": 7, "open": 2, "failed": 1}, "total": 7,
//	 "investigations": [{"id": 42, "severity": "high", "title": "…",
//	   "source": "newrelic", "project_id": 3, "project": "storefront",
//	   "opened_at": "2026-11-27T02:31:00Z", "state": "failed", "latest_run": 2}]}
//
// # GET /api/investigations/{id}
//
// One investigation, its newest runs and the run numbered run, by default
// the latest (ADR 0027 decision 4). run is null when the investigation has
// none or no run has that number. Its steps are previews. resend_run is the
// number of the run whose report can be resent, null when there is none.
// delivery is the latest send of the shown run's report, always with both
// channels, email then chat (ADR 0030 §7); requested_by and requested_at
// are null for the automatic send and for none.
//
//	{"display_tz": "…", "investigator": {"mode": "cli", "model": "…"},
//	 "budget": {"tokens": 200000, "turns": 30, "minutes": 10},
//	 "investigation": {…, "incident_ref": "12345", "last_event_at": "…",
//	   "alert_resolved_at": null, "more_alerts": 2},
//	 "runs": [{"number": 2, "origin": "rerun", "requested_by": "…",
//	   "state": "failed", "end_reason": "budget_time", "stopped_by": null,
//	   "stop_requested_at": null, "created_at": "…", "started_at": "…",
//	   "finished_at": "…"}],
//	 "runs_total": 2, "resend_run": 2,
//	 "run": {…, "spend": {"tokens": 133412, "turns": 24, "running_ms": 600000},
//	   "report": {"summary": "…", "finding": "…", "fix": null, "fix_kind": null},
//	   "steps_omitted": 0,
//	   "steps": [{"id": 9031, "seq": 1, "tool": "newrelic_nrql",
//	     "source": "newrelic", "arguments": "…", "arguments_more": false,
//	     "outcome": "ok", "answer": "…", "answer_more": true,
//	     "duration_ms": 1830, "called_at": "…"}],
//	   "delivery": {"requested_by": null, "requested_at": null, "channels": [
//	     {"channel": "email", "target": "…", "recipients": ["…"],
//	      "skipped": [{"email": "…", "reason": "not_allowed"}],
//	      "state": "sent", "attempts": 1, "at": "…"},
//	     {"channel": "chat", "target": null, "recipients": [], "skipped": [],
//	      "state": "not_configured", "attempts": 0, "at": null}]}},
//	 "documents": [{"id": 14, "name": "…", "deleted": true}]}
//
// # GET /api/investigations/{id}/runs/{number}/steps/{seq}
//
// One step with its whole arguments and answer, and no *_more (ADR 0027
// decision 5).
//
//	{"display_tz": "…", "step": {"id": 9031, "seq": 1, …}}
//
// # Errors
//
// The envelope of ADR 0007 §6, no new code:
//
//   - 400 bad_request: a query parameter that is unknown, repeated or not
//     valid.
//   - 404 not_found: an {id}, {number} or {seq} that is not a positive
//     decimal number written without sign or leading zero, whatever the
//     query, or one that is unknown: the same bytes for each route.
//   - 500 internal: anything else, logged with the ids of the path only.
//
// RegisterScreen panics when reads or logger is nil.
func RegisterScreen(h APIMux, reads investigations.ScreenReader, screen ScreenSettings, logger *slog.Logger) {
	if reads == nil {
		panic("investigations httpapi: RegisterScreen needs the screen reader")
	}
	if logger == nil {
		panic("investigations httpapi: RegisterScreen needs a logger")
	}
	hs := &screenHandlers{reads: reads, screen: screen, log: logger}
	h.HandleAPI(listPattern, noStore(hs.list))
	h.HandleAPI(detailPattern, noStore(hs.detail))
	h.HandleAPI(stepPattern, noStore(hs.step))
}
