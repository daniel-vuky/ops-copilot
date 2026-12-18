package companymcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/platform/clock"
	"github.com/daniel-vuky/ops-copilot/internal/projects"
)

// firstWait is the longest a listing waits for the first try of the loop (ADR
// 0023 decision 5).
const firstWait = 10 * time.Second

// The fixed texts that refuse a call before its arguments are read (ADR 0023
// decision 6).
const (
	textNotOffered = "The company MCP does not offer this tool now"
	textNoProject  = "The project of this run has no repository, so the tools of the company MCP cannot be used"
)

// Options configures New. All are required, but for RepoArg when Tools is
// empty.
type Options struct {
	Server       Server
	Repositories Repositories
	// Tools are the names of COMPANY_MCP_TOOLS, as the company MCP knows
	// them, and RepoArg is COMPANY_MCP_REPO_ARG (ADR 0023 decision 2).
	Tools   []string
	RepoArg string
	Clock   clock.Clock
	// Logger receives the changes of the status and of the tools, never with
	// an argument, an answer, an error text or a panic value.
	Logger *slog.Logger
}

// Proxy offers the tools of the company MCP that the operator named, for the
// repositories of a run's project (ADR 0023). Run keeps their definitions up
// to date. It is safe for concurrent use.
type Proxy struct {
	server  Server
	repos   Repositories
	tools   []string
	repoArg string
	clock   clock.Clock
	log     *slog.Logger
	// good and bad are the waits after a try of the loop, and tests shorten
	// them.
	good, bad time.Duration

	// tried is closed when the first try has ended.
	tried chan struct{}
	// noted holds the reason or the warning of each tool in the last good
	// list. Only Run uses it.
	noted map[string]string
	// failed is why the last try failed, the zero failure after a good one. Only
	// Run uses it.
	failed failure

	mu sync.Mutex // guards what follows
	// fit is the last good list. The map is replaced and never changed, so it
	// can be read outside the lock.
	fit    map[string]fitTool
	status Status
}

// New returns a proxy that knows no tool until Run has asked for them.
func New(o Options) (*Proxy, error) {
	switch {
	case o.Server == nil:
		return nil, errors.New("companymcp: proxy without a server")
	case o.Repositories == nil:
		return nil, errors.New("companymcp: proxy without repositories")
	case o.Clock == nil:
		return nil, errors.New("companymcp: proxy without a clock")
	case o.Logger == nil:
		return nil, errors.New("companymcp: proxy without a logger")
	case len(o.Tools) > 0 && o.RepoArg == "":
		return nil, errors.New("companymcp: proxy with tools and no repository argument")
	}
	return &Proxy{
		server:  o.Server,
		repos:   o.Repositories,
		tools:   slices.Clone(o.Tools),
		repoArg: o.RepoArg,
		clock:   o.Clock,
		log:     o.Logger,
		good:    goodWait,
		bad:     badWait,
		tried:   make(chan struct{}),
		noted:   map[string]string{},
		status:  Status{State: StateChecking},
	}, nil
}

// ToolNames returns the names of Options.Tools in their order, without
// ToolPrefix. The caller may change the slice.
func (p *Proxy) ToolNames() []string { return slices.Clone(p.tools) }

// Definitions returns what is announced to a run of the project, by the names
// of ToolNames (ADR 0023 decision 5). A tool that is not fit is left out, and
// there is none for a project that can have no company tool. The map is the
// caller's.
//
// While no try of Run has ended it waits for the first, at most 10 seconds and
// within ctx. A wait that runs out gives no definition and no error. An error
// is that of the repositories or of writing a definition.
func (p *Proxy) Definitions(ctx context.Context, projectID int64) (map[string]Definition, error) {
	if len(p.tools) == 0 {
		return nil, nil
	}
	repos, err := p.repositories(ctx, projectID)
	if err != nil || len(repos) == 0 {
		return nil, err
	}

	wait := time.NewTimer(firstWait)
	defer wait.Stop()
	select {
	case <-p.tried:
	case <-wait.C:
	case <-ctx.Done():
	}

	tools := p.fitTools()
	defs := make(map[string]Definition, len(tools))
	for name, tool := range tools {
		if defs[name], err = tool.definition(p.repoArg, repos); err != nil {
			return nil, err
		}
	}
	return defs, nil
}

// Call calls the tool name, one of ToolNames, for a run of the project and
// returns the part of its answer that the arguments ask for (ADR 0023
// decisions 6 and 7). Nothing leaves unless the tool is fit, the project has
// repositories now, and check lets the arguments through. The budget is that
// of ctx.
//
// Its error is a *UserError, whose text is filtered where it is the company
// MCP's; or it wraps the secret filter's or that of the repositories; or it is
// the server's or the context's as it came. No reply comes with an error.
func (p *Proxy) Call(ctx context.Context, projectID int64, name string, args json.RawMessage) (Reply, error) {
	tool, ok := p.fitTools()[name]
	if !ok {
		return Reply{}, &UserError{Text: textNotOffered}
	}
	repos, err := p.repositories(ctx, projectID)
	if err != nil {
		return Reply{}, err
	}
	if len(repos) == 0 {
		return Reply{}, &UserError{Text: textNoProject}
	}
	call, err := check(tool, p.repoArg, repos, args)
	if err != nil {
		return Reply{}, err
	}
	answer, err := p.server.CallTool(ctx, name, call.args)
	if err != nil {
		return Reply{}, callError(err)
	}
	return reply(answer, call.offset)
}

// repositories returns the repositories a run of the project may name, read
// now. There are none for project 0 and "Unassigned", for which the store is
// not asked (ADR 0023 decisions 5 and 6).
func (p *Proxy) repositories(ctx context.Context, projectID int64) ([]string, error) {
	if projectID == 0 || projectID == projects.UnassignedID {
		return nil, nil
	}
	repos, err := p.repos.Repositories(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("companymcp: read the repositories of the project: %w", err)
	}
	return repos, nil
}

// fitTools returns the tools of the last good list, nil when there was none.
// The map must not be changed.
func (p *Proxy) fitTools() map[string]fitTool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fit
}
