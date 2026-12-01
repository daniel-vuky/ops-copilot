// Package oauth holds the embedded OAuth server of ADR 0002 §8–11 as
// settled by ADR 0011: its stored clients, codes, connections and tokens
// (ADR 0011 §3), and the port to the repository that keeps them.
//
// It is a domain package: it imports the standard library and non-adapter
// packages of this module only (ADR 0001 §1, ADR 0011 §1), namely
// internal/auth and internal/platform/{clock,store,jobs}. SQLite and HTTP
// live in internal/oauth/adapters.
package oauth
