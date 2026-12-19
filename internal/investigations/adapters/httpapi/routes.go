package httpapi

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// Route patterns of the investigation runs API (ADR 0024 §9, §10).
const (
	rerunPattern = "POST /api/investigations/{id}/runs"
	stopPattern  = "POST /api/investigations/{id}/runs/{number}/stop"
)

// APIMux is where the routes are mounted: the inner mux behind the /api
// guard (the sign-in adapter's Handlers).
type APIMux interface {
	HandleAPI(pattern string, handler http.Handler)
}

// Runs is the part of investigations.RunService the routes call. Each
// method does its work in one Write and fails with an error wrapping
// investigations.ErrNotFound or investigations.ErrConflict when the
// investigation or run is unknown or in the wrong state.
type Runs interface {
	Rerun(ctx context.Context, investigationID int64, email string) (investigations.Run, error)
	Stop(ctx context.Context, investigationID int64, number int, email string) (investigations.Run, error)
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
// # Errors
//
// The envelope of ADR 0007 §6 with the codes of ADR 0024 §14, no new code:
//
//   - 404 not_found: an {id} or {number} that is not a positive decimal
//     number written without sign or leading zero, or one that is unknown:
//     the same bytes for each route.
//   - 405 method_not_allowed: any method but POST (from the mux).
//   - 409 duplicate: run again while the latest run is queued or
//     investigating; stop on a run that is neither (ADR 0012 §8).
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
}
