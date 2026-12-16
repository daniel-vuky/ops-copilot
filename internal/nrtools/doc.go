// Package nrtools holds the logic of the investigator's New Relic tools (ADR
// 0022 decision 1): the rules that say which NRQL is sent, the port to New
// Relic and the errors that cross it.
//
// No method of the port takes a GraphQL document, and the adapter sends what
// it is given only as the value of a variable (ADR 0022 decision 2). New
// Relic's own NRQL has a DELETE keyword, so prepareNRQL reads a query as
// tokens and refuses that word, a second statement and whatever it cannot
// read to the end (ADR 0022 decision 3).
//
// The package takes no logger. No error of it holds a query, the key or a
// URL, and none of New Relic's text but what it said of a refused query
// (ADR 0022 decision 7).
//
// It is a domain package: outside its adapters it imports the standard
// library, but never net/http, and internal/secretfilter and
// internal/platform/clock only (ADR 0001 §1, ADR 0022 decision 1). The client
// for New Relic lives in internal/nrtools/adapters/nerdgraph.
package nrtools
