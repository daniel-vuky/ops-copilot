package httpapi

import (
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
)

// RegisterHooksWithTimings is RegisterHooks with the slot wait, the ingest
// deadline and the body base of the read deadline set by the test, so
// timing tests run in milliseconds. Production code uses RegisterHooks.
func RegisterHooksWithTimings(r *httpserver.Router, svc *monitoring.Service,
	slotWait, ingestTimeout, bodyBase time.Duration,
) {
	registerHooks(r, svc, hookTimings{slotWait: slotWait, ingestTimeout: ingestTimeout, bodyBase: bodyBase})
}
