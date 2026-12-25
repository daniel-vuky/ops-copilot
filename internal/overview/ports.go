package overview

import (
	"context"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
)

// The ports are the reads of ADR 0031 decision 1. The alerts and the runs
// are read through investigations.OverviewReader.

// InvestigatorState tells the state of the investigator (ADR 0029 decision
// 7). *investigations.RunService implements it.
type InvestigatorState interface {
	InvestigatorState() investigations.InvestigatorState
}

// CVE reads the findings and the scans. *cve.Service implements it.
type CVE interface {
	Overview(ctx context.Context) (cve.Overview, error)
	// NewUrgentCount returns the number of New findings of severity high
	// or critical.
	NewUrgentCount(ctx context.Context) (int64, error)
}

// Documents totals the live documents. *knowledge.Service implements it.
type Documents interface {
	Totals(ctx context.Context) (knowledge.Totals, error)
}

// Webhooks tells of every alert source whether it is set and when it last
// accepted a call. *monitoring.Service implements it.
type Webhooks interface {
	Calls(ctx context.Context) ([]monitoring.SourceCalls, error)
}

// Channels reads the states of the notification channels (ADR 0017 decision
// 18). *notify.Service implements it.
type Channels interface {
	Channels(ctx context.Context) ([]notify.ChannelStatus, error)
}

// Scheduler tells the state of the job scheduler from memory (ADR 0031
// decision 12). *jobs.Scheduler implements it.
type Scheduler interface {
	Status() jobs.Status
}

// Company tells the state of the company MCP (ADR 0023 decision 9).
// *companymcp.Proxy implements it, a nil one too: it is off.
type Company interface {
	Status() companymcp.Status
}
