// Package mcpclient calls the company MCP (ADR 0023 decision 8). Its Client
// implements companymcp.Server with the MCP Go SDK; no other code calls the
// company MCP. What it returns is converted and checked for the token, but not
// filtered: that is the work of internal/companymcp.
//
// Each call and each list has a session of its own: connect, ask, close. What
// holds for a session is in its sessionTransport, which every request of the
// SDK passes, also those the SDK sends on a context of its own: the configured
// URL alone gets a request and the token, a request ends with the call or a
// short time after it, the requests, the pages of tools/list and the bytes of
// the answers are bounded, and what became of the last request is kept. No
// redirect is followed, no stream is retried, no second stream is opened, and
// nothing is announced to the server or logged. The connections are those of
// one http.Transport, a clone of Go's default (proxy from the environment,
// default TLS verification).
//
// The Client has no timeout of its own: the caller's context bounds a call,
// and a call returns at most 2 seconds after it has ended.
//
// An error is one of companymcp's adapter errors or the context's own, and
// wraps nothing. The errors of the SDK can quote the URL and the server, so
// they are read only to tell a JSON-RPC error of the server's. None returned
// holds the token, the URL or text of an answer, except what the server says
// of a refused call, in companymcp.ServerError.
package mcpclient
