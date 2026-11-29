// Package auth holds the web sign-in and session rules of ADR 0002 §1–7 and
// ADR 0007: who is a person (a lower-cased ASCII email), the one credential
// check against the allowlist, return targets, the sealed in-progress login,
// random tokens with their hashes, the derived CSRF token, and the Principal
// carried in a request's context.
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1). Google, SQLite and HTTP live in
// internal/auth/adapters. It must never import internal/platform/config,
// which imports it for the email grammar.
package auth
