// Package investigator holds the tools an investigation may use, the runs
// that use them and the per-run tokens of the internal endpoint (ADR 0003
// §2, §3 and §5, ADR 0021).
//
// Toolset.Call is the only way to run a tool (ADR 0021 decision 1). The
// internal MCP endpoint and the api investigator both use it, so the
// argument bound, the limits, the secret filter, the cut, the outcome, the
// step and the log line are the same on both paths. A tool only reads.
//
// Toolset.Tools lists the tools for one run, for both as well. A tool may
// name a Source, which gives its title, description and schema for that run
// or does not offer it (ADR 0023 decision 5). The names are fixed at start,
// and a tool that was not offered can still be called: its Call checks.
//
// Runs.Open opens a run. It ends at Run.Close, at Runs.CloseAll or when its
// context ends, whichever is first (ADR 0021 decision 6). Only a run that
// asked for a token with Run.IssueToken can be found by Runs.Lookup, and
// only while it is open; the process keeps the token's SHA-256 hash, in
// memory, and never the token. Run.Done is closed once the run has ended, so
// its holder notices that its token opens nothing any more.
//
// DocumentTools are the first tools: search_docs and get_doc over
// docstools.Filtered (ADR 0021 decision 11). NewRelicTools are the four
// newrelic_* tools over nrtools.Tools (ADR 0022 decision 1). CompanyTools are
// the company_* tools over companymcp.Proxy, whose definitions their one Source
// gives for each run, and which checks each call against the repositories of
// the run's project (ADR 0023 decisions 3, 5 and 6).
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1), namely internal/auth for the
// random token and its hash, internal/secretfilter, internal/docstools for
// the document tools, internal/nrtools for the New Relic tools, and
// internal/companymcp for those of the company MCP. The MCP SDK stays in
// internal/investigator/adapters. Nothing under internal/docstools may import
// this package, internal/nrtools or internal/companymcp, so no tool of them can
// reach public /mcp (ADR 0021 decision 1, ADR 0022 decision 1, ADR 0023
// decision 1; internal/archtest checks it).
package investigator
