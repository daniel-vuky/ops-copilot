package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/anthropicapi"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/claudecli"
	invsqlite "github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// newInvestigatorAdapter returns the investigator adapter of cfg's
// INVESTIGATOR mode: for cli the Claude CLI on the internal MCP endpoint at
// endpoint (ADR 0029 decision 1), for api newAnthropicAdapter's (ADR 0033), and
// with no mode nil, since investigations are off (ADR 0024 decision 3). "None"
// is an untyped nil interface, never a nil pointer of an adapter type, which
// would defeat runsDeps' warning and the run service's nil check (as
// newNewRelicAPI returns nil, not its typed nil client). Building the adapter
// starts nothing. Tests replace it.
var newInvestigatorAdapter = func(cfg config.Config, endpoint string, logger *slog.Logger) (investigations.Investigator, error) {
	switch cfg.Investigator {
	case "cli":
		adapter, err := claudecli.New(cliOptions(endpoint, logger))
		if err != nil {
			return nil, err // not adapter, which is a typed nil
		}
		return adapter, nil
	case "api":
		return newAnthropicAdapter(cfg, logger)
	default:
		return nil, nil
	}
}

// newAnthropicAdapter returns the binary's api investigator: the Anthropic
// Messages API with cfg's key, sending ops-copilot/<version> as its User-Agent
// (ADR 0033 decisions 2 and 3). Building it makes no request, and its errors
// quote no value; with one it returns an untyped nil. TestMain replaces it with
// a fake, so no test reaches the API.
var newAnthropicAdapter = func(cfg config.Config, logger *slog.Logger) (investigations.Investigator, error) {
	adapter, err := anthropicapi.New(anthropicapi.Options{
		Key:       cfg.AnthropicAPIKey,
		UserAgent: userAgent(),
		Logger:    logger,
	})
	if err != nil {
		return nil, err // not adapter, which is a typed nil
	}
	return adapter, nil
}

// cliOptions returns the options of the binary's Claude CLI adapter. It sets
// no other: the rest are for tests, and one of them could switch off a part of
// the start-up check (ADR 0029 decisions 1 and 6).
func cliOptions(endpoint string, logger *slog.Logger) claudecli.Options {
	return claudecli.Options{Endpoint: endpoint, Logger: logger}
}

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
// queue, notifySvc for the queue_full notification (decision 8), the report
// notifications (ADR 0030 decision 4), the channels a resend needs
// (decision 6 there) and the notices to cfg's admins (ADR 0029 decision 8),
// projSvc for the project and recipients of the first two (runProjects),
// and inv's runs and tool set for the attempts (decision 12.3). Its
// investigator is newInvestigatorAdapter's for cfg and inv's URL; with none
// it logs one warning, which names only the mode, and the service fails
// each run with investigator_off. Its model, budget and concurrency are
// cfg's (decision 4).
//
// It also returns the investigatorMode of that one adapter choice, for
// httpDeps.InvestigatorMode, so the screen never shows a mode the runs do
// not have.
//
// It registers the investigation.run kind on sched (decision 11). Call it
// after startInvestigator, then call the service's ResetAtStart before
// sched.Recover (decision 12.6), give the service to monitoringDeps and
// newHTTPHandler, and run its CheckInvestigator beside inv.Serve: until that
// check ends, the runs wait (ADR 0029 decision 7). The service needs no
// shutdown step: inv.Serve ends every run first (ADR 0021 decision 7), then
// the scheduler's drain ends the attempts (ADR 0006 §8). A failure is a
// *startError.
func runsDeps(ctx context.Context, cfg config.Config, db *sqlite.DB, clk clock.Clock, sched *jobs.Scheduler,
	logger *slog.Logger, notifySvc *notify.Service, projSvc *projects.Service, inv *investigatorEndpoint,
) (*investigations.RunService, string, error) {
	store := invsqlite.NewStore(db)
	adapter, err := newInvestigatorAdapter(cfg, inv.URL, logger)
	if err != nil {
		return nil, "", &startError{msg: "investigator setup failed", err: err}
	}
	svc, err := investigations.NewRunService(investigations.RunServiceDeps{
		Investigations: store,
		Runs:           store,
		Deliveries:     store,
		Tx:             db,
		Jobs:           sched,
		Notify:         notifySvc,
		Channels:       notifySvc.Targets(),
		Admins:         cfg.AdminEmails,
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
// read inside the ingest Write that queues a run, or the Write that ends one
// (ADR 0030 §3). Any failure, an unknown project included, is a
// *projectReadError, whose text holds the id only; it rolls that Write back,
// which answers 503 for an ingest (ADR 0024 §8, ADR 0015 §11).
type runProjects struct{ svc *projects.Service }

// NameAndRecipients returns project id's name and report recipients.
func (p runProjects) NameAndRecipients(ctx context.Context, id int64) (string, []string, error) {
	pr, err := p.svc.Get(ctx, id)
	if err != nil {
		return "", nil, &projectReadError{id: id, err: err}
	}
	return pr.Name, pr.Recipients, nil
}
