package main

import (
	"log/slog"
	"time"

	apikeyssqlite "github.com/daniel-vuky/ops-copilot/internal/apikeys/adapters/sqlite"
	authsqlite "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	invsqlite "github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/sqlite"
	monsqlite "github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	notifysqlite "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/sqlite"
	oauthsqlite "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/retention"
)

// The most rows one Write of the retention job deletes (ADR 0032 §7): an
// investigation can own megabytes and a payload many kilobytes, the other
// rows are small.
const (
	payloadBatch       = 50
	investigationBatch = 10
	rowBatch           = 500
)

// retentionDeps builds the daily retention of ADR 0032 on db with the
// periods of cfg, and registers its platform.retention kind on sched, whose
// daily start is 02:00 in cfg.DisplayLocation. notifySvc deletes the report
// notifications of an old investigation. Call it before sched.Recover (ADR
// 0006 §5), so an attempt a previous run left queued or running is run. It
// needs no shutdown step: an attempt ends on its job's context (ADR 0006
// §8). A failure is a *startError.
func retentionDeps(cfg config.Config, db *sqlite.DB, sched *jobs.Scheduler, logger *slog.Logger,
	notifySvc *notify.Service,
) error {
	rules, err := retentionRules(cfg, db, notifySvc)
	if err != nil {
		return &startError{msg: "retention setup failed", err: err}
	}
	svc, err := retention.New(retention.Deps{
		Rules:    rules,
		Tx:       db,
		Clock:    clock.System{},
		Location: cfg.DisplayLocation,
		Logger:   logger,
	})
	if err != nil {
		return &startError{msg: "retention setup failed", err: err}
	}
	if err := sched.Register(svc.Kind()); err != nil {
		return &startError{msg: "job kind registration failed", err: err}
	}
	return nil
}

// retentionRules returns the rules of ADR 0032 §5 on db, in their order,
// with the periods of cfg. reports deletes the report notifications of the
// investigations that go (§6).
func retentionRules(cfg config.Config, db *sqlite.DB, reports investigations.ReportNotifications) ([]retention.Rule, error) {
	invStore := invsqlite.NewStore(db)
	oldInvestigations, err := investigations.NewRetention(invStore, reports)
	if err != nil {
		return nil, err
	}
	oauthStore := oauthsqlite.NewStore(db)

	const day = 24 * time.Hour
	payload := time.Duration(cfg.WebhookPayloadRetentionDays) * day
	investigation := time.Duration(cfg.InvestigationRetentionDays) * day
	token := time.Duration(cfg.TokenRetentionDays) * day
	return []retention.Rule{
		{Name: "payloads", Keep: payload, Batch: payloadBatch, Delete: invStore.ClearPayloads},
		{Name: "investigations", Keep: investigation, Batch: investigationBatch, Delete: oldInvestigations.Delete},
		{Name: "notifications", Keep: investigation, Batch: rowBatch, Delete: notifysqlite.NewStore(db).DeleteOld},
		{Name: "oauth_connections", Keep: token, Batch: rowBatch, Delete: oauthStore.DeleteEndedConnections},
		{Name: "oauth_tokens", Keep: token, Batch: rowBatch, Delete: oauthStore.DeleteExpiredTokens},
		{Name: "api_keys", Keep: token, Batch: rowBatch, Delete: apikeyssqlite.NewStore(db).DeleteEnded},
		{Name: "webhook_tokens", Keep: token, Batch: rowBatch, Delete: monsqlite.NewStore(db).DeleteReplaced},
		{Name: "sessions", Keep: token, Batch: rowBatch, Delete: authsqlite.NewSessionStore(db).DeleteExpired},
	}, nil
}
