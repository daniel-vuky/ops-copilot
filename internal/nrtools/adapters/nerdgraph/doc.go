// Package nerdgraph calls New Relic for the investigator's New Relic tools
// (ADR 0022 decisions 2 and 7). Its Client implements nrtools.API over one
// HTTPS endpoint, NerdGraph, whose host is a constant chosen by the region.
// No other code calls New Relic.
//
// The User API key can write, so what is sent is a security boundary. The
// package holds two GraphQL documents as constants, both query operations, and
// sends one of them unchanged in every request. The account, the NRQL, its
// timeout and the search text are values of GraphQL variables; nothing is ever
// joined or formatted into a document, and no method takes one. A test reads
// this package's source and fails on any other use of the two constants, and
// on a second place that sends a request or reads the key.
//
// The Client has its own http.Client: a clone of Go's default transport (proxy
// from the environment, default TLS verification), no cookie jar, no redirect
// followed and no retry. It has no timeout of its own: the caller's context
// bounds a call, its body included. The body is read up to 4 MiB, counted after
// the transport has decompressed it, before anything in it is decoded; a
// declared length over that is refused unread.
//
// An error is one of nrtools' adapter errors or the context's own, and wraps
// nothing. None holds the key, the query, a URL or text of an answer, except
// what New Relic says of a refused query, in nrtools.QueryError. Nothing is
// logged.
package nerdgraph
