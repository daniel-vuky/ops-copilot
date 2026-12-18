package investigator

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/daniel-vuky/ops-copilot/internal/companymcp"
)

// companySource gives the definitions of the company MCP's tools (ADR 0023
// decision 5).
type companySource struct{ proxy *companymcp.Proxy }

// Definitions returns what the proxy announces for the project of run, by the
// names of CompanyTools, in a new map. The proxy has filtered and bounded the
// definitions, and it bounds the wait.
func (s *companySource) Definitions(ctx context.Context, run RunInfo) (map[string]Definition, error) {
	given, err := s.proxy.Definitions(ctx, run.ProjectID)
	if err != nil {
		return nil, err
	}
	defs := make(map[string]Definition, len(given))
	for name, def := range given {
		defs[companymcp.ToolPrefix+name] = Definition{
			Title: def.Title, Description: def.Description, InputSchema: def.InputSchema,
		}
	}
	return defs, nil
}

// CompanyTools returns a tool for each name of p.ToolNames, in that order and
// with companymcp.ToolPrefix before it, or nil for a nil p, which means that
// the proxy is off (ADR 0023 decisions 2 and 3). They share one Source, which
// decides for each run whether they are offered. Each has a budget of
// companymcp.CallTimeout, the only bound on the call to the company MCP.
//
// The proxy checks every call and pages its answer, offered or not. What it
// says to Claude is a *UserError, with the same text; every other error is
// passed on, so a failure of the secret filter in p still drops the result
// (ADR 0021 decision 3) and the log names the type of a fault (ADR 0023
// decision 8).
func CompanyTools(p *companymcp.Proxy) []Tool {
	if p == nil {
		return nil
	}
	source := &companySource{proxy: p}
	names := p.ToolNames()
	tools := make([]Tool, 0, len(names))
	for _, name := range names {
		tools = append(tools, Tool{
			Name:    companymcp.ToolPrefix + name,
			Source:  source,
			Timeout: companymcp.CallTimeout,
			Call: func(ctx context.Context, run RunInfo, args json.RawMessage) (Result, error) {
				return companyResult(p.Call(ctx, run.ProjectID, name, args))
			},
		})
	}
	return tools
}

// companyResult turns what companymcp.Proxy answers into what a tool answers.
func companyResult(reply companymcp.Reply, err error) (Result, error) {
	var userErr *companymcp.UserError
	switch {
	case err == nil && reply.JSON != nil:
		return JSONResult(reply.JSON), nil
	case err == nil:
		return TextResult(reply.Text), nil
	case filterFailed(err): // first, so it also wins over a *UserError beside it
		return Result{}, err
	case errors.As(err, &userErr):
		return Result{}, &UserError{Text: userErr.Text}
	default:
		return Result{}, err
	}
}
