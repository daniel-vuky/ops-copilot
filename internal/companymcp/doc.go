// Package companymcp holds the logic of the proxy to the company MCP (ADR
// 0023 decision 1): the rules that say which of its tools are offered and with
// what definition, the check of a call, what is shown of an answer, the loop
// that keeps the definitions and the status up to date, the port to the server
// and the errors that cross it. Proxy puts them together.
//
// The company MCP is not ours: its tool names, schemas, texts and answers are
// input from outside. fit keeps only the tools the operator named and whose
// schema the repository check can rely on (ADR 0023 decision 4), and check
// lets a call leave only for a repository of the run's project, written again
// from what was checked (ADR 0023 decision 6). What comes back is filtered
// whole before any of it is cut (ADR 0023 decision 7).
//
// No error of the package holds an argument, an answer, the token or the URL,
// but for the two that say so: ServerError and UserError (ADR 0023 decision
// 8).
//
// It is a domain package: outside its adapters it imports the standard
// library, but never net/http, and internal/secretfilter, internal/projects
// and internal/platform/clock only (ADR 0001 §1, ADR 0023 decision 1). The
// client for the company MCP lives in internal/companymcp/adapters/mcpclient.
package companymcp
