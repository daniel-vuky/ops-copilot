// Command ops-copilot is the single Ops Copilot binary. With no argument it
// loads its configuration from the environment, opens the SQLite store in
// DATA_DIR, puts back in the queue the investigation runs a previous run left
// investigating, requeues the jobs it left running, sweeps the upload folder
// of files no document uses, loads the webhook tokens, and serves the public
// HTTP port, with the embedded OAuth server, the project, declared stack and
// webhook routes, the hook routes that ingest alerts into investigations and
// queue their first run, the run again, stop and resend routes of
// investigation runs, the API key routes, the CVE findings routes, the
// status and dashboard routes the SPA polls, the document tools on /mcp and
// the embedded SPA for every UI path, beside the investigator's internal MCP
// endpoint on 127.0.0.1, the job scheduler, which also runs the daily CVE
// scan, the daily backup, the daily retention and the investigation runs, the
// start-up check of the investigator, and the refresh of the company MCP's
// tools, until SIGINT or SIGTERM.
// "ops-copilot version" prints its version. "ops-copilot extract <type>
// <max text bytes>" is the document extraction child of ADR 0008 §5.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/apikeys"
	apikeyshttp "github.com/daniel-vuky/ops-copilot/internal/apikeys/adapters/httpapi"
	apikeyssqlite "github.com/daniel-vuky/ops-copilot/internal/apikeys/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/auth/adapters/google"
	"github.com/daniel-vuky/ops-copilot/internal/auth/adapters/httpapi"
	authsqlite "github.com/daniel-vuky/ops-copilot/internal/auth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
	"github.com/daniel-vuky/ops-copilot/internal/cve"
	"github.com/daniel-vuky/ops-copilot/internal/cve/adapters/cvss"
	cvehttp "github.com/daniel-vuky/ops-copilot/internal/cve/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/cve/adapters/osv"
	cvesqlite "github.com/daniel-vuky/ops-copilot/internal/cve/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/cve/adapters/zerowire"
	"github.com/daniel-vuky/ops-copilot/internal/docstools"
	"github.com/daniel-vuky/ops-copilot/internal/docstools/adapters/mcpsdk"
	"github.com/daniel-vuky/ops-copilot/internal/investigations"
	"github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/claudecli"
	invhttp "github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/httpapi"
	invsqlite "github.com/daniel-vuky/ops-copilot/internal/investigations/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/investigator"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/blobfs"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/childproc"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/extractor"
	knowhttp "github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/httpapi"
	knowsqlite "github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/azure"
	monhttp "github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/newrelic"
	monsqlite "github.com/daniel-vuky/ops-copilot/internal/monitoring/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/notify"
	"github.com/daniel-vuky/ops-copilot/internal/notify/adapters/googlechat"
	notifyhttp "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/httpapi"
	notifysmtp "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/smtp"
	notifysqlite "github.com/daniel-vuky/ops-copilot/internal/notify/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/oauth"
	oauthhttp "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/httpapi"
	oauthsqlite "github.com/daniel-vuky/ops-copilot/internal/oauth/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/overview"
	overviewhttp "github.com/daniel-vuky/ops-copilot/internal/overview/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/httpserver"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/backup"
	"github.com/daniel-vuky/ops-copilot/internal/platform/backup/adapters/localfs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
	projhttp "github.com/daniel-vuky/ops-copilot/internal/projects/adapters/httpapi"
	projsqlite "github.com/daniel-vuky/ops-copilot/internal/projects/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
	"github.com/daniel-vuky/ops-copilot/internal/serverconfig"
	serverconfighttp "github.com/daniel-vuky/ops-copilot/internal/serverconfig/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/stacks"
	stackhttp "github.com/daniel-vuky/ops-copilot/internal/stacks/adapters/httpapi"
	"github.com/daniel-vuky/ops-copilot/internal/stacks/adapters/manifest"
	stackssqlite "github.com/daniel-vuky/ops-copilot/internal/stacks/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/web"
)

// version is set at build time with -ldflags "-X main.version=<v>": the
// image build (build/image/Dockerfile, make images) sets the commit. make
// build-go does not set it, so a local binary reports "dev".
var version = "dev"

// Exit statuses.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// usage is printed to stderr for an unknown command line.
const usage = "usage: ops-copilot [version | extract <type> <max text bytes>]"

// oomScoreAdjPath is where the extraction child raises its own
// oom_score_adj, so that the kernel kills it before the server (ADR 0008
// §5). Tests point it at a temporary file.
var oomScoreAdjPath = "/proc/self/oom_score_adj"

// googleTimeout bounds every request the binary makes to Google.
const googleTimeout = 10 * time.Second

// The limiter of refused credentials on /mcp, its own instance, never the
// /oauth/token one (ADR 0014 decision 4, as ADR 0007 §2 and 0011 §16):
// 60 counted refusals per minute per client address, at most 10,000
// addresses.
const (
	mcpRefusalLimit  = 60
	mcpRefusalWindow = time.Minute
	mcpMaxAddresses  = 10_000
)

// versionString returns the program name followed by its version.
func versionString() string {
	return "ops-copilot " + version
}

// userAgent returns the User-Agent of the binary's requests to OSV, the Zero
// Wire feed, New Relic, the company MCP and the Anthropic API.
func userAgent() string { return "ops-copilot/" + version }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// After the first signal, restore the default handling so a second one
	// kills the process even if the shutdown hangs.
	context.AfterFunc(ctx, stop)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the whole program behind main, with its inputs and outputs passed
// in for tests. It serves until ctx is done and returns the exit status: 0
// after a clean shutdown or "version", 1 for a configuration error, a store
// that fails to open (including a schema newer than this binary), a
// notification channel or service setup failure, a job kind registration
// or recovery failure, a backup setup failure ("backup setup failed"), a
// retention setup failure ("retention setup failed"), an upload folder that
// cannot be set up or swept, webhook tokens that cannot be loaded, a New
// Relic client that cannot be set up, a company MCP client or proxy that
// cannot be set up, an investigator endpoint that cannot be set up or
// listen, an investigator adapter that cannot be made, an investigation run
// service that cannot be set up or reset at start, an HTTP handler setup
// failure, a listen error, a server or shutdown error of either listener, a
// scheduler error or a store close error, 2 for a usage error.
// A company MCP that cannot be reached is none of them (ADR 0023 decision 4),
// nor is the lack of an investigator, which logs a warning (ADR 0024
// decision 3), nor an investigator whose start-up check fails, which is
// disabled (ADR 0029 decision 7).
//
// Every job kind is registered before the scheduler's Recover, as
// jobs.Scheduler.Register and Recover require: the OAuth cleanup,
// notify.send, cve.scan, platform.backup, platform.retention, doc.extract,
// then investigation.run once the investigator's endpoint exists. The OAuth
// cleanup, cve.scan, platform.backup and platform.retention are recurring
// kinds (ADR 0006 §5).
// The run service's start-up reset comes after them and before
// Recover (ADR 0024 §12.6), the document requeue and the upload sweep
// after Recover.
//
// "extract" is dispatched before the configuration is read: it raises the
// process's oom_score_adj and returns extractor.Run's status for the file
// on stdin.
//
// The server, the investigator's endpoint, the scheduler, the investigator's
// start-up check and, when it is configured, the company MCP's refresh loop
// run side by side; when one stops, the others are stopped too. The store is
// closed on every path after it opens, once all have returned. The server
// serves the SPA embedded by package web; a binary built without a frontend
// build logs a warning and serves the placeholder page instead.
func run(ctx context.Context, args []string, getenv func(string) string,
	stdin io.Reader, stdout, stderr io.Writer,
) (code int) {
	switch {
	case len(args) == 1 && args[0] == "version":
		_, _ = fmt.Fprintln(stdout, versionString())
		return exitOK
	case len(args) >= 1 && args[0] == "extract":
		// The child reads no configuration (ADR 0008 §5). Raising
		// oom_score_adj needs no privilege; where it fails (not Linux) the
		// other limits still apply, so the error is ignored.
		_ = os.WriteFile(oomScoreAdjPath, []byte("1000"), 0o600)
		return extractor.Run(stdin, stdout, stderr, args[1:])
	case len(args) != 0:
		_, _ = fmt.Fprintln(stderr, usage)
		return exitUsage
	}

	cfg, err := config.Load(getenv)
	if err != nil {
		// Each joined *config.VarError is "<VAR>: <reason>" on its own line
		// and never holds the raw value.
		_, _ = fmt.Fprintf(stderr, "ops-copilot: invalid configuration:\n%v\n", err)
		return exitError
	}

	logger := logging.New(stdout, cfg.LogLevel)
	slog.SetDefault(logger)
	logger.LogAttrs(ctx, slog.LevelInfo, "config loaded",
		append(cfg.LogAttrs(), slog.String("version", version))...)
	if len(cfg.AdminEmails) == 0 {
		// Allowed: the binary still serves members; no one can reach an
		// admin-only route until ADMIN_EMAILS lists someone.
		logger.LogAttrs(ctx, slog.LevelWarn, "no admins configured")
	}
	if cfg.TrustedIPHeader == "" {
		// Allowed: without a proxy the peer address is the client's (ADR
		// 0037 decision 8).
		logger.LogAttrs(ctx, slog.LevelWarn,
			"TRUSTED_IP_HEADER is not set: behind a proxy, all clients share one rate limit")
	}

	db, err := sqlite.Open(ctx, sqlite.Options{Dir: cfg.DataDir, Logger: logger})
	if err != nil {
		logger.LogAttrs(ctx, slog.LevelError, "store open failed", slog.Any("error", err))
		return exitError
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.LogAttrs(ctx, slog.LevelError, "store close failed", slog.Any("error", err))
			if code == exitOK {
				code = exitError
			}
		}
	}()
	logger.LogAttrs(ctx, slog.LevelInfo, "store opened", slog.String("path", db.Path()))

	sched := newScheduler(db, clock.System{}, logger)
	// The OAuth server's recurring cleanup kind is registered here, before
	// sched.Recover (ADR 0006 §5, ADR 0011 §10).
	oauthSvc := newOAuthService(cfg, db, clock.System{}, logger)
	if err := sched.Register(oauthSvc.CleanupKind()); err != nil {
		logger.LogAttrs(ctx, slog.LevelError, "job kind registration failed", slog.Any("error", err))
		return exitError
	}
	// The notifications service registers its notify.send kind here too,
	// before Recover, so a send a previous run left is dispatched (ADR 0017
	// decision 12).
	notifySvc, err := notifyDeps(cfg, db, clock.System{}, sched, logger)
	if err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	// One projects service serves /api/projects, matches alerts to
	// projects (ADR 0015 §10), names the projects of CVE findings and gives
	// the company MCP proxy their repositories.
	projSvc := newProjectsService(cfg, db, clock.System{})
	// The declared stacks of those projects (ADR 0016), judged through the
	// same projects service, and the inputs of the CVE scan.
	stackSvc := newStacksService(cfg, db, clock.System{}, logger, projSvc)
	// The CVE service registers its cve.scan kind here, before Recover, so
	// a scan a previous run left is run (ADR 0020 decision 2).
	cveSvc, err := cveDeps(cfg, db, clock.System{}, sched, logger, stackSvc, projSvc, notifySvc, newCVESources(cfg))
	if err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	// The daily backup registers its platform.backup kind here, before
	// Recover, so a backup a previous run left is run (ADR 0025 decision 2).
	if err := backupDeps(cfg, db, sched, logger); err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	// The daily retention registers its platform.retention kind here, before
	// Recover, so an attempt a previous run left is run (ADR 0032 decision 2).
	if err := retentionDeps(cfg, db, sched, logger, notifySvc); err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	// The document library registers its doc.extract kind here; it is
	// started after sched.Recover (knowledgeStart).
	docs, err := knowledgeDeps(cfg, db, sched, logger)
	if err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	// The New Relic tools are for the investigator only, and only when New
	// Relic is configured (ADR 0022 decisions 1 and 8).
	nrTools, err := newRelicTools(ctx, cfg, logger)
	if err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	// The company MCP's tools are for the investigator only too, and only
	// when it is configured (ADR 0023 decisions 1 and 2).
	company, err := companyMCPProxy(ctx, cfg, logger, projSvc)
	if err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	// The investigator's endpoint listens before the public port does (ADR
	// 0021 decision 7).
	tools := slices.Concat(investigatorTools(docs), nrTools, investigator.CompanyTools(company))
	inv, err := startInvestigator(ctx, logger, tools...)
	if err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	defer func() { _ = inv.Close() }()
	// The run service runs its attempts on the endpoint's runs and tool set,
	// and registers the investigation.run kind, the last one (ADR 0024
	// decision 11).
	runs, invMode, err := runsDeps(ctx, cfg, db, clock.System{}, sched, logger, notifySvc, projSvc, inv)
	if err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	// Runs a previous run left investigating go back in the queue before
	// Recover requeues their jobs (ADR 0024 §12.6, ADR 0006 §3).
	if err := runs.ResetAtStart(ctx); err != nil {
		logStartError(ctx, logger, &startError{msg: "investigation run reset failed", err: err})
		return exitError
	}
	// Requeues the jobs a previous run left running; every kind is
	// registered by now, as jobs.Scheduler.Recover requires.
	if err := sched.Recover(ctx); err != nil {
		logStartError(ctx, logger, &startError{msg: "job recovery failed", err: err})
		return exitError
	}
	if err := knowledgeStart(ctx, docs, logger); err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}
	// Loaded before the listener opens, so the hook routes never refuse a
	// stored token (ADR 0012 §7). Each investigation ingest opens queues its
	// first run through runs (ADR 0024 §7).
	hooks, err := monitoringDeps(ctx, cfg, db, clock.System{}, logger, projSvc, runs)
	if err != nil {
		logStartError(ctx, logger, err)
		return exitError
	}

	ui := web.App()
	if ui == nil {
		// build/image/smoke.sh fails an image whose logs contain this
		// message; keep the two in step.
		logger.LogAttrs(ctx, slog.LevelWarn, "web UI not embedded; serving the placeholder page")
	}
	ready := &httpserver.Readiness{}
	// Closed when the server starts to shut down (serveSignalling).
	stopping := make(chan struct{})
	handler, err := newHTTPHandler(httpDeps{
		Config: cfg,
		DB:     db,
		Clock:  clock.System{},
		Logger: logger,
		Ready:  ready,
		Provider: google.New(google.Config{
			Issuer:       google.GoogleIssuer,
			ClientID:     cfg.GoogleClientID,
			ClientSecret: cfg.GoogleClientSecret,
			RedirectURL:  cfg.PublicURL + httpapi.GoogleCallbackPath,
			HTTPClient:   newGoogleClient(),
			Clock:        clock.System{},
			Logger:       logger,
		}),
		UI:         ui,
		Knowledge:  docs,
		OAuth:      oauthSvc,
		APIKeys:    newAPIKeysService(cfg, db, clock.System{}, logger),
		Projects:   projSvc,
		Stacks:     stackSvc,
		Monitoring: hooks,
		Notify:     notifySvc,
		CVE:        cveSvc,
		Runs:       runs,
		Scheduler:  sched,
		Company:    company,

		InvestigatorMode: invMode,
		Stopping:         stopping,
	})
	if err != nil {
		logger.LogAttrs(ctx, slog.LevelError, "http handler setup failed", slog.Any("error", err))
		return exitError
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", cfg.ListenAddr)
	if err != nil {
		logger.LogAttrs(ctx, slog.LevelError, "listen failed",
			slog.String("addr", cfg.ListenAddr), slog.Any("error", err))
		return exitError
	}
	logger.LogAttrs(ctx, slog.LevelInfo, "listening", slog.String("addr", ln.Addr().String()))

	srv := httpserver.NewServer(handler, ready, logger)
	serve := func(ctx context.Context) error {
		return serveSignalling(ctx, stopping, func(ctx context.Context) error { return srv.Run(ctx, ln) })
	}
	// The investigator's check needs the endpoint to be served. However it
	// ends, it does not stop the server (ADR 0029 decision 6).
	others := []func(context.Context) error{inv.Serve, sched.Run, runs.CheckInvestigator}
	if company != nil {
		// It asks for the tools now, without holding up the start (ADR 0023
		// decision 4).
		others = append(others, company.Run)
	}
	if err := runTogether(ctx, serve, others...); err != nil {
		logger.LogAttrs(ctx, slog.LevelError, "stopped", slog.Any("error", err))
		return exitError
	}
	logger.LogAttrs(ctx, slog.LevelInfo, "stopped")
	return exitOK
}

// httpDeps are what newHTTPHandler builds the public port's handler from.
type httpDeps struct {
	// Config gives the allowlist, the admins and TRUSTED_IP_HEADER.
	Config config.Config
	// DB holds the sessions and runs their write transactions.
	DB *sqlite.DB
	// Clock gives "now" to sign-in, sessions, the callback limiter, the
	// OAuth routes' limiters and the /mcp limiter.
	Clock clock.Clock
	// Logger is the base logger of the router and the sign-in lines.
	Logger *slog.Logger
	// Ready drives /healthz.
	Ready *httpserver.Readiness
	// Provider is the identity provider people sign in with: Google in
	// the binary, a fake in tests.
	Provider auth.IdentityProvider
	// UI is the embedded SPA build; nil serves the placeholder page.
	UI fs.FS
	// Knowledge is the document library served under /api/documents and,
	// with OAuth and APIKeys, through the tools on /mcp; nil mounts no
	// document route and no /mcp (newMCPHandler).
	Knowledge *knowledge.Service
	// OAuth is the embedded OAuth server (ADR 0011), built on the same
	// Config.PublicURL by newOAuthService; nil mounts no OAuth route and
	// no /mcp (newMCPHandler).
	OAuth *oauth.Service
	// APIKeys is the API key service (ADR 0014 decision 8), built on the
	// same DB, clock and allowlist by newAPIKeysService: it serves
	// /api/keys and checks keys on /mcp. nil mounts no key route and no
	// /mcp (newMCPHandler), for OAuth tokens too.
	APIKeys *apikeys.Service
	// Projects is served under /api/projects (ADR 0012 §4); nil mounts no
	// project route.
	Projects *projects.Service
	// Stacks is served under /api/projects/{id}/stack (ADR 0016 decision
	// 14); nil mounts no stack route. Its MaxBodyBytes counts in the drain
	// limit.
	Stacks *stacks.Service
	// Monitoring is the webhook service (ADR 0012 §5–§8), already loaded:
	// it serves the admin API under /api/webhooks and the two hook routes
	// under /hooks/. nil mounts neither, and every /hooks/ path answers the
	// router's hook 404.
	Monitoring *monitoring.Service
	// Notify is the notifications service (ADR 0017), built by notifyDeps:
	// it serves /api/notifications (decision 18). nil mounts no
	// notifications route.
	Notify *notify.Service
	// CVE is the CVE service (ADR 0020), built by cveDeps: it serves
	// /api/cve (decision 16) and the Zero Wire row's last fetch in the
	// server configuration view (decision 21). nil mounts no /api/cve
	// route and answers that last fetch as null.
	CVE *cve.Service
	// Runs is the investigation run service (ADR 0024), built by runsDeps:
	// it serves the run again and stop routes (decision 14) and the resend
	// route (ADR 0030 decision 6). When it is set, the Investigations
	// screen's reads are mounted too, on DB (ADR 0027 decisions 3 to 5),
	// and show the channels of Notify. nil mounts none of them.
	Runs *investigations.RunService
	// Scheduler is the job scheduler, whose Recover has returned: the
	// overview shows its state and last run (ADR 0031 decision 12).
	//
	// The overview's routes, GET /api/status and GET /api/dashboard, are
	// mounted when Runs, CVE, Knowledge, Monitoring, Notify and Scheduler
	// are all set.
	Scheduler *jobs.Scheduler
	// Company is the proxy to the company MCP, whose state the overview
	// shows (ADR 0031 decision 3); nil is not configured and shown as off.
	Company *companymcp.Proxy
	// InvestigatorMode is the mode runsDeps returned with Runs: cli, api
	// or off. The Investigations screen (ADR 0027 decision 11), the server
	// configuration view (ADR 0029 decision 13) and the overview (ADR 0031
	// decision 1) show it; "" is shown as off.
	InvestigatorMode string
	// Stopping is closed when the server starts to shut down, so drains
	// of refused /api bodies stop at once (ADR 0009 §3); nil means never.
	Stopping <-chan struct{}
	// MCPToolTimeout is the budget of one /mcp tool call (ADR 0014
	// decision 7); 0 means mcpsdk.DefaultToolTimeout, the 10 seconds of
	// the ADR. Only tests set it.
	MCPToolTimeout time.Duration
}

// newHTTPHandler returns the handler of the public port: the router with
// the SPA, /healthz, the /oauth/google/* sign-in routes, the OAuth server's
// metadata, /oauth/* and consent routes when d.OAuth is set (ADR 0011 §2,
// each POST behind the 16 KiB body policy of httpserver.OAuthBodyLimits),
// the two webhook routes when d.Monitoring is set (ADR 0012 §7), the
// document tools on /mcp when d.Knowledge, d.OAuth and d.APIKeys are all
// set (newMCPHandler, ADR 0014 decisions 2–4), and all of /api behind the
// single guard (ADR 0007 §6), itself behind the body policy of ADR 0009:
// documents, projects, declared stacks, the webhooks admin API, the
// notifications API, the CVE findings, the run again, stop and resend
// routes of investigation runs (ADR 0024 decision 14, ADR 0030 decision 6)
// with the Investigations screen's GET /api/investigations, GET
// /api/investigations/{id} and GET
// /api/investigations/{id}/runs/{number}/steps/{seq} (ADR 0027 decisions 3
// to 5), API keys and MCP connections, each when its service is set, the
// overview's GET /api/status and GET /api/dashboard (ADR 0031 decisions 3
// and 4) when every service they read is set, and the read-only server
// configuration view built from d.Config (ADR 0019), always, with the Zero
// Wire row's last fetch from d.CVE. The policy's drain limit is the largest
// /api body bound (ADR 0009 §3, ADR 0016 decision 7): the larger of
// d.Knowledge's MaxBodyBytes (knowledge.BodySlack without a library) and
// d.Stacks' MaxBodyBytes, the upload bounds, which are above the 64 KiB of the
// project, webhook and notification test routes, the 4 KiB of a hand entry,
// of a key create and of a CVE ignore (ADR 0020 decision 16), and the run
// routes, the screen's three GET routes and the overview's two, which read
// no body (ADR 0024 decisions 9 and 10, ADR 0027 decision 2, ADR 0030
// decision 6, ADR 0031 decision 2), so a later /api route with a larger
// bound must raise it here.
// Sessions live in d.DB; the login cookie is sealed with a key made here,
// so one handler is built per process (ADR 0007 §3). It fails only when
// that key cannot be made.
func newHTTPHandler(d httpDeps) (http.Handler, error) {
	sealer, err := auth.NewLoginSealer()
	if err != nil {
		return nil, fmt.Errorf("login sealer: %w", err)
	}
	svc := auth.NewService(auth.ServiceDeps{
		Sessions:  authsqlite.NewSessionStore(d.DB),
		Provider:  d.Provider,
		Tx:        d.DB,
		Clock:     d.Clock,
		Allowlist: newAllowlist(d.Config),
		Sealer:    sealer,
	})
	signIn := httpapi.New(svc, httpapi.Options{
		TrustedIPHeader: d.Config.TrustedIPHeader,
		Logger:          d.Logger,
		Clock:           d.Clock,
		PublicURL:       d.Config.PublicURL,
	})
	drainLimit := int64(knowledge.BodySlack)
	if d.Knowledge != nil {
		knowhttp.Register(signIn, d.Knowledge, d.Config.DisplayTZ)
		drainLimit = d.Knowledge.MaxBodyBytes()
	}
	if d.Projects != nil {
		projhttp.Register(signIn, d.Projects)
	}
	if d.Stacks != nil {
		stackhttp.Register(signIn, d.Stacks, d.Config.DisplayTZ)
		drainLimit = max(drainLimit, d.Stacks.MaxBodyBytes())
	}
	if d.Monitoring != nil {
		monhttp.Register(signIn, d.Monitoring, d.Config.DisplayTZ)
	}
	if d.Notify != nil {
		notifyhttp.Register(signIn, d.Notify, d.Config.DisplayTZ)
	}
	if d.APIKeys != nil {
		apikeyshttp.Register(signIn, d.APIKeys, d.Config.DisplayTZ)
	}
	// A nil *cve.Service must not become a non-nil interface: the view
	// answers a nil port as last_fetched_at null (ADR 0020 decision 21).
	var zwStatus serverconfig.ZeroWireStatus
	if d.CVE != nil {
		cvehttp.Register(signIn, d.CVE, d.Config.DisplayTZ)
		zwStatus = d.CVE
	}
	// The process logger, whose handler redacts /hooks/ paths, takes the
	// fault lines of the run, screen and overview routes (ADR 0013).
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if d.Runs != nil {
		invhttp.Register(signIn, d.Runs, logger)
		var channels []notify.ChannelTarget
		if d.Notify != nil {
			channels = d.Notify.Targets()
		}
		invhttp.RegisterScreen(signIn, invsqlite.NewStore(d.DB), invhttp.ScreenSettings{
			Mode:      d.InvestigatorMode,
			Model:     d.Config.Model,
			Budget:    runBudget(d.Config),
			DisplayTZ: d.Config.DisplayTZ,
			Channels:  channels,
		}, logger)
	}
	if d.Runs != nil && d.CVE != nil && d.Knowledge != nil && d.Monitoring != nil && d.Notify != nil && d.Scheduler != nil {
		overviewhttp.Register(signIn, overview.New(overview.Deps{
			Investigations: invsqlite.NewStore(d.DB),
			Investigator:   d.Runs,
			CVE:            d.CVE,
			Documents:      d.Knowledge,
			Webhooks:       d.Monitoring,
			Channels:       d.Notify,
			Scheduler:      d.Scheduler,
			Company:        d.Company, // a nil proxy says off
			Clock:          d.Clock,
			Settings: overview.Settings{
				Mode:        d.InvestigatorMode,
				Budget:      runBudget(d.Config),
				Concurrency: d.Config.InvestigationConcurrency,
				DisplayTZ:   d.Config.DisplayTZ,
			},
		}), logger)
	}
	// The row's mode is the one the runs have, never INVESTIGATOR (ADR 0029
	// decision 13).
	view := serverconfig.FromConfig(d.Config, investigations.MaxWaitingRuns,
		serverconfig.Investigator{Mode: d.InvestigatorMode, CLIVersion: claudecli.Version})
	serverconfighttp.Register(signIn, view, zwStatus, d.Config.DisplayTZ)
	api := httpserver.BodyLimits{
		DrainLimit: drainLimit,
		Base:       httpserver.DefaultBodyBase,
		MinRate:    httpserver.DefaultBodyMinRate,
		MaxDrains:  httpserver.DefaultMaxDrains,
		Done:       d.Stopping,
	}.Wrap(signIn.API())
	router := httpserver.NewRouter(d.Logger, d.Ready, httpserver.SPAHandler(d.UI), api, newMCPHandler(d))
	signIn.RegisterOAuth(router)
	if d.Monitoring != nil {
		monhttp.RegisterHooks(router, d.Monitoring)
	}
	// Register uses httpserver.OAuthBodyLimits with the ADR 0009 §2 base
	// and rate when BodyBase and BodyMinRate are left 0. It also mounts
	// the MCP connections API behind the guard (ADR 0014 decision 9).
	oauthhttp.Register(router, d.OAuth, svc, signIn, oauthhttp.Options{
		PublicURL:       d.Config.PublicURL,
		TrustedIPHeader: d.Config.TrustedIPHeader,
		Clock:           d.Clock,
		Logger:          d.Logger,
		DisplayTZ:       d.Config.DisplayTZ,
	})
	return router, nil
}

// newMCPHandler returns the /mcp handler of ADR 0014: the document tools
// over d.Knowledge (decision 7) behind the /mcp middleware (decisions
// 2–4), whose credential checker is mcpChecker on d.OAuth and d.APIKeys
// and whose limiter of refused credentials is a new instance of its own
// (decision 4), timed by d.Clock. It returns nil, so /mcp keeps the
// router's 404, unless d.Knowledge, d.OAuth and d.APIKeys are all set.
func newMCPHandler(d httpDeps) http.Handler {
	if d.Knowledge == nil || d.OAuth == nil || d.APIKeys == nil {
		return nil
	}
	logger := d.Logger
	if logger == nil {
		logger = slog.Default()
	}
	clk := d.Clock
	if clk == nil {
		clk = clock.System{}
	}
	return mcpsdk.NewHandler(docstools.New(d.Knowledge), mcpsdk.HandlerOptions{
		Middleware: mcpsdk.MiddlewareOptions{
			PublicURL:       d.Config.PublicURL,
			Checker:         mcpChecker{oauth: d.OAuth, keys: d.APIKeys},
			Limiter:         httpserver.NewRateLimiter(mcpRefusalLimit, mcpRefusalWindow, mcpMaxAddresses, clk),
			TrustedIPHeader: d.Config.TrustedIPHeader,
			Logger:          logger,
		},
		Version:     version,
		Logger:      logger,
		ToolTimeout: d.MCPToolTimeout,
	})
}

// newOAuthService returns the embedded OAuth server's domain (ADR 0011) on
// db, with the allowlist of cfg and cfg.PublicURL as its issuer, the same
// PUBLIC_URL newHTTPHandler gives the routes.
func newOAuthService(cfg config.Config, db *sqlite.DB, clk clock.Clock, logger *slog.Logger) *oauth.Service {
	return oauth.NewService(oauth.ServiceDeps{
		Repo:      oauthsqlite.NewStore(db),
		Tx:        db,
		Clock:     clk,
		Allowlist: newAllowlist(cfg),
		PublicURL: cfg.PublicURL,
		Logger:    logger,
	})
}

// newAPIKeysService returns the API key domain (ADR 0014 decision 8) on
// db, with the allowlist of cfg, which admits a key's owner on every check
// (ADR 0007 §1), the same allowlist web sign-in and the OAuth server check.
func newAPIKeysService(cfg config.Config, db *sqlite.DB, clk clock.Clock, logger *slog.Logger) *apikeys.Service {
	return apikeys.NewService(apikeys.ServiceDeps{
		Repo:      apikeyssqlite.NewStore(db),
		Tx:        db,
		Clock:     clk,
		Allowlist: newAllowlist(cfg),
		Logger:    logger,
	})
}

// newProjectsService returns the projects domain (ADR 0012 §1–§4) on db.
// Report recipients pass the mail-recipient check of cfg's allowlist
// (ADR 0012 §3).
func newProjectsService(cfg config.Config, db *sqlite.DB, clk clock.Clock) *projects.Service {
	return projects.NewService(projects.ServiceDeps{
		Repo:         projsqlite.NewStore(db),
		Tx:           db,
		Clock:        clk,
		ReceivesMail: newAllowlist(cfg).ReceivesMail,
	})
}

// newStacksService returns the declared stacks domain (ADR 0016) on db,
// with the parsers of internal/stacks/adapters/manifest and
// STACK_MAX_FILE_MB as its file limit. A project exists when projSvc finds
// it; projSvc must be the one that serves /api/projects. Its one line per
// change goes to logger.
func newStacksService(cfg config.Config, db *sqlite.DB, clk clock.Clock, logger *slog.Logger,
	projSvc *projects.Service,
) *stacks.Service {
	return stacks.NewService(stacks.ServiceDeps{
		Repo:         stackssqlite.NewStore(db),
		Tx:           db,
		Clock:        clk,
		Parser:       manifest.New(),
		Projects:     projectExists(projSvc),
		Logger:       logger,
		MaxFileBytes: cfg.StackMaxFileBytes,
	})
}

// projectExists adapts projSvc.Get to stacks.ProjectExists:
// projects.ErrNotFound is false and no error.
func projectExists(projSvc *projects.Service) stacks.ProjectExists {
	return func(ctx context.Context, id int64) (bool, error) {
		_, err := projSvc.Get(ctx, id)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, projects.ErrNotFound):
			return false, nil
		}
		return false, err
	}
}

// monitoringDeps returns the webhook service of ADR 0012 §5–§8 on db, with
// cfg.PublicURL as the origin of its URLs, after loading the current token
// of every source into memory (§7). Its alert ingest (ADR 0015 §1) stores
// investigations on db, matches projects through projSvc, reads each
// source's payload with its parser and, when runs is not nil, queues the
// first run of each investigation it opens through runs, inside the
// ingest Write (ADR 0024 §7); a nil runs queues no run. Call it before the
// HTTP listener opens. A load failure is a *startError.
func monitoringDeps(ctx context.Context, cfg config.Config, db *sqlite.DB, clk clock.Clock,
	logger *slog.Logger, projSvc *projects.Service, runs *investigations.RunService,
) (*monitoring.Service, error) {
	// A nil *investigations.RunService must not become a non-nil
	// interface: the ingest tests its RunQueuer against nil.
	var queuer monitoring.RunQueuer
	if runs != nil {
		queuer = runs
	}
	svc := monitoring.NewService(monitoring.ServiceDeps{
		Repo:           monsqlite.NewStore(db),
		Tx:             db,
		Clock:          clk,
		PublicURL:      cfg.PublicURL,
		Logger:         logger,
		Investigations: invsqlite.NewStore(db),
		Projects:       projSvc,
		Runs:           queuer,
		Parsers: map[monitoring.Source]monitoring.Parser{
			monitoring.SourceNewRelic: newrelic.Parse,
			monitoring.SourceAzure:    azure.Parse,
		},
	})
	if err := svc.Load(ctx); err != nil {
		return nil, &startError{msg: "webhook token load failed", err: err}
	}
	return svc, nil
}

// notifyDeps returns the notifications service of ADR 0017 on db, with
// sched as its queue and a Notifier for each channel cfg configures
// (decision 2), and registers its notify.send kind on sched (decision 12).
// Call it before sched.Recover (jobs.Scheduler.Register), so a send a
// previous run left queued or running is dispatched. Recipients are
// re-checked at send time with the mail-recipient check of cfg's
// allowlist (decision 13). A failure is a *startError whose text is fixed
// and never quotes a credential.
func notifyDeps(cfg config.Config, db *sqlite.DB, clk clock.Clock, sched *jobs.Scheduler,
	logger *slog.Logger,
) (*notify.Service, error) {
	notifiers, err := newNotifiers(cfg)
	if err != nil {
		return nil, &startError{msg: "notification channel setup failed", err: err}
	}
	svc, err := notify.NewService(notify.ServiceDeps{
		Repo:         notifysqlite.NewStore(db),
		Tx:           db,
		Clock:        clk,
		Jobs:         sched,
		Notifiers:    notifiers,
		ReceivesMail: newAllowlist(cfg).ReceivesMail,
		PublicURL:    cfg.PublicURL,
		MailFrom:     cfg.SMTPFrom,
		Logger:       logger,
	})
	if err != nil {
		return nil, &startError{msg: "notification service setup failed", err: err}
	}
	if err := sched.Register(svc.SendKind()); err != nil {
		return nil, &startError{msg: "job kind registration failed", err: err}
	}
	return svc, nil
}

// cveSources are the outside sources of the CVE scan: OSV and, when Zero
// Wire is on, its feed (nil when off, ADR 0018 decision 3).
type cveSources struct {
	Advisories cve.Advisories
	Briefings  cve.Briefings
}

// newCVESources returns the binary's CVE sources for cfg: the OSV client
// and, only when ZERO_WIRE_ENABLED, the Zero Wire feed, each sending
// ops-copilot/<version> as its User-Agent. Building them makes no call.
// TestMain replaces it with fakes, so no test reaches either host.
var newCVESources = func(cfg config.Config) cveSources {
	ua := userAgent()
	src := cveSources{Advisories: osv.New(ua)}
	if cfg.ZeroWireEnabled {
		src.Briefings = zerowire.New(ua)
	}
	return src
}

// cveDeps returns the CVE service of ADR 0020 on db, with sched as its
// queue, stackSvc as the scan's inputs, projSvc for the projects' names
// and recipients, notifySvc for the new-findings notification and src as
// OSV and the Zero Wire feed, and registers its cve.scan kind on sched
// (decision 2), whose daily start is 06:00 in cfg.DisplayLocation. Call it
// before sched.Recover (ADR 0006 §5), so a scan a previous run left queued
// or running is run. The project name of a
// notification passes secretfilter.Text with no exemption (decision 13).
// The service needs no shutdown step: a scan ends on its job's context
// (ADR 0006 §8). A failure is a *startError.
func cveDeps(cfg config.Config, db *sqlite.DB, clk clock.Clock, sched *jobs.Scheduler, logger *slog.Logger,
	stackSvc *stacks.Service, projSvc *projects.Service, notifySvc *notify.Service, src cveSources,
) (*cve.Service, error) {
	svc, err := cve.NewService(cve.ServiceDeps{
		Repo:       cvesqlite.NewStore(db),
		Tx:         db,
		Clock:      clk,
		Jobs:       sched,
		Advisories: src.Advisories,
		Scorer:     cvss.Scorer{},
		Briefings:  src.Briefings,
		ZeroWire:   cfg.ZeroWireEnabled,
		Stacks:     stackSvc,
		Projects:   cveProjects{svc: projSvc},
		Notifier:   notifySvc,
		Filter:     filterProjectName,
		Location:   cfg.DisplayLocation,
		Logger:     logger,
	})
	if err != nil {
		return nil, &startError{msg: "cve service setup failed", err: err}
	}
	if err := sched.Register(svc.ScanKind()); err != nil {
		return nil, &startError{msg: "job kind registration failed", err: err}
	}
	return svc, nil
}

// backupDeps builds the daily backup of ADR 0025 on db and the files under
// cfg.DataDir, and registers its platform.backup kind on sched (decision
// 2), whose daily start is 03:00 in cfg.DisplayLocation. Call it before
// sched.Recover (ADR 0006 §5), so a backup a previous run left queued or
// running is run; the first one runs once sched.Run starts, after
// knowledgeDeps made uploads/. The backup needs no shutdown step: it ends
// on its job's context (ADR 0006 §8). A failure is a *startError.
func backupDeps(cfg config.Config, db *sqlite.DB, sched *jobs.Scheduler, logger *slog.Logger) error {
	files, err := localfs.New(cfg.DataDir)
	if err != nil {
		return &startError{msg: "backup setup failed", err: err}
	}
	svc, err := backup.New(backup.Deps{
		Snapshots: db,
		Files:     files,
		Clock:     clock.System{},
		Location:  cfg.DisplayLocation,
		Logger:    logger,
	})
	if err != nil {
		return &startError{msg: "backup setup failed", err: err}
	}
	if err := sched.Register(svc.BackupKind()); err != nil {
		return &startError{msg: "job kind registration failed", err: err}
	}
	return nil
}

// filterProjectName is the CVE service's Filter: secretfilter.Text with
// no exemption (ADR 0020 decision 13, ADR 0017 decision 10).
func filterProjectName(s string) (string, error) {
	return secretfilter.Text(s, secretfilter.Options{})
}

// cveProjects adapts projects.Service.Get to cve.Projects: a missing
// project is cve.ErrNotFound; any other failure is a *projectReadError.
type cveProjects struct{ svc *projects.Service }

// NameAndRecipients returns project id's name and report recipients.
func (p cveProjects) NameAndRecipients(ctx context.Context, id int64) (string, []string, error) {
	pr, err := p.svc.Get(ctx, id)
	switch {
	case err == nil:
		return pr.Name, pr.Recipients, nil
	case errors.Is(err, projects.ErrNotFound):
		return "", nil, cve.ErrNotFound
	}
	return "", nil, &projectReadError{id: id, err: err}
}

// projectReadError is a failed project read of the CVE service or, an
// unknown project included, of the run service's queue_full and report
// notifications (runProjects). It becomes the scan job's error ("cve: read
// project: ...") and a 500's log line, or rolls back the ingest Write or
// the Write that ends a run (ADR 0030 §4), so its text is a fixed phrase
// with the project id only, never a name, a recipient or an email; Unwrap
// keeps the cause for errors.Is, such as a cancelled context.
type projectReadError struct {
	id  int64
	err error
}

func (e *projectReadError) Error() string {
	return "project " + strconv.FormatInt(e.id, 10) + ": read failed"
}

func (e *projectReadError) Unwrap() error { return e.err }

// newNotifiers returns a Notifier for each channel cfg configures (ADR
// 0017 decision 2): SMTP when SMTP_HOST is set, its EHLO name the host of
// PUBLIC_URL (decision 6); Google Chat when GOOGLE_CHAT_WEBHOOK_URL is set,
// built only from the validated config.Secret. Their errors are fixed text.
// Tests replace it.
var newNotifiers = func(cfg config.Config) ([]notify.Notifier, error) {
	var out []notify.Notifier
	if cfg.EmailConfigured() {
		helo, err := heloName(cfg.PublicURL)
		if err != nil {
			return nil, err
		}
		n, err := notifysmtp.New(notifysmtp.Options{
			Host:     cfg.SMTPHost,
			Port:     cfg.SMTPPort,
			TLS:      cfg.SMTPTLS,
			Username: cfg.SMTPUsername,
			Password: cfg.SMTPPassword,
			From:     cfg.SMTPFrom,
			HeloName: helo,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	if cfg.ChatConfigured() {
		n, err := googlechat.New(cfg.GoogleChatWebhookURL, cfg.GoogleChatSpace, googlechat.Options{})
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

// heloName returns the EHLO name of PUBLIC_URL (ADR 0017 decision 6): the
// host notify.PublicHost gives, or for an IP literal the address literal of
// RFC 5321 §4.1.3, "[10.0.0.1]" or "[IPv6:::1]". The Message-ID host comes
// from notify.PublicHost too, inside the notify service.
func heloName(publicURL string) (string, error) {
	host, err := notify.PublicHost(publicURL)
	if err != nil {
		return "", errors.New("PUBLIC_URL is not canonical")
	}
	addr, err := netip.ParseAddr(host)
	switch {
	case err != nil:
		return host, nil
	case addr.Is4():
		return "[" + host + "]", nil
	default:
		return "[IPv6:" + host + "]", nil
	}
}

// errorTextWithheld is the job error text stored and logged when the
// secret filter fails on it (ADR 0012 §13).
const errorTextWithheld = "error text withheld"

// newScheduler returns the job scheduler on db, whose error texts go
// through scrubJobError before they are stored or logged (ADR 0006 §7,
// ADR 0012 §13).
func newScheduler(db *sqlite.DB, clk clock.Clock, logger *slog.Logger) *jobs.Scheduler {
	return jobs.New(sqlite.NewJobStore(db), db, jobs.Options{Clock: clk, Logger: logger, Scrub: scrubJobError})
}

// scrubJobError is the scheduler's Options.Scrub (ADR 0012 §13): it removes
// URL user info, paths and queries with jobs.ScrubURLs, then passes the
// text through secretfilter.Text with no exemption. When the filter fails,
// it returns errorTextWithheld, never the text.
func scrubJobError(s string) string {
	out, err := secretfilter.Text(jobs.ScrubURLs(s), secretfilter.Options{})
	if err != nil {
		return errorTextWithheld
	}
	return out
}

// newAllowlist returns the allowlist of cfg (ADR 0002 §1–2, ADR 0007 §1),
// which web sign-in and the OAuth server both check.
func newAllowlist(cfg config.Config) auth.Allowlist {
	return auth.NewAllowlist(cfg.AllowedEmails, cfg.AllowedDomains, cfg.AdminEmails)
}

// startError is a start step that failed: msg is the message of its log
// line.
type startError struct {
	msg string
	err error
}

func (e *startError) Error() string { return e.msg + ": " + e.err.Error() }

func (e *startError) Unwrap() error { return e.err }

// logStartError logs err, a failed start step, under its *startError
// message, or "start failed" for any other error.
func logStartError(ctx context.Context, logger *slog.Logger, err error) {
	var se *startError
	if !errors.As(err, &se) {
		se = &startError{msg: "start failed", err: err}
	}
	logger.LogAttrs(ctx, slog.LevelError, se.msg, slog.Any("error", se.err))
}

// knowledgeDeps builds the document library of ADR 0008 on db and sched
// and registers its doc.extract kind on sched. Call it before sched.Recover
// (jobs.Scheduler.Register), and knowledgeStart after it. The text extraction runs in
// the "extract" child of this same binary. A failure is a *startError
// naming the step.
func knowledgeDeps(cfg config.Config, db *sqlite.DB, sched *jobs.Scheduler, logger *slog.Logger) (*knowledge.Service, error) {
	blobs, err := blobfs.New(cfg.DataDir)
	if err != nil {
		return nil, &startError{msg: "upload folder setup failed", err: err}
	}
	svc := knowledge.NewService(knowledge.ServiceDeps{
		Repo:          knowsqlite.NewDocuments(db),
		Blobs:         blobs,
		Extractor:     childproc.New(childproc.Options{}),
		Jobs:          sched,
		Tx:            db,
		Clock:         clock.System{},
		MaxFileBytes:  cfg.DocumentMaxFileBytes,
		MaxTotalBytes: cfg.DocumentMaxTotalBytes,
		Logger:        logger,
	})
	if err := sched.Register(svc.ExtractKind()); err != nil {
		return nil, &startError{msg: "job kind registration failed", err: err}
	}
	return svc, nil
}

// knowledgeStart prepares svc, built by knowledgeDeps, for start, in this
// order: it gives a new job to each document still to extract or index
// whose job is not queued or running (ADR 0010 §5), which needs the jobs a
// previous run left running requeued first (sched.Recover), then sweeps
// the upload folder (ADR 0008 §1). Call it after sched.Recover, before the
// scheduler runs and before the HTTP listener opens, since the sweep
// removes the temporary files of uploads in flight. A failure is a
// *startError naming the step.
func knowledgeStart(ctx context.Context, svc *knowledge.Service, logger *slog.Logger) error {
	if err := svc.Requeue(ctx); err != nil {
		return &startError{msg: "document requeue failed", err: err}
	}
	if err := svc.Sweep(ctx); err != nil {
		return &startError{msg: "upload sweep failed", err: err}
	}
	logger.LogAttrs(ctx, slog.LevelInfo, "uploads swept")
	return nil
}

// newGoogleClient returns the HTTP client of every request to Google: a
// 10 s timeout, and no redirect followed, so the token request body is
// never re-sent to another host.
func newGoogleClient() *http.Client {
	return &http.Client{
		Timeout: googleTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// serveSignalling runs serve(ctx) and closes stopping as soon as ctx ends,
// while serve shuts down, so drains of refused /api bodies stop as the
// shutdown starts and never hold it (ADR 0009 §3). stopping stays open
// when serve returns before ctx ends.
func serveSignalling(ctx context.Context, stopping chan<- struct{}, serve func(context.Context) error) error {
	stop := context.AfterFunc(ctx, func() { close(stopping) })
	defer stop()
	return serve(ctx)
}

// runTogether runs server and others until ctx ends or one of them returns.
// When one returns, the context of the rest is cancelled; it waits for all
// and returns their errors joined, in the order given (server first).
func runTogether(ctx context.Context, server func(context.Context) error, others ...func(context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	errs := make([]error, 1+len(others))
	var wg sync.WaitGroup
	for i, other := range others {
		wg.Go(func() {
			defer cancel()
			errs[1+i] = other(ctx)
		})
	}

	errs[0] = server(ctx)
	cancel()
	wg.Wait()
	return errors.Join(errs...)
}
