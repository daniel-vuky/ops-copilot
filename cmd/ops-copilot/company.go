package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/companymcp/adapters/mcpclient"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// newCompanyMCP returns the binary's client for the company MCP: the MCP
// client of cfg's URL and token, sending ops-copilot/<version> as its
// User-Agent (ADR 0023 decisions 1 and 8). Building it makes no call, and its
// errors quote no value. TestMain replaces it with a fake, so no test reaches
// a company MCP.
var newCompanyMCP = func(cfg config.Config) (companymcp.Server, error) {
	client, err := mcpclient.New(mcpclient.Options{
		URL:       cfg.CompanyMCPURL,
		Token:     cfg.CompanyMCPToken,
		UserAgent: userAgent(),
		Version:   version,
	})
	if err != nil {
		return nil, err // not client, which is a typed nil
	}
	return client, nil
}

// companyMCPProxy returns the proxy to the company MCP, which reads the
// repositories of a project from projs, or nil when cfg does not set the
// company MCP up. It logs which of the two it is and the number of tools named,
// and nothing else of the configuration (ADR 0023 decision 2).
//
// The proxy knows no tool until its Run has asked for them, and has nothing to
// close: Run returns when its context ends, and the end of a run cancels its
// calls. A failure is a *startError.
func companyMCPProxy(ctx context.Context, cfg config.Config, logger *slog.Logger,
	projs *projects.Service,
) (*companymcp.Proxy, error) {
	const msg = "company mcp"
	if !cfg.CompanyMCPConfigured() {
		logger.LogAttrs(ctx, slog.LevelInfo, msg, slog.Bool("enabled", false))
		return nil, nil
	}
	server, err := newCompanyMCP(cfg)
	if err != nil {
		return nil, &startError{msg: "company mcp client setup failed", err: err}
	}
	proxy, err := companymcp.New(companymcp.Options{
		Server:       server,
		Repositories: projectRepositories{svc: projs},
		Tools:        cfg.CompanyMCPTools,
		RepoArg:      cfg.CompanyMCPRepoArg,
		Clock:        clock.System{},
		Logger:       logger,
	})
	if err != nil {
		return nil, &startError{msg: "company mcp proxy setup failed", err: err}
	}
	logger.LogAttrs(ctx, slog.LevelInfo, msg, slog.Bool("enabled", true), slog.Int("tools", len(cfg.CompanyMCPTools)))
	return proxy, nil
}

// projectRepositories adapts projects.Service.Get to companymcp.Repositories:
// a missing project has no repository and is no error (ADR 0023 decision 6).
type projectRepositories struct{ svc *projects.Service }

// Repositories returns the repositories of the project as they are stored now.
func (p projectRepositories) Repositories(ctx context.Context, projectID int64) ([]string, error) {
	project, err := p.svc.Get(ctx, projectID)
	switch {
	case err == nil:
		return project.Repositories, nil
	case errors.Is(err, projects.ErrNotFound):
		return nil, nil
	}
	return nil, err
}
