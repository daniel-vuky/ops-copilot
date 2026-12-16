// Package mcphttp holds what the two MCP endpoints share (ADR 0021 decision
// 8): public /mcp (internal/docstools/adapters/mcpsdk, ADR 0014) and the
// investigator's internal endpoint. These are the no-store writer, the
// request body bound with the batch refusal, and the panic recovery of the
// MCP SDK's methods. Each endpoint keeps its own checks of the Host, the
// Origin and the credential.
package mcphttp
