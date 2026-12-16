package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"

	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	invmcp "github.com/daniel-vuky/ops-copilot/internal/investigator/adapters/mcpsdk"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/nrtools"
	"github.com/daniel-vuky/ops-copilot/internal/nrtools/adapters/nerdgraph"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
)

// investigatorTools returns the tools of the investigator: the filtered
// document tools over docs (ADR 0021 decision 11).
func investigatorTools(docs *knowledge.Service) []investigator.Tool {
	return investigator.DocumentTools(docstools.NewFiltered(docs))
}

// newNewRelicAPI returns the binary's client for New Relic: the NerdGraph
// client of cfg's key, account and region, sending ops-copilot/<version> as
// its User-Agent (ADR 0022 decisions 2 and 8). Building it makes no call, and
// its errors quote no value. TestMain replaces it with a fake, so no test
// reaches New Relic.
var newNewRelicAPI = func(cfg config.Config) (nrtools.API, error) {
	client, err := nerdgraph.New(nerdgraph.Options{
		Key:       cfg.NewRelicUserAPIKey,
		AccountID: cfg.NewRelicAccountID,
		Region:    cfg.NewRelicRegion,
		UserAgent: userAgent(),
	})
	if err != nil {
		return nil, err // not client, which is a typed nil
	}
	return client, nil
}

// newRelicTools returns the investigator's four New Relic tools, or nil when
// cfg does not set New Relic up, and logs which of the two it is and nothing
// else of the configuration (ADR 0022 decision 8). The client has no goroutine
// and needs no shutdown step: the end of a run cancels its calls. A failure is
// a *startError.
func newRelicTools(ctx context.Context, cfg config.Config, logger *slog.Logger) ([]investigator.Tool, error) {
	const msg = "new relic tools"
	if !cfg.NewRelicConfigured() {
		logger.LogAttrs(ctx, slog.LevelInfo, msg, slog.Bool("enabled", false))
		return nil, nil
	}
	api, err := newNewRelicAPI(cfg)
	if err != nil {
		return nil, &startError{msg: "new relic client setup failed", err: err}
	}
	logger.LogAttrs(ctx, slog.LevelInfo, msg, slog.Bool("enabled", true))
	return investigator.NewRelicTools(nrtools.New(api, cfg.NewRelicAccountID, clock.System{})), nil
}

// investigatorEndpoint is the investigator's tool set, its runs and the
// internal MCP endpoint that serves the tools to a run (ADR 0021 decisions 1,
// 6 and 7), listening since startInvestigator returned it.
type investigatorEndpoint struct {
	// Toolset is the one way to run a tool, on the endpoint and in-process.
	Toolset *investigator.Toolset
	// Runs opens the runs, whose tokens are the only credentials of the
	// endpoint.
	Runs *investigator.Runs
	// URL is the endpoint's, http://127.0.0.1:<port>/mcp.
	URL string

	ln  net.Listener
	srv *httpserver.Server
}

// startInvestigator builds the tool set over tools and opens the endpoint's
// listener on a free port of 127.0.0.1, whose address it logs with the
// number of tools (ADR 0021 decision 7). The endpoint has an http.Server of
// its own, without the access log, the routes and the readiness of the public
// port. Nothing is served until Serve runs; Close releases the listener when
// it never does. A failure is a *startError and leaves no listener open.
func startInvestigator(ctx context.Context, logger *slog.Logger, tools ...investigator.Tool) (*investigatorEndpoint, error) {
	set, err := investigator.NewToolset(investigator.Options{Logger: logger}, tools...)
	if err != nil {
		return nil, &startError{msg: "investigator tools setup failed", err: err}
	}
	runs := investigator.NewRuns()
	ln, err := invmcp.Listen(ctx)
	if err != nil {
		return nil, &startError{msg: "investigator endpoint listen failed", err: err}
	}
	srv := httpserver.NewServer(invmcp.NewHandler(invmcp.Options{
		Toolset: set,
		Runs:    runs,
		Addr:    invmcp.Addr(ln),
		Version: version,
		Logger:  logger,
	}), nil, logger.With(slog.String("server", "investigator")))
	// "OPTIONS *" goes through the endpoint's checks too (decision 8),
	// instead of net/http's empty 200.
	srv.HTTP().DisableGeneralOptionsHandler = true
	logger.LogAttrs(ctx, slog.LevelInfo, "investigator endpoint listening",
		slog.String("addr", ln.Addr().String()), slog.Int("tools", len(set.Tools())))
	return &investigatorEndpoint{Toolset: set, Runs: runs, URL: invmcp.URL(ln), ln: ln, srv: srv}, nil
}

// Serve serves the endpoint until ctx ends. Then it ends every run, so calls
// in flight answer that their run has ended and no new run opens, and only
// after that drains the server (ADR 0021 decision 7). Ending the runs waits
// for a step being recorded, which no timeout here bounds: a recorder must
// bound itself. When the server stops by itself, Serve ends every run too and
// returns the server's error. It closes the listener. Call it once.
func (e *investigatorEndpoint) Serve(ctx context.Context) error {
	// The server's own context, which ends once every run has.
	srvCtx, drain := context.WithCancel(context.WithoutCancel(ctx))
	defer drain()
	stop := context.AfterFunc(ctx, func() {
		e.Runs.CloseAll()
		drain()
	})
	defer stop()

	err := e.srv.Run(srvCtx, e.ln)
	e.Runs.CloseAll()
	if err != nil {
		return fmt.Errorf("investigator endpoint: %w", err)
	}
	return nil
}

// Close ends every run and closes the listener, for a start that fails before
// Serve. After Serve it does nothing.
func (e *investigatorEndpoint) Close() error {
	e.Runs.CloseAll()
	if err := e.ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}
