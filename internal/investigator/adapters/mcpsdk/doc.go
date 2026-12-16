// Package mcpsdk serves the investigator's tool set on the internal MCP
// endpoint, for the one client the process starts itself (ADR 0003 §2, ADR
// 0021 decisions 1, 7 and 8). It holds the listener on 127.0.0.1, the HTTP
// checks in front of the MCP SDK (path, Host, Origin, the run's token) and
// the SDK server, which hands every tool call to investigator.Toolset.Call.
//
// It never serves the public port: the public router has no route to it, and
// the public /mcp endpoint is internal/docstools/adapters/mcpsdk. What the
// two share is in internal/platform/adapters/mcphttp.
package mcpsdk
