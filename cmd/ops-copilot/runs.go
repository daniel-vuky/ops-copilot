package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	invsqlite "github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// newInvestigatorAdapter returns the investigator adapter of cfg's
// INVESTIGATOR mode, or nil when this binary has none for it. "None" must be
// an untyped nil interface, never a nil pointer of an adapter type, which
// would defeat runsDeps' warning and the run service's nil check (as
// newNewRelicAPI returns nil, not its typed nil client). No adapter is in
// this binary yet (UC-22 brings cli, UC-26 api), so it is always nil and
// investigations are off (ADR 0024 decision 3). Tests replace it.
var newInvestigatorAdapter = func(config.Config) investigations.Investigator { return nil }

// msgNoInvestigator is the start's one warning when there is no
// investigator: each run then fails at its first attempt with
// investigator_off (ADR 0024 decision 3).
const msgNoInvestigator = "investigations: no investigator; runs fail with investigator_off"

// investigatorMode is the investigator mode the Investigations screen shows
// (ADR 0027 decision 11): mode, which is INVESTIGATOR, when this binary has
// an adapter for it, else off.
func investigatorMode(mode string, hasAdapter bool) string {
	if hasAdapter && mode != "" {
		return mode
	}
	return "off"
}

// runBudget is the budget of one run under cfg (ADR 0024 decision 4), as
// the run service enforces it and the Investigations screen shows it.
func runBudget(cfg config.Config) investigations.Budget {
	return investigations.Budget{
		Tokens: cfg.InvestigationMaxTokens,
		Turns:  int64(cfg.InvestigationMaxTurns),
		Time:   time.Duration(cfg.InvestigationMaxMinutes) * time.Minute,
	}
}

// runsDeps returns the run service of ADR 0024 on db, with sched as its
// queue, notifySvc for the queue_full notification (decision 8), projSvc
// for that notification's project and recipients (runProjects), and inv's
// runs and tool set for the attempts (decision 12.3). Its investigator is
// newInvestigatorAdapter(cfg); with none it logs one warning, which names
// only the mode, and the service fails each run with investigator_off. Its
// model, budget and concurrency are cfg's (decision 4).
//
// It also returns the investigatorMode of that one adapter choice, for
// httpDeps.InvestigatorMode, so the screen never shows a mode the runs do
// not have.
//
// It registers the investigation.run kind on sched (decision 11). Call it
// after startInvestigator, then call the service's ResetAtStart before
// sched.Recover (decision 12.6), and give the service to monitoringDeps
// and newHTTPHandler. The service needs no shutdown step: inv.Serve ends
// every run first (ADR 0021 decision 7), then the scheduler's drain ends
// the attempts (ADR 0006 §8). A failure is a *startError.
func runsDeps(ctx context.Context, cfg config.Config, db *sqlite.DB, clk clock.Clock, sched *jobs.Scheduler,
	logger *slog.Logger, notifySvc *notify.Service, projSvc *projects.Service, inv *investigatorEndpoint,
) (*investigations.RunService, string, error) {
	store := invsqlite.NewStore(db)
	adapter := newInvestigatorAdapter(cfg)
	svc, err := investigations.NewRunService(investigations.RunServiceDeps{
		Investigations: store,
		Runs:           store,
		Tx:             db,
		Jobs:           sched,
		Notify:         notifySvc,
		Projects:       runProjects{svc: projSvc},
		Clock:          clk,
		Logger:         logger,
		Investigator:   adapter,
		ToolRuns:       inv.Runs,
		Tools:          inv.Toolset,
		Model:          cfg.Model,
		Budget:         runBudget(cfg),
		Concurrency:    cfg.InvestigationConcurrency,
	})
	if err != nil {
		return nil, "", &startError{msg: "investigation run service setup failed", err: err}
	}
	if err := sched.Register(svc.Kind()); err != nil {
		return nil, "", &startError{msg: "job kind registration failed", err: err}
	}
	if adapter == nil {
		mode := cfg.Investigator
		if mode == "" {
			mode = "off"
		}
		logger.LogAttrs(ctx, slog.LevelWarn, msgNoInvestigator, slog.String("investigator", mode))
	}
	return svc, investigatorMode(cfg.Investigator, adapter != nil), nil
}

// runProjects adapts projects.Service.Get to investigations.ProjectNames,
// read inside the ingest Write that queues a run. Any failure, an unknown
// project included, is a *projectReadError, whose text holds the id only;
// it rolls that Write back, which answers 503 (ADR 0024 §8, ADR 0015 §11).
type runProjects struct{ svc *projects.Service }

// NameAndRecipients returns project id's name and report recipients.
func (p runProjects) NameAndRecipients(ctx context.Context, id int64) (string, []string, error) {
	pr, err := p.svc.Get(ctx, id)
	if err != nil {
		return "", nil, &projectReadError{id: id, err: err}
	}
	return pr.Name, pr.Recipients, nil
}
